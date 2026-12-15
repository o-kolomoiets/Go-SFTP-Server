#!/bin/bash
# bench-client, in the client container of the benchmarks (test/bench):
#
#   bench-client time CMD...    runs CMD and prints its wall time in µs
#   bench-client par N CMD...   runs N copies of CMD at once, {i} in an
#                               argument replaced by the copy's number
#                               (1..N), and prints the time until the
#                               last one ends, in µs
#
# Standard output of CMD is dropped. Fails when a copy of CMD fails.
set -euo pipefail

now() { date +%s%N; }

case ${1:-} in
time)
	shift
	start=$(now)
	"$@" >/dev/null
	end=$(now)
	;;
par)
	n=$2
	shift 2
	pids=()
	start=$(now)
	for i in $(seq "$n"); do
		"${@//\{i\}/$i}" >/dev/null &
		pids+=($!)
	done
	failed=0
	for pid in "${pids[@]}"; do wait "$pid" || failed=1; done
	end=$(now)
	[ "$failed" = 0 ] || { echo "bench-client: a copy failed" >&2; exit 1; }
	;;
*)
	echo "usage: bench-client time CMD... | par N CMD..." >&2
	exit 2
	;;
esac
echo $(((end - start) / 1000))
