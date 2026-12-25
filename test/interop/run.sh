#!/usr/bin/env bash
# Interop test: real OpenSSH sftp, scp and ssh clients against a freshly
# built gosftpd. Usage: test/interop/run.sh (from anywhere). Needs bash,
# openssh-client, jq and Go. KEEP_WORK=1 keeps the work directory for
# inspection.
#
# paramiko, rclone, lftp and PuTTY are tested when available (PYTHON with
# paramiko, RCLONE; lftp, psftp and puttygen in PATH), and so are HAProxy and
# nginx with its stream module as PROXY protocol load balancers;
# REQUIRE_CLIENTS=1 makes a missing one a failure.
#
# On Linux every server applies Landlock (ADR 0011), so each layout below
# keeps what a reload reads in a directory of its own (docs/security.md).
# A kernel without Landlock skips the Landlock checks; REQUIRE_LANDLOCK=1
# makes that a failure.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
PIDS=()
FAILED=0

cleanup() {
	for pid in "${PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
	wait 2>/dev/null || true
	[ -n "${KEEP_WORK:-}" ] || rm -rf "$WORK"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; FAILED=1; }
pass() { echo "ok:   $*"; }
missing() { # missing CLIENT: skip, or fail with REQUIRE_CLIENTS=1
	if [ -n "${REQUIRE_CLIENTS:-}" ]; then fail "$1 is not installed"; else echo "skip: $1 is not installed"; fi
}
# free_port VAR: sets VAR to a port that nothing listens on and that was not
# handed out before. The system takes the ports from 32768 on for outgoing
# connections, so one of those could be in use a moment later.
used_ports=" "
free_port() {
	local p
	while :; do
		p=$((20000 + RANDOM % 12000))
		case "$used_ports" in *" $p "*) continue ;; esac
		(exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null || break
	done
	used_ports+="$p "
	printf -v "$1" %s "$p"
}
PYTHON=${PYTHON:-python3}
RCLONE=${RCLONE:-rclone}

# With GOCOVERDIR set, the binary records coverage there (ROADMAP §8.5), in
# the atomic mode that unit tests with -race use, so that both merge.
COVER=()
if [ -n "${GOCOVERDIR:-}" ]; then COVER=(-cover -covermode=atomic -coverpkg=./...); fi
# Without cgo, as the release binaries are: Landlock then reaches every
# thread through syscall.AllThreadsSyscall.
(cd "$ROOT" && CGO_ENABLED=0 go build "${COVER[@]}" -o "$WORK/gosftpd" ./cmd/gosftpd)
# gosftpd refuses to run as root; containers often are root.
ROOT_FLAG=()
if [ "$(id -u)" = 0 ]; then ROOT_FLAG=(--allow-root); fi
ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
mkdir -p "$WORK/local"
head -c 3000000 /dev/urandom >"$WORK/local/upload.bin"
printf 'short' >"$WORK/local/short.txt"
touch -d '2020-01-02 03:04:05' "$WORK/local/upload.bin"

# landlock_logged NAME LOG [WANT]: the server's log says that Landlock was
# applied, or WANT. It waits for the line: the listeners accept before
# the sandbox step has logged.
landlock_logged() {
	local name=$1 log=$2 want=${3:-landlock: ABI v[2-5] applied}
	for _ in $(seq 100); do
		grep -q 'landlock: \(ABI v[0-9]* applied\|not applied\|not available\|failed\)' "$log" && break
		sleep 0.1
	done
	if grep -q "$want" "$log"; then
		pass "$name: $(grep -o "$want" "$log" | head -n 1)"
	elif [ -z "${REQUIRE_LANDLOCK:-}" ] && grep -q 'landlock: not available' "$log"; then
		echo "skip: $name: $(grep -o 'landlock: not available.*' "$log" | head -n 1)"
	else
		fail "$name: no \"$want\" in the log: $(grep landlock "$log" | head -n 3)"
	fi
}

# start_server NAME POLICY: serves $WORK/NAME on a free port, sets PORT.
# The audit log has a directory of its own, so that it can be rotated by
# rename under Landlock.
start_server() {
	local name=$1
	mkdir -p "$WORK/$name/share" "$WORK/$name/outside" "$WORK/$name/state" "$WORK/$name/audit"
	printf 'original content that is longer than the upload\n' >"$WORK/$name/share/a.txt"
	printf 'secret\n' >"$WORK/$name/outside/secret.txt"
	ln -s ../outside "$WORK/$name/share/evil"
	free_port PORT
	run_server "$@"
	landlock_logged "$name" "$WORK/$name/server.log"
	"$WORK/gosftpd" hostkey show --state-dir "$WORK/$name/state" --known-hosts "127.0.0.1:$PORT" |
		tail -n 1 >"$WORK/$name/known_hosts"
	OPTS=(-o "UserKnownHostsFile=$WORK/$name/known_hosts" -o StrictHostKeyChecking=yes
		-o IdentitiesOnly=yes -o BatchMode=yes -i "$WORK/id_ed25519")
}

