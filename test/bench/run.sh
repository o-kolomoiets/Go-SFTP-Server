#!/usr/bin/env bash
# The benchmarks of ROADMAP §8.6 (docs/benchmarks.md): OpenSSH's sftp
# client against OpenSSH's internal-sftp and against gosftpd, each server
# with 2 CPUs, its files in memory.
#
#   W1  upload and download of one 1 GiB file, with both ciphers, in three
#       client settings: (a) the defaults, (b) -B 32768 -R 64,
#       (c) -B 261120 -R 64
#   W2  10 000 files of 4 KiB with put -r
#   W3  ls -l of a directory with 100 000 entries
#   W4  32 clients at once, each uploading and then downloading 50 MiB
#
# For each run it records the wall time on the client, the server's CPU
# time (its container's cgroup, through Docker's API) and the peak memory
# of the server's processes (RSS and PSS, sampled every 0.1 s). Runs
# alternate between the servers.
#
# Usage: test/bench/run.sh [OUT]   (default out/bench), from anywhere.
# Writes OUT/results.csv, OUT/summary.md (medians) and OUT/environment.txt.
# Needs docker with compose, Go, curl, jq, python3 and ssh-keygen.
# RUNS (5), WORKLOADS ("w1 w2 w3 w4") and W1_MIB (1024) change the plan;
# KEEP=1 leaves the containers running.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT=$(mkdir -p "${1:-$ROOT/out/bench}" && cd "${1:-$ROOT/out/bench}" && pwd)
RUNS=${RUNS:-5}
WORKLOADS=${WORKLOADS:-w1 w2 w3 w4}
W1_MIB=${W1_MIB:-1024}
SERVERS=(openssh gosftpd)
CIPHERS=(aes128-gcm@openssh.com chacha20-poly1305@openssh.com)
declare -A PORT=([openssh]=22 [gosftpd]=2022)
declare -A DATA=([openssh]=/srv/sftp/data [gosftpd]=/srv/data)
declare -A OPTIONS=([a]="" [b]="-B 32768 -R 64" [c]="-B 261120 -R 64")

for tool in docker go curl jq python3 ssh-keygen; do
	command -v "$tool" >/dev/null || { echo "run.sh: $tool is not installed" >&2; exit 1; }
done

WORK="$(mktemp -d)"
export BENCH_WORK="$WORK" BENCH_BIN="$WORK/bin"
dc() { docker compose -f "$ROOT/test/bench/compose.yaml" "$@"; }
cleanup() {
	# What the containers said, if a step failed: a server that would not
	# start shows only here.
	[ $? = 0 ] || dc logs --no-color --tail 20 >&2 || true
	[ -n "${KEEP:-}" ] || dc down --volumes --timeout 1 >/dev/null 2>&1 || true
	rm -rf "$WORK"
}
trap cleanup EXIT

# The keys are read by the servers' own users.
chmod 755 "$WORK"
mkdir -m 755 "$WORK/keys" "$WORK/bin"
ssh-keygen -q -t ed25519 -N '' -C bench -f "$WORK/keys/id_ed25519"
chmod 644 "$WORK/keys/id_ed25519.pub"
# Built as a release builds it (.goreleaser.yaml).
version="bench-$(git -C "$ROOT" describe --always --dirty 2>/dev/null || echo unknown)"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath \
	-ldflags "-s -w -X github.com/o-kolomoiets/go-sftp-server/internal/version.Version=$version" \
	-o "$WORK/bin/gosftpd" ./cmd/gosftpd)

