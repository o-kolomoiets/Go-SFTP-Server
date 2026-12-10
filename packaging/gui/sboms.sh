#!/usr/bin/env bash
# The SBOMs of the GUI's packages (ADR 0013): for each of the four Linux
# packages in DIR (make gui-packages' out/gui), or the .dmg (make
# gui-macos' out/gui-macos, on macOS), DIR/FILE.sbom.json, in SPDX JSON,
# written by syft from the files the package installs or from the app in
# the .dmg. syft names the Go modules in gosftpd-gui and in the gosftpd it
# carries; Qt, from the system on Linux and in the app on macOS, is named
# in the notices.
# The arguments are GoReleaser's for the server's SBOMs (--enrich all goes
# online), with the package's name and VERSION as the source.
#
# Needs: syft, the version release.yml pins (SYFT, or syft in PATH), and
# dpkg-deb, rpm2cpio, cpio, and tar with zstd; or hdiutil for the .dmg.
#
# usage: packaging/gui/sboms.sh DIR VERSION
set -euo pipefail

if [ $# -ne 2 ]; then
	echo "usage: packaging/gui/sboms.sh DIR VERSION" >&2
	exit 2
fi
dir=$(realpath "$1")
version=$2
syft=${SYFT:-syft}
tmp=$(mktemp -d)
mounted=
detach() {
	hdiutil detach -quiet "$tmp/mnt" || hdiutil detach -quiet -force "$tmp/mnt"
}
# Never rm -rf into a mounted volume.
trap '{ [ -z "$mounted" ] || detach; } && rm -rf "$tmp"' EXIT

count=0 want=4
[ -z "$(find "$dir" -maxdepth 1 -name '*.dmg')" ] || want=1
for f in "$dir"/*.deb "$dir"/*.rpm "$dir"/*.pkg.tar.zst "$dir"/*.dmg; do
	[ -e "$f" ] || continue
	count=$((count + 1))
	files=$tmp/$count
	mkdir "$files"
	case $f in
	*.deb) dpkg-deb -x "$f" "$files" ;;
	*.rpm) (cd "$files" && rpm2cpio "$f" | cpio --quiet -idm) ;;
	*.dmg)
		# A copy of the app: syft then reads no mounted volume.
		mkdir "$tmp/mnt"
		hdiutil attach -quiet -readonly -nobrowse -mountpoint "$tmp/mnt" "$f"
		mounted=1
		cp -R "$tmp/mnt/gosftpd-gui.app" "$files/"
		detach
		mounted=
		;;
	*) tar --zstd -xf "$f" -C "$files" --exclude=.PKGINFO --exclude=.MTREE --exclude=.BUILDINFO ;;
	esac
	"$syft" scan "dir:$files" --source-name gosftpd-gui --source-version "$version" \
		--output "spdx-json=$f.sbom.json" --enrich all
	echo "${f##*/}.sbom.json"
done
if [ "$count" -ne "$want" ]; then
	echo "packaging/gui/sboms.sh: $dir holds $count packages, not $want" >&2
	exit 1
fi
