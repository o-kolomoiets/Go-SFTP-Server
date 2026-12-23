// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

func TestIncludes(t *testing.T) {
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

// person returns the row of the person named name, nil if none.
func person(w *Window, name string) *personRow {
	for _, r := range w.peopleRows {
		if r.p.Name == name {
			return r
		}
	}
	return nil
}

// People and folders change while sharing, read by gosftpd at once; a
// person connected keeps the old access until Restart now.
func TestManageWhileSharing(t *testing.T) {
	w, a, share := newWindow(t, Options{})
	key, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		w.AddFolder(share)
		w.name.SetText("partner")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.port.SetValue(port)
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
	idle := func(what string) {
		t.Helper()
		waitFor(t, what, func() bool { return !w.busy && w.state == sharing })
	}
	status := func() string { return on(func() string { return w.status.Text() }) }

	// Add a person while sharing: the form's Add person.
	mainthread.Wait(func() {
		if !w.addPersonB.IsVisible() || !w.addPersonB.IsEnabled() || !w.name.IsEnabled() {
			t.Error("Add person is not usable while sharing")
		}
		w.name.SetText("bob")
		w.usePassword.SetChecked(true)
		w.password.SetText("correct horse")
		w.addPersonB.Click()
	})
	idle("bob to be added")
	mainthread.Wait(func() {
		r := person(w, "bob")
		if r == nil || r.p.Access["Inbox"] != "upload" || !r.p.Password {
			t.Fatalf("bob: %+v (status %q)", r, w.status.Text())
		}
		if r.access.AccessibleName() != "Access of bob" || r.remove.AccessibleName() != "Remove bob" {
			t.Errorf("accessible names: %q, %q", r.access.AccessibleName(), r.remove.AccessibleName())
		}
		if w.name.Text() != "" || w.password.Text() != "" {
			t.Error("the form keeps the person added")
		}
		// The details are partner's, and bob's once chosen: disabling bob
		// shows partner's again.
		if w.userBox.Count() != 2 || w.userBox.CurrentText() != "partner" {
			t.Errorf("the details offer %d users and show %q", w.userBox.Count(), w.userBox.CurrentText())
		}
		w.showUser("bob")
		if c := w.fields["command"].Text(); w.userBox.CurrentText() != "bob" || !strings.Contains(c, " bob@") {
			t.Errorf("the details show %q and %q for bob", w.userBox.CurrentText(), c)
		}
		w.toggle(r.p)
	})
	idle("bob to be disabled")
	if got := on(func() string { return w.userBox.CurrentText() + " " + w.fields["command"].Text() }); !strings.HasPrefix(got, "partner ") || !strings.Contains(got, " partner@") {
		t.Errorf("the details show %q after bob was disabled", got)
	}
	if s := status(); !strings.Contains(s, "bob may no longer log in") {
		t.Errorf("status after Disable: %q", s)
	}
	mainthread.Wait(func() {
		if r := person(w, "bob"); r == nil || r.p.Status != "disabled" || r.toggle.Text() != "Enable" {
			t.Errorf("bob after Disable: %+v", r)
		}
		w.removePerson(person(w, "bob").p)
	})
	idle("bob to be removed")
	if on(func() bool { return person(w, "bob") != nil }) {
		t.Error("bob is still listed")
	}

	// on_conflict, at once.
	mainthread.Wait(func() {
		w.onConflict.SetCurrentIndex(1)
		w.setOnConflict(1)
	})
	idle("on_conflict")
	if got := on(func() string { return w.cur.Settings.OnConflict }); got != "reject" {
		t.Errorf("on_conflict = %q", got)
	}

	// partner connects, and loses upload to Inbox: they keep it until
	// Restart now, which the window offers.
	d := supervisor.Details{
		Host:       on(func() string { return w.fields["host"].Text() }),
		KnownHosts: on(func() string { return w.fields["known_hosts"].Text() }),
	}
	d.Port, _ = strconv.Atoi(on(func() string { return w.fields["port"].Text() }))
	if _, err := net.DefaultResolver.LookupHost(t.Context(), d.Host); err != nil {
		t.Skipf("the host name %q does not resolve: %v", d.Host, err)
	}
	end := gosftpdtest.Session(t, d.Host, d.Port, d.KnownHosts, "partner", key)
	waitFor(t, "partner to be connected", func() bool { return slices.Contains(w.who, "partner") })
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "read"}) })
	idle("partner's access")
	if s := status(); !strings.Contains(s, "partner keeps the old access") || !on(func() bool { return w.restartNow.IsVisible() }) {
		t.Errorf("status after narrowing a connected person's access: %q, Restart now visible %v", s, on(func() bool { return w.restartNow.IsVisible() }))
	}
	command := on(func() string { return w.fields["command"].Text() })
	// The session ends first: a stop waits up to 30 s for it.
	end()
	mainthread.Wait(func() { w.restartNow.Click() })
	waitFor(t, "the restart", func() bool { return w.state == sharing && !w.restartNow.IsVisible() })
	if s := status(); s != "The server started again with the changes." {
		t.Errorf("status after Restart now: %q", s)
	}
	if !a.Sharing() || on(func() string { return w.fields["command"].Text() }) != command {
		t.Error("not sharing, or other details, after the restart")
	}

	// A second folder while sharing, then Docs read-only.
	docs := filepath.Join(filepath.Dir(share), "Docs")
	if err := os.Mkdir(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	mainthread.Wait(func() { w.AddFolder(docs) })
	waitFor(t, "Docs to be shared", func() bool { return !w.busy && w.state == sharing && len(w.folders) == 2 })
	mainthread.Wait(func() {
		r := w.folders[0] // Docs, by name
		if r.folder.Name != "Docs" {
			t.Fatalf("folders: %q", folderNames(w))
		}
		r.access.SetCurrentIndex(accessRead)
		w.folderAccessChanged(r)
	})
	waitFor(t, "Docs to be read-only", func() bool { return !w.busy && w.state == sharing })
	mainthread.Wait(func() {
		if !w.cur.Settings.Folders[0].ReadOnly {
			t.Errorf("Docs: %+v (status %q)", w.cur.Settings.Folders[0], w.status.Text())
		}
	})
}

