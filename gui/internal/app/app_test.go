// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

var testBin string

func TestMain(m *testing.M) {
	code := func() int {
		bin, clean, err := gosftpdtest.Build(filepath.Join("..", "..", ".."))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer clean()
		testBin = bin
		return m.Run()
	}()
	os.Exit(code)
}

// newApp returns an App on a new state directory, and two folders.
func newApp(t *testing.T) (a *App, inbox, docs string) {
	t.Helper()
	gosftpdtest.SkipRoot(t)
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	inbox, docs = filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	for _, d := range []string{inbox, docs} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &App{G: supervisor.Gosftpd{Bin: testBin, Layout: supervisor.Layout{Dir: filepath.Join(dir, "state")}}}, inbox, docs
}

// reachable is a name of the server to connect to.
func reachable(t *testing.T, d supervisor.Details) string {
	t.Helper()
	return gosftpdtest.Reachable(t, d.Host, d.Addresses)
}

// load reads the configuration, as the window does before each change.
func load(t *testing.T, a *App) Current {
	t.Helper()
	cur, err := a.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

// share writes a first configuration with folders, a free port and p, who
// may upload to the folders that are not read-only.
func share(t *testing.T, a *App, p NewPerson, folders ...supervisor.Folder) {
	t.Helper()
	p.Access = FullAccess(folders)
	if _, err := a.Apply(t.Context(), Current{}, Form{Folders: folders, Port: gosftpdtest.FreePort(t), Person: p}); err != nil {
		t.Fatal(err)
	}
}

// start starts sharing, and stops at the end of the test.
func start(t *testing.T, a *App) supervisor.Details {
	t.Helper()
	d, err := a.Start(t.Context(), nil)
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
	return d
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFormCheck(t *testing.T) {
	folders := []supervisor.Folder{{Name: "Inbox", Path: "/srv/inbox"}}
	nobody := Current{}
	someone := Current{Configured: true, People: []supervisor.Person{{Name: "alice"}}}
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB5c4KVv9tJouc2wDHtXSkI5C/pTUjQ0U5HIEIX2y/Sk"
	for _, tc := range []struct {
		name  string
		form  Form
		cur   Current
		field Field
		want  string // "" for none
	}{
		{"no folder", Form{Port: 2022, Person: NewPerson{Name: "a", Password: "pw"}}, nobody, FieldFolders, "choose a folder"},
		{"folders of the configuration", Form{Port: 2022}, someone, 0, ""},
		{"port 0", Form{Folders: folders, Person: NewPerson{Name: "a", Password: "pw"}}, nobody, FieldPort, "port"},
		{"port too big", Form{Folders: folders, Port: 70000, Person: NewPerson{Name: "a", Password: "pw"}}, nobody, FieldPort, "port"},
		{"nobody at all", Form{Folders: folders, Port: 2022}, nobody, FieldName, "add a person"},
		{"nobody new, someone before", Form{Folders: folders, Port: 2022}, someone, 0, ""},
		{"no name", Form{Folders: folders, Port: 2022, Person: NewPerson{Password: "pw"}}, someone, FieldName, "give the person a name"},
		{"a bad name", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "Ben Miller", Password: "pw"}}, nobody, FieldName, "for example ben.miller"},
		{"a name twice", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "alice", Password: "pw"}}, someone, FieldName, "a person named alice already"},
		{"no secret", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob"}}, someone, FieldPassword, "give bob a password or their public key"},
		{"both", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob", Password: "pw", Key: key}}, nobody, FieldPassword, "not both"},
		{"line break", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob", Password: "a\nb"}}, nobody, FieldPassword, "line break"},
		{"password", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob", Password: "pw"}}, nobody, 0, ""},
		{"key", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob", Key: key}}, nobody, 0, ""},
		{"private key", Form{Folders: folders, Port: 2022, Person: NewPerson{Name: "bob", Key: "-----BEGIN OPENSSH PRIVATE KEY----- b3Bl"}}, nobody, FieldKey, "private key"},
		{"on_conflict", Form{Folders: folders, Port: 2022, OnConflict: "keep", Person: NewPerson{Name: "bob", Key: key}}, nobody, FieldOnConflict, "on_conflict"},
		{"version", Form{Folders: folders, Port: 2022, OnConflict: "version", Person: NewPerson{Name: "bob", Key: key}}, nobody, 0, ""},
	} {
		err := tc.form.Check(tc.cur)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: Check = %v", tc.name, err)
			}
			continue
		}
		if fe, ok := errors.AsType[*FieldError](err); !ok || fe.Field != tc.field || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Check = %v, want field %d and %q", tc.name, err, tc.field, tc.want)
		}
	}
}