# run_server NAME POLICY: runs the server that start_server prepared, on
# PORT, and waits until it accepts.
run_server() {
	local name=$1 policy=$2
	"$WORK/gosftpd" serve --dir "$WORK/$name/share" --on-conflict "$policy" \
		--authorized-keys "$WORK/id_ed25519.pub" --state-dir "$WORK/$name/state" \
		--listen "127.0.0.1:$PORT" --audit-output "$WORK/$name/audit/audit.jsonl" "${ROOT_FLAG[@]}" \
		2>>"$WORK/$name/server.log" &
	PIDS+=($!)
	for _ in $(seq 100); do
		if (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null; then break; fi
		sleep 0.1
	done
}

# wait_size FILE BYTES: until FILE has that many, at most 10 s.
wait_size() {
	for _ in $(seq 100); do
		if [ -e "$1" ] && [ "$(stat -c %s "$1")" -ge "$2" ]; then return; fi
		sleep 0.1
	done
}

# --- on_conflict=rename: sftp batch -------------------------------------
start_server rename rename
S="$WORK/rename/share"
cat >"$WORK/basic.batch" <<BATCH
pwd
ls
put $WORK/local/upload.bin upload.bin
get upload.bin $WORK/local/download.bin
put $WORK/local/upload.bin a.txt
put -p $WORK/local/upload.bin a.txt
mkdir dir
rename upload.bin dir/moved.bin
ls dir
rm dir/moved.bin
rmdir dir
-get evil/secret.txt $WORK/local/stolen.txt
-reput $WORK/local/short.txt a.txt
-ln -s /etc etc
-ln a.txt hard
BATCH
if sftp -P "$PORT" "${OPTS[@]}" -b "$WORK/basic.batch" alice@127.0.0.1 >"$WORK/transcript.txt" 2>&1; then
	pass "sftp -b basic.batch"
else
	fail "sftp -b basic.batch"; cat "$WORK/transcript.txt" >&2
fi
cmp -s "$WORK/local/upload.bin" "$WORK/local/download.bin" && pass "get returns the uploaded bytes" || fail "download differs"
[ "$(head -c 16 "$S/a.txt")" = "original content" ] && pass "original kept on conflict" || fail "original changed"
cmp -s "$WORK/local/upload.bin" "$S/a (1).txt" && pass "conflict upload went to 'a (1).txt'" || fail "'a (1).txt' missing or wrong"
[ "$(stat -c %Y "$S/a (2).txt")" = "$(stat -c %Y "$WORK/local/upload.bin")" ] &&
	pass "put -p sets mtime on the copy" || fail "put -p mtime not applied to the copy"
[ ! -e "$WORK/local/stolen.txt" ] && pass "symlink escape refused" || fail "file read through a symlink escape"
[ ! -e "$S/a (3).txt" ] && pass "reput refused without creating files" || fail "reput created a file"
[ ! -e "$S/etc" ] && [ ! -e "$S/hard" ] && pass "ln and ln -s refused" || fail "link created"
if grep -qF -e "$S" -e "$WORK/rename/outside" "$WORK/transcript.txt"; then
	fail "host path leaked to the client"; grep -F -e "$S" -e "$WORK/rename/outside" "$WORK/transcript.txt" >&2
else
	pass "no host paths in client output"
fi

# --- scp ----------------------------------------------------------------
scp -q -P "$PORT" "${OPTS[@]}" "$WORK/local/upload.bin" alice@127.0.0.1:scp.bin && pass "scp put exits 0" || fail "scp put"
scp -q -P "$PORT" "${OPTS[@]}" alice@127.0.0.1:scp.bin "$WORK/local/scp-down.bin" && pass "scp get exits 0" || fail "scp get"
cmp -s "$WORK/local/upload.bin" "$WORK/local/scp-down.bin" && pass "scp round trip" || fail "scp round trip differs"

# --- no shell, no exec ----------------------------------------------------
if ssh -p "$PORT" "${OPTS[@]}" alice@127.0.0.1 id >/dev/null 2>&1; then fail "exec allowed"; else pass "exec refused"; fi

# --- audit ----------------------------------------------------------------
A="$WORK/rename/audit"
for ev in conn.accept auth.success session.start fs.upload fs.download fs.rename fs.denied session.end; do
	grep -q "\"event\":\"$ev\"" "$A/audit.jsonl" && pass "audit has $ev" || fail "audit lacks $ev"
done

# --- an upload that breaks off: only its user can complete it -------------
# (ADR 0015; the user does so below, once the server was restarted)
echo "put $WORK/local/upload.bin cut.bin" >"$WORK/cut.batch"
echo "reput $WORK/local/upload.bin cut.bin" >"$WORK/reput.batch"
sftp -l 8000 -P "$PORT" "${OPTS[@]}" -b "$WORK/cut.batch" alice@127.0.0.1 >/dev/null 2>&1 & # 1 MB/s
CUT_PID=$!
for _ in $(seq 100); do
	if [ "$(stat -c %s "$S/cut.bin" 2>/dev/null || echo 0)" -ge 300000 ]; then break; fi
	sleep 0.1
done
kill -KILL "$CUT_PID" && wait "$CUT_PID" 2>/dev/null || true
for _ in $(seq 100); do
	if grep -q '"event":"fs.upload".*"path":"/cut.bin".*"result":"aborted"' "$A/audit.jsonl"; then break; fi
	sleep 0.1
done
CUT=$(stat -c %s "$S/cut.bin")
[ "$CUT" -ge 300000 ] && [ "$CUT" -lt 3000000 ] && pass "an upload broke off after $CUT bytes" || fail "cut.bin has $CUT bytes"
if sftp -P "$PORT" "${OPTS[@]}" -b "$WORK/reput.batch" bob@127.0.0.1 >"$WORK/reput.out" 2>&1; then
	fail "bob completed alice's upload"
else
	grep -q 'Permission denied' "$WORK/reput.out" && [ "$(stat -c %s "$S/cut.bin")" = "$CUT" ] &&
		grep -q '"reason":"only your own unfinished uploads can be resumed"' "$A/audit.jsonl" &&
		pass "another user cannot continue it" || fail "reput by another user: $(cat "$WORK/reput.out")"
fi

# --- signals: HUP reloads and reopens the audit log, TERM exits cleanly ----
RENAME_PID=${PIDS[0]}
mv "$A/audit.jsonl" "$A/audit.jsonl.1" # as logrotate does
kill -HUP "$RENAME_PID"
for _ in $(seq 100); do
	if grep -q '"event":"server.reload"' "$A/audit.jsonl" 2>/dev/null; then break; fi
	sleep 0.1
done
kill -0 "$RENAME_PID" 2>/dev/null && pass "SIGHUP does not stop the server" || fail "SIGHUP stopped the server"
grep -q '"event":"server.reload".*"result":"ok"' "$A/audit.jsonl" 2>/dev/null &&
	pass "SIGHUP reloads and reopens the audit log" || fail "no server.reload in the reopened audit log"
kill -TERM "$RENAME_PID"
if wait "$RENAME_PID"; then pass "SIGTERM exits 0"; else fail "SIGTERM exit code $?"; fi
grep -q '"event":"server.stop"' "$A/audit.jsonl" && pass "audit has server.stop" || fail "audit lacks server.stop"

run_server rename rename
sftp -P "$PORT" "${OPTS[@]}" -b "$WORK/reput.batch" alice@127.0.0.1 >"$WORK/reput.out" 2>&1 && cmp -s "$WORK/local/upload.bin" "$S/cut.bin" &&
	pass "its user completes it after a restart of the server" || fail "reput after a restart: $(cat "$WORK/reput.out")"

# The same after a crash of the server. What it stored may then have a gap,
# as the writes of an upload run in parallel: sftp has looked at the size
# before, and is told to resume once more.
printf 'put %s crash.bin\n' "$WORK/local/upload.bin" >"$WORK/crash.batch"
printf 'reput %s crash.bin\n' "$WORK/local/upload.bin" >"$WORK/crash-reput.batch"
sftp -l 8000 -P "$PORT" "${OPTS[@]}" -b "$WORK/crash.batch" alice@127.0.0.1 >/dev/null 2>&1 &
SFTP_PID=$!
wait_size "$S/crash.bin" 600000
kill -9 "${PIDS[-1]}"; wait "${PIDS[-1]}" 2>/dev/null || true
wait "$SFTP_PID" 2>/dev/null || true
size=$(stat -c %s "$S/crash.bin")
[ "$size" -gt 0 ] && [ "$size" -lt 3000000 ] || fail "crash: the piece has $size bytes"
run_server rename rename
{ sftp -P "$PORT" "${OPTS[@]}" -b "$WORK/crash-reput.batch" alice@127.0.0.1 ||
	sftp -P "$PORT" "${OPTS[@]}" -b "$WORK/crash-reput.batch" alice@127.0.0.1; } >"$WORK/reput.out" 2>&1 &&
	cmp -s "$WORK/local/upload.bin" "$S/crash.bin" &&
	pass "its user completes an upload that a kill -9 of the server cut" || fail "reput after a crash: $(cat "$WORK/reput.out")"
kill -TERM "${PIDS[-1]}"

# --- on_conflict=overwrite: scp over a longer file must not keep its tail --
start_server overwrite overwrite
scp -q -P "$PORT" "${OPTS[@]}" "$WORK/local/short.txt" alice@127.0.0.1:a.txt && pass "scp overwrite exits 0" || fail "scp overwrite"
cmp -s "$WORK/local/short.txt" "$WORK/overwrite/share/a.txt" &&
	pass "scp overwrite gives an identical file" || fail "scp overwrite left stale bytes: $(od -c "$WORK/overwrite/share/a.txt" | head -3)"

# --- configuration file: users with read, upload and full access ----------
# The configuration, users.d, the CA file and the revocation list live in
# $CE, a directory of their own (ADR 0011): under Landlock its rule covers
# the files that sed -i, user add --write and the steps below replace or
# add. Scratch files and server.log stay in $C.
C="$WORK/cfg"
CE="$C/etc"
mkdir -p "$C/public" "$C/inbox" "$C/state" "$CE/users.d"
printf 'public file\n' >"$C/public/readme.txt"
printf 'existing report\n' >"$C/inbox/report.txt"
printf 'existing document\n' >"$C/inbox/doc.bin"
for u in reader partner admin; do ssh-keygen -q -t ed25519 -N '' -C "$u" -f "$WORK/id_$u"; done
COURIER_PASSWORD='correct horse battery staple'
COURIER_HASH=$(printf '%s\n' "$COURIER_PASSWORD" | "$WORK/gosftpd" user hash-password --stdin)
printf '#!/bin/sh\necho "%s"\n' "$COURIER_PASSWORD" >"$WORK/askpass"; chmod 700 "$WORK/askpass"
free_port PORT
free_port MPORT # the admin listener
cat >"$CE/gosftpd.toml" <<TOML
config_version = 1
include = ["users.d/*.toml"]

[server]
listen = ["127.0.0.1:$PORT"]
host_keys = ["$C/state/host_key"]
host_key_auto_generate = true

[mounts.public]
path = "$C/public"
read_only = true

[mounts.inbox]
path = "$C/inbox"

[mounts.home]
path = "$C/home/{user}"
create = true

[mounts.synced]
path = "$C/synced"
create = true
on_conflict = "version"
versions = { keep = 3 }

[mounts.atomic]
path = "$C/atomic"
create = true
atomic_uploads = true

[users.reader]
authorized_keys = ["$(cat "$WORK/id_reader.pub")"]
access = { public = "read" }

[users.partner]
authorized_keys_file = "$WORK/id_partner.pub"
access = { inbox = "upload" }

[users.admin]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { public = "read", inbox = "full", home = "full", synced = "full", atomic = "full" }

[users.courier]
password_hash = "$COURIER_HASH"
access = { inbox = "upload" }

[auth]
methods = ["publickey", "password"]

[audit]
output = "$C/audit.jsonl"

[metrics]
listen = "127.0.0.1:$MPORT"
TOML
chmod 600 "$CE/gosftpd.toml"
"$WORK/gosftpd" config validate --check-fs --config "$CE/gosftpd.toml" >/dev/null && pass "config validate --check-fs" || fail "config validate"
sed 's/^read_only = true/read_onyl = true/' "$CE/gosftpd.toml" >"$C/typo.toml"; chmod 600 "$C/typo.toml"
set +e; "$WORK/gosftpd" config validate --config "$C/typo.toml" 2>"$C/typo.err" >/dev/null; code=$?; set -e
[ "$code" = 2 ] && grep -q 'unknown key mounts.public.read_onyl' "$C/typo.err" &&
	pass "typo in a key: exit 2 naming the key" || fail "typo: exit $code: $(cat "$C/typo.err")"

"$WORK/gosftpd" serve --config "$CE/gosftpd.toml" "${ROOT_FLAG[@]}" 2>"$C/server.log" &
CFG_PID=$!
PIDS+=("$CFG_PID")
for _ in $(seq 100); do
	if (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null; then break; fi
	sleep 0.1
done
landlock_logged config "$C/server.log"
"$WORK/gosftpd" hostkey show --host-key "$C/state/host_key" --known-hosts "127.0.0.1:$PORT" | tail -n 1 >"$C/known_hosts"
as() { # as USER: sftp/scp options for USER
	echo -o "UserKnownHostsFile=$C/known_hosts" -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes -i "$WORK/id_$1"
}

# aborted PATH: waits until the audit log has the broken upload of PATH.
aborted() {
	for _ in $(seq 100); do
		if grep -q "\"event\":\"fs.upload\".*\"path\":\"$1\".*\"result\":\"aborted\"" "$C/audit.jsonl"; then return; fi
		sleep 0.1
	done
	fail "no aborted upload of $1 in the audit log"
}

# reader: the only mount is "/", downloads work, uploads do not.
cat >"$C/reader.batch" <<BATCH
get readme.txt $C/readme.got
-put $WORK/local/short.txt new.txt
BATCH
# shellcheck disable=SC2046
sftp -P "$PORT" $(as reader) -b "$C/reader.batch" reader@127.0.0.1 >"$C/reader.out" 2>&1 && pass "reader: sftp batch" || { fail "reader batch"; cat "$C/reader.out" >&2; }
cmp -s "$C/public/readme.txt" "$C/readme.got" && pass "reader: download" || fail "reader: download"
[ ! -e "$C/public/new.txt" ] && grep -q 'Permission denied' "$C/reader.out" && pass "reader: upload denied" || fail "reader: upload not denied"
# limits@openssh.com (ADR 0004): sftp, from OpenSSH 8.6, sizes its requests
# by the answer: writes of 261 120 bytes, reads of 32 KiB.
echo "get readme.txt /dev/null" >"$C/limits.batch"
# shellcheck disable=SC2046
sftp -vvv -P "$PORT" $(as reader) -b "$C/limits.batch" reader@127.0.0.1 >"$C/limits.out" 2>&1 || true
grep -q 'buffer sizes 261120 / 32768; using 261120 / 32768' "$C/limits.out" && pass "sftp sizes its requests by limits@openssh.com" ||
	fail "limits@openssh.com: $(grep -E 'limits|buffer sizes' "$C/limits.out")"

# partner (upload): new files and renamed copies, no download, no delete.
head -c 1000000 "$WORK/local/upload.bin" >"$WORK/local/half.bin"
cat >"$C/partner.batch" <<BATCH
put $WORK/local/short.txt new.txt
put $WORK/local/short.txt report.txt
-get report.txt $C/report.got
-rm report.txt
put $WORK/local/half.bin part.bin
reput $WORK/local/upload.bin part.bin
put $WORK/local/half.bin doc.bin
reput $WORK/local/upload.bin doc.bin
df -h
ls -l
BATCH
# shellcheck disable=SC2046
sftp -P "$PORT" $(as partner) -b "$C/partner.batch" partner@127.0.0.1 >"$C/partner.out" 2>&1 && pass "partner: sftp batch" || { fail "partner batch"; cat "$C/partner.out" >&2; }
cmp -s "$WORK/local/short.txt" "$C/inbox/new.txt" && pass "partner: upload" || fail "partner: upload"
grep -q 'existing report' "$C/inbox/report.txt" && cmp -s "$WORK/local/short.txt" "$C/inbox/report (1).txt" &&
	pass "partner: conflict kept the original" || fail "partner: conflict"
[ ! -e "$C/report.got" ] && [ -e "$C/inbox/report.txt" ] && pass "partner: download and delete denied" || fail "partner: read or delete allowed"
cmp -s "$WORK/local/upload.bin" "$C/inbox/part.bin" && pass "partner: reput completes a partial upload" || fail "partner: reput result differs"
cmp -s "$WORK/local/upload.bin" "$C/inbox/doc (1).bin" && grep -qx 'existing document' "$C/inbox/doc.bin" &&
	pass "partner: reput after a renamed put completes the copy" || fail "partner: reput after a renamed put: $(ls -l "$C/inbox")"
grep -q 'Avail' "$C/partner.out" && pass "df -h works (statvfs)" || fail "df -h: $(grep -A2 'df -h' "$C/partner.out")"
grep -Eq ' partner +partner ' "$C/partner.out" && ! grep -q " $(id -un) " "$C/partner.out" &&
	pass "ls -l shows virtual owners" || fail "ls -l owners: $(grep -A3 'ls -l' "$C/partner.out")"
# DoD M2: scp into an upload mount works without error messages (FSETSTAT size).
# shellcheck disable=SC2046
if scp -q -P "$PORT" $(as partner) "$WORK/local/upload.bin" partner@127.0.0.1:report.txt 2>"$C/scp.err" && [ ! -s "$C/scp.err" ]; then
	pass "partner: scp exits 0 without messages"
else
	fail "partner: scp: $(cat "$C/scp.err")"
fi
cmp -s "$WORK/local/upload.bin" "$C/inbox/report (2).txt" && pass "partner: scp went to a copy" || fail "partner: scp copy"

# admin: several mounts under /, a personal home created on login.
cat >"$C/admin.batch" <<BATCH
ls /
put $WORK/local/short.txt /home/notes.txt
rm /inbox/new.txt
BATCH
# shellcheck disable=SC2046
sftp -P "$PORT" $(as admin) -b "$C/admin.batch" admin@127.0.0.1 >"$C/admin.out" 2>&1 && pass "admin: sftp batch" || { fail "admin batch"; cat "$C/admin.out" >&2; }
grep -q 'home' "$C/admin.out" && grep -q 'inbox' "$C/admin.out" && grep -q 'public' "$C/admin.out" && pass "admin: sees the mounts" || fail "admin: mounts"
cmp -s "$WORK/local/short.txt" "$C/home/admin/notes.txt" && pass "admin: home created" || fail "admin: home"
[ ! -e "$C/inbox/new.txt" ] && pass "admin: delete" || fail "admin: delete"

# on_conflict=version: the replaced file is kept in the unlisted .versions.
cat >"$C/versions.batch" <<BATCH
put $WORK/local/short.txt /synced/doc.txt
put $WORK/local/upload.bin /synced/doc.txt
ls -a /synced
ls /synced/.versions/doc.txt
-rm /synced/.versions/doc.txt/*
BATCH
# shellcheck disable=SC2046
sftp -P "$PORT" $(as admin) -b "$C/versions.batch" admin@127.0.0.1 >"$C/versions.out" 2>&1 && pass "version: sftp batch" || { fail "version batch"; cat "$C/versions.out" >&2; }
VERSIONS=("$C"/synced/.versions/doc.txt/doc.*.txt)
cmp -s "$WORK/local/upload.bin" "$C/synced/doc.txt" && [ "${#VERSIONS[@]}" = 1 ] && cmp -s "$WORK/local/short.txt" "${VERSIONS[0]}" &&
	pass "version: new content under the name, old one kept" || fail "version: $(ls -laR "$C/synced")"
! grep -q '\.versions$' "$C/versions.out" && grep -q "$(basename "${VERSIONS[0]}")" "$C/versions.out" &&
	pass "version: .versions unlisted but readable by path" || fail "version listing: $(cat "$C/versions.out")"
grep -q 'Permission denied' "$C/versions.out" && [ -e "${VERSIONS[0]}" ] && pass "version: versions cannot be deleted" || fail "version: delete in .versions"
grep -q '"conflict":"versioned".*"version_path":"/synced/.versions/doc.txt/doc\.' "$C/audit.jsonl" &&
	pass "version: audit has version_path" || fail "version: audit lacks version_path"

# atomic_uploads: a client killed mid-upload leaves nothing under the name.
printf 'put %s /atomic/big.bin\n' "$WORK/local/upload.bin" >"$C/atomic.batch"
# shellcheck disable=SC2046
sftp -l 400 -P "$PORT" $(as admin) -b "$C/atomic.batch" admin@127.0.0.1 >/dev/null 2>&1 &
SFTP_PID=$!
temp_files() { compgen -G "$C/atomic/.gosftpd-*.part" >/dev/null; }
for _ in $(seq 100); do temp_files && break; sleep 0.1; done
if temp_files && [ ! -e "$C/atomic/big.bin" ]; then pass "atomic: upload in a hidden temporary file"; else fail "atomic: no temporary file: $(ls -la "$C/atomic")"; fi
kill -9 "$SFTP_PID"; wait "$SFTP_PID" 2>/dev/null || true
for _ in $(seq 100); do temp_files || break; sleep 0.1; done
if ! temp_files && [ ! -e "$C/atomic/big.bin" ]; then pass "atomic: kill -9 of the client leaves no file"; else fail "atomic: left $(ls -la "$C/atomic")"; fi
grep -q '"event":"fs.upload".*"path":"/atomic/big.bin".*"result":"aborted"' "$C/audit.jsonl" &&
	pass "atomic: audit has the aborted upload" || fail "atomic: audit lacks the aborted upload"
# shellcheck disable=SC2046
scp -q -P "$PORT" $(as admin) "$WORK/local/upload.bin" admin@127.0.0.1:/atomic/big.bin && cmp -s "$WORK/local/upload.bin" "$C/atomic/big.bin" &&
	pass "atomic: scp upload" || fail "atomic: scp upload"

# courier: password login (OpenSSH reads the password from SSH_ASKPASS).
# sftp -b sets BatchMode, which disables password prompts; the first value wins.
pw_opts=(-o BatchMode=no -o "UserKnownHostsFile=$C/known_hosts" -o StrictHostKeyChecking=yes -o PreferredAuthentications=password
	-o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1)
printf 'put %s courier.txt\n' "$WORK/local/short.txt" >"$C/courier.batch"
if SSH_ASKPASS="$WORK/askpass" SSH_ASKPASS_REQUIRE=force sftp -P "$PORT" "${pw_opts[@]}" -b "$C/courier.batch" \
	courier@127.0.0.1 </dev/null >"$C/courier.out" 2>&1; then
	cmp -s "$WORK/local/short.txt" "$C/inbox/courier.txt" && pass "courier: password login and upload" || fail "courier: upload"
else
	fail "courier: password login: $(tail -3 "$C/courier.out")"
fi
printf '#!/bin/sh\necho wrong\n' >"$WORK/askpass-wrong"; chmod 700 "$WORK/askpass-wrong"
if SSH_ASKPASS="$WORK/askpass-wrong" SSH_ASKPASS_REQUIRE=force sftp -P "$PORT" "${pw_opts[@]}" -b "$C/courier.batch" \
	courier@127.0.0.1 </dev/null >/dev/null 2>&1; then
	fail "courier: wrong password accepted"
else
	pass "courier: wrong password refused"
fi

# --- paramiko ------------------------------------------------------------
if "$PYTHON" -c 'import paramiko' 2>/dev/null; then
	COURIER_PASSWORD="$COURIER_PASSWORD" "$PYTHON" "$ROOT/test/interop/paramiko_check.py" "$PORT" "$C/known_hosts" "$WORK" "$C/inbox" "$WORK/local/upload.bin" ||
		fail "paramiko checks"
else
	missing paramiko
fi

# --- rclone (sftp backend, no shell) ---------------------------------------
if command -v "$RCLONE" >/dev/null 2>&1; then
	# rclone reads every RCLONE_* variable as a flag.
	for v in $(compgen -e | grep '^RCLONE_' || true); do unset "$v"; done
	mkdir -p "$WORK/local/rc"
	printf 'first\n' >"$WORK/local/rc/a.txt"
	cp "$WORK/local/upload.bin" "$WORK/local/rc/big.bin"
	# remote USER: an on-the-fly rclone remote for USER
	remote() { echo ":sftp,host=127.0.0.1,port=$PORT,user=$1,key_file=$WORK/id_$1,known_hosts_file=$C/known_hosts,shell_type=none:"; }
	RC=("$RCLONE" --config /dev/null --retries 1 --low-level-retries 1)
	# DoD M2: without --inplace into an upload-only mount (temporary name, then rename).
	if "${RC[@]}" copy "$WORK/local/rc" "$(remote partner)rc" 2>"$C/rclone.err"; then
		cmp -s "$WORK/local/rc/big.bin" "$C/inbox/rc/big.bin" && pass "rclone: copy into an upload mount" || fail "rclone: copied file differs"
	else
		fail "rclone copy (upload): $(tail -3 "$C/rclone.err")"
	fi
	if [ -d "$C/inbox/rc" ] && ! ls "$C/inbox/rc" | grep -q partial; then
		pass "rclone: no temporary files left"
	else
		fail "rclone: temporary files left or nothing copied: $(ls "$C/inbox/rc" 2>&1)"
	fi
	# DoD M2: with full access and on_conflict=rename, a changed file must not
	# delete or change the original.
	printf 'second version\n' >"$WORK/local/rc/a.txt"
	if "${RC[@]}" copy "$WORK/local/rc" "$(remote admin)inbox/rc" 2>"$C/rclone2.err"; then
		pass "rclone: copy of a changed file exits 0"
	else
		fail "rclone copy (full): $(tail -3 "$C/rclone2.err")"
	fi
	grep -qx 'first' "$C/inbox/rc/a.txt" && grep -qx 'second version' "$C/inbox/rc/a (1).txt" &&
		pass "rclone: original kept, new version as a copy" || fail "rclone: $(ls "$C/inbox/rc"): $(cat "$C/inbox/rc/a.txt")"
	"${RC[@]}" about "$(remote admin)inbox" >"$C/rclone.about" 2>&1 && grep -q 'Total' "$C/rclone.about" &&
		pass "rclone: about (statvfs)" || fail "rclone about: $(cat "$C/rclone.about")"
	# on_conflict=version: repeated syncs into the mount root keep the name,
	# add no copies and leave the unlisted .versions alone (keep = 3).
	mkdir -p "$WORK/local/sync"
	sync_ok=yes
	for i in 1 2 3 4 5; do
		printf 'version %s\n' "$i" >"$WORK/local/sync/a.txt"
		touch -d "2020-01-0$i 12:00" "$WORK/local/sync/a.txt"
		"${RC[@]}" sync "$WORK/local/sync" "$(remote admin)synced" 2>>"$C/rclone-sync.err" || sync_ok=no
	done
	[ "$sync_ok" = yes ] && pass "rclone: sync x5 into a version mount" || fail "rclone sync: $(tail -3 "$C/rclone-sync.err")"
	[ "$(ls -A "$C/synced" | tr '\n' ' ')" = ".versions a.txt " ] && grep -qx 'version 5' "$C/synced/a.txt" &&
		pass "rclone: sync leaves only the synced file" || fail "rclone sync: $(ls -A "$C/synced")"
	[ "$(cat "$C"/synced/.versions/a.txt/* | sort | tr '\n' ' ')" = "version 2 version 3 version 4 " ] &&
		pass "rclone: the 3 newest versions are kept" || fail "rclone versions: $(ls -A "$C/synced/.versions/a.txt" 2>&1)"
else
	missing rclone
fi

# --- lftp ------------------------------------------------------------------
if command -v lftp >/dev/null 2>&1; then
	LFTP_SSH="ssh -a -x -i $WORK/id_admin -o UserKnownHostsFile=$C/known_hosts -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes"
	if lftp -c "set sftp:connect-program '$LFTP_SSH'; set net:max-retries 1; open -u admin,unused sftp://127.0.0.1:$PORT;
		cd home; put $WORK/local/upload.bin -o lftp.bin; get lftp.bin -o $C/lftp.got; cls -1 /" >"$C/lftp.out" 2>&1; then
		cmp -s "$WORK/local/upload.bin" "$C/home/admin/lftp.bin" && cmp -s "$WORK/local/upload.bin" "$C/lftp.got" &&
			pass "lftp: put and get" || fail "lftp: files differ"
		grep -q 'inbox' "$C/lftp.out" && pass "lftp: listing" || fail "lftp listing: $(cat "$C/lftp.out")"
	else
		fail "lftp: $(tail -3 "$C/lftp.out")"
	fi
	# lftp resumes with WRITE and CREAT, the flags of a new upload (ADR 0017).
	lftp -c "set sftp:connect-program '$LFTP_SSH'; set net:max-retries 1; set net:limit-rate 0:1000000;
		open -u admin,unused sftp://127.0.0.1:$PORT; put $WORK/local/upload.bin -o home/lftp-cut.bin" >/dev/null 2>&1 &
	LFTP_PID=$!
	wait_size "$C/home/admin/lftp-cut.bin" 500000
	kill -9 "$LFTP_PID"; wait "$LFTP_PID" 2>/dev/null || true
	aborted /home/lftp-cut.bin
	size=$(stat -c %s "$C/home/admin/lftp-cut.bin")
	lftp -c "set sftp:connect-program '$LFTP_SSH'; set net:max-retries 1; open -u admin,unused sftp://127.0.0.1:$PORT;
		put -c $WORK/local/upload.bin -o home/lftp-cut.bin" >"$C/lftp.out" 2>&1 || true
	[ "$size" -lt 3000000 ] && cmp -s "$WORK/local/upload.bin" "$C/home/admin/lftp-cut.bin" && [ ! -e "$C/home/admin/lftp-cut (1).bin" ] &&
		pass "lftp: put -c completes an upload that broke off" || fail "lftp put -c after $size bytes: $(ls -l "$C/home/admin") $(tail -3 "$C/lftp.out")"
else
	missing lftp
fi

# --- PuTTY -----------------------------------------------------------------
if command -v psftp >/dev/null 2>&1 && command -v puttygen >/dev/null 2>&1; then
	puttygen "$WORK/id_admin" -O private -o "$WORK/id_admin.ppk" --new-passphrase /dev/null
	HOST_FP=$("$WORK/gosftpd" hostkey show --host-key "$C/state/host_key" | grep -o 'SHA256:[A-Za-z0-9+/]*' | head -n 1)
	putty() { # putty COMMANDS: psftp as admin; its output in putty.out
		printf '%s\nquit\n' "$1" >"$C/putty.batch"
		psftp -batch -hostkey "$HOST_FP" -P "$PORT" -i "$WORK/id_admin.ppk" -b "$C/putty.batch" admin@127.0.0.1 >"$C/putty.out" 2>&1
	}
	if putty "put $WORK/local/upload.bin home/putty.bin
get home/putty.bin $C/putty.got
mv home/putty.bin home/putty2.bin
ls home"; then
		cmp -s "$WORK/local/upload.bin" "$C/putty.got" && cmp -s "$WORK/local/upload.bin" "$C/home/admin/putty2.bin" &&
			grep -q 'putty2.bin' "$C/putty.out" && pass "psftp: put, get, mv and ls" || fail "psftp: files differ: $(tail -5 "$C/putty.out")"
	else
		fail "psftp: $(tail -3 "$C/putty.out")"
	fi
	# psftp has no limit for its speed, so OpenSSH's sftp uploads the piece.
	printf 'put %s home/putty-cut.bin\n' "$WORK/local/upload.bin" >"$C/putty-cut.batch"
	# shellcheck disable=SC2046
	sftp -l 8000 -P "$PORT" $(as admin) -b "$C/putty-cut.batch" admin@127.0.0.1 >/dev/null 2>&1 &
	SFTP_PID=$!
	wait_size "$C/home/admin/putty-cut.bin" 500000
	kill -9 "$SFTP_PID"; wait "$SFTP_PID" 2>/dev/null || true
	aborted /home/putty-cut.bin
	size=$(stat -c %s "$C/home/admin/putty-cut.bin")
	putty "reput $WORK/local/upload.bin home/putty-cut.bin" && [ "$size" -lt 3000000 ] && cmp -s "$WORK/local/upload.bin" "$C/home/admin/putty-cut.bin" &&
		pass "psftp: reput completes an upload that broke off" || fail "psftp reput after $size bytes: $(tail -3 "$C/putty.out")"
else
	missing psftp
fi

# An unknown user is refused.
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as admin) -b "$C/admin.batch" mallory@127.0.0.1 >/dev/null 2>&1; then fail "unknown user accepted"; else pass "unknown user refused"; fi

# --- reload on SIGHUP (ROADMAP M4) ------------------------------------------
reloads() { grep -c '"event":"server.reload"' "$C/audit.jsonl" || true; }
reload_errors() { grep -c '"event":"server.reload".*"result":"error"' "$C/audit.jsonl" || true; }
hup() { # hup: SIGHUP the configuration server and wait for its server.reload event
	local n
	n=$(reloads)
	kill -HUP "$CFG_PID"
	for _ in $(seq 100); do
		if [ "$(reloads)" -gt "$n" ]; then return 0; fi
		sleep 0.1
	done
	return 1
}
ssh-keygen -q -t ed25519 -N '' -C newbie -f "$WORK/id_newbie"
printf 'get readme.txt %s\n' "$C/newbie.got" >"$C/newbie.batch"
echo pwd >"$C/pwd.batch"
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as newbie) -b "$C/newbie.batch" newbie@127.0.0.1 >/dev/null 2>&1; then fail "reload: newbie accepted before it was added"; fi

# A session opened before the reload keeps its configuration.
mkfifo "$C/held.fifo"
# shellcheck disable=SC2046
sftp -P "$PORT" $(as partner) -b - partner@127.0.0.1 <"$C/held.fifo" >"$C/held.out" 2>&1 &
HELD_PID=$!
exec 4>"$C/held.fifo"
echo "put $WORK/local/short.txt held1.txt" >&4
for _ in $(seq 100); do
	if [ -e "$C/inbox/held1.txt" ]; then break; fi
	sleep 0.1
done

# Remove partner, add newbie.
sed -i '/^\[users.partner\]/,/^$/d' "$CE/gosftpd.toml"
cat >>"$CE/gosftpd.toml" <<TOML

[users.newbie]
authorized_keys = ["$(cat "$WORK/id_newbie.pub")"]
access = { public = "read" }
TOML
if hup && grep -q '"event":"server.reload".*"result":"ok"' "$C/audit.jsonl"; then pass "reload: SIGHUP reloads the configuration"; else fail "reload: no successful server.reload"; fi
# shellcheck disable=SC2046
sftp -P "$PORT" $(as newbie) -b "$C/newbie.batch" newbie@127.0.0.1 >/dev/null 2>&1 && cmp -s "$C/public/readme.txt" "$C/newbie.got" &&
	pass "reload: an added user logs in" || fail "reload: added user cannot log in"
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as partner) -b "$C/pwd.batch" partner@127.0.0.1 >/dev/null 2>&1; then fail "reload: removed user accepted"; else pass "reload: a removed user is refused"; fi
echo "put $WORK/local/short.txt held2.txt" >&4
exec 4>&-
if wait "$HELD_PID" && [ -e "$C/inbox/held2.txt" ]; then pass "reload: an open session keeps its configuration"; else fail "reload: open session: $(tail -3 "$C/held.out")"; fi

# user add --write, then disable: each applied by a reload.
ssh-keygen -q -t ed25519 -N '' -C carol -f "$WORK/id_carol"
if "$WORK/gosftpd" user add carol --key "$WORK/id_carol.pub" --access public=read --write --config "$CE/gosftpd.toml" \
	--host 127.0.0.1 >"$C/carol.out" 2>&1 && grep -q "connect: sftp -P $PORT carol@127.0.0.1" "$C/carol.out"; then
	pass "user add --write: file and connection details"
else
	fail "user add --write: $(cat "$C/carol.out")"
fi
hup || fail "reload after user add"
# shellcheck disable=SC2046
sftp -P "$PORT" $(as carol) -b "$C/pwd.batch" carol@127.0.0.1 >/dev/null 2>&1 && pass "user add --write: the user logs in after a reload" || fail "user add --write: carol cannot log in"
"$WORK/gosftpd" user disable carol --config "$CE/gosftpd.toml" >/dev/null || fail "user disable"
hup || fail "reload after user disable"
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as carol) -b "$C/pwd.batch" carol@127.0.0.1 >/dev/null 2>&1; then
	fail "user disable: carol still logs in"
else
	pass "user disable: the login is refused after a reload"
fi
for _ in $(seq 50); do
	if grep -q '"event":"auth.failure".*"reason":"disabled"' "$C/audit.jsonl"; then break; fi
	sleep 0.1
done
grep -q '"event":"auth.failure".*"reason":"disabled"' "$C/audit.jsonl" && pass "user disable: audit has reason disabled" || fail "user disable: no auth.failure with reason disabled"

# --- SSH user certificates (ADR 0007) -----------------------------------------
audit_has() { # audit_has PATTERN: wait until the audit log matches PATTERN
	for _ in $(seq 50); do
		if grep -q "$1" "$C/audit.jsonl"; then return 0; fi
		sleep 0.1
	done
	return 1
}
ssh-keygen -q -t ed25519 -N '' -C user_ca -f "$WORK/user_ca"
for u in dana eve fred; do ssh-keygen -q -t ed25519 -N '' -C "$u" -f "$WORK/id_$u"; done
ssh-keygen -q -s "$WORK/user_ca" -I dana-laptop -n dana -V -5m:+1h -z 42 "$WORK/id_dana.pub"
ssh-keygen -q -s "$WORK/user_ca" -I eve -n mallory -V -5m:+1h "$WORK/id_eve.pub"
ssh-keygen -q -s "$WORK/user_ca" -I fred-sftp -n dana -V -5m:+1h -O force-command=internal-sftp "$WORK/id_fred.pub"
cp "$WORK/user_ca.pub" "$CE/user_ca.pub"
: >"$CE/revoked"
chmod 600 "$CE/user_ca.pub" "$CE/revoked"
sed -i "s|^methods = \[\"publickey\", \"password\"\]|&\ntrusted_user_ca_keys_file = \"$CE/user_ca.pub\"\nrevoked_keys_file = \"$CE/revoked\"|" "$CE/gosftpd.toml"
cat >>"$CE/gosftpd.toml" <<TOML

[users.dana]
access = { public = "read" }
TOML
hup || fail "reload with certificates"
# ssh uses id_dana-cert.pub next to the key by itself.
# shellcheck disable=SC2046
sftp -P "$PORT" $(as dana) -b "$C/pwd.batch" dana@127.0.0.1 >/dev/null 2>&1 && pass "certificate: a certificate from a trusted CA logs in" || fail "certificate: dana cannot log in"
audit_has '"event":"auth.success".*"cert_key_id":"dana-laptop","cert_serial":"42"' && pass "certificate: the audit log names the certificate" || fail "certificate: no cert_key_id and cert_serial in auth.success"
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as eve) -b "$C/pwd.batch" dana@127.0.0.1 >/dev/null 2>&1; then fail "certificate: another principal logged in"; else pass "certificate: another principal is refused"; fi
audit_has '"event":"auth.failure".*"reason":"cert_principal"' && pass "certificate: audit has reason cert_principal" || fail "certificate: no reason cert_principal"
# shellcheck disable=SC2046
sftp -P "$PORT" $(as fred) -b "$C/pwd.batch" dana@127.0.0.1 >/dev/null 2>&1 && pass "certificate: force-command=internal-sftp is accepted" || fail "certificate: force-command=internal-sftp refused"
cat "$WORK/id_dana-cert.pub" >>"$CE/revoked"
hup || fail "reload after revoking"
# shellcheck disable=SC2046
if sftp -P "$PORT" $(as dana) -b "$C/pwd.batch" dana@127.0.0.1 >/dev/null 2>&1; then fail "certificate: a revoked certificate logged in"; else pass "certificate: a revoked certificate is refused after a reload"; fi
audit_has '"event":"auth.failure".*"reason":"key_revoked"' && pass "certificate: audit has reason key_revoked" || fail "certificate: no reason key_revoked"
cp "$CE/revoked" "$C/revoked.txt"
ssh-keygen -q -k -f "$CE/revoked" "$WORK/id_dana.pub"
errors=$(reload_errors)
if hup && [ "$(reload_errors)" -gt "$errors" ] && grep -q 'KRL' "$C/server.log"; then
	pass "certificate: a KRL fails the reload"
else
	fail "certificate: a KRL did not fail the reload"
fi
cp "$C/revoked.txt" "$CE/revoked"
hup || fail "reload with the text revocation list"

# --- host key rotation and host certificates (ADR 0008) -----------------------
# The configuration in $HE and the host keys in $H/state each have a
# directory of their own: under Landlock the rotation's new files and
# renames there need no restart (ADR 0011).
H="$WORK/hk"
HE="$H/etc"
mkdir -p "$H/data" "$H/state" "$HE"
free_port HPORT
ssh-keygen -q -t ed25519 -N '' -f "$H/state/ed25519"
ssh-keygen -q -t rsa -b 3072 -N '' -f "$H/state/rsa"
cat >"$HE/gosftpd.toml" <<TOML
config_version = 1
[server]
listen = ["127.0.0.1:$HPORT"]
host_keys = ["$H/state/ed25519", "$H/state/rsa"]
[mounts.data]
path = "$H/data"
[users.admin]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { data = "full" }
[audit]
output = "$H/audit.jsonl"
TOML
chmod 600 "$HE/gosftpd.toml"
"$WORK/gosftpd" serve --config "$HE/gosftpd.toml" "${ROOT_FLAG[@]}" 2>"$H/server.log" &
HK_PID=$!
PIDS+=("$HK_PID")
for _ in $(seq 100); do
	if (exec 3<>"/dev/tcp/127.0.0.1/$HPORT") 2>/dev/null; then break; fi
	sleep 0.1
done
kill -0 "$HK_PID" 2>/dev/null || fail "host key server did not start: $(cat "$H/server.log")"
landlock_logged "host keys" "$H/server.log"
hk_hup() { # hk_hup: SIGHUP the host key server and wait for its server.reload event
	local n
	n=$(grep -c '"event":"server.reload"' "$H/audit.jsonl" || true)
	kill -HUP "$HK_PID"
	for _ in $(seq 100); do
		[ "$(grep -c '"event":"server.reload"' "$H/audit.jsonl" || true)" -gt "$n" ] && return 0
		sleep 0.1
	done
	return 1
}
fp() { ssh-keygen -lf "$1" | awk '{print $2}'; }
# knows FILE KEY.pub: the known_hosts file FILE has KEY for the server.
knows() { ssh-keygen -l -F "[127.0.0.1]:$HPORT" -f "$1" 2>/dev/null | grep -q "$(fp "$2")"; }
# hk_sftp KNOWN_HOSTS [OPTIONS...]: an sftp session that keeps known_hosts up
# to date, unless OPTIONS say otherwise (ssh takes the first value given).
hk_sftp() {
	local kh=$1
	shift
	sftp -P "$HPORT" "$@" -o "UserKnownHostsFile=$kh" -o StrictHostKeyChecking=yes -o UpdateHostKeys=yes \
		-o IdentitiesOnly=yes -o BatchMode=yes -i "$WORK/id_admin" -b "$C/pwd.batch" admin@127.0.0.1
}
known_line() { echo "[127.0.0.1]:$HPORT $(cut -d' ' -f1,2 "$1")"; }
known_line "$H/state/ed25519.pub" >"$H/kh_ed"
known_line "$H/state/rsa.pub" >"$H/kh_rsa"

# ed25519: the next key is learned before it is used, the old one forgotten after --retire.
"$WORK/gosftpd" hostkey rotate --config "$HE/gosftpd.toml" --host-key "$H/state/ed25519" >"$H/rotate.out" &&
	pass "hostkey rotate: next key created" || fail "hostkey rotate: $(cat "$H/rotate.out")"
hk_hup || fail "reload after hostkey rotate"
hk_sftp "$H/kh_ed" >"$H/sftp1.out" 2>&1 || fail "host keys: sftp during the rotation: $(cat "$H/sftp1.out")"
knows "$H/kh_ed" "$H/state/ed25519.next.pub" && pass "host keys: OpenSSH learned the next key (UpdateHostKeys)" ||
	fail "host keys: the next key is not in known_hosts: $(cat "$H/kh_ed")"
grep -q '"event":"conn.hostkeys_proved"' "$H/audit.jsonl" && pass "host keys: the proof is audited" || fail "host keys: no conn.hostkeys_proved"
cp "$H/state/ed25519.pub" "$H/old_ed25519.pub"
"$WORK/gosftpd" hostkey rotate --finish --config "$HE/gosftpd.toml" --host-key "$H/state/ed25519" >"$H/finish.out" ||
	fail "hostkey rotate --finish: $(cat "$H/finish.out")"
hk_hup || fail "reload after --finish"
known_line "$H/state/ed25519.pub" >"$H/kh_new"
hk_sftp "$H/kh_new" -o UpdateHostKeys=no -o HostKeyAlgorithms=ssh-ed25519 >"$H/sftp2.out" 2>&1 &&
	pass "host keys: after --finish the server uses the new key" || fail "host keys: after --finish: $(cat "$H/sftp2.out")"
hk_sftp "$H/kh_ed" -o HostKeyAlgorithms=ssh-ed25519 >"$H/sftp2b.out" 2>&1 &&
	pass "host keys: a client that learned the key connects without a prompt" || fail "host keys: after --finish: $(cat "$H/sftp2b.out")"
knows "$H/kh_ed" "$H/old_ed25519.pub" && pass "host keys: the previous key stays until --retire" || fail "host keys: the previous key was dropped early"
"$WORK/gosftpd" hostkey rotate --retire --config "$HE/gosftpd.toml" --host-key "$H/state/ed25519" >/dev/null || fail "hostkey rotate --retire"
hk_hup || fail "reload after --retire"
hk_sftp "$H/kh_ed" >/dev/null 2>&1 || fail "host keys: sftp after --retire"
if knows "$H/kh_ed" "$H/old_ed25519.pub"; then fail "host keys: the retired key is still in known_hosts"; else pass "host keys: OpenSSH forgot the retired key"; fi

# RSA, with rsa-sha2-256 negotiated: proofs must use the same hash. A single
# command also checks that a short session waits for the proof.
"$WORK/gosftpd" hostkey rotate --config "$HE/gosftpd.toml" --host-key "$H/state/rsa" >/dev/null || fail "hostkey rotate (rsa)"
hk_hup || fail "reload after hostkey rotate (rsa)"
hk_sftp "$H/kh_rsa" -o HostKeyAlgorithms=rsa-sha2-256 >"$H/sftp3.out" 2>&1 || fail "host keys: sftp with rsa-sha2-256: $(cat "$H/sftp3.out")"
knows "$H/kh_rsa" "$H/state/rsa.next.pub" && pass "host keys: an RSA next key is learned with rsa-sha2-256" ||
	fail "host keys: the RSA next key is not in known_hosts: $(cat "$H/kh_rsa")"
"$WORK/gosftpd" hostkey rotate --abort --config "$HE/gosftpd.toml" --host-key "$H/state/rsa" >/dev/null || fail "hostkey rotate --abort"

# Host certificates: a client that trusts only the CA connects.
ssh-keygen -q -t ed25519 -N '' -C host_ca -f "$WORK/host_ca"
ssh-keygen -q -s "$WORK/host_ca" -h -I gosftpd -n 127.0.0.1 -V -5m:+1h "$H/state/ed25519.pub"
sed -i 's|^host_keys = .*|&\nhost_certificates = true|' "$HE/gosftpd.toml"
hk_hup || fail "reload with host_certificates"
echo "@cert-authority [127.0.0.1]:$HPORT $(cut -d' ' -f1,2 "$WORK/host_ca.pub")" >"$H/kh_ca"
hk_sftp "$H/kh_ca" -o UpdateHostKeys=no >"$H/sftp4.out" 2>&1 && pass "host certificate: a client that trusts the CA connects" ||
	fail "host certificate: $(cat "$H/sftp4.out")"
known_line "$H/state/ed25519.pub" >"$H/kh_plain"
hk_sftp "$H/kh_plain" -o UpdateHostKeys=no >/dev/null 2>&1 && pass "host certificate: OpenSSH that knows the plain key still connects" ||
	fail "host certificate: OpenSSH with the plain key"
if "$PYTHON" -c 'import paramiko' 2>/dev/null; then
	"$PYTHON" - "$HPORT" "$H/kh_plain" "$WORK/id_admin" <<'PY' && pass "host certificate: paramiko with the plain key connects" || fail "host certificate: paramiko with the plain key"
import sys, paramiko
port, kh, key = sys.argv[1], sys.argv[2], sys.argv[3]
c = paramiko.SSHClient()
c.load_host_keys(kh)
c.set_missing_host_key_policy(paramiko.RejectPolicy())
c.connect("127.0.0.1", port=int(port), username="admin", key_filename=key, allow_agent=False, look_for_keys=False, timeout=10)
c.open_sftp().listdir(".")
c.close()
PY
else
	missing paramiko
fi
if command -v "$RCLONE" >/dev/null 2>&1; then
	hk_remote=":sftp,host=127.0.0.1,port=$HPORT,user=admin,key_file=$WORK/id_admin,known_hosts_file=$H/kh_plain,shell_type=none"
	if "$RCLONE" --config /dev/null --retries 1 --low-level-retries 1 lsd "$hk_remote:" >/dev/null 2>"$H/rclone.err"; then
		fail "host certificate: rclone pinned to the plain key connected; the documented breakage is gone, update the docs"
	else
		grep -q 'no authorities for hostname' "$H/rclone.err" && pass "host certificate: rclone pinned to the plain key fails as documented" ||
			fail "host certificate: rclone failed otherwise: $(tail -2 "$H/rclone.err")"
	fi
	"$RCLONE" --config /dev/null --retries 1 --low-level-retries 1 lsd "$hk_remote,host_key_algorithms=ssh-ed25519:" >/dev/null 2>"$H/rclone2.err" &&
		pass "host certificate: rclone with host_key_algorithms connects" || fail "host certificate: rclone with host_key_algorithms: $(tail -2 "$H/rclone2.err")"
else
	missing rclone
fi

# --- Landlock: a configuration next to other files (ADR 0011) -----------------
# The documented outcome of a shared directory: the configuration file gets
# a rule of its own, so sed -i, which replaces the file by rename, fails
# the next reload with the restart hint, and the running configuration
# stays.
L="$WORK/shared"
mkdir -p "$L/data" "$L/state"
free_port LPORT
cat >"$L/gosftpd.toml" <<TOML
config_version = 1
[server]
listen = ["127.0.0.1:$LPORT"]
host_keys = ["$L/state/host_key"]
host_key_auto_generate = true
[mounts.data]
path = "$L/data"
[users.admin]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { data = "full" }
[audit]
output = "$L/audit.jsonl"
TOML
chmod 600 "$L/gosftpd.toml"
"$WORK/gosftpd" serve --config "$L/gosftpd.toml" "${ROOT_FLAG[@]}" 2>"$L/server.log" &
SHARED_PID=$!
PIDS+=("$SHARED_PID")
for _ in $(seq 100); do
	if (exec 3<>"/dev/tcp/127.0.0.1/$LPORT") 2>/dev/null; then break; fi
	sleep 0.1
done
landlock_logged shared "$L/server.log"
if grep -q 'landlock: ABI v[2-5] applied' "$L/server.log"; then
	grep -q "configuration: Landlock covers only the file gosftpd.toml in $L, which holds data" "$L/server.log" &&
		pass "shared: the start warns that the configuration's directory is shared" || fail "shared: no start warning: $(grep landlock "$L/server.log")"
	sed -i 's|^access = { data = "full" }|access = { data = "read" }|' "$L/gosftpd.toml"
	kill -HUP "$SHARED_PID"
	for _ in $(seq 100); do
		if grep -q '"event":"server.reload"' "$L/audit.jsonl"; then break; fi
		sleep 0.1
	done
	grep -q '"event":"server.reload","result":"error","reason":"config"' "$L/audit.jsonl" &&
		grep -q 'configuration reload failed.*gosftpd.toml: permission denied (outside the Landlock ruleset applied at start; restart gosftpd)' "$L/server.log" &&
		pass "shared: sed -i of the configuration fails the reload with the restart hint" ||
		fail "shared: reload after sed -i: $(grep -h 'server.reload\|reload failed' "$L/audit.jsonl" "$L/server.log")"
	printf 'put %s /up.txt\n' "$WORK/local/short.txt" >"$L/put.batch"
	"$WORK/gosftpd" hostkey show --host-key "$L/state/host_key" --known-hosts "127.0.0.1:$LPORT" | tail -n 1 >"$L/known_hosts"
	sftp -P "$LPORT" -o "UserKnownHostsFile=$L/known_hosts" -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes \
		-i "$WORK/id_admin" -b "$L/put.batch" admin@127.0.0.1 >"$L/put.out" 2>&1 && cmp -s "$WORK/local/short.txt" "$L/data/up.txt" &&
		pass "shared: the running configuration stays" || fail "shared: upload after the failed reload: $(cat "$L/put.out")"
fi
kill -TERM "$SHARED_PID"
if wait "$SHARED_PID"; then pass "shared: SIGTERM exits 0"; else fail "shared: SIGTERM exit code $?"; fi

# --- admin listener, metrics and healthcheck (ADR 0009) ----------------------
PROMTOOL=${PROMTOOL:-promtool}
M="http://127.0.0.1:$MPORT"
metric() { # metric SERIES: its value in $C/metrics.txt, or nothing
	awk -v s="$1" '$1 == s { print $2 }' "$C/metrics.txt"
}
curl -fsS "$M/metrics" >"$C/metrics.txt" && pass "metrics: /metrics answers" || fail "metrics: /metrics"
if command -v "$PROMTOOL" >/dev/null 2>&1; then
	"$PROMTOOL" check metrics <"$C/metrics.txt" >"$C/promtool.out" 2>&1 && pass "metrics: promtool check metrics" ||
		fail "metrics: promtool check metrics: $(head -5 "$C/promtool.out")"
	# The alert rules of docs/metrics.md: the yaml block that starts with
	# "groups:".
	awk '/^```yaml$/ { inside = 1; rules = ""; next }
		inside && /^```$/ { inside = 0; if (rules ~ /^groups:/) printf "%s", rules; next }
		inside { rules = rules $0 "\n" }' "$ROOT/docs/metrics.md" >"$C/alerts.yml"
	cp "$ROOT/test/interop/alerts_test.yml" "$C/"
	(cd "$C" && "$PROMTOOL" test rules alerts_test.yml) >"$C/promtool.out" 2>&1 && pass "metrics: the alert rules of docs/metrics.md fire" ||
		fail "metrics: promtool test rules: $(head -20 "$C/promtool.out")"
else
	missing promtool
fi
[ "$(metric 'gosftpd_logins_total{result="success"}')" -gt 0 ] && [ "$(metric 'gosftpd_sftp_operations_total{op="upload",result="ok"}')" -gt 0 ] &&
	[ "$(metric 'gosftpd_config_reloads_total{result="ok"}')" -gt 0 ] && [ "$(metric 'gosftpd_transfer_bytes_total{direction="download"}')" -gt 0 ] &&
	pass "metrics: logins, uploads, reloads and bytes are counted" || fail "metrics: counters: $(grep -v '^#' "$C/metrics.txt" | grep -v ' 0$' | head -30)"
grep -Eq '^gosftpd_(.*)\{[^}]*(alice|admin|partner|127\.0\.0\.1|/)' "$C/metrics.txt" && fail "metrics: a label holds a user, an address or a path" || pass "metrics: no user, address or path in labels"
[ "$(curl -fsS "$M/healthz")" = ok ] && [ "$(curl -fsS "$M/readyz")" = ready ] && pass "metrics: /healthz and /readyz" || fail "metrics: /healthz or /readyz"
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: rebind.example' "$M/metrics")" = 421 ] && pass "metrics: a foreign Host header gets 421" || fail "metrics: Host check"
[ "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$M/metrics")" = 405 ] && pass "metrics: POST gets 405" || fail "metrics: POST"

accepts=$(grep -c '"event":"conn.accept"' "$C/audit.jsonl")
no_version=$(metric 'gosftpd_connections_total{result="no_version"}')
"$WORK/gosftpd" healthcheck --config "$CE/gosftpd.toml" >"$C/hc.out" 2>&1 && grep -q "^ok: 127.0.0.1:$PORT sent an SSH banner" "$C/hc.out" &&
	pass "healthcheck: the SSH banner of server.listen" || fail "healthcheck: $(cat "$C/hc.out")"
GOSFTPD_LISTEN="127.0.0.1:$PORT" "$WORK/gosftpd" healthcheck --ready >/dev/null 2>&1 && pass "healthcheck: \$GOSFTPD_LISTEN with --ready" || fail "healthcheck: GOSFTPD_LISTEN"
"$WORK/gosftpd" healthcheck --url "$M/readyz" >/dev/null 2>&1 && pass "healthcheck --url /readyz" || fail "healthcheck --url"
set +e; "$WORK/gosftpd" healthcheck --address 127.0.0.1:1 --timeout 2s >/dev/null 2>"$C/hc.err"; code=$?; set -e
[ "$code" = 1 ] && [ "$(wc -l <"$C/hc.err")" = 1 ] && pass "healthcheck: no server is exit 1 with one line" || fail "healthcheck: no server: exit $code: $(cat "$C/hc.err")"
set +e; "$WORK/gosftpd" healthcheck --bogus >/dev/null 2>&1; code=$?; set -e
[ "$code" = 1 ] && pass "healthcheck: a usage error is exit 1, not 2" || fail "healthcheck: usage error exit $code"
curl -fsS "$M/metrics" >"$C/metrics.txt" || true
[ "$(grep -c '"event":"conn.accept"' "$C/audit.jsonl")" = "$accepts" ] && [ "$(metric 'gosftpd_connections_total{result="no_version"}')" -ge $((no_version + 2)) ] &&
	pass "healthcheck: probes leave no audit event and count as no_version" || fail "healthcheck: probes audited or not counted"

# An invalid configuration is refused; the running one stays.
printf '[server\n' >>"$CE/gosftpd.toml"
errors=$(reload_errors)
if hup && [ "$(reload_errors)" -gt "$errors" ] && kill -0 "$CFG_PID" 2>/dev/null; then
	pass "reload: an invalid configuration is refused"
else
	fail "reload: invalid configuration not refused"
fi
rm -f "$C/newbie.got"
# shellcheck disable=SC2046
sftp -P "$PORT" $(as newbie) -b "$C/newbie.batch" newbie@127.0.0.1 >/dev/null 2>&1 && cmp -s "$C/public/readme.txt" "$C/newbie.got" &&
	pass "reload: the running configuration stays after a failed reload" || fail "reload: failed reload changed the configuration"
curl -fsS "$M/metrics" >"$C/metrics.txt" || true
[ "$(metric gosftpd_config_last_reload_successful)" = 0 ] && [ "$(metric 'gosftpd_config_reloads_total{result="error"}')" -gt 0 ] &&
	pass "metrics: a failed reload shows" || fail "metrics: failed reload not shown"

# --- hooks (ADR 0010) ----------------------------------------------------------
# A webhook to a receiver that verifies every signature, and the archive
# script of docs/hooks.md as an exec hook fed hostile names. The
# configuration and the webhook's secret sit in $KE, a directory of their
# own, although the exec hook keeps Landlock off here.
K="$WORK/hooks"
KE="$K/etc"
if "$PYTHON" -c 'import hmac' 2>/dev/null; then
	mkdir -p "$K/inbox" "$K/drop" "$K/archive" "$K/state" "$K/bin" "$KE"
	free_port KPORT
	"$PYTHON" -c 'import secrets; print(secrets.token_hex(32))' >"$KE/hook.secret"
	chmod 600 "$KE/hook.secret"
	"$PYTHON" "$ROOT/test/interop/hook_receiver.py" "$KE/hook.secret" "$K/receiver.port" "$K/deliveries.jsonl" 2>"$K/receiver.log" &
	PIDS+=($!)
	for _ in $(seq 100); do [ -s "$K/receiver.port" ] && break; sleep 0.1; done
	RPORT=$(cat "$K/receiver.port")
	# The archive script exactly as docs/hooks.md shows it, archiving under $K.
	awk '/^A safe archive script/ { s = 1 } s && /^```sh$/ { c = 1; next } c && /^```$/ { exit } c' "$ROOT/docs/hooks.md" |
		sed "s|/srv/archive|$K/archive|" >"$K/bin/archive-upload"
	chmod 755 "$K/bin/archive-upload"
	grep -q 'mv -n --' "$K/bin/archive-upload" || fail "hooks: no archive script in docs/hooks.md"
	printf 'bystander\n' >"$K/drop/keep.txt"
	cat >"$KE/gosftpd.toml" <<TOML
config_version = 1
[server]
listen = ["127.0.0.1:$KPORT"]
host_keys = ["$K/state/host_key"]
host_key_auto_generate = true
[mounts.inbox]
path = "$K/inbox"
[mounts.drop]
path = "$K/drop"
[users.partner]
authorized_keys_file = "$WORK/id_partner.pub"
access = { inbox = "upload", drop = "upload" }
[audit]
output = "$K/audit.jsonl"
[[hooks]]
name = "notify"
on = ["fs.upload"]
mounts = ["inbox"]
exclude = ["*.filepart", "*.partial"]
webhook = { url = "http://127.0.0.1:$RPORT/hooks/secret-token?k=secret-query", secret_file = "$KE/hook.secret" }
[[hooks]]
name = "archive"
on = ["fs.upload"]
mounts = ["drop"]
exclude = ["*.filepart", "*.partial"]
delay = "1s"
exec = { argv = ["/bin/sh", "$K/bin/archive-upload"], timeout = "30s" }
TOML
	chmod 600 "$KE/gosftpd.toml"
	"$WORK/gosftpd" config validate --check-fs --config "$KE/gosftpd.toml" >/dev/null 2>"$K/validate.err" &&
		pass "hooks: config validate --check-fs" || fail "hooks: config validate: $(cat "$K/validate.err")"
	"$WORK/gosftpd" serve --config "$KE/gosftpd.toml" "${ROOT_FLAG[@]}" 2>"$K/server.log" &
	PIDS+=($!)
	for _ in $(seq 100); do
		if (exec 3<>"/dev/tcp/127.0.0.1/$KPORT") 2>/dev/null; then break; fi
		sleep 0.1
	done
	# An exec hook needs what a fixed ruleset cannot know (ADR 0011).
	landlock_logged hooks "$K/server.log" 'landlock: not applied.*exec hooks configured'
	"$WORK/gosftpd" hostkey show --host-key "$K/state/host_key" --known-hosts "127.0.0.1:$KPORT" | tail -n 1 >"$K/known_hosts"
	deliveries() { [ -f "$K/deliveries.jsonl" ] && wc -l <"$K/deliveries.jsonl" || echo 0; }
	wait_deliveries() { # wait_deliveries N: true once there are N deliveries, and no more a moment later
		for _ in $(seq 200); do [ "$(deliveries)" -ge "$1" ] && break; sleep 0.1; done
		sleep 1
		[ "$(deliveries)" = "$1" ]
	}

	# OpenSSH sftp: one delivery, with the final name.
	printf 'put %s /inbox/report.pdf\n' "$WORK/local/short.txt" >"$K/put.batch"
	sftp -P "$KPORT" -o "UserKnownHostsFile=$K/known_hosts" -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes \
		-i "$WORK/id_partner" -b "$K/put.batch" partner@127.0.0.1 >"$K/put.out" 2>&1 || fail "hooks: sftp put: $(cat "$K/put.out")"
	want=1
	wait_deliveries 1 || fail "hooks: $(deliveries) deliveries after one sftp put, want 1"

	# rclone: a temporary name and a rename, one delivery for the final name.
	if command -v "$RCLONE" >/dev/null 2>&1; then
		for v in $(compgen -e | grep '^RCLONE_' || true); do unset "$v"; done
		mkdir -p "$WORK/local/rc-hook"
		cp "$WORK/local/upload.bin" "$WORK/local/rc-hook/big.bin"
		"$RCLONE" --config /dev/null --retries 1 --low-level-retries 1 copy "$WORK/local/rc-hook" \
			":sftp,host=127.0.0.1,port=$KPORT,user=partner,key_file=$WORK/id_partner,known_hosts_file=$K/known_hosts,shell_type=none:inbox/rc" \
			2>"$K/rclone.err" || fail "hooks: rclone copy: $(tail -3 "$K/rclone.err")"
		want=2
		wait_deliveries 2 || fail "hooks: $(deliveries) deliveries after rclone, want 2"
	else
		missing rclone
	fi
	"$PYTHON" - "$K/deliveries.jsonl" "$want" <<'PY' && pass "hooks: one verified delivery per file, with the final name and the mount" || fail "hooks: deliveries: $(cat "$K/deliveries.jsonl")"
import json, sys
got = [json.loads(line) for line in open(sys.argv[1])]
want = [("fs.upload", "/inbox/report.pdf", None), ("fs.rename", "/inbox/rc/big.bin", True)][: int(sys.argv[2])]
assert len(got) == len(want), got
assert all(d["ok"] and d["user_agent"] == "gosftpd" and d["url_path"] == "/hooks/secret-token?k=secret-query" for d in got), got
assert len({d["delivery"] for d in got}) == len(got), got
for d, (event, final, uploaded) in zip(got, want):
    b = d["body"]
    assert d["event"] == event == b["event"] and b["final_path"] == final and b["mount"] == "inbox", d
    assert b.get("uploaded") == uploaded and b["user"] == "partner" and b["result"] == "ok", d
PY
	if grep -q -e secret-token -e secret-query "$K/server.log"; then fail "hooks: the webhook URL's token is in the log"; else pass "hooks: the URL's token stays out of the log"; fi

	# The archive script gets hostile names (paramiko: OpenSSH sftp cannot
	# send a newline in a name). A name that ran as code would leave a file
	# ending in .injected; one that became an option or a glob would move
	# the wrong files.
	if "$PYTHON" -c 'import paramiko' 2>/dev/null; then
		"$PYTHON" - "$KPORT" "$K/known_hosts" "$WORK/id_partner" <<'PY' || fail "hooks: paramiko upload of hostile names"
import sys, paramiko
port, kh, key = sys.argv[1], sys.argv[2], sys.argv[3]
names = ["*", "a b", "x\ny", "-rf", '$(touch -- "$GOSFTPD_HOST_PATH".inj"ected")', '`touch -- "$GOSFTPD_HOST_PATH".inj"ected"`']
c = paramiko.SSHClient()
c.load_host_keys(kh)
c.set_missing_host_key_policy(paramiko.RejectPolicy())
c.connect("127.0.0.1", port=int(port), username="partner", key_filename=key, allow_agent=False, look_for_keys=False, timeout=10)
s = c.open_sftp()
for n in names:
    with s.open("/drop/" + n, "w") as f:
        f.write(n.encode())
c.close()
PY
		"$PYTHON" - "$K" <<'PY' && pass "hooks: an exec hook from docs/hooks.md moves exactly each uploaded file, whatever its name" || fail "hooks: archive script with hostile names: $(ls -laR "$K/drop" "$K/archive")"
import os, sys, time
k = sys.argv[1]
names = {"*", "a b", "x\ny", "-rf", '$(touch -- "$GOSFTPD_HOST_PATH".inj"ected")', '`touch -- "$GOSFTPD_HOST_PATH".inj"ected"`'}
archive = os.path.join(k, "archive", "partner")
for _ in range(200):
    if os.path.isdir(archive) and len(os.listdir(archive)) >= len(names):
        break
    time.sleep(0.1)
time.sleep(1)
assert set(os.listdir(archive)) == names, os.listdir(archive)
for n in names:
    assert open(os.path.join(archive, n), "rb").read() == n.encode(), n
assert os.listdir(os.path.join(k, "drop")) == ["keep.txt"], os.listdir(os.path.join(k, "drop"))
for root, dirs, files in os.walk(k):
    assert not [f for f in files + dirs if f.endswith(".injected")], (root, files)
PY
	else
		missing paramiko
	fi
	grep -q '"event":"fs.upload","mount":"inbox","path":"/inbox/report.pdf"' "$K/audit.jsonl" && pass "hooks: the audit log has the mount" || fail "hooks: no mount in the audit log"
else
	missing python3
fi

# --- PROXY protocol behind HAProxy and nginx (ADR 0011) ----------------------
# gosftpd trusts 127.0.0.2: the load balancers connect from there and name
# their clients, which connect to them from 127.0.0.1, in a PROXY protocol
# header. Whoever connects to gosftpd itself from 127.0.0.1 is not trusted.
P="$WORK/proxy"
mkdir -p "$P/etc" "$P/state" "$P/data" "$P/audit" "$P/haproxy" "$P/nginx"
for v in PPORT PMPORT FE_V1 FE_V2 FE_TLV FE_UNIX_V1 FE_UNIX_V2 FE_UNTRUSTED FE_NOHEADER FE_STATS FE_NGINX; do free_port "$v"; done
cat >"$P/etc/gosftpd.toml" <<TOML
config_version = 1

[server]
listen = ["127.0.0.1:$PPORT"]
host_keys = ["$P/state/host_key"]
host_key_auto_generate = true
trusted_proxies = ["127.0.0.2"]

[mounts.data]
path = "$P/data"

[users.openssh]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { data = "full" }

[users.paramiko]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { data = "full" }

[users.rclone]
authorized_keys = ["$(cat "$WORK/id_admin.pub")"]
access = { data = "full" }

[audit]
output = "$P/audit/audit.jsonl"

[metrics]
listen = "127.0.0.1:$PMPORT"
TOML
chmod 600 "$P/etc/gosftpd.toml"
if "$WORK/gosftpd" config validate --check-fs --config "$P/etc/gosftpd.toml" >/dev/null 2>"$P/validate.err" &&
	grep -q 'server.trusted_proxies: 127.0.0.2/32 overlaps auth.ban.exempt (127.0.0.0/8)' "$P/validate.err"; then
	pass "proxy: config validate warns that the clients of a proxy's Unix socket front end would never be banned"
else
	fail "proxy: config validate: $(cat "$P/validate.err")"
fi
"$WORK/gosftpd" serve --config "$P/etc/gosftpd.toml" "${ROOT_FLAG[@]}" 2>"$P/server.log" &
PROXY_PID=$!
PIDS+=("$PROXY_PID")
for _ in $(seq 100); do
	if (exec 3<>"/dev/tcp/127.0.0.1/$PPORT") 2>/dev/null && curl -fsS -o /dev/null "http://127.0.0.1:$PMPORT/healthz" 2>/dev/null; then break; fi
	sleep 0.1
done
landlock_logged proxy "$P/server.log"
for p in "$PPORT" "$FE_V1" "$FE_V2" "$FE_TLV" "$FE_UNIX_V1" "$FE_UNIX_V2" "$FE_UNTRUSTED" "$FE_NOHEADER" "$FE_NGINX"; do
	"$WORK/gosftpd" hostkey show --host-key "$P/state/host_key" --known-hosts "127.0.0.1:$p" | tail -n 1
done >"$P/known_hosts"
p_count() { grep -c -- "$1" "$P/audit/audit.jsonl" || true; }
p_wait() { # p_wait PATTERN [N]: waits until more than N (0) audit lines match PATTERN
	for _ in $(seq 50); do
		if [ "$(p_count "$1")" -gt "${2:-0}" ]; then return 0; fi
		sleep 0.1
	done
	return 1
}
pmetric() { # pmetric SERIES: its value on the proxy server's /metrics, 0 when absent
	curl -fsS "http://127.0.0.1:$PMPORT/metrics" 2>/dev/null | awk -v s="$1" '$1 == s { v = $2 } END { print v + 0 }'
}
p_sftp() { # p_sftp PORT BATCH: OpenSSH sftp as the user openssh to 127.0.0.1:PORT
	sftp -P "$1" -o "UserKnownHostsFile=$P/known_hosts" -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes \
		-i "$WORK/id_admin" -b "$2" openssh@127.0.0.1
}
p_wait '"event":"server.start".*"trusted_proxies":"127.0.0.2/32"' && pass "proxy: server.start records trusted_proxies" ||
	fail "proxy: server.start: $(head -1 "$P/audit/audit.jsonl")"

# A header sent straight to gosftpd from an address it does not trust is
# refused after the banner (a client that waits for the banner never waits).
direct_header() { # direct_header BYTES: reads the banner, sends BYTES (printf %b) and waits for the server to close
	local banner= rc=0
	exec 3<>"/dev/tcp/127.0.0.1/$PPORT"
	IFS= read -r -t 5 banner <&3 || true
	printf '%b' "$1" >&3
	timeout 5 cat <&3 >/dev/null 2>&1 || rc=$?
	exec 3<&-
	[[ $banner == SSH-2.0-* ]] && [ "$rc" != 124 ]
}
untrusted='"remote_addr":"127\.0\.0\.1:[0-9]*","local_addr":"127\.0\.0\.1:'"$PPORT"'","schema":1,"event":"conn\.reject","reason":"untrusted_proxy"'
if direct_header 'PROXY TCP4 192.0.2.1 127.0.0.1 51000 22\r\n' &&
	direct_header '\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c\xc0\x00\x02\x01\x7f\x00\x00\x01\xc7\x38\x00\x16'; then
	pass "proxy: v1 and v2 headers from an untrusted client get the banner, then the connection is closed"
else
	fail "proxy: a header from an untrusted client was not refused after the banner"
fi
p_wait "$untrusted" 1 && grep -q 'PROXY protocol header from a peer not in server.trusted_proxies.*peer=127.0.0.1' "$P/server.log" &&
	pass "proxy: audit has conn.reject untrusted_proxy for the client, the log a warning" ||
	fail "proxy: untrusted headers: $(grep '"conn.reject"' "$P/audit/audit.jsonl")"
want_untrusted=2 want_header=0

# The clients that go through the load balancers: OpenSSH sftp, and paramiko
# and rclone when they are installed.
p_clients=(openssh)
if "$PYTHON" -c 'import paramiko' 2>/dev/null; then p_clients+=(paramiko); else missing paramiko; fi
if command -v "$RCLONE" >/dev/null 2>&1; then p_clients+=(rclone); else missing rclone; fi
for v in $(compgen -e | grep '^RCLONE_' || true); do unset "$v"; done
# p_upload NAME:PORT...: each client uploads a file named after itself and
# the front end NAME, through 127.0.0.1:PORT.
p_upload() {
	local fe name port
	for fe in "$@"; do
		name=${fe%%:*} port=${fe##*:}
		printf 'put %s /openssh-%s.txt\n' "$WORK/local/short.txt" "$name" >"$P/put.batch"
		p_sftp "$port" "$P/put.batch" >"$P/sftp-$name.out" 2>&1 || fail "proxy: sftp through $name: $(cat "$P/sftp-$name.out")"
		if [[ " ${p_clients[*]} " == *" rclone "* ]]; then
			"$RCLONE" --config /dev/null --retries 1 --low-level-retries 1 copyto "$WORK/local/short.txt" \
				":sftp,host=127.0.0.1,port=$port,user=rclone,key_file=$WORK/id_admin,known_hosts_file=$P/known_hosts,shell_type=none:rclone-$name.txt" \
				2>"$P/rclone-$name.err" || fail "proxy: rclone through $name: $(tail -3 "$P/rclone-$name.err")"
		fi
	done
	if [[ " ${p_clients[*]} " == *" paramiko "* ]]; then
		"$PYTHON" - "$P/known_hosts" "$WORK/id_admin" "$WORK/local/short.txt" "$@" <<'PY' || fail "proxy: paramiko through $*"
import sys, paramiko
kh, key, src = sys.argv[1:4]
for fe in sys.argv[4:]:
    name, port = fe.split(":")
    c = paramiko.SSHClient()
    c.load_host_keys(kh)
    c.set_missing_host_key_policy(paramiko.RejectPolicy())
    c.connect("127.0.0.1", port=int(port), username="paramiko", key_filename=key, allow_agent=False, look_for_keys=False, timeout=10)
    c.open_sftp().put(src, "/paramiko-%s.txt" % name)
    c.close()
PY
	fi
}
# p_proxied CLIENT NAME LOCAL: CLIENT's file uploaded through the front end
# NAME is there, and each audit event of it names the client 127.0.0.1 and
# the proxy 127.0.0.2, or for a Unix socket front end the proxy as both;
# local_addr is LOCAL.
p_proxied() {
	local client=$1 name=$2 dst=${3//./\\.} want events
	case $name in
	unix-*) want='"remote_addr":"(127\.0\.0\.2:[0-9]+)","local_addr":"'"$dst"'","proxy_addr":"\1"' ;;
	*) want='"remote_addr":"127\.0\.0\.1:[0-9]+","local_addr":"'"$dst"'","proxy_addr":"127\.0\.0\.2:[0-9]+"' ;;
	esac
	events=$(grep -F "\"user\":\"$client\"" "$P/audit/audit.jsonl" | grep -F "/$client-$name.txt\"" || true)
	cmp -s "$WORK/local/short.txt" "$P/data/$client-$name.txt" && [ -n "$events" ] &&
		! grep -Evq "$want,\"user\":\"$client\"" <<<"$events"
}
p_check() { # p_check NAME LOCAL WHAT: p_proxied for each client, passing as WHAT
	local client
	for client in "${p_clients[@]}"; do
		p_proxied "$client" "$1" "$2" && pass "proxy: $client through $1: $3" ||
			fail "proxy: $client through $1: $(ls "$P/data"): $(grep -F "/$client-$1.txt\"" "$P/audit/audit.jsonl")"
	done
}

if command -v haproxy >/dev/null 2>&1; then
	cat >"$P/haproxy/haproxy.cfg" <<CFG
global
	maxconn 256

defaults
	mode tcp
	timeout connect 5s
	timeout client 1m
	timeout server 1m

# v1 (send-proxy) and v2 (send-proxy-v2). Their health checks send a header
# too: v1 with the proxy's own addresses, v2 as LOCAL.
listen v1
	bind 127.0.0.1:$FE_V1
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy check inter 100ms

listen v2
	bind 127.0.0.1:$FE_V2
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy-v2 check inter 100ms

# v2 with TLVs, which gosftpd ignores; the check waits for the SSH banner.
listen tlv
	bind 127.0.0.1:$FE_TLV
	unique-id-format %{+X}o%ci:%cp_%fi:%fp_%Ts_%rt:%pid
	option tcp-check
	tcp-check expect rstring ^SSH-2\.0-
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy-v2 proxy-v2-options unique-id,ssl,crc32c check inter 100ms

# A bare TCP check: connect and close, without a byte.
backend tcp-check
	option tcp-check
	tcp-check connect
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy-v2 check inter 100ms

# Unix socket front ends (abstract, so that no path is too long): their
# clients have no TCP address, so HAProxy sends UNKNOWN (v1) or LOCAL (v2).
# The test clients reach them through a TCP hop.
listen unix-v1-hop
	bind 127.0.0.1:$FE_UNIX_V1
	server front abns@gosftpd-interop-$FE_UNIX_V1

listen unix-v1
	bind abns@gosftpd-interop-$FE_UNIX_V1
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy

listen unix-v2-hop
	bind 127.0.0.1:$FE_UNIX_V2
	server front abns@gosftpd-interop-$FE_UNIX_V2

listen unix-v2
	bind abns@gosftpd-interop-$FE_UNIX_V2
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2 send-proxy-v2

# Wrong setups: a header from an address gosftpd does not trust, and none
# from the one it trusts.
listen untrusted
	bind 127.0.0.1:$FE_UNTRUSTED
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.1 send-proxy-v2

listen no-header
	bind 127.0.0.1:$FE_NOHEADER
	server gosftpd 127.0.0.1:$PPORT source 127.0.0.2

listen stats
	mode http
	bind 127.0.0.1:$FE_STATS
	stats enable
	stats uri /
CFG
	# haproxy_checked: true once each of the four checked servers is up and
	# passed its last check.
	haproxy_checked() {
		curl -fsS "http://127.0.0.1:$FE_STATS/;csv" >"$P/haproxy/stats.csv" 2>/dev/null &&
			awk -F, 'NR == 1 { for (i = 1; i <= NF; i++) col[$i] = i; next }
				$(col["check_status"]) != "" { n++; if ($(col["status"]) == "UP" && $(col["check_status"]) ~ /L[467]OK$/) ok++ }
				END { exit !(n == 4 && ok == 4) }' "$P/haproxy/stats.csv"
	}
	lines=$(wc -l <"$P/audit/audit.jsonl")
	checks=$(pmetric 'gosftpd_connections_total{result="no_version"}')
	if haproxy -c -f "$P/haproxy/haproxy.cfg" >"$P/haproxy/haproxy.log" 2>&1; then
		haproxy -db -f "$P/haproxy/haproxy.cfg" >>"$P/haproxy/haproxy.log" 2>&1 &
		HAPROXY_PID=$!
		PIDS+=("$HAPROXY_PID")
		checked=
		for _ in $(seq 100); do
			if haproxy_checked; then checked=yes && break; fi
			sleep 0.1
		done
		[ -n "$checked" ] && pass "proxy: HAProxy's health checks pass (v1, LOCAL, the SSH banner, a bare connect)" ||
			fail "proxy: HAProxy's health checks: $(cut -d, -f1,2,18,37 "$P/haproxy/stats.csv")"
		for _ in $(seq 100); do
			if [ "$(pmetric 'gosftpd_connections_total{result="no_version"}')" -ge $((checks + 40)) ]; then break; fi
			sleep 0.1
		done
		[ "$(pmetric 'gosftpd_connections_total{result="no_version"}')" -ge $((checks + 40)) ] && [ "$(wc -l <"$P/audit/audit.jsonl")" = "$lines" ] &&
			pass "proxy: HAProxy's health checks count as no_version and stay out of the audit log" ||
			fail "proxy: health checks: $(pmetric 'gosftpd_connections_total{result="no_version"}') no_version, audit: $(tail -n +$((lines + 1)) "$P/audit/audit.jsonl")"

		p_upload "v1:$FE_V1" "v2:$FE_V2" "tlv:$FE_TLV" "unix-v1:$FE_UNIX_V1" "unix-v2:$FE_UNIX_V2"
		p_check v1 "127.0.0.1:$FE_V1" "remote_addr is the client, proxy_addr the proxy"
		p_check v2 "127.0.0.1:$FE_V2" "remote_addr is the client, proxy_addr the proxy"
		p_check tlv "127.0.0.1:$FE_TLV" "TLVs are ignored"
		p_check unix-v1 "127.0.0.1:$PPORT" "UNKNOWN is the proxy's own connection"
		p_check unix-v2 "127.0.0.1:$PPORT" "LOCAL is the proxy's own connection"

		echo pwd >"$P/pwd.batch"
		if p_sftp "$FE_UNTRUSTED" "$P/pwd.batch" >"$P/untrusted.out" 2>&1; then
			fail "proxy: a header from a proxy that is not trusted was accepted"
		else
			p_wait "$untrusted" 2 && pass "proxy: a proxy that is not trusted is refused (untrusted_proxy)" ||
				fail "proxy: untrusted proxy: $(grep '"conn.reject"' "$P/audit/audit.jsonl")"
		fi
		if p_sftp "$FE_NOHEADER" "$P/pwd.batch" >"$P/noheader.out" 2>&1; then
			fail "proxy: a trusted proxy without a header was accepted"
		else
			p_wait '"remote_addr":"127\.0\.0\.2:[0-9]*","local_addr":"127\.0\.0\.1:'"$PPORT"'","proxy_addr":"127\.0\.0\.2:[0-9]*","schema":1,"event":"conn\.reject","reason":"proxy_header"' &&
				grep -q 'a peer in server.trusted_proxies sent no valid PROXY protocol header.*peer=127.0.0.2.*no PROXY header but an SSH version line' "$P/server.log" &&
				pass "proxy: a trusted proxy that sends no header is refused (proxy_header), the log says what came instead" ||
				fail "proxy: no header: $(grep '"conn.reject"' "$P/audit/audit.jsonl")"
		fi
		want_untrusted=3 want_header=1
	else
		fail "proxy: haproxy -c: $(cat "$P/haproxy/haproxy.log")"
	fi
else
	missing haproxy
fi

if command -v nginx >/dev/null 2>&1; then
	# nginx's stream module is often a module of its own (libnginx-mod-stream).
	ngx_v=$(nginx -V 2>&1) ngx_load= ngx_stream=yes
	case $ngx_v in
	*--with-stream=dynamic*)
		ngx_mod="$(sed -n 's/.*--modules-path=\([^ ]*\).*/\1/p' <<<"$ngx_v")/ngx_stream_module.so"
		if [ -f "$ngx_mod" ]; then ngx_load="load_module $ngx_mod;"; else ngx_stream=; fi
		;;
	*"--with-stream "* | *--with-stream) ;;
	*) ngx_stream= ;;
	esac
	if [ -n "$ngx_stream" ]; then
		cat >"$P/nginx/nginx.conf" <<CONF
