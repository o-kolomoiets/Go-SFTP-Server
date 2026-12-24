// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

func TestDescribe(t *testing.T) {
	for _, tc := range []struct {
		e      supervisor.Event
		what   string
		file   string
		failed bool
	}{
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", FinalPath: "/r.pdf", Bytes: 7, Result: "ok"}, "Uploaded", "/r.pdf", false},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", FinalPath: "/r (1).pdf", Conflict: "renamed", Result: "ok"}, "Uploaded under another name: /r.pdf existed", "/r (1).pdf", false},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", FinalPath: "/r.pdf", Conflict: "none", Bytes: 7, StartOffset: 9, Result: "ok"}, "Uploaded, added to the end of the file", "/r.pdf", false},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", Conflict: "overwritten", Result: "ok"}, "Uploaded, replacing the file", "/r.pdf", false},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", FinalPath: "/r (1).pdf", Conflict: "renamed", Bytes: 7, Result: "aborted"}, "Upload cut off: the file may be incomplete", "/r (1).pdf", true},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", Conflict: "none", Result: "aborted"}, "Upload cut off: nothing arrived", "/r.pdf", true},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", Conflict: "overwritten", Result: "aborted"}, "Upload cut off: the file may be incomplete", "/r.pdf", true},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", Bytes: 7, Result: "denied"}, "Upload refused: the file may be incomplete", "/r.pdf", true},
		{supervisor.Event{Name: "fs.upload", Path: "/r.pdf", Bytes: 7, Result: "error"}, "Upload failed: the file may be incomplete", "/r.pdf", true},
		{supervisor.Event{Name: "fs.download", Path: "/d.txt", Bytes: 7, Result: "aborted"}, "Download failed: cut off before the end", "/d.txt", true},
		{supervisor.Event{Name: "fs.rename", Path: "/a", TargetPath: "/b", Result: "some_error"}, "Rename failed: some error", "/a → /b", true},
		{supervisor.Event{Name: "fs.download", Path: "/d.txt", Result: "ok"}, "Downloaded", "/d.txt", false},
		{supervisor.Event{Name: "fs.rename", Path: "/a.tmp", TargetPath: "/a", FinalPath: "/a", Result: "ok"}, "Renamed", "/a.tmp → /a", false},
		{supervisor.Event{Name: "fs.rename", Path: "/a.tmp", ActualPath: "/a (1).tmp", TargetPath: "/a", FinalPath: "/a", Result: "ok"}, "Renamed", "/a (1).tmp → /a", false},
		{supervisor.Event{Name: "fs.remove", Path: "/x", Result: "ok"}, "Deleted", "/x", false},
		{supervisor.Event{Name: "fs.remove", Path: "/x", ActualPath: "/x (1)", Result: "ok"}, "Deleted", "/x (1)", false},
		{supervisor.Event{Name: "fs.denied", Op: "write", Path: "/docs/x", Reason: "read_only"}, "Refused to write: read only", "/docs/x", true},
		{supervisor.Event{Name: "fs.denied", Op: "fs.remove", Path: "/photo.jpg", Reason: "permission_denied"}, "Refused to delete: permission denied", "/photo.jpg", true},
		{supervisor.Event{Name: "fs.denied", Op: "chown", Path: "/x", Reason: "unsupported"}, "Refused (chown): unsupported", "/x", true},
		{supervisor.Event{Name: "fs.denied", Reason: "mount_unavailable", Mount: "Inbox"}, "Refused: the folder cannot be opened", "", true},
		{supervisor.Event{Name: "fs.denied", Op: "fs.upload", Path: "/r.pdf", Reason: "file exists (on_conflict=reject)"}, "Refused to upload: a file of this name exists", "/r.pdf", true},
		{supervisor.Event{Name: "fs.denied", Op: "fs.upload", Path: "/r.pdf", Reason: "only your own unfinished uploads can be resumed"}, "Refused to upload: they can add to the end of their own unfinished uploads only", "/r.pdf", true},
		{supervisor.Event{Name: "fs.denied", Op: "fs.upload", Path: "/r.pdf", Reason: "the end of this unfinished upload was damaged and is cut off now; resume it again"}, "Refused to upload: a crash had damaged the end of this unfinished upload; it is cut off now, and they can continue it", "/r.pdf", true},
		{supervisor.Event{Name: "auth.failure", RemoteAddr: "192.0.2.7:4022", Attempts: 3}, "Could not sign in: wrong password or key", "from 192.0.2.7", true},
		{supervisor.Event{Name: "auth.failure", RemoteAddr: "[2001:db8::7]:4022", Reason: "disabled", Attempts: 1, Times: 12}, "Could not sign in: they are disabled (12 times)", "from 2001:db8::7", true},
		{supervisor.Event{Name: "auth.failure", RemoteAddr: "192.0.2.7:4022", Reason: "some_new_one", Attempts: 1}, "Could not sign in: some new one", "from 192.0.2.7", true},
	} {
		en := Describe(tc.e)
		if en.What != tc.what || en.File != tc.file || en.Failed != tc.failed {
			t.Errorf("Describe(%+v) = %+v, want %q %q %v", tc.e, en, tc.what, tc.file, tc.failed)
		}
		if en.Folder != tc.e.Mount {
			t.Errorf("Describe(%+v) names the folder %q", tc.e, en.Folder)
		}
	}
}

