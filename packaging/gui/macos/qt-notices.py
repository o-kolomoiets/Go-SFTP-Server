"""The notices of the third-party code in the Qt the macOS app bundles.

packaging/gui/macos/build.sh runs it (python3 -I) on qtbase's source, the
release of the frameworks in the app, and writes its output to the app's
Contents/Resources/THIRD_PARTY_LICENSES.qt (ADR 0013, "LGPLv3").

Qt lists its third-party code in qt_attribution.json files. This takes every
entry of the modules the app bundles, QtCore, QtGui, QtWidgets and QtDBus
(the plugins are QtGui's), and those in their directories that Qt files
under another module (INCLUDED), but those of other platforms (EXCLUDED),
and prints its name, version, use, copyright and license texts: its own license
files, or, without them, the SPDX texts of qtbase's LICENSES directory. An
entry that Qt's macOS build does not compile in may be listed: a notice too
many is harmless, one too few is not.

usage: python3 -I qt-notices.py QTBASE_SOURCE
"""

import json
import os
import re
import sys

MODULES = {"qtcore", "qtgui", "qtwidgets", "qtdbus"}

# The source directories of those modules, under src/: an entry there must be
# taken or excluded, whatever module it names.
DIRS = {"corelib", "gui", "widgets", "dbus", "plugins"}

# Entries in DIRS that Qt files under another module, with what they are.
INCLUDED = {
    "xsvg": "QtGui's SVG path parser (src/gui/util/qguisvg.cpp), filed under qtsvg",
}

# Entries of these modules that only other platforms build, with Qt's own
# words for their use. Each must still exist, so the list follows Qt.
EXCLUDED = {
    "android-gradle-wrapper": "Android packages",
    "android-native-style": "the Android platform plugin",
    "d3d12memoryallocator": "the Direct 3D 12 backend (Windows)",
    "dejayvu": "the WebAssembly platform",
    "opengl-es2-headers": "OpenGL headers on Windows and Linux",
    "opengl-headers": "OpenGL headers on Windows and Linux",
    "rhi-miniengine-d3d12-mipmap": "Direct 3D 12 (Windows)",
    "wintab": "the Windows platform plugin",
    "xcb-xinput": "the XCB platform plugin (X11)",
}

RULE = "=" * 80


def fail(msg):
    print(f"qt-notices.py: {msg}", file=sys.stderr)
    sys.exit(1)


def read(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        return f.read().rstrip() + "\n"


def entries(root):
    """Yields (directory, entry) for every qt_attribution.json under src/."""
    for top, dirs, files in os.walk(os.path.join(root, "src")):
        dirs.sort()
        if "qt_attribution.json" not in files:
            continue
        with open(os.path.join(top, "qt_attribution.json"), encoding="utf-8") as f:
            # Some hold raw control characters in strings.
            data = json.loads(f.read(), strict=False)
        for e in data if isinstance(data, list) else [data]:
            yield top, e


def lines(value):
    if isinstance(value, list):
        return [str(v) for v in value]
    return str(value).splitlines()


def license_texts(root, top, e):
    files = e.get("LicenseFiles") or ([e["LicenseFile"]] if e.get("LicenseFile") else [])
    if files:
        return [(f, os.path.join(top, f)) for f in files]
    # SPDX identifiers of the expression, as in LICENSES/ID.txt.
    ids = [t for t in re.split(r"[\s()]+", e.get("LicenseId", "")) if t and t not in ("AND", "OR", "WITH")]
    if not ids:
        fail(f"{e['Id']}: no license file and no LicenseId")
    return [(f"LICENSES/{i}.txt", os.path.join(root, "LICENSES", f"{i}.txt")) for i in ids]


def main():
    if len(sys.argv) != 2:
        fail("usage: python3 -I qt-notices.py QTBASE_SOURCE")
    root = sys.argv[1]
    seen, out, unknown = set(), [], []
    for top, e in entries(root):
        eid = e.get("Id", "")
        seen.add(eid)
        if eid in EXCLUDED:
            continue
        if e.get("QDocModule") not in MODULES and eid not in INCLUDED:
            if os.path.relpath(top, os.path.join(root, "src")).split(os.sep)[0] in DIRS:
                unknown.append(f"{eid} ({e.get('QDocModule')})")
            continue
        head = e.get("Name", eid) + (f" {e['Version']}" if e.get("Version") else "")
        block = [RULE, head, f"Qt: {' '.join(str(e.get('QtUsage', '')).split())}"]
        if e.get("Homepage"):
            block.append(e["Homepage"])
        block.append(f"License: {e.get('LicenseId', '')}")
        block.append("")
        if e.get("Copyright"):
            block += lines(e["Copyright"])
        if e.get("CopyrightFile"):
            block.append(read(os.path.join(top, e["CopyrightFile"])).rstrip())
        for name, path in license_texts(root, top, e):
            if not os.path.isfile(path):
                fail(f"{eid}: {name} is not in {top}")
            block += ["", read(path).rstrip()]
        out.append("\n".join(block))
    if unknown:
        fail(f"{', '.join(unknown)}: in a bundled module's directory: add to INCLUDED or EXCLUDED")
    missing = sorted((set(EXCLUDED) | set(INCLUDED)) - seen)
    if missing:
        fail(f"qtbase has no entry {', '.join(missing)}: update INCLUDED or EXCLUDED")
    if len(out) < 20:
        fail(f"only {len(out)} entries: is {root} qtbase's source?")
    print(
        "The Qt frameworks and plugins in this app contain the following\n"
        "third-party code, as qtbase's qt_attribution.json files list it for\n"
        "QtCore, QtGui, QtWidgets and QtDBus. An entry that Qt's macOS build\n"
        "does not compile in may be listed. Qt itself is under the LGPL-3.0:\n"
        "see NOTICE.\n"
    )
    print("\n\n".join(out))
    print(f"qt-notices.py: {len(out)} entries", file=sys.stderr)


main()
