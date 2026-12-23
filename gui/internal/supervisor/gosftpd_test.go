// SPDX-License-Identifier: Apache-2.0

//go:build unix

package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
)

// testBin is gosftpd built from this repository, the parent module: the
// GUI runs the gosftpd of its own release.
var testBin string

func TestMain(m *testing.M) {
	if os.Getenv("SUPERVISOR_CHILD") != "" { // TestKilledGUI's GUI: given its gosftpd
		os.Exit(m.Run())
	}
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

// newGosftpd returns a Gosftpd on a new state directory, and a folder to
// share. gosftpd refuses to run as root.
func newGosftpd(t *testing.T) (Gosftpd, string) {
	t.Helper()
	gosftpdtest.SkipRoot(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOSFTPD_LISTEN", ":1") // must not reach gosftpd (childEnv)
	dir := t.TempDir()
	share := filepath.Join(dir, "share")
	if err := os.Mkdir(share, 0o755); err != nil {
		t.Fatal(err)
	}
	return Gosftpd{Bin: testBin, Layout: Layout{Dir: filepath.Join(dir, "gosftpd-gui")}}, share
}

// testVersion is what gosftpd version --json says of testBin: "dev", or
// a pseudo-version when the build stamped this checkout's commit.
func testVersion(t *testing.T, g Gosftpd) string {
	t.Helper()
	v, err := g.Version(t.Context())
	if err != nil || v == "" {
		t.Fatalf("Version = %q, %v", v, err)
	}
	return v
}

func TestVersion(t *testing.T) {
	g, _ := newGosftpd(t)
	ctx := t.Context()
	v := testVersion(t, g)
	if err := g.CheckVersion(ctx, v); err != nil {
		t.Error(err)
	}
	var ve *VersionError
	if err := g.CheckVersion(ctx, "v9.9.9"); !errors.As(err, &ve) || ve.Found != v || !strings.Contains(err.Error(), "needs gosftpd v9.9.9") {
		t.Errorf("CheckVersion(v9.9.9) = %v", err)
	}
}

func TestAdmin(t *testing.T) {
	g, share := newGosftpd(t)
	a := Admin{G: g}
	ctx := t.Context()
	photos := filepath.Join(filepath.Dir(share), "photos")
	if err := os.Mkdir(photos, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := a.Write(ctx, Settings{Folders: []Folder{{Name: "Inbox", Path: share}, {Name: "Photos", Path: photos, ReadOnly: true}}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(g.Layout.Dir); err != nil || fi.Mode().Perm() != 0o700 || !g.Layout.Exists() {
		t.Fatalf("state directory: %v, %v", fi, err)
	}
	s, byHand, err := a.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Folders: []Folder{{Name: "Inbox", Path: share}, {Name: "Photos", Path: photos, ReadOnly: true}}, Listen: []string{":2022"}, OnConflict: "rename"}
	if !settingsEqual(s, want) || byHand != nil {
		t.Errorf("Read = %+v (by hand %q), want %+v", s, byHand, want)
	}

	// The first person with a password turns password logins on.
	if _, err := a.AddWithPassword(ctx, "alice", "a\nb", map[string]string{"Inbox": "upload"}); err == nil {
		t.Error("a password with a line break was accepted")
	}
	// A password gosftpd refuses for a person with a key leaves password
	// logins off.
	if _, err := a.AddWithKey(ctx, "keyonly", testKey(t), map[string]string{"Inbox": "upload"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPassword(ctx, "nobody-such", "secret"); err == nil {
		t.Error("a password was set for a person who does not exist")
	}
	if s, _, _ := a.Read(ctx); s.PasswordLogins {
		t.Error("password logins are on after a refused SetPassword")
	}
	if _, err := a.Remove(ctx, "keyonly"); err != nil {
		t.Fatal(err)
	}
	// So does a name that gosftpd refuses, and a folder that is not
	// shared, which it refuses once they are on.
	for name, folder := range map[string]string{"Bad Name": "Inbox", "alice": "Nope"} {
		if _, err := a.AddWithPassword(ctx, name, "secret", map[string]string{folder: "upload"}); err == nil {
			t.Errorf("gosftpd accepted %q with the folder %s", name, folder)
		}
		if s, _, _ := a.Read(ctx); s.PasswordLogins {
			t.Errorf("password logins are on after %q with the folder %s was refused", name, folder)
		}
	}
	if _, err := a.AddWithPassword(ctx, "alice", "secret one", map[string]string{"Inbox": "upload", "Photos": "read"}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := a.Read(ctx); !s.PasswordLogins {
		t.Error("password logins are off after the first password")
	}
	if _, err := a.AddWithKey(ctx, "bob", testKey(t), map[string]string{"Photos": "read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddWithKey(ctx, "carol", testKey(t), nil); !errors.Is(err, errNoAccess) {
		t.Errorf("a person without a folder: %v", err)
	}
	people := peopleByName(t, a)
	if p := people["alice"]; !p.Password || p.Keys != 0 || !maps.Equal(p.Access, map[string]string{"Inbox": "upload", "Photos": "read"}) {
		t.Errorf("alice: %+v", p)
	}
	if p := people["bob"]; p.Password || p.Keys != 1 {
		t.Errorf("bob: %+v", p)
	}
	// Only the hash is stored.
	if data, err := os.ReadFile(filepath.Join(g.Layout.UsersDir(), "alice.toml")); err != nil || strings.Contains(string(data), "secret one") || !strings.Contains(string(data), "$argon2id$") {
		t.Errorf("alice.toml: %v\n%s", err, data)
	}

	// A gosftpd error comes back as gosftpd wrote it.
	_, err = a.SetAccess(ctx, "bob", map[string]string{"Nope": "read"})
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != 2 || !strings.Contains(err.Error(), `unknown mount "Nope"`) {
		t.Errorf("SetAccess with an unknown folder: %v", err)
	}

	// Removing a folder takes it from everyone first.
	if _, err := a.SetFolders(ctx, []Folder{{Name: "Inbox", Path: share}}); err != nil {
		t.Fatal(err)
	}
	people = peopleByName(t, a)
	if !maps.Equal(people["alice"].Access, map[string]string{"Inbox": "upload"}) || len(people["bob"].Access) != 0 {
		t.Errorf("after removing Photos: alice %v, bob %v", people["alice"].Access, people["bob"].Access)
	}
	if _, err := a.SetFolders(ctx, nil); err == nil {
		t.Error("removing the last folder was accepted")
	}

	// Disabling keeps password logins on; removing the last person with a
	// password turns them off.
	if _, err := a.Disable(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := a.Read(ctx); !s.PasswordLogins {
		t.Error("password logins are off while a disabled person has a password")
	}
	if _, err := a.Enable(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPassword(ctx, "bob", "bobs pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Remove(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := a.Read(ctx); !s.PasswordLogins {
		t.Error("password logins are off while bob has a password")
	}
	if _, err := a.Remove(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := a.Read(ctx); s.PasswordLogins {
		t.Error("password logins are on with nobody who has a password")
	}

	// Change writes only what changed, whatever the order of the folders.
	before, err := os.Stat(g.Layout.Config())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Change(ctx, func(*Settings) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Change(ctx, func(s *Settings) { slices.Reverse(s.Folders) }); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(g.Layout.Config()); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("a Change that changes nothing wrote the configuration: %v", err)
	}
	if _, err := a.Change(ctx, func(s *Settings) { s.Listen = []string{"127.0.0.1:2200"} }); err != nil {
		t.Fatal(err)
	}
	if s, _, err := a.Read(ctx); err != nil || !slices.Equal(s.Listen, []string{"127.0.0.1:2200"}) {
		t.Errorf("listen after Change = %q, %v", s.Listen, err)
	}
	if _, err := a.Change(ctx, func(s *Settings) { s.Folders = nil }); err == nil {
		t.Error("Change removed the last folder")
	}
}

// seen is what a window shows of a's configuration now, with the settings
// made by hand that the person agreed to lose.
func seen(t *testing.T, a Admin, drop ...string) *Seen {
	t.Helper()
	s, _, err := a.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := a.People(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return &Seen{Settings: s, People: ps, Drop: drop}
}

// refused fails the test unless err is a *ChangedError about what.
func refused(t *testing.T, change string, err error, what string) {
	t.Helper()
	if ce, ok := errors.AsType[*ChangedError](err); !ok || !strings.Contains(ce.What, what) {
		t.Errorf("%s = %v, want a refusal that names %q", change, err, what)
	}
}

// readFile returns the content of the file at path.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Settings made by hand are named, and only a change whose person agreed
// to lose them writes the configuration without them.
func TestSettingsByHand(t *testing.T) {
	g, share := newGosftpd(t)
	a := Admin{G: g}
	ctx := t.Context()
	docs := filepath.Join(filepath.Dir(share), "docs")
	if err := os.Mkdir(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	folders := []Folder{{Name: "Inbox", Path: share}, {Name: "My docs", Path: docs}}
	if _, err := a.Write(ctx, Settings{Folders: folders}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddWithPassword(ctx, "alice", "secret one", map[string]string{"Inbox": "upload", "My docs": "read"}); err != nil {
		t.Fatal(err)
	}
	config := func() string { t.Helper(); return readFile(t, g.Layout.Config()) }
	// By hand: a limit, a mount's own on_conflict, and another file with
	// people.
	edited := strings.Replace(config(), `include = ["users.d/*.toml"]`, `include = ["users.d/*.toml", "more.toml"]`, 1)
	edited = strings.Replace(edited, "[mounts.\"My docs\"]\n", "[mounts.\"My docs\"]\non_conflict = \"reject\"\n", 1)
	edited += "\n[limits]\nmax_connections = 5\n"
	if err := os.WriteFile(filepath.Join(g.Layout.Dir, "more.toml"), []byte("[users.carol]\nauthorized_keys = [\""+testKey(t)+"\"]\naccess = { Inbox = \"read\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.Layout.Config(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"include", "limits.max_connections", `mounts."My docs".on_conflict`}
	if _, byHand, err := a.Read(ctx); err != nil || !slices.Equal(byHand, want) {
		t.Fatalf("Read = %q, %v; want %q", byHand, err, want)
	}

	// Without agreeing to all of them, nothing is written, and nobody
	// loses a folder.
	_, err := a.SetFolders(ctx, folders[:1])
	refused(t, "SetFolders", err, "include")
	told := Admin{G: g, Seen: seen(t, a, want[:1]...)}
	_, err = told.Change(ctx, func(s *Settings) { s.OnConflict = "version" })
	refused(t, "Change, told of one key", err, "limits.max_connections")
	if config() != edited || len(peopleByName(t, a)["alice"].Access) != 2 {
		t.Error("a refused change changed something")
	}
	// What does not write config.toml goes on: a person with a key, and a
	// password while password logins are on, also one that is refused.
	if _, err := told.SetPassword(ctx, "nobody-such", "secret"); err == nil || config() != edited {
		t.Errorf("a refused password: %v, or it changed config.toml", err)
	}
	if _, err := a.AddWithKey(ctx, "bob", testKey(t), map[string]string{"Inbox": "upload"}); err != nil {
		t.Error(err)
	}
	if _, err := a.SetPassword(ctx, "bob", "secret two"); err != nil {
		t.Error(err)
	}
	// Removing the last people with a password: they go, the settings stay,
	// and so do password logins, for nobody.
	if err := os.WriteFile(filepath.Join(g.Layout.Dir, "more.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	told.Seen = seen(t, a, want...)
	if _, err := told.Remove(ctx, "alice"); err != nil {
		t.Error(err)
	}
	if w, err := told.Remove(ctx, "bob"); err != nil || !strings.Contains(w, "Password logins stay on") {
		t.Errorf("Remove = %q, %v", w, err)
	}
	if config() != edited || len(peopleByName(t, a)) != 0 {
		t.Error("removing people changed config.toml, or left someone")
	}

	// Agreed to all of them: the file is as the GUI writes it.
	if _, err := told.SetFolders(ctx, folders); err != nil {
		t.Fatal(err) // nothing changed: not written
	}
	if config() != edited {
		t.Error("a change that changes nothing wrote the configuration")
	}
	if _, err := told.Change(ctx, func(s *Settings) { s.OnConflict = "version" }); err != nil {
		t.Fatal(err)
	}
	if s, byHand, err := a.Read(ctx); err != nil || byHand != nil || s.OnConflict != "version" || strings.Contains(config(), "max_connections = 5") {
		t.Errorf("after the change: %+v, by hand %q, %v\n%s", s, byHand, err, config())
	}
}

// A change never undoes what was changed in the files since the window
// read them, nor gives someone access on top of it: a folder shared by
// hand, a person's access, another key. Taking access away always works.
func TestChangedMeanwhile(t *testing.T) {
	g, share := newGosftpd(t)
	a := Admin{G: g}
	ctx := t.Context()
	docs, pics := filepath.Join(filepath.Dir(share), "docs"), filepath.Join(filepath.Dir(share), "pics")
	for _, d := range []string{docs, pics} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inbox := Folder{Name: "Inbox", Path: share}
	if _, err := a.Write(ctx, Settings{Folders: []Folder{inbox}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddWithKey(ctx, "bob", testKey(t), map[string]string{"Inbox": "upload"}); err != nil {
		t.Fatal(err)
	}
	window := Admin{G: g, Seen: seen(t, a)}

	// By hand: another folder, which bob may read.
	edited := readFile(t, g.Layout.Config()) + "\n[mounts.Docs]\npath = \"" + docs + "\"\n"
	if err := os.WriteFile(g.Layout.Config(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetAccess(ctx, "bob", map[string]string{"Inbox": "upload", "Docs": "read"}); err != nil {
		t.Fatal(err)
	}
	bobs := filepath.Join(g.Layout.UsersDir(), "bob.toml")
	bob := readFile(t, bobs)

	read := map[string]string{"Inbox": "read"}
	giveBob := map[string]func() (string, error){
		"SetAccess":   func() (string, error) { return window.SetAccess(ctx, "bob", read) },
		"SetPassword": func() (string, error) { return window.SetPassword(ctx, "bob", "secret one") },
		"Enable":      func() (string, error) { return window.Enable(ctx, "bob") },
	}
	refuse := func(what string, changes map[string]func() (string, error)) {
		t.Helper()
		for name, change := range changes {
			_, err := change()
			refused(t, name, err, what)
		}
	}
	refuse("The settings", giveBob)
	refuse("The settings", map[string]func() (string, error){
		"SetFolders": func() (string, error) {
			return window.SetFolders(ctx, []Folder{inbox, {Name: "Pics", Path: pics}})
		},
		"Change":             func() (string, error) { return window.Change(ctx, func(s *Settings) { s.Listen = []string{":2200"} }) },
		"the first password": func() (string, error) { return window.AddWithPassword(ctx, "anna", "secret one", read) },
		"AddWithKey":         func() (string, error) { return window.AddWithKey(ctx, "anna", testKey(t), read) },
	})
	// The window saw both folders, but not that bob may use Docs.
	window.Seen.Settings = seen(t, a).Settings
	refuse("What bob may do", giveBob)
	refuse("What bob may do", map[string]func() (string, error){
		"removing Docs": func() (string, error) { return window.SetFolders(ctx, []Folder{inbox}) },
	})
	if readFile(t, g.Layout.Config()) != edited || readFile(t, bobs) != bob {
		t.Error("a refused change changed something")
	}
	// The window saw what bob may do, but not until when.
	window.Seen = seen(t, a)
	if err := os.WriteFile(bobs, []byte(bob+"expires = 2099-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuse("How bob signs in", giveBob)
	if _, err := window.Disable(ctx, "bob"); err != nil || peopleByName(t, a)["bob"].Status != "disabled" {
		t.Errorf("Disable = %v", err)
	}

	window.Seen = seen(t, a)
	if _, err := window.SetFolders(ctx, []Folder{inbox}); err != nil {
		t.Error(err)
	}
	if got := peopleByName(t, a)["bob"].Access; !maps.Equal(got, map[string]string{"Inbox": "upload"}) {
		t.Errorf("bob may use %v", got)
	}
	if _, err := window.Remove(ctx, "bob"); err != nil || len(peopleByName(t, a)) != 0 { // the window shows Docs too
		t.Errorf("Remove = %v", err)
	}
	_, err := window.Enable(ctx, "bob")
	if err == nil {
		t.Error("enabled someone who is gone")
	}
}

// Everything can be changed while a folder is missing, and gosftpd starts
// once it is back. A folder of one directory per person is missing when
// the directory that holds them is.
func TestChangeMissingFolder(t *testing.T) {
	g, share := newGosftpd(t)
	a := Admin{G: g}
	ctx := t.Context()
	docs, homes := filepath.Join(filepath.Dir(share), "docs"), filepath.Join(filepath.Dir(share), "homes")
	for _, d := range []string{docs, homes} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	folders := []Folder{{Name: "Docs", Path: docs}, {Name: "Homes", Path: filepath.Join(homes, UserPlaceholder)}, {Name: "Inbox", Path: share}}
	if w, err := a.Write(ctx, Settings{Folders: folders}); err != nil || strings.Contains(w, "warning: mount") {
		t.Fatalf("%q, %v", w, err)
	}
	if _, err := a.AddWithKey(ctx, "bob", testKey(t), map[string]string{"Docs": "read", "Inbox": "upload"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Validate(ctx); err != nil {
		t.Errorf("Validate = %v", err)
	}
	if err := os.Rename(share, share+".gone"); err != nil {
		t.Fatal(err)
	}
	changed := g.Layout.Changed()
	if w, err := a.SetFolders(ctx, folders[1:]); err != nil || !strings.Contains(w, share+" does not exist") {
		t.Errorf("SetFolders = %q, %v", w, err)
	}
	if got := peopleByName(t, a)["bob"].Access; !maps.Equal(got, map[string]string{"Inbox": "upload"}) || !changed() {
		t.Errorf("bob may use %v, files changed: %v", got, changed())
	}
	if _, err := a.AddWithPassword(ctx, "anna", "secret one", map[string]string{"Homes": "full"}); err != nil {
		t.Error(err)
	}
	if err := a.Validate(ctx); err == nil || !strings.Contains(err.Error(), share+" does not exist") {
		t.Errorf("Validate with a folder missing = %v", err)
	}
	if err := os.Rename(share+".gone", share); err != nil {
		t.Fatal(err)
	}
	if err := a.Validate(ctx); err != nil {
		t.Errorf("Validate with the folder back = %v", err)
	}
	if s, byHand, err := a.Read(ctx); err != nil || byHand != nil || !slices.Equal(s.Folders, folders[1:]) {
		t.Errorf("Read = %+v, by hand %q, %v", s, byHand, err)
	}
}

// CheckName takes the names gosftpd takes. A person refused leaves the
// configuration as it was, with what was made by hand.
func TestNames(t *testing.T) {
	g, share := newGosftpd(t)
	a := Admin{G: g}
	ctx := t.Context()
	if _, err := a.Write(ctx, Settings{Folders: []Folder{{Name: "Inbox", Path: share}}}); err != nil {
		t.Fatal(err)
	}
	access := map[string]string{"Inbox": "upload"}
	for i, name := range []string{
		"anna", "7up", "a", "a_b-c.d", strings.Repeat("x", 32),
		"Anna", "ben miller", "zoë", ".x", "_x", "-x", "x@y", "x/y", "x\ny", strings.Repeat("y", 33),
	} {
		_, _, err := g.run(ctx, nil, "user", "add", "--key", testKey(t), "--write", "--config", a.config(), "--access", "Inbox=upload", "--", name)
		if own := CheckName(name); (own == nil) != (err == nil) || (i < 5) != (err == nil) {
			t.Errorf("%q: CheckName = %v, gosftpd says %v", name, own, err)
		}
	}
	edited := readFile(t, g.Layout.Config()) + "\n[limits]\nmax_connections = 5\n"
	if err := os.WriteFile(g.Layout.Config(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Seen = seen(t, a, "limits.max_connections")
	for _, name := range []string{"Anna", "anna"} { // refused, and there already
		if _, err := a.AddWithPassword(ctx, name, "secret one", access); err == nil || strings.Contains(err.Error(), "--") {
			t.Errorf("AddWithPassword(%q) = %v", name, err)
		}
	}
	if readFile(t, g.Layout.Config()) != edited {
		t.Error("a refused person changed config.toml")
	}
}

func peopleByName(t *testing.T, a Admin) map[string]Person {
	t.Helper()
	ps, err := a.People(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Person{}
	for _, p := range ps {
		out[p.Name] = p
	}
	return out
}

// testKey returns a new authorized_keys line.
func testKey(t *testing.T) string {
	t.Helper()
	_, pub := gosftpdtest.KeyPair(t)
	return pub
}

// shareWithKey writes a configuration that listens on listen and shares
// share with partner, who logs in with a new key, and returns its file.
func shareWithKey(t *testing.T, g Gosftpd, share, listen string) (key string) {
	t.Helper()
	a := Admin{G: g}
	if _, err := a.Write(t.Context(), Settings{Folders: []Folder{{Name: "Inbox", Path: share}}, Listen: []string{listen}}); err != nil {
		t.Fatal(err)
	}
	key, pub := gosftpdtest.KeyPair(t)
	if _, err := a.AddWithKey(t.Context(), "partner", pub, map[string]string{"Inbox": "upload"}); err != nil {
		t.Fatal(err)
	}
	return key
}

func start(t *testing.T, g Gosftpd) (*Server, *[]LogRecord) {
	t.Helper()
	var mu sync.Mutex
	var logs []LogRecord
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := g.Start(ctx, func(r LogRecord) { mu.Lock(); logs = append(logs, r); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Kill(); <-s.Done() })
	return s, &logs
}

// sftpBatch runs OpenSSH sftp with the batch commands as partner.
func sftpBatch(t *testing.T, d Details, key, batch string) string {
	t.Helper()
	return gosftpdtest.SFTP(t, d.Host, d.Port, d.KnownHosts, "partner", key, batch)
}

func TestServe(t *testing.T) {
	g, share := newGosftpd(t)
	key := shareWithKey(t, g, share, "127.0.0.1:0")
	s, _ := start(t, g)
	d := s.Details
	if d.Host != "127.0.0.1" || d.Port == 0 || d.Version != testVersion(t, g) || len(d.HostKeys) != 1 || !strings.HasPrefix(d.HostKeyFingerprint, "SHA256:") || d.PID != s.cmd.Process.Pid {
		t.Fatalf("details: %+v", d)
	}
	// known_hosts checks the host key: StrictHostKeyChecking=yes.
	file := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(file, make([]byte, 48000), 0o600); err != nil {
		t.Fatal(err)
	}
	sftpBatch(t, d, key, "put "+file+"\nput "+file+"\n")

	// The audit log says what happened.
	f := NewFollower(g.Layout.AuditLog())
	var a Activity
	waitFor(t, func() bool {
		ev, _, err := f.Poll()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ev {
			a.Apply(e)
		}
		return len(a.Transfers) == 2
	})
	if last := a.Transfers[1]; !a.Running || last.FinalPath != "/report (1).pdf" || last.Conflict != "renamed" || last.User != "partner" || last.Mount != "Inbox" {
		t.Errorf("activity: %+v", a)
	}
	if runtime.GOOS == "linux" && a.Landlock == "" {
		t.Error("server.start has no landlock field")
	}

	// A reload reports its result.
	if _, err := (Admin{G: g}).SetAccess(t.Context(), "partner", map[string]string{"Inbox": "read"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r, err := s.Reload(ctx, g.Layout.AuditLog())
	if err != nil || !r.OK {
		t.Errorf("Reload = %+v, %v", r, err)
	}

	// A restart: the old gosftpd has exited before the new one serves.
	old := s
	s, err = g.Restart(ctx, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Kill(); <-s.Done() })
	select {
	case <-old.Done():
	default:
		t.Error("the old gosftpd still runs after Restart")
	}
	if s.Details.PID == old.Details.PID || s.Details.HostKeyFingerprint != old.Details.HostKeyFingerprint {
		t.Errorf("after Restart: %+v, before %+v", s.Details, old.Details)
	}

	// Closing gosftpd's stdin stops it, as when the GUI exits: it drains
	// and writes server.stop.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("gosftpd still runs after its stdin was closed")
	}
	if err := s.Err(); err != nil {
		t.Errorf("exit: %v", err)
	}
	ev, _, _ := f.Poll()
	if !slices.ContainsFunc(ev, func(e Event) bool { return e.Name == "server.stop" }) {
		t.Errorf("no server.stop after the reload: %q", names(ev))
	}
	if _, err := s.Reload(ctx, g.Layout.AuditLog()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Reload after the exit: %v", err)
	}
}

// A reload that gosftpd makes by itself does not answer the GUI's: the
// configuration may have changed after it was read.
func TestReloadSkipsItsOwn(t *testing.T) {
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	const reloads = `trap 'echo "{\"event\":\"server.reload\",\"result\":\"ok\",\"trigger\":\"disk\"}" >>"$0"
echo "{\"event\":\"server.reload\",\"result\":\"ok\",\"disconnected\":2}" >>"$0"' HUP
echo ready
while :; do sleep 0.01; done`
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", reloads, log)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	s := &Server{cmd: cmd, done: make(chan struct{})}
	if r, err := s.Reload(t.Context(), log); err != nil || !r.OK || r.Disconnected != 2 {
		t.Errorf("Reload = %+v, %v", r, err)
	}
}

func TestServeStop(t *testing.T) {
	g, share := newGosftpd(t)
	shareWithKey(t, g, share, "127.0.0.1:0")
	s, logs := start(t, g)
	s.Stop()
	s.Stop() // a second Stop sends nothing more
	select {
	case <-s.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("gosftpd still runs after Stop")
	}
	if err := s.Err(); err != nil {
		t.Errorf("exit: %v", err)
	}
	if !slices.ContainsFunc(*logs, func(r LogRecord) bool { return r.Msg == "shutting down" }) {
		t.Errorf("no JSON log record \"shutting down\": %+v", *logs)
	}
}

func TestServeStopNow(t *testing.T) {
	g, share := newGosftpd(t)
	shareWithKey(t, g, share, "127.0.0.1:0")
	s, _ := start(t, g)
	done := make(chan struct{})
	go func() { s.StopNow(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("StopNow did not return")
	}
	select {
	case <-s.Done():
	default:
		t.Error("gosftpd runs after StopNow")
	}
}

func TestServePortInUse(t *testing.T) {
	g, share := newGosftpd(t)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	shareWithKey(t, g, share, ln.Addr().String())
	_, err = g.Start(t.Context(), nil)
	var se *StartError
	if !errors.As(err, &se) || se.Kind != "listen" || se.Address != ln.Addr().String() || se.Code != 1 || !strings.Contains(se.Message, "address already in use") {
		t.Errorf("Start = %#v", err)
	}
}

func TestServeConfigMissing(t *testing.T) {
	g, _ := newGosftpd(t)
	if err := g.Layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	_, err := g.Start(t.Context(), nil)
	var se *StartError
	if !errors.As(err, &se) || se.Kind != "config" || se.Code != 2 || !strings.Contains(se.Stderr, "Error: ") {
		t.Errorf("Start = %#v", err)
	}
}

// TestKilledGUI: a GUI killed abruptly leaves no gosftpd running. The
// child process runs a Server and is killed with SIGKILL.
func TestKilledGUI(t *testing.T) {
	if os.Getenv("SUPERVISOR_CHILD") != "" {
		g := Gosftpd{Bin: os.Getenv("SUPERVISOR_BIN"), Layout: Layout{Dir: os.Getenv("SUPERVISOR_DIR")}}
		s, err := g.Start(context.Background(), nil)
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		fmt.Println("pid", s.Details.PID)
		select {}
	}
	g, share := newGosftpd(t)
	shareWithKey(t, g, share, "127.0.0.1:0")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestKilledGUI$")
	cmd.Env = append(os.Environ(), "SUPERVISOR_CHILD=1", "SUPERVISOR_BIN="+testBin, "SUPERVISOR_DIR="+g.Layout.Dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Fscanf(out, "pid %d\n", &pid); err != nil || pid == 0 {
		_ = cmd.Process.Kill()
		t.Fatalf("child: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	waitFor(t, func() bool { return !servesLayout(pid, g.Layout) })
	f := NewFollower(g.Layout.AuditLog())
	ev, _, _ := f.Poll()
	if !slices.ContainsFunc(ev, func(e Event) bool { return e.Name == "server.stop" }) {
		t.Errorf("no server.stop after the GUI was killed: %q", names(ev))
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
