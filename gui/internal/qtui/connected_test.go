// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// What the window says of the people connected: who keeps what they had, and
// who has something only once they connect again.

// anotherDocs is what the status says of a folder Docs whose place another
// directory took; when that one is shared follows.
const anotherDocs = "Docs is another folder now, of the same name and place: that one is"

// noLooks has the window look for its folders only when a test calls look.
func noLooks(w *Window) { mainthread.Wait(func() { w.checked = time.Now().Add(time.Hour) }) }

// keeps returns whom the window names as keeping more than they have now.
func keeps(w *Window) []string { return on(func() []string { w.tick(); return w.keepers() }) }

// hup has gosftpd read its configuration as a terminal does, and waits until
// it has.
func hup(t *testing.T, w *Window, a *app.App) {
	t.Helper()
	n := reloads(t, a)
	if err := exec.CommandContext(t.Context(), "kill", "-HUP", strconv.Itoa(on(func() int { return w.shown.PID }))).Run(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gosftpd to read its configuration", func() bool { return reloads(t, a) > n })
}

// inTerminal changes what partner may do as gosftpd user set does.
func inTerminal(t *testing.T, a *app.App, access string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), a.G.Bin, "user", "set", "partner", "--config", a.G.Layout.Config(), "--access", access).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// setAccess changes what partner may do in the window.
func setAccess(t *testing.T, w *Window, access map[string]string) {
	t.Helper()
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, access) })
	settled(t, w, "partner's access", sharing)
}

// restartNow presses Restart now, ends the connection with end, and waits
// until gosftpd has started again.
func restartNow(t *testing.T, w *Window, end func()) {
	t.Helper()
	pid := on(func() int { return w.shown.PID })
	mainthread.Wait(func() {
		ask := w.confirm
		w.confirm = func(string, string) bool { return true }
		w.restartNow.Click()
		w.confirm = ask
	})
	end()
	waitFor(t, "the restart", func() bool { return w.state == sharing && w.shown.PID != pid })
}

// noLandlock has gosftpd share without Landlock, so that it can share another
// directory in the place of a folder at once, and returns the window for it.
func noLandlock(t *testing.T, w *Window, a *app.App) *Window {
	t.Helper()
	stop(t, w)
	byHand(t, a, func(s string) string { return strings.Replace(s, "[server]\n", "[server]\nlandlock = 'off'\n", 1) })
	w = open(t, a, Options{})
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	noLooks(w)
	return w
}

// Under Landlock, gosftpd shares the directory that took the place of a
// folder only once it has started again: until then the window does not say
// that it does.
func TestReplacedUnderLandlock(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	waitFor(t, "the activity", func() bool { return w.snap.Landlock != "" })
	if v := on(func() string { return w.snap.Landlock }); !strings.HasPrefix(v, "v") {
		t.Skipf("Landlock: %s", v)
	}
	end := connect(t, w, "partner", key)
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	look(t, w)
	settled(t, w, "another Docs", sharing)
	mainthread.Wait(func() {
		w.tick()
		if s, waits := w.status.Text(), w.waiting.Text(); s != anotherDocs+" shared once the server has started again." ||
			!strings.HasPrefix(waits, "The server has to start again to share the folder Docs. It does so by itself once nobody is connected. partner is connected now:") {
			t.Errorf("status %q, waiting %q", s, waits)
		}
		w.setStatus("read")
	})
	if out, err := sftp(t, w, "partner", key, "ls /Docs\n"); err == nil {
		t.Errorf("Docs is shared already:\n%s", out)
	}
	look(t, w)
	if s := status(w); s != "read" {
		t.Errorf("told again: %q", s)
	}

	pid := on(func() int { return w.shown.PID })
	end()
	waitFor(t, "the restart", func() bool { return w.state == sharing && w.shown.PID != pid })
	if s := status(w); s != "The server started again with the changes. "+anotherDocs+" shared instead." {
		t.Errorf("status after the restart: %q", s)
	}
	if out, err := sftp(t, w, "partner", key, "put "+key+" /Docs/x\n"); err != nil {
		t.Errorf("Docs is not shared: %v\n%s", err, out)
	}
}

