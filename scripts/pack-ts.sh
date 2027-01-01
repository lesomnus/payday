#!/usr/bin/env bash
# Pack the page's package, `ts/`, as it is installed.
#
#	npm --prefix ts ci
#	./scripts/pack-ts.sh DIR    # writes DIR/lesomnus-payday-<version>.tgz
#
# `npm pack` in `ts` alone makes a package that installs and is then called
# broken. `ts/package.json` takes `@protobuf-orm/runtime` from a git commit, and
# the package carries the runtime inside it, where it is a version. An app has
# the manifest and the copy and nothing of the commit, so `npm ls --all` and
# `npm sbom` refuse the copy as not what the manifest asks for. The manifest that
# is packed therefore names the version of the copy packed with it.
#
# The one in the repository keeps the commit: it is what `npm ci` installs from,
# and what `TestThePagesRuntimeIsOfTheGeneratorGoModRequires` holds to `go.mod`.
# So it is changed for as long as npm packs, and put back however that ends.
#
# The dependency is renamed rather than dropped: npm bundles only what is also in
# `dependencies`, and without it the runtime is not in the package at all.
set -o errexit
set -o nounset
set -o pipefail

if [ $# -ne 1 ]; then
	echo "usage: $0 DIR" >&2
	exit 2
fi

mkdir -p "$1"
dest="$(cd "$1" && pwd)"
cd "$(dirname "${BASH_SOURCE[0]}")/../ts"

runtime='@protobuf-orm/runtime'
if [ ! -f "node_modules/${runtime}/package.json" ]; then
	echo "ts/node_modules has no ${runtime}: run \`npm --prefix ts ci\` first" >&2
	exit 1
fi
version="$(node -p 'require(`./node_modules/${process.argv[1]}/package.json`).version' "${runtime}")"

kept="$(mktemp)"
cp package.json "${kept}"
# `cat` and not `mv`, so that the file keeps its mode. The signals end in an
# `exit`, so that the trap on it runs once whichever way this ends.
trap 'cat "${kept}" > package.json; rm -f "${kept}"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

npm pkg set "dependencies.${runtime}=${version}"
npm pack --pack-destination "${dest}"