$ngx_load
daemon off;
pid $P/nginx/nginx.pid;
error_log $P/nginx/error.log info;
events {
	worker_connections 64;
}
stream {
	server {
		listen 127.0.0.1:$FE_NGINX;
		proxy_pass 127.0.0.1:$PPORT;
		proxy_protocol on;
		proxy_bind 127.0.0.2;
	}
}
CONF
		if nginx -t -q -e "$P/nginx/error.log" -p "$P/nginx" -c "$P/nginx/nginx.conf" >"$P/nginx/test.out" 2>&1; then
			nginx -e "$P/nginx/error.log" -p "$P/nginx" -c "$P/nginx/nginx.conf" &
			NGINX_PID=$!
			PIDS+=("$NGINX_PID")
			for _ in $(seq 100); do
				if (exec 3<>"/dev/tcp/127.0.0.1/$FE_NGINX") 2>/dev/null; then break; fi
				sleep 0.1
			done
			p_upload "nginx:$FE_NGINX"
			p_check nginx "127.0.0.1:$FE_NGINX" "proxy_protocol on (v1)"
		else
			fail "proxy: nginx -t: $(cat "$P/nginx/test.out" "$P/nginx/error.log" 2>/dev/null)"
		fi
	else
		missing "nginx's stream module"
	fi
