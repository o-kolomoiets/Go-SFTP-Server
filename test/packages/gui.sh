#!/usr/bin/env bash
# A package of gosftpd-gui on a fresh system of its kind, as the CI job
# "gui-packages" runs it (ADR 0013): in the debian-12, debian-13, el9 (with
# EPEL) and arch containers of test/packages and in Fedora's, through
# test/packages/gui-containers.sh, and on the ubuntu-24.04 runner itself.
# - The install, with the system's package manager: its dependencies are
#   the system's Qt 6.
# - gosftpd-gui --version, and the gosftpd it carries at its path (never
#   one found in PATH): its version, the same.
# - No library missing for either binary; Qt's X11 platform plugin
#   present, without which the GUI does not start.
# - The GUI started on that plugin under Xvfb, as an ordinary user: it
#   must still run after 5 seconds, with no error from Qt's
#   platform plugin or its own start.
# - The desktop entry, the icon and the notices of ADR 0013's "LGPLv3".
# - The removal: nothing of the package left.
#
# Usage: test/packages/gui.sh FORMAT FILE VERSION
# FORMAT is deb, rpm or archlinux. It changes the system: it refuses to run
# unless CI=true or GOSFTPD_PACKAGES_TEST=1.
set -euo pipefail

if [ $# -ne 3 ] || ! [[ $1 =~ ^(deb|rpm|archlinux)$ ]]; then
	echo "usage: test/packages/gui.sh deb|rpm|archlinux FILE VERSION" >&2
	exit 2
fi
format=$1 file=$(realpath "$2") version=$3
if [ "${CI:-}" != true ] && [ -z "${GOSFTPD_PACKAGES_TEST:-}" ]; then
	echo "test/packages/gui.sh installs and removes gosftpd-gui; run it on a throwaway machine with GOSFTPD_PACKAGES_TEST=1" >&2
	exit 2
fi

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

echo "== install $(basename "$file")"
case $format in
deb)
	apt-get -qq update
	DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends "$file" >/dev/null
	gosftpd=/usr/libexec/gosftpd-gui/gosftpd docdir=/usr/share/doc/gosftpd-gui
	;;
rpm)
	dnf -q -y install "$file" >/dev/null
	gosftpd=/usr/libexec/gosftpd-gui/gosftpd docdir=/usr/share/doc/gosftpd-gui
	;;
archlinux)
	# A full upgrade first: Arch supports no partial upgrade, and the
	# image's libraries may be older than the ones Qt 6 is built against.
	pacman -Sy --noconfirm --needed archlinux-keyring >/dev/null
	pacman -Su --noconfirm >/dev/null
	pacman -U --noconfirm "$file" >/dev/null
	gosftpd=/usr/lib/gosftpd-gui/gosftpd docdir=/usr/share/licenses/gosftpd-gui
	;;
esac

echo "== the binaries"
got=$(gosftpd-gui --version)
[ "$got" = "gosftpd-gui $version" ] || fail "gosftpd-gui --version: $got, want gosftpd-gui $version"
[ "$(stat -c %a "$gosftpd")" = 755 ] || fail "$gosftpd: mode $(stat -c %a "$gosftpd")"
got=$("$gosftpd" version)
case $got in "gosftpd $version"*) ;; *) fail "$gosftpd version: $got, want gosftpd $version" ;; esac
for b in /usr/bin/gosftpd-gui "$gosftpd"; do
	# ldd exits 0 with a library missing; for the static gosftpd, 1.
	libs=$(ldd "$b" 2>&1 || true)
	if grep -q 'not found' <<<"$libs"; then
		echo "$libs" >&2
		fail "$b: a library is missing"
	fi
done
plugin=$(find /usr/lib* -path '*qt6/plugins/platforms/libqxcb.so' -print -quit 2>/dev/null)
[ -n "$plugin" ] || fail "Qt's X11 platform plugin (libqxcb.so) is not installed: the GUI would not start"
echo "Qt's X11 platform plugin: $plugin"

