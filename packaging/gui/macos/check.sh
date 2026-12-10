#!/usr/bin/env bash
# Checks the macOS app in the .dmg that packaging/gui/macos/build.sh made
# (ADR 0013), on macOS, without installing it:
# - the app's ad-hoc signature, verified with what it seals;
# - Contents/MacOS/gosftpd is GOSFTPD, byte for byte, as GoReleaser builds
#   it for darwin/arm64, with the signature the Go linker gave it;
# - every Mach-O file is arm64 only, and loads Qt only from the app: the
#   build's path to Qt is gone, and each library it loads outside the
#   system is found in the app, as dyld would look for it;
# - gosftpd-gui --version and gosftpd version print VERSION, so dyld finds
#   every framework the GUI links (on an Apple silicon Mac only: an Intel
#   Mac, which can build the app, cannot run it);
# - Info.plist's version and minimum macOS, the icon and the notices, Qt's
#   third-party code among them.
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

files=$(mktemp)
mnt=$(mktemp -d)
hdiutil attach -quiet -readonly -nobrowse -mountpoint "$mnt" "$dmg"
trap 'rm -f "$files"; hdiutil detach -quiet "$mnt" || hdiutil detach -quiet -force "$mnt"' EXIT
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
macos=$app/Contents/MacOS
# expand PATH FILE: PATH with @executable_path and @loader_path as dyld
# reads them for FILE.
expand() {
	case $1 in
	@executable_path/*) echo "$macos/${1#@executable_path/}" ;;
	@loader_path/*) echo "$(dirname "$2")/${1#@loader_path/}" ;;
	*) echo "$1" ;;
	esac
}
# dyld looks for @rpath through the run paths of the file that loads it and
# of those that loaded that one, up to the GUI: a plugin has none of its own.
gui_rpaths=$(otool -l "$macos/gosftpd-gui" | awk '$1 == "path" { print $2 }')
find "$app" -type f -print0 >"$files"
count=0 loads=0
while IFS= read -r -d '' f; do
	case $(file -b "$f") in
	*Mach-O*) ;;
	*) continue ;;
	esac
	count=$((count + 1))
	archs=$(lipo -archs "$f")
	[ "$archs" = arm64 ] || fail "${f#"$app"/}: $archs, not arm64 alone"
	rpaths=$(otool -l "$f" | awk '$1 == "path" { print $2 }')
	while read -r p; do
		case $p in
		'' | @executable_path/* | @loader_path/*) ;;
		*) fail "${f#"$app"/} has the run path $p" ;;
		esac
	done <<<"$rpaths"
	# What it loads: the system's, or a file in the app. otool -L lists a
	# library's own install name first, which is not a load (an executable
	# or a plugin has none).
	id=$(otool -D "$f" | sed -n 2p) || id=
	while read -r dep; do
		if [ -z "$dep" ] || [ "$dep" = "$id" ]; then
			continue
		fi
		found=
		case $dep in
		/usr/lib/* | /System/Library/*) continue ;;
		@rpath/*)
			for p in $rpaths $gui_rpaths; do
				if [ -e "$(expand "$p" "$f")/${dep#@rpath/}" ]; then
					found=1
					break
				fi
			done
			;;
		@executable_path/* | @loader_path/*)
			[ ! -e "$(expand "$dep" "$f")" ] || found=1
			;;
		*) fail "${f#"$app"/} loads $dep" ;;
		esac
		[ -n "$found" ] || fail "${f#"$app"/} loads $dep, which is not in the app"
		loads=$((loads + 1))
	done <<<"$(otool -L "$f" | tail -n +2 | awk '{ print $1 }')"
done <"$files"
[ "$count" -ge 6 ] || fail "only $count Mach-O files in the app"
[ "$loads" -ge 4 ] || fail "only $loads libraries loaded from the app"
for fw in QtCore QtGui QtWidgets QtDBus; do
	[ -d "$app/Contents/Frameworks/$fw.framework" ] || fail "no $fw.framework"
done
[ -f "$app/Contents/PlugIns/platforms/libqcocoa.dylib" ] || fail "no Cocoa platform plugin"
echo "$count Mach-O files, arm64, $loads loads from the app; the app is $(du -sh "$app" | cut -f1), the .dmg $(du -h "$dmg" | cut -f1)"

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
for f in NOTICE LGPL-3.0 GPL-3.0 LICENSE THIRD_PARTY_LICENSES THIRD_PARTY_LICENSES.gosftpd THIRD_PARTY_LICENSES.qt; do
	[ -s "$app/Contents/Resources/$f" ] || fail "Contents/Resources/$f is missing or empty"
done
grep -q 'github.com/mappu/miqt' "$app/Contents/Resources/THIRD_PARTY_LICENSES" || fail "THIRD_PARTY_LICENSES does not name miqt"
for lib in PCRE2 HarfBuzz-NG LibPNG LibJPEG-turbo XSVG; do
	grep -q "^$lib " "$app/Contents/Resources/THIRD_PARTY_LICENSES.qt" || fail "THIRD_PARTY_LICENSES.qt does not name $lib"
done
! grep -q '@QT_VERSION@' "$app/Contents/Resources/NOTICE" || fail "the NOTICE does not name Qt's version"
echo "ok: $(basename "$dmg")"