// gosftpd may have a reason of its own not to share the directory that took
// the place of a folder, which a restart does not change: here a setting made
// by hand. The window says so, and that it is shared once it is.
func TestReplacedAndNotShared(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	share(t, w, inbox, docs)
	w = noLandlock(t, w, a)
	config, err := os.ReadFile(a.G.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "[mounts.Docs]\n", "[mounts.Docs]\nrequire_mountpoint = true\n", 1)
	})
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	look(t, w)
	settled(t, w, "another Docs", sharing)
	if s := status(w); s != anotherDocs+" not shared (the warnings under Activity say why)." {
		t.Errorf("status: %q", s)
	}
	byHand(t, a, func(string) string { return string(config) })
	hup(t, w, a)
	waitFor(t, "the window to say so", func() bool { return w.status.Text() == anotherDocs+" shared instead." })

	// While gosftpd refuses its configuration, it cannot say when.
	byHand(t, a, func(s string) string { return s + "\nlistne = 3\n" })
	rename(t, docs, docs+".older")
	mkdirs(t, docs)
	look(t, w)
	settled(t, w, "another Docs, while refused", sharing)
	if s := status(w); s != "Error: Docs is another folder now, of the same name and place. But gosftpd refused to read its configuration (config), and shares as before until it can." {
		t.Errorf("status while refused: %q", s)
	}
	byHand(t, a, func(string) string { return string(config) })
	look(t, w)
	settled(t, w, "another Docs, once read", sharing)
	if s := status(w); s != anotherDocs+" shared instead." {
		t.Errorf("status once read: %q", s)
	}
}

// Whoever connected while a folder was not shared has it only once they
// connect again: also when it had been closed, when another one took its
// place, and when it came back once before without the window noticing.
func TestBackForThoseConnected(t *testing.T) {
	dir := t.TempDir()
	inbox, above := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Team")
	docs := filepath.Join(above, "Docs")
	mkdirs(t, inbox, above, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	w = noLandlock(t, w, a)
	n := 0
	for _, tc := range []struct {
		what       string
		away, back func()
		want       string
	}{
		{"closed", func() { chmod(t, above, 0) }, func() { chmod(t, above, 0o755) }, "You may open the folder Docs again."},
		{"another", func() { n++; rename(t, docs, docs+strconv.Itoa(n)) }, func() { mkdirs(t, docs) }, anotherDocs + " shared instead."},
	} {
		for _, twice := range []bool{false, true} {
			tc.away()
			look(t, w)
			settled(t, w, tc.what, sharing)
			end := connect(t, w, "partner", key) // without Docs
			if twice {
				mainthread.Wait(w.poll.Stop)
				tc.back()
				hup(t, w, a)
				tc.away()
				mainthread.Wait(w.tick)
				settled(t, w, tc.what+", as before", sharing)
				mainthread.Wait(w.poll.Start2)
			}
			tc.back()
			look(t, w)
			settled(t, w, tc.what+", and back", sharing)
			if s, want := status(w), tc.want+" partner has Docs once they connect again."; s != want {
				t.Errorf("%s, back twice %t: status %q, want %q", tc.what, twice, s, want)
			}
			end()
			waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })
		}
	}
}

// The status names the folder that somebody has only once they connect again:
// it may tell of others, too.
func TestWhichFolderLater(t *testing.T) {
	dir := t.TempDir()
	inbox, docs, pics := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs"), filepath.Join(dir, "Pics")
	mkdirs(t, inbox, docs, pics)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs, pics)
	noLooks(w)
	check := func(what, prefix, suffix string) {
		t.Helper()
		look(t, w)
		settled(t, w, what, sharing)
		if s := status(w); !strings.HasPrefix(s, prefix) || !strings.HasSuffix(s, suffix) {
			t.Errorf("%s: status %q, want %q … %q", what, s, prefix, suffix)
		}
	}
	const gone, later = "press Remove.", "press Remove. partner has Pics once they connect again."

	rename(t, pics, pics+".away")
	check("Pics gone", "The folder Pics was not found at ", gone)
	end := connect(t, w, "partner", key) // without Pics
	rename(t, pics+".away", pics)
	rename(t, docs, docs+".away")
	check("Pics back, and Docs gone", "The folder Pics is there again. The folder Docs was not found at ", later)
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })

	// gosftpd refuses its configuration while the same happens.
	rename(t, docs+".away", docs)
	check("Docs back", "The folder Docs is there again.", "again.")
	rename(t, pics, pics+".away")
	check("Pics gone again", "The folder Pics was not found at ", gone)
	end = connect(t, w, "partner", key)
	config, err := os.ReadFile(a.G.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	byHand(t, a, func(s string) string { return s + "\nlistne = 3\n" })
	rename(t, pics+".away", pics)
	rename(t, docs, docs+".away")
	check("refused", "Error: The folder Pics is there again. The folder Docs was not found at ", "shares as before until it can.")
	byHand(t, a, func(string) string { return string(config) })
	check("read again", "The folder Docs was not found at ", later)

	// A folder that is closed is not one that they have.
	rename(t, docs+".away", docs)
	check("Docs back", "The folder Docs is there again.", "again.")
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })
	rename(t, docs, docs+".away")
	check("Docs gone", "The folder Docs was not found at ", gone)
	connect(t, w, "partner", key) // without Docs
	rename(t, docs+".away", docs)
	check("Docs back", "The folder Docs is there again. partner has Docs", " once they connect again.")
	chmod(t, docs, 0)
	defer chmod(t, docs, 0o755)
	check("Docs closed", "You have no permission to open the folder Docs", "")
	rename(t, pics, pics+".away")
	check("Pics gone", "The folder Pics was not found at ", gone)
}

