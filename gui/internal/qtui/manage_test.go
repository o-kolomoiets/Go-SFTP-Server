// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// person returns the row of the person named name, nil if none.
func person(w *Window, name string) *personRow {
	for _, r := range w.peopleRows {
		if r.p.Name == name {
			return r
		}
	}
	return nil
}

// People and folders change while sharing, read by gosftpd at once. The
// connection details follow the person added.
func TestManageWhileSharing(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)

	mainthread.Wait(func() {
		if !w.addPersonB.IsVisible() || !w.addPersonB.IsEnabled() || !w.name.IsEnabled() {
			t.Error("Add person is not usable while sharing")
		}
		w.name.SetText("bob")
		w.usePassword.SetChecked(true)
		w.password.SetText("correct horse")
		w.addPersonB.Click()
	})
	settled(t, w, "bob to be added", sharing)
	mainthread.Wait(func() {
		r := person(w, "bob")
		if r == nil || r.p.Access["Inbox"] != "upload" || !r.p.Password {
			t.Errorf("bob: %+v (status %q)", r, w.status.Text())
			return
		}
		if r.access.AccessibleName() != "Access of bob" || r.remove.AccessibleName() != "Remove bob" {
			t.Errorf("accessible names: %q, %q", r.access.AccessibleName(), r.remove.AccessibleName())
		}
		if w.name.Text() != "" || w.password.Text() != "" {
			t.Error("the form keeps the person added")
		}
		if c := w.fields["command"].Text(); w.userBox.Count() != 2 || w.userBox.CurrentText() != "bob" || !strings.Contains(c, " bob@") {
			t.Errorf("the details offer %d users and show %q, %q after bob was added", w.userBox.Count(), w.userBox.CurrentText(), c)
		}
		if s := w.status.Text(); s != "Added bob: the connection details are theirs now, to copy and send." {
			t.Errorf("status after Add person: %q", s)
		}
		w.toggle(r.p) // nobody is connected: no question
	})
	settled(t, w, "bob to be disabled", sharing)
	mainthread.Wait(func() {
		if got := w.userBox.CurrentText() + w.fields["command"].Text(); !strings.HasPrefix(got, "partner") || !strings.Contains(got, " partner@") {
			t.Errorf("the details show %q after bob was disabled", got)
		}
		if r := person(w, "bob"); r == nil || r.p.Status != "disabled" || r.toggle.Text() != "Enable" || w.status.Text() != "bob may no longer log in." {
			t.Errorf("bob after Disable: %+v, status %q", r, w.status.Text())
		}
		var asked []string
		w.confirm = func(question, text string) bool { asked = append(asked, question+" "+text); return len(asked) > 1 }
		w.removePerson(person(w, "bob").p)
		if w.busy {
			t.Error("bob goes after No")
		}
		w.removePerson(person(w, "bob").p)
		if len(asked) != 2 || asked[0] != "Remove bob? bob may no longer log in. To let them in again, add them again." {
			t.Errorf("asked %q", asked)
		}
	})
	settled(t, w, "bob to be removed", sharing)

	mainthread.Wait(func() {
		if person(w, "bob") != nil {
			t.Error("bob is still listed")
		}
		w.onConflict.SetCurrentIndex(1)
		w.setOnConflict(1)
	})
	settled(t, w, "on_conflict", sharing)
	if got := on(func() string { return w.cur.Settings.OnConflict }); got != "reject" {
		t.Errorf("on_conflict = %q", got)
	}

	// What ends a connection asks first, and does nothing after No.
	connect(t, w, "partner", key)
	asked := ""
	mainthread.Wait(func() {
		w.confirm = func(question, _ string) bool { asked = question; return false }
		w.toggle(person(w, "partner").p)
		if asked != "Disable partner?" || w.busy {
			t.Errorf("Disable with partner connected asked %q", asked)
		}
		w.confirm = func(question, text string) bool { asked = question + " " + text; return false }
		w.removePerson(person(w, "partner").p)
		if asked != "Remove partner? partner may no longer log in. partner is connected. Their connection ends at once, and a transfer under way is cut off. To let them in again, add them again." || w.busy {
			t.Errorf("Remove with partner connected asked %q", asked)
		}
		w.confirm = func(string, string) bool { return true }
		w.toggle(person(w, "partner").p)
	})
	settled(t, w, "partner to be disabled", sharing)
	if s := status(w); s != "partner may no longer log in. Their connection ended." {
		t.Errorf("status after Disable: %q", s)
	}
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })
	if on(w.waiting.IsVisible) {
		t.Errorf("waiting for %q", on(w.waiting.Text))
	}
}