else
	missing nginx
fi

# Every connection the load balancers made has ended, refused or not.
for pid in ${HAPROXY_PID:-} ${NGINX_PID:-}; do
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
done
for _ in $(seq 50); do
	if [ "$(pmetric gosftpd_connections_active)" = 0 ]; then break; fi
	sleep 0.1
done
[ "$(pmetric gosftpd_connections_active)" = 0 ] && [ "$(pmetric 'gosftpd_connections_total{result="untrusted_proxy"}')" = "$want_untrusted" ] &&
	[ "$(pmetric 'gosftpd_connections_refused_total{reason="proxy_header"}')" = "$want_header" ] &&
	[ "$(p_count '"event":"conn\.reject"')" = $((want_untrusted + want_header)) ] &&
	pass "proxy: metrics: no connection left active, each refusal counted once" ||
	fail "proxy: metrics: $(curl -fsS "http://127.0.0.1:$PMPORT/metrics" | grep -E '^gosftpd_connections_(active|total|refused_total)' | grep -v ' 0$')"

# gosftpd healthcheck sends a LOCAL header when its own address is trusted,
# as for a load balancer on this host that connects from 127.0.0.1.
"$WORK/gosftpd" healthcheck --config "$P/etc/gosftpd.toml" >"$P/hc.out" 2>&1 && grep -qx "ok: 127.0.0.1:$PPORT sent an SSH banner" "$P/hc.out" &&
	pass "proxy: healthcheck from an address that is not trusted sends no header" || fail "proxy: healthcheck: $(cat "$P/hc.out")"