// shared returns a window that has shared folders, by their paths, with
// partner, and shares no more.
func shared(t *testing.T, folders ...string) (*Window, *app.App) {
	t.Helper()
	w, a, _ := newWindow(t, Options{})
	_, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	mainthread.Wait(func() {
		for _, f := range folders {
			w.AddFolder(f)
		}
		w.name.SetText("partner")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.port.SetValue(port)
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
	mainthread.Wait(func() { w.stop.Click() })
	waitFor(t, "the stop", func() bool { return w.state == idle })
	return w, a
}

// reopen opens another window on the configuration of a.
func reopen(t *testing.T, a *app.App) *Window {
	t.Helper()
	w := on(func() *Window { w := New(a, Options{}); w.quit = func() {}; w.Show(); return w })
	t.Cleanup(func() {
		if a.Sharing() {
			a.StopNow()
			// The window hears of the exit before it goes.
			waitFor(t, "the stop", func() bool { return w.state == idle })
		}
		mainthread.Wait(func() { w.win.Hide(); w.win.DeleteLater() })
	})
	waitFor(t, "the configuration to be read", func() bool { return w.state == idle })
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

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// Folders that were moved are named as not found, and Find… shares them
// from their new place with the people they had, also when both moved.
func TestFindFolder(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox, docs)
	rename(t, inbox, inbox+".new")
	rename(t, docs, docs+".new")

	w := reopen(t, a)
	status := func() string { return on(func() string { return w.status.Text() }) }
	row := func(name string) *folderRow {
		for _, r := range w.folders {
			if r.folder.Name == name {
				return r
			}
		}
		t.Fatalf("no row of %s", name)
		return nil
	}
	find := func(name, path string) {
		t.Helper()
		mainthread.Wait(func() {
			w.askFolder = func(string) string { return path }
			row(name).find.Click()
		})
		waitFor(t, "Find… of "+name, func() bool { return !w.busy })
	}
	if s := status(); !strings.HasPrefix(s, "The folders Docs and Inbox were not found.") {
		t.Errorf("status with both folders moved: %q", s)
	}
	mainthread.Wait(func() {
		if r := row("Inbox"); r.label.Text() != "Inbox: "+inbox+" (not found)" || !r.find.IsVisible() {
			t.Errorf("row %q, Find… visible %v", r.label.Text(), r.find.IsVisible())
		}
		w.start.Click()
	})
	waitFor(t, "the start to fail", func() bool { return w.state == idle })
	if s := status(); !strings.HasPrefix(s, "Error: The folders Docs and Inbox were not found.") || on(func() string { return w.more.ToPlainText() }) == "" {
		t.Errorf("status after Start sharing: %q", s)
	}
	find("Inbox", "") // cancelled
	if on(func() bool { return w.unsaved != nil }) {
		t.Error("a cancelled Find… changed something")
	}
	find("Inbox", inbox+".new")
	if s := status(); !strings.Contains(s, "This is not saved yet. The folder Docs was not found at "+docs) {
		t.Errorf("status after Inbox was found: %q", s)
	}
	find("Docs", inbox+".new")
	if s := status(); !strings.Contains(s, "is shared already, as Inbox") {
		t.Errorf("status after the folder of Inbox was chosen for Docs: %q", s)
	}
	find("Docs", docs+".new")
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Found Docs at ") || w.unsaved != nil || len(w.cur.Missing) != 0 {
			t.Errorf("status after both were found: %q, unsaved %v, missing %q", s, w.unsaved, w.cur.Missing)
		}
		if r := row("Inbox"); r.label.Text() != "Inbox: "+inbox+".new" || r.find.IsVisible() {
			t.Errorf("row %q, Find… visible %v", r.label.Text(), r.find.IsVisible())
		}
		if got := person(w, "partner").p.Access; len(got) != 2 {
			t.Errorf("partner may use %v, want both folders", got)
		}
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })

	// Missing while sharing: a change of the configuration says so, and a
	// folder that is back needs no dialog.
	rename(t, docs+".new", docs)
	mainthread.Wait(func() {
		w.onConflict.SetCurrentIndex(1)
		w.setOnConflict(1)
	})
	waitFor(t, "the change to fail", func() bool { return !w.busy })
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Error: This cannot be saved now. The folder Docs was not found at ") || w.onConflict.CurrentIndex() != 0 {
			t.Errorf("status of a change with a folder missing: %q, choice %d", s, w.onConflict.CurrentIndex())
		}
	})
	rename(t, docs, docs+".new")
	mainthread.Wait(func() {
		w.askFolder = func(string) string { t.Error("asked for a folder that is back"); return "" }
		row("Docs").find.Click()
	})
	waitFor(t, "Docs to be back", func() bool { return !w.busy && len(w.cur.Missing) == 0 })
	if s := status(); !strings.HasPrefix(s, "The folder Docs is there again.") {
		t.Errorf("status with Docs back: %q", s)
	}
}

