#!/usr/bin/env bash
# On each database run the whole app, then repeat the tests that chose a
# file store. A subtest can be the first to make the choice, so rerun its
# whole parent with the same setup. A test that pins its own store never
# consults PDTEST_ASSETS and would exercise the same store twice.
set -euo pipefail
cd "$(dirname "$0")/../internal/apptest"

events=$(mktemp)
trap 'rm -f "$events"' EXIT
run_app() {
	if ! go test -count=1 -timeout 25m -json "$@" >"$events"; then
		jq -jr '.Output // ""' "$events" >&2
		return 1
	fi
	jq -r 'select(.Action == "pass" and .Test == null) | [.Package, .Elapsed] | @tsv' "$events"
}

PDTEST_ASSETS= run_app ./...
# Use test attributes from this run so a newly added caller is included
# automatically. A missing attribute must not turn -run into a green no-op.
names=$(jq -rs '[.[] | select(.Action == "attr" and .Key == "PDTEST_ASSETS" and .Value == "default")
	| .Test | split("/")[0]] | unique | .[]' "$events")
[[ -n $names ]] || { echo "no app test chose a file store" >&2; exit 1; }

echo "== files in the database ($(wc -l <<< "$names") tests)"
pattern="^($(paste -sd '|' <<< "$names"))$"
PDTEST_ASSETS=database run_app -run "$pattern" ./cmd
# Require every selected test to pass and to actually use the database.
jq -es --arg names "$names" '
	[.[] | select(.Action == "pass") | .Test] as $passed |
	[.[] | select(.Action == "attr" and .Key == "PDTEST_ASSETS" and .Value == "database")
		| .Test | split("/")[0]] as $used |
	($names | split("\n")) as $want |
	(($want - $passed) + ($want - $used) | unique) as $missing |
	if $missing == [] then true else error("missing database tests: \($missing)") end
' "$events" >/dev/null