// A person who loses access keeps it on the connection they have: the
// window says so and offers Restart now, which waits for them and does not
// when it is pressed again. A wider access needs no restart.
func TestKeptAccess(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	end := connect(t, w, "partner", key)
	access := func(perm string) {
		t.Helper()
		mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": perm}) })
		settled(t, w, "partner's access", sharing)
	}
	access("full")
	if s := status(w); s != "Changed what partner may do. partner may do more in Inbox once they connect again." || on(w.restartNow.IsVisible) {
		t.Errorf("status after more access: %q, Restart now visible %v", s, on(w.restartNow.IsVisible))
	}
	access("read") // less than "upload", with which they connected
	const keeps = "partner keeps the access they had until they disconnect. Restart now ends their connections."
	if got := on(w.waiting.Text); got != keeps || !on(w.waiting.IsVisible) || !on(w.restartNow.IsVisible) {
		t.Errorf("after less access: %q, Restart now visible %v", got, on(w.restartNow.IsVisible))
	}
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 && !w.waiting.IsVisible() && !w.restartNow.IsVisible() })
	if s := on(func() state { return w.state }); s != sharing {
		t.Errorf("state %d with nothing left to apply", s)
	}

	access("upload")
	connect(t, w, "partner", key)
	access("read")
	before := on(func() supervisor.Details { return w.shown })
	var asked []string
	mainthread.Wait(func() {
		w.confirm = func(question, _ string) bool { asked = append(asked, question); return len(asked) > 1 }
		w.restartNow.Click()
		if w.state != sharing {
			t.Error("restarting after No")
		}
		w.restartNow.Click()
	})
	waitFor(t, "the restart to wait", func() bool { return w.state == restarting && w.restartNow.IsVisible() })
	if s := status(w); s != "Restarting: waiting up to 30 s for partner to disconnect. Restart now ends their connections." {
		t.Errorf("status while restarting: %q", s)
	}
	mainthread.Wait(func() { w.restartNow.Click() }) // no further question
	settled(t, w, "the restart", sharing)
	after := on(func() supervisor.Details { return w.shown })
	if s := status(w); s != "The server started again with the changes." || len(asked) != 2 || after.PID == before.PID || after.Port != before.Port {
		t.Errorf("status after the restart: %q, asked %q, pid %d and %d", s, asked, before.PID, after.PID)
	}
	if on(w.restartNow.IsVisible) || on(func() string { return w.fields["command"].Text() }) == "" {
		t.Error("Restart now is still offered, or the details are empty")
	}
	if out, err := sftp(t, w, "partner", key, "put "+key+" /x\n"); err == nil {
		t.Errorf("partner may still upload after the restart: %s", out)
	}
}

// What needs a restart waits until nobody is connected, then happens by
// itself, once.
func TestRestartOnceGone(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	end := connect(t, w, "partner", key)
	pid := on(func() int { return w.shown.PID })
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "host_key_auto_generate = true", "host_key_auto_generate = false", 1)
	})
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "full"}) })
	settled(t, w, "partner's access", sharing)
	mainthread.Wait(func() {
		want := "The server has to start again to use the new server.host_key_auto_generate. It does so by itself once nobody is connected. " +
			"partner is connected now: Restart now gives their transfers up to 30 s."
		if w.waiting.Text() != want || !w.restartNow.IsVisible() || w.shown.PID != pid {
			t.Errorf("waiting: %q, Restart now visible %v", w.waiting.Text(), w.restartNow.IsVisible())
		}
		w.dialogs++ // a question is open
	})
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })
	mainthread.Wait(func() {
		w.tick()
		if w.state != sharing {
			t.Error("restarted under an open question")
		}
		w.dialogs--
	})
	waitFor(t, "the restart", func() bool { return w.state == sharing && w.shown.PID != pid })
	mainthread.Wait(func() {
		if w.waiting.IsVisible() || w.restartNow.IsVisible() || w.status.Text() != "The server started again with the changes." {
			t.Errorf("after the restart: %q, status %q", w.waiting.Text(), w.status.Text())
		}
	})
}