// The only folder is gone for good: another one is added, and then the
// missing one can be removed.
func TestReplaceMissingFolder(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox)
	if err := os.RemoveAll(inbox); err != nil {
		t.Fatal(err)
	}
	w := reopen(t, a)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		if w.folders[0].remove.IsEnabled() {
			t.Error("the only folder can be removed")
		}
		w.AddFolder(docs)
		if s := w.status.Text(); !strings.HasPrefix(s, "Added "+docs+" as Docs. This is not saved yet. The folder Inbox was not found at "+inbox) || folderNames(w) != "Inbox,Docs" {
			t.Errorf("after Docs was added: folders %s, status %q", folderNames(w), s)
		}
		w.folders[0].remove.Click()
	})
	waitFor(t, "Inbox to go", func() bool { return !w.busy && folderNames(w) == "Docs" })
	mainthread.Wait(func() {
		if w.unsaved != nil || len(w.cur.Missing) != 0 || len(w.cur.Settings.Folders) != 1 {
			t.Errorf("unsaved %v, missing %q, folders %v, status %q", w.unsaved, w.cur.Missing, w.cur.Settings.Folders, w.status.Text())
		}
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
}

// A change that would drop settings made by hand names them and asks; No
// changes nothing.
func TestSettingsByHand(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox)
	config := func() string {
		data, err := os.ReadFile(a.G.Layout.Config())
		if err != nil {
			t.Error(err)
		}
		return string(data)
	}
	edited := config() + "\n[limits]\nmax_connections = 50\n"
	if err := os.WriteFile(a.G.Layout.Config(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	w := reopen(t, a)
	var asked []string
	answer := false
	port := on(w.port.Value)
	mainthread.Wait(func() {
		if more := w.more.ToPlainText(); !strings.Contains(more, "limits.max_connections") {
			t.Errorf("the window does not name the setting: %q", more)
		}
		w.confirm = func(_, text string) bool { asked = append(asked, text); return answer }
		for _, change := range []func(){
			func() { w.AddFolder(docs) },
			func() { w.onConflict.SetCurrentIndex(1); w.setOnConflict(1) },
			func() { w.folders[0].access.SetCurrentIndex(accessRead); w.folderAccessChanged(w.folders[0]) },
			func() { w.applyPassword(person(w, "partner").p, "correct horse") },
			func() {
				w.name.SetText("bob")
				w.usePassword.SetChecked(true)
				w.password.SetText("correct horse")
				w.addPersonB.Click()
			},
			func() { w.start.Click() }, // would add bob
			func() {
				w.name.SetText("")
				w.password.SetText("")
				w.port.SetValue(port + 1)
				w.start.Click()
			},
		} {
			asked = nil
			change()
			if len(asked) != 1 || !strings.Contains(asked[0], "limits.max_connections") || w.busy || w.state != idle {
				t.Fatalf("asked %q, busy %v, state %d", asked, w.busy, w.state)
			}
			if s := w.status.Text(); !strings.HasPrefix(s, "Nothing was changed") {
				t.Errorf("status after No: %q", s)
			}
		}
		if folderNames(w) != "Inbox" || w.onConflict.CurrentIndex() != 0 || w.folders[0].access.CurrentIndex() != accessUpload || w.port.Value() != port {
			t.Errorf("after No the window shows folders %s, on_conflict %d, access %d, port %d", folderNames(w), w.onConflict.CurrentIndex(), w.folders[0].access.CurrentIndex(), w.port.Value())
		}
		asked = nil
		w.start.Click() // changes nothing: no question
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
	if len(asked) != 0 || config() != edited {
		t.Errorf("a start that changes nothing asked %q, or changed the configuration", asked)
	}
	mainthread.Wait(func() {
		answer = true
		w.AddFolder(docs)
	})
	waitFor(t, "Docs to be shared", func() bool { return !w.busy && w.state == sharing && len(w.folders) == 2 })
	if len(asked) != 1 || strings.Contains(config(), "max_connections = 50") || on(func() int { return len(w.cur.ByHand) }) != 0 {
		t.Errorf("after Yes: asked %q, by hand %q\n%s", asked, w.cur.ByHand, config())
	}
}

// A folder made read-only leaves people who may only upload with nothing:
// the window names them. The people who lose something are found by the
// folders before and after.
func TestReadOnly(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _ := shared(t, inbox)
	mainthread.Wait(func() {
		w.folders[0].access.SetCurrentIndex(accessRead)
		w.folderAccessChanged(w.folders[0])
	})
	waitFor(t, "the change", func() bool { return !w.busy })
	if s := on(func() string { return w.status.Text() }); !strings.HasPrefix(s, "Inbox is read-only. partner may only upload to it, and now can neither upload nor download") {
		t.Errorf("status: %q", s)
	}

	people := []supervisor.Person{
		{Name: "amy", Access: map[string]string{"In": "read"}},
		{Name: "bob", Access: map[string]string{"In": "upload", "Docs": "read"}},
		{Name: "eve"},
	}
	in, docs := supervisor.Folder{Name: "In", Path: "/in"}, supervisor.Folder{Name: "Docs", Path: "/docs"}
	readOnly := in
	readOnly.ReadOnly = true
	moved := in
	moved.Path = "/new"
	for _, tc := range []struct {
		before, after []supervisor.Folder
		want          []string
	}{
		{[]supervisor.Folder{in, docs}, []supervisor.Folder{docs, moved}, nil},
		{[]supervisor.Folder{in, docs}, []supervisor.Folder{docs}, []string{"amy", "bob"}},
		{[]supervisor.Folder{in, docs}, []supervisor.Folder{in}, []string{"bob"}},
		{[]supervisor.Folder{in, docs}, []supervisor.Folder{readOnly, docs}, []string{"bob"}},
		{[]supervisor.Folder{readOnly, docs}, []supervisor.Folder{readOnly, docs}, nil},
		{[]supervisor.Folder{readOnly, docs}, []supervisor.Folder{in, docs}, nil},
	} {
		if got := losers(people, tc.before, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("losers(%v, %v) = %q, want %q", tc.before, tc.after, got, tc.want)
		}
	}
}

// With nobody who may sign in, the details show no user and no command to
// copy, and a person added is shown at once.
func TestNobodyInDetails(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _ := shared(t, inbox)
	_, pub := gosftpdtest.KeyPair(t)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
	mainthread.Wait(func() { w.removePerson(person(w, "partner").p) })
	waitFor(t, "partner to be removed", func() bool { return !w.busy && len(w.cur.People) == 0 })
	mainthread.Wait(func() {
		if w.userBox.Count() != 0 || w.userBox.IsEnabled() || w.user != "" || w.fields["command"].Text() != "" {
			t.Errorf("the details offer %d users, command %q", w.userBox.Count(), w.fields["command"].Text())
		}
		w.name.SetText("bob")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.addPersonB.Click()
	})
	waitFor(t, "bob to be added", func() bool { return !w.busy && len(w.cur.People) == 1 })
	mainthread.Wait(func() {
		if w.userBox.CurrentText() != "bob" || !w.userBox.IsEnabled() || !strings.Contains(w.fields["command"].Text(), " bob@") {
			t.Errorf("the details show %q and %q", w.userBox.CurrentText(), w.fields["command"].Text())
		}
	})
}

// Names and messages never become markup.
func TestPlainText(t *testing.T) {
	w, _, share := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.AddFolder(share)
		w.cur.People = []supervisor.Person{{Name: "bob", Status: "active"}}
		w.showPeople()
		for what, l := range map[string]*qt.QLabel{
			"status": w.status, "connected": w.connected, "activity": w.actState, "folder": w.folders[0].label, "people": w.people,
		} {
			if l.TextFormat() != qt.PlainText {
				t.Errorf("the label %s takes markup", what)
			}
		}
		box := newBox(qt.QMessageBox__Question, "Remove?", "<b>x</b>", qt.QMessageBox__Yes, w.win.QWidget)
		defer box.DeleteLater()
		if box.TextFormat() != qt.PlainText || box.Text() != "<b>x</b>" {
			t.Errorf("a message box takes markup, or shows %q", box.Text())
		}
	})
	if got := plainToolTip(`<img src="file:///etc/passwd"> & co`); got != "<p style='white-space:pre-wrap'>&lt;img src=&#34;file:///etc/passwd&#34;&gt; &amp; co</p>" {
		t.Errorf("plainToolTip = %q", got)
	}
	if got := plainToolTip(""); got != "" {
		t.Errorf("plainToolTip of nothing = %q", got)
	}
}

// A port that cannot be used says why in plain words.
func TestStartFailed(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	for message, want := range map[string]string{
		"listen tcp :22: bind: permission denied":        "This system keeps ports below 1024 for itself: choose a higher one, such as 2022.",
		"listen tcp :2022: bind: address already in use": "Another program may use port 2022: choose another port.",
	} {
		mainthread.Wait(func() {
			w.startFailed(&supervisor.StartError{Kind: "listen", Address: ":22", Message: message}, "")
			if s := w.status.Text(); !strings.HasSuffix(s, message+". "+want) {
				t.Errorf("status %q, want %q", s, want)
			}
		})
	}
}

func TestPathsMove(t *testing.T) {
	for _, tc := range []struct {
		before, after map[string]string
		want          string // "" for no move
	}{
		{map[string]string{"Inbox": "upload"}, map[string]string{"Inbox": "upload", "Docs": "read"}, "/Inbox/report.pdf"},
		{map[string]string{"Inbox": "upload", "Docs": "read"}, map[string]string{"Docs": "read"}, "/Docs/report.pdf becomes /report.pdf"},
		{map[string]string{"Inbox": "upload"}, map[string]string{"Inbox": "read"}, ""},
		{map[string]string{"Inbox": "upload", "Docs": "read"}, map[string]string{"Inbox": "read", "Docs": "full"}, ""},
		{map[string]string{}, map[string]string{"Inbox": "upload"}, ""},
		{map[string]string{"Inbox": "upload"}, map[string]string{}, ""},
	} {
		got := pathsMove("partner", tc.before, tc.after)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("pathsMove(%v, %v) = %q, want %q", tc.before, tc.after, got, tc.want)
		}
	}
}

// A change that ends after gosftpd stopped leaves the stop's message,
// and offers no restart.
func TestChangedAfterExit(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.state = idle
		w.setStatus("Error: gosftpd stopped unexpectedly: signal: killed")
		w.changed("Uploads to an existing file: refuse the upload.", nil, app.Change{Reloaded: true, RestartRequired: []string{"mounts.Docs.path"}}, nil, true)
		if s := w.status.Text(); s != "Error: gosftpd stopped unexpectedly: signal: killed" || w.offerRestart || w.state != idle {
			t.Errorf("status %q, offer restart %v, state %d", s, w.offerRestart, w.state)
		}
		if !strings.Contains(w.more.ToPlainText(), "applies when sharing starts again") {
			t.Errorf("details: %q", w.more.ToPlainText())
		}
	})
}

// Restart now does nothing when gosftpd exited while its question was
// open.
func TestRestartAfterQuestion(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.state, w.who = sharing, []string{"partner"}
		w.confirm = func(string, string) bool { w.state = idle; return true }
		w.restart(true)
		if w.state != idle {
			t.Errorf("state %d after the question", w.state)
		}
	})
}

// Closing the window during a change closes it once the change is done,
// not half-way through.
func TestCloseDuringChange(t *testing.T) {
	w, _, share := newWindow(t, Options{})
	_, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	mainthread.Wait(func() {
		w.AddFolder(share)
		w.name.SetText("partner")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.port.SetValue(port)
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing })
	mainthread.Wait(func() { w.stop.Click() })
	waitFor(t, "the stop", func() bool { return w.state == idle })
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