dc build --quiet
dc --progress quiet up --detach --wait
declare -A CID
for s in "${SERVERS[@]}"; do CID[$s]=$(dc ps --quiet "$s"); done
SOCK=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
SOCK=${SOCK#unix://}

# cpu_us SERVER: the CPU time its container has used, in µs.
cpu_us() {
	curl -sf --unix-socket "$SOCK" \
		"http://docker/containers/${CID[$1]}/stats?stream=false&one-shot=true" |
		jq '.cpu_stats.cpu_usage.total_usage / 1000 | floor'
}

# sftp_args SERVER CIPHER OPTIONS BATCH: sets SFTP to the client command.
sftp_args() {
	# shellcheck disable=SC2206 # OPTIONS are words
	SFTP=(sftp -q -b "$4" -i /keys/id_ed25519 -o BatchMode=yes
		-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
		-o LogLevel=ERROR -o HostKeyAlgorithms=ssh-ed25519
		-c "$2" $3 -P "${PORT[$1]}" "bench@$1")
}

client() { dc exec -T client "$@"; }
on_server() { dc exec -T --user 1000 "$1" sh -c "$2"; }
batch() { printf '%s\n' "$2" | client sh -c "cat >$1"; }

CSV="$OUT/results.csv"
echo "workload,server,cipher,options,direction,run,bytes,files,seconds,mib_per_s,server_cpu_s,peak_rss_kib,peak_pss_kib" >"$CSV"

# measure WORKLOAD SERVER CIPHER OPTIONS DIRECTION RUN BYTES FILES -- CMD...:
# runs CMD through bench-client and records one row.
measure() {
	local w=$1 s=$2 cipher=$3 opt=$4 dir=$5 run=$6 bytes=$7 files=$8
	shift 9
	local c0 c1 us rss pss
	dc exec -T "$s-memory" bench-memory reset
	c0=$(cpu_us "$s")
	us=$(client bench-client "$@")
	c1=$(cpu_us "$s")
	read -r rss pss < <(dc exec -T "$s-memory" bench-memory peak)
	awk -v w="$w" -v s="$s" -v c="$cipher" -v o="$opt" -v d="$dir" -v r="$run" \
		-v b="$bytes" -v f="$files" -v us="$us" -v c0="$c0" -v c1="$c1" -v rss="$rss" -v pss="$pss" \
		'BEGIN {
			sec = us / 1e6; rate = b > 0 ? sprintf("%.1f", b / 1048576 / sec) : ""
			printf "%s,%s,%s,%s,%s,%s,%s,%s,%.3f,%s,%.3f,%s,%s\n", w, s, c, o, d, r, b, f, sec, rate, (c1 - c0) / 1e6, rss, pss
		}' | tee -a "$CSV" >&2
}

# idle WHEN: the servers' memory with no connection.
idle() {
	local s rss pss
	for s in "${SERVERS[@]}"; do
		sleep 1
		read -r rss pss < <(dc exec -T "$s-memory" bench-memory now)
		echo "idle,$s,,,$1,,,,,,,$rss,$pss" | tee -a "$CSV" >&2
	done
}

# Wait for both servers, and say what is measured.
batch /work/pwd pwd
for s in "${SERVERS[@]}"; do
	sftp_args "$s" "${CIPHERS[0]}" "" /work/pwd
	for i in $(seq 50); do
		client "${SFTP[@]}" >/dev/null 2>&1 && break
		[ "$i" = 50 ] && { echo "run.sh: $s does not answer" >&2; dc logs "$s" >&2; exit 1; }
		sleep 0.2
	done
done
idle start
# shellcheck disable=SC2016 # dpkg-query's format, not the shell's
{
	echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "gosftpd: $version, $(go version)"
	echo "openssh-server: $(dc exec -T openssh dpkg-query -W -f '${Version}' openssh-server)"
	echo "openssh-client: $(client dpkg-query -W -f '${Version}' openssh-client)"
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//'), $(nproc) CPUs"
	echo "memory: $(awk '/MemTotal/ { printf "%.1f GiB", $2 / 1048576 }' /proc/meminfo)"
	echo "kernel: $(uname -sr)"
	echo "docker: $(docker version --format '{{.Server.Version}}'), cgroup v$(docker info --format '{{.CgroupVersion}}')"
	echo "runs: $RUNS, workloads: $WORKLOADS, W1 file: $W1_MIB MiB"
} | tee "$OUT/environment.txt" >&2