// A new person gets only the folders chosen for them when there are
// several, and nobody is added when the question is cancelled.
func TestNewPersonAccess(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	docs := inbox + ".docs"
	mkdirs(t, docs)
	_, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	var asked []string
	answer := func(access map[string]string, ok bool) {
		w.askAccess = func(name string, folders []supervisor.Folder, now map[string]string, isNew bool) (map[string]string, bool) {
			if len(folders) != 2 || now != nil || !isNew {
				t.Errorf("asked for %v, access %v, new %v", folders, now, isNew)
			}
			asked = append(asked, name)
			return access, ok
		}
	}
	fill := func(name string) {
		w.name.SetText(name)
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
	}
	add(t, w, inbox, docs)
	mainthread.Wait(func() {
		w.port.SetValue(port)
		fill("amy")
		answer(nil, false)
		w.start.Click()
		if s := w.status.Text(); s != "Nothing was changed." || w.state != idle || w.name.Text() != "amy" || w.cur.Configured {
			t.Errorf("after Cancel: status %q, state %d, name %q", s, w.state, w.name.Text())
		}
		answer(map[string]string{"Inbox": "upload"}, true)
		w.start.Click()
	})
	started(t, w)
	mainthread.Wait(func() {
		if got := person(w, "amy"); got == nil || !maps.Equal(got.p.Access, map[string]string{"Inbox": "upload"}) {
			t.Errorf("amy: %+v", got)
		}
		fill("ben")
		answer(nil, false)
		w.addPersonB.Click()
		if s := w.status.Text(); s != "Nothing was changed." || w.busy || w.name.Text() != "ben" {
			t.Errorf("Add person after Cancel: status %q, name %q", s, w.name.Text())
		}
		answer(map[string]string{"Inbox.docs": "read"}, true)
		w.addPersonB.Click()
	})
	settled(t, w, "ben to be added", sharing)
	mainthread.Wait(func() {
		if got := person(w, "ben"); got == nil || !maps.Equal(got.p.Access, map[string]string{"Inbox.docs": "read"}) {
			t.Errorf("ben: %+v (status %q)", got, w.status.Text())
		}
	})
	if !slices.Equal(asked, []string{"amy", "amy", "ben", "ben"}) {
		t.Errorf("asked about %q", asked)
	}
}

// The dialog that asks what a person may do: a new person starts with no
// folder and needs one, an access set by hand stays unless it is changed.
func TestAccessForm(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	folders := []supervisor.Folder{{Name: "Docs", ReadOnly: true}, {Name: "In"}}
	mainthread.Wait(func() {
		f := w.newAccessForm("amy", folders, nil, true)
		defer f.dlg.DeleteLater()
		if len(f.combos) != 2 || f.combos[0].CurrentText() != "No access" || f.combos[1].CurrentText() != "No access" || f.ok.IsEnabled() {
			t.Errorf("a new person starts with %q and %q, OK enabled %v", f.combos[0].CurrentText(), f.combos[1].CurrentText(), f.ok.IsEnabled())
		}
		if f.combos[0].AccessibleName() != "Docs (read only)" {
			t.Errorf("accessible name %q", f.combos[0].AccessibleName())
		}
		f.combos[1].SetCurrentIndex(2)
		if got := f.choice(); !f.ok.IsEnabled() || !maps.Equal(got, map[string]string{"In": "upload"}) {
			t.Errorf("chose %v, OK enabled %v", got, f.ok.IsEnabled())
		}
		f.combos[1].SetCurrentIndex(0)
		if f.ok.IsEnabled() {
			t.Error("a new person may be added without a folder")
		}

		f = w.newAccessForm("bob", folders, map[string]string{"In": "list,read", "Docs": "read"}, false)
		defer f.dlg.DeleteLater()
		if got := f.choice(); f.combos[1].CurrentText() != "As set by hand: list,read" || !maps.Equal(got, map[string]string{"In": "list,read", "Docs": "read"}) {
			t.Errorf("bob has %v, shown as %q", got, f.combos[1].CurrentText())
		}
		f.combos[0].SetCurrentIndex(0)
		f.combos[1].SetCurrentIndex(0)
		if got := f.choice(); len(got) != 0 || !f.ok.IsEnabled() {
			t.Errorf("bob with no folder: %v, OK enabled %v", got, f.ok.IsEnabled())
		}
	})
}

