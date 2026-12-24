// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// people returns the people of the configuration by name.
func people(t *testing.T, a *App) map[string]supervisor.Person {
	t.Helper()
	out := map[string]supervisor.Person{}
	for _, p := range load(t, a).People {
		out[p.Name] = p
	}
	return out
}

// Changes made while sharing are read by gosftpd at once.
func TestManageWhileSharing(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	key, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs, ReadOnly: true})
	d := start(t, a)
	reloaded := func(what string, c Change, err error) {
		t.Helper()
		if err != nil || !c.Reloaded || c.ReloadFailed != "" {
			t.Fatalf("%s: %+v, %v", what, c, err)
		}
	}

	// A person with a password: password logins go on.
	upload := map[string]string{"Inbox": "upload"}
	c, err := a.AddPerson(ctx, load(t, a), NewPerson{Name: "bob", Password: "correct horse", Access: upload})
	reloaded("add bob", c, err)
	if p := people(t, a)["bob"]; !p.Password || p.Access["Inbox"] != "upload" {
		t.Errorf("bob = %+v", p)
	}
	if _, err := a.AddPerson(ctx, load(t, a), NewPerson{Name: "carol", Access: upload}); err == nil {
		t.Error("a person with neither a password nor a key was added")
	}
	if _, err := a.AddPerson(ctx, load(t, a), NewPerson{Name: "bob", Key: pub, Access: upload}); err == nil {
		t.Error("a second bob was added")
	}

	c, err = a.SetAccess(ctx, load(t, a), "bob", map[string]string{"Inbox": "readwrite", "Docs": "read"})
	reloaded("bob's access", c, err)
	if p := people(t, a)["bob"]; p.Access["Inbox"] != "readwrite" || p.Access["Docs"] != "read" {
		t.Errorf("bob's access = %v", p.Access)
	}
	c, err = a.SetPassword(ctx, load(t, a), "partner", "another one")
	reloaded("partner's password", c, err)
	if p := people(t, a)["partner"]; !p.Password || p.Keys != 1 {
		t.Errorf("partner = %+v", p)
	}

	// Disabling a person ends their connections.
	gosftpdtest.Session(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key)
	waitFor(t, "partner to be connected", func() bool {
		s, err := a.Poll()
		return err == nil && slices.Equal(Names(s), []string{"partner"}) && s[0].SessionID != ""
	})
	c, err = a.Disable(ctx, "partner")
	reloaded("disable partner", c, err)
	if c.Disconnected != 1 || people(t, a)["partner"].Status != "disabled" {
		t.Errorf("disable partner: %+v, %+v", c, people(t, a)["partner"])
	}
	c, err = a.Enable(ctx, load(t, a), "partner")
	reloaded("enable partner", c, err)

	c, err = a.SetOnConflict(ctx, load(t, a), "reject")
	reloaded("on_conflict", c, err)
	if got := load(t, a).Settings.OnConflict; got != "reject" {
		t.Errorf("on_conflict = %q", got)
	}
	if _, err := a.SetOnConflict(ctx, load(t, a), "keep"); err == nil {
		t.Error("on_conflict \"keep\" was accepted")
	}

	// Docs goes: the people lose it.
	c, err = a.SetFolders(ctx, load(t, a), []supervisor.Folder{{Name: "Inbox", Path: inbox}})
	reloaded("remove Docs", c, err)
	for name, p := range people(t, a) {
		if _, ok := p.Access["Docs"]; ok {
			t.Errorf("%s still has Docs: %v", name, p.Access)
		}
	}
	if _, err := a.SetFolders(ctx, load(t, a), nil); err == nil {
		t.Error("the last folder was removed")
	}

	// A new folder: under Landlock it needs a restart (ADR 0011).
	photos := filepath.Join(filepath.Dir(inbox), "Photos")
	if err := os.Mkdir(photos, 0o755); err != nil {
		t.Fatal(err)
	}
	c, err = a.SetFolders(ctx, load(t, a), []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Photos", Path: photos}})
	if err != nil || c.ReloadFailed != "" {
		t.Fatalf("add Photos: %+v, %v", c, err)
	}
	landlock := a.Landlock()
	if strings.HasPrefix(landlock, "v") != (len(c.RestartRequired) > 0) {
		t.Errorf("landlock %q, restart required %q", landlock, c.RestartRequired)
	}

	// partner's password keeps password logins on when bob goes.
	c, err = a.Remove(ctx, "bob")
	reloaded("remove bob", c, err)
	if !load(t, a).Settings.PasswordLogins {
		t.Error("password logins went off while partner has a password")
	}
}

