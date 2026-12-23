// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// people returns the people of the configuration by name.
func people(t *testing.T, a *App) map[string]supervisor.Person {
	t.Helper()
	cur, err := a.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]supervisor.Person{}
	for _, p := range cur.People {
		out[p.Name] = p
	}
	return out
}

// Changes made while sharing are read by gosftpd at once.
func TestManageWhileSharing(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	key, pub := gosftpdtest.KeyPair(t)
	if _, err := a.Apply(ctx, Current{}, Form{
		Folders: []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Docs", Path: docs, ReadOnly: true}},
		Port:    gosftpdtest.FreePort(t),
		Person:  NewPerson{Name: "partner", Key: pub},
	}); err != nil {
		t.Fatal(err)
	}
	d, err := a.Start(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if a.Sharing() {
			a.StopNow()
			<-a.Done()
			_ = a.Exited()
		}
	})
	reloaded := func(what string, c Change, err error) {
		t.Helper()
		if err != nil || !c.Reloaded || c.ReloadFailed != "" {
			t.Fatalf("%s: %+v, %v", what, c, err)
		}
	}

	// A person with a password: password logins go on.
	c, err := a.AddPerson(ctx, NewPerson{Name: "bob", Password: "correct horse"}, map[string]string{"Inbox": "upload"})
	reloaded("add bob", c, err)
	if p := people(t, a)["bob"]; !p.Password || p.Access["Inbox"] != "upload" {
		t.Errorf("bob = %+v", p)
	}
	if _, err := a.AddPerson(ctx, NewPerson{Name: "carol"}, map[string]string{"Inbox": "upload"}); err == nil {
		t.Error("a person with neither a password nor a key was added")
	}
	if _, err := a.AddPerson(ctx, NewPerson{Name: "bob", Key: pub}, map[string]string{"Inbox": "upload"}); err == nil {
		t.Error("a second bob was added")
	}

	c, err = a.SetAccess(ctx, "bob", map[string]string{"Inbox": "readwrite", "Docs": "read"})
	reloaded("bob's access", c, err)
	if p := people(t, a)["bob"]; p.Access["Inbox"] != "readwrite" || p.Access["Docs"] != "read" {
		t.Errorf("bob's access = %v", p.Access)
	}
	c, err = a.SetPassword(ctx, "partner", "another one")
	reloaded("partner's password", c, err)
	if p := people(t, a)["partner"]; !p.Password || p.Keys != 1 {
		t.Errorf("partner = %+v", p)
	}

	// Disabling a person ends their connections.
	gosftpdtest.Session(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key)
	waitFor(t, "partner to be connected", func() bool {
		s, err := a.Poll()
		return err == nil && slices.Contains(Names(s), "partner")
	})
	c, err = a.Disable(ctx, "partner")
	reloaded("disable partner", c, err)
	if c.Disconnected != 1 || people(t, a)["partner"].Status != "disabled" {
		t.Errorf("disable partner: %+v, %+v", c, people(t, a)["partner"])
	}
	c, err = a.Enable(ctx, "partner")
	reloaded("enable partner", c, err)

	c, err = a.SetOnConflict(ctx, "reject")
	reloaded("on_conflict", c, err)
	if cur, _ := a.Load(ctx); cur.Settings.OnConflict != "reject" {
		t.Errorf("on_conflict = %q", cur.Settings.OnConflict)
	}
	if _, err := a.SetOnConflict(ctx, "keep"); err == nil {
		t.Error("on_conflict \"keep\" was accepted")
	}

	// Docs goes: the people lose it.
	c, err = a.SetFolders(ctx, []supervisor.Folder{{Name: "Inbox", Path: inbox}})
	reloaded("remove Docs", c, err)
	for name, p := range people(t, a) {
		if _, ok := p.Access["Docs"]; ok {
			t.Errorf("%s still has Docs: %v", name, p.Access)
		}
	}
	if _, err := a.SetFolders(ctx, nil); err == nil {
		t.Error("the last folder was removed")
	}

	// A new folder: under Landlock it needs a restart (ADR 0011).
	photos := filepath.Join(filepath.Dir(inbox), "Photos")
	if err := os.Mkdir(photos, 0o755); err != nil {
		t.Fatal(err)
	}
	c, err = a.SetFolders(ctx, []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Photos", Path: photos}})
	if err != nil || c.ReloadFailed != "" {
		t.Fatalf("add Photos: %+v, %v", c, err)
	}
	landlock := a.Landlock()
	if strings.HasPrefix(landlock, "v") != (len(c.RestartRequired) > 0) {
		t.Errorf("landlock %q, restart required %q", landlock, c.RestartRequired)
	}

	// Removing bob, who had the only password, turns password logins
	// off, and partner's own password keeps them on.
	c, err = a.Remove(ctx, "bob")
	reloaded("remove bob", c, err)
	if cur, _ := a.Load(ctx); !cur.Settings.PasswordLogins {
		t.Error("password logins went off while partner has a password")
	}
}