// A new password says beforehand that it ends the connection of someone
// connected, and a cancelled one that the old one stays.
func TestNewPassword(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	amy := supervisor.Person{Name: "amy", Password: true}
	mainthread.Wait(func() {
		for _, tc := range []struct {
			what   string
			who    []string
			p      supervisor.Person
			warned bool
		}{
			{"not connected", []string{"bob"}, amy, false},
			{"connected", []string{"bob", "amy"}, amy, true},
			{"connected, with a key", []string{"amy"}, supervisor.Person{Name: "amy", Keys: 1}, false},
		} {
			w.who = tc.who
			f := w.newPasswordForm(tc.p)
			if says := strings.Contains(f.intro.Text(), "OK ends their connection"); f.warned != tc.warned || says != tc.warned {
				t.Errorf("%s: warned %v, %q", tc.what, f.warned, f.intro.Text())
			}
			f.dlg.DeleteLater()
		}

		// disconnect_removed_users = false, by hand: nobody is cut off, and
		// nothing says so.
		w.cur.ByHand = []string{"reload.disconnect_removed_users"}
		w.confirm = func(question, text string) bool {
			if question != "Remove amy?" || text != "amy may no longer log in. To let them in again, add them again." {
				t.Errorf("asked %q %q", question, text)
			}
			return false
		}
		f := w.newPasswordForm(amy)
		if f.warned || !w.mayCut("amy", "Disable amy?", "") {
			t.Error("warned of a connection that does not end")
		}
		f.dlg.DeleteLater()
		w.removePerson(amy)
		w.cur.ByHand = nil

		// Someone who connected while the dialog was open: it asks.
		var asked []string
		w.confirm = func(question, _ string) bool { asked = append(asked, question); return false }
		w.applyPassword(amy, "correct horse", false)
		if s := w.status.Text(); !slices.Equal(asked, []string{"Change the password of amy?"}) || w.busy || s != "Nothing was changed: amy signs in with the old password." {
			t.Errorf("asked %q, status %q", asked, s)
		}
		w.oldPassword(supervisor.Person{Name: "bob", Keys: 1})
		if s := w.status.Text(); s != "Nothing was changed: bob has no password." {
			t.Errorf("status %q", s)
		}
		w.who = nil
	})
}

// The dialog with a generated password stays open when it is copied.
func TestGenerated(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		p := supervisor.GeneratePassword()
		g := w.newGenerated("amy", p)
		defer g.dlg.DeleteLater()
		g.dlg.Show()
		if g.field.Text() != p || !g.field.IsReadOnly() || g.field.AccessibleName() == "" {
			t.Errorf("the dialog shows %q for %q", g.field.Text(), p)
		}
		g.copy.Click()
		if !g.dlg.IsVisible() || qt.QGuiApplication_Clipboard().Text() != p || !strings.HasPrefix(g.note.Text(), "Copied. Paste it into a message to amy of its own, not into the one with the connection details, before you copy anything else") {
			t.Errorf("after Copy password: visible %v, copied %q, %q", g.dlg.IsVisible(), qt.QGuiApplication_Clipboard().Text(), g.note.Text())
		}
		qt.QCoreApplication_ProcessEvents() // the dialog grows with the note
		if need := g.note.HeightForWidth(g.note.Width()); g.note.Height() < need {
			t.Errorf("the note has %d of the %d pixels it needs", g.note.Height(), need)
		}
		g.dlg.Hide()
	})
}

// With nobody who may sign in, the details show no user and no command to
// copy, and a person added is shown at once.
func TestNobodyInDetails(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	share(t, w, inbox)
	_, pub := gosftpdtest.KeyPair(t)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		w.removePerson(person(w, "partner").p)
	})
	settled(t, w, "partner to be removed", sharing)
	mainthread.Wait(func() {
		if w.userBox.Count() != 0 || w.userBox.IsEnabled() || w.copyAll.IsEnabled() || w.user != "" || w.fields["command"].Text() != "" {
			t.Errorf("the details offer %d users, command %q", w.userBox.Count(), w.fields["command"].Text())
		}
		w.name.SetText("bob")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.addPersonB.Click()
	})
	settled(t, w, "bob to be added", sharing)
	mainthread.Wait(func() {
		if w.userBox.CurrentText() != "bob" || !w.userBox.IsEnabled() || !w.copyAll.IsEnabled() || !strings.Contains(w.fields["command"].Text(), " bob@") {
			t.Errorf("the details show %q and %q", w.userBox.CurrentText(), w.fields["command"].Text())
		}
	})
}

