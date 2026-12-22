#!/usr/bin/env bash
# The release workflow's checks of the GUI's files (ADR 0013, "Packaging
# and signing"): the Linux packages of the gui-linux job, and the macOS
# app's .dmg and qtbase's source of the gui-macos job. Code that runs in
# those jobs controls what they upload. These checks hold the artifacts to
# their file names, the gosftpd that each package and the app carry to the
# release's own, and qtbase's source to its pin; they do not check
# gosftpd-gui itself, the packages' and the app's other contents or the
# SBOMs, which come from those jobs as they are.
#
# release-gui.sh check LINUX MACOS OUT TAG
#   LINUX, where a job downloaded the gui-linux artifact, must hold exactly
#   the four packages of TAG that make gui-packages builds and the SBOM of
#   each (NAME.sbom.json); MACOS, where it downloaded the gui-macos one,
#   exactly the .dmg that make gui-macos builds, its SBOM and qtbase's
#   source: as regular files and nothing else, so neither job can replace
#   the other's files. They are copied into OUT, a new directory (the
#   release job's GUI_DIR, for GoReleaser's extra_files). It reads names
#   only.
# release-gui.sh gosftpd DIR LINUX DARWIN
#   The gosftpd in each package in DIR, as the package installs it, must be
#   LINUX byte for byte, and the one in the .dmg's app DARWIN: gui-check's,
#   built as GoReleaser builds them. A loose copy in an artifact would
#   prove nothing about the packaged one. It parses the packages and the
#   .dmg, with dpkg-deb, rpm2cpio, cpio, tar, zstd and 7-Zip: a job that
#   holds no credentials runs it.
# release-gui.sh source DIR
#   qtbase's source in DIR must have the SHA-256 that
#   packaging/gui/macos/build.sh pins (QT_SRC_SHA256): the source of the Qt
#   in the app, which the release attaches.
# release-gui.sh checksums DIR CHECKSUMS
#   CHECKSUMS (dist/checksums.txt, which cosign signs and the attestation
#   covers) must list every file in DIR with its SHA-256: GoReleaser passes
#   over an extra_files glob that matches nothing.
set -euo pipefail

