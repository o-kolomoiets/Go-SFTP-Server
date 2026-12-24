// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestChildEnv(t *testing.T) {
	got := childEnv([]string{"HOME=/h", "GOSFTPD_LISTEN=:1", "GOSFTPD_LOG_FORMAT=text", "NOTIFY_SOCKET=/run/x", "PATH=/bin", "XGOSFTPD_Y=1"})
	want := []string{"HOME=/h", "PATH=/bin", "XGOSFTPD_Y=1"}
	if !slices.Equal(got, want) {
		t.Errorf("childEnv = %q, want %q", got, want)
	}
}

func TestGosftpdCandidates(t *testing.T) {
	if got := gosftpdCandidates("darwin", "/Applications/gosftpd-gui.app/Contents/MacOS/gosftpd-gui"); !slices.Equal(got, []string{"/Applications/gosftpd-gui.app/Contents/MacOS/gosftpd"}) {
		t.Errorf("darwin: %q", got)
	}
	// Never next to /usr/bin/gosftpd-gui, where the server package's
	// gosftpd may be, nor PATH.
	got := gosftpdCandidates("linux", "/usr/bin/gosftpd-gui")
	if !slices.Equal(got, []string{"/usr/libexec/gosftpd-gui/gosftpd", "/usr/lib/gosftpd-gui/gosftpd"}) {
		t.Errorf("linux: %q", got)
	}

	dir := t.TempDir()
	notExec, exe := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(notExec, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := findGosftpd([]string{filepath.Join(dir, "missing"), notExec, dir, exe}); err != nil || p != exe {
		t.Errorf("findGosftpd = %q, %v; want %q", p, err, exe)
	}
	if _, err := findGosftpd([]string{notExec}); !errors.Is(err, ErrNoGosftpd) {
		t.Errorf("findGosftpd: %v, want ErrNoGosftpd", err)
	}
}

func TestLayout(t *testing.T) {
	l := Layout{Dir: filepath.Join(t.TempDir(), "state")}
	if l.Exists() {
		t.Error("Exists before the configuration is written")
	}
	if err := os.MkdirAll(l.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(l.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("state directory: %v, %v", fi, err)
	}
	if l.AuditLog() != filepath.Join(l.Dir, "audit", "audit.jsonl") || l.Config() != filepath.Join(l.Dir, "config.toml") {
		t.Errorf("paths: %s %s", l.AuditLog(), l.Config())
	}
}

// The configuration is another one when gosftpd finds another one: also when
// only its permissions changed, for which gosftpd refuses it, or when it can
// be read again.
func TestChanged(t *testing.T) {
	l := Layout{Dir: t.TempDir()}
	bob := filepath.Join(l.UsersDir(), "bob.toml")
	do := func(errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	do(os.Mkdir(l.UsersDir(), 0o700), os.WriteFile(l.Config(), []byte("a = 1\n"), 0o600), os.WriteFile(bob, nil, 0o600))
	for _, tc := range []struct {
		what string
		do   func() error
		want bool
	}{
		{"nothing", func() error { return nil }, false},
		{"another text", func() error { return os.WriteFile(l.Config(), []byte("a = 2\n"), 0o600) }, true},
		{"the text of a person's file", func() error { return os.WriteFile(bob, []byte("b = 1\n"), 0o600) }, true},
		{"others may write to it", func() error { return os.Chmod(l.Config(), 0o666) }, true},
		{"no more", func() error { return os.Chmod(l.Config(), 0o600) }, true},
		{"it is gone", func() error { return os.Rename(l.Config(), l.Config()+".old") }, true},
		{"it is still gone", func() error { return nil }, false},
		{"it is back", func() error { return os.Rename(l.Config()+".old", l.Config()) }, true},
		{"an editor's lock, which gosftpd does not read", func() error { return os.Symlink("bob@host.1:2", filepath.Join(l.UsersDir(), ".#bob.toml")) }, false},
		{"a file that is none of a person", func() error { return os.WriteFile(bob+"~", nil, 0o600) }, false},
		{"a new person", func() error { return os.WriteFile(filepath.Join(l.UsersDir(), "eve.toml"), nil, 0o600) }, true},
		{"one less", func() error { return os.Remove(bob) }, true},
	} {
		changed := l.Changed()
		if do(tc.do()); changed() != tc.want {
			t.Errorf("%s: Changed is %v, want %v", tc.what, !tc.want, tc.want)
		}
	}
}

func TestRuntimeDir(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	if d, err := RuntimeDir(); err != nil || d != "/run/user/1000" {
		t.Errorf("with XDG_RUNTIME_DIR: %q, %v", d, err)
	}
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", tmp)
	d, err := RuntimeDir()
	if err != nil || filepath.Dir(d) != tmp {
		t.Fatalf("without: %q, %v", d, err)
	}
	if fi, err := os.Lstat(d); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v", d, fi, err)
	}
	// A directory of the wrong mode there is refused.
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := RuntimeDir(); err == nil {
		t.Error("a directory with mode 0755 was accepted")
	}
}

func TestPasswords(t *testing.T) {
	for _, p := range []string{"", "a\nb", "a\rb", "tab\there", "\x00", strings.Repeat("x", 1025)} {
		if CheckPassword(p) == nil {
			t.Errorf("CheckPassword(%q) accepted", p)
		}
	}
	for _, p := range []string{"correct horse ☃", strings.Repeat("x", 1024)} {
		if err := CheckPassword(p); err != nil {
			t.Error(err)
		}
	}
	// Five groups of four characters that are not mistaken for others.
	re := regexp.MustCompile(`^[a-km-np-z2-9]{4}(-[a-km-np-z2-9]{4}){4}$`)
	a, b := GeneratePassword(), GeneratePassword()
	if !re.MatchString(a) || a == b || CheckPassword(a) != nil {
		t.Errorf("GeneratePassword: %q, %q", a, b)
	}
	seen := map[rune]bool{}
	for range 200 {
		for _, r := range GeneratePassword() {
			seen[r] = true
		}
	}
	if len(seen) != len(passwordChars)+1 { // and the hyphen
		t.Errorf("200 passwords have %d different characters, want %d", len(seen), len(passwordChars)+1)
	}
}

func TestCheckName(t *testing.T) {
	for name, want := range map[string]string{ // "" for a name that is fine
		"anna": "", "ben.miller": "", "7up": "", "a_b-c": "", strings.Repeat("x", 32): "",
		"":                      "give the person a name",
		"Anna":                  "for example anna",
		"Ben Miller":            "for example ben.miller",
		" -Zoë K-":              "for example zoe.k",
		"Jörg Müller":           "for example jorg.muller",
		"Оля":                   "for example olya",
		strings.Repeat("x", 33): "for example " + strings.Repeat("x", 32),
		"_x":                    "for example x",
	} {
		if err := CheckName(name); (want == "") != (err == nil) || err != nil && !strings.HasSuffix(err.Error(), want) {
			t.Errorf("CheckName(%q) = %v, want %q", name, err, want)
		}
	}
	if err := CheckName("小林"); err == nil || strings.Contains(err.Error(), "for example") {
		t.Errorf("a name with nothing to keep: %v", err)
	}
}

func TestLatin(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "Reports 2026/x": "Reports 2026/x",
		"Übergabe 2026":       "Ubergabe 2026",
		"U\u0308bergabe 2026": "Ubergabe 2026", // as macOS writes it
		"Straße, Œuvre, Þór":  "Strasse, Oeuvre, Thor",
		"İzmir, Łódź, Žižkov": "Izmir, Lodz, Zizkov",
		"Съёмка Объектов":     "Semka Obektov",
		"Щёлково, Їжак, Ґанок, Юлія, Чернівці": "Shchelkovo, Izhak, Ganok, Yuliya, Chernivtsi",
		"小林": "小林",
	} {
		if got := Latin(in); got != want {
			t.Errorf("Latin(%q) = %q, want %q", in, got, want)
		}
	}
	seen := map[rune]string{}
	for out, letters := range latin {
		for _, r := range letters {
			if other, ok := seen[r]; ok {
				t.Errorf("%c is written as %q and as %q", r, out, other)
			}
			seen[r] = out
		}
	}
	for r := 'а'; r <= 'я'; r++ {
		if _, ok := seen[r]; !ok {
			t.Errorf("%c is not known", r)
		}
	}
}

func TestFolderDir(t *testing.T) {
	for path, want := range map[string]string{"/srv/in": "/srv/in", "/srv/homes/{user}": "/srv/homes", "/srv/{user}/in": "/srv/{user}/in"} {
		if got := (Folder{Path: path}).Dir(); got != want {
			t.Errorf("Dir of %s = %s, want %s", path, got, want)
		}
	}
}

// keyBlob is a public key as an authorized_keys line has it after its type:
// the fields, each with its length before it, in base64.
func keyBlob(fields ...string) string {
	var b []byte
	for _, f := range fields {
		b = append(binary.BigEndian.AppendUint32(b, uint32(len(f))), f...)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestCheckKey(t *testing.T) {
	ed := keyBlob("ssh-ed25519", strings.Repeat("k", 32))
	// By ssh-keygen -s: its numbers are fields without a length.
	const cert = "AAAAIHNzaC1lZDI1NTE5LWNlcnQtdjAxQG9wZW5zc2guY29tAAAAINIqR2QKVJSQdV+wtQ7NW3L/hF45vTIx3xU+okLOfUGfAAAAIATNcTrN3Kjluu97sdr3" +
		"OrjYq1rdxuz11GGDB8SilEMkAAAAAAAAAAAAAAABAAAAA2JvYgAAAAcAAAADYm9iAAAAAAAAAAD//////////wAAAAAAAACCAAAAFXBlcm1pdC1YMTEtZm9y" +
		"d2FyZGluZwAAAAAAAAAXcGVybWl0LWFnZW50LWZvcndhcmRpbmcAAAAAAAAAFnBlcm1pdC1wb3J0LWZvcndhcmRpbmcAAAAAAAAACnBlcm1pdC1wdHkAAAAA" +
		"AAAADnBlcm1pdC11c2VyLXJjAAAAAAAAAAAAAAAzAAAAC3NzaC1lZDI1NTE5AAAAICOjUwTb2dKjlQiDD1VYEtzeFT37tZFuMWukbhmwYkuUAAAAUwAAAAtz" +
		"c2gtZWQyNTUxOQAAAECo5MI9rQTv8Tvupq58BbuBI/aVa1bpqV0paSuD8t4vDkS2v2vizrD+QqlHJu+unatrdDY/NOZSoigfz8aEBHwH"
	for _, k := range []string{
		"ssh-ed25519 " + ed,
		"ssh-ed25519\t" + ed + "\tbob",
		"ssh-rsa " + keyBlob("ssh-rsa", "\x01\x00\x01", strings.Repeat("n", 385)) + " bob@laptop",
		"ecdsa-sha2-nistp256 " + keyBlob("ecdsa-sha2-nistp256", "nistp256", strings.Repeat("q", 65)) + " bob",
		"sk-ssh-ed25519@openssh.com " + keyBlob("sk-ssh-ed25519@openssh.com", strings.Repeat("k", 32), "ssh:"),
		"ssh-ed25519-cert-v01@openssh.com " + cert + " bob",
		`restrict,from="192.0.2.0/24" ssh-ed25519 ` + ed + " bob",
		`command="run ssh-add now" ssh-ed25519 ` + ed + " ssh-key of bob",
	} {
		if err := CheckKey(k); err != nil {
			t.Errorf("CheckKey(%q) = %v", k, err)
		}
	}
	// A line copied only in part, or broken by a mail program.
	for _, k := range []string{
		"ssh-ed25519",
		"ssh-ed25519 " + ed[:len(ed)-1],
		"ssh-ed25519 " + ed[:len(ed)-4],
		"ssh-ed25519 " + ed[:20] + " " + ed[20:],
		"ssh-ed25519 " + ed[4:] + " bob",
		"ssh-ed25519 bob@laptop",
		"ssh-rsa " + ed,
		"ssh-ed25519 " + keyBlob("ssh-ed25519"),
	} {
		if err := CheckKey(k); err == nil || !strings.HasPrefix(err.Error(), "a part of the public key is missing: ") || strings.Contains(err.Error(), ed[4:20]) {
			t.Errorf("CheckKey(%q) = %v, want that a part is missing, and nothing of the key", k, err)
		}
	}
	const secret = "c2VjcmV0"
	for _, tc := range []struct{ key, want string }{
		{"", "is empty"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\n" + secret + "\n-----END OPENSSH PRIVATE KEY-----", "private key"},
		{"-----BEGIN RSA PRIVATE KEY----- " + secret, "private key"}, // line breaks pasted as spaces
		{"b3BlbnNzaC1rZXktdjEAAAAA" + secret, "private key"},
		{"PuTTY-User-Key-File-3: ssh-ed25519\nPrivate-Lines: 1\n" + secret, "private key"},
		{"---- BEGIN SSH2 PUBLIC KEY ----\n" + secret, "another format"},
		{"ssh-ed25519 " + ed + "\nssh-ed25519 " + secret, "line break"},
		{secret, "not a public key"},
		{"/home/bob/.ssh/" + secret + ".pub", "not a public key"},
	} {
		if err := CheckKey(tc.key); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("CheckKey(%q) = %v, want %q and nothing of the key", tc.key, err, tc.want)
		}
	}
}

func TestSetByHand(t *testing.T) {
	l := Layout{Dir: "/state"}
	gui := func() Shown { // as the GUI writes it
		var s Shown
		s.Include = []string{"users.d/*.toml"}
		s.Server.Listen, s.Server.HostKeys, s.Server.HostKeyAutoGenerate = []string{":2022"}, []string{l.HostKey()}, true
		s.Auth.Methods = []string{"publickey", "password"}
		s.Defaults.OnConflict = "reject"
		s.Mounts = map[string]ShownMount{"In.box": {Path: "/in", OnConflict: "reject"}}
		s.Audit.Output = l.AuditLog()
		s.Reload.DisconnectRemovedUsers = true
		s.SetInFile = []string{
			"audit.output", "auth.methods", "config_version", "defaults.on_conflict", "include",
			`mounts."In.box".create`, `mounts."In.box".path`, `mounts."In.box".read_only`,
			"reload.disconnect_removed_users", "server.host_key_auto_generate", "server.host_keys", "server.listen",
		}
		return s
	}
	for _, tc := range []struct {
		edit func(*Shown)
		want []string
	}{
		{func(*Shown) {}, nil},
		{func(s *Shown) { s.Auth.Methods = []string{"publickey"}; s.Server.Listen = []string{"127.0.0.1:22"} }, nil},
		{func(s *Shown) { s.Auth.Methods = []string{"password"} }, []string{"auth.methods"}},
		{func(s *Shown) { s.Include = nil; s.SetInFile = []string{"users"} }, []string{"include", "users"}},
		{func(s *Shown) { s.Server.HostKeyAutoGenerate = false }, []string{"server.host_key_auto_generate"}},
		{func(s *Shown) { s.Server.HostKeys = append(s.Server.HostKeys, "/etc/key") }, []string{"server.host_keys"}},
		{func(s *Shown) { s.Audit.Output = "stdout" }, []string{"audit.output"}},
		{func(s *Shown) { s.Reload.DisconnectRemovedUsers = false }, []string{"reload.disconnect_removed_users"}},
		{func(s *Shown) { s.Mounts["In.box"] = ShownMount{Path: "/in", Create: true, OnConflict: "version"} }, []string{`mounts."In.box".create`, `mounts."In.box".on_conflict`}},
		{func(s *Shown) { s.SetInFile = append(s.SetInFile, `mounts."In.box".temp_visible`, "server.banner") }, []string{`mounts."In.box".temp_visible`, "server.banner"}},
	} {
		s := gui()
		tc.edit(&s)
		if got := setByHand(s, l); !slices.Equal(got, tc.want) {
			t.Errorf("setByHand = %q, want %q", got, tc.want)
		}
	}
}

func TestAccessArgs(t *testing.T) {
	if got := accessArgs(map[string]string{"photos": "read", "inbox": "upload"}); !slices.Equal(got, []string{"--access", "inbox=upload", "--access", "photos=read"}) {
		t.Errorf("accessArgs = %q", got)
	}
	if got := accessArgs(nil); !slices.Equal(got, []string{"--no-access"}) {
		t.Errorf("accessArgs(nil) = %q", got)
	}
}

func TestParseLogLine(t *testing.T) {
	r := parseLogLine([]byte(`{"time":"2026-11-19T10:00:00.5Z","level":"WARN","msg":"landlock","detail":"x"}`))
	if r.Level != "WARN" || r.Msg != "landlock" || r.Attrs["detail"] != "x" || r.Time.IsZero() || r.Text != "" || len(r.Attrs) != 1 {
		t.Errorf("JSON line: %+v", r)
	}
	if r := parseLogLine([]byte("Error: listen tcp :2022: bind: address already in use")); r.Text == "" || r.Msg != "" {
		t.Errorf("text line: %+v", r)
	}
}

func TestSFTPCommand(t *testing.T) {
	for _, tt := range []struct {
		d    Details
		want string
	}{
		{Details{Host: "vm", Port: 2022}, "sftp -P 2022 partner@vm"},
		{Details{Host: "vm", Port: 22}, "sftp partner@vm"},
		{Details{Host: "2001:db8::1", Port: 2022}, "sftp -P 2022 partner@[2001:db8::1]"},
	} {
		if got := tt.d.SFTPCommand("partner"); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.d, got, tt.want)
		}
	}
}

func appendLine(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func names(events []Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Name)
	}
	return out
}

