#!/usr/bin/env python3
"""The GUI end to end on Linux, through its accessibility tree (ADR 0013,
"Tests"), as CI's gui job runs it.

It drives gosftpd-gui as a screen reader would, by the accessible names of
its controls: it chooses a folder in the folder dialog, adds a person with a
public key, sets a free port and starts sharing. OpenSSH sftp then uploads a
file, checking the host key against the known_hosts line the window shows,
and the upload must appear in the activity table. On the first screen and
while sharing, it walks the whole tree and fails on any control whose name
is empty or ends with a colon, and on a combo box without a label: on Linux
Qt names a combo box by its current text, and a screen reader takes what it
is for from its label (QLabel's buddy). At the end it kills the GUI with
SIGKILL: the gosftpd it started must stop on its own (its stdin closes).
Built with -race, the GUI must report no data race.

Needs: Linux with Landlock, Xvfb, dbus-run-session, at-spi2-core, the
system Python with gi's Atspi 2.0 (python3-gi, gir1.2-atspi-2.0), OpenSSH
sftp and ssh-keygen, and gosftpd and gosftpd-gui built from this
repository (make gui), or the gosftpd-gui of a release, which runs the
gosftpd it came with: leave GOSFTPD out for it. Not as root: gosftpd
refuses to run as root. The
GUI gets an environment of its own: a home directory, XDG_RUNTIME_DIR and
the X display and D-Bus session of the test, never the caller's desktop.

With --screenshots DIR it also saves the screenshots of docs/gui.md into
DIR with ImageMagick's import, the window drawn at twice its size, so that
the text is sharp, and on port 2022. It then shares ~/Inbox of the real
home, so that the paths in the window are a person's, and leaves
~/.config/gosftpd-gui and the upload there: run it as a throwaway user whose
home has no ~/.config/gosftpd-gui.

usage: /usr/bin/python3 -I test/gui/e2e.py [--screenshots DIR] GOSFTPD-GUI [GOSFTPD]
"""

import ctypes
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time

# The roles of the controls that must have a name; and any other focusable
# object but these, whose name is their text. A combo box's own list, Qt's
# popup, is named by the combo box.
CONTROLS = {
    "check box", "combo box", "entry", "password text", "push button", "radio button",
    "slider", "spin button", "table", "text", "toggle button",
}
TEXTUAL = {"table cell", "list item", "column header", "row header", "label", "menu item"}


def fail(msg):
    print(f"FAIL: {msg}", file=sys.stderr)
    sys.exit(1)


# The screenshots: how much larger the window is drawn, and its width and
# largest height in pixels.
SCALE = 2
SHOT_W, SHOT_H = 900 * SCALE, 1020 * SCALE


