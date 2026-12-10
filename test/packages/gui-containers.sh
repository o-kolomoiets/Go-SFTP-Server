#!/usr/bin/env bash
# The GUI's four packages in DIR, each installed and started by
# test/packages/gui.sh on a fresh container of its kind, as CI's
# "gui-packages" job and step 11 of docs/release-checklist.md run them
# (ADR 0013): the deb on Debian 12 and 13, the Fedora rpm on Fedora's image
# of packaging/gui/build.sh, the EL 9 rpm on Rocky Linux 9 with EPEL and
# CRB, as EPEL's documentation sets them up, and the Arch package on Arch.
# The images are the ones test/packages pins, so it needs Docker and the
# network for the packages' dependencies, not root.
#
# Usage: test/packages/gui-containers.sh DIR VERSION
# DIR holds exactly one of each package (gosftpd-gui…); VERSION is what
# gosftpd-gui --version prints after "gosftpd-gui ": the tag for a release.
set -euo pipefail

if [ $# -ne 2 ]; then
	echo "usage: test/packages/gui-containers.sh DIR VERSION" >&2
	exit 2
fi
dir=$(realpath "$1") version=$2
here=$(cd "$(dirname "$0")" && pwd)

one() { # PATTERN: the one file in DIR that matches
	local files=()
	mapfile -t files < <(cd "$dir" && compgen -G "$1" || true)
	if [ "${#files[@]}" -ne 1 ]; then
		echo "gui-containers.sh: $dir: ${#files[@]} files match $1, want 1" >&2
		exit 1
	fi
	echo "${files[0]}"
}
deb=$(one 'gosftpd-gui_*.deb')
fc=$(one 'gosftpd-gui-*.fc*.x86_64.rpm')
el=$(one 'gosftpd-gui-*.el9.x86_64.rpm')
arch=$(one 'gosftpd-gui-*.pkg.tar.zst')

from() { sed -n 's/^FROM //p' "$here/$1.Dockerfile"; }
fedora=$(sed -n 's/^FEDORA_IMAGE=//p' "$here/../../packaging/gui/build.sh")
[ -n "$fedora" ] || {
	echo "gui-containers.sh: no FEDORA_IMAGE in packaging/gui/build.sh" >&2
	exit 1
}

run() { # IMAGE FORMAT FILE [SETUP]
	echo "=== $3 on $1"
	docker run --rm -e CI=true -v "$dir:/pkg:ro" -v "$here/gui.sh:/gui.sh:ro" "$1" \
		bash -c "${4:-true} && bash /gui.sh $2 /pkg/$3 $version"
}
run "$(from debian-12)" deb "$deb"
run "$(from debian-13)" deb "$deb"
run "$fedora" rpm "$fc"
run "$(from el9)" rpm "$el" 'dnf -q -y install dnf-plugins-core epel-release && dnf config-manager --set-enabled crb'
run "$(from arch)" archlinux "$arch" 'pacman-key --init >/dev/null 2>&1 && pacman-key --populate archlinux >/dev/null 2>&1'
echo "gui-containers.sh: the four packages installed and started on five systems"
