#!/usr/bin/env bash
# The SpiceDB adapter's tests, against a SpiceDB.
#
# `relation/relationspicedb` is the code in payday most likely to pass every
# test a desk runs and be wrong: against a fake client, all a test can say is
# that the adapter sends what its author believed SpiceDB wants. Whether the
# engine reads it so -- a type it refuses, a pair answered out of order, a
# revocation it does not see -- only the engine says. This provides one and
# runs what it was handed, so the run is the ordinary run:
#
#     ./scripts/with-spicedb.sh                     # the adapter's tests, and the app's
#     ./scripts/with-spicedb.sh go test -C relation/relationspicedb -run Engine -v ./...
#
# With no command it runs both places an engine is asked: the adapter's own
# tests, and the test app's (`internal/apptest/cmd`, `TestSpiceDB...`), which
# serve the app with the adapter installed and ask this engine through the
# whole stack -- authentication, the gate, the wall, the generated sink. The
# first says the adapter asks what SpiceDB answers; only the second says that
# what payday generates for an app and what the adapter asks meet.
#
# It is `scripts/with-postgres.sh` for another engine, and reads as that one
# does, for its reasons -- read its header for why the engine is spoken to over
# its HTTP API rather than the `docker` CLI, and how a published port is found
# from a dev container whose engine is somewhere else.
#
# `PDTEST_SPICEDB` already set is used as it stands: `host:port` of a gRPC
# endpoint with no TLS, which has to be SpiceDB's testing server, `spicedb
# serve-testing`. The tests write a schema and tuples, each under a token of
# its own, and that server keeps a datastore for each token it is shown; a
# real deployment would be written over. Otherwise the testing server is
# started on whatever Docker engine is reachable and removed on the way out,
# and with no engine this stops rather than run tests that skip -- a skip is
# a pass, and the green that says nothing about the engine is what this
# exists to prevent.
set -o errexit
set -o pipefail

__root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${__root}"

# The module's tests, and the app's engine tests and only those: nothing
# else in payday asks an engine, and the rest of the app's suite is
# `scripts/test.sh`'s. `-count=1` because a cached pass is a pass against some
# earlier server. One after the other, against the one engine, and the first
# to fail ends the run.
__engine_tests() {
	go test -C relation/relationspicedb -count=1 ./...
	go test -C internal/apptest -count=1 -run '^TestSpiceDB' ./cmd/
}
if [ $# -eq 0 ]; then
	set -- __engine_tests
fi

if [ -n "${PDTEST_SPICEDB:-}" ]; then
	echo "== spicedb, the one PDTEST_SPICEDB names"
	# Not `exec`, which cannot run a function.
	"$@"
	exit
fi

for __need in curl python3; do
	if ! command -v "${__need}" >/dev/null 2>&1; then
		echo "no ${__need}, so no engine can be asked for a SpiceDB." >&2
		echo "name one instead -- its testing server, \`spicedb serve-testing\`:" >&2
		echo >&2
		echo "    PDTEST_SPICEDB=127.0.0.1:50051 $0 $*" >&2
		exit 1
	fi
done

# Where the engine is, as with-postgres.sh finds it.
__endpoint="${DOCKER_HOST:-}"
if [ -z "${__endpoint}" ] && command -v docker >/dev/null 2>&1; then
	__endpoint="$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null || true)"
fi
if [ -z "${__endpoint}" ]; then
	__endpoint="unix:///var/run/docker.sock"
fi

# `__engine` is how curl reaches it and `__host` is where its published ports
# are: an engine named by `DOCKER_HOST` is somewhere else, and a port it
# publishes is not on this machine's loopback.
__engine=()
case "${__endpoint}" in
unix://*)
	__engine=(--unix-socket "${__endpoint#unix://}")
	__api="http://docker"
	__host="127.0.0.1"
	;;
tcp://* | http://* | https://*)
	__authority="${__endpoint#*://}"
	__authority="${__authority%%/*}"
	case "${__endpoint}" in
	https://*) __api="https://${__authority}" ;;
	*) __api="http://${__authority}" ;;
	esac
	__host="${__authority%%:*}"
	;;
*)
	echo "DOCKER_HOST=${__endpoint} is a kind of endpoint this cannot speak to." >&2
	echo "name a SpiceDB testing server instead:" >&2
	echo >&2
	echo "    PDTEST_SPICEDB=127.0.0.1:50051 $0 $*" >&2
	exit 1
	;;
esac

__tmp="$(mktemp -d)"
# The id of the container this run created, and empty until the engine says
# it created one; see below. `__creating` is set while a create's answer may
# be in the body and not yet here.
__container=""
__creating=""

# Removed however this ends, a failing run included: the engine is shared,
# and a container left behind holds its published port. The testing server
# keeps everything in memory, so there is no volume to go with it, and `v=1`
# costs nothing should an image one day declare one.
__clean() {
	local status=$?
	if [ -z "${__container}" ] && [ -n "${__creating}" ]; then
		# Interrupted between the engine answering the create and the id
		# being recorded: the answer is in the body, and an Id is in it only
		# when the engine created the container.
		__container="$(python3 -c 'import json,sys; print(json.load(sys.stdin).get("Id", ""))' <"${__tmp}/body" 2>/dev/null || true)"
	fi
	if [ -n "${__container}" ]; then
		__request DELETE "/containers/${__container}?force=1&v=1" >/dev/null || true
	fi
	rm -rf "${__tmp}"
	return ${status}
}

