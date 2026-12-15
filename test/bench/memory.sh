#!/bin/sh
# bench-memory, in a container that shares a server's PID namespace
# (test/bench/compose.yaml):
#
#   bench-memory run PATTERN   samples every 0.1 s the summed RSS and PSS,
#                              in KiB, of the processes whose name matches
#                              the shell pattern PATTERN, and keeps the
#                              peak of each since the last reset
#   bench-memory reset         starts a new peak; returns once it has
#   bench-memory peak          prints the peak RSS and PSS
#   bench-memory now           prints one sample
#
# PSS shares each page among the processes that map it: OpenSSH runs
# several processes per connection, gosftpd one in all. Reading another
# user's smaps_rollup needs CAP_SYS_PTRACE.
set -eu

sample() {
	for d in /proc/[0-9]*; do
		read -r comm 2>/dev/null <"$d/comm" || continue
		# shellcheck disable=SC2254 # PATTERN is a pattern
		case $comm in $PATTERN) cat "$d/smaps_rollup" 2>/dev/null || true ;; esac
	done | awk '/^Rss:/ { r += $2 } /^Pss:/ { p += $2 } END { print r + 0, p + 0 }'
}

case ${1:-} in
run)
	PATTERN=$2
	echo "$PATTERN" >/tmp/pattern
	echo "0 0" >/tmp/peak
	peak_r=0 peak_p=0
	while :; do
		if [ -e /tmp/reset ]; then
			peak_r=0 peak_p=0
			echo "0 0" >/tmp/peak
			rm -f /tmp/reset
		fi
		now=$(sample)
		changed=
		if [ "${now% *}" -gt "$peak_r" ]; then peak_r=${now% *} changed=1; fi
		if [ "${now#* }" -gt "$peak_p" ]; then peak_p=${now#* } changed=1; fi
		if [ -n "$changed" ]; then
			echo "$peak_r $peak_p" >/tmp/peak.new
			mv /tmp/peak.new /tmp/peak
		fi
		sleep 0.1
	done
	;;
reset)
	touch /tmp/reset
	while [ -e /tmp/reset ]; do sleep 0.05; done
	;;
peak)
	cat /tmp/peak
	;;
now)
	PATTERN=$(cat /tmp/pattern)
	sample
	;;
*)
	echo "usage: bench-memory run PATTERN | reset | peak | now" >&2
	exit 2
	;;
esac
