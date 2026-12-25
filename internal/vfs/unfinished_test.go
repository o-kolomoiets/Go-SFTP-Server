// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
)

// needMarks skips a test where temporary directories have no extended
// attributes: on Windows, and on a tmpfs before Linux 6.6. CI's Linux and
// macOS cells have them.
func needMarks(t *testing.T) {
	t.Helper()
	if err := tryMark(t); err != nil {
		t.Skipf("no extended attributes: %v", err)
	}
}

func tryMark(t *testing.T) error {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = setxattr(f, unfinishedAttr, "x")
	if err != nil && (os.Getenv("GOSFTPD_TEST_REQUIRE_SANDBOX") != "" || runtime.GOOS == "darwin") {
		t.Fatalf("no extended attributes: %v", err)
	}
	return err
}

// longName is the name of a user that does not fit into a mark, so that their
// files have none, as on a file system without extended attributes.
var longName = strings.Repeat("u", 255)

// markOf returns the mark of the file at path, the zero mark if it has none.
func markOf(t *testing.T, path string) mark {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, _ := markOn(f)
	return m
}

// killed uploads data to vp up to a point where the upload has marked the
// file, and leaves it open, as a gosftpd that is killed does: what comes
// after belongs into another table.
func killed(t *testing.T, s *Session, vp, data string) *WriteHandle {
	t.Helper()
	h, err := s.OpenWrite(vp, put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	h.markDue.Store(0) // the upload has run for a while
	if _, err := h.WriteAt([]byte(data), 0); err != nil {
		t.Fatal(err)
	}
	return h
}

// nextTick waits until a change of a file in dir gets another change time
// than one before the call: file systems and kernels before Linux 6.13
// stamp files with a clock that moves every few milliseconds, or every
// second.
func nextTick(t *testing.T, dir string) {
	t.Helper()
	f, err := os.CreateTemp(dir, "tick")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	first, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(time.Millisecond) {
		if _, err := f.WriteString("."); err != nil {
			t.Fatal(err)
		}
		if fi, err := f.Stat(); err == nil && ctime(fi) != ctime(first) || runtime.GOOS == "windows" {
			return
		}
	}
	t.Fatal("the change time of a file never moved")
}

// piece uploads data to vp and breaks off.
func piece(t *testing.T, s *Session, vp, data string) *WriteHandle {
	t.Helper()
	h, err := s.OpenWrite(vp, put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte(data), 0); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	return h
}

// inbox opens a table of one mount on dir, as a gosftpd that starts does.
func inbox(t *testing.T, dir string, opts MountOptions) *Table {
	t.Helper()
	tbl, err := Open([]MountSpec{{Name: "inbox", Path: dir, Options: opts}}, Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tbl.Close() })
	return tbl
}

func as(t *testing.T, tbl *Table, user, perm string) *Session {
	t.Helper()
	return session(t, tbl, user, []Grant{{Mount: "inbox", Perm: mustPerm(t, perm)}})
}

// resumes checks that s may append to vp when want is nil, and is refused
// with want otherwise, whichever way the client opens the file.
func resumes(t *testing.T, s *Session, vp, what string, want error) {
	t.Helper()
	for _, fl := range []OpenFlags{reput, writeOff} {
		h, err := s.OpenWrite(vp, fl)
		if !errors.Is(err, want) {
			t.Errorf("%s: resuming %s with %+v: %v, want %v", what, vp, fl, err, want)
		}
		if err != nil {
			continue
		}
		if off, ok := h.StartOffset(); !ok || off == 0 {
			t.Errorf("%s: resuming %s with %+v: from %d, guarded %v", what, vp, fl, off, ok)
		}
		if err := h.Close(false); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Under resume = "own" users continue their own unfinished uploads and
// nothing else, whatever becomes of an upload over an existing file (D6).
func TestResumeOwn(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictReject, ConflictVersion, ConflictOverwrite} {
		t.Run(string(policy), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "host.txt"), "put there by the host")
			opts := DefaultMountOptions()
			opts.OnConflict = policy
			tbl := inbox(t, dir, opts)
			now := time.Now()
			tbl.now = func() time.Time { return now }
			alice, bob := as(t, tbl, "alice", "upload"), as(t, tbl, "bob", "upload")
			piece(t, alice, "cut.bin", "piece")
			if _, err := upload(t, alice, "whole.bin", put, "whole"); err != nil {
				t.Fatal(err)
			}

			resumes(t, alice, "host.txt", "a file of the host", ErrNotOwnUpload)
			resumes(t, bob, "cut.bin", "another user's piece", ErrNotOwnUpload)
			resumes(t, bob, "whole.bin", "another user's file", ErrNotOwnUpload)
			resumes(t, alice, "cut.bin", "one's own piece", nil)
			resumes(t, alice, "whole.bin", "one's own file, which may be a cancelled upload", nil)

			now = now.Add(OwnTTL + time.Second)
			resumes(t, alice, "cut.bin", "one's own piece after an hour", nil)
			resumes(t, alice, "whole.bin", "one's own file after an hour", ErrNotOwnUpload)

			later := inbox(t, dir, opts)
			alice, bob = as(t, later, "alice", "upload"), as(t, later, "bob", "upload")
			resumes(t, bob, "cut.bin", "another user's piece after a restart", ErrNotOwnUpload)
			resumes(t, alice, "cut.bin", "one's own piece after a restart", nil)
			resumes(t, alice, "whole.bin", "one's own file after a restart", ErrNotOwnUpload)

			h, err := alice.OpenWrite("cut.bin", reput)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte(" and the rest"), 5); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(false); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, filepath.Join(dir, "cut.bin")); got != "piece and the rest" {
				t.Errorf("cut.bin = %q", got)
			}
			// It is the user's again, as after an upload without a break.
			if m, err := alice.Move("cut.bin", "moved.bin", true); err != nil || !m.Uploaded {
				t.Errorf("renaming the finished file: %+v, %v", m, err)
			}
			if again := as(t, inbox(t, dir, opts), "alice", "upload"); again != nil {
				resumes(t, again, "moved.bin", "a piece that was finished", ErrNotOwnUpload)
			}
			for name, want := range map[string]string{"host.txt": "put there by the host", "whole.bin": "whole"} {
				if got := readFile(t, filepath.Join(dir, name)); got != want {
					t.Errorf("%s = %q", name, got)
				}
			}
		})
	}
}

// Whoever could replace a file may continue it as well, whosever it is; but
// an APPEND leaves the bytes that are there alone.
func TestResumeOwnReplacing(t *testing.T) {
	t.Parallel()
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.txt"), "original")
	tbl := inbox(t, dir, opts)
	resumes(t, as(t, tbl, "partner", "upload"), "a.txt", "without the overwrite permission", ErrNotOwnUpload)
	s := as(t, tbl, "alice", "readwrite")
	for _, fl := range []OpenFlags{reput, writeOff} {
		h, err := s.OpenWrite("a.txt", fl)
		if err != nil {
			t.Fatalf("%+v: %v", fl, err)
		}
		if _, guarded := h.StartOffset(); guarded != fl.Append {
			t.Errorf("%+v: guarded = %v", fl, guarded)
		}
		_ = h.Close(false)
	}
	// The permission alone is not enough: this mount keeps what is there.
	opts.OnConflict = ConflictRename
	resumes(t, as(t, inbox(t, dir, opts), "alice", "full"), "a.txt", "under rename", ErrNotOwnUpload)
}

// A name whose latest upload went elsewhere, to a copy or to a temporary
// file that is gone, holds an older file: the end of the new one does not
// belong there.
func TestResumeOwnOlderFile(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion} {
		dir := t.TempDir()
		opts := DefaultMountOptions()
		opts.OnConflict = policy
		tbl := inbox(t, dir, opts)
		now := time.Now()
		tbl.now = func() time.Time { return now }
		s := as(t, tbl, "alice", "upload")
		if _, err := upload(t, s, "a.txt", put, "version 1"); err != nil {
			t.Fatal(err)
		}
		when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
		piece(t, s, "a.txt", "version 2, up to he")
		now = now.Add(RedirectTTL + time.Second)
		resumes(t, s, "a.txt", string(policy), ErrNotOwnUpload)
		if err := s.Setstat("a.txt", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil {
			t.Fatal(err)
		}
		resumes(t, s, "a.txt", string(policy)+", after its times were set", ErrNotOwnUpload)
		if policy == ConflictRename {
			resumes(t, s, "a (1).txt", "the copy by its own name", nil)
		}
		listNames(t, s, "/") // both files: now a.txt means the older one
		if _, err := s.Move("a.txt", "b.txt", true); err != nil {
			t.Fatal(err)
		}
		resumes(t, s, "b.txt", "a whole file, under a name that had no other upload", ErrNotOwnUpload)
		if got := readFile(t, filepath.Join(dir, "b.txt")); got != "version 1" {
			t.Errorf("%s: b.txt = %q", policy, got)
		}
	}
}

// So does a name whose latest upload went elsewhere hold an older piece,
// however the client made that upload, and also when the older one still
// runs, as after a broken connection that has not ended here yet.
func TestResumeOwnOlderPiece(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion} {
		for _, byTemp := range []bool{false, true} { // the second upload arrives whole, under a temporary name
			if byTemp && policy == ConflictVersion {
				continue // the newer file is in place
			}
			for _, tt := range []struct {
				user   string // with a name that fits into a mark, or not
				ending bool   // the first upload ends after the second began
			}{{"alice", false}, {"alice", true}, {longName, false}, {longName, true}} {
				what := fmt.Sprintf("%s, again by a temporary name %v, by %s", policy, byTemp, tt.user[:5])
				dir := t.TempDir()
				opts := DefaultMountOptions()
				opts.OnConflict = policy
				tbl := inbox(t, dir, opts)
				now := time.Now()
				tbl.now = func() time.Time { return now }
				s := as(t, tbl, tt.user, "upload")
				first := piece
				if tt.ending {
					first = killed
				}
				h := first(t, s, "a.bin", "version 1")
				if s2 := as(t, tbl, tt.user, "upload"); byTemp {
					if _, err := upload(t, s2, ".a.tmp", put, "version 2, all of it"); err != nil {
						t.Fatal(err)
					}
					if _, err := s2.Move(".a.tmp", "a.bin", true); err != nil {
						t.Fatal(err)
					}
				} else {
					piece(t, s2, "a.bin", "version 2, up to he")
				}
				if tt.ending {
					what += ", while the older upload ran"
					if err := h.Close(true); err != nil {
						t.Fatal(err)
					}
				}
				now = now.Add(RedirectTTL + time.Second)
				resumes(t, s, "a.bin", what, ErrNotOwnUpload)
				resumes(t, as(t, inbox(t, dir, opts), tt.user, "upload"), "a.bin", what+", after a restart", ErrNotOwnUpload)
				if got := markOf(t, filepath.Join(dir, "a.bin")); got.user != "" && !got.noResume {
					t.Errorf("%s: marked as %+v", what, got)
				}
				if byTemp { // the name means the whole file first
					if m, err := s.Move("a.bin", "c.bin", true); err != nil || m.Actual != "/a (1).bin" {
						t.Errorf("%s: renaming the whole file: %+v, %v", what, m, err)
					}
				}
				// It is still the user's own to rename, and goes on under its new name.
				if _, err := s.Move("a.bin", "b.bin", true); err != nil {
					t.Errorf("%s: renaming the older piece: %v", what, err)
				}
				resumes(t, s, "b.bin", what+", under another name", nil)
				if got := readFile(t, filepath.Join(dir, "b.bin")); got != "version 1" {
					t.Errorf("%s: the older piece is %q", what, got)
				}
			}
		}
	}
}