__request() {
	local method="$1" path="$2"
	shift 2
	curl "${__engine[@]}" \
		--silent --show-error --request "${method}" \
		--connect-timeout 5 --max-time 60 \
		--output "${__tmp}/body" --write-out '%{http_code}' \
		"${__api}${path}" "$@"
}

__body() {
	cat "${__tmp}/body"
}

trap '__clean' EXIT
trap 'exit 130' INT TERM

if ! __request GET /_ping >/dev/null 2>&1; then
	echo "no SpiceDB, and no Docker engine at ${__endpoint} to start one on." >&2
	echo >&2
	echo "Without one the engine's tests skip, and a skip is a pass. Name one" >&2
	echo >&2
	echo "    PDTEST_SPICEDB=127.0.0.1:50051 $0 $*" >&2
	echo >&2
	echo "or make an engine reachable -- DOCKER_HOST, or /var/run/docker.sock --" >&2
	echo "and this starts one itself." >&2
	exit 1
fi

__name="payday-pdtest-spicedb-${$}"

# The image, by the tag of a release, here and nowhere else: CI runs this
# script, so the SpiceDB a desk tries and the one CI tries are one line.
# Renovate moves it (`renovate.json`, the custom manager for this file).
__image="authzed/spicedb"
__tag="v1.57.1"

# `serve-testing` is SpiceDB's in-memory server for exactly this: a datastore
# for each bearer token a client presents, so every test writes its schema
# under a token of its own and none sees another's (SpiceDB's
# `pkg/cmd/testing.go`: "serves completely isolated datastores per
# client-supplied auth token used"). gRPC on 50051, which the image exposes.
#
# The health check is the image's own `grpc_health_probe`: the container runs
# well before the server accepts, and without waiting the first test is what
# finds out.
cat >"${__tmp}/create.json" <<JSON
{
	"Image": "${__image}:${__tag}",
	"Cmd": ["serve-testing"],
	"Tty": true,
	"Healthcheck": {
		"Test": ["CMD", "grpc_health_probe", "-addr=127.0.0.1:50051"],
		"Interval": 500000000,
		"Timeout": 2000000000,
		"Retries": 120
	},
	"HostConfig": {"PublishAllPorts": true}
}
JSON

# The create finishes however this is interrupted, so that the engine's
# answer reaches the body for the EXIT trap to read the Id from. An interrupt
# sent to the process group kills curl too, the engine still carries out a
# create it was already sent, and the container was left behind with no id
# for this run to remove it by. Only the subshell `$(...)` makes ignores the
# signals: the shell's own traps fire when curl returns, at most `--max-time`
# later.
__create() {
	trap '' INT TERM
	__request POST "/containers/create?name=${__name}" \
		--header 'Content-Type: application/json' \
		--data-binary "@${__tmp}/create.json"
}

echo "== spicedb in ${__name}"
# Here and not in __create, which runs in the subshell `$(...)` makes.
__creating=1
__code="$(__create)"
if [ "${__code}" = 404 ]; then
	echo "-- pulling ${__image}:${__tag}"
	__request POST "/images/create?fromImage=${__image}&tag=${__tag}" --max-time 900 >/dev/null
	__code="$(__create)"
fi
if [ "${__code}" != 201 ]; then
	# 409 is a container of that name already there -- another run on a
	# shared engine, in another PID namespace with the same `$$` -- and it
	# is not this run's to remove: nothing is.
	echo "create ${__name}: ${__code}" >&2
	__body >&2
	exit 1
fi
# Only now is there a container that is this run's, and it is removed by the
# id the engine gave it, never by the name: a name is what another run may
# hold, and the EXIT trap deleting by it removed that run's container once.
__container="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["Id"])' <"${__tmp}/body")"

__code="$(__request POST "/containers/${__container}/start")"
if [ "${__code}" != 204 ]; then
	echo "start ${__name}: ${__code}" >&2
	__body >&2
	exit 1
fi

__died() {
	echo "${__name} never served: $1" >&2
	__request GET "/containers/${__container}/logs?stdout=1&stderr=1&tail=40" >/dev/null || true
	__body >&2
	exit 1
}

__deadline=$((SECONDS + 120))
while :; do
	__code="$(__request GET "/containers/${__container}/json")"
	if [ "${__code}" != 200 ]; then
		__died "the engine says ${__code}"
	fi

	# Both, as with-postgres.sh reads both: a server that refuses its flags
	# exits while its health is still "starting".
	read -r __status __health < <(python3 -c 'import json,sys; s=json.load(sys.stdin)["State"]; print(s["Status"], s.get("Health", {}).get("Status", "unchecked"))' <"${__tmp}/body")
	if [ "${__status}" != running ]; then
		__died "it is ${__status}"
	fi
	case "${__health}" in
	healthy) break ;;
	starting) ;;
	*) __died "it is ${__health}" ;;
	esac

	if [ "${SECONDS}" -ge "${__deadline}" ]; then
		__died "gave up waiting"
	fi

	sleep 0.5
done

# Read back rather than asked for: the engine is the only one that knows
# which port it gave out.
__port="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["NetworkSettings"]["Ports"]["50051/tcp"][0]["HostPort"])' <"${__tmp}/body")"

export PDTEST_SPICEDB="${__host}:${__port}"
echo "== ${PDTEST_SPICEDB}"

# Not `exec`, because the container has to be removed after it.
"$@"
