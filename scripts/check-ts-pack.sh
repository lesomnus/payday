#!/usr/bin/env bash
# Hold a packed page package to what an app that installs it is told of it.
#
#	./scripts/check-ts-pack.sh TARBALL    # one `scripts/pack-ts.sh` wrote
#
# Its manifest and the runtime it carries have to agree, which an install does
# not ask: one where they differ installs and runs, and fails the app's
# `npm ls --all` and `npm sbom`. So it is installed into an empty project, and
# npm is asked there.
set -o errexit
set -o nounset
set -o pipefail

if [ $# -ne 1 ] || [ ! -f "$1" ]; then
	echo "usage: $0 TARBALL" >&2
	exit 2
fi

tarball="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
app="$(mktemp -d)"
trap 'rm -rf "${app}"' EXIT
cd "${app}"

echo '{"name": "app", "version": "0.0.0", "private": true, "type": "module"}' > package.json

# `@bufbuild/protobuf`, because the runtime requires it of whoever installs it
# and payday's own manifest calls it optional. An app with a page has it.
npm install --ignore-scripts --no-audit --no-fund "${tarball}" '@bufbuild/protobuf@^2'

cat > check.js <<'JS'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

const name = '@protobuf-orm/runtime'
const payday = 'node_modules/@lesomnus/payday'
const runtime = join(payday, 'node_modules', name)

const fail = (why) => {
	console.error(`the packed @lesomnus/payday: ${why}`)
	process.exit(1)
}

// Where the copy is, and not only that one resolves: an npm that took the
// runtime from elsewhere puts it at the top.
if (!existsSync(join(runtime, 'package.json'))) fail(`${name} is not inside it`)

const text = readFileSync(join(payday, 'package.json'), 'utf8')
const held = JSON.parse(readFileSync(join(runtime, 'package.json'), 'utf8'))
const spec = JSON.parse(text).dependencies?.[name]
if (text.includes('github:')) fail(`its manifest takes something from git (${name} is ${spec})`)
if (spec !== held.version) fail(`its manifest asks for ${name} ${spec}, and it carries ${held.version}`)

const files = (v) => (typeof v === 'string' ? [v] : Object.values(v).flatMap(files))
for (const f of files(held.exports)) {
	if (!existsSync(join(runtime, f))) fail(`the ${name} it carries has no ${f}`)
}

// And it is the one payday's own entries find. These two need nothing but what
// is installed here; the queries and the hooks take optional peers besides.
await import('@lesomnus/payday/orm')
await import('@lesomnus/payday/store')
JS
node check.js

npm ls --all
npm sbom --sbom-format cyclonedx > /dev/null

echo "ok: $(basename "${tarball}")"