// A restart serves again, and the exit of the server it replaced is not
// reported.
func TestRestart(t *testing.T) {
	a, inbox, _ := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)
	if _, err := a.Restart(ctx); !errors.Is(err, ErrNotSharing) {
		t.Errorf("Restart while not sharing = %v", err)
	}
	if _, err := a.Apply(ctx, Current{}, Form{Folders: []supervisor.Folder{{Name: "Inbox", Path: inbox}}, Port: gosftpdtest.FreePort(t), Person: NewPerson{Name: "partner", Key: pub}}); err != nil {
		t.Fatal(err)
	}
	d1, err := a.Start(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldDone := a.Done()
	d2, err := a.Restart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.StopNow(); <-a.Done(); _ = a.Exited() })
	<-oldDone
	if d2.PID == d1.PID || d2.Port != d1.Port || d2.HostKeyFingerprint != d1.HostKeyFingerprint {
		t.Errorf("before %+v, after %+v", d1, d2)
	}
	if err := a.Exited(); err != nil || !a.Sharing() {
		t.Errorf("Exited after a restart = %v, sharing %v", err, a.Sharing())
	}
}

func TestLogSince(t *testing.T) {
	a := &App{}
	for _, r := range []supervisor.LogRecord{
		{Level: "WARN", Msg: "first"},
		{Level: "INFO", Msg: "not kept"},
		{Level: "ERROR", Msg: "reload failed", Attrs: map[string]any{"err": "boom"}},
	} {
		a.log(r)
	}
	if got := a.logSince(t.Context(), 1); got != "ERROR reload failed err=boom" {
		t.Errorf("logSince(1) = %q", got)
	}
	if got := a.LogTail(); len(got) != 2 {
		t.Errorf("LogTail = %q", got)
	}
}

// A change that fails half-way is still read by gosftpd, or the window
// learns that gosftpd refused it: never a file that says one thing and a
// server that does another, unseen. One that wrote nothing needs no reload.
func TestHalfDoneChange(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)
	if _, err := a.Apply(ctx, Current{}, Form{
		Folders: []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Docs", Path: docs}},
		Port:    gosftpdtest.FreePort(t),
		Person:  NewPerson{Name: "bob", Password: "correct horse"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.StopNow(); <-a.Done(); _ = a.Exited() })

	// Bob loses Docs, then init refuses to share the folder that holds the
	// configuration.
	c, err := a.SetFolders(ctx, []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "State", Path: a.G.Layout.Dir}})
	if err == nil {
		t.Fatal("the state directory was shared")
	}
	if !c.Reloaded && c.ReloadFailed == "" || len(people(t, a)["bob"].Access) != 1 {
		t.Errorf("no reload after a half-done change: %+v, bob %+v", c, people(t, a)["bob"])
	}

	// A name that gosftpd refuses.
	c, err = a.AddPerson(ctx, NewPerson{Name: "Anna", Key: pub}, map[string]string{"Inbox": "upload"})
	if err == nil || c.Reloaded || c.ReloadFailed != "" {
		t.Errorf("a refused person: %+v, %v; want no reload", c, err)
	}
	// Never shown, never given to gosftpd.
	if _, err := a.AddPerson(ctx, NewPerson{Name: "anna", Key: "-----BEGIN OPENSSH PRIVATE KEY----- c2VjcmV0"}, map[string]string{"Inbox": "upload"}); err == nil || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Errorf("a private key: %v", err)
	}
}

