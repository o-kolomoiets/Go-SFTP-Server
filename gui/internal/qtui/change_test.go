// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

func TestNarrows(t *testing.T) {
	for _, tc := range []struct {
		before, after map[string]string
		narrows       bool
	}{
		{map[string]string{"A": "read"}, map[string]string{"A": "read", "B": "upload"}, false},
		{map[string]string{"A": "read"}, map[string]string{"A": "readwrite"}, false},
		{map[string]string{"A": "upload"}, map[string]string{"A": "full"}, false},
		{map[string]string{"A": "readwrite"}, map[string]string{"A": "read"}, true},
		{map[string]string{"A": "read"}, map[string]string{"A": "upload"}, true},
		{map[string]string{"A": "read"}, map[string]string{}, true},
		{map[string]string{"A": "list,read"}, map[string]string{"A": "full"}, true}, // set by hand: any change counts
	} {
		if got := narrows(tc.before, tc.after); got != tc.narrows {
			t.Errorf("narrows(%v, %v) = %v", tc.before, tc.after, got)
		}
	}
}

// Who keeps something they would not get any more, and who gets something
// only later, for the changes that take or give any.
func TestKeepersAndGain(t *testing.T) {
	in, docs := supervisor.Folder{Name: "In"}, supervisor.Folder{Name: "Docs"}
	readOnly := in
	readOnly.ReadOnly = true
	config := func(byHand []string, folders []supervisor.Folder, status string, access map[string]string) served {
		return served{cur: app.Current{ByHand: byHand, Settings: supervisor.Settings{Folders: folders}, People: []supervisor.Person{{Name: "amy", Status: status, Access: access}}}}
	}
	dir := func() fs.FileInfo {
		fi, err := os.Stat(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	docs1, docs2 := dir(), dir()
	at := func(v served, dir fs.FileInfo) served {
		v.cur.Dirs = map[string]fs.FileInfo{"Docs": dir}
		return v
	}
	waiting := func(v served, keys ...string) served { v.pending = keys; return v }
	missing := func(v served, names ...string) served { v.unavailable = names; return v }
	shut := func(v served, names ...string) served { v.cur.Shut, v.shut = names, names; return v }
	two := []supervisor.Folder{in, docs}
	both := map[string]string{"In": "upload", "Docs": "read"}
	all := config(nil, two, "active", both)
	one := config(nil, two, "active", map[string]string{"In": "upload"})
	less := config(nil, two, "active", map[string]string{"In": "read", "Docs": "read"})
	more := config(nil, two, "active", map[string]string{"In": "full", "Docs": "read"})
	const hasDocs, inMore = "amy has Docs once they connect again.", "amy may do more in In once they connect again."
	for _, tc := range []struct {
		what             string
		got, before, now served // what amy got as they connected, before the change, and after it
		keep             bool
		gain             string
	}{
		{"nothing", all, all, all, false, ""},
		{"less access", all, all, less, true, inMore}, // to see what is in it, which upload does not let them
		{"more access", all, all, more, false, inMore},
		{"a folder taken away", all, all, config(nil, []supervisor.Folder{docs}, "active", map[string]string{"Docs": "read"}), true, ""},
		{"a folder made read-only", all, all, config(nil, []supervisor.Folder{readOnly, docs}, "active", both), true, ""},
		{"disabled", all, all, config(nil, two, "disabled", both), false, ""}, // the reload ends it
		{"disabled, and the reload ends nothing", all, all, config([]string{"reload.disconnect_removed_users"}, two, "disabled", both), true, ""},
		{"another folder", one, one, all, false, hasDocs},
		{"another folder, and more in the first", one, one, more, false, inMore + " " + hasDocs},
		{"another folder, shared only after a restart", one, one, missing(waiting(all, "mounts.Docs.path"), "Docs"), false, ""},
		{"uploads, let only after a restart", config(nil, []supervisor.Folder{readOnly, docs}, "active", both), config(nil, []supervisor.Folder{readOnly, docs}, "active", both), waiting(all, "mounts.In.read_only"), false, ""},
		{"a folder that went missing", all, all, missing(all, "Docs"), true, ""},
		{"a folder that is back", missing(all, "Docs"), missing(all, "Docs"), all, false, hasDocs},
		{"a folder that is back, and was never gone for them", all, missing(all, "Docs"), all, false, ""},
		{"the same, and they have less of another than they may", less, missing(more, "Docs"), more, false, ""},
		{"a folder where they got nothing", shut(all, "Docs"), shut(all, "Docs"), shut(all, "Docs"), false, ""},
		{"a folder where nobody gets anything now", all, all, shut(all, "Docs"), true, ""},
		{"another setting that waits", all, all, waiting(all, "metrics.listen"), false, ""},
		{"a folder that is back, told before", missing(all, "Docs"), all, all, false, ""},
		{"another directory", at(all, docs1), at(all, docs1), at(all, docs2), true, ""},
		{"another directory, of no use to them", at(one, docs1), at(one, docs1), at(one, docs2), false, ""},
		{"the first directory again", at(all, docs1), at(all, docs2), at(all, docs1), false, ""},
		{"a directory that no look tells", at(all, docs1), at(all, docs1), at(all, nil), false, ""},
	} {
		got, _ := tc.got.grant("amy")
		w := &Window{cur: tc.now.cur, serves: tc.now, who: []string{"amy"}, has: map[string]grant{"c1": got, "c2": got}}
		for _, id := range []string{"c1", "c2"} { // twice
			w.snap.Connected = append(w.snap.Connected, supervisor.Session{ConnID: id, User: "amy", Without: slices.Concat(tc.got.unavailable, tc.got.shut)})
		}
		if got := slices.Equal(w.keepers(), []string{"amy"}); got != tc.keep {
			t.Errorf("%s: keepers %q", tc.what, w.keepers())
		}
		if got := w.gain(tc.before, nil); got != tc.gain {
			t.Errorf("%s: gain %q, want %q", tc.what, got, tc.gain)
		}
		// Docs is back, after the status told of it: only for whoever did not
		// have it all the time.
		_, had := got.less(slices.Concat(tc.got.unavailable, tc.got.shut)).access["Docs"]
		now, _ := w.now().to("amy")
		want := tc.gain
		if want == "" && !had && now.access["Docs"] != "" {
			want = hasDocs
		}
		if got := w.gain(tc.before, []string{"Docs"}); got != want {
			t.Errorf("%s, and Docs is back: gain %q, want %q", tc.what, got, want)
		}
	}

	// With two connections, one of them from before Docs was theirs, they are
	// named once.
	now := config(nil, two, "active", map[string]string{"In": "upload", "Docs": "full"})
	first, _ := one.grant("amy")
	second, _ := all.grant("amy")
	w := &Window{cur: now.cur, serves: now, who: []string{"amy"}, has: map[string]grant{"c1": first, "c2": second}}
	w.snap.Connected = []supervisor.Session{{ConnID: "c1", User: "amy"}, {ConnID: "c2", User: "amy"}}
	if got := w.gain(all, nil); got != hasDocs {
		t.Errorf("two connections: gain %q, want %q", got, hasDocs)
	}
}

// What a connection got is what gosftpd served when it began: not what the
// files say now, nor what gosftpd read since.
func TestGranted(t *testing.T) {
	config := func(docs string) served {
		return served{cur: app.Current{People: []supervisor.Person{{Name: "amy", Status: "active", Access: map[string]string{"Docs": docs}}}}}
	}
	w := &Window{
		cur: config("full").cur, serves: config("readwrite"), before: config("read"), reads: 2,
		has: map[string]grant{"known": {access: map[string]string{"Docs": "upload"}}, "ended": {}},
	}
	var got []string
	for id, g := range w.granted([]supervisor.Session{
		{ConnID: "known", User: "amy", Reloads: 2},
		{ConnID: "since", User: "amy", Reloads: 2},
		{ConnID: "before", User: "amy", Reloads: 1},
		{ConnID: "next", User: "amy", Reloads: 3}, // what gosftpd serves then is not shown yet
	}) {
		got = append(got, id+" "+g.access["Docs"])
	}
	slices.Sort(got)
	if want := []string{"before read", "known upload", "since readwrite"}; !slices.Equal(got, want) {
		t.Errorf("granted %q, want %q", got, want)
	}
}

func TestWaits(t *testing.T) {
	path, upload := []string{"mounts.Docs.path"}, []string{`mounts."My files".read_only`, "mounts.In.path", "mounts.Docs.path", "metrics.listen"}
	for _, tc := range []struct {
		n    waits
		want string
	}{
		{waits{}, ""},
		{waits{who: []string{"amy"}, missing: []string{"In"}}, ""},
		{waits{pending: path}, "The server has to start again to share the folder Docs."},
		{waits{pending: path, who: []string{"amy", "bob"}}, "The server has to start again to share the folder Docs. It does so by itself once nobody is connected. " +
			"amy and bob are connected now: Restart now gives their transfers up to 30 s."},
		{waits{pending: path, held: true}, "The server has to start again to share the folder Docs. Press Restart now to have it do so."},
		{waits{pending: upload, missing: []string{"In"}}, "The server has to start again to share the folders In and Docs, let people upload to My files and use the new metrics.listen. " +
			"It cannot without the folder In: find or remove it first."},
		// Find… is only for a folder that is not there, and the last one cannot be removed.
		{waits{pending: path, missing: []string{"In"}, last: true}, "The server has to start again to share the folder Docs. It cannot without the folder In: find it first."},
		{waits{pending: path, missing: []string{"In"}, closed: []string{"In"}}, "The server has to start again to share the folder Docs. It cannot without the folder In: remove it first."},
		{waits{pending: path, missing: []string{"In"}, closed: []string{"In"}, last: true}, "The server has to start again to share the folder Docs. It cannot without the folder In: add another one first, then remove it."},
		{waits{pending: path, missing: []string{"In", "My files"}, closed: []string{"In"}}, "The server has to start again to share the folder Docs. It cannot without the folders In and My files: find or remove My files, and remove In, first."},
		{waits{pending: path, missing: []string{"In", "My files"}, closed: []string{"In"}, last: true}, "The server has to start again to share the folder Docs. It cannot without the folders In and My files: find My files, and remove In, first."},
		{waits{keep: []string{"amy"}, who: []string{"amy"}}, "amy keeps the access they had until they disconnect. Restart now ends their connections."},
		{waits{keep: []string{"amy", "bob"}, missing: []string{"In"}}, "amy and bob keep the access they had until they disconnect. Stop sharing ends their connections."},
	} {
		if got := tc.n.text(); got != tc.want {
			t.Errorf("%+v:\n got %s\nwant %s", tc.n, got, tc.want)
		}
	}
}

// A change that would drop settings made by hand names them and asks; No
// changes nothing, in the files and in the window.
func TestSettingsByHand(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox)
	byHand(t, a, func(s string) string { return s + "\n[limits]\nmax_connections = 50\n" })
	config := func() string {
		data, err := os.ReadFile(a.G.Layout.Config())
		if err != nil {
			t.Error(err)
		}
		return string(data)
	}
	edited := config()

	w := open(t, a, Options{})
	var asked []string
	answer := false
	port := on(w.port.Value)
	mainthread.Wait(func() {
		if more := w.more.ToPlainText(); !strings.Contains(more, "limits.max_connections") {
			t.Errorf("the window does not name the setting: %q", more)
		}
		w.confirm = func(_, text string) bool { asked = append(asked, text); return answer }
	})
	bob := func(name, password string) {
		w.name.SetText(name)
		w.usePassword.SetChecked(true)
		w.password.SetText(password)
	}
	for what, change := range map[string]func(){
		"Add folder…":                     func() { w.AddFolder(docs) },
		"on_conflict":                     func() { w.onConflict.SetCurrentIndex(1); w.setOnConflict(1) },
		"Read only":                       func() { w.folders[0].access.SetCurrentIndex(accessRead); w.folderAccessChanged(w.folders[0]) },
		"Password…":                       func() { w.applyPassword(person(w, "partner").p, "correct horse", false) },
		"Add person":                      func() { bob("bob", "correct horse"); w.addPersonB.Click(); bob("", "") },
		"Start sharing with a new person": func() { bob("bob", "correct horse"); w.start.Click(); bob("", "") },
		"Start sharing on another port":   func() { w.port.SetValue(port + 1); w.start.Click() },
	} {
		asked = nil
		mainthread.Wait(change)
		waitFor(t, what, func() bool { return !w.busy }) // Add folder… looks at the folder first
		mainthread.Wait(func() {
			if len(asked) != 1 || !strings.Contains(asked[0], "limits.max_connections") || w.busy || w.state != idle {
				t.Errorf("%s: asked %q, busy %v, state %d", what, asked, w.busy, w.state)
				return
			}
			if s := w.status.Text(); !strings.HasPrefix(s, "Nothing was changed") {
				t.Errorf("%s: status after No: %q", what, s)
			}
			if folderNames(w) != "Inbox" || w.onConflict.CurrentIndex() != 0 || w.folders[0].access.CurrentIndex() != accessUpload || w.port.Value() != port {
				t.Errorf("%s: after No the window shows folders %s, on_conflict %d, access %d, port %d", what, folderNames(w), w.onConflict.CurrentIndex(), w.folders[0].access.CurrentIndex(), w.port.Value())
			}
		})
	}
	mainthread.Wait(func() {
		asked = nil
		w.start.Click() // changes nothing: no question
	})
	started(t, w)
	if len(asked) != 0 || config() != edited {
		t.Errorf("a start that changes nothing asked %q, or changed the configuration", asked)
	}
	mainthread.Wait(func() { answer = true })
	add(t, w, docs)
	settled(t, w, "Docs to be shared", sharing)
	if len(asked) != 1 || strings.Contains(config(), "max_connections = 50") || on(func() int { return len(w.cur.ByHand) }) != 0 || on(func() string { return folderNames(w) }) != "Docs,Inbox" {
		t.Errorf("after Yes: asked %q\n%s", asked, config())
	}
}

// What was changed in the files while the window was open is not undone:
// the change is refused, the window shows the files, and the change can be
// made again.
func TestChangedMeanwhile(t *testing.T) {
	dir := t.TempDir()
	inbox, docs, pics := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs"), filepath.Join(dir, "Pics")
	mkdirs(t, inbox, docs, pics)
	w, a := shared(t, inbox)
	byHand(t, a, func(s string) string { return s + "\n[mounts.Docs]\npath = '" + docs + "'\n" })
	add(t, w, pics)
	settled(t, w, "the change to be refused", idle)
	mainthread.Wait(func() {
		s := w.status.Text()
		if !strings.HasPrefix(s, "Error: ") || !strings.Contains(s, "changed meanwhile") || !strings.HasSuffix(s, "This is how things are now: make the change again if you still want it.") {
			t.Errorf("status: %q", s)
		}
		if got := folderNames(w); got != "Docs,Inbox" {
			t.Errorf("the window shows %s", got)
		}
	})
	add(t, w, pics)
	settled(t, w, "Pics to be shared", idle)
	if got := on(func() string { return folderNames(w) }); got != "Docs,Inbox,Pics" {
		t.Errorf("folders %s (status %q)", got, status(w))
	}

	// A start with another port does not undo one made in the file.
	port := on(w.port.Value)
	byHand(t, a, func(s string) string {
		return s + "\n[limits]\nmax_connections = 50\n"
	})
	mainthread.Wait(func() {
		w.port.SetValue(port + 1)
		w.start.Click()
	})
	settled(t, w, "the start to be refused", idle)
	if s := status(w); !strings.Contains(s, "changed meanwhile") || a.Sharing() || on(func() []string { return w.cur.ByHand })[0] != "limits.max_connections" {
		t.Errorf("status after a start over a new setting: %q", s)
	}
}

// A change that ends after gosftpd stopped leaves the stop's message, and
// offers no restart.
func TestChangedAfterExit(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.state = idle
		w.setStatus("Error: gosftpd stopped unexpectedly: signal: killed")
		w.changed("Uploads to an existing file: refuse the upload.", served{}, app.Change{Reloaded: true, RestartRequired: []string{"mounts.Docs.path"}}, nil, true)
		if s := w.status.Text(); s != "Error: gosftpd stopped unexpectedly: signal: killed" || w.restartNow.IsVisible() || w.waiting.IsVisible() || w.state != idle {
			t.Errorf("status %q, Restart now visible %v, state %d", s, w.restartNow.IsVisible(), w.state)
		}
		if !strings.Contains(w.more.ToPlainText(), "applies when sharing starts again") {
			t.Errorf("details: %q", w.more.ToPlainText())
		}
		w.changed("Added bob.", served{}, app.Change{ReloadFailed: "config", ReloadDetail: "ERROR no"}, nil, false)
		if s := w.status.Text(); s != "Error: Added bob. But gosftpd refused to read its configuration (config), and shares as before until it can." || w.more.ToPlainText() != "ERROR no" {
			t.Errorf("status after a reload that failed: %q", s)
		}
		// After an error in gosftpd nobody knows what it serves with.
		for err, want := range map[error]string{
			nil:                  "Error: Added bob. But an error in gosftpd kept it from reading its configuration to the end",
			errors.New("no bob"): "Error: no bob. An error in gosftpd also kept it from reading the configuration to the end",
		} {
			w.changed("Added bob.", served{}, app.Change{ReloadFailed: app.ReloadInternal}, err, false)
			if s := w.status.Text(); !strings.HasPrefix(s, want) || !strings.HasSuffix(s, "To be sure, stop sharing and start it again.") || strings.Contains(s, "as before") {
				t.Errorf("status after a reload that panicked: %q", s)
			}
		}
	})
}