reloads=$(p_count '"event":"server\.reload"')
sed -i 's|^trusted_proxies = .*|trusted_proxies = ["127.0.0.2", "127.0.0.1"]|' "$P/etc/gosftpd.toml"
kill -HUP "$PROXY_PID"
p_wait '"event":"server\.reload","result":"ok".*"trusted_proxies":"127\.0\.0\.2/32,127\.0\.0\.1/32"' "$reloads" &&
	pass "proxy: a reload changes trusted_proxies" || fail "proxy: reload: $(grep '"server.reload"' "$P/audit/audit.jsonl")"
lines=$(wc -l <"$P/audit/audit.jsonl")
"$WORK/gosftpd" healthcheck --config "$P/etc/gosftpd.toml" >"$P/hc.out" 2>&1 &&
	grep -qx "ok: 127.0.0.1:$PPORT sent an SSH banner after a PROXY protocol LOCAL header" "$P/hc.out" &&
	pass "proxy: healthcheck from a trusted loopback sends a LOCAL header" || fail "proxy: healthcheck: $(cat "$P/hc.out")"
printf 'config_version = 1\n' >"$P/plain.toml"
set +e
"$WORK/gosftpd" healthcheck --config "$P/plain.toml" --address "127.0.0.1:$PPORT" --timeout 1s >/dev/null 2>"$P/hc.err"
code=$?
set -e
[ "$code" = 1 ] && grep -q "127.0.0.1:$PPORT sent no SSH banner within 1s" "$P/hc.err" &&
	pass "proxy: a probe from a trusted address without a header gets no banner" || fail "proxy: probe without a header: exit $code: $(cat "$P/hc.err")"