// The latest upload to a name counts, not that some upload went elsewhere:
// an atomic upload finds the name taken only when it ends.
func TestResumeOwnTakenMeanwhile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	s := as(t, inbox(t, dir, opts), "alice", "upload")
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	opts.AtomicUploads = false
	other := as(t, inbox(t, dir, opts), "alice", "upload")
	piece(t, other, "a.bin", "version 1")
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if h.Path() == "/a.bin" {
		t.Fatal("the upload took the name of the piece")
	}
	if got := markOf(t, filepath.Join(dir, "a.bin")); got.user != "" && !got.noResume {
		t.Errorf("the piece is still marked as %+v", got)
	}
}

// A program on the host that writes into a piece makes it the host's file:
// the user must not add to it, neither at once nor after a restart.
func TestResumeOwnChangedByHost(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, tt := range []struct {
		name   string
		change func(path string) error
	}{
		{"written anew", func(path string) error { return os.WriteFile(path, []byte("the whole file"), 0o600) }},
		{"cut", func(path string) error { return os.Truncate(path, 2) }},
		{"written to long after", func(path string) error {
			later := time.Now().Add(2 * markFits)
			return os.Chtimes(path, later, later)
		}},
	} {
		for _, crash := range []bool{false, true} {
			if crash != (tt.name == "written to long after") {
				continue // a killed upload could not say how large its file is
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "a.bin")
			tbl := inbox(t, dir, DefaultMountOptions())
			s := as(t, tbl, "alice", "upload")
			if crash {
				killed(t, s, "a.bin", "piece")
				s = as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
				resumes(t, s, "a.bin", "as the crash left it", nil)
			} else {
				piece(t, s, "a.bin", "piece")
			}
			nextTick(t, t.TempDir())
			if err := tt.change(path); err != nil {
				t.Fatal(err)
			}
			resumes(t, as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload"), "a.bin", tt.name+", after a restart", ErrNotOwnUpload)
			if !crash {
				resumes(t, s, "a.bin", tt.name, ErrNotOwnUpload)
			}
		}
	}
}

// Whoever changes another user's piece ends that user's right to continue
// it, and does not become its owner; who only opens it changes nothing.
func TestResumeOwnChangedByOthers(t *testing.T) {
	t.Parallel()
	needMarks(t)
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	for _, tt := range []struct {
		name   string
		fl     OpenFlags
		change func(*Session, *WriteHandle) error
		want   error
	}{
		{"opened only", writeOff, func(*Session, *WriteHandle) error { return nil }, nil},
		{"written nothing into", writeOff, func(_ *Session, h *WriteHandle) error { _, err := h.WriteAt(nil, 0); return err }, nil},
		{"written into", writeOff, func(_ *Session, h *WriteHandle) error { _, err := h.WriteAt([]byte("P"), 0); return err }, ErrNotOwnUpload},
		{"appended to", reput, func(_ *Session, h *WriteHandle) error { _, err := h.WriteAt([]byte("!"), 5); return err }, ErrNotOwnUpload},
		{"cut", writeOff, func(s *Session, _ *WriteHandle) error { return s.Setstat("cut.bin", Attrs{Size: 2, HasSize: true}) }, ErrNotOwnUpload},
		{"replaced", put, func(*Session, *WriteHandle) error { return nil }, ErrNotOwnUpload},
	} {
		for _, aborted := range []bool{false, true} {
			dir := t.TempDir()
			tbl := inbox(t, dir, opts)
			alice, bob := as(t, tbl, "alice", "upload"), as(t, tbl, "bob", "readwrite")
			piece(t, alice, "cut.bin", "piece")
			h, err := bob.OpenWrite("cut.bin", tt.fl)
			if err != nil {
				t.Fatal(err)
			}
			nextTick(t, t.TempDir())
			if err := tt.change(bob, h); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(aborted); err != nil {
				t.Fatal(err)
			}
			if tt.name == "replaced" {
				mustWrite(t, filepath.Join(dir, "cut.bin"), "not empty") // resumes wants something to append to
			}
			resumes(t, alice, "cut.bin", tt.name, tt.want)
			resumes(t, as(t, inbox(t, dir, opts), "alice", "upload"), "cut.bin", tt.name+", after a restart", tt.want)
			if got := markOf(t, filepath.Join(dir, "cut.bin")).user; got == "bob" || (got == "alice") != (tt.want == nil) {
				t.Errorf("%s (aborted %v): marked as the upload of %q", tt.name, aborted, got)
			}
		}
	}
}

// Somebody else's upload to the name of a piece goes to a copy, and the piece
// stays its user's to continue, also when their own upload ends later.
func TestResumeOwnBesideOthers(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, later := range []bool{false, true} {
		dir := t.TempDir()
		tbl := inbox(t, dir, DefaultMountOptions())
		alice, bob := as(t, tbl, "alice", "upload"), as(t, tbl, "bob", "upload")
		first := piece
		if later {
			first = killed
		}
		h := first(t, alice, "a.bin", "piece")
		piece(t, bob, "a.bin", "of bob")
		if later {
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
		}
		resumes(t, alice, "a.bin", "beside a copy", nil)
		resumes(t, as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload"), "a.bin", "beside a copy, after a restart", nil)
	}
}

// A file that gosftpd may write but not read is checked as well (root reads
// every file, so as root this shows nothing).
func TestResumeOwnUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "host.txt"), "of the host")
	if err := os.Chmod(filepath.Join(dir, "host.txt"), 0o200); err != nil {
		t.Fatal(err)
	}
	resumes(t, as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload"), "host.txt", "a file only for writing", ErrNotOwnUpload)
}

// While an upload still has the file open, as after a connection broke that
// has not ended here yet, its user is told that the file is busy.
func TestResumeOwnWhileOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	alice, bob := as(t, tbl, "alice", "upload"), as(t, tbl, "bob", "upload")
	h, err := alice.OpenWrite("cut.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("piece"), 0); err != nil {
		t.Fatal(err)
	}
	resumes(t, as(t, tbl, "alice", "upload"), "cut.bin", "the user's other connection", ErrBusy)
	resumes(t, bob, "cut.bin", "another user", ErrNotOwnUpload)
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	resumes(t, as(t, tbl, "alice", "upload"), "cut.bin", "once it has ended", nil)
}

// Between the look at the user's file and the claim another upload may come,
// change it and end.
func TestResumeOwnChangedMeanwhile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no change time tells that the file was changed")
	}
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	s := as(t, tbl, "alice", "upload")
	if _, err := upload(t, s, "a.txt", put, "data"); err != nil {
		t.Fatal(err)
	}
	nextTick(t, t.TempDir())
	looks := 0
	tbl.now = func() time.Time { // whose asks for the time after it looked
		if tbl.umu.TryLock() { // not whose
			tbl.umu.Unlock()
		} else if looks++; looks == 2 { // the first is at the file opened to read
			mustWrite(t, filepath.Join(dir, "a.txt"), "another user's")
		}
		return time.Now()
	}
	h, err := s.OpenWrite("a.txt", reput)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("resume: %v, want ErrBusy", err)
	}
	if h != nil {
		_ = h.Close(false)
	}
	tbl.now = time.Now
	resumes(t, s, "a.txt", "changed since", ErrNotOwnUpload)
}

// Between the look and the claim an upload may also end, or the user upload
// to the name again, in a way that changes nothing about the file, but ends
// the user's right to continue it.
func TestResumeOwnEndedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"an upload with a gap ends", "the user uploads again"} {
		dir := t.TempDir()
		tbl := inbox(t, dir, DefaultMountOptions())
		s := as(t, tbl, longName, "upload") // no marks, which would change the file
		h, err := s.OpenWrite("a.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		for _, off := range []int64{0, 8} {
			if _, err := h.WriteAt([]byte("1234"), off); err != nil {
				t.Fatal(err)
			}
		}
		meanwhile := func() error { return h.Close(true) }
		if what == "the user uploads again" {
			if _, err := h.WriteAt([]byte("5678"), 4); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
			meanwhile = func() error { _, err := upload(t, s, "a.bin", put, "again"); return err }
		}
		came := false
		tbl.now = func() time.Time {
			if came || !tbl.umu.TryLock() { // asked for by the look or by what comes meanwhile
				return time.Now()
			}
			tbl.umu.Unlock()
			came = true
			if err := meanwhile(); err != nil {
				t.Error(err)
			}
			return time.Now()
		}
		h2, err := s.OpenWrite("a.bin", reput)
		if !came || !errors.Is(err, ErrNotOwnUpload) {
			t.Errorf("%s meanwhile (%v): %v, want ErrNotOwnUpload", what, came, err)
		}
		if err == nil {
			_ = h2.Close(false)
		}
		if fi, err := os.Stat(filepath.Join(dir, "a.bin")); err != nil || fi.Size() != 12 {
			t.Errorf("%s meanwhile: the file: %v, %v", what, fi, err)
		}
		tbl.now = time.Now
	}
}

// Who may append to every file is not held up by a change meanwhile.
func TestResumeAppendOnlyChangedMeanwhile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "log.txt"), "line 1\n")
	opts := DefaultMountOptions()
	opts.Resume = ResumeAppendOnly
	tbl := inbox(t, dir, opts)
	s := as(t, tbl, "alice", "upload")
	if _, err := upload(t, s, "other.txt", put, "alice has a record"); err != nil {
		t.Fatal(err)
	}
	nextTick(t, t.TempDir())
	tbl.now = func() time.Time { // asked for between the look and the claim
		mustWrite(t, filepath.Join(dir, "log.txt"), "line 1\nline 2\n")
		return time.Now()
	}
	h, err := s.OpenWrite("log.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	if off, _ := h.StartOffset(); off != 14 {
		t.Errorf("resumed at %d, want 14", off)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
}

// A user who comes back while the old connection ends here is told that the
// file is busy, or may go on; never that the file is not theirs.
func TestResumeOwnWhileClosing(t *testing.T) {
	t.Parallel()
	for _, user := range []string{"alice", longName} { // with a mark, and without
		s := as(t, inbox(t, t.TempDir(), DefaultMountOptions()), user, "full")
		var refused, went int
		for range 2000 {
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("piece"), 0); err != nil {
				t.Fatal(err)
			}
			closed := make(chan error, 1)
			go func() { closed <- h.Close(true) }()
			for {
				again, err := s.OpenWrite("a.bin", reput)
				if errors.Is(err, ErrBusy) {
					continue
				}
				if err != nil {
					refused++
				} else {
					went++
					_ = again.Close(false)
				}
				break
			}
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
			if err := s.Remove("a.bin"); err != nil {
				t.Fatal(err)
			}
		}
		if refused > 0 {
			t.Errorf("%.5s: refused %d times of %d", user, refused, refused+went)
		}
	}
}

// Setting the times of a file while an upload has it open says nothing about
// how the upload ends, also when it wrote nothing.
func TestResumeOwnTimesWhileOpen(t *testing.T) {
	t.Parallel()
	s := as(t, inbox(t, t.TempDir(), DefaultMountOptions()), longName, "upload") // no marks: only the table tells
	piece(t, s, "a.bin", "piece")
	h, err := s.OpenWrite("a.bin", reput)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Setstat("a.bin", Attrs{Atime: time.Now(), Mtime: time.Now(), HasTimes: true}); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	resumes(t, s, "a.bin", "after a resume that wrote nothing", nil)
}