// What a change says that ended while sharing stopped is still there once
// it has.
func TestChangedDuringStop(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _, _ := newWindow(t, Options{})
	share(t, w, inbox)
	mainthread.Wait(func() {
		w.stop.Click()
		w.changed("Added bob.", served{}, app.Change{}, nil, true)
	})
	settled(t, w, "the stop", idle)
	if s, more := status(w), on(w.more.ToPlainText); s != "Sharing stopped." || more != "Saved meanwhile: Added bob. It applies when sharing starts again." {
		t.Errorf("status %q, details %q", s, more)
	}
}

// Restart now does nothing when gosftpd exited while its question was
// open.
func TestRestartAfterQuestion(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.poll.Stop()
		w.state, w.who = sharing, []string{"partner"}
		w.confirm = func(string, string) bool { w.state = idle; return true }
		w.restartClicked()
		if w.state != idle {
			t.Errorf("state %d after the question", w.state)
		}
	})
}

// Nothing is changed while something else is under way.
func TestChangeUnderWay(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		never := change{run: func(context.Context, app.Current) (app.Change, error) {
			t.Error("the change was made")
			return app.Change{}, nil
		}}
		for _, under := range []struct {
			busy  bool
			state state
		}{{true, idle}, {false, stopping}} {
			w.busy, w.state = under.busy, under.state
			w.do(never)
			if s := w.status.Text(); s != "Error: Nothing was changed: the server was stopping or starting. Try again now." {
				t.Errorf("%+v: status %q", under, s)
			}
			w.setStatus("")
		}
		w.busy, w.state = false, idle
	})
}