// Somebody whose connection stays open without a session is connected: they
// can start another at any time, with what they had when they signed in.
func TestKeptConnection(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	d := on(func() supervisor.Details { return w.shown })
	run, end := gosftpdtest.Kept(t, gosftpdtest.Reachable(t, d.Host, d.Addresses), d.Port, d.KnownHosts, "partner", key)
	waitFor(t, "partner to be connected", func() bool { return slices.Contains(w.who, "partner") })
	setAccess(t, w, map[string]string{"Inbox": "read", "Docs": "read"})
	mainthread.Wait(func() {
		w.tick()
		if s, waits := w.connected.Text(), w.waiting.Text(); s != "Connected now: partner." || waits != "partner keeps the access they had until they disconnect. Restart now ends their connections." {
			t.Errorf("%q, waiting %q", s, waits)
		}
	})
	if out, err := run("put " + key + " /Docs/later\n"); err != nil {
		t.Errorf("another session on the connection: %v\n%s", err, out)
	}
	if got := keeps(w); !slices.Equal(got, []string{"partner"}) {
		t.Errorf("after a session that began now, the window names %q", got)
	}
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 && !w.waiting.IsVisible() })
	if out, err := sftp(t, w, "partner", key, "put "+key+" /Docs/again\n"); err == nil {
		t.Errorf("partner may still upload to Docs:\n%s", out)
	}
}

// Whoever connects after a restart has what gosftpd found as it started, not
// what the window saw before: here a directory that took the place of a
// folder since, and a change made in a terminal.
func TestConnectedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	end := connect(t, w, "partner", key)
	setAccess(t, w, map[string]string{"Inbox": "read", "Docs": "full"})
	noLooks(w)
	inTerminal(t, a, "Docs=full")
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	restartNow(t, w, end)
	do, end := commands(t, w, "partner", key)
	defer end()
	do("put " + key + " /new") // Docs is all they have, and so the top
	if _, err := os.Stat(filepath.Join(docs, "new")); err != nil {
		t.Errorf("partner is not in the Docs that is there now: %v", err)
	}
	if got := on(func() map[string]string { return person(w, "partner").p.Access }); len(got) != 1 || got["Docs"] != "full" {
		t.Errorf("the window says that partner may do %v", got)
	}
	if s := status(w); !strings.HasSuffix(s, anotherDocs+" shared instead.") {
		t.Errorf("status: %q", s)
	}
	look(t, w)
	settled(t, w, "a look", sharing)
	if got := keeps(w); len(got) > 0 {
		t.Errorf("the window names %q as keeping something", got)
	}
}

// When gosftpd reads its configuration without the window having asked, the
// window reads it too: here after SIGHUP, once somebody's access was changed
// in a terminal, and once another directory took the place of a folder.
func TestReadUnasked(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	stop(t, w)
	byHand(t, a, func(s string) string { return strings.Replace(s, "[server]\n", "[server]\nlandlock = 'off'\n", 1) })
	w = open(t, a, Options{})
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	noLooks(w)

	inTerminal(t, a, "Docs=read")
	hup(t, w, a)
	end := connect(t, w, "partner", key)
	waitFor(t, "the window to read it", func() bool {
		access := person(w, "partner").p.Access
		return len(access) == 1 && access["Docs"] == "read" && !w.busy
	})
	mainthread.Wait(func() {
		w.do(change{done: "Done.", run: func(ctx context.Context, cur app.Current) (app.Change, error) {
			cur.Drop = true
			return a.SetOnConflict(ctx, cur, "reject")
		}})
	})
	settled(t, w, "a change", sharing)
	if s, got := status(w), keeps(w); s != "Done." || len(got) > 0 {
		t.Errorf("status %q; the window names %q as keeping something", s, got)
	}
	end()

	inTerminal(t, a, "Docs=full")
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	hup(t, w, a)
	do, _ := commands(t, w, "partner", key)
	do("put " + key + " /new") // Docs is all they have, and so the top
	if _, err := os.Stat(filepath.Join(docs, "new")); err != nil {
		t.Errorf("partner is not in the Docs that is there now: %v", err)
	}
	waitFor(t, "the window to tell of it", func() bool { return w.status.Text() == anotherDocs+" shared instead." })
	look(t, w)
	settled(t, w, "a look", sharing)
	if got := keeps(w); len(got) > 0 {
		t.Errorf("the window names %q as keeping something", got)
	}
}