// More than one upload of the user may end while a look at the file goes on.
func TestLookWhileUploadsEnd(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no change time tells that the file was changed")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	tbl := inbox(t, dir, DefaultMountOptions())
	s := as(t, tbl, "alice", "upload")
	piece(t, s, "a.bin", "piece")
	v, rel, err := s.resolve("a.bin")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	nextTick(t, t.TempDir())
	appendTo(t, path, ".") // the entry and the mark are of an earlier upload
	for ends := range 4 {
		looks := 0
		tbl.now = func() time.Time { // whose asks for the time after it got the entry, under the lock
			if looks++; looks <= ends {
				nextTick(t, t.TempDir())
				appendTo(t, path, ".")
			}
			if looks == ends { // the last one: the file is as the entry says
				st, k := tbl.lookup("alice"), userKey{v.m.dir, rel}
				e, _ := st.owned.get(k)
				fi, err := os.Stat(path)
				if err != nil {
					t.Error(err)
				}
				e.id = identify(fi)
				st.owned.replace(k, e)
			}
			return time.Now()
		}
		if _, own, unfinished, err := s.look(v, rel, f); own != (ends > 0) || unfinished != own || err != nil {
			t.Errorf("%d uploads ended meanwhile: own = %v, unfinished = %v, %v", ends, own, unfinished, err)
		}
		tbl.now = time.Now
		nextTick(t, t.TempDir())
		appendTo(t, path, ".")
	}
}

// An upload that ends is recorded as the user's file before another upload
// may open it: else the record could be of what the other one wrote.
func TestClosedUploadRecordedWhileClaimed(t *testing.T) {
	t.Parallel()
	tbl := inbox(t, t.TempDir(), DefaultMountOptions())
	s := as(t, tbl, "alice", "upload")
	h, err := s.OpenWrite("a.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("data"), 0); err != nil {
		t.Fatal(err)
	}
	var claims []int
	tbl.now = func() time.Time { // the record asks for the time
		tbl.wmu.Lock()
		defer tbl.wmu.Unlock()
		claims = append(claims, len(tbl.writing))
		return time.Now()
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if len(claims) == 0 || claims[0] != 1 {
		t.Errorf("uploads open at each look at the time while one closed: %v, want 1 at the first", claims)
	}
	if len(tbl.writing) != 0 {
		t.Error("the file is still claimed after the upload ended")
	}
}

// Without extended attributes, here because the name is too long for one,
// the table remembers for an hour whose a piece is.
func TestResumeOwnWithoutMarks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	now := time.Now()
	tbl.now = func() time.Time { return now }
	s := as(t, tbl, longName, "upload")
	piece(t, s, "cut.bin", "piece")
	if got := markOf(t, filepath.Join(dir, "cut.bin")); got != (mark{}) {
		t.Fatalf("marked as %v", got)
	}
	now = now.Add(OwnTTL - time.Second)
	resumes(t, s, "cut.bin", "within the hour", nil)
	now = now.Add(2 * time.Second)
	resumes(t, s, "cut.bin", "after an hour", ErrNotOwnUpload)
	// A client may leave its user name empty: that is not whose every
	// unmarked file is.
	mustWrite(t, filepath.Join(dir, "host.txt"), "")
	resumes(t, as(t, tbl, "", "upload"), "host.txt", "a user without a name", ErrNotOwnUpload)
}

// An upload marks its file when it ends unfinished and every markEvery while
// it runs, a resume with its first write, and takes the mark away when it
// ends well.
func TestUnfinishedMark(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	now := time.Now()
	tbl.now = func() time.Time { return now }
	s := as(t, tbl, "alice", "upload")
	path := filepath.Join(dir, "a.bin")
	const none, running = -2, -1 // or the size the mark names
	check := func(what string, want int64) {
		t.Helper()
		got := markOf(t, path)
		switch {
		case want == none && got == mark{}:
		case got.user == "alice" && got.size == want:
		default:
			t.Errorf("%s: marked as %+v, want size %d", what, got, want)
		}
	}
	var size int64
	open := func(fl OpenFlags) *WriteHandle {
		t.Helper()
		h, err := s.OpenWrite("a.bin", fl)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	write := func(h *WriteHandle) {
		t.Helper()
		if _, err := h.WriteAt([]byte("data"), size); err != nil {
			t.Fatal(err)
		}
		size += 4
	}
	end := func(h *WriteHandle, aborted bool) {
		t.Helper()
		if err := h.Close(aborted); err != nil {
			t.Fatal(err)
		}
	}

	h := open(put)
	now = now.Add(markEvery - time.Second)
	write(h)
	check("a short upload under way", none)
	now = now.Add(time.Second)
	write(h)
	check("a long upload under way", running)
	first := time.Now().Add(-time.Hour)
	stale := mark{user: "alice", size: -1, at: first}
	if err := setxattr(h.f, unfinishedAttr, stale.String()); err != nil {
		t.Fatal(err)
	}
	write(h)
	if got := markOf(t, path); got.at.After(first) {
		t.Errorf("the mark was renewed within %v: %+v", markEvery, got)
	}
	now = now.Add(markEvery)
	write(h)
	if got := markOf(t, path); !got.at.After(first) {
		t.Errorf("the mark was not renewed after %v: %+v", markEvery, got)
	}
	end(h, false)
	check("a long upload that ended well", none)

	h = open(reput)
	check("a resume that wrote nothing yet", none)
	write(h)
	check("a resume under way", running)
	end(h, true)
	check("a resume that broke off", size)

	end(open(reput), false)
	check("a resume that wrote nothing", size)

	h = open(reput)
	write(h)
	check("another resume under way", running)
	end(h, true)
	check("another resume that broke off", size)
	h = open(reput)
	write(h)
	end(h, false)
	check("a resume that ended well", none)
}

// Bytes that are missing when a mark is due may be about to land. When they
// are missing still at the next one, the client writes here and there, and
// nobody may continue the file until they are there.
func TestMarkWhileBytesAreMissing(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if failWrite(t, h, "1234", 0, 2) == nil {
		t.Fatal("the write succeeded")
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, path); got != (mark{user: "alice", size: 0}) {
		t.Fatalf("an empty piece is marked as %q", got)
	}
	h, err = s.OpenWrite("a.bin", reput)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct {
		off  int64
		kept bool
	}{{0, true}, {8, true}, {12, false}, {20, false}, {4, true}, {24, false}, {16, true}} {
		h.markDue.Store(0)
		if _, err := h.WriteAt([]byte("1234"), w.off); err != nil {
			t.Fatal(err)
		}
		if got := markOf(t, path); !got.running() || got.noResume == w.kept {
			t.Errorf("after the write at %d: marked as %q", w.off, got)
		}
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
}

// gosftpd may be killed before the mark is due again, so it says at once that
// nobody may continue what a crash leaves: more lies above the first gap than
// can have overtaken the missing write, or bytes that the client sent again
// were lost.
func TestMarkEndsResumeAtOnce(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, tt := range []struct {
		name string
		do   func(h *WriteHandle) error
		kept bool
	}{
		{"a write above the gap", func(h *WriteHandle) error {
			_, err := h.WriteAt([]byte("x"), 4+maxSpread-1)
			return err
		}, true},
		{"a write far above the gap", func(h *WriteHandle) error {
			_, err := h.WriteAt([]byte("x"), 4+maxSpread)
			return err
		}, false},
		{"a size set above the last byte", func(h *WriteHandle) error { return h.truncate(4 + maxSpread) }, true},
		{"a size set far above the last byte", func(h *WriteHandle) error { return h.truncate(4 + maxSpread + 1) }, false},
		{"a write that failed", func(h *WriteHandle) error {
			if failWrite(t, h, "5678", 4, 2) == nil {
				return errors.New("it succeeded")
			}
			return nil
		}, true},
		{"bytes sent again that were lost", func(h *WriteHandle) error {
			if failWrite(t, h, "ab", 2, 0) == nil {
				return errors.New("it succeeded")
			}
			return nil
		}, false},
		{"bytes sent again that were lost above a gap", func(h *WriteHandle) error {
			_, err := h.WriteAt([]byte("9abc"), 8)
			if err == nil && failWrite(t, h, "9ABC", 8, 0) == nil {
				return errors.New("it succeeded")
			}
			return err
		}, true},
		{"bytes sent again that were lost above a gap, which is filled then", func(h *WriteHandle) error {
			_, err := h.WriteAt([]byte("9abc"), 8)
			if err == nil && failWrite(t, h, "9ABC", 8, 0) == nil {
				return errors.New("it succeeded")
			}
			if err == nil {
				_, err = h.WriteAt([]byte("5678"), 4)
			}
			return err
		}, false},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "a.bin")
		h := killed(t, as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload"), "a.bin", "1234")
		if got := markOf(t, path); !got.running() || got.noResume {
			t.Fatalf("marked as %q", got)
		}
		if err := tt.do(h); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := markOf(t, path); !got.running() || got.noResume == tt.kept {
			t.Errorf("after %s: marked as %q", tt.name, got)
		}
		h.gapThen = -1 // the gap is new
		h.markDue.Store(0)
		if _, err := h.WriteAt([]byte("1"), 0); err != nil { // the mark is due again
			t.Fatal(err)
		}
		if got := markOf(t, path); !got.running() || got.noResume == tt.kept {
			t.Errorf("some time after %s: marked as %q", tt.name, got)
		}
		h.markDue.Store(0)
		if err := h.truncate(2); err != nil { // the client gives up what is not right
			t.Fatal(err)
		}
		if got := markOf(t, path); !got.running() || got.noResume {
			t.Errorf("after %s, and a truncation: marked as %q", tt.name, got)
		}
	}
}

// A mark is its user's while the file is as the upload left it.
func TestMarkValue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 8, 0, 0, 999, time.UTC)
	running := mark{user: "alice", size: -1, at: at.Truncate(time.Second)}
	resumed := mark{user: "al ice", size: -1, at: at.Truncate(time.Second), from: 5}
	for _, tt := range []struct {
		value string
		m     mark
		size  int64
		mtime time.Time
		fits  bool
	}{
		{"5 alice", mark{user: "alice", size: 5}, 5, at.Add(time.Hour), true},
		{"0 al ice", mark{user: "al ice", size: 0}, 0, at, true},
		{"5 alice", mark{user: "alice", size: 5}, 6, at, false},
		{"5 alice", mark{user: "alice", size: 5}, 4, at, false},
		{"2026-12-23T08:00:00Z+0 alice", running, 0, at, true},
		{"2026-12-23T08:00:00Z+0 alice", running, 5, at.Add(markEvery), true},
		{"2026-12-23T08:00:00Z+0 alice", running, 5, at.Add(markFits + time.Second), false},
		{"2026-12-23T08:00:00Z+0 alice", running, 5, at.Add(-time.Second), true},
		{"2026-12-23T08:00:00Z+0 alice", running, 5, at.Add(-markFits - time.Second), false},
		{"2026-12-23T08:00:00Z+5 al ice", resumed, 5, at, true},
		{"2026-12-23T08:00:00Z+5 al ice", resumed, 4, at, false},
	} {
		if got := tt.m.String(); got != tt.value {
			t.Errorf("%+v is written as %q, want %q", tt.m, got, tt.value)
		}
		if got := parseMark(tt.value); got != tt.m {
			t.Errorf("%q is read as %+v, want %+v", tt.value, got, tt.m)
		}
		if got := tt.m.fits(stamped{size: tt.size, mtime: tt.mtime}); got != tt.fits {
			t.Errorf("%q fits a file of %d bytes from %v: %v", tt.value, tt.size, tt.mtime, got)
		}
	}
	for _, value := range []string{
		"", " ", "alice", "x alice", "-1 alice", "5x alice", "2026-12-23 alice",
		"2026-12-23T08:00:00Z alice", "2026-12-23T08:00:00Z+x alice", "2026-12-23T08:00:00Z+-1 alice", "x+5 alice",
		"5;x alice", "5; alice", "2026-12-23T08:00:00Z+5;x alice",
	} {
		if got := parseMark(value); got != (mark{}) {
			t.Errorf("%q is read as %+v", value, got)
		}
	}
}

// stamped is a file's size and modification time.
type stamped struct {
	fs.FileInfo
	size  int64
	mtime time.Time
}

func (s stamped) Size() int64        { return s.size }
func (s stamped) ModTime() time.Time { return s.mtime }

