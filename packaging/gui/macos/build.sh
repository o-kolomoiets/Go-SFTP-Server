#!/usr/bin/env bash
# Builds gosftpd-gui.app for Apple silicon in a .dmg (make gui-macos; ADR
# 0013, "Packaging and signing", macOS):
#
#   out/gui-macos/gosftpd-gui_VERSION_macos_arm64.dmg
#   out/gui-macos/qtbase-everywhere-src-QT_VERSION.tar.xz
#                           the source of the Qt in the app, which the
#                           release attaches (LGPL-3.0)
#   out/gui-macos/gosftpd   the gosftpd in the app, as GoReleaser builds it
#                           for darwin/arm64, for the checks
#
# GOSFTPD_ONLY=1 builds only that gosftpd, on any system, and runs no
# third-party code: CI compares it with GoReleaser's darwin/arm64 binary.
#
# It runs on macOS with Xcode 26 (the SDK Qt 6.12 is built with), curl,
# 7-Zip (7z), pkgconf and python3, as GitHub's macOS runners have them. An Intel Mac
# builds the arm64 app too: Go's cgo passes -arch arm64 to clang, and Qt's
# build is universal.
#
# - Qt is qtbase of Qt's official prebuilt, universal macOS build, from
#   Qt's online repository, pinned by version and digest: Qt ships no
#   pkg-config files for it, so the ones miqt needs are written here.
#   qtbase's source, pinned by digest too, gives the notices of the
#   third-party code in Qt (qt-notices.py), and the release attaches it.
# - gosftpd-gui is compiled for arm64 against it, for the minimum macOS
#   that Qt's frameworks were built for.
# - macdeployqt copies the frameworks and plugins into the app; lipo thins
#   them to arm64; each is ad-hoc signed, inside out, since the install
#   names macdeployqt changes and lipo break their signatures; gosftpd is
#   copied into Contents/MacOS; the app is ad-hoc signed without --deep,
#   which seals gosftpd and keeps the signature the Go linker gave it, and
#   its bytes. No Apple Developer ID: the app is not notarized (Q2).
# - hdiutil makes the .dmg, which is not reproducible.
#
# Everything is built from a clean clone of the commit (REF, HEAD by
# default), never from the working tree.
#
# usage: packaging/gui/macos/build.sh [REF]
# VERSION overrides the version, as for packaging/gui/build.sh.
set -euo pipefail

# Pins. Dependabot does not see them: the release checklist lists them, and
# TestChecklistPins checks that it names these values.
QT_VERSION=6.12.1
QT_BUILD=202611180803 # the build of QT_VERSION in Qt's online repository
QT_SHA1=4af6a785e42da26c54ef99d6b0230252b2ee9c16 # Qt's own, in the repository
QT_SHA256=e62976c77ce878b1aa04eac204a5e77eafe08cba7aae7fbf545f00b7df12978c # of the archive with QT_SHA1
QT_SRC_SHA256=cd837bb9fd631e20439a04eaa0c2f252f19ad92fdf5adf10229d0fbc2fab2d53 # of qtbase-everywhere-src-QT_VERSION.tar.xz, as Qt publishes it

ref=${1:-HEAD}
root=$(git rev-parse --show-toplevel)
commit=$(git -C "$root" rev-parse --verify "$ref^{commit}")
out=$root/out/gui-macos
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "== a clean clone of $commit"
git clone --quiet --no-checkout "$root" "$tmp/src"
git -C "$tmp/src" checkout --quiet --detach "$commit"
src=$tmp/src
tag=$(git -C "$src" describe --tags --exact-match 2>/dev/null || true)
version=${VERSION:-${tag:-$(git -C "$src" describe --tags --always --abbrev=12)}}
# GoReleaser's .CommitDate: the commit time in UTC, RFC 3339.
commit_date=$(TZ=UTC0 git -C "$src" log -1 --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd)
epoch=$(git -C "$src" log -1 --format=%ct)
modules=". gui tools"
[ -z "${GOSFTPD_ONLY:-}" ] || modules=. # gosftpd needs only its own
for m in $modules; do
	(cd "$src/$m" && go mod download)
done