// A restart serves again, and the exit of the server it replaced is not
// reported.
func TestRestart(t *testing.T) {
	a, inbox, _ := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)
	if _, err := a.Restart(ctx, nil); !errors.Is(err, ErrNotSharing) {
		t.Errorf("Restart while not sharing = %v", err)
	}
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d1 := start(t, a)
	oldDone := a.Done()
	d2, err := a.Restart(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-oldDone
	if d2.PID == d1.PID || d2.Port != d1.Port || d2.HostKeyFingerprint != d1.HostKeyFingerprint {
		t.Errorf("before %+v, after %+v", d1, d2)
	}
	if err := a.Exited(); err != nil || !a.Sharing() {
		t.Errorf("Exited after a restart = %v, sharing %v", err, a.Sharing())
	}
	// What would not start again is not stopped: without a folder or its
	// host key, with a configuration that gosftpd refuses, with another
	// version's gosftpd.
	kept := func(what string, err error) {
		t.Helper()
		if _, ok := errors.AsType[*KeptError](err); !ok || !a.Sharing() {
			t.Errorf("Restart %s = %v, sharing %v; want a KeptError", what, err, a.Sharing())
		}
		select {
		case <-a.Done():
			t.Errorf("Restart %s stopped the server", what)
		default:
		}
	}
	if err := os.Rename(inbox, inbox+".gone"); err != nil {
		t.Fatal(err)
	}
	_, err = a.Restart(ctx, nil)
	kept("without the folder", err)
	if !isMissing(err, "Inbox") {
		t.Errorf("Restart without the folder = %v, want a MissingError", err)
	}
	if err := os.Rename(inbox+".gone", inbox); err != nil {
		t.Fatal(err)
	}
	good := readConfig(t, a)
	writeConfig(t, a, good+"\n[no_such_table]\n")
	_, err = a.Restart(ctx, nil)
	kept("with a broken configuration", err)
	writeConfig(t, a, strings.Replace(good, "host_key_auto_generate = true", "host_key_auto_generate = false", 1))
	if err := os.Rename(a.G.Layout.HostKey(), a.G.Layout.HostKey()+".gone"); err != nil {
		t.Fatal(err)
	}
	_, err = a.Restart(ctx, nil)
	kept("without the host key", err)
	if err := os.Rename(a.G.Layout.HostKey()+".gone", a.G.Layout.HostKey()); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, a, good)
	a.Version = "v0.0.0-not-this"
	_, err = a.Restart(ctx, nil)
	kept("with another version", err)
	a.Version = ""

	// While it stops, there is nothing to restart.
	a.Stop()
	if _, err := a.Restart(ctx, nil); !errors.Is(err, ErrNotSharing) {
		t.Errorf("Restart after Stop = %v", err)
	}
}

// Restart waits for who is connected, until now is closed: also when it was
// before the wait began. The activity shows the upload this cut. The server
// that comes after is left alone.
func TestRestartNow(t *testing.T) {
	a, inbox, _ := newApp(t)
	key, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d := start(t, a)
	for _, early := range []bool{false, true} {
		file := fmt.Sprintf("early-%v.mov", early)
		gosftpdtest.SlowUpload(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key, file)
		waitFor(t, "part of the upload", func() bool {
			_, _ = a.Poll()
			fi, err := os.Stat(filepath.Join(inbox, file))
			return err == nil && fi.Size() > 0
		})
		done, now := a.Done(), make(chan struct{})
		if early {
			close(now)
		}
		restarted := make(chan error, 1)
		go func() { _, err := a.Restart(t.Context(), now); restarted <- err }()
		if !early {
			waitFor(t, "the restart to wait", func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.stopping
			})
			select {
			case <-done:
				t.Fatal("the server did not wait for partner")
			case <-time.After(300 * time.Millisecond):
			}
			close(now)
		}
		select {
		case err := <-restarted:
			if err != nil || !a.Sharing() || a.Done() == done {
				t.Errorf("Restart = %v, sharing %v, another server %v", err, a.Sharing(), a.Done() != done)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("closing now did not end the wait")
		}
		if s, err := a.Activity(); err != nil || len(s.Entries) == 0 || s.Entries[0].File != "/"+file || s.Entries[0].What != "Upload cut off: the file may be incomplete" {
			t.Errorf("activity after the restart cut %q: %+v, %v", file, s.Entries, err)
		}
		select {
		case <-a.Done():
			t.Error("the new server was stopped too")
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Stop, while Restart still looks whether gosftpd would start again, is
// the last word.
func TestStopDuringRestart(t *testing.T) {
	a, inbox, _ := newApp(t)
	_, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	start(t, a)
	done := a.Done()

	// A gosftpd whose config validate waits for the file go.
	dir := t.TempDir()
	asked, goOn := filepath.Join(dir, "asked"), filepath.Join(dir, "go")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = 'config validate' ]; then\n\t: > '%s'\n\twhile ! [ -e '%s' ]; do sleep 0.01; done\nfi\nexec '%s' \"$@\"\n", asked, goOn, a.G.Bin)
	bin := filepath.Join(dir, "gosftpd")
	syscall.ForkLock.RLock() // else a process forked meanwhile holds it open: "text file busy"
	err := os.WriteFile(bin, []byte(script), 0o700)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	a.G.Bin = bin

	restarted := make(chan error, 1)
	go func() { _, err := a.Restart(t.Context(), nil); restarted <- err }()
	waitFor(t, "config validate", func() bool { _, err := os.Stat(asked); return err == nil })
	a.Stop()
	if err := os.WriteFile(goOn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-restarted; !errors.Is(err, ErrNotSharing) {
		t.Errorf("Restart = %v", err)
	}
	<-done
	if err := a.Exited(); err != nil || a.Sharing() {
		t.Errorf("Exited = %v, sharing %v", err, a.Sharing())
	}
}

// A change waits for the one under way.
func TestOneChangeAtATime(t *testing.T) {
	a, inbox, _ := newApp(t)
	_, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	a.changeMu.Lock()
	cur, done := load(t, a), make(chan error, 1)
	go func() { _, err := a.SetOnConflict(t.Context(), cur, "reject"); done <- err }()
	select {
	case err := <-done:
		t.Errorf("a second change did not wait: %v", err)
		done <- err
	case <-time.After(200 * time.Millisecond):
	}
	a.changeMu.Unlock()
	if err := <-done; err != nil {
		t.Error(err)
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
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs})
	start(t, a)

	// Bob loses Docs, then init refuses to share the folder that holds the
	// configuration.
	c, err := a.SetFolders(ctx, load(t, a), []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "State", Path: a.G.Layout.Dir}})
	if err == nil {
		t.Fatal("the state directory was shared")
	}
	if !c.Reloaded && c.ReloadFailed == "" || len(people(t, a)["bob"].Access) != 1 {
		t.Errorf("no reload after a half-done change: %+v, bob %+v", c, people(t, a)["bob"])
	}

	// A name that cannot be used, and one that gosftpd refuses: there was
	// no anna yet when the window was shown.
	cur, upload := load(t, a), map[string]string{"Inbox": "upload"}
	if _, err := a.AddPerson(ctx, cur, NewPerson{Name: "anna", Key: pub, Access: upload}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Anna", "anna"} {
		c, err = a.AddPerson(ctx, cur, NewPerson{Name: name, Key: pub, Access: upload})
		if err == nil || c.Reloaded || c.ReloadFailed != "" {
			t.Errorf("%s: %+v, %v; want no reload", name, c, err)
		}
	}
	// Never shown, never given to gosftpd.
	if _, err := a.AddPerson(ctx, cur, NewPerson{Name: "carol", Key: "-----BEGIN OPENSSH PRIVATE KEY----- c2VjcmV0", Access: upload}); err == nil || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Errorf("a private key: %v", err)
	}
}

