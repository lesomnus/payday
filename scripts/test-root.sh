#!/usr/bin/env bash
# CI runs these selections in separate checkouts. Doctor tests temporarily
# add invalid schemas to the reference app that the database tests copy.
# Only pdcli is split. Every other package runs on both databases.
# A local scripts/test.sh still runs the whole module in one go.
set -euo pipefail
cd "$(dirname "$0")/.."

# Keep the selection in one place. -run and -skip are complements, so a new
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
		# Do not filter tests in any other package. Run sequentially since
		# the PostgreSQL broker's LISTEN channel is shared across schemas.
		packages=$(go list ./... | grep -vxF github.com/lesomnus/payday/internal/pdcli)
		mapfile -t roots <<< "$packages"
		go test -count=1 -timeout 25m "${roots[@]}"
		select_tests=(-run "$pattern")
		;;
	cli)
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
