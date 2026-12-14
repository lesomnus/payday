#!/usr/bin/env bash
# Everything, which is more than `go test ./...` reaches.
#
# `internal/apptest` is a Go module of its own -- it owns the ent dependency
# payday itself does not have -- so `./...` at the root does not see it. That is
# not a detail: the app is where nearly every claim payday makes is actually
# demonstrated, and a green run at the root while its tests do not compile is a
# green run that means very little.
#
# CI runs this rather than `go test ./...` for that reason.
set -o errexit
set -o pipefail

__root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${__root}"

# Formatting, which `go vet` does not read and so sat wrong for a while. It is
# first because it is the cheapest thing here and the only one whose answer is
# the same on every machine.
echo "== gofmt"
if v="$(gofmt -l . | grep -v node_modules || true)"; [ -n "${v}" ]; then
	echo "not gofmt'd:" >&2
	echo "${v}" >&2
	echo >&2
	echo "    gofmt -w ${v}" >&2
	exit 1
fi

# Apps follow this module's Go dependencies through payday updates. Keep the
# shared Renovate rule in step when go.mod gains or loses a module; payday uses
# the base preset instead, so its own dependency updates remain enabled.
echo "== shared Go dependency preset"
go run ./scripts/renovate-go-common.go -check

# Each module's go.mod, read on its own. go.work makes the five one build, in
# which the highest version any of them asks for wins -- so a go.mod can name
# an old payday, old versions with known vulnerabilities, or no module at all
# for a package it imports, and every build below still passes. An app gets
# payday's go.mod alone, and a scanner reads each one alone; payday's lacked
# protobuf-patch, which `audit` imports, and apptest's named the payday of
# 1 September.
echo "== each go.mod, without go.work"
for m in . internal/apptest internal/apptest/second trail/trailawskms relation/relationspicedb search/searchopensearch; do
	if ! (cd "${__root}/${m}" && GOWORK=off go mod tidy -diff); then
		echo "${m}/go.mod is not what that module builds with on its own:" >&2
		echo >&2
		echo "    (cd ${m} && GOWORK=off go mod tidy)" >&2
		exit 1
	fi
done

# How long one package's tests may take, said here rather than inherited.
# `go test`'s own limit is ten minutes a package, and internal/pdcli takes
# 560 to 725 seconds alone -- most of it real generations of the test app, each
# a buf run, the plugins and a build -- so on a machine doing anything else the
# gate failed for want of time and for nothing a change did. Twice what the
# slowest package takes alone, rounded up, so that a busy machine is not a red
# run and a test that hangs still is one. Before the caller's own flags, so a -timeout
# given to this script is the one that holds. CI's postgres job runs the
# suites apart from this script and says the same.
timeout=25m

echo "== payday"
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

echo "== the app it is tried against"
cd internal/apptest
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

# And the second app, a module of its own so that the test app's generation
# leaves its files alone: two apps in one process, and what one's frame is to
# the other (`docs/guide/packages.md` §3).
echo "== a second app beside it"
cd "${__root}/internal/apptest/second"
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

# And the KMS signer, a module of its own so that the AWS SDK is in no go.mod
# but its own (#52): `./...` at the root does not see it either.
echo "== the KMS signer"
cd "${__root}/trail/trailawskms"
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

# And the SpiceDB adapter, a module of its own for the same reason. Its tests
# against the engine skip here with no PDTEST_SPICEDB, as the app's above do
# (`TestSpiceDB...`, the adapter under its served stack);
# `scripts/with-spicedb.sh` and CI's `spicedb` job are where both run.
echo "== the SpiceDB adapter"
cd "${__root}/relation/relationspicedb"
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

# And the OpenSearch adapter, a module of its own for the same reason. Its
# tests against the engine skip here with no PDTEST_OPENSEARCH, as the app's
# above do (`TestOpenSearch...`); the contract they hold it to is run above
# against pdtest's engine (`internal/searchindex`), and
# `scripts/with-opensearch.sh` and CI's `opensearch` job are where it is run
# against OpenSearch.
echo "== the OpenSearch adapter"
cd "${__root}/search/searchopensearch"
go build ./...
go vet ./...
go test -timeout "${timeout}" "$@" ./...

# And that the app's generated half is what its schema says.
#
# Here rather than only in CI, which is where it was and which is one push too
# late. A generated file that was not regenerated **compiles perfectly and is
# wrong**, so everything above passes while the thing this whole module exists
# to demonstrate is a schema behind -- twice in one afternoon, both times found
# by a red CI run after a green local one.
#
# `--ts` because that is what CI runs, and the check without it passes while
# `ts/gen` is a schema behind. It needs the plugin, so a checkout with no
# `node_modules` is told to install rather than told the TypeScript is fine.
cd "${__root}"
echo "== and its generated half"
if [ ! -x internal/apptest/ts/node_modules/.bin/protoc-gen-es ]; then
	echo "no protoc-gen-es, so the TypeScript half cannot be checked:" >&2
	echo >&2
	echo "    npm ci --prefix internal/apptest/ts" >&2
	exit 1
fi
go tool pd gen --check --ts internal/apptest

# And the second app, linked into the first's process for what two apps in one
# process do to each other (`internal/apptest/second`). It has no page, so no
# TypeScript half.
go tool pd gen --check internal/apptest/second
