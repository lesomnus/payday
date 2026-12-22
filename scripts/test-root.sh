#!/usr/bin/env bash
# CI runs these selections in separate checkouts. Doctor tests temporarily
# add invalid schemas to the reference app that the database tests copy.
# A local scripts/test.sh still runs the whole module in one go.
set -euo pipefail
cd "$(dirname "$0")/.."

# Use the test binaries' dependencies so a helper importing pdtest counts
# too. New users of pdtest run on both databases by default. Five packages
# only use its keys, gRPC server or fake search engine. Check those again
# when they start using its database, and also catch a direct environment
# lookup without an import.
module=github.com/lesomnus/payday
# go list may qualify a dependency as "pkg [other.test]".
uses_pdtest=$(go list -test -f '{{if eq .Name "main"}}{{.ImportPath}} {{join .Deps " "}}{{end}}' ./... |
	awk -v db="$module/pdtest" 'index(" " $0 " ", " " db " ") && sub(/\.test$/, "", $1) {print $1}')
grep -Fxq "$module/pdtest" <<< "$uses_pdtest" || { echo "missing pdtest dependency" >&2; exit 1; }

packages=$(go list -f '{{.ImportPath}} {{.Dir}}' ./...)
common=()
both=()
while read -r pkg dir; do
	case "${pkg#"$module"/}" in
		internal/pdcli) continue ;;
		config/witnesslog|config/witnessstore|internal/resourcesearch|internal/searchindex|pderr)
			;;
		*)
			if grep -Fxq "$pkg" <<< "$uses_pdtest"; then
				both+=("$pkg")
				continue
			fi ;;
	esac
	if grep -Eq 'PDTEST_POSTGRES|pdtest\.(DB|Postgres)\b' "$dir"/*.go; then
		both+=("$pkg")
	else
		[[ $? == 1 ]] || exit 1
		common+=("$pkg")
	fi
done <<< "$packages"
(( ${#both[@]} && ${#common[@]} )) || { echo "empty root test selection" >&2; exit 1; }

# Keep the pdcli selection in one place. -run and -skip are complements, so a new
# test always runs. Add it here if its generated code exercises the database.
database=(
	TestASchemaWithNoFileErasesWhatItIsTold
	TestARenumberedAppKeepsItsTrailAndItsAccessRecord
	TestGlobalNotifyGeneratesAndRunsWithoutTenantRecords
	TestGeneratedRows
)
pattern="^($(IFS='|'; echo "${database[*]}"))$"
case "${1:-}" in
	database)
		# Finish these before pdcli. PostgreSQL's LISTEN channel is
		# shared across schemas.
		go test -count=1 -timeout 25m "${both[@]}"
		select_tests=(-run "$pattern")
		;;
	cli)
		go test -count=1 -timeout 25m "${common[@]}"
		select_tests=(-skip "$pattern")
		;;
	*) echo "usage: $0 database|cli" >&2; exit 2 ;;
esac

events=$(mktemp)
trap 'rm -f "$events"' EXIT
if ! go test -count=1 -timeout 25m -json "${select_tests[@]}" ./internal/pdcli >"$events"; then
	jq -jr '.Output // ""' "$events" >&2
	exit 1
fi

# A stale -run expression also exits zero. Require the database cases by
# name, and the page on the CLI runner where protoc-gen-es is installed.
expected=("${database[@]}")
if [[ $1 == cli ]]; then
	expected=(TestThePageNamesAFieldAsProtobufEsDoes)
fi
for name in "${expected[@]}"; do
	jq -se --arg name "$name" 'any(.[]; .Test == $name and .Action == "pass")' "$events" >/dev/null ||
		{ echo "pdcli: $name did not pass" >&2; exit 1; }
done

# Print all timings in the log and the slowest tests in the job summary.
times=$(jq -sr '[.[] | select(.Test and (.Action == "pass" or .Action == "skip"))]
	| sort_by(-.Elapsed)[] | [.Elapsed, .Action, .Test] | @tsv' "$events")
echo "$times"
if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
	{
		echo "### internal/pdcli ($1) — slowest tests in seconds"
		echo '```'
		head -n 15 <<< "$times"
		echo '```'
	} >> "$GITHUB_STEP_SUMMARY"
fi
