// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// contents returns the files below dir with what is in them.
func contents(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if strings.HasPrefix(rel, ".versions") {
			rel = ".versions/…" // named after the time
		}
		files[filepath.ToSlash(rel)] = readFile(t, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A client that opens an existing file with WRITE|CREAT and sends the whole
// file gets what one that opens it with TRUNC gets, and one that goes on at
// the end of the file what one gets that opens it with APPEND: under every
// policy, and also for the rename that follows. Nothing else is in the
// directory afterwards, least of all a file with a gap.
func TestFirstWriteDecides(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const old, whole, rest = "the first part", "all of the newer version", ", the end"
	type outcome struct {
		err, moveErr   error
		path, conflict string
		start          int64
		files          map[string]string
	}
	run := func(t *testing.T, opts MountOptions, perm, whose string, fl OpenFlags, data string, off int64) (o outcome) {
		t.Helper()
		dir := t.TempDir()
		tbl := inbox(t, dir, opts)
		s := as(t, tbl, "alice", perm)
		switch whose {
		case "piece":
			mustWrite(t, filepath.Join(dir, "f"), old)
			f, err := os.OpenFile(filepath.Join(dir, "f"), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := setxattr(f, unfinishedAttr, mark{user: "alice", size: int64(len(old))}.String()); err != nil {
				t.Fatal(err)
			}
			f.Close()
		default:
			mustWrite(t, filepath.Join(dir, "f"), old)
		}
		h, err := s.OpenWrite("f", fl)
		o.err = err
		if err == nil {
			for i := range data { // byte by byte: only the first write decides
				if _, err := h.WriteAt([]byte(data[i:i+1]), off+int64(i)); err != nil {
					o.err = cmp.Or(o.err, err)
				}
			}
			o.err = cmp.Or(o.err, h.Close(false))
			o.path, o.conflict = h.Path(), h.Conflict()
			o.start, _ = h.StartOffset()
		}
		if o.err == nil {
			_, o.moveErr = s.Move("f", "g", true)
		}
		o.files = contents(t, dir)
		return o
	}
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictReject, ConflictOverwrite, ConflictVersion} {
		for _, atomic := range []bool{false, true} {
			for _, resume := range []ResumeMode{ResumeOwn, ResumeAppendOnly, ResumeOff} {
				for _, perm := range []string{"upload", "list,write,overwrite,rename"} {
					for _, whose := range []string{"piece", "another's"} {
						for _, sent := range []string{"whole", "rest"} {
							t.Run(fmt.Sprintf("%s atomic=%v resume=%s %s %s %s", policy, atomic, resume, perm, whose, sent), func(t *testing.T) {
								t.Parallel()
								opts := DefaultMountOptions()
								opts.OnConflict, opts.AtomicUploads, opts.Resume = policy, atomic, resume
								told, data, off, want := put, whole, int64(0), whole
								if sent == "rest" {
									told, data, off, want = reput, rest, int64(len(old)), old+rest
									if policy == ConflictOverwrite && strings.Contains(perm, "overwrite") {
										told = writeOff // it may write in place
									}
								}
								ref := run(t, opts, perm, whose, told, data, off)
								got := run(t, opts, perm, whose, winscpResume, data, off)
								if (got.err == nil) != (ref.err == nil) {
									t.Errorf("error %v, want %v", got.err, ref.err)
								} else if got.err != nil && got.err.Error() != ref.err.Error() {
									// Refused by the OPEN, which gives the policy's reason.
									if anew := run(t, opts, perm, whose, put, whole, 0); anew.err == nil || got.err.Error() != anew.err.Error() {
										t.Errorf("error %v, want %v or %v", got.err, ref.err, anew.err)
									}
								}
								if got.err == nil && (got.path != ref.path || got.conflict != ref.conflict || got.start != ref.start) {
									t.Errorf("went to %s (%s, from %d), want %s (%s, from %d)", got.path, got.conflict, got.start, ref.path, ref.conflict, ref.start)
								}
								if (got.moveErr == nil) != (ref.moveErr == nil) {
									t.Errorf("rename: %v, want %v", got.moveErr, ref.moveErr)
								}
								if !maps.Equal(got.files, ref.files) {
									t.Errorf("files %q, want %q", got.files, ref.files)
								}
								if got.err == nil && got.moveErr == nil && got.files["g"] != want {
									t.Errorf("the renamed file has %q, want %q", got.files["g"], want)
								}
								if got.err != nil && (len(got.files) != 1 || got.files["f"] != old) {
									t.Errorf("a refused upload left %q", got.files)
								}
							})
						}
					}
				}
			}
		}
	}
}

// undecidedOn opens a.txt, "original" and another user's, with WRITE|CREAT
// for a user who may resume every file.
func undecidedOn(t *testing.T) (*Session, *WriteHandle, string) {
	t.Helper()
	s, _, dir := partner(t, anyFile())
	h, err := s.OpenWrite("/a.txt", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(true) })
	return s, h, dir
}

// A write behind the end of the file would leave a gap, and one in front of
// it change what is there. It is refused, and so is all that follows: the
// client counts on bytes that are not there, and the file that it means is
// none of its own.
func TestFirstWriteElsewhere(t *testing.T) {
	t.Parallel()
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	for first, want := range map[int64]error{9: ErrPastEnd, 3: ErrImmutable} {
		s, h, dir := undecidedOn(t)
		for i, off := range []int64{first, 8, 0} {
			if _, err := h.WriteAt([]byte("x"), off); !errors.Is(err, want) || Repeated(err) != (i > 0) {
				t.Errorf("first at %d, write at %d: %v, repeated %v", first, off, err, Repeated(err))
			}
		}
		for _, a := range []Attrs{{Size: 20, HasSize: true}, {Atime: when, Mtime: when, HasTimes: true}} {
			if err := s.Setstat("/a.txt", a); !errors.Is(err, want) || !Repeated(err) {
				t.Errorf("first at %d, setstat %+v: %v", first, a, err)
			}
		}
		if h.Idle() {
			t.Errorf("first at %d: a refused upload is idle", first)
		}
		if err := h.Close(false); !errors.Is(err, want) {
			t.Errorf("first at %d, close: %v", first, err)
		}
		if got := contents(t, dir); len(got) != 1 || got["a.txt"] != "original" {
			t.Errorf("first at %d: files %q", first, got)
		}
		if fi, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil || fi.ModTime().Equal(when) {
			t.Errorf("first at %d: %v, %v", first, fi, err)
		}
		// Nobody has the file open any more.
		if h, err := s.OpenWrite("/a.txt", reput); err != nil {
			t.Errorf("a resume afterwards: %v", err)
		} else if err := h.Close(false); err != nil {
			t.Error(err)
		}
	}
}

// Before the first write the file is as it was, for everybody, and a client
// that closes it then has sent nothing.
func TestUndecidedChangesNothing(t *testing.T) {
	t.Parallel()
	s, h, dir := undecidedOn(t)
	h.Follow(func(p string) { t.Errorf("decided: %s", p) })
	if n, err := h.WriteAt(nil, 3); n != 0 || err != nil {
		t.Errorf("empty write = %d, %v", n, err)
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != 8 {
		t.Errorf("Stat = %v, %v", fi, err)
	}
	if err := s.Setstat("/a.txt", Attrs{Size: 8, HasSize: true}); err != nil { // no change
		t.Errorf("truncation to the size it has: %v", err)
	}
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := s.Setstat("/a.txt", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil { // of what it is about to send
		t.Errorf("times: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil || fi.ModTime().Equal(when) {
		t.Errorf("times were set: %v, %v", fi, err)
	}
	other := as(t, s.t, "bob", "upload")
	if b, err := other.OpenWrite("/a.txt", reput); err != nil {
		t.Errorf("another user's resume: %v", err)
	} else if err := b.Close(false); err != nil {
		t.Error(err)
	}
	if !h.Idle() || h.Written() != 0 || h.Refused() || h.Failed() || h.Version() != "" || h.Conflict() != ConflictNone || h.Path() != "/a.txt" {
		t.Errorf("written %d, refused %v, failed %v, version %q, conflict %q, path %q", h.Written(), h.Refused(), h.Failed(), h.Version(), h.Conflict(), h.Path())
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if h.Fresh() {
		t.Error("an upload that sent nothing is news for hooks")
	}
	if _, err := h.WriteAt([]byte("x"), 0); !errors.Is(err, os.ErrClosed) {
		t.Errorf("a write after the close: %v", err)
	}
	if got := contents(t, dir); len(got) != 1 || got["a.txt"] != "original" {
		t.Errorf("files %q", got)
	}
	if err := s.Setstat("/a.txt", Attrs{Size: 8, HasSize: true}); !errors.Is(err, ErrDenied) {
		t.Errorf("a truncation after the close: %v", err)
	}
}

// OpenSSH scp truncates at the end, also a file that is empty. A truncation
// that comes first begins an upload from the beginning of the file, and only
// a write at the beginning may follow.
func TestTruncationDecides(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		size, off int64 // off < 0: no write
		want      map[string]string
		err       error
	}{
		"empty":         {0, -1, map[string]string{"a.txt": "original", "a (1).txt": ""}, nil},
		"then whole":    {0, 0, map[string]string{"a.txt": "original", "a (1).txt": "data and more"}, nil},
		"size, whole":   {4, 0, map[string]string{"a.txt": "original", "a (1).txt": "data and more"}, nil},
		"cut to resume": {4, 4, map[string]string{"a.txt": "original"}, ErrPastEnd},
		"grown":         {12, 8, map[string]string{"a.txt": "original"}, ErrPastEnd},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, h, dir := undecidedOn(t)
			var at []string
			h.Follow(func(p string) { at = append(at, p) })
			if err := s.Setstat("/a.txt", Attrs{Size: tt.size, HasSize: true}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(at, []string{"/a (1).txt"}) || h.Path() != "/a (1).txt" {
				t.Errorf("decided for %q, path %s", at, h.Path())
			}
			if tt.off >= 0 {
				for i, data := range []string{"data", " and more"} {
					if _, err := h.WriteAt([]byte(data), tt.off+int64(4*i)); !errors.Is(err, tt.err) {
						t.Errorf("write %d from %d: %v, want %v", i, tt.off, err, tt.err)
					}
				}
			}
			if err := h.Close(false); !errors.Is(err, tt.err) {
				t.Errorf("close: %v, want %v", err, tt.err)
			}
			if got := contents(t, dir); !maps.Equal(got, tt.want) {
				t.Errorf("files %q, want %q", got, tt.want)
			}
		})
	}
}

// A client that sets the size of a file that is there, and sends nothing,
// wants that file changed: it gets no new one of zeros instead, and is told.
func TestTruncationAlone(t *testing.T) {
	t.Parallel()
	for _, atomic := range []bool{false, true} {
		for _, size := range []int64{4, 12} {
			for _, aborted := range []bool{false, true} {
				dir := t.TempDir()
				mustWrite(t, filepath.Join(dir, "a.txt"), "original")
				opts := DefaultMountOptions()
				opts.AtomicUploads = atomic
				s := as(t, inbox(t, dir, opts), "alice", "upload")
				h, err := s.OpenWrite("/a.txt", winscpResume)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Setstat("/a.txt", Attrs{Size: size, HasSize: true}); err != nil {
					t.Fatal(err)
				}
				if err := h.Close(aborted); !errors.Is(err, ErrImmutable) {
					t.Errorf("atomic %v, size %d, aborted %v: close: %v", atomic, size, aborted, err)
				}
				if got := contents(t, dir); len(got) != 1 || got["a.txt"] != "original" {
					t.Errorf("atomic %v, size %d, aborted %v: files %q", atomic, size, aborted, got)
				}
			}
		}
	}
}

// Many programs send an empty file to say that something is done. It is an
// upload also when an empty file has the name already: scp opens that without
// TRUNC and only sets the size, which it has.
func TestEmptyFileAgain(t *testing.T) {
	t.Parallel()
	for policy, want := range map[ConflictPolicy]map[string]string{
		ConflictRename:  {"done.flag": "", "done (1).flag": ""},
		ConflictVersion: {"done.flag": "", ".versions/…": ""},
	} {
		dir := t.TempDir()
		opts := DefaultMountOptions()
		opts.OnConflict = policy
		s := as(t, inbox(t, dir, opts), "alice", "full")
		mustWrite(t, filepath.Join(dir, "done.flag"), "")
		h, err := s.OpenWrite("/done.flag", winscpResume)
		if err != nil {
			t.Fatal(err)
		}
		var at []string
		h.Follow(func(p string) { at = append(at, p) })
		if err := s.Setstat("/done.flag", Attrs{HasSize: true}); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(false); err != nil || !h.Fresh() || h.Idle() || len(at) != 1 || at[0] != h.Path() {
			t.Errorf("%s: %v, fresh %v, decided for %q, went to %s", policy, err, h.Fresh(), at, h.Path())
		}
		wantFiles(t, dir, want)
	}
}

// A first write that panics began nothing, and neither do those after it.
func TestFirstWritePanics(t *testing.T) {
	t.Parallel()
	s, h, dir := undecidedOn(t)
	s.t.now = func() time.Time { panic("test") }
	panics(t, func() { _, _ = h.WriteAt([]byte("data"), 0) })
	s.t.now = time.Now
	if _, err := h.WriteAt([]byte("more"), 4); !errors.Is(err, errWriteFailed) {
		t.Errorf("the next write: %v", err)
	}
	if err := h.Close(false); !errors.Is(err, errWriteFailed) {
		t.Errorf("close: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "original" {
		t.Errorf("a.txt = %q", got)
	}
}

// The session tells an upload which write it did not carry out: that counts
// for the file that the first write chose.
func TestDecidedUploadLoses(t *testing.T) {
	t.Parallel()
	s, h, dir := undecidedOn(t)
	for _, off := range []int64{0, 4, 12} {
		if _, err := h.WriteAt([]byte("data"), off); err != nil {
			t.Fatal(err)
		}
	}
	h.Lose(8)
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, dir, map[string]string{"a.txt": "original", "a (1).txt": "datadata"})
	resumes(t, s, "/a (1).txt", "what is whole", nil)
}

// Size and times in one request reach the file that the truncation chose.
func TestTruncationWithTimes(t *testing.T) {
	t.Parallel()
	s, h, dir := undecidedOn(t)
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := s.Setstat("/a.txt", Attrs{Size: 0, HasSize: true, Atime: when, Mtime: when, HasTimes: true}); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "a (1).txt")); err != nil || !fi.ModTime().Equal(when) {
		t.Errorf("the copy: %v, %v", fi, err)
	}
}

// Once decided, everything goes to the file the first write chose, whichever
// goroutine asks.
func TestDecidedUpload(t *testing.T) {
	t.Parallel()
	s, h, dir := undecidedOn(t)
	var at []string
	h.Follow(func(p string) { at = append(at, p) })
	if _, err := h.WriteAt([]byte("0"), 0); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	for i := range int64(9) {
		go func() {
			_, err := h.WriteAt([]byte{'1' + byte(i)}, i+1)
			done <- err
		}()
	}
	for range 9 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != 10 {
		t.Errorf("Stat of the name that was asked for: %v, %v", fi, err)
	}
	if !slices.Equal(at, []string{"/a (1).txt"}) || h.Path() != "/a (1).txt" || h.Conflict() != ConflictRenamed || h.Written() != 10 || !h.Fresh() {
		t.Errorf("decided for %q: path %s, conflict %s, %d bytes, fresh %v", at, h.Path(), h.Conflict(), h.Written(), h.Fresh())
	}
	if err := s.Setstat("/a (1).txt", Attrs{Size: 6, HasSize: true}); err != nil { // scp, on its handle
		t.Errorf("truncation at the end: %v", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if w := h.Located(); w.HostPath != filepath.Join(dir, "a (1).txt") || w.Info == nil {
		t.Errorf("Located = %+v", w)
	}
	if got := contents(t, dir); got["a.txt"] != "original" || got["a (1).txt"] != "012345" {
		t.Errorf("files %q", got)
	}
}

// What the first write asks for can be refused, while the OPEN could not
// tell; what can never be right is refused at once.
func TestUndecidedRefusals(t *testing.T) {
	t.Parallel()
	needMarks(t)
	reject := DefaultMountOptions()
	reject.OnConflict = ConflictReject
	s, _, dir := partner(t, reject)
	if _, err := s.OpenWrite("/a.txt", winscpResume); !errors.Is(err, ErrConflict) {
		t.Errorf("reject, another's file: %v", err)
	}
	piece(t, s, "/p", "part")
	h, err := s.OpenWrite("/p", winscpResume)
	if err != nil {
		t.Fatalf("reject, the user's piece: %v", err)
	}
	if _, err := h.WriteAt([]byte("anew"), 0); !errors.Is(err, ErrConflict) {
		t.Errorf("reject, sent again: %v", err)
	}
	if err := h.Close(false); !errors.Is(err, ErrConflict) {
		t.Errorf("reject, close: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "p")); got != "part" {
		t.Errorf("p = %q", got)
	}

	// The upload that broke off still runs here: it cannot be continued yet,
	// but sent again.
	s, _, dir = partner(t, DefaultMountOptions())
	running := killed(t, s, "/r", "part")
	busy, err := s.OpenWrite("/r", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := busy.WriteAt([]byte("ial"), 4); !errors.Is(err, ErrBusy) {
		t.Errorf("a file that is being written: %v", err)
	}
	if err := busy.Close(false); !errors.Is(err, ErrBusy) {
		t.Errorf("closing it: %v", err)
	}
	again, err := upload(t, s, "/r", winscpResume, "whole")
	if err != nil || again.Path() != "/r (1)" {
		t.Errorf("sent again: %v, %v", again, err)
	}
	if err := running.Close(true); err != nil {
		t.Error(err)
	}

	// A file that is removed before the first write cannot be continued.
	gone, err := s.OpenWrite("/a.txt", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := gone.WriteAt([]byte("x"), 8); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file that is gone: %v", err)
	}
	if err := gone.Close(false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("closing it: %v", err)
	}

	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenWrite("/sub", winscpResume); !errors.Is(err, ErrIsDir) {
		t.Errorf("a directory: %v", err)
	}
	version := DefaultMountOptions()
	version.OnConflict = ConflictVersion
	s, _, dir = partner(t, version)
	symlink(t, "a.txt", filepath.Join(dir, "l"))
	if _, err := s.OpenWrite("/l", winscpResume); err == nil {
		t.Error("version: a symlink was opened")
	}
}

// A new connection continues the copy that an upload went to, through the
// stat redirect that told it the copy's size, and its rename takes the copy.
func TestUndecidedThroughRedirect(t *testing.T) {
	t.Parallel()
	for _, original := range []bool{true, false} { // whether the file whose name was taken is still there
		s, tbl, dir := partner(t, DefaultMountOptions())
		if h := piece(t, s, "/a.txt", "the new"); h.Path() != "/a (1).txt" {
			t.Fatalf("went to %s", h.Path())
		}
		if !original {
			if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
				t.Fatal(err)
			}
		}
		s = as(t, tbl, "partner", "upload")
		listNames(t, s, "/") // before it opens the file
		fi, err := s.Lstat("/a.txt")
		if err != nil || fi.Size() != 7 {
			t.Fatalf("Lstat = %v, %v", fi, err)
		}
		h, err := s.OpenWrite("/a.txt", winscpResume)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte(" one"), fi.Size()); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(false); err != nil || h.Path() != "/a (1).txt" {
			t.Fatalf("resumed %s: %v", h.Path(), err)
		}
		m, err := s.Move("/a.txt", "/b.txt", true)
		if err != nil || !m.Uploaded || m.Actual != "/a (1).txt" {
			t.Errorf("Move = %+v, %v", m, err)
		}
		want := map[string]string{"b.txt": "the new one"}
		if original {
			want["a.txt"] = "original"
		}
		if got := contents(t, dir); !maps.Equal(got, want) {
			t.Errorf("files %q, want %q", got, want)
		}
	}
	// A client that finds nothing to send closes the copy and renames it, too.
	s, tbl, dir := partner(t, DefaultMountOptions())
	piece(t, s, "/a.txt", "the new one")
	s = as(t, tbl, "partner", "upload")
	listNames(t, s, "/")
	h, err := s.OpenWrite("/a.txt", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move("/a.txt", "/b.txt", true); err != nil {
		t.Error(err)
	}
	if got := readFile(t, filepath.Join(dir, "b.txt")); got != "the new one" {
		t.Errorf("b.txt = %q", got)
	}
}