// When somebody breaks the configuration that gosftpd has just read, before
// the window has, the error is not left there once it can be read again.
func TestBrokenOnceRead(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	share(t, w, inbox)
	mainthread.Wait(w.poll.Stop)
	noLooks(w)
	inTerminal(t, a, "Inbox=read")
	hup(t, w, a)
	config, err := os.ReadFile(a.G.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	byHand(t, a, func(s string) string { return s + "\nlistne = 3\n" })
	mainthread.Wait(w.tick)
	settled(t, w, "a configuration that cannot be read", sharing)
	broken := status(w)
	if !strings.HasPrefix(broken, "Error: The configuration cannot be read: ") || !strings.HasSuffix(broken, "listne.") {
		t.Errorf("status: %q", broken)
	}
	look(t, w)
	if s := status(w); s != broken {
		t.Errorf("a look later: %q, want %q", s, broken)
	}
	byHand(t, a, func(string) string { return string(config) })
	look(t, w)
	settled(t, w, "a look at what can", sharing)
	if s := status(w); s != "gosftpd has read its configuration now, and what was changed applies." {
		t.Errorf("status: %q", s)
	}
	if got := on(func() map[string]string { return person(w, "partner").p.Access }); got["Inbox"] != "read" {
		t.Errorf("the window says that partner may do %v", got)
	}
}

// A change that the window does not make, because somebody else made another
// before it, leaves nothing that the window shows and gosftpd does not do.
func TestChangedInTerminal(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	inTerminal(t, a, "Docs=read")
	setAccess(t, w, map[string]string{"Inbox": "full", "Docs": "full"})
	if s := status(w); !strings.HasPrefix(s, "Error: ") || !strings.Contains(s, "changed meanwhile") || !strings.HasSuffix(s, " This is how things are now: make the change again if you still want it.") {
		t.Errorf("status: %q", s)
	}
	if got := on(func() map[string]string { return person(w, "partner").p.Access }); len(got) != 1 || got["Docs"] != "read" {
		t.Errorf("the window says that partner may do %v", got)
	}
	if out, err := sftp(t, w, "partner", key, "ls /Inbox\n"); err == nil {
		t.Errorf("partner may still use Inbox:\n%s", out)
	}
}

// Nobody is promised a folder of their own that is not there.
func TestNoFolderOfTheirOwn(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	stop(t, w)
	byHand(t, a, func(s string) string { return strings.Replace(s, docs, docs+"/{user}", 1) })
	w = open(t, a, Options{})
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	connect(t, w, "partner", key)
	rename(t, docs, docs+".away")
	look(t, w)
	settled(t, w, "Docs gone", sharing)
	rename(t, docs+".away", docs)
	look(t, w)
	settled(t, w, "Docs back", sharing)
	if s := status(w); s != "The folder Docs is there again." {
		t.Errorf("status: %q", s)
	}
}

// What a connection lacks the window knows also when the audit log does not
// record what was denied.
func TestAuditWithoutDenied(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	stop(t, w)
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "[audit]\n", "[audit]\nevents = ['conn', 'auth', 'session', 'transfer', 'modify']\n", 1)
	})
	w = open(t, a, Options{})
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	rename(t, docs, docs+".away")
	look(t, w)
	settled(t, w, "Docs gone", sharing)
	connect(t, w, "partner", key)
	if got := keeps(w); len(got) > 0 {
		t.Errorf("the window names %q as keeping something", got)
	}
	rename(t, docs+".away", docs)
	look(t, w)
	settled(t, w, "Docs back", sharing)
	if s := status(w); !strings.HasSuffix(s, " partner has Docs once they connect again.") {
		t.Errorf("status: %q", s)
	}
}

// What gosftpd refused before it stopped is not said once it has.
func TestStoppedDuringLook(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a, _ := newWindow(t, Options{})
	share(t, w, inbox, docs)
	noLooks(w)
	byHand(t, a, func(s string) string { return s + "\nlistne = 3\n" })
	mainthread.Wait(func() {
		w.do(change{look: true, run: func(ctx context.Context, _ app.Current) (app.Change, error) {
			c, err := a.Recheck(ctx)
			mainthread.Wait(func() { w.stop.Click() })
			waitFor(t, "gosftpd to stop", func() bool { return w.state == idle })
			return c, err
		}})
	})
	waitFor(t, "the look to end", func() bool { return !w.busy })
	byHand(t, a, func(s string) string { return strings.Replace(s, "\nlistne = 3\n", "", 1) })
	rename(t, docs, docs+".away")
	look(t, w)
	if s := status(w); !strings.HasPrefix(s, "The folder Docs was not found at ") || strings.Contains(s, "gosftpd") {
		t.Errorf("status: %q", s)
	}
}