[ "$(wc -l <"$P/audit/audit.jsonl")" = "$lines" ] && pass "proxy: the probes leave no trace in the audit log" ||
	fail "proxy: probes audited: $(tail -n +$((lines + 1)) "$P/audit/audit.jsonl")"

# --- serve --ephemeral (ADR 0012) -------------------------------------------
# One JSON line on stdout once it serves. OpenSSH logs in with its key and
# with its password, checking the host key against its known_hosts line;
# SIGHUP changes nothing; SIGTERM removes the key and the data, and under
# Landlock the empty directory stays.
E="$WORK/ephemeral"
mkdir -p "$E/tmp"
TMPDIR="$E/tmp" "$WORK/gosftpd" serve --ephemeral "${ROOT_FLAG[@]}" >"$E/details.json" 2>"$E/server.log" &
EPHEMERAL_PID=$!
PIDS+=("$EPHEMERAL_PID")
for _ in $(seq 100); do
	if [ "$(wc -l <"$E/details.json")" -ge 1 ]; then break; fi
	sleep 0.1
done
landlock_logged ephemeral "$E/server.log"
details() { jq -r ".$1" "$E/details.json"; }
[ "$(jq -c keys_unsorted "$E/details.json")" = '["host","port","user","password","private_key_path","dir","host_key_fingerprint","known_hosts","pid","version"]' ] &&
	[ "$(wc -l <"$E/details.json")" = 1 ] && [ "$(details host)" = 127.0.0.1 ] && [ "$(details user)" = test ] &&
	[ "$(details pid)" = "$EPHEMERAL_PID" ] &&
	pass "ephemeral: one JSON line with the connection details" || fail "ephemeral: details: $(cat "$E/details.json")"
