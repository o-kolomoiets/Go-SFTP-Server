// SPDX-License-Identifier: Apache-2.0

package server

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// eventsOf returns the audit events with one of the names, without what
// differs from run to run.
func eventsOf(t *testing.T, e *env, names ...string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range auditLines(t, e.auditLog.String()) {
		if name, _ := m["event"].(string); slices.Contains(names, name) {
			maps.DeleteFunc(m, func(k string, _ any) bool {
				return !slices.Contains([]string{"event", "op", "path", "actual_path", "target_path", "final_path", "bytes", "start_offset", "conflict", "result", "reason", "uploaded"}, k)
			})
			out = append(out, m)
		}
	}
	return out
}

// An upload under a temporary name breaks off, and the client sends the rest
// of it, or all of it again, and renames it: the final name gets the whole
// file, and nobody has to know what the server called it meanwhile.
func TestTemporaryNames(t *testing.T) {
	const first, second = "the first half, ", "and the second"
	for name, tt := range map[string]struct {
		flags  int
		off    int64
		data   string
		actual any // where the second upload went
		files  map[string]string
	}{
		"WinSCP goes on":  {os.O_WRONLY | os.O_CREATE, int64(len(first)), second, nil, map[string]string{"x": first + second}},
		"sent again":      {os.O_WRONLY | os.O_CREATE | os.O_TRUNC, 0, first + second, "/x (1).tmp", map[string]string{"x": first + second, "x.tmp": first}},
		"sent again, scp": {os.O_WRONLY | os.O_CREATE, 0, first + second, "/x (1).tmp", map[string]string{"x": first + second, "x.tmp": first}},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t, vfs.ConflictRename, false)
			conn, err := e.dial(t, e.userKey)
			if err != nil {
				t.Fatal(err)
			}
			c, err := sftp.NewClient(conn)
			if err != nil {
				t.Fatal(err)
			}
			writeRemote(t, c, "/unrelated.txt", "x")
			f, err := c.Create("/x.tmp")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte(first)); err != nil {
				t.Fatal(err)
			}
			conn.Close()
			waitFor(t, func() bool { return strings.Contains(e.auditLog.String(), `"result":"aborted"`) })

			c = e.sftp(t)
			if fi, err := c.Stat("/x.tmp"); err != nil || fi.Size() != int64(len(first)) {
				t.Fatalf("Stat = %v, %v", fi, err)
			}
			if f, err = c.OpenFile("/x.tmp", tt.flags); err != nil {
				t.Fatal(err)
			}
			for i := range tt.data {
				if _, err := f.WriteAt([]byte(tt.data[i:i+1]), tt.off+int64(i)); err != nil {
					t.Fatal(err)
				}
			}
			// On the handle, the client sees and changes the file it writes.
			size := tt.off + int64(len(tt.data))
			if fi, err := f.Stat(); err != nil || fi.Size() != size {
				t.Errorf("FSTAT = %v, %v; want %d bytes", fi, err, size)
			}
			if err := f.Truncate(size); err != nil {
				t.Errorf("FSETSTAT: %v", err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if err := c.Rename("/x.tmp", "/x"); err != nil {
				t.Fatal(err)
			}
			if fi, err := c.Stat("/x"); err != nil || fi.Size() != int64(len(first+second)) {
				t.Errorf("Stat = %v, %v", fi, err)
			}
			got := map[string]string{}
			for _, n := range []string{"x", "x.tmp", "x (1).tmp", "x (1)"} {
				if b, err := os.ReadFile(filepath.Join(e.share, n)); err == nil {
					got[n] = string(b)
				}
			}
			if !maps.Equal(got, tt.files) {
				t.Errorf("files %q, want %q", got, tt.files)
			}
			renames := eventsOf(t, e, "fs.rename")
			if len(renames) != 1 || renames[0]["path"] != "/x.tmp" || renames[0]["actual_path"] != tt.actual || renames[0]["final_path"] != "/x" || renames[0]["uploaded"] != true {
				t.Errorf("fs.rename = %v", renames)
			}
			checkSchema(t, auditLines(t, e.auditLog.String()))
		})
	}
}

