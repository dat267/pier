#!/usr/bin/env bash
# Prints the packages assigned to one shard of a CI job. By default it balances
# test work by each package's count of top-level Test functions, which suits the
# isolated job where process startup dominates. The optional "race" mode uses
# measured race-test wall seconds for packages whose runtime is not proportional
# to test count (internal/highlight is exhaustive CPU work, coding has long PTY
# tests) and a test-count estimate for the rest. Packages with no tests still
# get a weight of one so every package lands in a shard.
#
# Usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT [count|race]
set -euo pipefail

shard=${1:?usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT [count|race]}
count=${2:?usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT [count|race]}
mode=${3:-count}
if ! [[ $shard =~ ^[0-9]+$ && $count =~ ^[0-9]+$ ]]; then
	echo "ci_shard: shard and count must be non-negative integers" >&2
	exit 2
fi
if (( 10#$shard >= 10#$count )); then
	echo "ci_shard: shard $shard is outside 0..$((10#$count - 1))" >&2
	exit 2
fi
case "$mode" in
count | race) ;;
*)
	echo "ci_shard: mode must be count or race" >&2
	exit 2
	;;
esac

# Measured on run 52518369738 (race, -count=2). Values are relative work, not
# promises; the heavy packages are split across separate runners so contention
# does not inflate every package in the shard.
declare -A raceSeconds=(
	[coding]=225
	[internal/highlight]=234
	[ai]=74
	[coding/interactive]=61
	[internal/docscheck]=72
	[cmd]=57
	[tui]=54
	[internal/uiblock]=36
	[mcp]=20
	[coding/rpcclient]=16
	[internal/markdown]=15
	[internal/lockcall]=14
	[ai/providers]=3
	[mcp/oauth]=2
	[internal/textwidth]=3
	[internal/goal]=2
	[internal/offloop]=2
	[internal/boundedio]=2
	[internal/jsdiff]=2
	[mcp/protocol]=1
	[internal/whatwgurl]=1
	[internal/leakcheck]=1
)

shopt -s nullglob
weights=$(mktemp)
trap 'rm -f "$weights"' EXIT
while IFS=$'\t' read -r package dir; do
	files=("$dir"/*_test.go)
	tests=0
	if (( ${#files[@]} > 0 )); then
		tests=$(grep -h -E '^func Test' "${files[@]}" | wc -l | tr -d ' ' || true)
	fi
	if (( tests < 1 )); then tests=1; fi
	weight=$tests
	if [[ $mode == race ]]; then
		short=${package#github.com/dat267/pier/}
		if [[ -n ${raceSeconds[$short]:-} ]]; then
			weight=${raceSeconds[$short]}
		else
			weight=$((tests / 8 + 1))
		fi
	fi
	printf '%d\t%s\n' "$weight" "$package" >>"$weights"
done < <(go list -f $'{{.ImportPath}}\t{{.Dir}}' ./...)

load=()
for ((i = 0; i < count; i++)); do load[i]=0; done
assigned=()
while IFS=$'\t' read -r weight package; do
	best=0
	for ((i = 1; i < count; i++)); do
		if (( load[i] < load[best] )); then best=$i; fi
	done
	load[best]=$((load[best] + weight))
	if (( best == 10#$shard )); then assigned+=("$package"); fi
done < <(LC_ALL=C sort -t $'\t' -k1,1nr -k2,2 "$weights")
if (( ${#assigned[@]} > 0 )); then
	printf '%s\n' "${assigned[@]}"
fi