func TestFilter(t *testing.T) {
	es := []Entry{
		{User: "alice", What: "Uploaded", Folder: "Inbox", File: "/report.pdf"},
		{User: "bob", What: "Downloaded", Folder: "Docs", File: "/Docs/plan.odt"},
		{User: "bob", What: "Refused to write: read only", Folder: "Docs", File: "/Docs/x", Failed: true},
	}
	for text, want := range map[string]int{
		"": 3, " ": 3, "BOB": 2, "report": 1, "refused": 1, "/docs": 2, "nobody": 0,
		"alice report": 1, "report  Alice": 1, "bob /docs refused": 1, "alice plan": 0,
		"inbox": 1, "alice inbox": 1, // someone with one folder sees its files at the top
	} {
		if got := Filter(es, text); len(got) != want {
			t.Errorf("Filter(%q) = %d entries, want %d", text, len(got), want)
		}
	}
}

func TestPlainRecord(t *testing.T) {
	for err, want := range map[string]string{
		`mount "Docs" is unavailable: open /srv/docs: no such file or directory`:                                    "The folder Docs cannot be opened: ",
		`mount "Docs" is unavailable: open /srv/team/docs: permission denied`:                                       "You have no permission to open the folder Docs.",
		`mount "Docs" is unavailable: /srv/docs does not answer: its disk hangs, or the server that has it is gone`: "The disk of the folder Docs does not answer.",
	} {
		if got := PlainRecord(supervisor.LogRecord{Level: "WARN", Msg: "mount unavailable", Attrs: map[string]any{"err": err}}); !strings.HasPrefix(got, want) {
			t.Errorf("mount unavailable: %q, want %q", got, want)
		}
	}
	for source, want := range map[string]string{"192.0.2.7/32": "192.0.2.7", "2001:db8::/64": "2001:db8::/64"} {
		for d, long := range map[time.Duration]string{30 * time.Minute: "30 min", 90 * time.Second: "1m30s"} {
			r := supervisor.LogRecord{Level: "WARN", Msg: "banning source after repeated login failures", Attrs: map[string]any{"source": source, "duration": float64(d)}}
			if got := PlainRecord(r); !strings.HasPrefix(got, want+" is blocked for "+long+" after") {
				t.Errorf("ban: %q", got)
			}
		}
	}
	if got := PlainRecord(supervisor.LogRecord{Level: "WARN", Msg: "mount unavailable for this session", Attrs: map[string]any{"user": "bob", "mount": "Docs", "err": "open /srv/docs: no such file or directory"}}); got != "bob could not use the folder Docs: it cannot be opened." {
		t.Errorf("a session without a folder: %q", got)
	}
	for _, tc := range []struct{ detail, want string }{
		{"users.bob.access (/st/users.d/bob.toml): no mounts: the user can log in but sees nothing", "bob may use no folder"},
		{"users: no users configured: nobody can log in", "Nobody can sign in"},
		{`mounts."B c".path: /srv/b c does not exist (set create = true to create it); the mount is unavailable until this is fixed`, `The folder "B c" was not found`},
		{"mounts.Docs.path: /srv/docs is not a directory; the mount is unavailable until this is fixed", "The folder Docs was not found"},
		{"mounts.Docs.path: stat /srv/team/docs: permission denied; the mount is unavailable until this is fixed", "You have no permission to open the folder Docs."},
		{`mounts."B c".path: /srv/b c does not answer; the mount stays as it was`, `The disk of the folder "B c" does not answer.`},
		{"mounts.Docs.path: /srv/docs: outside the Landlock ruleset applied at start; restart gosftpd; the mount is unavailable until then", "The folder Docs is shared only once sharing starts again"},
		{"mounts.Docs.path: is world-writable", "WARN configuration detail=mounts.Docs.path: is world-writable"},
	} {
		if got := PlainRecord(supervisor.LogRecord{Level: "WARN", Msg: "configuration", Attrs: map[string]any{"detail": tc.detail}}); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.detail, got, tc.want)
		}
	}
	if got, want := PlainRecord(supervisor.LogRecord{Level: "ERROR", Msg: "internal error in an SFTP session, which ends now; the server goes on", Attrs: map[string]any{
		"user": "bob", "panic": "runtime error: index out of range [1] with length 1", "at": "vfs.(*Session).Move (session.go:590)", "stack": "goroutine 7 [running]:",
	}}), "A connection ended because of an error in gosftpd. The others go on. Please report it. "+
		"It was in vfs.(*Session).Move (session.go:590): runtime error: index out of range [1] with length 1"; got != want {
		t.Errorf("an internal error: %q, want %q", got, want)
	}
	if got := PlainRecord(supervisor.LogRecord{Level: "ERROR", Msg: "landlock: failed"}); !strings.Contains(got, "did not start") {
		t.Errorf("landlock failed: %q", got)
	}
	if got := PlainRecord(supervisor.LogRecord{Level: "ERROR", Msg: "configuration reload failed half way; some of the new settings may be in use"}); !strings.Contains(got, "may apply already") {
		t.Errorf("a reload that failed half way: %q", got)
	}
	if got := PlainRecord(supervisor.LogRecord{Level: "WARN", Msg: "something new", Attrs: map[string]any{"k": "v"}}); got != "WARN something new k=v" {
		t.Errorf("unknown: %q", got)
	}
}