func TestFollower(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	f := NewFollower(path)
	if ev, reset, err := f.Poll(); err != nil || ev != nil || reset {
		t.Fatalf("missing file: %v %v %v", ev, reset, err)
	}
	appendLine(t, path, `{"event":"server.start","landlock":"v5"}`+"\n"+`{"event":"session.start","conn_id":"c1","session_id":"s1","user":"partner"}`+"\n"+`{"event":"fs.up`)
	ev, reset, err := f.Poll()
	if err != nil || reset || !slices.Equal(names(ev), []string{"server.start", "session.start"}) || ev[0].Landlock != "v5" || ev[1].User != "partner" {
		t.Fatalf("first poll: %+v %v %v", ev, reset, err)
	}
	// The rest of a line being written, and a line that is not an event.
	appendLine(t, path, `load","path":"/r.pdf","final_path":"/r (1).pdf","conflict":"renamed","bytes":48000}`+"\nnot json\n")
	ev, _, _ = f.Poll()
	if len(ev) != 1 || ev[0].Name != "fs.upload" || ev[0].FinalPath != "/r (1).pdf" || ev[0].Bytes != 48000 {
		t.Fatalf("second poll: %+v", ev)
	}
	if ev, _, _ := f.Poll(); ev != nil {
		t.Errorf("nothing new: %+v", ev)
	}

	// Truncated ("Clear activity" by hand, copytruncate): from the start.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	appendLine(t, path, `{"event":"server.stop"}`+"\n")
	if ev, reset, _ := f.Poll(); !reset || !slices.Equal(names(ev), []string{"server.stop"}) {
		t.Errorf("after truncation: %+v, reset %v", ev, reset)
	}
	// Replaced by another file (rotation by rename), even a longer one.
	other := path + ".new"
	appendLine(t, other, strings.Repeat(`{"event":"conn.reject"}`+"\n", 5))
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if ev, reset, _ := f.Poll(); !reset || len(ev) != 5 {
		t.Errorf("after rotation: %d events, reset %v", len(ev), reset)
	}
	// Deleted.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, reset, _ := f.Poll(); !reset {
		t.Error("deletion: no reset")
	}
}

func TestFollowerResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	f := NewFollower(path)
	appendLine(t, path, `{"event":"fs.upload","path":"/a"}`+"\n"+`{"event":"fs.up`)
	if ev, _, _ := f.Poll(); len(ev) != 1 || f.Position() == f.Offset() {
		t.Fatalf("first poll: %+v, position %d, offset %d", ev, f.Position(), f.Offset())
	}
	pos := f.Position()
	appendLine(t, path, `load","path":"/b"}`+"\n")

	// A follower started later goes on from the position: /b, not /a.
	g := NewFollower(path)
	g.Resume(pos)
	if ev, reset, err := g.Poll(); err != nil || reset || len(ev) != 1 || ev[0].Path != "/b" {
		t.Errorf("after Resume: %+v, reset %v, %v", ev, reset, err)
	}
	// A shorter file is read from its start.
	h := NewFollower(path)
	h.Resume(1 << 20)
	if ev, reset, _ := h.Poll(); !reset || len(ev) != 2 {
		t.Errorf("Resume past the end: %d events, reset %v", len(ev), reset)
	}
}

func TestFollowerLast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	f := NewFollower(path)
	if err := f.Last(100); err != nil || f.Offset() != 0 {
		t.Fatalf("missing file: %d, %v", f.Offset(), err)
	}
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, `{"event":"fs.upload","path":"/%02d"}`+"\n", i)
	}
	appendLine(t, path, b.String())
	if err := f.Last(100); err != nil {
		t.Fatal(err)
	}
	ev, reset, err := f.Poll()
	if err != nil || reset || len(ev) == 0 || len(ev) > 3 || ev[len(ev)-1].Path != "/99" {
		t.Errorf("the last 100 bytes: %d events (%+v), reset %v, %v", len(ev), ev, reset, err)
	}
	// A short log is read whole.
	g := NewFollower(path)
	if err := g.Last(1 << 20); err != nil {
		t.Fatal(err)
	}
	if ev, _, _ := g.Poll(); len(ev) != 100 {
		t.Errorf("a short log: %d events", len(ev))
	}
}