// What a client closes after a write that was refused or failed is
// unfinished as well.
func TestUnfinishedMarkIncomplete(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, refused := range []bool{true, false} {
		dir := t.TempDir()
		opts := DefaultMountOptions()
		opts.MaxFileSize = 8
		s := as(t, inbox(t, dir, opts), "alice", "upload")
		h, err := s.OpenWrite("a.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("1234567"), 0); err != nil {
			t.Fatal(err)
		}
		data := "89"
		if !refused { // stand in for a full disk: a handle that cannot write
			w := h.f
			if h.f, err = h.v.root.Open(h.rel); err != nil {
				t.Fatal(err)
			}
			_ = w.Close()
			data = "8"
		}
		if _, err := h.WriteAt([]byte(data), 7); err == nil || errors.Is(err, ErrTooLarge) != refused {
			t.Fatalf("refused %v: the write that must not succeed: %v", refused, err)
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
		if h.Refused() != refused || h.Failed() == refused {
			t.Errorf("refused %v: Refused() = %v, Failed() = %v", refused, h.Refused(), h.Failed())
		}
		if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{user: "alice", size: 7}) {
			t.Errorf("refused %v: marked as %+v", refused, got)
		}
	}
}

// An upload over an existing file: the user's own piece stays marked until
// the upload ends well, and another user's file never becomes the
// uploader's.
func TestUnfinishedMarkOverwrite(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	s := as(t, inbox(t, dir, opts), "alice", "readwrite")
	path := filepath.Join(dir, "a.bin")
	piece(t, s, "a.bin", "piece")
	piece(t, s, "a.bin", "piece two")
	if got := markOf(t, path); got != (mark{user: "alice", size: 9}) {
		t.Errorf("the user's own piece, uploaded again up to a break: marked as %+v", got)
	}
	if _, err := upload(t, s, "a.bin", put, "whole"); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, path); got != (mark{}) {
		t.Errorf("uploaded again: marked as %+v", got)
	}
	mustWrite(t, filepath.Join(dir, "host.txt"), "of the host")
	piece(t, s, "host.txt", "piece")
	if got := markOf(t, filepath.Join(dir, "host.txt")); got != (mark{size: 5}) {
		t.Errorf("a file of the host, overwritten up to a break: marked as %+v", got)
	}
	if _, err := s.Move("host.txt", "b.txt", false); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, filepath.Join(dir, "b.txt")); got != (mark{}) {
		t.Errorf("renamed, which says that it is whole: marked as %+v", got)
	}
}

// A temporary file is dropped when its upload breaks off, and what is
// published from it is whole: neither is marked.
func TestUnfinishedMarkTemporary(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	tbl := inbox(t, dir, opts)
	now := time.Now()
	tbl.now = func() time.Time { return now }
	h, err := as(t, tbl, "alice", "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := h.WriteAt([]byte("data"), 0); err != nil {
		t.Fatal(err)
	}
	if got, marked := markOn(h.f); marked {
		t.Errorf("the temporary file is marked as %+v", got)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{}) {
		t.Errorf("the published file is marked as %+v", got)
	}
}

// The attribute has room for the longest names in use, and what cannot be
// marked at first is marked at the end.
func TestUnfinishedMarkLate(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	user := strings.Repeat("long name ", 20)
	h, err := as(t, inbox(t, dir, DefaultMountOptions()), user, "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("piece"), 0); err != nil {
		t.Fatal(err)
	}
	f := h.f
	h.f = closedFile(t)
	h.markDue.Store(0)
	h.wrote(1)
	h.f = f
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{}) {
		t.Fatalf("marked as %+v through a closed file", got)
	}
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{user: user, size: 5}) {
		t.Errorf("marked as %+v", got)
	}
}

func closedFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "closed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

// Another user's write that failed changed nothing: the piece stays its
// user's.
func TestUnfinishedMarkFailedWrite(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	tbl := inbox(t, dir, opts)
	piece(t, as(t, tbl, "alice", "upload"), "a.bin", "piece")
	h, err := as(t, tbl, "bob", "readwrite").OpenWrite("a.bin", writeOff)
	if err != nil {
		t.Fatal(err)
	}
	f := h.f
	h.f = closedFile(t)
	if _, err := h.WriteAt([]byte("bob's"), 0); err == nil {
		t.Fatal("a write to a closed file succeeded")
	}
	h.f = f
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{user: "alice", size: 5}) {
		t.Errorf("marked as %+v", got)
	}
}

// Writes run in parallel: after one that failed or was refused, others may
// land above it. The file then ends where its first gap begins, so that a
// resume from its size fills it, but only what lies above a lost write is
// cut off. A file that keeps a gap, or bytes that the client has replaced,
// cannot be continued.
func TestUploadEndsWhereBytesAreMissing(t *testing.T) {
	t.Parallel()
	marks := tryMark(t) == nil
	// What happens to the upload; a write that is not said to fail or to be
	// refused goes through.
	type step struct {
		do   string // "write"; "fail"; "part": fail after half of it; "land": sent before the upload took no more writes; "truncate"; "host append", "host truncate"
		off  int64
		data string
		err  error
	}
	const zeros = "\x00\x00\x00\x00"
	for _, tt := range []struct {
		name    string
		old     string // the piece that the upload continues, or ""
		steps   []step
		aborted bool
		want    string
		broken  bool // cannot be continued
	}{
		{"a write failed", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"land", 8, "late", nil},
			{"write", 12, "more", errWriteFailed},
		}, false, "1234", false},
		{"a write failed in part", "", []step{
			{"write", 0, "1234", nil},
			{"part", 4, "5678", nil},
		}, false, "1234", false},
		{"writes failed in part", "", []step{ // on a full disk
			{"write", 0, "1234", nil},
			{"part", 4, "5678", nil},
			{"part", 8, "9012", nil},
		}, false, "1234", false},
		{"the only write of a resume failed in part", "1234", []step{
			{"part", 4, "5678", nil},
		}, false, "1234", false},
		{"bytes were written again in part", "", []step{
			{"write", 0, "12345678", nil},
			{"part", 0, "abcd", nil},
		}, false, "ab345678", true},
		{"a write of a resume failed", "1234", []step{
			{"fail", 4, "5678", nil},
			{"land", 8, "late", nil},
			{"write", 12, "more", errWriteFailed},
		}, true, "1234", false},
		{"one in front of it landed later", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 8, "9012", nil},
			{"land", 12, "late", nil},
			{"write", 4, "5678", nil},
		}, false, "12345678", false},
		{"one in front of it failed later", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 8, "9012", nil},
			{"land", 12, "late", nil},
			{"fail", 4, "5678", nil},
		}, false, "1234", false},
		{"one that begins in front of it came later", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 6, "78", nil},
			{"land", 12, "late", nil},
			{"write", 4, "567", errWriteFailed},
			{"write", 5, "6", errWriteFailed},
		}, false, "1234", false},
		{"a write was refused in part", "123456", []step{
			{"write", 4, "5678", ErrImmutable},
			{"land", 8, "late", nil},
			{"write", 12, "more", ErrImmutable},
		}, false, "123456", false},
		{"a write was refused below the size", "123456", []step{
			{"write", 2, "3456", ErrImmutable},
			{"write", 6, "7890", nil},
		}, false, "1234567890", false},
		{"bytes were not written again", "", []step{
			{"write", 0, "12345678", nil},
			{"fail", 0, "abcd", nil},
			{"land", 12, "late", nil},
			{"write", 16, "more", errWriteFailed},
		}, false, "12345678" + zeros + "late", true},
		{"bytes were written again after one failed", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"write", 0, "ab", nil},
		}, false, "ab34", false},
		{"the client cut the file and went on", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"truncate", 4, "", nil},
			{"write", 4, "cdef", nil},
		}, false, "1234cdef", false},
		{"the client cut the file above the failure", "", []step{ // OpenSSH, to the end of what it sent
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"truncate", 2 * maxSpread, "", nil},
			{"write", 8, "more", errWriteFailed},
		}, false, "1234", false},
		{"one landed as far above as it may", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"land", maxSpread, "late", nil},
		}, false, "1234", false},
		{"the client set the size first", "", []step{
			{"truncate", 2 * maxSpread, "", nil},
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
		}, false, "1234", false},
		{"a write failed, but another one is missing", "", []step{
			{"write", 0, "1234", nil},
			{"write", 8, "late", nil},
			{"fail", 12, "more", nil},
		}, false, "1234" + zeros + "late", true},
		{"no write failed, but one is missing", "", []step{
			{"write", 0, "1234", nil},
			{"write", 8, "late", nil},
		}, true, "1234" + zeros + "late", true},
		{"the missing write came later", "", []step{
			{"write", 8, "late", nil},
			{"write", 0, "12345678", nil},
		}, true, "12345678late", false},
		{"somebody else wrote to the file", "", []step{
			{"write", 0, "1234", nil},
			{"fail", 4, "5678", nil},
			{"host append", 0, "of the host", nil},
		}, false, "1234of the host", true},
		{"somebody else cut the file", "", []step{
			{"write", 0, "12345678", nil},
			{"fail", 8, "9012", nil},
			{"host truncate", 4, "", nil},
		}, false, "1234", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
			path := filepath.Join(dir, "a.bin")
			fl := put
			if tt.old != "" {
				piece(t, s, "a.bin", tt.old)
				fl = reput
			}
			h, err := s.OpenWrite("a.bin", fl)
			if err != nil {
				t.Fatal(err)
			}
			for i, st := range tt.steps {
				var err error
				switch st.do {
				case "write":
					_, err = h.WriteAt([]byte(st.data), st.off)
				case "land":
					h.begun.Store(true)
					_, err = h.write([]byte(st.data), st.off, new(bool))
				case "fail", "part":
					landed := 0
					if st.do == "part" {
						landed = len(st.data) / 2
					}
					if failWrite(t, h, st.data, st.off, landed) == nil {
						t.Fatalf("step %d: the write succeeded", i)
					}
				case "truncate":
					err = h.truncate(st.off)
				case "host append":
					appendTo(t, path, st.data)
				case "host truncate":
					err = os.Truncate(path, st.off)
				}
				if !errors.Is(err, st.err) {
					t.Errorf("step %d, %s %q at %d: %v, want %v", i, st.do, st.data, st.off, err, st.err)
				}
			}
			if err := h.Close(tt.aborted); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, path); got != tt.want {
				t.Errorf("the file is %q, want %q", got, tt.want)
			}
			wantMark, want := mark{user: "alice", size: int64(len(tt.want))}, error(nil)
			if tt.broken {
				wantMark.noResume, want = true, ErrNotOwnUpload
			}
			if got := markOf(t, path); marks && got != wantMark {
				t.Errorf("marked as %q, want %q", got, wantMark)
			}
			resumes(t, s, "a.bin", "the resume", want)
		})
	}
}

