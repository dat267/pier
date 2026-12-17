#!/usr/bin/env bash
# Prints the packages assigned to one shard of a CI job, balancing test work
# across shards by each package's count of top-level Test functions. Packages
# with no tests still get a weight of one so every package lands in a shard.
#
# Usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT
set -euo pipefail

shard=${1:?usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT}
count=${2:?usage: scripts/ci_shard.sh SHARD_INDEX SHARD_COUNT}
if ! [[ $shard =~ ^[0-9]+$ && $count =~ ^[0-9]+$ ]]; then
	echo "ci_shard: shard and count must be non-negative integers" >&2
	exit 2
fi
if (( 10#$shard >= 10#$count )); then
	echo "ci_shard: shard $shard is outside 0..$((10#$count - 1))" >&2
	exit 2
fi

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
	printf '%d\t%s\n' "$tests" "$package" >>"$weights"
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