func TestFollowerSkip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	f := NewFollower(path)
	if err := f.Skip(); err != nil || f.Offset() != 0 {
		t.Fatalf("missing file: offset %d, %v", f.Offset(), err)
	}
	appendLine(t, path, `{"event":"server.start"}`+"\n"+`{"event":"server.stop"}`+"\n")
	if err := f.Skip(); err != nil {
		t.Fatal(err)
	}
	appendLine(t, path, `{"event":"server.start","landlock":"off"}`+"\n")
	if ev, reset, err := f.Poll(); err != nil || reset || !slices.Equal(names(ev), []string{"server.start"}) {
		t.Errorf("after Skip: %+v, reset %v, %v", ev, reset, err)
	}
}

func TestActivity(t *testing.T) {
	t0 := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	var a Activity
	for _, e := range []Event{
		{Name: "server.start", Landlock: "v5"},
		{Name: "session.start", ConnID: "c1", SessionID: "s1", User: "bob", Time: t0.Add(time.Second)},
		{Name: "session.start", ConnID: "c2", SessionID: "s1", User: "alice", Time: t0},
		{Name: "fs.upload", User: "bob", FinalPath: "/a"},
		{Name: "fs.list", User: "bob"}, // not a transfer
		{Name: "fs.download", User: "alice", Path: "/b"},
	} {
		a.Apply(e)
	}
	if !a.Running || a.Landlock != "v5" {
		t.Errorf("state: %+v", a)
	}
	if c := a.Connected(); len(c) != 2 || c[0].User != "alice" || c[1].User != "bob" {
		t.Errorf("connected: %+v", c)
	}
	if len(a.Transfers) != 2 || a.Transfers[1].Name != "fs.download" {
		t.Errorf("transfers, newest last: %+v", a.Transfers)
	}
	a.Apply(Event{Name: "session.end", ConnID: "c1", SessionID: "s1"})
	a.Apply(Event{Name: "conn.close", ConnID: "c2"})
	if len(a.Sessions) != 0 {
		t.Errorf("after session.end and conn.close: %+v", a.Sessions)
	}

	// A stop cut short writes no session.end: the next server.start, or
	// the exit, clears the sessions.
	a.Apply(Event{Name: "session.start", ConnID: "c3", SessionID: "s1"})
	a.Apply(Event{Name: "server.start"})
	if len(a.Sessions) != 0 {
		t.Error("server.start kept a session of the server before")
	}
	a.Apply(Event{Name: "session.start", ConnID: "c4", SessionID: "s1"})
	a.Exited()
	if a.Running || len(a.Sessions) != 0 {
		t.Errorf("after the exit: %+v", a)
	}

	for i := range MaxTransfers - 2 {
		a.Apply(Event{Name: "fs.upload", Bytes: int64(i)})
	}
	if len(a.Transfers) != MaxTransfers || a.Dropped {
		t.Errorf("%d transfers kept, some dropped: %v; want all of them", len(a.Transfers), a.Dropped)
	}
	a.Apply(Event{Name: "fs.remove"})
	if n := len(a.Transfers); n != MaxTransfers || !a.Dropped || a.Transfers[n-1].Name != "fs.remove" || a.Transfers[0].Name != "fs.download" {
		t.Errorf("one too many: %d transfers kept, some dropped: %v, from %s to %s; want the newest", n, a.Dropped, a.Transfers[0].Name, a.Transfers[n-1].Name)
	}
	a.Clear()
	if len(a.Transfers) != 0 || a.Dropped {
		t.Errorf("Clear kept %d transfers, some dropped: %v", len(a.Transfers), a.Dropped)
	}
	// Another log, or a shorter one: those who were connected still are.
	a.Apply(Event{Name: "server.start", Landlock: "v5"})
	a.Apply(Event{Name: "session.start", ConnID: "c5", SessionID: "s1", User: "alice"})
	a.Apply(Event{Name: "server.reload", Result: "ok", RestartRequired: "server.listen"})
	a.Apply(Event{Name: "fs.upload"})
	a.Reset()
	if c := a.Connected(); len(a.Transfers) != 0 || !a.Running || a.Landlock != "v5" || len(c) != 1 || c[0].User != "alice" || !slices.Equal(a.Pending, []string{"server.listen"}) {
		t.Errorf("after Reset: %+v", a)
	}
}