// The messages that the app says in plain words are gosftpd's: one that
// gosftpd words differently would stand in the window as it wrote it.
func TestPlainWarningsAreGosftpds(t *testing.T) {
	var source strings.Builder
	err := filepath.WalkDir(filepath.Join("..", "..", "..", "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		source.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range plainWarnings {
		if !strings.Contains(source.String(), `"`+w.prefix) {
			t.Errorf("gosftpd writes no message that begins with %q", w.prefix)
		}
	}
	for _, msg := range []string{reloadsItself, hasReloaded} {
		if !strings.Contains(source.String(), `"`+msg) {
			t.Errorf("gosftpd writes no message that begins with %q", msg)
		}
	}
}

func TestPrefs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "gosftpd-gui.conf")
	if p, err := LoadPrefs(path); err != nil || p != (Prefs{}) {
		t.Fatalf("no file: %+v, %v", p, err)
	}
	if err := SavePrefs(path, Prefs{ActivityFrom: 42, ActivityLog: "1:2"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v, %v", fi, err)
	}
	if p, err := LoadPrefs(path); err != nil || p.ActivityFrom != 42 || p.ActivityLog != "1:2" {
		t.Errorf("read back: %+v, %v", p, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrefs(path); err == nil {
		t.Error("a broken file was read")
	}
}

// The activity lists the transfers, and Clear activity hides them, also
// for the next GUI: the audit log is not changed.
func TestActivity(t *testing.T) {
	a, inbox, _ := newApp(t)
	a.PrefsPath = filepath.Join(t.TempDir(), "gosftpd-gui.conf")
	ctx := t.Context()
	if s, err := a.Activity(); err != nil || s.Sharing || len(s.Entries) != 0 {
		t.Fatalf("before the first share: %+v, %v", s, err)
	}
	key, pub := gosftpdtest.KeyPair(t)
	share(t, a, NewPerson{Name: "partner", Key: pub}, supervisor.Folder{Name: "Inbox", Path: inbox})
	d := start(t, a)
	file := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(file, []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	upload := func(name string) {
		t.Helper()
		gosftpdtest.SFTP(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key, "put "+file+" /"+name+"\n")
	}
	entries := func() []Entry {
		t.Helper()
		s, err := a.Activity()
		if err != nil {
			t.Fatal(err)
		}
		return s.Entries
	}
	upload("one.pdf")
	waitFor(t, "the upload in the activity", func() bool {
		es := entries()
		return len(es) == 1 && es[0].What == "Uploaded" && es[0].User == "partner" && es[0].File == "/one.pdf" && es[0].Bytes == 6
	})
	if s, _ := a.Activity(); !s.Sharing || s.Landlock == "" {
		t.Errorf("snapshot while sharing: %+v", s)
	}

	size := func() int64 {
		fi, err := os.Stat(a.G.Layout.AuditLog())
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	before := size()
	if err := a.ClearActivity(); err != nil {
		t.Fatal(err)
	}
	if len(entries()) != 0 || size() != before {
		t.Errorf("after Clear activity: %d entries, log %d bytes (was %d)", len(entries()), size(), before)
	}
	upload("two.pdf")
	waitFor(t, "the second upload", func() bool { es := entries(); return len(es) == 1 && es[0].File == "/two.pdf" })

	// A log longer than the GUI reads is listed from later on, which the
	// view says.
	if s, _ := (&App{G: a.G}).Activity(); s.Older || len(s.Entries) != 2 {
		t.Errorf("the whole log: %d entries, older ones: %v; want both uploads", len(s.Entries), s.Older)
	}
	long := &App{G: supervisor.Gosftpd{Bin: a.G.Bin, Layout: supervisor.Layout{Dir: t.TempDir()}}}
	logged, err := os.ReadFile(a.G.Layout.AuditLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(long.G.Layout.AuditLog()), 0o700); err != nil {
		t.Fatal(err)
	}
	padded := append(append(bytes.Clone(logged), bytes.Repeat([]byte("{}\n"), maxActivityRead/3)...), logged...)
	if err := os.WriteFile(long.G.Layout.AuditLog(), padded, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := long.Activity(); err != nil || !s.Older || len(s.Entries) != 2 {
		t.Errorf("a long log: %d entries, older ones: %v, %v; want the two uploads of its end", len(s.Entries), s.Older, err)
	}
	if err := long.ClearActivity(); err != nil {
		t.Fatal(err)
	}
	if s, _ := long.Activity(); s.Older {
		t.Error("after Clear activity the view speaks of older entries")
	}

	// The next GUI starts where Clear activity left the view.
	next := &App{G: a.G, PrefsPath: a.PrefsPath}
	if s, err := next.Activity(); err != nil || len(s.Entries) != 1 || s.Entries[0].File != "/two.pdf" {
		t.Errorf("the next GUI: %+v, %v", s.Entries, err)
	}
	// A log truncated in place (copytruncate) keeps its inode, but not
	// the bytes before the place kept: the next GUI shows it from its
	// start, and forgets the place. This one knows who is connected.
	if err := a.ClearActivity(); err != nil {
		t.Fatal(err)
	}
	connected := func() []string {
		t.Helper()
		s, err := a.Activity()
		if err != nil {
			t.Fatal(err)
		}
		return Names(s.Connected)
	}
	end := gosftpdtest.Session(t, reachable(t, d), d.Port, d.KnownHosts, "partner", key)
	waitFor(t, "partner to be connected", func() bool { return len(connected()) == 1 })
	if err := os.Truncate(a.G.Layout.AuditLog(), 0); err != nil {
		t.Fatal(err)
	}
	if got := connected(); len(got) != 1 {
		t.Errorf("connected once the log was cut: %q", got)
	}
	end()
	waitFor(t, "partner to be gone", func() bool { return len(connected()) == 0 })
	upload("after-truncate.pdf")
	for i := range 3 {
		upload("filler" + strconv.Itoa(i) + ".pdf")
	}
	truncated := &App{G: a.G, PrefsPath: a.PrefsPath}
	waitFor(t, "the truncated log from its start", func() bool {
		s, _ := truncated.Activity()
		return len(s.Entries) == 4 && s.Entries[3].File == "/after-truncate.pdf"
	})

	// A log rotated by rename, which a reload makes gosftpd open anew
	// (docs/audit-log.md), is shown from its start.
	if err := os.Rename(a.G.Layout.AuditLog(), a.G.Layout.AuditLog()+".1"); err != nil {
		t.Fatal(err)
	}
	if c, err := a.Recheck(ctx); err != nil || !c.Reloaded {
		t.Fatalf("reload: %+v, %v", c, err)
	}
	upload("three.pdf")
	rotated := &App{G: a.G, PrefsPath: a.PrefsPath}
	waitFor(t, "the rotated log", func() bool {
		s, _ := rotated.Activity()
		return len(s.Entries) > 0 && s.Entries[0].File == "/three.pdf"
	})
}
