#!/usr/bin/env bash
# Picks the newest release of Xcode 26 on a GitHub macOS runner, the SDK
# Qt 6.12 is built with, for the GUI's macOS app (ADR 0013): DEVELOPER_DIR
# in GITHUB_ENV for the job's next steps. Betas and release candidates
# (Xcode_26.2_beta.app) are skipped; versions compare by number, so 26.10
# is newer than 26.9, and 26.3.1 than 26.3.
set -euo pipefail

v=$(printf '%s\n' /Applications/Xcode_26*.app |
	sed -n 's|^/Applications/Xcode_\(26[0-9.]*\)\.app$|\1|p' |
	sort -t . -k 1,1n -k 2,2n -k 3,3n | tail -n 1)
dev=/Applications/Xcode_$v.app/Contents/Developer
if [ -z "$v" ] || [ ! -d "$dev" ]; then
	echo "no release of Xcode 26 in /Applications" >&2
	exit 1
fi
echo "DEVELOPER_DIR=$dev" >>"$GITHUB_ENV"
DEVELOPER_DIR=$dev xcodebuild -version