// What waits for a restart is what the last reload that succeeded named,
// until gosftpd starts again.
func TestActivityPending(t *testing.T) {
	reload := func(keys string) Event {
		return Event{Name: "server.reload", Result: "ok", RestartRequired: keys, Trigger: "disk"}
	}
	var a Activity
	for _, tc := range []struct {
		what string
		e    Event
		want []string
	}{
		{"a reload", reload("mounts.a.path,mounts.b.path"), []string{"mounts.a.path", "mounts.b.path"}},
		{"one that failed", Event{Name: "server.reload", Result: "error", Reason: "config"}, []string{"mounts.a.path", "mounts.b.path"}},
		{"another", reload("mounts.b.path"), []string{"mounts.b.path"}},
		{"one that says nothing waits", reload(""), nil},
		{"another", reload("mounts.b.path"), []string{"mounts.b.path"}},
		{"a start, after one that was killed", Event{Name: "server.start"}, nil},
		{"a reload", reload("mounts.b.path"), []string{"mounts.b.path"}},
		{"a stop", Event{Name: "server.stop"}, nil},
	} {
		if a.Apply(tc.e); !slices.Equal(a.Pending, tc.want) {
			t.Errorf("after %s: %q, want %q", tc.what, a.Pending, tc.want)
		}
	}
	a.Apply(reload("mounts.b.path"))
	if a.Reset(); len(a.Pending) != 1 {
		t.Errorf("after the log was emptied: %q", a.Pending)
	}
	if a.Exited(); a.Pending != nil {
		t.Errorf("after the exit: %q", a.Pending)
	}
}