func TestWithPort(t *testing.T) {
	for _, tc := range []struct {
		listen    []string
		old, port int
		want      []string
	}{
		{nil, 2022, 2200, []string{":2200"}},
		{[]string{":2022"}, 2022, 2200, []string{":2200"}},
		{[]string{"127.0.0.1:2022", "[::1]:2022", ":8022"}, 2022, 2200, []string{"127.0.0.1:2200", "[::1]:2200", ":8022"}},
		{[]string{":2022"}, 2022, 2022, []string{":2022"}},
	} {
		if got := withPort(tc.listen, tc.old, tc.port); !slices.Equal(got, tc.want) {
			t.Errorf("withPort(%q, %d, %d) = %q, want %q", tc.listen, tc.old, tc.port, got, tc.want)
		}
	}
}

func TestShare(t *testing.T) {
	a, inbox, docs := newApp(t)
	ctx := t.Context()
	cur, err := a.Load(ctx)
	if err != nil || cur.Configured {
		t.Fatalf("Load before a share = %+v, %v", cur, err)
	}
	if a.Done() != nil || a.Sharing() {
		t.Error("sharing before Start")
	}

	// The first share: a folder to upload to, a read-only one, and a
	// person with a key.
	key, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	folders := []supervisor.Folder{{Name: "Inbox", Path: inbox}, {Name: "Docs", Path: docs, ReadOnly: true}}
	if _, err := a.Apply(ctx, cur, Form{Folders: folders, Port: port, Person: NewPerson{Name: "partner", Key: pub, Access: FullAccess(folders)}}); err != nil {
		t.Fatal(err)
	}
	cur = load(t, a)
	if !cur.Configured || cur.Port() != port || len(cur.People) != 1 || cur.Settings.PasswordLogins {
		t.Fatalf("Load after the first share = %+v", cur)
	}
	if p := cur.People[0]; p.Name != "partner" || p.Keys != 1 || p.Access["Inbox"] != "upload" || p.Access["Docs"] != "read" {
		t.Errorf("partner = %+v", p)
	}
	if want := []supervisor.Folder{folders[1], folders[0]}; !slices.Equal(cur.Settings.Folders, want) { // sorted by name
		t.Errorf("folders = %+v, want %+v", cur.Settings.Folders, want)
	}

	d := start(t, a)
	if d.Port != port || !strings.HasPrefix(d.HostKeyFingerprint, "SHA256:") {
		t.Fatalf("details = %+v", d)
	}
	if _, err := a.Start(ctx, nil); !errors.Is(err, ErrSharing) {
		t.Errorf("a second Start = %v, want ErrSharing", err)
	}
	waitFor(t, "server.start", func() bool { _, err := a.Poll(); return err == nil && a.Landlock() != "" })

	// The person uploads to Inbox and reads Docs.
	file := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(file, []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	gosftpdtest.SFTP(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key, "put "+file+" /Inbox/report.pdf\nls /Docs\n")
	if data, err := os.ReadFile(filepath.Join(inbox, "report.pdf")); err != nil || string(data) != "report" {
		t.Errorf("uploaded file: %q, %v", data, err)
	}

	// Stop, and Exited says it stopped as asked.
	a.Stop()
	<-a.Done()
	if err := a.Exited(); err != nil {
		t.Errorf("Exited after Stop = %v", err)
	}
	if a.Sharing() {
		t.Error("sharing after Exited")
	}

	// A later share changes only what changed: another port, and a person
	// with a password. The folders of the form are for a first share only.
	port2 := gosftpdtest.FreePort(t)
	if _, err := a.Apply(ctx, cur, Form{Folders: folders[:1], Port: port2, Person: NewPerson{Name: "bob", Password: "correct horse", Access: map[string]string{"Inbox": "upload"}}}); err != nil {
		t.Fatal(err)
	}
	cur = load(t, a)
	if cur.Port() != port2 || len(cur.Settings.Folders) != 2 || !cur.Settings.PasswordLogins || len(cur.People) != 2 {
		t.Fatalf("Load after the second share = %+v", cur)
	}
	if bob := people(t, a)["bob"]; len(bob.Access) != 1 || bob.Access["Inbox"] != "upload" {
		t.Errorf("bob: access %v", bob.Access)
	}
	// Nothing new: nothing is written, also not over settings by hand.
	edited := readConfig(t, a) + "\n[limits]\nmax_connections = 5\n"
	writeConfig(t, a, edited)
	cur = load(t, a)
	if _, err := a.Apply(ctx, cur, Form{Port: port2}); err != nil || readConfig(t, a) != edited {
		t.Errorf("Apply of what is there already: %v, or it changed the configuration", err)
	}
	// Another port would drop them, for which the person must agree.
	port3 := gosftpdtest.FreePort(t)
	if _, err := a.Apply(ctx, cur, Form{Port: port3}); !isChanged(err) || readConfig(t, a) != edited {
		t.Errorf("Apply over settings by hand: %v, or it changed the configuration", err)
	}
	cur.Drop = true
	if _, err := a.Apply(ctx, cur, Form{Port: port3, Person: NewPerson{Name: "carol", Password: "pw", Access: map[string]string{"Docs": "read"}}}); err != nil {
		t.Error(err)
	}
	if after := load(t, a); after.Port() != port3 || len(after.ByHand) != 0 || len(after.People) != 3 {
		t.Errorf("after a change that drops them: %+v", after)
	}
	// The port was changed by hand meanwhile: the form does not set it back.
	writeConfig(t, a, strings.Replace(readConfig(t, a), strconv.Itoa(port3), strconv.Itoa(port2), 1))
	cur = load(t, a)
	writeConfig(t, a, strings.Replace(readConfig(t, a), strconv.Itoa(port2), strconv.Itoa(port), 1))
	if _, err := a.Apply(ctx, cur, Form{Port: port3}); !isChanged(err) || load(t, a).Port() != port {
		t.Errorf("Apply over a port changed by hand = %v, port %d", err, load(t, a).Port())
	}
}

// isChanged reports whether err refuses a change because the files are not
// as the window showed them.
func isChanged(err error) bool {
	_, ok := errors.AsType[*supervisor.ChangedError](err)
	return ok
}

func readConfig(t *testing.T, a *App) string {
	t.Helper()
	data, err := os.ReadFile(a.G.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeConfig(t *testing.T, a *App, text string) {
	t.Helper()
	if err := os.WriteFile(a.G.Layout.Config(), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStartErrors(t *testing.T) {
	a, inbox, _ := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)

	// A port another program holds.
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	held := l.Addr().(*net.TCPAddr).Port
	folder := supervisor.Folder{Name: "Inbox", Path: inbox}
	if _, err := a.Apply(ctx, Current{}, Form{Folders: []supervisor.Folder{folder}, Port: held, Person: NewPerson{Name: "partner", Key: pub, Access: map[string]string{"Inbox": "upload"}}}); err != nil {
		t.Fatal(err)
	}
	var se *supervisor.StartError
	if _, err := a.Start(ctx, nil); !errors.As(err, &se) || se.Kind != "listen" || !strings.HasSuffix(se.Address, ":"+strconv.Itoa(held)) {
		t.Errorf("Start on a held port = %v, want a listen error", err)
	}
	if a.Sharing() {
		t.Error("sharing after a failed Start")
	}

	// Another version than the GUI's.
	a.Version = "v0.0.0-not-this"
	var ve *supervisor.VersionError
	if _, err := a.Start(ctx, nil); !errors.As(err, &ve) {
		t.Errorf("Start with another version = %v, want a VersionError", err)
	}
	a.Version = ""

	// A folder that is gone.
	if err := os.Rename(inbox, inbox+".gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Start(ctx, nil); !isMissing(err, "Inbox") {
		t.Errorf("Start without the folder = %v, want a MissingError", err)
	}
}

// isMissing reports whether err is about the folders of names, which were
// not found.
func isMissing(err error, names ...string) bool {
	me, ok := errors.AsType[*MissingError](err)
	return ok && slices.Equal(me.Missing, names)
}

// A server that dies is reported with what it logged.
func TestUnexpectedExit(t *testing.T) {
	a, inbox, _ := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d, err := a.Start(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(d.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-a.Done()
	if err := a.Exited(); err == nil || !strings.Contains(err.Error(), "stopped unexpectedly") {
		t.Errorf("Exited after a kill = %v", err)
	}
}

// A GUI started after one that died waits for the server that one
// started, still draining, before it serves.
func TestWaitPrevious(t *testing.T) {
	first, inbox, _ := newApp(t)
	ctx := t.Context()
	_, pub := gosftpdtest.KeyPair(t)
	rt := t.TempDir()
	lock, err := supervisor.AcquireLock(rt)
	if err != nil {
		t.Fatal(err)
	}
	first.Lock = lock
	share(t, first, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	if _, err := first.Start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.StopNow(); <-first.Done() })
	// The first GUI "dies": its lock goes, its server runs on.
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}

	second := &App{G: first.G}
	if second.Lock, err = supervisor.AcquireLock(rt); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Lock.Release() }()
	waited := make(chan int, 1)
	started := make(chan error, 1)
	go func() {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		_, err := second.Start(sctx, func(pid int) { waited <- pid })
		started <- err
	}()
	select {
	case pid := <-waited:
		if pid == 0 {
			t.Error("waiting for pid 0")
		}
	case err := <-started:
		t.Fatalf("the second GUI started while the first one's server ran: %v", err)
	}
	first.Stop()
	if err := <-started; err != nil {
		t.Fatalf("Start after the previous server exited: %v", err)
	}
	second.StopNow()
	<-second.Done()
	if err := second.Exited(); err != nil {
		t.Error(err)
	}
}

// Stop now with someone connected is a stop that was asked for, not a
// crash, and the activity shows the upload it cut.
func TestStopNowWithSession(t *testing.T) {
	a, inbox, _ := newApp(t)
	ctx := t.Context()
	key, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d, err := a.Start(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	gosftpdtest.SlowUpload(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key, "/big.mov")
	waitFor(t, "part of the upload", func() bool {
		fi, err := os.Stat(filepath.Join(inbox, "big.mov"))
		return err == nil && fi.Size() > 0
	})
	if s, err := a.Poll(); err != nil || !slices.Equal(Names(s), []string{"partner"}) {
		t.Errorf("connected during the upload: %v, %v", s, err)
	}
	a.Stop()
	a.StopNow()
	<-a.Done()
	if err := a.Exited(); err != nil {
		t.Errorf("Exited after Stop now = %v", err)
	}
	s, err := a.Activity()
	if err != nil || len(s.Connected) != 0 {
		t.Errorf("connected after the exit: %v, %v", s.Connected, err)
	}
	if len(s.Entries) != 1 || s.Entries[0].File != "/big.mov" || s.Entries[0].What != "Upload cut off: the file may be incomplete" {
		t.Errorf("activity after Stop now cut an upload: %+v", s.Entries)
	}
}

// What was shared before is never written over unread.
func TestUnreadConfiguration(t *testing.T) {
	ctx := t.Context()
	form := func(t *testing.T, inbox string) Form {
		t.Helper()
		_, pub := gosftpdtest.KeyPair(t)
		return Form{Folders: []supervisor.Folder{{Name: "Inbox", Path: inbox}}, Port: gosftpdtest.FreePort(t), Person: NewPerson{Name: "bob", Key: pub, Access: map[string]string{"Inbox": "upload"}}}
	}

	// A configuration gosftpd cannot read.
	a, inbox, _ := newApp(t)
	if _, err := a.Apply(ctx, Current{}, form(t, inbox)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.G.Layout.Config(), []byte("no_such_key = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Load(ctx); err == nil {
		t.Fatal("Load read a configuration gosftpd refuses")
	}
	if _, err := a.Apply(ctx, Current{}, form(t, inbox)); err == nil {
		t.Error("Apply wrote over a configuration it could not read")
	}
	if data, _ := os.ReadFile(a.G.Layout.Config()); string(data) != "no_such_key = 1\n" {
		t.Errorf("the configuration was changed: %q", data)
	}

	// People without a configuration: a first share would hand their
	// grants to the new folders of the same names.
	b, inbox2, _ := newApp(t)
	if _, err := b.Apply(ctx, Current{}, form(t, inbox2)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.G.Layout.Config()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Load(ctx); err == nil || !strings.Contains(err.Error(), "holds people") {
		t.Errorf("Load with people but no configuration = %v", err)
	}
	if _, err := b.Apply(ctx, Current{}, form(t, inbox2)); err == nil {
		t.Error("Apply shared afresh over the people of users.d")
	}
}