func appendTo(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A resume that fails leaves the file the user's own, also when the upload
// before it seemed to have sent all of the file.
func TestResumeFailed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := as(t, inbox(t, dir, DefaultMountOptions()), longName, "upload") // no marks: only the table tells
	if _, err := upload(t, s, "a.txt", put, "1234"); err != nil {
		t.Fatal(err)
	}
	h, err := s.OpenWrite("a.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	nextTick(t, t.TempDir())
	if err := failWrite(t, h, "5678", 4, 2); err == nil {
		t.Fatal("the write succeeded")
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "1234" {
		t.Errorf("the file is %q", got)
	}
	resumes(t, s, "a.txt", "after a failed resume", nil)
}

// failWrite makes a write fail after landed bytes of it got into the file:
// os.File.WriteAt says nothing about those.
func failWrite(t *testing.T, h *WriteHandle, data string, off int64, landed int) error {
	t.Helper()
	f := h.f
	if _, err := f.WriteAt([]byte(data[:landed]), off); err != nil {
		t.Fatal(err)
	}
	ro, err := os.Open(f.Name()) // its mark can be changed
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	h.f = ro
	defer func() { h.f = f }()
	h.begun.Store(true)
	_, err = h.write([]byte(data), off, new(bool))
	h.fails(err)
	return err
}

// A write that panics, which ends its session, is one that failed if its bytes
// are missing in the file: that ends in front of them, and its user can resume
// it.
func TestWritePanics(t *testing.T) {
	t.Parallel()
	const block = 1000
	data := strings.Repeat("x", block)
	early := func(h *WriteHandle) { h.f = new(os.File) }
	for name, tt := range map[string]struct {
		before []int64              // the blocks that got into the file before
		panics func(h *WriteHandle) // makes the write of block 1 panic
		size   int64                // of the file, in blocks
		err    error                // of a resume
	}{
		"early":                {[]int64{0, 2}, early, 1, nil},
		"early, a second time": {[]int64{0, 1, 2}, early, 3, ErrNotOwnUpload}, // it may have been to replace what is there
		"its bytes arrived":    {[]int64{0, 2}, func(h *WriteHandle) { h.s.t.now = func() time.Time { panic("test") } }, 3, nil},
		"they may have":        {[]int64{0}, func(h *WriteHandle) { _, _ = h.f.WriteAt([]byte(data), block); early(h) }, 1, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name != "its bytes arrived" {
				testutil.NeedMemoryFaults(t)
			}
			dir := t.TempDir()
			s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range tt.before {
				if _, err := h.WriteAt([]byte(data), n*block); err != nil {
					t.Fatal(err)
				}
			}
			f, now := h.f, s.t.now
			tt.panics(h)
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the write did not panic")
					}
				}()
				_, _ = h.WriteAt([]byte(data), block)
			}()
			h.f, s.t.now = f, now
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, filepath.Join(dir, "a.bin")); len(got) != int(tt.size)*block {
				t.Errorf("the file has %d bytes, want %d blocks of %d", len(got), tt.size, block)
			}
			resumes(t, s, "a.bin", "the resume", tt.err)
		})
	}
}

// What lies above a write that failed is cut off when a client that sends the
// file in order can have had it on the way. A client that writes here and
// there, as sshfs does, may have written further up: its file stays as it is,
// but nobody may append to one with a gap.
func TestUploadKeepsWhatIsFarAbove(t *testing.T) {
	t.Parallel()
	every := func(n, step int64) (offs []int64) { // n writes from 4 on
		for i := range n {
			offs = append(offs, 4+step*i)
		}
		return offs
	}
	for _, tt := range []struct {
		name string
		offs []int64 // of writes of 4 bytes, before the one at 0 fails
		kept bool
	}{
		{"one write as far above as it may", []int64{maxSpread - 4}, false},
		{"one write too far above", []int64{4, maxSpread - 3}, true},
		{"as many writes as PuTTY has on the way", every(600, 4), false},
		{"writes with as many gaps between them as are known", every(maxSpans, 8), false},
		{"writes with more gaps between them", every(maxSpans+1, 8), true},
	} {
		dir := t.TempDir()
		s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
		h, err := s.OpenWrite("a.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		size := int64(0)
		for _, off := range tt.offs {
			h.markDue.Store(0) // the upload has run for a while
			if _, err := h.WriteAt([]byte("data"), off); err != nil {
				t.Fatal(err)
			}
			size = max(size, off+4)
		}
		if err := failWrite(t, h, "1234", 0, 0); err == nil {
			t.Fatal("the write succeeded")
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
		var want error
		if tt.kept {
			want = ErrNotOwnUpload
		} else {
			size = 0
		}
		if fi, err := os.Stat(filepath.Join(dir, "a.bin")); err != nil || fi.Size() != size {
			t.Errorf("%s: the file: %v, %v, want %d bytes", tt.name, fi, err, size)
		}
		if got := markOf(t, filepath.Join(dir, "a.bin")); got.user != "" && got.noResume != tt.kept {
			t.Errorf("%s: marked as %+v", tt.name, got)
		}
		if _, err := s.Rename("a.bin", "b.bin", false); err != nil {
			t.Fatal(err)
		}
		h, err = s.OpenWrite("b.bin", reput)
		if !errors.Is(err, want) {
			t.Errorf("%s: resumed under another name: %v, want %v", tt.name, err, want)
		}
		if err == nil {
			_ = h.Close(false)
		}
	}
}

// A program may remember which parts of a file the server took, and send only
// the others once there is room again. What the server took is still there,
// unless the write that failed is the one into the first gap, and all of it
// lies less than maxSpread above that.
func TestUploadInParts(t *testing.T) {
	t.Parallel()
	const parts, apart = 24, 1 << 20 // the last one is more than maxSpread above the first
	part := func(i int) string { return fmt.Sprintf("%04d", i) }
	var fromSecond []int
	for i := 1; i < parts; i++ {
		fromSecond = append(fromSecond, i)
	}
	for _, tt := range []struct {
		name  string
		first []int // the parts sent before the disk is full
		lost  int
	}{
		{"some are left out", []int{0, 2, 3, 5, 6}, 7},
		{"the first one comes last", fromSecond, 0},
	} {
		for _, policy := range []ResumeMode{ResumeOwn, ResumeAppendOnly, ResumeOff} {
			dir := t.TempDir()
			opts := DefaultMountOptions()
			opts.OnConflict, opts.Resume = ConflictOverwrite, policy
			s := as(t, inbox(t, dir, opts), "alice", "full")
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			took := map[int]bool{}
			for _, i := range tt.first {
				if _, err := h.WriteAt([]byte(part(i)), int64(apart*i)); err != nil {
					t.Fatal(err)
				}
				took[i] = true
			}
			if failWrite(t, h, part(tt.lost), int64(apart*tt.lost), 0) == nil {
				t.Fatal("the write succeeded")
			}
			if err := h.Close(false); err != nil {
				t.Fatal(err)
			}
			if h, err = s.OpenWrite("a.bin", writeOff); err != nil {
				t.Fatalf("%s, %s: %v", policy, tt.name, err)
			}
			for i := range parts {
				if took[i] {
					continue
				}
				if _, err := h.WriteAt([]byte(part(i)), int64(apart*i)); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.Close(false); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(filepath.Join(dir, "a.bin"))
			if err != nil {
				t.Fatal(err)
			}
			for i := range parts {
				got := make([]byte, 4)
				if _, err := f.ReadAt(got, int64(apart*i)); err != nil || string(got) != part(i) {
					t.Errorf("%s, %s: part %d is %q, %v", policy, tt.name, i, got, err)
				}
			}
			_ = f.Close()
		}
	}
}

// How an upload ends is recorded under the name it had when it began. Under
// the name that the user gave its file meanwhile, only a piece without a gap
// may be continued.
func TestResumeOwnRenamedWhileOpen(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for _, tt := range []struct {
		name string
		off  int64 // of the second write
		want error
	}{
		{"a whole piece", 4, nil},
		{"a piece with a gap", 8, ErrNotOwnUpload},
	} {
		s := as(t, inbox(t, t.TempDir(), DefaultMountOptions()), "alice", "upload")
		h, err := s.OpenWrite("a.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		for _, off := range []int64{0, tt.off} {
			if _, err := h.WriteAt([]byte("1234"), off); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Rename("a.bin", "b.bin", false); err != nil {
			t.Fatal(err)
		}
		resumes(t, s, "b.bin", tt.name+", still open", ErrBusy)
		nextTick(t, t.TempDir()) // else its mark seems to have changed nothing
		if err := h.Close(true); err != nil {
			t.Fatal(err)
		}
		resumes(t, s, "b.bin", tt.name, tt.want)
	}
}

// An upload whose file could not be closed may have lost bytes that were
// written, though the file is marked already.
func TestUploadNotClosed(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
	piece(t, s, "a.bin", "piece")
	resumes(t, s, "a.bin", "closed", nil)
	h := piece(t, s, "b.bin", "piece")
	h.closeErr = errors.New("input/output error")
	fi, err := os.Stat(filepath.Join(dir, "b.bin"))
	if err != nil {
		t.Fatal(err)
	}
	s.closedCreated(h, fi, false)
	if got := markOf(t, filepath.Join(dir, "b.bin")); got != (mark{user: "alice", size: 5}) {
		t.Fatalf("marked as %q", got)
	}
	resumes(t, s, "b.bin", "not closed", ErrNotOwnUpload)
}

// Uploads of a client that sends a file, eight writes at a time and those in
// any order: writes fail, connections break, gosftpd is killed, the power
// fails, and the client resumes from the size of the file. What ends well is
// what the client sent, and a crash takes little with it.
func TestUploadsBrokenOffAndResumed(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	src := make([]byte, 5<<19)
	fill := rand.NewChaCha8([32]byte{})
	_, _ = fill.Read(src)
	ended := map[string]int{}
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 0))
		dir := t.TempDir()
		path := filepath.Join(dir, "a.bin")
		s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
		size := int64(8<<10 + r.IntN(57<<10)) // of a write
		for end := ""; end != "well"; ended[end]++ {
			have := int64(0)
			if fi, err := os.Stat(path); err == nil {
				have = fi.Size()
			}
			fl := put
			switch {
			case have == int64(len(src)) && end == "killed": // the client believes that it is done
				end = "well"
				continue
			case end != "":
				fl = reput
			}
			h, err := s.OpenWrite("a.bin", fl)
			if errors.Is(err, ErrCutBack) && end != "cut" {
				fi, err := os.Stat(path)
				if err != nil || fi.Size() < have-gapMargin-9*size {
					t.Fatalf("seed %d: cut from %d to %v, %v", seed, have, fi, err)
				}
				end = "cut"
				continue
			}
			if err != nil {
				t.Fatalf("seed %d: after an upload that ended %q with %d bytes: %v", seed, end, have, err)
			}
			t.Cleanup(func() { _ = h.f.Close() })
			sent := have
			for end = "well"; sent < int64(len(src)) && end == "well"; {
				if r.IntN(2) == 0 {
					h.markDue.Store(0) // it has run for a while
				}
				alone := 0 // the first write of an upload is
				if sent == have {
					alone = 1
				}
				var window []part
				for ; len(window) < 8 && sent < int64(len(src)); sent = window[len(window)-1].to {
					window = append(window, part{sent, min(sent+size, int64(len(src)))})
				}
				rest := window[alone:]
				r.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
				if r.IntN(12) == 0 && len(window) > 1 {
					// gosftpd is killed after the first of them, or the power fails
					// and any may be missing. Not on macOS: it can fill a gap with
					// zeros that a write behind the end of the file leaves, and
					// nobody can tell those from data.
					if r.IntN(3) == 0 || runtime.GOOS == "darwin" {
						slices.SortFunc(window, func(a, b part) int { return cmp.Compare(a.from, b.from) })
					}
					window, end = window[:2+r.IntN(len(window)-1)], "killed"
				}
				for _, w := range window {
					if r.IntN(80) == 0 && end != "killed" {
						_, end = failWrite(t, h, string(src[w.from:w.to]), w.from, r.IntN(2)*r.IntN(int(w.to-w.from))), "failed"
					} else if _, err := h.WriteAt(src[w.from:w.to], w.from); err != nil && end != "failed" {
						t.Fatalf("seed %d: %v", seed, err)
					}
				}
				if end == "well" && r.IntN(12) == 0 {
					end = "broken off"
				}
			}
			switch end {
			case "killed": // and started again
				s = as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
				continue
			case "failed":
				if r.IntN(2) == 0 { // as OpenSSH does
					_ = h.truncate(sent)
				}
			}
			if err := h.Close(end == "broken off"); err != nil {
				t.Fatal(err)
			}
			got := readFile(t, path)
			if len(got) > len(src) || got != string(src[:len(got)]) || end == "well" && len(got) != len(src) {
				t.Fatalf("seed %d: the %d bytes of an upload that ended %q are not those that were sent", seed, len(got), end)
			}
		}
	}
	for _, end := range []string{"well", "killed", "cut", "failed", "broken off"} {
		if ended[end] < 10 && (end != "cut" || runtime.GOOS != "darwin") {
			t.Errorf("uploads that ended %q: %d", end, ended[end])
		}
	}
}

// While an upload is opened to continue a piece, the user sends the file again
// on another connection: the piece is continued by nobody from then on, or by
// that upload alone, and never loses the note that says so. This is for the
// race detector, too.
func TestResumeWhileSentAgain(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	a, b := as(t, tbl, "alice", "upload"), as(t, tbl, "alice", "upload")
	for i := range 200 {
		name := strconv.Itoa(i)
		piece(t, a, name, "piece")
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			if h, err := a.OpenWrite(name, []OpenFlags{reput, writeOff}[i%2]); err == nil {
				_ = h.Close(true)
			}
		})
		wg.Go(func() {
			<-start
			h, err := b.OpenWrite(name, put)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := h.WriteAt([]byte("again"), 0); err != nil {
				t.Error(err)
			}
			if err := h.Close(false); err != nil {
				t.Error(err)
			}
		})
		close(start)
		wg.Wait()
		if got := markOf(t, filepath.Join(dir, name)); !got.noResume {
			t.Fatalf("round %d: the piece is marked as %q", i, got)
		}
	}
}