me=${0##*/}
gui=$(dirname "$0")/../../packaging/gui
usage() {
	echo "usage: $me check LINUX MACOS OUT TAG | gosftpd DIR LINUX DARWIN | source DIR | checksums DIR CHECKSUMS" >&2
	exit 2
}

# qt_version: QT_VERSION of packaging/gui/macos/build.sh, the Qt in the app.
qt_version() {
	local qt
	qt=$(sed -n 's/^QT_VERSION=\([0-9][0-9.]*\)$/\1/p' "$gui/macos/build.sh")
	if [ -z "$qt" ]; then
		echo "$me: packaging/gui/macos/build.sh names no QT_VERSION" >&2
		exit 1
	fi
	echo "$qt"
}

# names TAG linux|macos: the file names of TAG's GUI files of gui-linux or
# gui-macos, one per line: the packages as packaging/gui/build.sh names
# them (a pre-release after "." in deb and rpm, whose versions have "~"
# there, with "_" for "-" in rpm, and right after the version in Arch), or
# the .dmg; the SBOM of each; and, for macos, qtbase's source. Only
# letters, digits, ".", "_" and "-": GitHub stores a release's file with
# "." for a "~", under a name that checksums.txt would not list.
names() {
	local tag=$1 job=$2 fedora qt version base pre
	if ! [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
		echo "$me: $tag is not a version tag" >&2
		exit 1
	fi
	fedora=$(sed -n 's/^FEDORA_RELEASE=\([0-9][0-9]*\).*/\1/p' "$gui/build.sh")
	if [ -z "$fedora" ]; then
		echo "$me: packaging/gui/build.sh names no FEDORA_RELEASE" >&2
		exit 1
	fi
	qt=$(qt_version) || exit 1
	version=${tag#v}
	base=${version%%-*}
	pre=${version#"$base"}
	pre=${pre#-}
	local deb=$base rpm=$base arch=$base
	if [ -n "$pre" ]; then
		deb=$base.$pre rpm=$base.${pre//-/_} arch=$base${pre//-/_}
	fi
	local p
	if [ "$job" = linux ]; then
		for p in "gosftpd-gui_${deb}-1_amd64.deb" "gosftpd-gui-${rpm}-1.fc${fedora}.x86_64.rpm" \
			"gosftpd-gui-${rpm}-1.el9.x86_64.rpm" "gosftpd-gui-${arch}-1-x86_64.pkg.tar.zst"; do
			printf '%s\n%s\n' "$p" "$p.sbom.json"
		done
	else
		p=gosftpd-gui_${version}_macos_arm64.dmg
		printf '%s\n%s\n' "$p" "$p.sbom.json"
		echo "qtbase-everywhere-src-$qt.tar.xz"
	fi
}

# exactly DIR WANT JOB TAG: whether DIR holds exactly the files named in
# WANT (one per line), as regular files, and nothing else; it says what
# differs.
exactly() {
	local downloaded=$1 want=$2 job=$3 tag=$4 status=0 name
	if ! [ -d "$downloaded" ] || [ -L "$downloaded" ]; then
		echo "$me: $downloaded is not a directory" >&2
		exit 1
	fi
	while IFS= read -r -d '' name; do
		name=${name#./}
		local path=$downloaded/$name
		if [ -L "$path" ]; then
			echo "$me: $name: a symbolic link" >&2
			status=1
		elif [ -d "$path" ]; then
			echo "$me: $name: an unexpected directory" >&2
			status=1
		elif ! [ -f "$path" ]; then
			echo "$me: $name: neither a regular file nor a directory" >&2
			status=1
		else
			case $'\n'"$want"$'\n' in
			*$'\n'"$name"$'\n'*) ;;
			*)
				echo "$me: $name: an unexpected file" >&2
				status=1
				;;
			esac
		fi
	done < <(cd "$downloaded" && find . -mindepth 1 -print0)
	while IFS= read -r name; do
		if ! [ -f "$downloaded/$name" ] || [ -L "$downloaded/$name" ]; then
			echo "$me: $name is missing" >&2
			status=1
		fi
	done <<<"$want"
	if [ "$status" -ne 0 ]; then
		echo "$me: $downloaded does not hold exactly the $job files of $tag" >&2
	fi
	return "$status"
}

check() {
	local linux=$1 macos=$2 out=$3 tag=$4 status=0
	if [ -e "$out" ] || [ -L "$out" ]; then
		echo "$me: $out exists: the files go into a new directory" >&2
		exit 1
	fi
	# The expected names, one per line. No associative array: macOS's bash
	# 3.2 runs the tests too.
	local linux_want macos_want
	linux_want=$(names "$tag" linux) || exit 1
	macos_want=$(names "$tag" macos) || exit 1
	exactly "$linux" "$linux_want" gui-linux "$tag" || status=1
	exactly "$macos" "$macos_want" gui-macos "$tag" || status=1
	[ "$status" -eq 0 ] || exit 1
	mkdir -p "$out"
	local count=0 name
	while IFS= read -r name; do
		cp "$linux/$name" "$out/$name"
		count=$((count + 1))
	done <<<"$linux_want"
	while IFS= read -r name; do
		cp "$macos/$name" "$out/$name"
		count=$((count + 1))
	done <<<"$macos_want"
	echo "$me: $out holds the $count GUI files of $tag"
}

# packaged FILE: the gosftpd that the package FILE installs, or that the
# app in the .dmg FILE carries, on stdout.
packaged() {
	case $1 in
	*.deb) dpkg-deb --fsys-tarfile "$1" | tar -xO ./usr/libexec/gosftpd-gui/gosftpd ;;
	*.rpm) rpm2cpio "$1" | cpio --quiet -i --to-stdout ./usr/libexec/gosftpd-gui/gosftpd ;;
	*.pkg.tar.zst) tar --zstd -xOf "$1" usr/lib/gosftpd-gui/gosftpd ;;
	*.dmg) dmg "$1" ;;
	esac
}

# dmg IMAGE [INNER]: Contents/MacOS/gosftpd of the app in the disk image
# IMAGE, with 7-Zip, which opens the HFS+ volume in it; a 7-Zip that lists
# the image's partitions instead gets the HFS+ one's (INNER is set then).
# 7-Zip's warnings (exit 1) pass: cmp checks what it read.
dmg() {
	local list path part
	list=$({ 7z l -slt "$1" || [ $? -eq 1 ]; } | sed -n '/^----------$/,$ s/^Path = //p')
	# At the volume's root, which 7-Zip may name (build.sh's -volname).
	path=$(grep -x '\(gosftpd/\)\{0,1\}gosftpd-gui\.app/Contents/MacOS/gosftpd' <<<"$list") || path=
	if [ -z "$path" ]; then
		part=$(grep -x '.*\.hfsx\{0,1\}' <<<"$list") || return 1
		[ "$(wc -l <<<"$part")" -eq 1 ] && [ -z "${2:-}" ] || return 1
		{ 7z e -so "$1" "$part" || [ $? -eq 1 ]; } >"$volume"
		dmg "$volume" inner
		return
	fi
	[ "$(wc -l <<<"$path")" -eq 1 ] || return 1
	7z e -so "$1" "$path" || [ $? -eq 1 ]
}

gosftpd() {
	local dir=$1 linux=$2 darwin=$3 status=0 count=0 f tmp volume want
	tmp=$(mktemp)
	volume=$(mktemp)
	for f in "$dir"/*.deb "$dir"/*.rpm "$dir"/*.pkg.tar.zst "$dir"/*.dmg; do
		[ -e "$f" ] || continue
		count=$((count + 1))
		case $f in
		*.dmg) want=$darwin ;;
		*) want=$linux ;;
		esac
		if ! packaged "$f" >"$tmp"; then
			echo "$me: ${f##*/}: no gosftpd could be taken out" >&2
			status=1
		elif ! cmp -s "$tmp" "$want"; then
			echo "$me: ${f##*/}: its gosftpd is not $want" >&2
			status=1
		else
			echo "$me: ${f##*/}: its gosftpd is $want"
		fi
	done
	rm -f "$tmp" "$volume"
	if [ "$count" -ne 5 ]; then
		echo "$me: $dir holds $count packages and .dmg files, not 5" >&2
		status=1
	fi
	return "$status"
}