for w in $WORKLOADS; do
	case $w in
	w1)
		client sh -c "head -c $((W1_MIB << 20)) /dev/urandom >/work/w1.bin"
		batch /work/w1-put 'put /work/w1.bin w1.bin'
		batch /work/w1-get 'get w1.bin /dev/null'
		for cipher in "${CIPHERS[@]}"; do
			for v in a b c; do
				for run in $(seq "$RUNS"); do
					for s in "${SERVERS[@]}"; do
						sftp_args "$s" "$cipher" "${OPTIONS[$v]}" /work/w1-put
						measure w1 "$s" "$cipher" "$v" up "$run" $((W1_MIB << 20)) 1 -- time "${SFTP[@]}"
						sftp_args "$s" "$cipher" "${OPTIONS[$v]}" /work/w1-get
						measure w1 "$s" "$cipher" "$v" down "$run" $((W1_MIB << 20)) 1 -- time "${SFTP[@]}"
						on_server "$s" "rm -f ${DATA[$s]}/w1.bin"
					done
				done
			done
		done
		client rm -f /work/w1.bin
		;;
	w2)
		client sh -c 'mkdir /work/w2 && cd /work/w2 && head -c 40960000 /dev/urandom | split -a 4 -d -b 4096 - f'
		batch /work/w2-put 'put -r /work/w2 w2'
		for run in $(seq "$RUNS"); do
			for s in "${SERVERS[@]}"; do
				sftp_args "$s" "${CIPHERS[0]}" "" /work/w2-put
				measure w2 "$s" "${CIPHERS[0]}" a up "$run" 40960000 10000 -- time "${SFTP[@]}"
				on_server "$s" "rm -rf ${DATA[$s]}/w2"
			done
		done
		client rm -rf /work/w2
		;;
	w3)
		batch /work/w3-ls 'ls -l w3'
		for s in "${SERVERS[@]}"; do
			on_server "$s" "mkdir ${DATA[$s]}/w3 && cd ${DATA[$s]}/w3 && seq -f f%06g 100000 | xargs touch"
		done
		for run in $(seq "$RUNS"); do
			for s in "${SERVERS[@]}"; do
				sftp_args "$s" "${CIPHERS[0]}" "" /work/w3-ls
				measure w3 "$s" "${CIPHERS[0]}" a list "$run" 0 100000 -- time "${SFTP[@]}"
			done
		done
		for s in "${SERVERS[@]}"; do on_server "$s" "rm -rf ${DATA[$s]}/w3"; done
		;;
	w4)
		# shellcheck disable=SC2016 # run by the client's shell
		client sh -c 'head -c 52428800 /dev/urandom >/work/w4.bin && for i in $(seq 32); do
			echo "put /work/w4.bin w4-$i.bin" >/work/w4-put-$i
			echo "get w4-$i.bin /dev/null" >/work/w4-get-$i
		done'
		for run in $(seq "$RUNS"); do
			for s in "${SERVERS[@]}"; do
				sftp_args "$s" "${CIPHERS[0]}" "" '/work/w4-put-{i}'
				measure w4 "$s" "${CIPHERS[0]}" a up "$run" $((32 * 52428800)) 32 -- par 32 "${SFTP[@]}"
				sftp_args "$s" "${CIPHERS[0]}" "" '/work/w4-get-{i}'
				measure w4 "$s" "${CIPHERS[0]}" a down "$run" $((32 * 52428800)) 32 -- par 32 "${SFTP[@]}"
				on_server "$s" "rm -f ${DATA[$s]}/w4-*.bin"
			done
		done
		client sh -c 'rm -f /work/w4*'
		;;
	*)
		echo "run.sh: unknown workload $w" >&2
		exit 2
		;;
	esac
done
idle end

python3 -I "$ROOT/test/bench/summary.py" "$CSV" >"$OUT/summary.md"
cat "$OUT/summary.md"