def outer(gui, gosftpd, shots):
    """Starts Xvfb, then runs the test in a D-Bus session of its own."""
    if os.geteuid() == 0:
        fail("run it as an ordinary user: gosftpd refuses root")
    r, w = os.pipe()
    screen = f"{SHOT_W}x{SHOT_H}x24" if shots else "1280x1024x24"
    xvfb = subprocess.Popen(["Xvfb", "-displayfd", str(w), "-screen", "0", screen, "-nolisten", "tcp"],
                            pass_fds=(w,), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    os.close(w)
    with os.fdopen(r) as f:
        display = f.readline().strip()
    if not display:
        fail("Xvfb did not start")
    try:
        env = dict(os.environ, DISPLAY=":" + display)
        code = subprocess.call(["dbus-run-session", "--", sys.executable, "-I", os.path.abspath(__file__),
                                "--inner", gui, gosftpd, shots], env=env)
    finally:
        xvfb.terminate()
        xvfb.wait()
    sys.exit(code)


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def place(height):
    """Gives the GUI's window the screenshots' width and this height at 0,0:
    Xvfb has no window manager to do it."""
    x = ctypes.CDLL("libX11.so.6")
    x.XOpenDisplay.restype = ctypes.c_void_p
    x.XOpenDisplay.argtypes = [ctypes.c_char_p]
    x.XDefaultRootWindow.restype = ctypes.c_ulong
    x.XDefaultRootWindow.argtypes = [ctypes.c_void_p]
    x.XQueryTree.argtypes = [ctypes.c_void_p, ctypes.c_ulong, ctypes.POINTER(ctypes.c_ulong),
                             ctypes.POINTER(ctypes.c_ulong), ctypes.POINTER(ctypes.POINTER(ctypes.c_ulong)),
                             ctypes.POINTER(ctypes.c_uint)]
    x.XFetchName.argtypes = [ctypes.c_void_p, ctypes.c_ulong, ctypes.POINTER(ctypes.c_char_p)]
    x.XMoveResizeWindow.argtypes = [ctypes.c_void_p, ctypes.c_ulong, ctypes.c_int, ctypes.c_int,
                                    ctypes.c_uint, ctypes.c_uint]
    x.XFlush.argtypes = [ctypes.c_void_p]
    d = x.XOpenDisplay(None)
    root, parent = ctypes.c_ulong(), ctypes.c_ulong()
    kids, n = ctypes.POINTER(ctypes.c_ulong)(), ctypes.c_uint()
    x.XQueryTree(d, x.XDefaultRootWindow(d), ctypes.byref(root), ctypes.byref(parent), ctypes.byref(kids),
                 ctypes.byref(n))
    for i in range(n.value):
        name = ctypes.c_char_p()
        if x.XFetchName(d, kids[i], ctypes.byref(name)) and name.value == b"Share a folder":
            x.XMoveResizeWindow(d, kids[i], 0, 0, SHOT_W, height)
            x.XFlush(d)
            return
    fail("no window to place for the screenshots")


def inner(gui, gosftpd, shots):
    import gi

    gi.require_version("Atspi", "2.0")
    from gi.repository import Atspi, GLib

    for p in ("/usr/libexec/at-spi-bus-launcher", "/usr/lib/at-spi2-core/at-spi-bus-launcher"):
        if os.path.exists(p):
            launcher = subprocess.Popen([p, "--launch-immediately"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            break
    else:
        fail("no at-spi-bus-launcher")
    time.sleep(2)

    def app():
        desk = Atspi.get_desktop(0)
        for i in range(desk.get_child_count()):
            a = desk.get_child_at_index(i)
            if a is not None and a.get_name() == "gosftpd-gui":
                return a
        return None

    def children(acc):
        for i in range(acc.get_child_count()):
            c = acc.get_child_at_index(i)
            if c is not None:
                yield c

    def find(acc, role, name):
        if acc.get_role_name() == role and (name is None or acc.get_name() == name) and \
                acc.get_state_set().contains(Atspi.StateType.SHOWING):
            return acc
        for c in children(acc):
            f = find(c, role, name)
            if f is not None:
                return f
        return None

    def wait(role, name, timeout=30, within=None):
        end = time.time() + timeout
        while time.time() < end:
            root = within or app()
            try:
                f = find(root, role, name) if root is not None else None
            except GLib.Error:
                f = None
            if f is not None:
                return f
            time.sleep(0.2)
        fail(f"no {role} {name!r} after {timeout}s")

    def press(acc):
        # A button is disabled while the window loads or works.
        end = time.time() + 30
        while not acc.get_state_set().contains(Atspi.StateType.ENABLED):
            if time.time() > end:
                fail(f"{acc.get_name()!r} stays disabled")
            time.sleep(0.2)
        if not acc.get_action_iface().do_action(0):
            fail(f"could not press {acc.get_name()!r}")

    def text(acc):
        t = acc.get_text_iface()
        return Atspi.Text.get_text(t, 0, Atspi.Text.get_character_count(t))

    def set_text(acc, value):
        if not acc.get_editable_text_iface().set_text_contents(value):
            fail(f"could not type into {acc.get_name()!r}")

    def label(acc):
        """The name of the label that names acc (a buddy), or ""."""
        for rel in acc.get_relation_set() or []:
            if rel.get_relation_type() == Atspi.RelationType.LABELLED_BY:
                for i in range(rel.get_n_targets()):
                    t = rel.get_target(i)
                    name = (t.get_name() or "").strip() if t is not None else ""
                    if name:
                        return name
        return ""

    def unnamed(screen):
        """Fails on any control, or focusable object, without a proper name,
        and on a combo box without a label."""
        bad, count = [], 0

        def walk(acc, path):
            nonlocal count
            role = acc.get_role_name()
            states = acc.get_state_set()
            popup = role == "list" and path.endswith("/combo box")
            if not popup and (role in CONTROLS or (states.contains(Atspi.StateType.FOCUSABLE) and role not in TEXTUAL)):
                count += 1
                name = (acc.get_name() or "").strip()
                if not name or name.endswith(":"):
                    bad.append(f"{path}/{role} {name!r}")
                elif role == "combo box" and not label(acc):
                    bad.append(f"{path}/{role} {name!r}: no label")
            for c in children(acc):
                walk(c, f"{path}/{role}")

        walk(app(), "")
        if bad:
            fail(f"{screen}: controls without a name:\n  " + "\n  ".join(bad))
        if count < 10:
            fail(f"{screen}: only {count} controls: is this the window?")
        print(f"ok: {screen}: {count} controls, each with a name")

    def scroll(fraction):
        """Scrolls the window's page, the scroll bar with the largest range.
        Qt 6.4 does not say which bars are vertical."""
        bars = []

        def walk(acc):
            if acc.get_role_name() == "scroll bar" and acc.get_state_set().contains(Atspi.StateType.SHOWING):
                v = acc.get_value_iface()
                if v is not None and v.get_maximum_value() > 0:
                    bars.append(v)
            for c in children(acc):
                walk(c)

        walk(app())
        if bars:
            bar = max(bars, key=lambda v: v.get_maximum_value())
            bar.set_current_value(bar.get_maximum_value() * fraction)

    def shot(name, height, fraction=0.0):
        """Saves the window, height points high, with its page scrolled to
        fraction."""
        if not shots:
            return
        place(height * SCALE)
        # Once the page has its new height, and so the scroll bar its range.
        time.sleep(1)
        scroll(fraction)
        time.sleep(1)
        path = os.path.join(shots, name + ".png")
        subprocess.run(["import", "-window", "root", "-crop", f"{SHOT_W}x{height * SCALE}+0+0", "+repage", path],
                       check=True)
        print(f"screenshot: {path}")

    work = tempfile.mkdtemp(prefix="gosftpd-gui-e2e-")
    home = os.path.join(work, "home")
    if shots:
        home = os.path.expanduser("~")
        if os.path.exists(os.path.join(home, ".config", "gosftpd-gui")):
            fail(f"{home}/.config/gosftpd-gui exists: --screenshots needs a home without it")
    shared = os.path.join(home, "Inbox")
    partner = os.path.join(work, "partner")
    os.makedirs(shared, exist_ok=bool(shots))
    os.makedirs(partner)
    key = os.path.join(partner, "id_ed25519")
    subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "partner", "-f", key], check=True)
    upload = os.path.join(partner, "report.pdf")
    with open(upload, "wb") as f:
        f.write(os.urandom(48 * 1024))

    run = os.path.join(work, "run")
    os.mkdir(run, 0o700)
    env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": home,
        "LANG": "C.UTF-8",
        "XDG_RUNTIME_DIR": run,
        "DISPLAY": os.environ["DISPLAY"],
        "DBUS_SESSION_BUS_ADDRESS": os.environ["DBUS_SESSION_BUS_ADDRESS"],
        "QT_QPA_PLATFORM": "xcb",
        "QT_LINUX_ACCESSIBILITY_ALWAYS_ON": "1",
        "QT_SCALE_FACTOR": str(SCALE) if shots else "1",
    }
    log = open(os.path.join(work, "gui.log"), "w")
    proc = subprocess.Popen([gui] + (["--gosftpd", gosftpd] if gosftpd else []), env=env, stdout=log,
                            stderr=subprocess.STDOUT)
    server = None
    try:
        wait("push button", "Start sharing")
        time.sleep(1)
        unnamed("the first screen")

        # A folder, chosen in the folder dialog as a person would.
        press(wait("push button", "Add folder…"))
        dialog = wait("dialog", None)
        time.sleep(1)
        set_text(wait("text", None, within=dialog), shared)
        press(wait("push button", "Choose", within=dialog))
        time.sleep(1)

        # The person, with their public key, and a free port.
        set_text(wait("text", "Name"), "partner")
        press(wait("radio button", "Public key"))
        with open(key + ".pub") as f:
            set_text(wait("text", "Public key"), f.read().strip())
        # The screenshots show the default port, 2022.
        port = 2022 if shots else free_port()
        if not wait("spin button", "Port").get_value_iface().set_current_value(port):
            fail("could not set the port")
        shot("gui-share", 660)
        press(wait("push button", "Start sharing"))

        known = wait("text", "known_hosts line", timeout=60)
        end = time.time() + 30
        while not text(known) and time.time() < end:
            time.sleep(0.2)
        host = text(wait("text", "Host"))
        if not text(known) or not host:
            fail("no connection details")
        # The Port of the connection details, a text; the setting is a spin button.
        shown = int(text(wait("text", "Port")))
        if shown != port:
            fail(f"the window shows port {shown}, not {port}")
        print(f"ok: sharing on {host} port {port}")
        unnamed("sharing")
        shot("gui-sharing", 1020)

        # Go starts it from any of the GUI's threads.
        for task in os.listdir(f"/proc/{proc.pid}/task"):
            with open(f"/proc/{proc.pid}/task/{task}/children") as f:
                for child in f.read().split():
                    if os.path.basename(os.readlink(f"/proc/{child}/exe")) == "gosftpd":
                        server = int(child)
        if server is None:
            fail("the GUI runs no gosftpd")

        # The upload, with the host key checked against the known_hosts
        # line the window shows, for the host it names.
        known_hosts = os.path.join(partner, "known_hosts")
        with open(known_hosts, "w") as f:
            f.write(text(known) + "\n")
        done = subprocess.run(
            ["sftp", "-b", "-", "-P", str(port), "-i", key,
             "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
             "-o", f"UserKnownHostsFile={known_hosts}", "-o", f"HostKeyAlias=[{host}]:{port}",
             "partner@127.0.0.1"],
            input=f"put {upload}\n", text=True, capture_output=True, timeout=60)
        if done.returncode != 0:
            fail(f"sftp exited {done.returncode}:\n{done.stderr}")
        if not os.path.isfile(os.path.join(shared, "report.pdf")):
            fail("the upload is not in the shared folder")
        print("ok: sftp uploaded report.pdf")

        # The upload in the activity table.
        table = wait("table", "Latest transfers and changes")
        end = time.time() + 30
        cells = []
        while time.time() < end:
            cells = [c.get_name() for c in children(table)]
            if any("report.pdf" in (c or "") for c in cells):
                break
            time.sleep(0.5)
        else:
            fail(f"the activity table does not show the upload: {cells}")
        print("ok: the activity table shows the upload")
        shot("gui-activity", 380, 1.0)
    except BaseException:
        with open(log.name) as f:
            sys.stderr.write("gosftpd-gui's output:\n" + f.read())
        raise
    finally:
        # A killed GUI leaves no gosftpd: it stops when its stdin closes.
        proc.send_signal(signal.SIGKILL)
        proc.wait()
        launcher.terminate()
    # A race report does not stop the GUI, and SIGKILL hides its exit code.
    with open(log.name) as f:
        out = f.read()
    if "WARNING: DATA RACE" in out:
        sys.stderr.write("gosftpd-gui's output:\n" + out)
        fail("the race detector reported a data race in gosftpd-gui")
    if server is not None:
        end = time.time() + 30
        while os.path.exists(f"/proc/{server}") and time.time() < end:
            try:
                with open(f"/proc/{server}/stat") as f:
                    if f.read().split(")")[-1].split()[0] == "Z":
                        break
            except FileNotFoundError:
                break
            time.sleep(0.2)
        else:
            if os.path.exists(f"/proc/{server}"):
                os.kill(server, signal.SIGKILL)
                fail("gosftpd still runs 30s after the GUI was killed")
        print("ok: gosftpd stopped when the GUI was killed")
    shutil.rmtree(work, ignore_errors=True)


def main(args):
    if len(args) == 4 and args[0] == "--inner":
        inner(args[1], args[2], args[3])
        return
    shots = ""
    if len(args) > 2 and args[0] == "--screenshots":
        shots, args = os.path.abspath(args[1]), args[2:]
    if len(args) not in (1, 2) or args[0].startswith("-"):
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        sys.exit(2)
    outer(os.path.abspath(args[0]), os.path.abspath(args[1]) if len(args) == 2 else "", shots)


if __name__ == "__main__":
    main(sys.argv[1:])