// Which folders are not shared the last reload that succeeded says, until
// gosftpd starts again, and an event of its own for each that a session did
// not get. A session began before a reload or after it.
func TestActivityUnavailable(t *testing.T) {
	var a Activity
	for _, tc := range []struct {
		what        string
		e           Event
		unavailable []string
		reloads     int
	}{
		{"a start", Event{Name: "server.start"}, nil, 0},
		{"a reload", Event{Name: "server.reload", Result: "ok", Unavailable: "Docs,Old files"}, []string{"Docs", "Old files"}, 1},
		{"a session", Event{Name: "session.start", ConnID: "c1", SessionID: "s1", User: "bob"}, []string{"Docs", "Old files"}, 1},
		{"it lacks a folder", Event{Name: "fs.denied", ConnID: "c1", SessionID: "s1", User: "bob", Mount: "Home", Reason: "home_missing"}, []string{"Docs", "Old files"}, 1},
		{"it is refused a file", Event{Name: "fs.denied", ConnID: "c1", SessionID: "s1", User: "bob", Mount: "Inbox", Op: "remove"}, []string{"Docs", "Old files"}, 1},
		{"a reload that failed", Event{Name: "server.reload", Result: "error", Reason: "config"}, []string{"Docs", "Old files"}, 1},
		{"one that did not", Event{Name: "server.reload", Result: "ok"}, nil, 2},
		{"another session", Event{Name: "session.start", ConnID: "c2", SessionID: "s1", User: "eve", Time: time.Now()}, nil, 2},
	} {
		if a.Apply(tc.e); !slices.Equal(a.Unavailable, tc.unavailable) || a.Reloads != tc.reloads {
			t.Errorf("after %s: %q unavailable, %d reloads, want %q and %d", tc.what, a.Unavailable, a.Reloads, tc.unavailable, tc.reloads)
		}
	}
	if c := a.Connected(); len(c) != 2 || !slices.Equal(c[0].Without, []string{"Home"}) || c[0].Reloads != 1 || c[1].Without != nil || c[1].Reloads != 2 {
		t.Errorf("connected: %+v", c)
	}
	a.Apply(Event{Name: "server.reload", Result: "ok", Unavailable: "Docs"})
	if a.Reset(); len(a.Unavailable) != 1 || a.Reloads != 3 {
		t.Errorf("after the log was emptied: %+v", a)
	}
	if a.Exited(); a.Unavailable != nil || a.Reloads != 3 {
		t.Errorf("after the exit: %+v", a)
	}
}