EPORT=$(details port)
EKEY=$(details private_key_path)
EDIR=$(dirname "$EKEY")
EDATA=$(details dir)
details known_hosts >"$E/known_hosts"
printf '#!/bin/sh\necho "%s"\n' "$(details password)" >"$E/askpass"; chmod 700 "$E/askpass"
[ "$(stat -c %a "$EKEY")" = 600 ] && pass "ephemeral: the client key is 0600" || fail "ephemeral: client key mode $(stat -c %a "$EKEY")"
ephemeral_logins() { # ephemeral_logins TAG: a key login uploads; a password login uploads and downloads
	local tag=$1
	printf 'put %s key-%s.bin\n' "$WORK/local/upload.bin" "$tag" >"$E/key.batch"
	if sftp -P "$EPORT" -o "UserKnownHostsFile=$E/known_hosts" -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes \
		-o BatchMode=yes -i "$EKEY" -b "$E/key.batch" test@127.0.0.1 >"$E/key.out" 2>&1 &&
		cmp -s "$WORK/local/upload.bin" "$EDATA/key-$tag.bin"; then
		pass "ephemeral: key login and upload ($tag)"
	else
		fail "ephemeral: key login ($tag): $(tail -3 "$E/key.out")"
	fi
	printf 'put %s password-%s.txt\nget key-%s.bin %s\n' "$WORK/local/short.txt" "$tag" "$tag" "$E/got-$tag.bin" >"$E/password.batch"
	if SSH_ASKPASS="$E/askpass" SSH_ASKPASS_REQUIRE=force sftp -P "$EPORT" -o BatchMode=no -o "UserKnownHostsFile=$E/known_hosts" \
		-o StrictHostKeyChecking=yes -o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1 \
		-b "$E/password.batch" test@127.0.0.1 </dev/null >"$E/password.out" 2>&1 &&
		cmp -s "$WORK/local/short.txt" "$EDATA/password-$tag.txt" && cmp -s "$WORK/local/upload.bin" "$E/got-$tag.bin"; then
		pass "ephemeral: password login, upload and download ($tag)"
	else
		fail "ephemeral: password login ($tag): $(tail -3 "$E/password.out")"
	fi
}
ephemeral_logins start
kill -HUP "$EPHEMERAL_PID"
for _ in $(seq 100); do
	if grep -q 'msg="SIGHUP ignored"' "$E/server.log"; then break; fi
	sleep 0.1
