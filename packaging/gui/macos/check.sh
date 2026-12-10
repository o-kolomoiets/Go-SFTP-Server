#!/usr/bin/env bash
# Checks the macOS app in the .dmg that packaging/gui/macos/build.sh made
# (ADR 0013), on macOS, without installing it:
# - the app's ad-hoc signature, verified with what it seals;
# - Contents/MacOS/gosftpd is GOSFTPD, byte for byte, as GoReleaser builds
#   it for darwin/arm64, with the signature the Go linker gave it;
# - every Mach-O file is arm64 only, and loads Qt only from the app: the
#   build's path to Qt is gone;
# - gosftpd-gui --version and gosftpd version print VERSION, so dyld finds
#   every framework the GUI links (on an Apple silicon Mac only: an Intel
#   Mac, which can build the app, cannot run it);
# - Info.plist's version and minimum macOS, the icon and the notices.
#
# usage: packaging/gui/macos/check.sh DMG GOSFTPD VERSION
set -euo pipefail

if [ $# -ne 3 ]; then
	echo "usage: packaging/gui/macos/check.sh DMG GOSFTPD VERSION" >&2
	exit 2
fi
dmg=$1 gosftpd=$2 version=$3
fail() {
	echo "FAIL: $*" >&2
	exit 1
}

mnt=$(mktemp -d)
hdiutil attach -quiet -readonly -nobrowse -mountpoint "$mnt" "$dmg"
trap 'hdiutil detach -quiet "$mnt" || hdiutil detach -quiet -force "$mnt"' EXIT
app=$mnt/gosftpd-gui.app
[ -L "$mnt/Applications" ] || fail "the .dmg has no link to /Applications"

echo "== the signature"
codesign --verify --strict --deep --verbose=2 "$app"
sig=$(codesign --display --verbose=2 "$app" 2>&1)
grep -qx 'Signature=adhoc' <<<"$sig" || fail "the app is not signed ad hoc: $sig"
cmp "$gosftpd" "$app/Contents/MacOS/gosftpd" || fail "Contents/MacOS/gosftpd is not $gosftpd"
sig=$(codesign --display --verbose=2 "$app/Contents/MacOS/gosftpd" 2>&1)
grep -q 'flags=.*linker-signed' <<<"$sig" || fail "Contents/MacOS/gosftpd lost the Go linker's signature: $sig"

echo "== the Mach-O files"
count=0
while IFS= read -r -d '' f; do
	case $(file -b "$f") in
	*Mach-O*) ;;
	*) continue ;;
	esac
	count=$((count + 1))
	archs=$(lipo -archs "$f")
	[ "$archs" = arm64 ] || fail "${f#"$app"/}: $archs, not arm64 alone"
	# What it loads: the system's, or Qt's from the app (@rpath,
	# @executable_path, @loader_path).
	otool -L "$f" | tail -n +2 | awk '{ print $1 }' | while read -r dep; do
		case $dep in
		/usr/lib/* | /System/Library/* | @rpath/* | @executable_path/* | @loader_path/*) ;;
		*) fail "${f#"$app"/} loads $dep" ;;
		esac
	done
	otool -l "$f" | awk '$1 == "path" { print $2 }' | while read -r p; do
		case $p in
		@executable_path/* | @loader_path/*) ;;
		*) fail "${f#"$app"/} has the run path $p" ;;
		esac
	done
done < <(find "$app" -type f -print0)
[ "$count" -ge 6 ] || fail "only $count Mach-O files in the app"
for fw in QtCore QtGui QtWidgets QtDBus; do
	[ -d "$app/Contents/Frameworks/$fw.framework" ] || fail "no $fw.framework"
done
[ -f "$app/Contents/PlugIns/platforms/libqcocoa.dylib" ] || fail "no Cocoa platform plugin"
echo "$count Mach-O files, arm64; the app is $(du -sh "$app" | cut -f1), the .dmg $(du -h "$dmg" | cut -f1)"

echo "== the binaries"
if [ "$(uname -m)" = arm64 ]; then
	got=$("$app/Contents/MacOS/gosftpd-gui" --version)
	[ "$got" = "gosftpd-gui $version" ] || fail "gosftpd-gui --version: $got, want gosftpd-gui $version"
	got=$("$app/Contents/MacOS/gosftpd" version)
	case $got in "gosftpd $version"*) ;; *) fail "gosftpd version: $got, want gosftpd $version" ;; esac
else
	echo "not run: this Mac is $(uname -m), and the app is for arm64 only"
fi

echo "== Info.plist and the files"
plist=$app/Contents/Info.plist
short=${version#v}
short=${short%%-*}
[ "$(plutil -extract CFBundleShortVersionString raw "$plist")" = "$short" ] || fail "CFBundleShortVersionString is not $short"
[ "$(plutil -extract CFBundleExecutable raw "$plist")" = gosftpd-gui ] || fail "CFBundleExecutable is not gosftpd-gui"
minos=$(plutil -extract LSMinimumSystemVersion raw "$plist")
echo "the app's minimum macOS: $minos"
[ -s "$app/Contents/Resources/gosftpd-gui.icns" ] || fail "no icon"
for f in NOTICE LGPL-3.0 GPL-3.0 LICENSE THIRD_PARTY_LICENSES THIRD_PARTY_LICENSES.gosftpd; do
	[ -s "$app/Contents/Resources/$f" ] || fail "Contents/Resources/$f is missing or empty"
done
grep -q 'github.com/mappu/miqt' "$app/Contents/Resources/THIRD_PARTY_LICENSES" || fail "THIRD_PARTY_LICENSES does not name miqt"
! grep -q '@QT_VERSION@' "$app/Contents/Resources/NOTICE" || fail "the NOTICE does not name Qt's version"
echo "ok: $(basename "$dmg")"