// Somebody is connected from their login until the connection ends, also
// while no session is open on it: what gosftpd had read by the login applies
// to every session that they start there. Of a log that does not tell of
// connections, only the sessions count.
func TestActivityConnections(t *testing.T) {
	var a Activity
	connected := func() string {
		var out []string
		for _, s := range a.Connected() {
			out = append(out, fmt.Sprintf("%s/%s %s %d %v %v", s.ConnID, s.SessionID, s.User, s.Reloads, s.Without, s.Homeless))
		}
		return strings.Join(out, ", ")
	}
	at := time.Now()
	for _, tc := range []struct {
		what string
		e    Event
		want string
	}{
		{"a start", Event{Name: "server.start"}, ""},
		{"a client", Event{Name: "conn.accept", ConnID: "c1"}, ""},
		{"a login", Event{Name: "auth.success", ConnID: "c1", User: "bob", Time: at}, "c1/ bob 0 [] []"},
		{"a reload", Event{Name: "server.reload", Result: "ok"}, "c1/ bob 0 [] []"},
		{"a session", Event{Name: "session.start", ConnID: "c1", SessionID: "s1", User: "bob", Time: at}, "c1/s1 bob 0 [] []"},
		{"without a folder", Event{Name: "fs.denied", ConnID: "c1", SessionID: "s1", Mount: "Docs", Reason: "mount_unavailable"}, "c1/s1 bob 0 [Docs] []"},
		{"nor one of their own", Event{Name: "fs.denied", ConnID: "c1", SessionID: "s1", Mount: "Home", Reason: "home_missing"}, "c1/s1 bob 0 [Docs Home] [Home]"},
		{"another session", Event{Name: "session.start", ConnID: "c1", SessionID: "s2", User: "bob", Time: at}, "c1/s1 bob 0 [Docs Home] [Home], c1/s2 bob 0 [] []"},
		{"its end", Event{Name: "session.end", ConnID: "c1", SessionID: "s2"}, "c1/s1 bob 0 [Docs Home] [Home]"},
		{"the end of the first", Event{Name: "session.end", ConnID: "c1", SessionID: "s1"}, "c1/ bob 0 [Docs Home] [Home]"},
		{"a client that does not sign in", Event{Name: "conn.accept", ConnID: "c2"}, "c1/ bob 0 [Docs Home] [Home]"},
		{"its end", Event{Name: "conn.close", ConnID: "c2"}, "c1/ bob 0 [Docs Home] [Home]"},
		{"the end of the connection", Event{Name: "conn.close", ConnID: "c1"}, ""},
		{"a login without its connection", Event{Name: "auth.success", ConnID: "c3", User: "eve"}, ""},
		{"its session", Event{Name: "session.start", ConnID: "c3", SessionID: "s1", User: "eve"}, "c3/s1 eve 1 [] []"},
		{"the end of that", Event{Name: "session.end", ConnID: "c3", SessionID: "s1"}, ""},
		{"a client", Event{Name: "conn.accept", ConnID: "c4"}, ""},
		{"a login", Event{Name: "auth.success", ConnID: "c4", User: "bob"}, "c4/ bob 1 [] []"},
		{"a start, after one that was killed", Event{Name: "server.start"}, ""},
	} {
		if a.Apply(tc.e); connected() != tc.want {
			t.Errorf("after %s: %q, want %q", tc.what, connected(), tc.want)
		}
	}
	a.Apply(Event{Name: "conn.accept", ConnID: "c5"})
	a.Apply(Event{Name: "auth.success", ConnID: "c5", User: "bob"})
	if a.Exited(); connected() != "" {
		t.Errorf("after the exit: %q", connected())
	}
}

func TestReloadResult(t *testing.T) {
	r := Event{Name: "server.reload", Result: "ok", RestartRequired: "mounts.photos.path, mounts.inbox.read_only", Unavailable: "photos"}.reloadResult()
	if !r.OK || !slices.Equal(r.RestartRequired, []string{"mounts.photos.path", "mounts.inbox.read_only"}) || !slices.Equal(r.Unavailable, []string{"photos"}) {
		t.Errorf("%+v", r)
	}
	if r := (Event{Name: "server.reload", Result: "error", Reason: "config"}).reloadResult(); r.OK || r.Reason != "config" || r.RestartRequired != nil {
		t.Errorf("%+v", r)
	}
	var e Event
	if err := json.Unmarshal([]byte(`{"event":"server.reload","result":"ok","disconnected":2}`), &e); err != nil || e.reloadResult().Disconnected != 2 {
		t.Errorf("disconnected: %+v %v", e, err)
	}
}