echo "== gosftpd $version, as GoReleaser builds it for darwin/arm64"
mkdir -p "$tmp/bin"
# .goreleaser.yaml's builds: env, flags and ldflags, joined as it joins
# them, and the GOARM64 GoReleaser sets.
(cd "$src" && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 GOARM64=v8.0 go build -trimpath \
	-ldflags="-s -w -X github.com/o-kolomoiets/go-sftp-server/internal/version.Version=$version -X github.com/o-kolomoiets/go-sftp-server/internal/version.Commit=$commit -X github.com/o-kolomoiets/go-sftp-server/internal/version.Date=$commit_date" \
	-o "$tmp/bin/gosftpd" ./cmd/gosftpd)
if [ -n "${GOSFTPD_ONLY:-}" ]; then
	rm -rf "$out" && mkdir -p "$out" && cp "$tmp/bin/gosftpd" "$out/gosftpd"
	exit 0
fi

if [ "$(uname -s)" != Darwin ]; then
	echo "packaging/gui/macos/build.sh runs on macOS (but for GOSFTPD_ONLY=1)" >&2
	exit 2
fi
# The app's version, as macOS takes it: the release's numbers only.
short=${version#v}
short=${short%%-*}
if ! [[ $short =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	echo "packaging/gui/macos/build.sh: $version gives no version X.Y.Z" >&2
	exit 1
fi
(cd "$src" && SOURCE_DATE_EPOCH=$epoch make --no-print-directory generate >/dev/null)

echo "== Qt $QT_VERSION"
q=${QT_VERSION//./}
archive=qtbase-MacOS-MacOS_26-Clang-MacOS-MacOS_26-X86_64-ARM64.7z
curl -fsSL --retry 3 -o "$tmp/qtbase.7z" \
	"https://download.qt.io/online/qtsdkrepository/mac_x64/desktop/qt6_$q/qt6_$q/qt.qt6.$q.clang_64/$QT_VERSION-0-$QT_BUILD$archive"
echo "$QT_SHA1  $tmp/qtbase.7z" | shasum -a 1 -c --status ||
	{ echo "packaging/gui/macos/build.sh: $archive is not Qt's (SHA-1)" >&2; exit 1; }
# pinned FILE NAME VALUE: FILE's SHA-256 is VALUE, the pin NAME. An empty
# pin prints the digest, and the build goes on to fail at its end.
unpinned=
pinned() {
	local sha256
	sha256=$(shasum -a 256 "$1" | cut -d' ' -f1)
	if [ -z "$3" ]; then
		echo "packaging/gui/macos/build.sh: $2 is not set; ${1##*/} has SHA-256 $sha256" >&2
		unpinned="$unpinned $2"
	elif [ "$sha256" != "$3" ]; then
		echo "packaging/gui/macos/build.sh: ${1##*/} has SHA-256 $sha256, not $3 ($2)" >&2
		exit 1
	fi
}
pinned "$tmp/qtbase.7z" QT_SHA256 "$QT_SHA256"
qt=$tmp/qt
7z x -y -o"$qt" "$tmp/qtbase.7z" >/dev/null
for f in lib/QtCore.framework lib/QtGui.framework lib/QtWidgets.framework lib/QtDBus.framework bin/macdeployqt; do
	[ -e "$qt/$f" ] || { echo "packaging/gui/macos/build.sh: Qt has no $f" >&2; exit 1; }
done
# The minimum macOS of Qt's frameworks, which the app takes. awk reads to
# the end: an early exit could fail otool with SIGPIPE, and so the build.
minos=$(otool -arch arm64 -l "$qt/lib/QtCore.framework/QtCore" |
	awk '/LC_BUILD_VERSION/ { b = 1 } b && $1 == "minos" && m == "" { m = $2 } END { print m }')
[[ $minos =~ ^[0-9]+(\.[0-9]+)*$ ]] || { echo "packaging/gui/macos/build.sh: no minimum macOS in QtCore" >&2; exit 1; }
echo "Qt's minimum macOS: $minos"

echo "== qtbase $QT_VERSION's source"
source=qtbase-everywhere-src-$QT_VERSION.tar.xz
# Qt moves a release from official_releases to archive once a newer one
# replaces it.
for d in official_releases archive; do
	curl -fsSL --retry 3 -o "$tmp/$source" "https://download.qt.io/$d/qt/${QT_VERSION%.*}/$QT_VERSION/submodules/$source" && break
done
[ -s "$tmp/$source" ] || { echo "packaging/gui/macos/build.sh: cannot download $source" >&2; exit 1; }
pinned "$tmp/$source" QT_SRC_SHA256 "$QT_SRC_SHA256"
mkdir "$tmp/qtsrc"
tar -xJf "$tmp/$source" -C "$tmp/qtsrc"
python3 -I "$src/packaging/gui/macos/qt-notices.py" "$tmp/qtsrc/qtbase-everywhere-src-$QT_VERSION" >"$tmp/THIRD_PARTY_LICENSES.qt"

# The pkg-config files that miqt's cgo directives ask for, as miqt's own
# macOS build writes them: frameworks, not libraries.
mkdir -p "$tmp/pkgconfig"
pc() { # NAME FRAMEWORK DEFINE REQUIRES
	cat >"$tmp/pkgconfig/$1.pc" <<-EOF
		prefix=$qt
		libdir=\${prefix}/lib
		Name: $1
		Description: Qt $QT_VERSION's $2.framework
		Version: $QT_VERSION
		Libs: -F\${libdir} -framework $2
		Cflags: -F\${libdir} -I\${libdir}/$2.framework/Headers -I\${prefix}/mkspecs/macx-clang -D$3
		Requires: $4
	EOF
}
pc Qt6Core QtCore QT_CORE_LIB ""
pc Qt6Gui QtGui QT_GUI_LIB Qt6Core
pc Qt6DBus QtDBus QT_DBUS_LIB Qt6Core
pc Qt6Widgets QtWidgets QT_WIDGETS_LIB "Qt6Core Qt6Gui"

echo "== gosftpd-gui $version"
export PKG_CONFIG_PATH=$tmp/pkgconfig MACOSX_DEPLOYMENT_TARGET=$minos
# The Linux builds' size flags, with the Apple linker's -dead_strip; the
# build's own path to Qt only for macdeployqt, removed below.
(cd "$src/gui" && CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 GOARM64=v8.0 GOGC=50 \
	CGO_CFLAGS='-Os -ffunction-sections -fdata-sections' CGO_CXXFLAGS='-Os -ffunction-sections -fdata-sections' \
	CGO_LDFLAGS="-Wl,-dead_strip -Wl,-rpath,@executable_path/../Frameworks -Wl,-rpath,$qt/lib" \
	go build -trimpath -gcflags=github.com/mappu/miqt/qt6=-c=1 -ldflags="-s -w -X main.version=$version" \
	-o "$tmp/gosftpd-gui" ./cmd/gosftpd-gui)
# THIRD_PARTY_LICENSES of the GUI: go-licenses loads the cgo package, so it
# runs where Qt's headers are. The tool is built for this Mac (an Intel one
# cannot run an arm64 go-licenses); only its analysis is for darwin/arm64,
# with cgo on, as for the build (a cross build's default is off).
(cd "$src/gui" && licenses="$(go tool -modfile=../tools/go.mod -n go-licenses)" &&
	CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 GOROOT="$(go env GOROOT)" "$licenses" report ./cmd/gosftpd-gui \
		--ignore github.com/o-kolomoiets/go-sftp-server --template=../packaging/third_party_licenses.tpl \
		>"$tmp/THIRD_PARTY_LICENSES")
# Not sed -i, whose argument BSD and GNU sed (Homebrew's) read differently.
sed '1s/^gosftpd is licensed /gosftpd-gui is licensed /' "$tmp/THIRD_PARTY_LICENSES" >"$tmp/THIRD_PARTY_LICENSES.new"
mv "$tmp/THIRD_PARTY_LICENSES.new" "$tmp/THIRD_PARTY_LICENSES"
grep -q '^gosftpd-gui is licensed ' "$tmp/THIRD_PARTY_LICENSES"
{ printf '\n%s\nGo standard library and runtime %s\nLicense: BSD-3-Clause\n\n' \
	================================================================================ "$(go env GOVERSION)" &&
	cat "$(go env GOROOT)/LICENSE"; } >>"$tmp/THIRD_PARTY_LICENSES"
! grep -qx 'License: Unknown' "$tmp/THIRD_PARTY_LICENSES" ||
	{ echo "THIRD_PARTY_LICENSES of the GUI: go-licenses could not classify a license" >&2; exit 1; }

echo "== gosftpd-gui.app"
app=$tmp/dmg/gosftpd-gui.app
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$tmp/gosftpd-gui" "$app/Contents/MacOS/gosftpd-gui"
iconset=$tmp/gosftpd-gui.iconset
mkdir "$iconset"
for s in 16 32 128 256 512; do
	sips -z "$s" "$s" "$src/packaging/gui/macos/gosftpd-gui.png" --out "$iconset/icon_${s}x${s}.png" >/dev/null
	sips -z $((s * 2)) $((s * 2)) "$src/packaging/gui/macos/gosftpd-gui.png" --out "$iconset/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns "$iconset" -o "$app/Contents/Resources/gosftpd-gui.icns"
sed -e "s/@VERSION@/$short/g" -e "s/@MINOS@/$minos/g" "$src/packaging/gui/macos/Info.plist" >"$app/Contents/Info.plist"
plutil -lint "$app/Contents/Info.plist" >/dev/null

# 1. The frameworks and plugins, without -codesign.
"$qt/bin/macdeployqt" "$app" -verbose=1
# The build's path to Qt goes: the app finds its frameworks only inside it.
gui=$app/Contents/MacOS/gosftpd-gui
otool -l "$gui" | awk '$1 == "path" && $2 != "@executable_path/../Frameworks" { print $2 }' | sort -u |
	while read -r p; do install_name_tool -delete_rpath "$p" "$gui"; done
# 2. Thin to arm64, and 3. ad-hoc sign, inside out: the plugins and
# libraries, then each framework. find runs on its own, so that its
# failure (no PlugIns) stops the build.
find "$app/Contents/PlugIns" "$app/Contents/Frameworks" -type f -print0 >"$tmp/qt-files"
while IFS= read -r -d '' f; do
	case $(file -b "$f") in
	*Mach-O*)
		case " $(lipo -archs "$f") " in
		*" x86_64 "*) lipo -thin arm64 "$f" -output "$f" ;;
		esac
		codesign --force --sign - --timestamp=none "$f"
		;;
	esac
done <"$tmp/qt-files"
for fw in "$app"/Contents/Frameworks/*.framework; do
	codesign --force --sign - --timestamp=none "$fw"
done
# 4. gosftpd, with the signature the Go linker gave it.
cp "$tmp/bin/gosftpd" "$app/Contents/MacOS/gosftpd"
chmod 0755 "$app/Contents/MacOS/gosftpd"
# The notices (ADR 0013, "LGPLv3").
res=$app/Contents/Resources
sed "s/@QT_VERSION@/$QT_VERSION/g" "$src/packaging/gui/macos/NOTICE" >"$res/NOTICE"
cp "$src/packaging/gui/licenses/LGPL-3.0" "$src/packaging/gui/licenses/GPL-3.0" "$src/LICENSE" "$res/"
cp "$tmp/THIRD_PARTY_LICENSES" "$res/THIRD_PARTY_LICENSES"
cp "$src/out/THIRD_PARTY_LICENSES" "$res/THIRD_PARTY_LICENSES.gosftpd"
cp "$tmp/THIRD_PARTY_LICENSES.qt" "$res/THIRD_PARTY_LICENSES.qt"
# 5. The app, without --deep: gosftpd is sealed, not signed again.
codesign --force --sign - --timestamp=none "$app"
codesign --verify --strict --verbose=2 "$app"
cmp "$tmp/bin/gosftpd" "$app/Contents/MacOS/gosftpd"

echo "== the .dmg"
ln -s /Applications "$tmp/dmg/Applications"
rm -rf "$out" && mkdir -p "$out"
dmg=$out/gosftpd-gui_${version#v}_macos_arm64.dmg
hdiutil create -quiet -volname gosftpd -srcfolder "$tmp/dmg" -fs HFS+ -format UDZO -o "$dmg"
cp "$tmp/$source" "$out/$source"
cp "$tmp/bin/gosftpd" "$out/gosftpd"
(cd "$out" && shasum -a 256 -- *.dmg "$source" | tee SHA256SUMS)
if [ -n "$unpinned" ]; then
	echo "packaging/gui/macos/build.sh: built, but these pins are not set:$unpinned" >&2
	exit 1
fi
