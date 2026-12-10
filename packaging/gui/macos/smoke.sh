#!/usr/bin/env bash
# The macOS app's smoke test (ADR 0013, "macOS, in CI"), for a macOS runner
# that nobody sits at:
# - the state directory is set up with the commands the GUI's first share
#   runs (gosftpd init, then user add with a key), for a folder outside
#   Desktop, Documents and Downloads, which would ask for a permission;
# - the app, run from the mounted .dmg as it is, starts sharing at launch
#   (--start-sharing), as its Start sharing button does;
# - OpenSSH sftp uploads a file, which lands in the folder and in the audit
#   log as fs.upload;
# - once the GUI is killed, no gosftpd of it is left (--stop-on-stdin-eof).
# It does not drive the window: that needs the Accessibility permission.
#
# It uses the user's own state directory, ~/Library/Application
# Support/gosftpd-gui, which must not exist yet: run it on a throwaway
# machine.
#
# usage: packaging/gui/macos/smoke.sh DMG
set -euo pipefail

if [ $# -ne 1 ]; then
	echo "usage: packaging/gui/macos/smoke.sh DMG" >&2
	exit 2
fi
dmg=$1
state="$HOME/Library/Application Support/gosftpd-gui"
if [ -e "$state" ]; then
	echo "packaging/gui/macos/smoke.sh: $state exists: run it on a throwaway machine" >&2
	exit 2
fi
fail() {
	echo "FAIL: $*" >&2
	[ ! -f "$tmp/gui.log" ] || { echo "== the GUI's output" >&2 && cat "$tmp/gui.log" >&2; }
	exit 1
}

tmp=$(mktemp -d)
mkdir "$tmp/mnt" "$tmp/share"
hdiutil attach -quiet -readonly -nobrowse -mountpoint "$tmp/mnt" "$dmg"
gui_pid=
cleanup() {
	[ -z "$gui_pid" ] || kill "$gui_pid" 2>/dev/null || true
	hdiutil detach -quiet "$tmp/mnt" || hdiutil detach -quiet -force "$tmp/mnt" || true
}
trap cleanup EXIT
app=$tmp/mnt/gosftpd-gui.app
gosftpd=$app/Contents/MacOS/gosftpd
share=$tmp/share
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')

echo "== the state directory, as the GUI's first share writes it"
mkdir -p "$state"
chmod 0700 "$state"
"$gosftpd" init --force --out "$state/config.toml" --state-dir "$state" \
	--no-user --no-create --disconnect-removed-users --audit-output "$state/audit/audit.jsonl" \
	--on-conflict rename --listen "127.0.0.1:$port" --dir "inbox=$share"
ssh-keygen -q -t ed25519 -N '' -C partner -f "$tmp/id"
"$gosftpd" user add partner --key "$(cat "$tmp/id.pub")" --write --config "$state/config.toml" --access inbox=upload

echo "== the app, sharing at launch"
"$app/Contents/MacOS/gosftpd-gui" --start-sharing >"$tmp/gui.log" 2>&1 &
gui_pid=$!
for _ in $(seq 120); do
	nc -z 127.0.0.1 "$port" 2>/dev/null && break
	kill -0 "$gui_pid" 2>/dev/null || fail "the GUI exited"
	sleep 1
done
nc -z 127.0.0.1 "$port" 2>/dev/null || fail "nothing listens on 127.0.0.1:$port after two minutes"
pgrep -f "$gosftpd serve" >/dev/null || fail "no gosftpd from the app serves"

echo "== an upload with OpenSSH sftp"
printf 'uploaded by the smoke test\n' >"$tmp/hello.txt"
sftp -q -b - -i "$tmp/id" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
	-P "$port" partner@127.0.0.1 <<EOF || fail "sftp failed"
put $tmp/hello.txt hello.txt
EOF
cmp -s "$tmp/hello.txt" "$share/hello.txt" || fail "the upload is not in the shared folder"
for _ in $(seq 20); do
	grep '"event":"fs.upload"' "$state/audit/audit.jsonl" 2>/dev/null | grep -q 'hello.txt' && break
	sleep 0.5
done
grep '"event":"fs.upload"' "$state/audit/audit.jsonl" | grep -q 'hello.txt' || fail "no fs.upload of hello.txt in the audit log"

echo "== the GUI killed: its gosftpd stops"
kill -KILL "$gui_pid"
wait "$gui_pid" 2>/dev/null || true
gui_pid=
for _ in $(seq 60); do
	pgrep -f "$gosftpd serve" >/dev/null || break
	sleep 0.5
done
! pgrep -f "$gosftpd serve" >/dev/null || fail "gosftpd still runs after the GUI was killed"
! nc -z 127.0.0.1 "$port" 2>/dev/null || fail "127.0.0.1:$port still listens after the GUI was killed"
echo "ok: the app shared a folder, took an upload and left no gosftpd behind"