// A client asks for the size of the file that it goes on with, and the file is
// gone when it opens it. What it sends has the gap of all that was there, so it
// is refused, and nothing is left of it. An upload that says nothing of the kind
// begins wherever it likes, as on sshfs.
func TestResumeWhatIsGone(t *testing.T) {
	t.Parallel()
	asks := func(name string) step {
		return func(t *testing.T, s *Session) {
			t.Helper()
			if fi, err := s.Stat(name); err != nil || fi.Size() != 6 {
				t.Fatalf("Stat = %v, %v", fi, err)
			}
		}
	}
	asksMany := func(t *testing.T, s *Session) {
		t.Helper()
		for i := range maxLast {
			name := fmt.Sprintf("many%d", i)
			if err := s.views[0].root.WriteFile(name, []byte("123456"), 0o600); err != nil {
				t.Fatal(err)
			}
			asks("/"+name)(t, s)
		}
	}
	goes := func(t *testing.T, s *Session) { // another program takes it
		t.Helper()
		if err := s.views[0].root.Remove("x"); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct {
		steps []step
		fl    OpenFlags
		off   int64
		want  error
	}{
		"WinSCP":                     {[]step{asks("/x"), goes}, winscpResume, 6, ErrPastEnd},
		"OpenSSH":                    {[]step{asks("/x"), goes}, reput, 6, ErrPastEnd},
		"OpenSSH, not asked":         {[]step{goes}, reput, 6, ErrPastEnd},
		"from the beginning":         {[]step{asks("/x"), goes}, winscpResume, 0, nil},
		"OpenSSH from the beginning": {[]step{asks("/x"), goes}, reput, 0, nil},
		"somewhere else":             {[]step{asks("/x"), goes}, winscpResume, 9, nil},
		"not asked":                  {[]step{goes}, winscpResume, 6, nil},
		"asked for another":          {[]step{asks("/x"), asks("/other"), goes}, winscpResume, 6, ErrPastEnd},
		"asked for many others":      {[]step{asks("/x"), asksMany, goes}, winscpResume, 6, nil},
		"cut on purpose":             {[]step{asks("/x"), goes}, put, 6, nil},
		"created, and appended to":   {[]step{asks("/x"), goes}, OpenFlags{Write: true, Creat: true, Excl: true, Append: true}, 6, ErrPastEnd},
		"created":                    {[]step{asks("/x"), goes}, OpenFlags{Write: true, Creat: true, Excl: true}, 6, nil},
		"removed itself": {[]step{asks("/x"), func(t *testing.T, s *Session) {
			t.Helper()
			if err := s.Remove("/x"); err != nil {
				t.Fatal(err)
			}
		}}, winscpResume, 6, nil},
		"moved itself": {[]step{asks("/x"), func(t *testing.T, s *Session) {
			t.Helper()
			if _, err := s.Move("/x", "/y", false); err != nil {
				t.Fatal(err)
			}
		}}, winscpResume, 6, nil},
	} {
		for _, atomic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, atomic=%v", name, atomic), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				mustWrite(t, filepath.Join(dir, "x"), "123456")
				mustWrite(t, filepath.Join(dir, "other"), "123456")
				opts := DefaultMountOptions()
				opts.AtomicUploads = atomic
				s := as(t, inbox(t, dir, opts), "alice", "full")
				for _, step := range tt.steps {
					step(t, s)
				}
				h, err := s.OpenWrite("/x", tt.fl)
				if err != nil {
					t.Fatal(err)
				}
				for i, data := range []string{"789", "0"} {
					if _, err := h.WriteAt([]byte(data), tt.off+int64(3*i)); !errors.Is(err, tt.want) {
						t.Errorf("write %d: %v, want %v", i, err, tt.want)
					}
				}
				err = h.Close(false)
				if h.Refused() != (tt.want != nil) || atomic && !errors.Is(err, tt.want) || !atomic && err != nil {
					t.Errorf("close: %v, refused %v", err, h.Refused())
				}
				want := strings.Repeat("\x00", int(tt.off)) + "7890"
				if got, there := contents(t, dir)["x"]; there != (tt.want == nil) || there && got != want {
					t.Errorf("x is there: %v, %q, want %q", there, got, want)
				}
				// It means nothing for what the client does next.
				if tt.want != nil {
					mustWrite(t, filepath.Join(dir, "x"), "it is back")
					if actual, err := s.RemoveAt("/x"); err != nil || actual != "" {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
				}
			})
		}
	}
}

// needGaps skips a test where the file system does not find gaps in files.
func needGaps(t *testing.T) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("x"), 1<<20); err != nil {
		t.Fatal(err)
	}
	if gap, ok := firstGap(f, 0, 0); !ok || gap != 0 {
		if os.Getenv("GOSFTPD_TEST_REQUIRE_SANDBOX") != "" {
			t.Fatal("the file system does not find gaps")
		}
		t.Skip("the file system does not find gaps")
	}
}