// A change that hangs until its time is over: the window shows what is in
// the files all the same.
func TestChangeTimesOut(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, a := shared(t, inbox)
	mainthread.Wait(func() {
		w.patience = 50 * time.Millisecond
		w.do(change{done: "Disabled partner.", run: func(ctx context.Context, _ app.Current) (app.Change, error) {
			c, err := a.Disable(t.Context(), "partner")
			<-ctx.Done()
			return c, firstError(err, ctx.Err())
		}})
	})
	settled(t, w, "the change", idle)
	mainthread.Wait(func() {
		if r := person(w, "partner"); r.p.Status != "disabled" || !strings.HasPrefix(w.status.Text(), "Error: ") {
			t.Errorf("partner is shown as %q, status %q", r.p.Status, w.status.Text())
		}
	})
}

// A gosftpd that does not answer: the change is saved and shown, and the
// window says that it may not apply yet.
func TestNoAnswer(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	share(t, w, inbox)
	a.ReloadTimeout = 100 * time.Millisecond
	pid := on(func() int { return w.shown.PID })
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGCONT) }()
	mainthread.Wait(func() { person(w, "partner").toggle.Click() })
	settled(t, w, "partner to be disabled", sharing)
	mainthread.Wait(func() {
		const want = "Error: partner may no longer log in. But gosftpd does not answer, so this may not apply yet: until then, people have the access they had. Stop now ends their connections."
		if s := w.status.Text(); s != want || person(w, "partner").p.Status != "disabled" {
			t.Errorf("status %q, partner %+v", s, person(w, "partner").p)
		}
	})

	// Once it does, the window says so.
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gosftpd to read its configuration", func() bool { return w.unread == unread{} })
	look(t, w)
	if s := status(w); s != "gosftpd has read its configuration now, and what was changed applies." {
		t.Errorf("status once it has: %q", s)
	}
}

// Closing the window during a change closes it once the change is done,
// not half-way through.
func TestCloseDuringChange(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _ := shared(t, inbox)
	quits := 0
	mainthread.Wait(func() {
		w.quit = func() { quits++ }
		w.setOnConflict(2)
		if !w.busy || w.win.Close() {
			t.Error("the window closed during a change")
		}
	})
	waitFor(t, "the change and the quit", func() bool { return !w.busy && quits > 0 })
	if got := on(func() string { return w.cur.Settings.OnConflict }); got != "overwrite" {
		t.Errorf("on_conflict = %q", got)
	}
}