// An upload whose first write the server refuses says why, in one fs.denied
// and as its result, and changes nothing, whatever the client asks for after
// that. One of an existing file that sends nothing is none.
func TestFirstWriteRefused(t *testing.T) {
	e := startWith(t, startOpts{policy: vfs.ConflictReject})
	c := e.sftp(t)
	writeRemote(t, c, "/mine.flag", "")
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	open := func(name string) *sftp.File {
		t.Helper()
		f, err := c.OpenFile(name, os.O_WRONLY|os.O_CREATE)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	refused := func(what string, err error) {
		t.Helper()
		if statusCode(err) != 4 {
			t.Errorf("%s: %v", what, err)
		}
	}
	f := open("/mine.flag")
	for off := range int64(3) {
		_, err := f.WriteAt([]byte("x"), off)
		refused("WRITE", err)
	}
	refused("FSETSTAT", f.Truncate(3))
	refused("FSETSTAT of times", c.Chtimes("/mine.flag", when, when)) // by path: it reaches the open upload
	refused("CLOSE", f.Close())
	f = open("/mine.flag") // scp of an empty file
	refused("FSETSTAT", f.Truncate(0))
	refused("CLOSE", f.Close())
	if err := open("/mine.flag").Close(); err != nil {
		t.Errorf("CLOSE without a write: %v", err)
	}
	if fi, err := c.Stat("/mine.flag"); err != nil || fi.Size() != 0 || fi.ModTime().Equal(when) {
		t.Errorf("Stat = %v, %v", fi, err)
	}
	const reason = "file exists (on_conflict=reject)"
	upload := map[string]any{"event": "fs.upload", "path": "/mine.flag", "final_path": "/mine.flag", "conflict": "none", "bytes": 0.0}
	ended := func(result string) map[string]any {
		m := maps.Clone(upload)
		m["result"] = result
		return m
	}
	want := []map[string]any{
		ended("ok"),
		{"event": "fs.denied", "op": "fs.upload", "path": "/mine.flag", "reason": reason, "result": "denied"},
		ended("denied"),
		{"event": "fs.denied", "op": "fs.setstat", "path": "/mine.flag", "reason": reason, "result": "denied"},
		ended("denied"),
	}
	if got := eventsOf(t, e, "fs.denied", "fs.upload", "fs.setstat"); !slices.EqualFunc(got, want, maps.Equal) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// rclone uploads on one connection and renames on another. The name means the
// same file there: the one that was sent, not the older one that has it.
func TestRenameOnAnotherConnection(t *testing.T) {
	e := start(t, vfs.ConflictRename, false)
	c, other := e.sftp(t), e.sftp(t)
	writeRemote(t, c, "/x.tmp", "older")
	writeRemote(t, c, "/x.tmp", "newer")
	if err := other.Rename("/x.tmp", "/x"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"x": "newer", "x.tmp": "older"} {
		if got := readFile(t, filepath.Join(e.share, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	want := []map[string]any{{
		"event": "fs.rename", "path": "/x.tmp", "actual_path": "/x (1).tmp", "target_path": "/x", "final_path": "/x",
		"uploaded": true, "result": "ok",
	}}
	if got := eventsOf(t, e, "fs.rename"); !slices.EqualFunc(got, want, maps.Equal) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// A client that finds its file at the full size sends nothing. When the file
// is another one by the time it is closed, the CLOSE is refused, and the audit
// log says why.
func TestNothingLeftToSend(t *testing.T) {
	for _, atomic := range []bool{false, true} {
		for name, change := range map[string]func(path string) error{
			"gone":    os.Remove,
			"shorter": func(path string) error { return os.Truncate(path, 2) },
		} {
			e := startWith(t, startOpts{policy: vfs.ConflictRename, mount: func(o *vfs.MountOptions) { o.AtomicUploads = atomic }})
			c := e.sftp(t)
			path := filepath.Join(e.share, "a.txt")
			if fi, err := c.Lstat("/a.txt"); err != nil || fi.Size() != int64(len("original content")) {
				t.Fatalf("LSTAT = %v, %v", fi, err)
			}
			if err := change(path); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			f, err := c.OpenFile("/a.txt", os.O_WRONLY|os.O_CREATE)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); statusCode(err) != 4 {
				t.Errorf("%s: CLOSE: %v", name, err)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("%s: the file has %q", name, after)
			}
			if _, err := os.Lstat(path); (err != nil) != (name == "gone") {
				t.Errorf("%s: %v", name, err)
			}
			want := []map[string]any{
				{"event": "fs.denied", "op": "fs.upload", "path": "/a.txt", "reason": "the file ends before the place where this upload goes on; resume it again", "result": "denied"},
				{"event": "fs.upload", "path": "/a.txt", "final_path": "/a.txt", "conflict": "none", "bytes": 0.0, "result": "denied"},
			}
			if got := eventsOf(t, e, "fs.denied", "fs.upload"); !slices.EqualFunc(got, want, maps.Equal) {
				t.Errorf("%s, atomic %v: events %v, want %v", name, atomic, got, want)
			}
			checkSchema(t, auditLines(t, e.auditLog.String()))
		}
	}
}

// Two uploads of one name on one connection each know their own file, and
// the client that renames the name means the later one.
func TestTwoUploadsOfOneName(t *testing.T) {
	e := start(t, vfs.ConflictRename, false)
	c := e.sftp(t)
	var files []*sftp.File
	for range 2 {
		f, err := c.OpenFile("/a.txt", os.O_WRONLY|os.O_CREATE)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	for i, f := range files {
		if _, err := f.WriteAt([]byte(strings.Repeat("x", 5*(i+1))), 0); err != nil {
			t.Fatal(err)
		}
	}
	for i, f := range files {
		if fi, err := f.Stat(); err != nil || fi.Size() != int64(5*(i+1)) {
			t.Errorf("upload %d: FSTAT = %v, %v", i+1, fi, err)
		}
		if err := f.Truncate(int64(4 * (i + 1))); err != nil {
			t.Errorf("upload %d: FSETSTAT: %v", i+1, err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	if err := c.Rename("/a.txt", "/b.txt"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.txt": "original content", "a (1).txt": "xxxx", "b.txt": "xxxxxxxx"} {
		if got := readFile(t, filepath.Join(e.share, name)); got != want {
			t.Errorf("%s = %q; want %q", name, got, want)
		}
	}
	if got := eventsOf(t, e, "fs.rename"); len(got) != 1 || got[0]["path"] != "/a.txt" || got[0]["actual_path"] != "/a (2).txt" {
		t.Errorf("fs.rename = %v", got)
	}
}

// The audit log names the file that was changed when the client named another
// one: an upload that went to another name is emptied through its handle,
// gets its times by the name that was asked for, and is removed by that once
// it has failed.
func TestActualPaths(t *testing.T) {
	e := startWith(t, startOpts{policy: vfs.ConflictRename, mount: func(o *vfs.MountOptions) { o.MaxFileSize = 32 }})
	c := e.sftp(t)
	f, err := c.OpenFile("/a.txt", os.O_WRONLY|os.O_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 33), 0); statusCode(err) != 4 {
		t.Errorf("a file too large: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := c.Chtimes("/a.txt", now, now); err != nil {
		t.Fatal(err)
	}
	if err := c.Remove("/a.txt"); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(e.share); err != nil || len(entries) != 1 || readFile(t, filepath.Join(e.share, "a.txt")) != "original content" {
		t.Errorf("files %v, %v", entries, err)
	}
	const copied = "/a (1).txt"
	want := []map[string]any{
		{"event": "fs.setstat", "path": "/a.txt", "actual_path": copied, "result": "ok"},
		{"event": "fs.setstat", "path": "/a.txt", "actual_path": copied, "result": "ok"},
		{"event": "fs.remove", "path": "/a.txt", "actual_path": copied, "result": "ok"},
	}
	if got := eventsOf(t, e, "fs.setstat", "fs.remove"); !slices.EqualFunc(got, want, maps.Equal) {
		t.Errorf("events %v, want %v", got, want)
	}
	checkSchema(t, auditLines(t, e.auditLog.String()))
}

// What a client opens for reading and writing it can only write: pkg/sftp
// would carry out a READ as a WRITE of zeros over what is there.
func TestReadFromUpload(t *testing.T) {
	for _, policy := range []vfs.ConflictPolicy{vfs.ConflictOverwrite, vfs.ConflictRename} {
		for _, flags := range []int{os.O_RDWR, os.O_RDWR | os.O_CREATE, os.O_RDWR | os.O_APPEND} {
			e := start(t, policy, false)
			c := e.sftp(t)
			writeRemote(t, c, "/mine", "0123456789")
			f, err := c.OpenFile("/mine", flags)
			if err != nil {
				if policy == vfs.ConflictOverwrite || flags&os.O_CREATE != 0 {
					t.Errorf("%s, flags %#x: %v", policy, flags, err)
				}
				continue
			}
			for range 2 { // before a write and after it
				if n, err := f.ReadAt(make([]byte, 4), 2); n != 0 || statusCode(err) != 4 {
					t.Errorf("%s, flags %#x: ReadAt = %d, %v", policy, flags, n, err)
				}
				if got := readFile(t, filepath.Join(e.share, "mine")); !strings.HasPrefix(got, "0123456789") {
					t.Errorf("%s, flags %#x: the file has %q", policy, flags, got)
				}
				if _, err := f.WriteAt([]byte("ab"), 10); err != nil {
					t.Errorf("%s, flags %#x: WriteAt: %v", policy, flags, err)
				}
			}
			if err := f.Close(); err != nil {
				t.Error(err)
			}
			if got := readFile(t, filepath.Join(e.share, "mine")); got != "0123456789ab" {
				t.Errorf("%s, flags %#x: the file has %q", policy, flags, got)
			}
		}
	}
}