// warnings returns the texts of the snapshot's warnings that hold text.
func warnings(t *testing.T, a *App, text string) []Warning {
	t.Helper()
	s, err := a.Activity()
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(s.Warnings, func(w Warning) bool { return !strings.Contains(w.Text, text) })
}

// A folder that goes away while sharing is named as missing, once, and is
// shared again when it is back.
func TestMissingFolder(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	if _, err := a.Apply(ctx, Current{}, Form{
		Folders: []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Docs", Path: docs}},
		Port:    gosftpdtest.FreePort(t),
		Person:  NewPerson{Name: "bob", Password: "correct horse"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.StopNow(); <-a.Done(); _ = a.Exited() })
	recheck := func(missing ...string) {
		t.Helper()
		if c, err := a.Recheck(ctx); err != nil || !c.Reloaded || len(c.RestartRequired) != 0 {
			t.Fatalf("Recheck = %+v, %v", c, err)
		}
		cur, err := a.Load(ctx)
		if err != nil || !slices.Equal(cur.Missing, missing) {
			t.Errorf("missing: %q, %v; want %q", cur.Missing, err, missing)
		}
	}
	recheck()
	if err := os.Rename(docs, docs+".gone"); err != nil {
		t.Fatal(err)
	}
	const text = "The folder Docs was not found"
	for range 2 { // each reload warns again
		recheck("Docs")
		waitFor(t, "the warning", func() bool { return len(warnings(t, a, text)) > 0 })
		if ws := warnings(t, a, text); len(ws) != 1 || ws[0].Times != 1 || ws[0].Time.IsZero() {
			t.Errorf("warnings: %+v", ws)
		}
	}
	if _, err := a.SetOnConflict(ctx, "reject"); err == nil || !strings.Contains(err.Error(), docs) {
		t.Errorf("a change with a folder missing: %v", err)
	}
	// Bob goes, though password logins cannot be turned off now.
	if c, err := a.Remove(ctx, "bob"); err != nil || !c.Reloaded || !strings.Contains(c.Warnings, "Password logins stay on") {
		t.Errorf("Remove = %+v, %v", c, err)
	}
	if err := os.Rename(docs+".gone", docs); err != nil {
		t.Fatal(err)
	}
	recheck()
	if ws := warnings(t, a, text); len(ws) != 0 {
		t.Errorf("still warned of: %+v", ws)
	}
}

func TestMissing(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Missing([]supervisor.Folder{
		{Name: "there", Path: dir}, {Name: "file", Path: file}, {Name: "gone", Path: filepath.Join(dir, "gone")}, {Name: "in a file", Path: filepath.Join(file, "x")},
	}); !slices.Equal(got, []string{"file", "gone", "in a file"}) {
		t.Errorf("Missing = %q", got)
	}
}

// Each warning is shown once, where it came last; Clear activity hides
// those shown so far.
func TestWarnings(t *testing.T) {
	a := &App{G: supervisor.Gosftpd{Layout: supervisor.Layout{Dir: t.TempDir()}}}
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	record := func(msg string) {
		at = at.Add(time.Minute)
		a.log(supervisor.LogRecord{Time: at, Level: "WARN", Msg: msg})
	}
	texts := func() string {
		t.Helper()
		var b strings.Builder
		for _, w := range warnings(t, a, "") {
			fmt.Fprintf(&b, "%s %s x%d\n", w.Time.Format("15:04"), w.Text, w.Times)
		}
		return b.String()
	}
	record("one")
	record("two")
	record("one")
	if got := texts(); got != "10:02 WARN two x1\n10:03 WARN one x2\n" {
		t.Errorf("warnings:\n%s", got)
	}
	if err := a.ClearActivity(); err != nil {
		t.Fatal(err)
	}
	record("two")
	if got := texts(); got != "10:04 WARN two x1\n" {
		t.Errorf("after Clear activity:\n%s", got)
	}
}