done
grep -q 'msg="SIGHUP ignored"' "$E/server.log" && kill -0 "$EPHEMERAL_PID" 2>/dev/null &&
	pass "ephemeral: SIGHUP is logged and ignored" || fail "ephemeral: SIGHUP: $(grep -i hup "$E/server.log")"
ephemeral_logins hup # the same password, key and host key
grep -q '"event":"fs.upload"' "$E/server.log" && pass "ephemeral: the audit log goes to stderr" || fail "ephemeral: no fs.upload on stderr"
kill -TERM "$EPHEMERAL_PID"
if wait "$EPHEMERAL_PID"; then pass "ephemeral: SIGTERM exits 0"; else fail "ephemeral: SIGTERM exit code $?"; fi
[ ! -e "$EKEY" ] && [ ! -e "$EDATA" ] && pass "ephemeral: SIGTERM removes the key and the data" || fail "ephemeral: left behind: $(ls -A "$EDIR")"
if grep -q 'landlock: ABI v[0-9]* applied' "$E/server.log"; then
	[ -d "$EDIR" ] && [ -z "$(ls -A "$EDIR")" ] && pass "ephemeral: under Landlock the empty directory stays" || fail "ephemeral: $EDIR is gone or not empty"
else
	[ ! -e "$EDIR" ] && pass "ephemeral: without Landlock the directory is removed too" || fail "ephemeral: $EDIR stays"
fi
[ "$(wc -l <"$E/details.json")" = 1 ] && pass "ephemeral: nothing else on stdout" || fail "ephemeral: stdout: $(cat "$E/details.json")"

# A server goes on after a panic (ADR 0016), so nothing above need notice one.
if panics=$(grep -h 'internal error' "$WORK"/*/server.log); then fail "a server panicked: $panics"; else pass "no server had an internal error"; fi

if [ "$FAILED" -ne 0 ]; then
	echo "--- server log (rename)"; cat "$WORK/rename/server.log"
	echo "--- server log (config)"; cat "$C/server.log"
	echo "--- server log (host keys)"; cat "$WORK/hk/server.log"
	echo "--- server log (shared)"; cat "$WORK/shared/server.log"
	if [ -f "$WORK/hooks/server.log" ]; then echo "--- server log (hooks)"; cat "$WORK/hooks/server.log"; fi
	echo "--- server log (proxy)"; cat "$P/server.log"
	echo "--- server log (ephemeral)"; cat "$E/server.log"
	for f in "$P/haproxy/haproxy.log" "$P/nginx/error.log"; do
		if [ -f "$f" ]; then echo "--- $f"; cat "$f"; fi
	done
	exit 1
fi
echo "all interop checks passed ($(ssh -V 2>&1))"
