// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

var testBin string

func init() { runtime.LockOSThread() } // Qt's main thread is the process's

// TestMain runs the tests while the main thread runs Qt's event loop, on
// the offscreen platform: the tests change widgets through mainthread.
// There they use t.Error, never t.Fatal, which would end the main thread.
func TestMain(m *testing.M) {
	bin, clean, err := gosftpdtest.Build(filepath.Join("..", "..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testBin = bin
	_ = os.Setenv("QT_QPA_PLATFORM", "offscreen")
	qt.NewQApplication([]string{os.Args[0]})
	qt.QGuiApplication_SetQuitOnLastWindowClosed(false)
	done := make(chan int, 1)
	go func() {
		done <- m.Run()
		mainthread.Start(qt.QCoreApplication_Quit)
	}()
	qt.QApplication_Exec()
	code := <-done
	clean()
	os.Exit(code)
}

// on runs f on the Qt main thread and returns its result.
func on[T any](f func() T) T { return mainthread.Wait2(f) }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !on(ok); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// newWindow opens a window on an empty state directory and returns it with
// its App and a folder to share, Inbox.
func newWindow(t *testing.T, opts Options) (*Window, *app.App, string) {
	t.Helper()
	gosftpdtest.SkipRoot(t)
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	share := filepath.Join(dir, "Inbox")
	mkdirs(t, share)
	a := &app.App{G: supervisor.Gosftpd{Bin: testBin, Layout: supervisor.Layout{Dir: filepath.Join(dir, "state")}}}
	return open(t, a, opts), a, share
}

// windows are the open ones, by the app they show: the last of each.
var windows = map[*app.App]*Window{}

// open opens a window for a. A question that the test does not expect
// fails it, and is answered with No. The window for a that was there before
// does nothing by itself from then on: an app has one window, and a second
// one would take from it what is new about the folders.
func open(t *testing.T, a *app.App, opts Options) *Window {
	t.Helper()
	if before := windows[a]; before != nil {
		mainthread.Wait(before.poll.Stop)
		waitFor(t, "the last look of the window before", func() bool { return !before.checking })
	}
	w := on(func() *Window {
		w := New(a, opts)
		w.quit = func() {}
		w.confirm = func(question, text string) bool { t.Errorf("asked %q: %s", question, text); return false }
		w.askFolder = func(title string) string { t.Errorf("asked for a folder: %s", title); return "" }
		w.askAccess = func(name string, _ []supervisor.Folder, _ map[string]string, _ bool) (map[string]string, bool) {
			t.Errorf("asked what %s may do", name)
			return nil, false
		}
		w.askName = func(_, suggested string, _ []string) (string, bool) { return suggested, true }
		w.Show()
		return w
	})
	windows[a] = w
	t.Cleanup(func() {
		delete(windows, a)
		// Whatever is under way ends, and the window hears of it, before
		// it goes.
		mainthread.Wait(func() {
			w.confirm = func(string, string) bool { return true }
			w.win.Close()
		})
		waitFor(t, "the window to come to rest", func() bool {
			if w.stopNow.IsEnabled() {
				w.stopSharing(true)
			}
			return !w.busy && !w.checking && (w.state == idle || w.state == broken)
		})
		mainthread.Wait(func() { w.poll.Stop(); w.win.Hide(); w.win.DeleteLater() })
	})
	waitFor(t, "the configuration to be read", func() bool { return w.state != loading })
	return w
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// chmod gives dir the mode, until the test ends.
func chmod(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func status(w *Window) string { return on(w.status.Text) }

// add has w add the folder at each path, as Add folder… does once one is
// chosen, and waits until that is done.
func add(t *testing.T, w *Window, paths ...string) {
	t.Helper()
	for _, p := range paths {
		mainthread.Wait(func() { w.AddFolder(p) })
		waitFor(t, "Add folder…", func() bool { return !w.busy })
	}
}

// settled waits until no change runs and the window is in the state s.
func settled(t *testing.T, w *Window, what string, s state) {
	t.Helper()
	waitFor(t, what, func() bool { return !w.busy && w.state == s })
}

// share has w share folders, which the person partner may use as a new one
// may use a single folder. It returns the file of partner's key.
func share(t *testing.T, w *Window, folders ...string) (key string) {
	t.Helper()
	key, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	add(t, w, folders...)
	mainthread.Wait(func() {
		ask := w.askAccess
		w.askAccess = func(_ string, folders []supervisor.Folder, _ map[string]string, _ bool) (map[string]string, bool) {
			return app.FullAccess(folders), true
		}
		w.name.SetText("partner")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.port.SetValue(port)
		w.start.Click()
		w.askAccess = ask
	})
	started(t, w)
	return key
}

// started waits until w shares, or fails the test with what went wrong.
func started(t *testing.T, w *Window) {
	t.Helper()
	waitFor(t, "sharing", func() bool { return w.state == sharing || w.state == idle && !w.busy })
	if on(func() state { return w.state }) != sharing {
		t.Fatalf("not sharing: %s\n%s", status(w), on(w.more.ToPlainText))
	}
}

func stop(t *testing.T, w *Window) {
	t.Helper()
	waitFor(t, "everyone to be gone", func() bool { return len(w.who) == 0 })
	mainthread.Wait(func() { w.stop.Click() })
	settled(t, w, "the stop", idle)
}

// connect opens an SFTP session of user, which end closes, and waits until
// w knows of it.
func connect(t *testing.T, w *Window, user, key string) (end func()) {
	t.Helper()
	_, end = commands(t, w, user, key)
	return end
}

// commands is connect with do, which runs an sftp command in the session.
func commands(t *testing.T, w *Window, user, key string) (do func(command string), end func()) {
	t.Helper()
	d := on(func() supervisor.Details { return w.shown })
	// One that ends just now may still count.
	before := on(func() []supervisor.Session { return w.snap.Connected })
	do, end = gosftpdtest.Commands(t, gosftpdtest.Reachable(t, d.Host, d.Addresses), d.Port, d.KnownHosts, user, key)
	waitFor(t, user+" to be connected", func() bool {
		return slices.ContainsFunc(w.snap.Connected, func(s supervisor.Session) bool {
			return s.User == user && s.SessionID != "" && !slices.ContainsFunc(before, func(b supervisor.Session) bool { return b.ConnID == s.ConnID })
		})
	})
	return do, end
}

// sftp runs the batch commands as user.
func sftp(t *testing.T, w *Window, user, key, batch string) (out string, err error) {
	t.Helper()
	d := on(func() supervisor.Details { return w.shown })
	return gosftpdtest.TrySFTP(t, gosftpdtest.Reachable(t, d.Host, d.Addresses), d.Port, d.KnownHosts, user, key, batch)
}

// Every input control and every Copy button has an accessible name
// (ADR 0013, "Look and behaviour").
func TestAccessibleNames(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	add(t, w, inbox)
	mainthread.Wait(func() {
		controls := map[string]*qt.QWidget{
			"name": w.name.QWidget, "password": w.password.QWidget, "generate": w.generate.QWidget,
			"key": w.key.QWidget, "port": w.port.QWidget, "on_conflict": w.onConflict.QWidget,
			"access": w.folders[0].access.QWidget, "remove": w.folders[0].remove.QWidget,
			"user": w.userBox.QWidget, "copy all": w.copyAll.QWidget, "find": w.folders[0].find.QWidget,
			"page": w.scroll.QWidget, "more": w.more.QWidget,
		}
		for k, f := range w.fields {
			controls[k] = f.QWidget
		}
		for what, c := range controls {
			if c.AccessibleName() == "" {
				t.Errorf("%s has no accessible name", what)
			}
		}
		if got := w.folders[0].access.AccessibleName(); got != "Access to Inbox" {
			t.Errorf("access combo box: %q", got)
		}
	})
}

// Enter presses the button that has the focus, as Space does.
func TestEnterPresses(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		asked := 0
		w.askFolder = func(string) string { asked++; return "" }
		w.addFolder.SetFocus()
		for n, k := range []qt.Key{qt.Key_Return, qt.Key_Enter, qt.Key_Space} {
			for _, typ := range []qt.QEvent__Type{qt.QEvent__KeyPress, qt.QEvent__KeyRelease} {
				ev := qt.NewQKeyEvent(typ, int(k), qt.NoModifier)
				qt.QCoreApplication_SendEvent(w.addFolder.QObject, ev.QEvent)
			}
			if asked != n+1 {
				t.Errorf("key %#x: Add folder… was pressed %d times, want %d", k, asked, n+1)
			}
		}
	})
}

// The mouse wheel changes no setting that is under it, in the page or in a
// dialog: the setting passes it on, and the page scrolls. Qt passes on only
// a wheel of the system, so here it is enough that the setting refuses it.
func TestWheel(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	add(t, w, inbox)
	mainthread.Wait(func() {
		w.onConflict.SetCurrentIndex(1)
		w.folders[0].access.SetCurrentIndex(accessRead)
		w.port.SetValue(3000)
		w.userBox.AddItems([]string{"amy", "bob"})
		w.userBox.SetEnabled(true)
	})
	form := on(func() *accessForm {
		return w.newAccessForm("amy", []supervisor.Folder{{Name: "In"}, {Name: "Docs"}}, map[string]string{"In": "upload", "Docs": "read"}, false)
	})
	defer mainthread.Wait(form.dlg.DeleteLater)
	boxes := map[string]*qt.QComboBox{
		"on_conflict": w.onConflict, "the access of a folder": w.folders[0].access, "User": w.userBox, "the access of a person": form.combos[0],
	}
	wheel := func(what string, c *qt.QWidget, delta int) {
		pos := qt.NewQPointF3(5, 5)
		defer pos.Delete()
		global := qt.NewQPointF3(5, 5)
		defer global.Delete()
		pixels, angle := qt.NewQPoint2(0, 0), qt.NewQPoint2(0, delta)
		defer pixels.Delete()
		defer angle.Delete()
		ev := qt.NewQWheelEvent(pos, global, *pixels, *angle, qt.NoButton, qt.NoModifier, qt.NoScrollPhase, false)
		defer ev.Delete()
		qt.QCoreApplication_SendEvent(c.QObject, ev.QEvent)
		if ev.IsAccepted() {
			t.Errorf("%s keeps the wheel from the page", what)
		}
	}
	mainthread.Wait(func() {
		for what, c := range boxes {
			was := c.CurrentIndex()
			c.SetFocus()
			wheel(what, c.QWidget, -120)
			wheel(what, c.QWidget, 120)
			wheel(what, c.QWidget, 120)
			if c.CurrentIndex() != was || c.FocusPolicy()&qt.WheelFocus == qt.WheelFocus {
				t.Errorf("the wheel changed %s from %d to %d, or gives it the focus", what, was, c.CurrentIndex())
			}
		}
		wheel("the port", w.port.QWidget, 120)
		if w.port.Value() != 3000 || w.port.FocusPolicy()&qt.WheelFocus == qt.WheelFocus {
			t.Errorf("the wheel changed the port to %d, or gives it the focus", w.port.Value())
		}
	})
}

// The field that is wrong gets the focus, and the name says beside its
// field which names may be used.
func TestRefused(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	refused := func(what, want string, focus *qt.QWidget) {
		t.Helper()
		mainthread.Wait(func() {
			w.start.Click()
			if s := w.status.Text(); !strings.HasPrefix(s, "Error: ") || !strings.Contains(s, want) || w.state != idle {
				t.Errorf("Start sharing %s: %q, want %q", what, s, want)
			}
			if got := w.win.FocusWidget(); got == nil || got.UnsafePointer() != focus.UnsafePointer() {
				t.Errorf("Start sharing %s does not go to the field", what)
			}
		})
	}
	refused("with nothing filled in", "choose a folder", w.addFolder.QWidget)
	add(t, w, inbox)
	refused("without a person", "add a person", w.name.QWidget)
	mainthread.Wait(func() {
		if got := w.nameNote.Text(); got != "A name has "+supervisor.NameRule+"." {
			t.Errorf("beside an empty name: %q", got)
		}
		w.name.SetText("Ben Miller")
		if got := w.nameNote.Text(); !strings.HasPrefix(got, "This name cannot be used.") || !strings.HasSuffix(got, " Try ben.miller.") || w.name.AccessibleDescription() != got {
			t.Errorf("beside Ben Miller: %q", got)
		}
		w.password.SetText("correct horse")
	})
	refused("with a name gosftpd does not take", "ben.miller", w.name.QWidget)
	mainthread.Wait(func() { w.name.SetText("ben.miller"); w.password.SetText("") })
	refused("without a password", "a password or their public key", w.password.QWidget)
	mainthread.Wait(func() { w.useKey.SetChecked(true); w.key.SetText("no key") })
	refused("with something else than a key", "", w.key.QWidget)
}

func TestShareAndStop(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	add(t, w, inbox)
	share(t, w, inbox) // which adds it once only
	port := on(w.port.Value)
	mainthread.Wait(func() {
		if len(w.folders) != 1 {
			t.Errorf("%d folders listed, want 1", len(w.folders))
		}
		for _, k := range []string{"host", "port", "fingerprint", "known_hosts", "command"} {
			if w.fields[k].Text() == "" {
				t.Errorf("connection detail %s is empty", k)
			}
		}
		if got, want := w.fields["addresses"].Text(), strings.Join(w.shown.Addresses, ", "); got != want {
			t.Errorf("addresses = %q, want %q", got, want)
		}
		if got := w.userBox.CurrentText(); got != "partner" {
			t.Errorf("user = %q", got)
		}
		if !strings.HasPrefix(w.fields["fingerprint"].Text(), "SHA256:") || !strings.Contains(w.fields["command"].Text(), "partner@") {
			t.Errorf("details: %q, %q", w.fields["fingerprint"].Text(), w.fields["command"].Text())
		}
		// The person added is listed, the form cleared; people and
		// folders may change while sharing, the port may not.
		if w.name.Text() != "" || w.key.Text() != "" || !w.name.IsEnabled() || w.port.IsEnabled() || !w.stop.IsEnabled() || w.start.IsEnabled() {
			t.Error("the form is not cleared, or not as it should be while sharing")
		}
		if r := person(w, "partner"); r == nil || !strings.HasPrefix(personText(r.p), "partner (public key). Inbox: upload") {
			t.Errorf("people: %+v", w.cur.People)
		}
		if got := w.portNote.Text(); got != "Stop sharing to change it." || w.port.AccessibleDescription() != got {
			t.Errorf("beside the port: %q", got)
		}
		// Not the warning of the init that ran before partner was added.
		if more := w.more.ToPlainText(); strings.Contains(more, "no users") {
			t.Errorf("a stale warning after the start: %q", more)
		}
		w.copyAll.Click()
		if got := qt.QGuiApplication_Clipboard().Text(); got != detailsText(w.shown, person(w, "partner").p) {
			t.Errorf("Copy all copied %q", got)
		}
		if s := w.status.Text(); s != "Copied what partner needs to connect: paste it into a message to them." {
			t.Errorf("status after Copy all: %q", s)
		}
	})
	if !a.Sharing() {
		t.Fatal("the app does not share")
	}
	stop(t, w)
	if s := status(w); s != "Sharing stopped." {
		t.Errorf("status after Stop: %q", s)
	}
	if on(func() bool { return w.details.IsVisible() || !w.start.IsEnabled() || w.portNote.Text() != "" }) {
		t.Error("details shown, Start disabled or the port explained after the stop")
	}

	// A port typed for the next start outlasts another change, and is
	// written by the start.
	mainthread.Wait(func() {
		w.port.SetValue(port + 1)
		w.toggle(person(w, "partner").p)
	})
	settled(t, w, "partner to be disabled", idle)
	mainthread.Wait(func() {
		if w.port.Value() != port+1 || w.cur.Port() != port {
			t.Errorf("the port shown is %d and the one of the configuration %d after another change", w.port.Value(), w.cur.Port())
		}
	})
}

// A second window on the same state directory shows what was shared and
// starts sharing at launch with --start-sharing. What it has to say about
// settings made by hand stays with the start.
func TestStartSharingAtLaunch(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	add(t, w, inbox)
	mainthread.Wait(func() { w.folders[0].access.SetCurrentIndex(accessRead) })
	share(t, w)
	port := on(w.port.Value)
	stop(t, w)
	byHand(t, a, func(s string) string { return s + "\n[limits]\nmax_connections = 50\n" })

	again := open(t, a, Options{StartSharing: true})
	started(t, again)
	mainthread.Wait(func() {
		if len(again.folders) != 1 || again.folders[0].access.CurrentIndex() != accessRead || again.port.Value() != port {
			t.Errorf("the second window shows %d folders, port %d", len(again.folders), again.port.Value())
		}
		if again.userBox.CurrentText() != "partner" {
			t.Errorf("user = %q", again.userBox.CurrentText())
		}
		if more := again.more.ToPlainText(); !strings.Contains(more, "made by hand: limits.max_connections") {
			t.Errorf("the start hides the settings made by hand: %q", more)
		}
		again.stopSharing(true)
	})
	settled(t, again, "the stop", idle)
	if s := status(again); s != "Sharing stopped." {
		t.Errorf("status after Stop now: %q", s)
	}
}

// Stop sharing asks when people are connected, and names them, as closing
// the window does. The status says whom the stop waits for.
func TestStopAsks(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	for what, stops := range map[string]struct {
		press       func()
		asks, waits string
	}{
		"Stop sharing": {w.stop.Click, "Stop sharing? partner is connected. The server", "Stopping"},
		"Close":        {func() { w.win.Close() }, "Stop sharing? partner is connected. Closing the window stops sharing. The server", "Closing"},
	} {
		if !a.Sharing() {
			mainthread.Wait(func() { w.start.Click() })
			started(t, w)
		}
		end := connect(t, w, "partner", key)
		var asked []string
		quits := 0
		mainthread.Wait(func() {
			w.quit = func() { quits++ }
			w.confirm = func(question, text string) bool { asked = append(asked, question+" "+text); return len(asked) > 1 }
			stops.press()
			if w.state != sharing {
				t.Errorf("%s: stopped after No", what)
			}
			stops.press()
			if want := stops.asks + " waits up to 30 s for them to finish, then cuts their transfers."; w.state != stopping || len(asked) != 2 || asked[0] != want {
				t.Errorf("%s: state %d, asked %q", what, w.state, asked)
			}
			if want := stops.waits + ": waiting up to 30 s for partner to disconnect. Stop now ends their connections."; w.status.Text() != want {
				t.Errorf("%s: status %q, want %q", what, w.status.Text(), want)
			}
		})
		end()
		settled(t, w, "the stop", idle)
		waitFor(t, "the quit", func() bool { return (quits > 0) == (what == "Close") })
		mainthread.Wait(func() { w.quitDone = false })
	}
}

// Stop now asks as well, unless Stop sharing did before it, and an error of
// before does not stay below what the stop says.
func TestStopNowAsks(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	connect(t, w, "partner", key)
	var asked []string
	mainthread.Wait(func() {
		w.fail("something went wrong", "in detail")
		w.confirm = func(question, text string) bool { asked = append(asked, question+" "+text); return len(asked) > 1 }
		w.stopNow.Click()
		if w.state != sharing || !w.more.IsVisible() {
			t.Errorf("after No: state %d, details visible %v", w.state, w.more.IsVisible())
		}
		w.stopNow.Click()
		if len(asked) != 2 || asked[0] != "Stop sharing now? partner is connected. Their connections end at once, and transfers under way are cut off." {
			t.Errorf("asked %q", asked)
		}
	})
	settled(t, w, "the stop", idle)
	mainthread.Wait(func() {
		if s := w.status.Text(); s != "Sharing stopped." || w.more.IsVisible() || a.Sharing() {
			t.Errorf("status %q, details %q", s, w.more.ToPlainText())
		}
		w.start.Click()
	})
	started(t, w)
	connect(t, w, "partner", key)
	mainthread.Wait(func() {
		asked = append(asked, "again") // answered with Yes
		w.stop.Click()
		n := len(asked)
		w.stopNow.Click()
		if w.state != stopping || len(asked) != n {
			t.Errorf("Stop now after Stop sharing: state %d, asked %q", w.state, asked[n:])
		}
	})
	settled(t, w, "the second stop", idle)
}

// byHand edits config.toml, as a person with an editor would.
func byHand(t *testing.T, a *app.App, edit func(string) string) {
	t.Helper()
	data, err := os.ReadFile(a.G.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	after := edit(string(data))
	if after == string(data) {
		t.Fatalf("nothing to edit in the configuration:\n%s", data)
	}
	if err := os.WriteFile(a.G.Layout.Config(), []byte(after), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A configuration that cannot be read leaves the window unable to change
// it.
func TestUnreadable(t *testing.T) {
	gosftpdtest.SkipRoot(t)
	t.Setenv("HOME", t.TempDir())
	state := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.toml"), []byte("no_such_key = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &app.App{G: supervisor.Gosftpd{Bin: testBin, Layout: supervisor.Layout{Dir: state}}}
	w := open(t, a, Options{StartSharing: true})
	mainthread.Wait(func() {
		if w.state != broken || w.start.IsEnabled() || w.addFolder.IsEnabled() || w.name.IsEnabled() {
			t.Errorf("state %d, Start enabled %v", w.state, w.start.IsEnabled())
		}
		if !strings.HasPrefix(w.status.Text(), "Error: Could not read the configuration") || w.more.ToPlainText() == "" {
			t.Errorf("status %q, details %q", w.status.Text(), w.more.ToPlainText())
		}
	})
	if a.Sharing() {
		t.Error("sharing with --start-sharing over an unreadable configuration")
	}
}

// A start that failed says why in plain words.
func TestStartFailed(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	for message, want := range map[string]string{
		"listen tcp :22: bind: permission denied":        "This system keeps ports below 1024 for itself: choose a higher one, such as 2022.",
		"listen tcp :2022: bind: address already in use": "Another program may use this port: choose another one.",
	} {
		mainthread.Wait(func() {
			w.startFailed(&supervisor.StartError{Kind: "listen", Address: ":22", Message: message}, "", "")
			if s := w.status.Text(); !strings.HasSuffix(s, message+". "+want) {
				t.Errorf("status %q, want %q", s, want)
			}
		})
	}
	mainthread.Wait(func() {
		w.startFailed(&supervisor.VersionError{}, "Before. ", "")
		if s := w.status.Text(); !strings.HasPrefix(s, "Error: Before. This gosftpd-gui and its gosftpd come from different releases") {
			t.Errorf("status with another version's gosftpd: %q", s)
		}
	})
}

// What gosftpd wrote takes the room it needs below the page, and not more
// than leaves the page usable.
func TestMoreHeight(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		line := w.more.FontMetrics().LineSpacing()
		w.showMore("one line")
		one := w.more.Height()
		w.showMore("one line\nand another")
		if two := w.more.Height(); one < line || one > 3*line || two != one+line {
			t.Errorf("one line takes %d pixels, two take %d, and a line has %d", one, two, line)
		}
		w.showMore(strings.Repeat("word ", 100))
		if long := w.more.Height(); long < one+3*line {
			t.Errorf("a line that wraps takes %d pixels", long)
		}
		w.showMore(strings.Repeat("line\n", 100))
		if most := w.more.Height(); most != 120 || !w.more.IsVisible() {
			t.Errorf("100 lines take %d pixels, visible %v", most, w.more.IsVisible())
		}
		w.showMore("")
		if w.more.IsVisible() {
			t.Error("an empty pane is shown")
		}
	})
}

// Names and messages never become markup.
func TestPlainText(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	const name = `<img src="file:///etc/passwd"> & co`
	add(t, w, inbox)
	mainthread.Wait(func() {
		w.cur.People = []supervisor.Person{{Name: "bob", Status: "active"}}
		w.showPeople()
		for what, l := range map[string]*qt.QLabel{
			"status": w.status, "connected": w.connected, "activity": w.actState, "folder": w.folders[0].label, "people": w.people,
			"waiting": w.waiting, "name": w.nameNote,
		} {
			if l.TextFormat() != qt.PlainText {
				t.Errorf("the label %s takes markup", what)
			}
		}
		box := w.question("Remove <b>bob</b>?", "<b>x</b>")
		defer box.DeleteLater()
		if box.TextFormat() != qt.PlainText || box.Text() != "Remove <b>bob</b>?\n\n<b>x</b>" {
			t.Errorf("a question takes markup, or does not stand in the box: %q", box.Text())
		}
		if no := box.Button(qt.QMessageBox__No); !same(box.DefaultButton().QWidget, no.QWidget) {
			t.Error("Enter does not answer No")
		}
		// People who connect choose the names of files.
		w.snap = app.Snapshot{Entries: []app.Entry{{Time: time.Now(), User: "bob", What: "Uploaded", File: name}}}
		w.showActivity(true)
		file := w.actTable.Item(0, len(activityColumns)-1)
		if file.Text() != name || file.ToolTip() != plainToolTip(name) {
			t.Errorf("the table shows %q with the tooltip %q", file.Text(), file.ToolTip())
		}
	})
	if got := plainToolTip(name); got != "<p style='white-space:pre-wrap'>&lt;img src=&#34;file:///etc/passwd&#34;&gt; &amp; co</p>" {
		t.Errorf("plainToolTip = %q", got)
	}
	if got := plainToolTip(""); got != "" {
		t.Errorf("plainToolTip of nothing = %q", got)
	}
}