echo "== start under Xvfb"
case $format in
deb) DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends xvfb >/dev/null ;;
rpm) dnf -q -y install xorg-x11-server-Xvfb util-linux shadow-utils >/dev/null ;;
archlinux) pacman -S --noconfirm --needed xorg-server-xvfb >/dev/null ;;
esac
user=gosftpd-gui-test created="" xvfb="" gui=""
tmp=$(mktemp -d)
chmod 755 "$tmp"
if ! id "$user" >/dev/null 2>&1; then
	useradd -m "$user"
	created=1
fi
# Also on a failure: on the Ubuntu runner, which is no throwaway container,
# nothing of the test is left, and a user of that name made before is kept.
xvfb_stop() {
	if [ -n "$gui" ]; then kill "$gui" 2>/dev/null || true; wait "$gui" 2>/dev/null || true; fi
	if [ -n "$xvfb" ]; then kill "$xvfb" 2>/dev/null || true; wait "$xvfb" 2>/dev/null || true; fi
	if [ -n "$created" ]; then userdel -r "$user" 2>/dev/null || true; fi
	gui="" xvfb="" created=""
	rm -rf "$tmp"
}
trap xvfb_stop EXIT
Xvfb :77 -nolisten tcp >"$tmp/xvfb.log" 2>&1 &
xvfb=$!
for _ in $(seq 50); do [ -S /tmp/.X11-unix/X77 ] && break; sleep 0.1; done
[ -S /tmp/.X11-unix/X77 ] || fail "Xvfb did not start: $(cat "$tmp/xvfb.log")"
# xcb only: without the plugin Qt must fail, not fall back.
runuser -u "$user" -- env -i PATH=/usr/bin:/bin HOME="/home/$user" DISPLAY=:77 QT_QPA_PLATFORM=xcb \
	gosftpd-gui >"$tmp/gui.log" 2>&1 &
gui=$!
sleep 5
if ! kill -0 "$gui" 2>/dev/null; then
	cat "$tmp/gui.log" >&2
	fail "gosftpd-gui exited within 5 seconds under Xvfb"
fi
kill "$gui"
wait "$gui" || true
gui=""
if grep -i 'qt.qpa\|platform plugin' "$tmp/gui.log" >&2; then
	fail "Qt's platform plugin reported an error"
fi
# A failed start (no gosftpd, no state directory) says so on stderr, and
# then waits in a message box.
if grep '^gosftpd-gui:' "$tmp/gui.log" >&2; then
	fail "gosftpd-gui did not start"
fi
xvfb_stop
trap - EXIT
echo "gosftpd-gui ran for 5 seconds on Xvfb"

echo "== the files"
desktop=/usr/share/applications/gosftpd-gui.desktop
grep -qx 'Exec=gosftpd-gui' "$desktop" || fail "$desktop: no Exec=gosftpd-gui"
grep -qx 'Icon=gosftpd-gui' "$desktop" || fail "$desktop: no Icon=gosftpd-gui"
[ -f /usr/share/icons/hicolor/scalable/apps/gosftpd-gui.svg ] || fail "no icon"
for f in NOTICE LGPL-3.0 GPL-3.0 LICENSE THIRD_PARTY_LICENSES THIRD_PARTY_LICENSES.gosftpd; do
	[ -s "$docdir/$f" ] || fail "$docdir/$f is missing or empty"
done
grep -q 'github.com/mappu/miqt' "$docdir/THIRD_PARTY_LICENSES" || fail "THIRD_PARTY_LICENSES does not name miqt"
if [ "$format" = deb ]; then
	cmp -s "$docdir/copyright" "$docdir/NOTICE" || fail "the deb's copyright file is not the NOTICE"
fi

echo "== remove"
case $format in
deb) DEBIAN_FRONTEND=noninteractive apt-get -qq purge -y gosftpd-gui >/dev/null ;;
rpm) dnf -q -y remove gosftpd-gui >/dev/null ;;
archlinux) pacman -R --noconfirm gosftpd-gui >/dev/null ;;
esac
for p in /usr/bin/gosftpd-gui "$gosftpd" "$(dirname "$gosftpd")" "$desktop" "$docdir"; do
	[ ! -e "$p" ] || fail "$p is left after the removal"
done
echo "ok: $(basename "$file")"