// A change of what the window does not show any more is refused. The server
// reads what was changed instead, as the window does: else the window would
// show what does not apply.
func TestChangedMeanwhile(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	folders := []supervisor.Folder{{Name: "Inbox", Path: inbox}}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, folders...)
	start(t, a)
	window := load(t, a)

	edited := readConfig(t, a) + "\n[mounts.Docs]\npath = \"" + docs + "\"\n"
	writeConfig(t, a, edited)
	pics := filepath.Join(filepath.Dir(inbox), "Pics")
	if err := os.Mkdir(pics, 0o755); err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(Current) (Change, error){
		"SetFolders": func(cur Current) (Change, error) {
			return a.SetFolders(ctx, cur, append(slices.Clone(folders), supervisor.Folder{Name: "Pics", Path: pics}))
		},
		"SetOnConflict": func(cur Current) (Change, error) { return a.SetOnConflict(ctx, cur, "reject") },
		"AddPerson": func(cur Current) (Change, error) {
			return a.AddPerson(ctx, cur, NewPerson{Name: "anna", Password: "secret one", Access: map[string]string{"Inbox": "read"}})
		},
		"SetAccess": func(cur Current) (Change, error) {
			return a.SetAccess(ctx, cur, "bob", map[string]string{"Inbox": "full"})
		},
		"SetPassword": func(cur Current) (Change, error) { return a.SetPassword(ctx, cur, "bob", "secret one") },
		"Enable":      func(cur Current) (Change, error) { return a.Enable(ctx, cur, "bob") },
	} {
		if c, err := change(window); !isChanged(err) || !c.Reloaded || readConfig(t, a) != edited {
			t.Errorf("%s = %+v, %v; want a ChangedError, and what is there read", what, c, err)
		}
	}
	// A setting made by hand goes only with a change that agrees to it.
	writeConfig(t, a, edited+"\n[limits]\nmax_connections = 5\n")
	window = load(t, a)
	if _, err := a.SetOnConflict(ctx, window, "reject"); !isChanged(err) {
		t.Errorf("SetOnConflict over a setting by hand = %v", err)
	}
	window.Drop = true
	if c, err := a.SetOnConflict(ctx, window, "reject"); err != nil || !c.Reloaded {
		t.Errorf("SetOnConflict that drops it = %+v, %v", c, err)
	}
	if cur := load(t, a); len(cur.ByHand) != 0 || len(cur.Settings.Folders) != 2 || cur.Settings.OnConflict != "reject" {
		t.Errorf("after the change: %+v", cur)
	}

	// What bob may do was changed meanwhile.
	window = load(t, a)
	if _, err := a.SetAccess(ctx, window, "bob", map[string]string{"Docs": "read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetAccess(ctx, window, "bob", map[string]string{"Inbox": "full"}); !isChanged(err) {
		t.Errorf("SetAccess = %v", err)
	}
	if got := people(t, a)["bob"].Access; len(got) != 1 || got["Docs"] != "read" {
		t.Errorf("bob may use %v", got)
	}

	// One that is refused for another reason leaves the server alone.
	if c, err := a.AddPerson(ctx, load(t, a), NewPerson{Name: "bob", Password: "correct horse"}); err == nil || c.Reloaded {
		t.Errorf("AddPerson of somebody who is there = %+v, %v", c, err)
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
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs})
	start(t, a)
	recheck := func(missing ...string) {
		t.Helper()
		if c, err := a.Recheck(ctx); err != nil || !c.Reloaded || len(c.RestartRequired) != 0 {
			t.Fatalf("Recheck = %+v, %v", c, err)
		}
		if got := load(t, a).Missing; !slices.Equal(got, missing) {
			t.Errorf("missing: %q, want %q", got, missing)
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
	// Everything else can change meanwhile.
	if c, err := a.SetOnConflict(ctx, load(t, a), "reject"); err != nil || !c.Reloaded {
		t.Errorf("SetOnConflict with a folder missing: %+v, %v", c, err)
	}
	if c, err := a.Remove(ctx, "bob"); err != nil || !c.Reloaded || load(t, a).Settings.PasswordLogins {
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

func TestLook(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{}
	if got := a.Look([]supervisor.Folder{
		{Name: "there", Path: dir},
		{Name: "file", Path: file},
		{Name: "gone", Path: filepath.Join(dir, "gone")},
		{Name: "in a file", Path: filepath.Join(file, "x")},
		{Name: "made by gosftpd", Path: filepath.Join(dir, "gone"), Create: true},
		{Name: "homes", Path: filepath.Join(dir, supervisor.UserPlaceholder)},
		{Name: "gone homes", Path: filepath.Join(dir, "gone", supervisor.UserPlaceholder)},
	}); !slices.Equal(got.Missing, []string{"file", "gone", "in a file", "gone homes"}) || got.Closed != nil || got.Stale {
		t.Errorf("Look = %+v", got)
	}
	if got := a.Look(nil); got.Missing != nil || got.Closed != nil || got.Stale {
		t.Errorf("Look for nothing = %+v", got)
	}
}

// A folder that this user may not open is there, but cannot be shared.
func TestLookClosed(t *testing.T) {
	gosftpdtest.SkipRoot(t)
	dir := t.TempDir()
	mode := func(name string, m fs.FileMode) string {
		t.Helper()
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(d, "in"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, m); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
		return d
	}
	open, closed, listed, locked := mode("open", 0o700), mode("closed", 0), mode("listed", 0o400), mode("locked", 0o500)
	a := &App{}
	got := a.Look([]supervisor.Folder{
		{Name: "open", Path: open},
		{Name: "closed", Path: closed},
		{Name: "gone", Path: filepath.Join(dir, "gone")},
		{Name: "listed", Path: listed},
		{Name: "in closed", Path: filepath.Join(closed, "in")},
		{Name: "locked", Path: locked},
		{Name: "homes", Path: filepath.Join(closed, supervisor.UserPlaceholder)},
	})
	if !slices.Equal(got.Missing, []string{"closed", "gone", "listed", "in closed", "homes"}) || !slices.Equal(got.Closed, []string{"closed", "listed", "in closed", "homes"}) {
		t.Errorf("Look = %+v", got)
	}
	for path, want := range map[string]Place{
		open:                           {},
		closed:                         {Closed: true, Locked: true},
		listed:                         {Closed: true, Locked: true},
		locked:                         {Locked: true},
		filepath.Join(closed, "in"):    {Closed: true},
		filepath.Join(dir, "gone"):     {Missing: true},
		filepath.Join(open, "in", "x"): {Missing: true},
	} {
		if got := a.At(path); got != want {
			t.Errorf("At(%s) = %+v, want %+v", path, got, want)
		}
	}

	// What the system keeps from programs is for gosftpd to report.
	a = &App{looks: looks{stat: func(path string) (fs.FileInfo, error) {
		return nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.EPERM}
	}}}
	if got := a.Look([]supervisor.Folder{{Name: "protected", Path: dir}}); got.Missing != nil || got.Closed != nil || a.At(dir) != (Place{}) {
		t.Errorf("Look for a folder that the system protects = %+v, At = %+v", got, a.At(dir))
	}
	// Nobody writes to a disk that is mounted read-only.
	a = &App{looks: looks{access: func(_ string, mode uint32) error {
		if mode&2 != 0 {
			return syscall.EROFS
		}
		return nil
	}}}
	if got := a.At(open); got != (Place{Locked: true}) {
		t.Errorf("At a folder on a read-only disk = %+v", got)
	}
}

// A folder that another one took the place of is told once, whoever looked
// first, and whether gosftpd shares or not.
func TestReplaced(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	replace := func(dir string) {
		t.Helper()
		// Both at once, or the new one could get the inode of the old one.
		if err := errors.Join(os.Mkdir(dir+".new", 0o700), os.RemoveAll(dir+".old"), os.Rename(dir, dir+".old"), os.Rename(dir+".new", dir)); err != nil {
			t.Fatal(err)
		}
	}
	told := func(what string, want ...string) {
		t.Helper()
		got := a.Replaced()
		if len(got) != len(want) || !slices.Equal(got, want) && len(got) > 0 {
			t.Errorf("%s: %q were replaced, want %q", what, got, want)
		}
		a.Told(got)
	}
	load(t, a)
	told("at first")
	replace(docs)
	if found := a.Look([]supervisor.Folder{in, d}); found.Stale || len(found.Missing) > 0 {
		t.Errorf("Look while not sharing = %+v", found)
	}
	a.Look([]supervisor.Folder{in, d})
	load(t, a)
	told("while not sharing", "Docs")
	told("told already")
	replace(docs)
	a.Look([]supervisor.Folder{in, d})
	for range 2 {
		if got := a.Replaced(); !slices.Equal(got, []string{"Docs"}) {
			t.Errorf("%q were replaced, want Docs until it was told", got)
		}
		a.Look([]supervisor.Folder{in, d})
	}
	if err := os.Chmod(docs, 0); err != nil {
		t.Fatal(err)
	}
	a.Look([]supervisor.Folder{in, d})
	told("not while it is closed")
	if err := os.Chmod(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	a.Look([]supervisor.Folder{in, d})
	told("told once it can be shared", "Docs")

	replace(inbox)
	start(t, a) // which looks too
	told("at the start", "Inbox")
	if found := a.Look([]supervisor.Folder{in, d}); found.Stale {
		t.Errorf("Look after the start = %+v", found)
	}
	replace(docs)
	load(t, a)
	if found := a.Look([]supervisor.Folder{in, d}); !found.Stale {
		t.Errorf("Look while sharing the old one = %+v", found)
	}
	old, err := os.Stat(docs + ".old")
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a.Opened([]supervisor.Folder{in, d})["Docs"], old) {
		t.Error("Opened does not give the old one, which gosftpd has open")
	}
	told("while sharing", "Docs")
	if _, err := a.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if found := a.Look([]supervisor.Folder{in, d}); found.Stale {
		t.Errorf("Look after gosftpd did = %+v", found)
	}
	told("once gosftpd shares the new one")

	// Away and back is not told: a disk that is connected again may have
	// another number.
	rename := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	rename(docs, docs+".away")
	a.Look([]supervisor.Folder{in, d})
	rename(docs+".away", docs)
	a.Look([]supervisor.Folder{in, d})
	told("away and back")

	// Another one that comes later is told all the same, and one that may
	// not be opened once it may be, while gosftpd lets go of the old one.
	rename(docs, docs+".2025")
	a.Look([]supervisor.Folder{in, d})
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	a.Look([]supervisor.Folder{in, d})
	told("another one, after none", "Docs")
	if _, err := a.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	replace(docs)
	if err := os.Chmod(docs, 0); err != nil {
		t.Fatal(err)
	}
	if found := a.Look([]supervisor.Folder{in, d}); !found.Stale || !slices.Equal(found.Closed, []string{"Docs"}) {
		t.Errorf("Look at a closed one in the place of Docs = %+v", found)
	}
	told("closed")
	if err := os.Chmod(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	a.Look([]supervisor.Folder{in, d})
	told("open again", "Docs")

	// Nor is one that was removed, and is added again.
	if _, err := a.SetFolders(t.Context(), load(t, a), []supervisor.Folder{in}); err != nil {
		t.Fatal(err)
	}
	load(t, a)
	replace(docs)
	if _, err := a.SetFolders(t.Context(), load(t, a), []supervisor.Folder{in, d}); err != nil {
		t.Fatal(err)
	}
	load(t, a)
	told("removed and added again")
}

// gosftpd shares a folder that was added on after it is moved, until it
// looks again: also when it is gone at the first look.
func TestMovedAfterAdding(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in)
	start(t, a)
	for _, looks := range []int{0, 1} {
		if _, err := a.SetFolders(t.Context(), load(t, a), []supervisor.Folder{in, d}); err != nil {
			t.Fatal(err)
		}
		for range looks {
			if found := a.Look([]supervisor.Folder{in, d}); found.Stale {
				t.Errorf("Look at a new folder = %+v", found)
			}
		}
		if err := os.Rename(docs, docs+".away"); err != nil {
			t.Fatal(err)
		}
		if found := a.Look([]supervisor.Folder{in, d}); !found.Stale || !slices.Equal(found.Missing, []string{"Docs"}) {
			t.Errorf("Look once it was moved, after %d others = %+v", looks, found)
		}
		if _, err := a.Recheck(t.Context()); err != nil {
			t.Fatal(err)
		}
		if found := a.Look([]supervisor.Folder{in, d}); found.Stale {
			t.Errorf("Look once gosftpd did = %+v", found)
		}
		if err := os.Rename(docs+".away", docs); err != nil {
			t.Fatal(err)
		}
		if _, err := a.SetFolders(t.Context(), load(t, a), []supervisor.Folder{in}); err != nil {
			t.Fatal(err)
		}
		load(t, a)
	}

	// Another one takes its place at once: gosftpd has the one open that was
	// there when somebody chose it.
	cur := load(t, a)
	if p := a.At(docs); p != (Place{}) {
		t.Fatalf("At(%s) = %+v", docs, p)
	}
	if _, err := a.SetFolders(t.Context(), cur, []supervisor.Folder{in, d}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(docs, docs+".away"), os.Mkdir(docs, 0o700)); err != nil {
		t.Fatal(err)
	}
	if found := a.Look([]supervisor.Folder{in, d}); !found.Stale {
		t.Errorf("Look once another took its place = %+v", found)
	}
}

// gosftpd has a folder open that is in a directory that may not be searched
// any more, but could not open it again: it lets go of it once it looks, as
// of one that is gone.
func TestClosedAbove(t *testing.T) {
	a, inbox, docs := newApp(t)
	above := filepath.Join(filepath.Dir(docs), "above")
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: filepath.Join(above, "Docs")}
	if err := os.MkdirAll(d.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	start(t, a)
	for _, mode := range []fs.FileMode{0, 0o700} {
		if err := os.Chmod(above, mode); err != nil {
			t.Fatal(err)
		}
		if got := a.Look([]supervisor.Folder{in, d}); !got.Stale || slices.Contains(got.Closed, "Docs") != (mode == 0) || got.Reachable != nil {
			t.Errorf("Look with the directory above %v = %+v", mode, got)
		}
		if _, err := a.Recheck(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := a.Look([]supervisor.Folder{in, d}); got.Stale || slices.Contains(got.Closed, "Docs") != (mode == 0) {
			t.Errorf("Look with the directory above %v, once gosftpd did = %+v", mode, got)
		}
		waitFor(t, "what Activity says of it", func() bool {
			return len(warnings(t, a, "You have no permission to open the folder Docs. ")) > 0 == (mode == 0)
		})
	}
	if got := a.Replaced(); len(got) > 0 {
		t.Errorf("%q were replaced", got)
	}
}

// gosftpd keeps a folder open that is closed itself, and nobody can do more
// in it than this user. What people have of their own in one, it opens when
// they connect. It says which folders it does not share.
func TestClosedItself(t *testing.T) {
	a, inbox, docs := newApp(t)
	homes := filepath.Join(filepath.Dir(docs), "Homes")
	if err := os.Mkdir(homes, 0o700); err != nil {
		t.Fatal(err)
	}
	folders := []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Docs", Path: docs}, {Name: "Homes", Path: filepath.Join(homes, supervisor.UserPlaceholder)}}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, folders...)
	look := func(what string, stale bool, want Unshared) {
		t.Helper()
		if got := a.Look(folders); got.Stale != stale || !reflect.DeepEqual(got.Unshared, want) {
			t.Errorf("%s: %+v, want %+v, stale %v", what, got, want, stale)
		}
	}
	mode := func(what string, mode fs.FileMode, stale bool, want Unshared) {
		t.Helper()
		for _, dir := range []string{docs, homes} {
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
		}
		look(what, stale, want)
		if !stale {
			return
		}
		if _, err := a.Recheck(t.Context()); err != nil {
			t.Fatal(err)
		}
		look(what+", once gosftpd looked", false, want)
	}
	both := []string{"Docs", "Homes"}
	closed := Unshared{Missing: both, Closed: both, Shut: []string{"Homes"}}
	start(t, a)
	mode("closed", 0, true, closed)
	mode("not to be listed", 0o300, false, Unshared{Missing: both, Closed: both, Reachable: both})
	mode("closed again", 0, false, closed)
	mode("open again", 0o700, true, Unshared{})

	// Another one that is closed is not what gosftpd has.
	if err := errors.Join(os.Rename(docs, docs+".away"), os.Mkdir(docs, 0o300), os.Chmod(docs, 0o300)); err != nil {
		t.Fatal(err)
	}
	another := Unshared{Missing: []string{"Docs"}, Closed: []string{"Docs"}, Reachable: []string{"Docs"}}
	look("another one, not to be listed", true, another)
	if _, err := a.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	another.Reachable = nil
	look("another one, once gosftpd looked", false, another)

	// Nothing is kept by a gosftpd that has stopped.
	mode("open", 0o700, true, Unshared{})
	a.StopNow()
	<-a.Done()
	_ = a.Exited()
	mode("closed while not sharing", 0, false, Unshared{Missing: both, Closed: both})
}

// gosftpd refuses to look while its configuration cannot be read, and is
// asked again once the file is another one: until then it shares a folder on
// that is gone.
func TestGoneWhileRefused(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	start(t, a)
	stale := func(what string, want bool) {
		t.Helper()
		for range 2 {
			if got := a.Look([]supervisor.Folder{in, d}); got.Stale != want {
				t.Errorf("%s: %+v, want stale %v", what, got, want)
			}
		}
	}
	stale("at first", false)
	config := a.G.Layout.Config()
	right, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	recheck := func(reloaded bool) {
		t.Helper()
		if c, err := a.Recheck(t.Context()); err != nil || c.Reloaded != reloaded {
			t.Errorf("Recheck = %+v, %v, want reloaded %v", c, err, reloaded)
		}
	}
	for _, text := range []string{string(right) + "\nlistne = 3\n", string(right) + "\nlisten = [\n"} {
		if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(docs, docs+".away"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		stale("gone", true)
		recheck(false)
		stale("refused", false)
	}
	if err := os.WriteFile(config, right, 0o600); err != nil {
		t.Fatal(err)
	}
	stale("the file is right again", true)
	recheck(true)
	stale("once gosftpd looked", false)

	// It opened a folder that is gone again, and refuses to let go of it.
	if err := os.Rename(docs+".away", docs); err != nil {
		t.Fatal(err)
	}
	recheck(true) // as any change does,
	load(t, a)    // and the window after each
	if err := errors.Join(os.Rename(docs, docs+".away"), os.WriteFile(config, []byte("listen = ["), 0o600)); err != nil {
		t.Fatal(err)
	}
	stale("opened and gone", true)
	recheck(false)
	stale("refused again", false)
	if err := os.WriteFile(config, right, 0o600); err != nil {
		t.Fatal(err)
	}
	stale("the file is right once more", true)

	// It is started again instead: that is as good as reading the file.
	a.Stop()
	<-a.Done()
	if err := a.Exited(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(docs+".away", docs); err != nil {
		t.Fatal(err)
	}
	start(t, a)
	stale("started again", false)
}

// A change has gosftpd open a folder that was gone at the last look: when it
// is gone again at the next, gosftpd still shares it.
func TestGoneAfterBack(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	start(t, a)
	for _, dirs := range [][2]string{{docs, docs + ".away"}, {docs + ".away", docs}, {docs, docs + ".away"}} {
		if err := os.Rename(dirs[0], dirs[1]); err != nil {
			t.Fatal(err)
		}
		if dirs[1] == docs {
			if _, err := a.Recheck(t.Context()); err != nil { // as any change does,
				t.Fatal(err)
			}
			load(t, a) // and the window after each
			continue
		}
		if got := a.Look([]supervisor.Folder{in, d}); !got.Stale {
			t.Errorf("Look = %+v", got)
		}
		if _, err := a.Recheck(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// gosftpd gives its answer only after the app has stopped waiting for it:
// when it refused, it is asked again, which says what is wrong.
func TestLateRefusal(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	start(t, a)
	config := a.G.Layout.Config()
	right, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(docs, docs+".away"), os.WriteFile(config, []byte("listen = ["), 0o600)); err != nil {
		t.Fatal(err)
	}
	stale := func() bool { return a.Look([]supervisor.Folder{in, d}).Stale }
	if !stale() {
		t.Error("gosftpd is not asked to let go of a folder that is gone")
	}
	a.ReloadTimeout = time.Nanosecond
	if c, err := a.Recheck(t.Context()); err != nil || !c.NoAnswer {
		t.Fatalf("Recheck = %+v, %v", c, err)
	}
	a.ReloadTimeout = 0
	waitFor(t, "the late refusal", stale)
	if c, err := a.Recheck(t.Context()); err != nil || c.ReloadFailed != "config" {
		t.Errorf("Recheck = %+v, %v", c, err)
	}
	if stale() {
		t.Error("asked again though config.toml is as wrong as before")
	}
	if err := os.WriteFile(config, right, 0o600); err != nil {
		t.Fatal(err)
	}
	if !stale() {
		t.Error("not asked again once config.toml is right")
	}
}

// A look that a silent disk holds up says nothing older of the other
// folders than one that began later.
func TestOldLook(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	answer, seen := make(chan struct{}), make(chan struct{}, 9)
	a.looks.stat = func(dir string) (fs.FileInfo, error) {
		if dir == inbox {
			<-answer
		}
		defer func() { seen <- struct{}{} }()
		return os.Stat(dir)
	}
	old := make(chan Found)
	go func() { old <- a.Look([]supervisor.Folder{in, d}) }()
	<-seen // Docs
	if err := os.Rename(docs, docs+".away"); err != nil {
		t.Fatal(err)
	}
	// The look at Docs may not have ended yet.
	waitFor(t, "a look that finds Docs gone", func() bool { return a.At(docs).Missing })
	a.Look([]supervisor.Folder{d})
	close(answer)
	if got := <-old; !slices.Equal(got.Missing, []string{"Docs"}) {
		t.Errorf("the old look = %+v", got)
	}
}

// gosftpd says which folders it shares: one that it looked for at another
// moment than the window does is shared again, or no more, once it is asked
// for that. It is asked once: the reason may be one that no look tells.
func TestDisputed(t *testing.T) {
	a, inbox, docs := newApp(t)
	in, d := supervisor.Folder{Name: "Inbox", Path: inbox}, supervisor.Folder{Name: "Docs", Path: docs}
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, in, d)
	details := start(t, a)
	reads := func() int {
		t.Helper()
		s, err := a.Activity()
		if err != nil {
			t.Fatal(err)
		}
		return s.Reloads
	}
	look := func(what string, stale bool, unavailable ...string) {
		t.Helper()
		if got := a.Look([]supervisor.Folder{in, d}); got.Stale != stale {
			t.Errorf("%s: %+v, want stale %v", what, got, stale)
		}
		s, err := a.Activity()
		if err != nil || strings.Join(s.Unavailable, ",") != strings.Join(unavailable, ",") {
			t.Errorf("%s: %q are not shared, %v, want %q", what, s.Unavailable, err, unavailable)
		}
	}
	rename := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	// It reads its configuration without being asked by the window.
	meanwhile := func() {
		t.Helper()
		n := reads()
		if err := syscall.Kill(details.PID, syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "gosftpd to look", func() bool { return reads() > n })
	}
	recheck := func() {
		t.Helper()
		if c, err := a.Recheck(t.Context()); err != nil || !c.Reloaded {
			t.Fatalf("Recheck = %+v, %v", c, err)
		}
	}
	look("at first", false)
	for range 2 { // each time
		rename(docs, docs+".away")
		meanwhile()
		rename(docs+".away", docs)
		look("gone only as gosftpd looked", true, "Docs")
		recheck()
		look("shared again", false)
	}

	rename(docs, docs+".away")
	look("gone", true)
	recheck()
	look("no more shared", false, "Docs")
	rename(docs+".away", docs)
	meanwhile()
	rename(docs, docs+".away")
	look("there only as gosftpd looked", true)
	recheck()
	look("no more shared either", false, "Docs")

	// A look that finds it for good, though gosftpd cannot open it.
	a.looks.stat = func(path string) (fs.FileInfo, error) {
		if strings.HasPrefix(path, docs) {
			path = inbox
		}
		return os.Stat(path)
	}
	for range 2 { // for the folder that is there now, and because gosftpd says that it is not
		look("there for the window alone", true, "Docs")
		recheck()
	}
	look("asked enough", false, "Docs")
}

// onStick is a directory on another disk than the tests' own, which gives
// it another number at every look.
type onStick struct{ fs.FileInfo }

func (f onStick) Sys() any {
	st := *f.FileInfo.Sys().(*syscall.Stat_t)
	st.Dev++
	return &st
}

// A folder that is gone with its disk is not compared with the one that is
// there once the disk is back; one that is gone while its disk stays is.
func TestReplacedOnDisk(t *testing.T) {
	stick := filepath.Join(t.TempDir(), "STICK")
	docs := filepath.Join(stick, "work", "Docs")
	if err := os.MkdirAll(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := "" // it, and what is in it
	a := &App{looks: looks{stat: func(path string) (fs.FileInfo, error) {
		if gone != "" && strings.HasPrefix(path, gone) {
			return nil, &fs.PathError{Op: "stat", Path: path, Err: syscall.ENOENT}
		}
		fi, err := os.Stat(path)
		if err == nil && strings.HasPrefix(path, stick) {
			fi = onStick{fi}
		}
		return fi, err
	}}}
	a.Look([]supervisor.Folder{{Name: "Docs", Path: docs}})
	for _, tc := range []struct {
		gone string
		told []string
	}{{stick, nil}, {docs, []string{"Docs"}}, {filepath.Dir(docs), []string{"Docs"}}} {
		for _, gone = range []string{tc.gone, ""} {
			if got := a.Look([]supervisor.Folder{{Name: "Docs", Path: docs}}); (len(got.Missing) > 0) != (gone != "") {
				t.Errorf("Look with %q gone = %+v", gone, got)
			}
		}
		got := a.Replaced()
		if strings.Join(got, ",") != strings.Join(tc.told, ",") {
			t.Errorf("%s was gone: %q were replaced, want %q", tc.gone, got, tc.told)
		}
		a.Told(got)
	}
}

// A disk that does not answer counts as missing, holds up the others only
// for a moment, and is asked once.
func TestLookHangs(t *testing.T) {
	dir := t.TempDir()
	answer := make(chan struct{})
	var asked atomic.Int32
	a := &App{looks: looks{stat: func(path string) (fs.FileInfo, error) {
		if path == "/net/disk" {
			asked.Add(1)
			<-answer
			path = dir
		}
		return os.Stat(path)
	}}}
	folders := []supervisor.Folder{{Name: "Net", Path: "/net/disk"}, {Name: "Inbox", Path: dir}}
	for range 2 {
		began := time.Now()
		if got := a.Look(folders); !slices.Equal(got.Missing, []string{"Net"}) || got.Closed != nil || time.Since(began) > 2*statTimeout {
			t.Errorf("Look = %+v after %s", got, time.Since(began))
		}
	}
	if got := a.At("/net/disk"); got != (Place{Missing: true}) {
		t.Errorf("At = %+v", got)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the disk was asked %d times", n)
	}
	close(answer)
	waitFor(t, "the disk", func() bool { return len(a.Look(folders).Missing) == 0 })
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
	// Each counts, also past the lines kept.
	for range 3 * maxLogTail {
		record("two")
	}
	if ws := warnings(t, a, "two"); len(ws) != 1 || ws[0].Times != 3*maxLogTail+1 || len(a.LogTail()) != maxLogTail {
		t.Errorf("many: %+v, %d lines kept", ws, len(a.LogTail()))
	}
}

// A reload that succeeds takes away what gosftpd says of the configuration
// at each reload, and what does not hold any more goes. What happened
// stays, and so does what gosftpd said of Landlock when it started: it is
// not said again.
func TestWarningsAfterReload(t *testing.T) {
	a, inbox, _ := newApp(t)
	share(t, a, NewPerson{Name: "bob", Password: "correct horse"}, supervisor.Folder{Name: "Inbox", Path: inbox})
	start(t, a)
	warn := func(msg, detail string) {
		a.log(supervisor.LogRecord{Time: time.Now(), Level: "WARN", Msg: msg, Attrs: map[string]any{"detail": detail}})
	}
	warn("landlock", "at the start")
	warn("configuration", "a test")
	warn("accept failed, retrying", "")
	recheck := func(want ...string) {
		t.Helper()
		if c, err := a.Recheck(t.Context()); err != nil || !c.Reloaded {
			t.Fatalf("Recheck = %+v, %v", c, err)
		}
		var got []string
		for _, w := range warnings(t, a, "") {
			got = append(got, w.Text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("warnings after a reload: %q, want %q", got, want)
		}
	}
	const atStart, happened = "WARN landlock detail=at the start", "gosftpd could not accept a connection, and tries again."
	recheck(atStart, happened)
	warn("landlock", "at a reload")
	recheck(atStart, happened)

	// So does one that gosftpd makes by itself.
	info := func(msg string) { a.log(supervisor.LogRecord{Time: time.Now(), Level: "INFO", Msg: msg}) }
	texts := func() (out []string) {
		t.Helper()
		for _, w := range warnings(t, a, "") {
			out = append(out, w.Text)
		}
		return out
	}
	warn("configuration", "before")
	info(hasReloaded) // the last line of the reload before, which comes late
	const before, during = "WARN configuration detail=before", "WARN configuration detail=during"
	if got := texts(); !slices.Equal(got, []string{atStart, happened, before}) {
		t.Errorf("warnings before gosftpd reloads by itself: %q", got)
	}
	info(reloadsItself + "; and more")
	warn("configuration", "during")
	info("something else")
	if got := texts(); !slices.Equal(got, []string{atStart, happened, before, during}) {
		t.Errorf("warnings while gosftpd reloads by itself: %q", got)
	}
	info(hasReloaded)
	if got := texts(); !slices.Equal(got, []string{atStart, happened, during}) {
		t.Errorf("warnings after gosftpd reloaded by itself: %q", got)
	}
}

// Failed logins of the people of the configuration are listed, a series
// from one address as one; those of others are not.
func TestFailedLogins(t *testing.T) {
	a, inbox, _ := newApp(t)
	key, pub := gosftpdtest.KeyPair(t)
	other, _ := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d := start(t, a)
	load(t, a)
	host := reachable(t, d)
	try := func(user, key string) {
		t.Helper()
		if out, err := gosftpdtest.TrySFTP(t, host, d.Port, d.KnownHosts, user, key, "pwd\n"); err == nil {
			t.Errorf("%s could sign in: %s", user, out)
		}
	}
	entries := func() string {
		t.Helper()
		s, err := a.Activity()
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, e := range s.Entries {
			fmt.Fprintf(&b, "%s %s x%d\n", e.User, e.What, e.Times)
		}
		return b.String()
	}
	try("nobody", other)
	try("partner", other)
	try("partner", other)
	waitFor(t, "two failed logins as one", func() bool {
		return entries() == "partner Could not sign in: wrong password or key (2 times) x2\n"
	})
	if _, err := a.Disable(t.Context(), "partner"); err != nil {
		t.Fatal(err)
	}
	try("partner", key)
	waitFor(t, "the login of someone disabled", func() bool {
		return entries() == "partner Could not sign in: they are disabled x1\npartner Could not sign in: wrong password or key (2 times) x2\n"
	})
}