# qt_source DIR: qtbase's source in DIR has the SHA-256 that build.sh pins.
qt_source() {
	local f pin got qt
	qt=$(qt_version) || exit 1
	f=$1/qtbase-everywhere-src-$qt.tar.xz
	pin=$(sed -n 's/^QT_SRC_SHA256=\([0-9a-f]\{64\}\)\( .*\)\{0,1\}$/\1/p' "$gui/macos/build.sh")
	if [ -z "$pin" ]; then
		echo "$me: packaging/gui/macos/build.sh pins no QT_SRC_SHA256" >&2
		return 1
	fi
	if ! [ -f "$f" ] || [ -L "$f" ]; then
		echo "$me: ${f##*/} is missing" >&2
		return 1
	fi
	got=$(sha256sum <"$f" | cut -d' ' -f1)
	if [ "$got" != "$pin" ]; then
		echo "$me: ${f##*/} has SHA-256 $got, not QT_SRC_SHA256 $pin" >&2
		return 1
	fi
	echo "$me: ${f##*/} is qtbase's source that packaging/gui/macos/build.sh pins"
}

checksums() {
	local dir=$1 sums=$2 status=0 count=0 f line
	for f in "$dir"/*; do
		[ -f "$f" ] || continue
		count=$((count + 1))
		line="$(sha256sum <"$f" | cut -d' ' -f1)  ${f##*/}"
		if ! grep -qxF -- "$line" "$sums"; then
			echo "$me: $sums does not list ${f##*/} with its SHA-256" >&2
			status=1
		fi
	done
	if [ "$count" -eq 0 ]; then
		echo "$me: $dir holds no file" >&2
		status=1
	fi
	[ "$status" -ne 0 ] || echo "$me: $sums lists the $count files of $dir"
	return "$status"
}

case ${1:-}:$# in
check:5) check "$2" "$3" "$4" "$5" ;;
gosftpd:4) gosftpd "$2" "$3" "$4" ;;
source:2) qt_source "$2" ;;
checksums:3) checksums "$2" "$3" ;;
*) usage ;;
esac