// The search finds the first gap that began at its start or later, wherever in
// the file it begins to look.
func TestFirstGap(t *testing.T) {
	t.Parallel()
	needGaps(t)
	f, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// In MiB: data, a gap at 1, data at 2 and 3, a gap at 4, data at 5.
	for _, at := range []int64{0, 2, 3, 5} {
		if _, err := f.WriteAt(bytes.Repeat([]byte("x"), 1<<20), at<<20); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct{ start, from, want float64 }{
		{0, 0, 1},
		{0.5, 0.5, 1},
		{1, 1, 1},
		{1.5, 1.5, 1.5},
		{0, 1, 4}, // the gap at 1 may have begun below
		{0, 1.5, 4},
		{2, 2, 4},
		{0, 2, 4},
		{0, 2.5, 4},
		{0, 3.75, 4},
		{0, 4.5, 6},
		{5, 5, 6},
		{0, 5.5, 6},
	} {
		at := func(mib float64) int64 { return int64(mib * (1 << 20)) }
		gap, ok := firstGap(f, at(tt.start), at(tt.from))
		if !ok && tt.want == 6 {
			continue // macOS may say so when there is none
		}
		if !ok || gap != at(tt.want) {
			t.Errorf("firstGap(%v, %v MiB) = %v MiB, %v, want %v MiB", tt.start, tt.from, float64(gap)/(1<<20), ok, tt.want)
		}
	}
}

type part struct{ from, to int64 }

// writeParts writes parts of a file; the last one marks it, as one does
// after some time.
func writeParts(t *testing.T, h *WriteHandle, parts []part) {
	t.Helper()
	for i, p := range parts {
		if i == len(parts)-1 {
			h.markDue.Store(0)
		}
		if _, err := h.WriteAt(bytes.Repeat([]byte("x"), int(p.to-p.from)), p.from); err != nil {
			t.Fatal(err)
		}
	}
}

// afterPowerCut leaves a file as a power cut may: of what an upload wrote
// from the offset from on, only the parts got to the disk.
func afterPowerCut(t *testing.T, path string, from int64, parts []part) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(from)
	for _, p := range parts {
		if err == nil {
			_, err = f.WriteAt(bytes.Repeat([]byte("x"), int(p.to-p.from)), p.from)
		}
	}
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

// A server that is killed cannot cut off what landed above a gap: the first
// resume does, and asks the client to come again. What the file had before
// the upload that was killed stays as it is, with the gaps that are its own.
func TestResumeAfterCrash(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	const mib = 1 << 20
	for _, tt := range []struct {
		name string
		old  []part // of an upload that ended well, which the killed one continued
		new  []part
		cut  int64 // the size the file is cut to, or -1
		end  bool  // the connection broke instead
	}{
		{"no gap", nil, []part{{0, 3 * mib}}, -1, false},
		{"a gap near the end", nil, []part{{0, 3 * mib}, {4 * mib, 5 * mib}}, 2 * mib, false},
		{"a gap far back", nil, []part{{0, mib}, {gapRange + 4*mib, gapRange + 6*mib}}, -1, false},
		{"a gap far back and one near the end", nil, []part{{0, mib}, {gapRange + 4*mib, gapRange + 6*mib}, {gapRange + 7*mib, gapRange + 8*mib}}, gapRange + 5*mib, false},
		{"gaps of the older part", []part{{mib, 2 * mib}, {3 * mib, 4 * mib}}, []part{{4 * mib, 5 * mib}}, -1, false},
		{"a gap behind gaps of the older part", []part{{mib, 2 * mib}, {3 * mib, 4 * mib}}, []part{{4 * mib, 6 * mib}, {7 * mib, 8 * mib}}, 5 * mib, false},
		{"a gap close behind the older part", []part{{0, 2 * mib}}, []part{{2 * mib, 2*mib + mib/2}, {3 * mib, 4 * mib}}, 2 * mib, false},
		{"nothing right behind the older part", []part{{0, 2 * mib}}, []part{{3 * mib, 4 * mib}}, 2 * mib, false},
		{"nothing right behind an older part far back", []part{{0, 2 * mib}}, []part{{gapRange + 3*mib, gapRange + 4*mib}}, -1, false},
		{"gaps of the older part, and no crash", []part{{mib, 2 * mib}, {3 * mib, 4 * mib}}, []part{{4 * mib, 5 * mib}}, -1, true},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "a.bin")
		s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
		fl, from := put, int64(0)
		if tt.old != nil {
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			writeParts(t, h, tt.old)
			if err := h.Close(false); err != nil {
				t.Fatal(err)
			}
			fl, from = reput, tt.old[len(tt.old)-1].to
		}
		h, err := s.OpenWrite("a.bin", fl)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		t.Cleanup(func() { _ = h.f.Close() })
		if tt.end {
			writeParts(t, h, tt.new)
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
		} else {
			writeParts(t, h, []part{{from, from + mib}})
			afterPowerCut(t, path, from, tt.new)
		}
		if got := markOf(t, path); got.user != "alice" || got.running() == tt.end {
			t.Fatalf("%s: marked as %q", tt.name, got)
		}

		size := tt.new[len(tt.new)-1].to
		s = as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
		if tt.cut >= 0 {
			if _, err := s.OpenWrite("a.bin", reput); !errors.Is(err, ErrCutBack) {
				t.Fatalf("%s: the first resume: %v, want ErrCutBack", tt.name, err)
			}
			if got := markOf(t, path); got != (mark{user: "alice", size: tt.cut}) {
				t.Errorf("%s: marked as %q", tt.name, got)
			}
			size = tt.cut
			if fi, err := s.Stat("a.bin"); err != nil || fi.Size() != size { // as reput does
				t.Errorf("%s: Stat = %v, %v", tt.name, fi, err)
			}
		}
		h, err = s.OpenWrite("a.bin", reput)
		if err != nil {
			t.Fatalf("%s: the resume: %v", tt.name, err)
		}
		if off, _ := h.StartOffset(); off != size {
			t.Errorf("%s: resumed at %d, want %d", tt.name, off, size)
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
	}
}

// Who may replace a file may continue anybody's upload that a crash broke
// off, and gets no gap either; the piece stays its user's.
func TestResumeOthersAfterCrash(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	h, err := as(t, inbox(t, dir, opts), "alice", "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	writeParts(t, h, []part{{0, 3 << 20}, {4 << 20, 5 << 20}})
	tbl := inbox(t, dir, opts)
	carol := as(t, tbl, "carol", "readwrite")
	if _, err := carol.OpenWrite("a.bin", reput); !errors.Is(err, ErrCutBack) {
		t.Fatalf("the first resume: %v, want ErrCutBack", err)
	}
	if got := markOf(t, path); got != (mark{user: "alice", size: 2 << 20}) {
		t.Errorf("marked as %q", got)
	}
	resumes(t, as(t, tbl, "alice", "upload"), "a.bin", "the piece", nil)
}

// Only a gap that a crash left in an upload of the user is cut off: not one
// that the client left itself, nor one in what others continue or the host
// has changed. Under "own" nobody may continue such a file; where everyone
// may append, they get it as it is.
func TestGapLeftAlone(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	const size = 2<<20 + 3
	for _, tt := range []struct{ name, user, then string }{
		{"in an upload that broke off", "alice", "close"},
		{"in somebody else's upload", "bob", ""},
		{"in a file that the host changed", "alice", "touch"},
		{"of a client that writes here and there", "alice", "write"},
	} {
		for _, policy := range []ResumeMode{ResumeOwn, ResumeAppendOnly} {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.bin")
			opts := DefaultMountOptions()
			opts.Resume = policy
			h := killed(t, as(t, inbox(t, dir, opts), "alice", "upload"), "a.bin", "start")
			h.markDue.Store(0)
			if _, err := h.WriteAt([]byte("end"), size-3); err != nil {
				t.Fatal(err)
			}
			if !markOf(t, path).running() {
				t.Fatalf("a gap %s: marked as %q", tt.name, markOf(t, path))
			}
			switch tt.then {
			case "close":
				if err := h.Close(true); err != nil {
					t.Fatal(err)
				}
			case "touch":
				later := time.Now().Add(2 * markFits)
				if err := os.Chtimes(path, later, later); err != nil {
					t.Fatal(err)
				}
			case "write": // the gap is still there when the mark is due again
				h.markDue.Store(0)
				if _, err := h.WriteAt([]byte("d"), size-1); err != nil {
					t.Fatal(err)
				}
			}
			h, err := as(t, inbox(t, dir, opts), tt.user, "upload").OpenWrite("a.bin", reput)
			if policy == ResumeOwn {
				if !errors.Is(err, ErrNotOwnUpload) {
					t.Errorf("%s, a gap %s: %v, want ErrNotOwnUpload", policy, tt.name, err)
				}
			} else if err != nil {
				t.Errorf("%s, a gap %s: %v", policy, tt.name, err)
			}
			if err == nil {
				if off, _ := h.StartOffset(); off != size {
					t.Errorf("%s, a gap %s: resumed at %d", policy, tt.name, off)
				}
				if err := h.Close(false); err != nil {
					t.Fatal(err)
				}
			}
			if fi, err := os.Stat(path); err != nil || fi.Size() != size {
				t.Errorf("%s, a gap %s: the file: %v, %v", policy, tt.name, fi, err)
			}
		}
	}
}

// A write that was about to mark the file when the upload ended leaves it
// alone.
func TestMarkAfterTheEnd(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	h, err := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	h.markDue.Store(0)
	h.marking.Lock()
	written := make(chan error, 1)
	go func() {
		_, err := h.WriteAt([]byte("all"), 0)
		written <- err
	}()
	for start := time.Now(); h.markDue.Load() == 0 && time.Since(start) < 10*time.Second; {
		time.Sleep(time.Millisecond)
	}
	h.markDue.Store(markNever) // as ended does first
	h.marking.Unlock()
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{}) {
		t.Errorf("marked as %+v", got)
	}
	h.ended(false)
	h.lose(0) // a write that comes late, and finds that the file is not in order
	if got := markOf(t, filepath.Join(dir, "a.bin")); got != (mark{user: "alice", size: 3}) {
		t.Errorf("marked as %q once the upload has ended", got)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
}

// Clients that open a file without APPEND can ask for its size only then, as
// PuTTY and FileZilla do. So the OPEN cuts off what a crash damaged and goes
// on: those resume in the right place. A client that asked before goes on
// behind the end, and is refused until it opens the file again.
func TestResumeWithoutAppendAfterCrash(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	const mib = 1 << 20
	const cut, size = 2 * mib, 5 * mib
	rest := bytes.Repeat([]byte("r"), 4096)
	for _, way := range []struct {
		name  string
		perm  string
		fl    OpenFlags
		plain bool // the user may replace the file
		older bool // the upload that crashed replaced a file that was not the user's
	}{
		{"an own piece", "upload", writeOff, false, false},
		{"a file to replace", "readwrite", writeOff, true, false},
		{"a file to replace, with CREAT", "readwrite", winscpResume, true, false},
		{"a file to replace that was somebody else's", "readwrite", writeOff, true, true},
	} {
		opts := DefaultMountOptions()
		if way.plain {
			opts.OnConflict = ConflictOverwrite
		}
		crashed := func() (*Session, string) {
			t.Helper()
			dir := t.TempDir()
			path := filepath.Join(dir, "a.bin")
			if way.older {
				mustWrite(t, path, "of the host")
			}
			h, err := as(t, inbox(t, dir, opts), "alice", way.perm).OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.f.Close() })
			for _, p := range []part{{0, 3 * mib}, {4 * mib, size}} {
				if _, err := h.WriteAt(bytes.Repeat([]byte("x"), int(p.to-p.from)), p.from); err != nil {
					t.Fatal(err)
				}
			}
			return as(t, inbox(t, dir, opts), "alice", way.perm), path
		}
		open := func(s *Session) *WriteHandle {
			t.Helper()
			h, err := s.OpenWrite("a.bin", way.fl)
			if err != nil {
				t.Fatalf("%s: %v", way.name, err)
			}
			if fi, err := s.Stat("a.bin"); err != nil || fi.Size() != cut {
				t.Fatalf("%s: the client is told %v, %v, want %d", way.name, fi, err, cut)
			}
			return h
		}
		left := mark{user: "alice", size: cut}
		if way.older {
			left.user = ""
		}

		s, path := crashed()
		h := open(s)
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
		if got := markOf(t, path); got != left {
			t.Errorf("%s, closed without a write: marked as %q", way.name, got)
		}

		s, path = crashed()
		h = open(s)
		if err := h.truncate(size); !errors.Is(err, ErrCutBack) {
			t.Errorf("%s: a truncation that hides the cut: %v", way.name, err)
		}
		for i := range 2 {
			if _, err := h.WriteAt(rest, int64(cut+i*len(rest))); err != nil {
				t.Fatalf("%s, from the size it has now: %v", way.name, err)
			}
		}
		if err := errors.Join(h.truncate(cut+int64(3*len(rest))), h.truncate(cut+int64(2*len(rest))), h.Close(false)); err != nil || h.Refused() {
			t.Errorf("%s: %v, refused %v", way.name, err, h.Refused())
		}
		if got, want := readFile(t, path), strings.Repeat("x", cut)+strings.Repeat("r", 2*len(rest)); got != want {
			t.Errorf("%s: %d bytes that are not those sent, want %d", way.name, len(got), len(want))
		}
		if got := markOf(t, path); got != (mark{}) {
			t.Errorf("%s, resumed to the end: marked as %q", way.name, got)
		}

		s, path = crashed()
		h = open(s)
		for i, off := range []int64{size, cut, 0} {
			if n, err := h.WriteAt(rest, off); n != 0 || !errors.Is(err, ErrCutBack) {
				t.Errorf("%s, from the size it had: write %d: %d, %v, want ErrCutBack", way.name, i, n, err)
			}
		}
		for _, n := range []int64{size, cut, 0} { // what clients do when a write failed
			if err := h.truncate(n); !errors.Is(err, ErrCutBack) {
				t.Errorf("%s, from the size it had: a truncation to %d: %v", way.name, n, err)
			}
		}
		if err := h.Close(false); err != nil || !h.Refused() {
			t.Errorf("%s: %v, refused %v", way.name, err, h.Refused())
		}
		if got := readFile(t, path); got != strings.Repeat("x", cut) {
			t.Errorf("%s: a resume that was refused left %d bytes", way.name, len(got))
		}
		if got := markOf(t, path); got != left {
			t.Errorf("%s, refused: marked as %q", way.name, got)
		}
		h = open(s)
		if _, err := h.WriteAt(rest, cut); err != nil {
			t.Errorf("%s, once more: %v", way.name, err)
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}

		if !way.plain {
			continue
		}
		s, path = crashed()
		h = open(s)
		if _, err := h.WriteAt(rest, 0); err != nil {
			t.Errorf("%s, from the beginning: %v", way.name, err)
		}
		if err := errors.Join(h.truncate(int64(len(rest))), h.Close(false)); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, path); got != string(rest) {
			t.Errorf("%s, sent again: %d bytes", way.name, len(got))
		}
	}
}

// Nobody may continue a file by the mark of an upload that replaced it
// without its being the user's own, and it is gone when that upload ends well.
func TestNobodysMark(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	for _, fl := range []OpenFlags{put, writeOff, reput} {
		for _, end := range []string{"well", "broken off", "killed"} {
			mustWrite(t, path, "of the host")
			h, err := as(t, inbox(t, dir, opts), "alice", "readwrite").OpenWrite("a.bin", fl)
			if err != nil {
				t.Fatal(err)
			}
			from := h.openSize.Load()
			for i := range int64(2) {
				if _, err := h.WriteAt([]byte("more"), from+4*i); err != nil {
					t.Fatal(err)
				}
			}
			if got := markOf(t, path); !got.running() || got.user != "" || got.from != from {
				t.Errorf("%+v, under way: marked as %q", fl, got)
			}
			if end == "killed" {
				t.Cleanup(func() { _ = h.f.Close() })
				resumes(t, as(t, inbox(t, dir, opts), "alice", "upload"), "a.bin", "without the permission to replace", ErrNotOwnUpload)
				continue
			}
			if err := h.Close(end == "broken off"); err != nil {
				t.Fatal(err)
			}
			want := mark{}
			if end == "broken off" {
				want.size = from + 8
			}
			if got := markOf(t, path); got != want {
				t.Errorf("%+v, ended %s: marked as %q, want %q", fl, end, got, want)
			}
		}
	}
}

// A rename says that such a file is whole, and ends its mark. After a crash it
// can have a gap all the same, for which gosftpd looks only when the user may
// replace the file.
func TestRenameEndsNobodysMark(t *testing.T) {
	t.Parallel()
	needMarks(t)
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	for _, tt := range []struct {
		killed bool
		perm   string
		ends   bool
	}{
		{false, "list,write,rename", true},
		{false, "full", true},
		{true, "list,write,rename", false},
		{true, "full", true},
	} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "of the host")
		h, err := as(t, inbox(t, dir, opts), "bob", "full").OpenWrite("/x", writeOff)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.f.Close() })
		for i := range int64(2) {
			if _, err := h.WriteAt([]byte("more"), 4*i); err != nil {
				t.Fatal(err)
			}
		}
		if !tt.killed {
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
		}
		before := markOf(t, filepath.Join(dir, "x"))
		if before == (mark{}) || before.user != "" || before.running() != tt.killed {
			t.Errorf("%+v: marked as %q", tt, before)
		}
		renames(nil)(t, as(t, inbox(t, dir, opts), "alice", tt.perm))
		if got := markOf(t, filepath.Join(dir, "y")); (got == mark{}) != tt.ends || got != (mark{}) && got != before {
			t.Errorf("%+v: renamed, it is marked as %q", tt, got)
		}
	}
}

