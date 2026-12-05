#!/usr/bin/env bash
# The OpenSearch adapter's tests, against an OpenSearch.
#
# `search/searchopensearch` is a contract kept by an engine's behaviour --
# versions, aliases moved in one step, analyzers -- and a test with no engine
# can say only what its author believed the engine does. This provides one
# and runs what it was handed, so the run is the ordinary run:
#
#     ./scripts/with-opensearch.sh                  # the adapter's tests, and the app's
#     ./scripts/with-opensearch.sh go test -C search/searchopensearch -run Korean -v ./...
#
# With no command it runs both places an engine is asked: the adapter's own
# tests (the contract every engine is held to, `internal/searchcontract`, and
# what is OpenSearch's alone -- nori, the literal modes), and the test app's
# (`internal/apptest/cmd`, `TestOpenSearch...`), which serve the app with the
# adapter installed and search this engine through the whole stack.
#
# It is `scripts/with-spicedb.sh` for another engine, and reads as that one
# does, for its reasons -- the engine spoken to over its HTTP API, a container
# removed by the id the engine gave it and by nothing else, and no engine at
# all a stop rather than tests that skip, since a skip is a pass.
#
# What is started is the image a deployment runs (`deploy/opensearch`, built
# here: nori in it, the security plugin on), one node, a 512 MB heap, and disk
# watermarks off -- a node past the high one (90% of a disk, which a runner's
# or a desk's disk can be before a test writes a byte) refuses to make an
# index, and every test that makes one fails as one; a deployment keeps them.
# The tests sign in as an account whose role is the one docs/guide/search.md
# gives an operator -- writing in bulk on the cluster, everything on the
# indexes under one prefix -- so a call that needs more fails here and not at
# a deployment. There is one run, and it is that one: the bulk of loft's
# tests ran so too, and a second, open, cluster would be a run that proves
# less.
#
# `PDTEST_OPENSEARCH` already set is used as it stands: an address, with an
# account in it, of a cluster with nori -- `PDTEST_OPENSEARCH_CA` the CA its
# certificate chains to, and `PDTEST_OPENSEARCH_PREFIX` what the account may
# make indexes under (`pdtest` by default). Each test makes its indexes under
# a prefix of its own beneath that one and removes them.
set -o errexit
set -o pipefail

__root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${__root}"