func TestDetailsText(t *testing.T) {
	d := supervisor.Details{Host: "den", Port: 2022, HostKeyFingerprint: "SHA256:abc", KnownHosts: "[den]:2022 ssh-ed25519 AAAA", Addresses: []string{"192.0.2.2", "2001:db8::2"}}
	want := `Connect with an SFTP program, such as FileZilla, WinSCP or sftp:

Host: den
If that host is not found, try instead: 192.0.2.2, then 2001:db8::2
Port: 2022
User: amy
Sign in with: your password or your key
Host key fingerprint, to check that you reached the right computer: SHA256:abc

In a terminal: sftp -P 2022 amy@den
The host key for ~/.ssh/known_hosts, one line: [den]:2022 ssh-ed25519 AAAA
`
	if got := detailsText(d, supervisor.Person{Name: "amy", Password: true, Keys: 1}); got != want {
		t.Errorf("detailsText:\n%s\nwant:\n%s", got, want)
	}
	d.Addresses = []string{"den"}
	if got := detailsText(d, supervisor.Person{Name: "amy", Keys: 1}); strings.Contains(got, "try instead") || !strings.Contains(got, "Sign in with: your key\n") {
		t.Errorf("detailsText with one address and a key:\n%s", got)
	}
}

func TestPersonText(t *testing.T) {
	for _, tc := range []struct {
		p    supervisor.Person
		want string
	}{
		{supervisor.Person{Name: "amy", Password: true, Keys: 2, Access: map[string]string{"In": "readwrite", "Docs": "read"}}, "amy (password or public key). Docs: read, In: read and write"},
		{supervisor.Person{Name: "bob", Status: "disabled"}, "bob (no way to sign in). No folder. Disabled"},
	} {
		if got := personText(tc.p); got != tc.want {
			t.Errorf("personText = %q, want %q", got, tc.want)
		}
	}
}

// A person whose access was given an end by hand, and has passed it: they
// are not let in when they are enabled again, which the window says.
func TestExpired(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	_, a := shared(t, inbox)
	file := filepath.Join(a.G.Layout.UsersDir(), "partner.toml")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(data, "expires = 2020-01-01T00:00:00Z\ndisabled = true\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	w := open(t, a, Options{})
	mainthread.Wait(func() { person(w, "partner").toggle.Click() })
	settled(t, w, "partner to be enabled", idle)
	if got := on(func() string { return w.status.Text() + " | " + personText(person(w, "partner").p) }); got != "partner is no longer disabled, but their access has expired: they may not log in. | "+
		"partner (public key). Inbox: upload. Expired: they may no longer log in" {
		t.Error(got)
	}
	soon := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if expired(supervisor.Person{Expires: &soon}, time.Now()) || expired(supervisor.Person{}, time.Now()) {
		t.Error("expired before the end, or without one")
	}
}

// Who may only upload cannot replace files, and an upload over a file that
// breaks off costs the old one: the window says so when that is chosen, the
// first for those it is true of.
func TestReplaceNamesUploaders(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	const replace = "Uploads to an existing file: replace the old file. " +
		"If such an upload breaks off, the old file is gone and only a part of the new one is there. To be safe from that, choose to keep the old one as a version."
	mainthread.Wait(func() {
		w.setOnConflict(2)
		if s := w.status.Text(); !strings.HasPrefix(s, replace+" A person who may only upload, as a new one does, cannot replace files") {
			t.Errorf("status before the first share: %q", s)
		}
		w.setOnConflict(3)
		if s := w.status.Text(); s != "Uploads to an existing file: replace it and keep the old one as a version." {
			t.Errorf("status of another choice before the first share: %q", s)
		}
	})
	share(t, w, inbox)
	stop(t, w)
	mainthread.Wait(func() { w.setOnConflict(2) })
	settled(t, w, "on_conflict", idle)
	const refused = " partner may only upload, so cannot replace files: such an upload is refused. To let them, press Access… next to the name and choose Read and write."
	if s := status(w); s != replace+refused {
		t.Errorf("status: %q", s)
	}
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "readwrite"}) })
	settled(t, w, "partner's access", idle)
	if s := status(w); s != "Changed what partner may do." {
		t.Errorf("status with read and write: %q", s)
	}
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "upload"}) })
	settled(t, w, "partner's access", idle)
	if s := status(w); s != "Changed what partner may do."+refused {
		t.Errorf("status with upload again: %q", s)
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

func TestNameHint(t *testing.T) {
	rule := "A name has " + supervisor.NameRule + "."
	for name, want := range map[string]string{
		"": rule, "amy": rule,
		"Amy": "This name cannot be used. " + rule + " Try amy.",
		"Ян":  "This name cannot be used. " + rule + " Try yan.",
		"小林":  "This name cannot be used. " + rule,
	} {
		if got := nameHint(name); got != want {
			t.Errorf("nameHint(%q) = %q, want %q", name, got, want)
		}
	}
}