// Whenever writes run side by side the file has a mark, so that whoever goes
// on after a crash looks for a gap. An upload of one write needs none.
func TestMarkBeforeSecondWrite(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	h, err := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	if _, err := h.WriteAt([]byte("1234"), 0); err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, path); got != (mark{}) {
		t.Errorf("after the first write: marked as %q", got)
	}
	f, err := os.Open(path) // its mark can be changed, and nothing written
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	file := h.f
	h.f = f
	_, err = h.WriteAt([]byte("5678"), 4)
	h.f = file
	if err == nil {
		t.Fatal("the second write succeeded")
	}
	if got := markOf(t, path); !got.running() || got.user != "alice" {
		t.Errorf("when the second write is about to change the file: marked as %q", got)
	}
}

// A write that comes while another one marks the file waits for the mark: it
// can be the one that lands, and leave the gap, when gosftpd is killed.
func TestMarkBeforeOtherWrites(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	h, err := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload").OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	if _, err := h.WriteAt([]byte("1234"), 0); err != nil {
		t.Fatal(err)
	}
	h.there.mu.Lock() // the mark needs it: the second write stops halfway
	var writes sync.WaitGroup
	writes.Go(func() {
		if _, err := h.WriteAt([]byte("5678"), 4); err != nil {
			t.Error(err)
		}
	})
	for h.marking.TryLock() {
		h.marking.Unlock()
		runtime.Gosched()
	}
	writes.Go(func() {
		if _, err := h.WriteAt([]byte("9012"), 8); err != nil {
			t.Error(err)
		}
	})
	for range 20 {
		time.Sleep(time.Millisecond)
		if h.ahead.Load() {
			t.Error("the other writes take the file for marked")
			break
		}
		if fi, err := os.Stat(path); err != nil || fi.Size() != 4 {
			t.Errorf("a write has landed before the mark: %v, %v", fi, err)
			break
		}
	}
	h.there.mu.Unlock()
	writes.Wait()
	if got := markOf(t, path); !got.running() || !h.ahead.Load() {
		t.Errorf("then: marked as %q, ahead %v", got, h.ahead.Load())
	}
}

// Who renames a file says that it is whole, so nobody goes on with an upload
// that ended well then, though it could have been one that its client had
// cancelled. A piece that is only moved stays one.
func TestResumeAfterRename(t *testing.T) {
	t.Parallel()
	needMarks(t)
	back := func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := s.Move("/y", "/x", false); err != nil {
			t.Fatal(err)
		}
	}
	times := func(t *testing.T, s *Session) {
		t.Helper()
		if err := s.Setstat("/y", Attrs{Atime: time.Now(), Mtime: time.Now(), HasTimes: true}); err != nil {
			t.Fatal(err)
		}
	}
	again := func(t *testing.T, s *Session) {
		t.Helper()
		piece(t, s, "/y", "a piece")
	}
	for _, tt := range []struct {
		name  string
		steps []step
		file  string
		want  error
	}{
		{"it ended well", []step{sends("whole")}, "/x", nil},
		{"it ended well, renamed", []step{sends("whole"), renames(nil)}, "/y", ErrNotOwnUpload},
		{"it ended well, renamed twice", []step{sends("whole"), renames(nil), back}, "/x", ErrNotOwnUpload},
		{"it ended well, its times set", []step{sends("whole"), renames(nil), times, back}, "/x", ErrNotOwnUpload},
		{"it ended well, renamed, sent again, renamed", []step{sends("whole"), renames(nil), again, lists("/"), back}, "/x", ErrNotOwnUpload},
		{"it ended well, sent again, renamed", []step{sends("whole"), breaksOff, lists("/"), renames(nil)}, "/y", ErrNotOwnUpload},
		{"it broke off, renamed", []step{breaksOff, renames(nil)}, "/y", nil},
		{"it broke off, renamed twice", []step{breaksOff, renames(nil), back}, "/x", nil},
		{"it broke off, sent again, renamed", []step{breaksOff, breaksOff, lists("/"), renames(nil)}, "/y", nil},
		{"renamed, then the name was sent again", []step{sends("whole"), renames(nil), breaksOff}, "/x", nil},
	} {
		dir := t.TempDir()
		tbl := inbox(t, dir, DefaultMountOptions())
		s := as(t, tbl, "alice", "full")
		for _, do := range tt.steps {
			do(t, s)
		}
		resumes(t, s, tt.file, tt.name, tt.want)
		resumes(t, as(t, tbl, "alice", "full"), tt.file, tt.name+", on another connection", tt.want)
	}
}

// A connection that breaks right after the last byte can take the server
// minutes to end. Until then the client has connected again, found the file
// at its full size and renamed it: it is whole, whatever the end of the old
// connection says. Nobody goes on with it, and it can be renamed again.
func TestRenameWhileOldConnectionLasts(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const sent = "all of it"
	writes := func(t *testing.T, h *WriteHandle) {
		t.Helper()
		if _, err := h.WriteAt([]byte(" and more"), int64(len(sent))); err != nil {
			t.Fatal(err)
		}
	}
	fails := func(t *testing.T, h *WriteHandle) {
		t.Helper()
		if err := failWrite(t, h, " and more", int64(len(sent)), 0); err == nil {
			t.Fatal("the write did not fail")
		}
	}
	refused := func(t *testing.T, h *WriteHandle) {
		t.Helper()
		if _, err := h.WriteAt([]byte("too much"), 20); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("a write beyond max_file_size: %v", err)
		}
	}
	leavesGap := func(t *testing.T, h *WriteHandle) {
		t.Helper()
		if _, err := h.WriteAt([]byte("."), 17); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct {
		before func(t *testing.T, h *WriteHandle) // it lacks bytes since, and gosftpd knows
		by     string                             // who renames it
		then   func(t *testing.T, h *WriteHandle) // before the old connection ends
		want   mark
		piece  bool // it can be continued
	}{
		"by a new connection":         {nil, "alice", nil, mark{}, false},
		"which goes on after that":    {nil, "alice", writes, mark{user: "alice", size: 18}, true},
		"which is refused more later": {nil, "alice", refused, mark{user: "alice", size: 9}, true},
		"which has lost the rest":     {fails, "alice", nil, mark{user: "alice", size: 9}, true},
		"which was refused the rest":  {refused, "alice", nil, mark{user: "alice", size: 9}, true},
		"which has left a gap":        {leavesGap, "alice", nil, mark{user: "alice", size: 18, noResume: true}, false},
		"by another user":             {nil, "bob", nil, mark{user: "alice", size: 9}, true},
		"by itself":                   {nil, "", nil, mark{user: "alice", size: 9}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			opts := DefaultMountOptions()
			opts.MaxFileSize = 20
			tbl := inbox(t, dir, opts)
			old := as(t, tbl, "alice", "full")
			h := killed(t, old, "/x", sent[:3])
			if _, err := h.WriteAt([]byte(sent[3:]), 3); err != nil {
				t.Fatal(err)
			}
			if tt.before != nil {
				tt.before(t, h)
			}
			by := old
			if tt.by != "" {
				by = as(t, tbl, tt.by, "full")
			}
			renames(nil)(t, by)
			path := filepath.Join(dir, "y")
			if got := markOf(t, path); (got == mark{}) != (tt.by == "alice" && tt.before == nil) {
				t.Errorf("renamed: marked as %q", got)
			}
			if tt.then != nil {
				written := h.Written()
				tt.then(t, h)
				if got := markOf(t, path); h.Written() > written && (!got.running() || got.user != "alice") {
					t.Errorf("written to since: marked as %q", got)
				}
			}
			nextTick(t, t.TempDir()) // else a change of its mark seems to have changed nothing
			if err := h.Close(true); err != nil {
				t.Fatal(err)
			}
			if got := markOf(t, path); got != tt.want {
				t.Errorf("at the end marked as %q, want %q", got, tt.want)
			}
			want := ErrNotOwnUpload
			if tt.piece {
				want = nil
			}
			for what, tbl := range map[string]*Table{"": tbl, ", after a restart": inbox(t, dir, DefaultMountOptions())} {
				s := as(t, tbl, "alice", "full")
				resumes(t, s, "/y", name+what, want)
			}
		})
	}
}

// And nobody takes it for a piece meanwhile or later, whose user would mean the
// newer file by its name, unless gosftpd knows that it lacks bytes.
func TestRenamedWhileOldConnectionLasts(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const whole, holed = "all of it", "all of it\x00\x00\x00."
	for name, tt := range map[string]struct {
		sent    string
		renamed bool
		want    map[string]string
	}{
		"renamed":             {whole, true, map[string]string{"y": whole, "x (1)": "newer"}},
		"not renamed":         {whole, false, map[string]string{"y": "newer", "x": whole}},
		"renamed, with a gap": {holed, true, map[string]string{"y": "newer", "x": holed}},
	} {
		for _, ended := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, ended %v", name, ended), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				tbl := inbox(t, dir, DefaultMountOptions())
				old, s := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
				name := "/x"
				if tt.renamed {
					name = "/x.part"
				}
				h := killed(t, old, name, whole)
				if tt.sent == holed {
					if _, err := h.WriteAt([]byte("."), 12); err != nil {
						t.Fatal(err)
					}
				}
				if tt.renamed {
					if _, err := s.Move(name, "/x", false); err != nil {
						t.Fatal(err)
					}
				}
				if ended {
					if err := h.Close(true); err != nil {
						t.Fatal(err)
					}
				}
				sends("newer")(t, s)
				lists("/")(t, s) // it sees both
				movesTo("/y")(t, s)
				wantFiles(t, dir, tt.want)
			})
		}
	}
}

// When gosftpd is killed then, the next one looks for the gap.
func TestRenamedWithGapThenKilled(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	h, err := as(t, tbl, "alice", "full").OpenWrite("/z", put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	writeParts(t, h, []part{{0, soundSize + gapMargin}, {soundSize + gapMargin + 1<<18, damagedSize}})
	if _, err := as(t, tbl, "alice", "full").Move("/z", "/x", false); err != nil {
		t.Fatal(err)
	}
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	for _, do := range []step{asks(damagedSize), opens(winscpResume, ErrCutBack), asks(soundSize)} {
		do(t, s)
	}
}

// A resume that begins behind the end of the file comes from a client that
// has another size in mind, and would leave a gap. A write of nothing does not
// say where it begins.
func TestResumeBehindTheEnd(t *testing.T) {
	t.Parallel()
	for _, fl := range []OpenFlags{reput, writeOff} {
		dir := t.TempDir()
		path := filepath.Join(dir, "a.bin")
		s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
		piece(t, s, "a.bin", "1234")
		h, err := s.OpenWrite("a.bin", fl)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := h.WriteAt(nil, 4); n != 0 || err != nil {
			t.Errorf("%+v: an empty write: %d, %v", fl, n, err)
		}
		for _, off := range []int64{5, 4} {
			if n, err := h.WriteAt([]byte("5678"), off); n != 0 || !errors.Is(err, ErrPastEnd) {
				t.Errorf("%+v: a write at %d: %d, %v, want ErrPastEnd", fl, off, n, err)
			}
		}
		if err := h.truncate(12); !errors.Is(err, ErrPastEnd) {
			t.Errorf("%+v: a truncation: %v, want ErrPastEnd", fl, err)
		}
		if err := h.Close(false); err != nil || !h.Refused() {
			t.Errorf("%+v: %v, refused %v", fl, err, h.Refused())
		}
		if got := readFile(t, path); got != "1234" {
			t.Errorf("%+v: the file is %q", fl, got)
		}
		resumes(t, s, "a.bin", "once more", nil)
	}
}