# The module's tests, and the app's engine tests and only those. `-count=1`
# because a cached pass is a pass against some earlier server.
__engine_tests() {
	go test -C search/searchopensearch -count=1 ./...
	go test -C internal/apptest -count=1 -run '^TestOpenSearch' ./cmd/
}
if [ $# -eq 0 ]; then
	set -- __engine_tests
fi

if [ -n "${PDTEST_OPENSEARCH:-}" ]; then
	echo "== opensearch, the one PDTEST_OPENSEARCH names"
	"$@"
	exit
fi

for __need in curl python3 openssl tar; do
	if ! command -v "${__need}" >/dev/null 2>&1; then
		echo "no ${__need}, so no engine can be asked for an OpenSearch." >&2
		echo "name one instead -- with nori, and an account in the address:" >&2
		echo >&2
		echo "    PDTEST_OPENSEARCH=https://app:secret@127.0.0.1:9200 PDTEST_OPENSEARCH_CA=ca.pem $0 $*" >&2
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
	echo "name an OpenSearch instead:" >&2
	echo >&2
	echo "    PDTEST_OPENSEARCH=https://app:secret@127.0.0.1:9200 PDTEST_OPENSEARCH_CA=ca.pem $0 $*" >&2
	exit 1
	;;
esac

__tmp="$(mktemp -d)"
# The id of the container this run created, and empty until the engine says
# it created one; `__creating` is set while a create's answer may be in the
# body and not yet here. `__forward` is the relay's process, when there is one.
__container=""
__creating=""
__forward=""

# Removed however this ends, a failing run included: the engine is shared,
# and a container left behind holds its published port and a gigabyte. The
# node keeps its data in the container, so `v=1` takes the anonymous volume
# the image declares, if it declares one, with it.
__clean() {
	local status=$?
	if [ -n "${__forward}" ]; then
		kill "${__forward}" 2>/dev/null || true
	fi
	if [ -z "${__container}" ] && [ -n "${__creating}" ]; then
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
	echo "no OpenSearch, and no Docker engine at ${__endpoint} to start one on." >&2
	echo >&2
	echo "Without one the engine's tests skip, and a skip is a pass. Name one" >&2
	echo >&2
	echo "    PDTEST_OPENSEARCH=https://app:secret@127.0.0.1:9200 PDTEST_OPENSEARCH_CA=ca.pem $0 $*" >&2
	echo >&2
	echo "or make an engine reachable -- DOCKER_HOST, or /var/run/docker.sock --" >&2
	echo "and this starts one itself." >&2
	exit 1
fi

# The image is built from deploy/opensearch, whose Dockerfile is where the
# release is written (and where Renovate moves it), tagged by that release and
# a digest of the directory: a Dockerfile changed is an image built again, and
# one that is not is the engine's cache answering at once.
__version="$(sed -n 's/^ARG OPENSEARCH_VERSION=//p' deploy/opensearch/Dockerfile)"
if [ -z "${__version}" ]; then
	echo "deploy/opensearch/Dockerfile says no OPENSEARCH_VERSION." >&2
	exit 1
fi
tar -C deploy/opensearch -cf "${__tmp}/context.tar" .
__digest="$(sha256sum "${__tmp}/context.tar" | cut -c1-12)"
__image="payday-opensearch:${__version}-${__digest}"

echo "== building ${__image}"
# The build answers 200 and then streams what it did, an error included, as
# lines of JSON: the status says nothing, the stream does.
__code="$(__request POST "/build?t=${__image}&rm=1&forcerm=1" --max-time 1800 \
	--header 'Content-Type: application/x-tar' --data-binary "@${__tmp}/context.tar")"
if [ "${__code}" != 200 ] || ! python3 -c '
import json, sys
ok = False
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    v = json.loads(line)
    if "error" in v:
        print(v["error"], file=sys.stderr)
        sys.exit(1)
    if "aux" in v and "ID" in v["aux"]:
        ok = True
sys.exit(0 if ok else 1)
' <"${__tmp}/body"; then
	echo "build ${__image}: ${__code}" >&2
	tail -c 4000 "${__tmp}/body" >&2
	exit 1
fi

__name="payday-pdtest-opensearch-${$}"
# The demo configuration's admin, used only by this script to make the account
# the tests sign in as. Letters of every kind, which the demo's own check asks.
__admin="Ad9!$(openssl rand -hex 16)"
__prefix="${PDTEST_OPENSEARCH_PREFIX:-pdtest}"

python3 - "${__image}" "${__admin}" >"${__tmp}/create.json" <<'PY'
import json, sys
image, admin = sys.argv[1], sys.argv[2]
print(json.dumps({
    "Image": image,
    "Env": [
        "discovery.type=single-node",
        "OPENSEARCH_INITIAL_ADMIN_PASSWORD=" + admin,
        "OPENSEARCH_JAVA_OPTS=-Xms512m -Xmx512m",
        "cluster.routing.allocation.disk.threshold_enabled=false",
    ],
    "ExposedPorts": {"9200/tcp": {}},
    "HostConfig": {"PortBindings": {"9200/tcp": [{"HostPort": ""}]}},
}))
PY

# The create finishes however this is interrupted; see with-spicedb.sh.
__create() {
	trap '' INT TERM
	__request POST "/containers/create?name=${__name}" \
		--header 'Content-Type: application/json' \
		--data-binary "@${__tmp}/create.json"
}

echo "== opensearch in ${__name}"
__creating=1
__code="$(__create)"
if [ "${__code}" != 201 ]; then
	echo "create ${__name}: ${__code}" >&2
	__body >&2
	exit 1
fi
# Only now is there a container that is this run's, removed by the id the
# engine gave it and never by the name.
__container="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["Id"])' <"${__tmp}/body")"

__code="$(__request POST "/containers/${__container}/start")"
if [ "${__code}" != 204 ]; then
	echo "start ${__name}: ${__code}" >&2
	__body >&2
	exit 1
fi

__died() {
	echo "${__name} never served: $1" >&2
	__request GET "/containers/${__container}/logs?stdout=1&stderr=1&tail=60" >/dev/null || true
	__body >&2
	exit 1
}

__code="$(__request GET "/containers/${__container}/json")"
if [ "${__code}" != 200 ]; then
	__died "the engine says ${__code}"
fi
__port="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["NetworkSettings"]["Ports"]["9200/tcp"][0]["HostPort"])' <"${__tmp}/body")"

# The demo's certificate names `localhost` and `127.0.0.1` and nothing else.
# An engine on this machine is reached by those; one somewhere else is reached
# through a relay on this machine's loopback, so that the tests verify the
# node's certificate against its CA as a deployment would, rather than a
# client told to believe any certificate at all.
__addr="${__host}:${__port}"
if [ "${__host}" != 127.0.0.1 ] && [ "${__host}" != localhost ]; then
	python3 -c '
import socket, sys, threading
host, port = sys.argv[1], int(sys.argv[2])
srv = socket.socket()
srv.bind(("127.0.0.1", 0))
srv.listen(64)
print(srv.getsockname()[1], flush=True)
def pipe(a, b):
    try:
        while True:
            d = a.recv(65536)
            if not d:
                break
            b.sendall(d)
    except OSError:
        pass
    finally:
        for s in (a, b):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
while True:
    c, _ = srv.accept()
    try:
        u = socket.create_connection((host, port), timeout=10)
        u.settimeout(None)
    except OSError:
        c.close()
        continue
    threading.Thread(target=pipe, args=(c, u), daemon=True).start()
    threading.Thread(target=pipe, args=(u, c), daemon=True).start()
' "${__host}" "${__port}" >"${__tmp}/relay" &
	__forward=$!
	for _ in $(seq 1 50); do
		[ -s "${__tmp}/relay" ] && break
		sleep 0.1
	done
	__addr="127.0.0.1:$(head -n1 "${__tmp}/relay")"
fi
__url="https://localhost:${__addr##*:}"

# Until the security plugin has made its index and answers who the admin is,
# and then until a shard can be allocated -- a node that answers can still
# refuse to make an index, which is what the tests do first.
__os() {
	local method="$1" path="$2"
	shift 2
	curl --silent --show-error --insecure --max-time 30 \
		--user "admin:${__admin}" --header 'Content-Type: application/json' \
		--request "${method}" --output "${__tmp}/os" --write-out '%{http_code}' \
		"${__url}${path}" "$@"
}
__deadline=$((SECONDS + 300))
while :; do
	__code="$(__request GET "/containers/${__container}/json")"
	if [ "${__code}" != 200 ]; then
		__died "the engine says ${__code}"
	fi
	__status="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["State"]["Status"])' <"${__tmp}/body")"
	if [ "${__status}" != running ]; then
		__died "it is ${__status}"
	fi
	if [ "$(__os GET /_cluster/health 2>/dev/null || true)" = 200 ]; then
		break
	fi
	if [ "${SECONDS}" -ge "${__deadline}" ]; then
		__died "gave up waiting"
	fi
	sleep 1
done
__code="$(__os PUT "/${__prefix}-probe?wait_for_active_shards=1" --data '{"settings":{"number_of_shards":1,"number_of_replicas":0}}')"
if [ "${__code}" != 200 ]; then
	echo "a first index could not be made: ${__code}" >&2
	cat "${__tmp}/os" >&2
	__died "no shard"
fi
__os DELETE "/${__prefix}-probe" >/dev/null

# The CA the node's certificate chains to, read out of the container.
__code="$(__request GET "/containers/${__container}/archive?path=/usr/share/opensearch/config/root-ca.pem")"
if [ "${__code}" != 200 ]; then
	echo "read the CA: ${__code}" >&2
	exit 1
fi
tar -xOf "${__tmp}/body" root-ca.pem >"${__tmp}/ca.pem"

# The account, with the role docs/guide/search.md gives an operator: bulk
# writes on the cluster, and every action on its own indexes.
__api() {
	local code
	code="$(__os PUT "/_plugins/_security/api/$1" --data "$2")"
	if [ "${code}" != 200 ] && [ "${code}" != 201 ]; then
		echo "make the account: $1: ${code}" >&2
		cat "${__tmp}/os" >&2
		exit 1
	fi
}
__password="Pd9-$(openssl rand -hex 16)"
__api roles/payday "{\"cluster_permissions\":[\"indices:data/write/bulk\"],\"index_permissions\":[{\"index_patterns\":[\"${__prefix}-*\"],\"allowed_actions\":[\"indices_all\"]}]}"
__api internalusers/payday "{\"password\":\"${__password}\",\"backend_roles\":[]}"
__api rolesmapping/payday '{"users":["payday"]}'

export PDTEST_OPENSEARCH="https://payday:${__password}@localhost:${__addr##*:}"
export PDTEST_OPENSEARCH_CA="${__tmp}/ca.pem"
export PDTEST_OPENSEARCH_PREFIX="${__prefix}"
echo "== https://localhost:${__addr##*:}, as payday, on ${__prefix}-*"

# Not `exec`, because the container has to be removed after it.
"$@"
