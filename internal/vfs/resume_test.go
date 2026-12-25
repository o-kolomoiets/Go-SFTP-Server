// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

var (
	reput    = OpenFlags{Write: true, Creat: true, Append: true} // OpenSSH reput
	writeOff = OpenFlags{Write: true}                            // Cyberduck
)

// anyFile returns the default options with resume = "append-only", which
// lets users continue every file they may write, not only their own uploads.
func anyFile() MountOptions {
	opts := DefaultMountOptions()
	opts.Resume = ResumeAppendOnly
	return opts
}

func TestResumeAppendOnly(t *testing.T) {
	t.Parallel()

	for _, fl := range []OpenFlags{reput, writeOff} {
		tbl, base := permFixture(t, anyFile()) // inbox/a.txt = "original"
		s := session(t, tbl, "partner", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})

		h, err := s.OpenWrite("/a.txt", fl)
		if err != nil {
			t.Fatalf("%+v: %v", fl, err)
		}
		if off, ok := h.StartOffset(); !ok || off != 8 || h.Path() != "/a.txt" || h.Conflict() != ConflictNone {
			t.Errorf("%+v: start %d %v, path %q, conflict %q", fl, off, ok, h.Path(), h.Conflict())
		}
		// DoD M2: writing at offset 0 into an existing file is refused.
		if _, err := h.WriteAt([]byte("EVIL"), 0); !errors.Is(err, ErrImmutable) {
			t.Errorf("%+v: write below the start: %v", fl, err)
		}
		if _, err := h.WriteAt([]byte(" and more"), 8); err != nil {
			t.Errorf("%+v: append: %v", fl, err)
		}
		if err := s.Setstat("/a.txt", Attrs{Size: 4, HasSize: true}); !errors.Is(err, ErrImmutable) {
			t.Errorf("%+v: truncate below the start: %v", fl, err)
		}
		if err := s.Setstat("/a.txt", Attrs{Size: 12, HasSize: true}); err != nil {
			t.Errorf("%+v: truncate above the start: %v", fl, err)
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original and" {
			t.Errorf("%+v: a.txt = %q", fl, got)
		}
	}
}

func TestResumeModes(t *testing.T) {
	t.Parallel()

	off := DefaultMountOptions()
	off.Resume = ResumeOff
	tbl, _ := permFixture(t, off)
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})
	if _, err := s.OpenWrite("/a.txt", reput); !errors.Is(err, ErrResumeDisabled) {
		t.Errorf("resume = off: %v", err)
	}

	// Reading users cannot resume.
	tbl, _ = permFixture(t, DefaultMountOptions())
	r := session(t, tbl, "r", []Grant{{Mount: "inbox", Perm: mustPerm(t, "read")}})
	if _, err := r.OpenWrite("/a.txt", reput); !errors.Is(err, ErrDenied) {
		t.Errorf("read preset: %v", err)
	}

	// Overwrite policy: WRITE without APPEND is a plain write with the
	// overwrite permission; APPEND never writes below the old end, so a
	// client that sends offset 0 for an append cannot clobber the file.
	ow := DefaultMountOptions()
	ow.OnConflict = ConflictOverwrite
	tbl, _ = permFixture(t, ow)
	full := session(t, tbl, "f", []Grant{{Mount: "inbox", Perm: PermAll}})
	h, err := full.OpenWrite("/a.txt", writeOff)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.StartOffset(); ok || h.Conflict() != ConflictOverwritten {
		t.Errorf("overwrite + overwrite permission: guarded = %v, conflict %q", ok, h.Conflict())
	}
	if _, err := h.WriteAt([]byte("O"), 0); err != nil {
		t.Errorf("plain write: %v", err)
	}
	_ = h.Close(false)
	h, err = full.OpenWrite("/a.txt", OpenFlags{Write: true, Append: true, Creat: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("XY"), 0); !errors.Is(err, ErrImmutable) {
		t.Errorf("APPEND at offset 0 with overwrite: %v", err)
	}
	_ = h.Close(false)
	ow.Resume = ResumeAppendOnly
	tbl, _ = permFixture(t, ow)
	up := session(t, tbl, "p", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	for _, fl := range []OpenFlags{reput, writeOff} {
		h, err = up.OpenWrite("/a.txt", fl)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := h.StartOffset(); !ok {
			t.Errorf("%+v: overwrite without the overwrite permission is not guarded", fl)
		}
		_ = h.Close(false)
	}
}

func TestStatRedirect(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions())
	s := session(t, tbl, "partner", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	other := session(t, tbl, "other", []Grant{{Mount: "inbox", Perm: PermAll}})

	if _, err := upload(t, s, "/a.txt", put, "new data"); err != nil { // goes to "a (1).txt"
		t.Fatal(err)
	}
	// paramiko put(confirm=True) compares the size: the copy answers.
	for name, fn := range map[string]func(string) (os.FileInfo, error){"Stat": s.Stat, "Lstat": s.Lstat} {
		fi, err := fn("/a.txt")
		if err != nil || fi.Size() != int64(len("new data")) {
			t.Errorf("%s(/a.txt) = %v, %v; want the copy", name, fi, err)
		}
	}
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := s.Setstat("/a.txt", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil {
		t.Errorf("Setstat through the redirect: %v", err)
	}
	if fi, _ := os.Stat(filepath.Join(base, "inbox", "a (1).txt")); !fi.ModTime().Equal(when) {
		t.Errorf("copy mtime = %v", fi.ModTime())
	}
	if fi, _ := os.Stat(filepath.Join(base, "inbox", "a.txt")); fi.ModTime().Equal(when) {
		t.Error("original mtime changed")
	}
	// Other sessions see the original.
	if fi, err := other.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("other session: %v, %v", fi, err)
	}
	// Opening the path again ends the redirect.
	f, err := other.OpenRead("/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := s.OpenWrite("/a.txt", OpenFlags{Write: true, Creat: true, Excl: true}); !errors.Is(err, ErrExists) {
		t.Fatalf("EXCL: %v", err)
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("after reopening: %v, %v; want the original", fi, err)
	}

	// The redirect expires.
	if _, err := upload(t, s, "/a.txt", put, "third"); err != nil { // "a (2).txt"
		t.Fatal(err)
	}
	tbl.now = func() time.Time { return time.Now().Add(RedirectTTL + time.Second) }
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("after the TTL: %v, %v; want the original", fi, err)
	}
}

func TestStatRedirectPosixRename(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions())
	s := session(t, tbl, "rclone", []Grant{{Mount: "inbox", Perm: PermAll}})
	if _, err := upload(t, s, "/a.txt.partial", put, "rclone data"); err != nil {
		t.Fatal(err)
	}
	final, err := s.Rename("/a.txt.partial", "/a.txt", true)
	if err != nil || final != "/a (1).txt" {
		t.Fatalf("rename = %q, %v", final, err)
	}
	// rclone checks the size after the move and would delete the
	// "failed copy" — with full access that would be the original.
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("rclone data")) {
		t.Errorf("Stat after the move = %v, %v; want the moved file", fi, err)
	}
	// Remove is not redirected: nothing has failed.
	if actual, err := s.RemoveAt("/a.txt"); err != nil || actual != "" {
		t.Fatalf("RemoveAt after the move = %q, %v; want the file of that name", actual, err)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a (1).txt")); got != "rclone data" {
		t.Errorf("a (1).txt = %q", got)
	}
}

func TestStatRedirectOff(t *testing.T) {
	t.Parallel()

	opts := DefaultMountOptions()
	opts.StatRedirect = false
	tbl, _ := permFixture(t, opts)
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})
	if _, err := upload(t, s, "/a.txt", put, "new data"); err != nil {
		t.Fatal(err)
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("Stat = %v, %v; want the original", fi, err)
	}
}

func TestSymlinksDeny(t *testing.T) {
	t.Parallel()

	for _, policy := range []SymlinkPolicy{SymlinksInsideOnly, SymlinksDeny} {
		opts := DefaultMountOptions()
		opts.Symlinks = policy
		tbl, base := permFixture(t, opts)
		inbox := filepath.Join(base, "inbox")
		mustWrite(t, filepath.Join(inbox, "sub", "x.txt"), "x")
		symlink(t, "a.txt", filepath.Join(inbox, "link.txt"))
		symlink(t, "sub", filepath.Join(inbox, "linkdir"))
		s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})

		deny := policy == SymlinksDeny
		for _, p := range []string{"/link.txt", "/linkdir/x.txt"} {
			_, err := s.Stat(p)
			if deny != errors.Is(err, ErrDenied) || (!deny && err != nil) {
				t.Errorf("%s: Stat(%s) = %v", policy, p, err)
			}
			f, err := s.OpenRead(p)
			if deny != (err != nil) {
				t.Errorf("%s: OpenRead(%s) = %v", policy, p, err)
			}
			if f != nil {
				f.Close()
			}
		}
		if _, err := s.OpenWrite("/linkdir/new.txt", put); deny != errors.Is(err, ErrDenied) {
			t.Errorf("%s: upload through a linked directory: %v", policy, err)
		}
		l, err := s.ReadDir("/")
		if err != nil {
			t.Fatal(err)
		}
		ls := make([]os.FileInfo, 16)
		n, _ := l.ListAt(ls, 0)
		l.Close()
		links := 0
		for _, fi := range ls[:n] {
			if fi.Mode()&os.ModeSymlink != 0 {
				links++
			}
		}
		if want := map[bool]int{false: 2, true: 0}[deny]; links != want {
			t.Errorf("%s: %d links listed, want %d", policy, links, want)
		}
	}
}

func TestStatFS(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	full := session(t, tbl, "f", []Grant{{Mount: "inbox", Perm: PermAll}, {Mount: "docs", Perm: mustPerm(t, "read")}})
	st, err := full.StatFS("/inbox")
	if !StatFSSupported {
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("unsupported platform: %v", err)
		}
		return
	}
	if err != nil || st.Blocks == 0 || st.FragmentSize == 0 || st.ReadOnly {
		t.Errorf("StatFS(/inbox) = %+v, %v", st, err)
	}
	if st, err := full.StatFS("/docs"); err != nil || !st.ReadOnly {
		t.Errorf("read-only grant: %+v, %v", st, err)
	}
	if st, err := full.StatFS("/"); err != nil || !st.ReadOnly || st.Blocks != 0 {
		t.Errorf("synthetic root: %+v, %v", st, err)
	}
	none := session(t, tbl, "n", []Grant{{Mount: "inbox", Perm: PermWrite}})
	if _, err := none.StatFS("/"); !errors.Is(err, ErrDenied) && runtime.GOOS != "windows" {
		t.Errorf("without list: %v", err)
	}
}

// Review finding: a resume may not run alongside another upload of the same
// file, or it could overwrite what that upload adds after the resume opened.
func TestSecondWriterRefused(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, anyFile())
	alice := session(t, tbl, "alice", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	mallory := session(t, tbl, "mallory", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})

	h, err := alice.OpenWrite("/big.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("AAAA"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := mallory.OpenWrite("/big.bin", writeOff); !errors.Is(err, ErrBusy) {
		t.Fatalf("resume during another upload: %v", err)
	}
	if _, err := h.WriteAt([]byte("BBBBBBBB"), 4); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	// Afterwards a resume may only append.
	m, err := mallory.OpenWrite("/big.bin", writeOff)
	if err != nil {
		t.Fatal(err)
	}
	if off, _ := m.StartOffset(); off != 12 {
		t.Errorf("start offset %d", off)
	}
	if _, err := m.WriteAt([]byte("XX"), 6); !errors.Is(err, ErrImmutable) {
		t.Errorf("write inside: %v", err)
	}
	if err := mallory.Setstat("/big.bin", Attrs{Size: 4, HasSize: true}); !errors.Is(err, ErrImmutable) {
		t.Errorf("truncate: %v", err)
	}
	_ = m.Close(false)
	if got := readFile(t, filepath.Join(base, "inbox", "big.bin")); got != "AAAABBBBBBBB" {
		t.Errorf("big.bin = %q", got)
	}
}

// Review finding: with the overwrite policy, a held upload handle and an
// overwrite of the same file cannot run at once either.
func TestOverwriteWhileUploadOpen(t *testing.T) {
	t.Parallel()

	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	tbl, _ := permFixture(t, opts)
	mallory := session(t, tbl, "mallory", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	alice := session(t, tbl, "alice", []Grant{{Mount: "inbox", Perm: mustPerm(t, "readwrite")}})
	h, err := mallory.OpenWrite("/r.pdf", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	if _, err := alice.OpenWrite("/r.pdf", put); !errors.Is(err, ErrBusy) {
		t.Errorf("overwrite of a file being uploaded: %v", err)
	}
}

// Review finding: reput after a renamed put in the same session continues
// the copy (whose size the redirected STAT reported), not the original.
func TestReputAfterRenamedPut(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	if _, err := upload(t, s, "/a.txt", put, "0123456789"); err != nil { // -> "a (1).txt", interrupted
		t.Fatal(err)
	}
	fi, err := s.Stat("/a.txt")
	if err != nil || fi.Size() != 10 {
		t.Fatalf("redirected Stat = %v, %v", fi, err)
	}
	h, err := s.OpenWrite("/a.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	if off, _ := h.StartOffset(); h.Path() != "/a (1).txt" || off != 10 {
		t.Errorf("resume went to %q at %d", h.Path(), off)
	}
	if _, err := h.WriteAt([]byte("ABCDEF"), fi.Size()); err != nil {
		t.Fatal(err)
	}
	_ = h.Close(false)
	if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original" {
		t.Errorf("original changed: %q", got)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a (1).txt")); got != "0123456789ABCDEF" {
		t.Errorf("copy = %q", got)
	}
}

// Review finding: the redirect of an upload written in place to another
// name lasts 60 seconds after the upload ended, not after it was opened.
// After a longer upload, paramiko put(confirm=True) saw the original, and a
// reput after an interrupted one appended to it. A resume renews the
// redirect when it ends, too.
func TestStatRedirectAfterLongUpload(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	now := time.Now()
	tbl.now = func() time.Time { return now }
	long := func(h *WriteHandle, data string, off int64, aborted bool) {
		t.Helper()
		if _, err := h.WriteAt([]byte(data), off); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * RedirectTTL)
		if err := h.Close(aborted); err != nil {
			t.Fatal(err)
		}
		now = now.Add(RedirectTTL - time.Second)
	}

	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	long(h, "the new data", 0, false)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("the new data")) {
		t.Errorf("Stat after a long upload = %v, %v; want the copy", fi, err)
	}

	h, err = s.OpenWrite("/a.txt", put) // -> "a (2).txt"
	if err != nil {
		t.Fatal(err)
	}
	long(h, "01234", 0, true)
	h, err = s.OpenWrite("/a.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	if h.Path() != "/a (2).txt" {
		t.Fatalf("reput after a long interrupted upload went to %q", h.Path())
	}
	long(h, "56789", 5, false)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != 10 {
		t.Errorf("Stat after a long resume = %v, %v; want the copy", fi, err)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original" {
		t.Errorf("original changed: %q", got)
	}

	now = now.Add(2 * time.Second)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("60 seconds after the upload: %v, %v; want the original", fi, err)
	}
}

// Review finding: the redirect of an upload written in place expired 60
// seconds after the open, while the upload was still running: STAT of the
// name answered for the original. Nor does a full table drop it.
func TestStatRedirectDuringLongUpload(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	now := time.Now()
	tbl.now = func() time.Time { return now }
	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	if _, err := h.WriteAt([]byte("the new data"), 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * RedirectTTL)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("the new data")) {
		t.Errorf("Stat during a long upload = %v, %v; want the copy", fi, err)
	}
	for i := range maxRedirects {
		s.setRedirect(s.views[0], fmt.Sprintf("f%d", i), redirect{final: fmt.Sprintf("f%d (1)", i)})
	}
	if got := s.redirected("/a.txt"); got != "/a (1).txt" {
		t.Errorf("a full table dropped the redirect of an open upload: %q", got)
	}
}

// Review finding: the close of an upload written in place set the redirect
// again, also when a remove of the name had ended it while the upload was
// open. After a fresh upload to the name, STAT answered for the old copy,
// and a reput went to the copy.
func TestRedirectEndedByRemoveDuringUpload(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})
	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("the copy's data"), 0); err != nil {
		t.Fatal(err)
	}
	listNames(t, s, "/") // now a.txt means the original
	if err := s.Remove("/a.txt"); err != nil {
		t.Fatal(err)
	}
	fresh, err := upload(t, s, "/a.txt", put, "fresh")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Path() != "/a.txt" {
		t.Fatalf("fresh upload went to %q", fresh.Path())
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("fresh")) {
		t.Errorf("Stat after the first upload ended = %v, %v; want the fresh file", fi, err)
	}
	r, err := s.OpenWrite("/a.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(false)
	if r.Path() != "/a.txt" {
		t.Errorf("reput went to %q", r.Path())
	}
}

// Review finding: likewise, an open of the name for reading ended the
// redirect, and the close of the upload brought it back.
func TestRedirectEndedByOpenDuringUpload(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})
	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("the copy's data"), 0); err != nil {
		t.Fatal(err)
	}
	f, err := s.OpenRead("/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("Stat after the upload ended = %v, %v; want the original", fi, err)
	}
}

// Review finding: the close of an upload took over the redirect that a
// later upload of the name, still open, held.
func TestRedirectOfLaterUploadKept(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	now := time.Now()
	tbl.now = func() time.Time { return now }
	first, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.OpenWrite("/a.txt", put) // -> "a (2).txt"
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(false)
	if _, err := second.WriteAt([]byte("the second"), 0); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * RedirectTTL)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("the second")) {
		t.Errorf("Stat while the second upload runs = %v, %v; want its file", fi, err)
	}
}

// An interrupted upload that wrote nothing removes its empty copy, and its
// redirect still lasts RedirectTTL: STAT of the name finds no file, so a
// reput fails instead of appending the new file's tail to the original.
func TestRedirectOfRemovedCopy(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	now := time.Now()
	tbl.now = func() time.Time { return now }
	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * RedirectTTL)
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(base, "inbox", "a (1).txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the empty copy was not removed: %v", err)
	}
	now = now.Add(RedirectTTL - time.Second)
	if _, err := s.Stat("/a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat after the interrupted upload = %v; want no such file", err)
	}
	// paramiko's append mode does not stat first.
	r, err := s.OpenWrite("/a.txt", reput)
	if err != nil {
		t.Fatal(err)
	}
	if r.Path() == "/a.txt" {
		t.Errorf("a resume after the interrupted upload went to the original")
	}
	if err := r.Close(true); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original" {
		t.Errorf("original changed: %q", got)
	}
	now = now.Add(RedirectTTL + time.Second)
	if fi, err := s.Stat("/a.txt"); err != nil || fi.Size() != int64(len("original")) {
		t.Errorf("60 seconds after the upload: %v, %v; want the original", fi, err)
	}
}

// A sweep of expired entries keeps the redirect of an open upload.
func TestSweepKeepsHeldRedirect(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions()) // a.txt = "original"
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	now := time.Now()
	tbl.now = func() time.Time { return now }
	h, err := s.OpenWrite("/a.txt", put) // -> "a (1).txt"
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	now = now.Add(2 * RedirectTTL)
	tbl.umu.Lock()
	tbl.sweep()
	tbl.umu.Unlock()
	if got := s.redirected("/a.txt"); got != "/a (1).txt" {
		t.Errorf("a sweep dropped the redirect of an open upload: %q", got)
	}
}

// Review finding: a full redirect table drops the oldest entry, not the new.
func TestRedirectTableFull(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	s := session(t, tbl, "u", []Grant{{Mount: "inbox", Perm: PermAll}})
	v := s.views[0]
	base := time.Now()
	for i := range maxRedirects {
		tbl.now = func() time.Time { return base.Add(time.Duration(i) * time.Millisecond) }
		s.setRedirect(v, fmt.Sprintf("f%d", i), redirect{final: fmt.Sprintf("f%d (1)", i)})
	}
	tbl.now = func() time.Time { return base.Add(time.Second) }
	s.setRedirect(v, "a.txt", redirect{final: "a (1).txt"})
	if got := s.redirected("/a.txt"); got != "/a (1).txt" {
		t.Errorf("new redirect dropped: %q", got)
	}
	if got := s.redirected("/f0"); got != "/f0" {
		t.Errorf("oldest redirect kept: %q", got)
	}
	if n := tbl.users["u"].redirects.len(); n != maxRedirects {
		t.Errorf("%d redirects", n)
	}
}

// rclone spreads one transfer over several connections of the same user:
// upload on one, rename, set the time and check the size on others.
func TestUserStateAcrossSessions(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions()) // inbox/a.txt = "original"
	up := []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}}
	conn1, conn2, conn3 := session(t, tbl, "partner", up), session(t, tbl, "partner", up), session(t, tbl, "partner", up)
	other := session(t, tbl, "other", up)

	if _, err := upload(t, conn1, "/a.txt.1234.partial", put, "new version"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Rename("/a.txt.1234.partial", "/stolen", true); !errors.Is(err, ErrDenied) {
		t.Errorf("another user renamed the upload: %v", err)
	}
	final, err := conn2.Rename("/a.txt.1234.partial", "/a.txt", true)
	if err != nil || final != "/a (1).txt" {
		t.Fatalf("rename on another connection = %q, %v", final, err)
	}
	fi, err := conn3.Stat("/a.txt")
	if err != nil || fi.Size() != int64(len("new version")) {
		t.Errorf("size check on a third connection = %v, %v; want the moved file", fi, err)
	}
	when := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := conn3.Setstat("/a.txt", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil {
		t.Errorf("set time on a third connection: %v", err)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original" {
		t.Errorf("original changed: %q", got)
	}
	if fi, _ := other.Stat("/a.txt"); fi.Size() != int64(len("original")) {
		t.Error("another user sees the redirect")
	}

	// Ownership expires.
	if _, err := upload(t, conn1, "/b.partial", put, "b"); err != nil {
		t.Fatal(err)
	}
	tbl.now = func() time.Time { return time.Now().Add(OwnTTL + time.Minute) }
	if _, err := conn2.Rename("/b.partial", "/b", true); !errors.Is(err, ErrDenied) {
		t.Errorf("rename after the ownership expired: %v", err)
	}
}

// Review finding: an open upload whose ownership entry was evicted by many
// small uploads can still be renamed once it is closed.
func TestOwnSurvivesEvictionWhileOpen(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	up := []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}}
	c1, c2 := session(t, tbl, "partner", up), session(t, tbl, "partner", up)
	big, err := c1.OpenWrite("/big.bin.abcd.partial", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := big.WriteAt([]byte("data"), 0); err != nil {
		t.Fatal(err)
	}
	v := c2.views[0]
	for i := range maxOwned {
		fi, err := os.Stat(filepath.Join(v.m.hostPath, "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		c2.own(v, fmt.Sprintf("f%d", i), fi, false)
	}
	if err := big.Close(false); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Rename("/big.bin.abcd.partial", "/big.bin", true); err != nil {
		t.Errorf("rename after eviction: %v", err)
	}
}

// Review finding: a rename allowed by the rename permission does not make a
// file "own" (and so settable) if it was not own before.
func TestRenameDoesNotGrantOwnership(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	bob := session(t, tbl, "bob", []Grant{{Mount: "inbox", Perm: mustPerm(t, "list,write,rename")}})
	if _, err := upload(t, bob, "/x", put, "bob"); err != nil {
		t.Fatal(err)
	}
	tbl.now = func() time.Time { return time.Now().Add(OwnTTL + time.Hour) }
	if _, err := bob.Rename("/x", "/y", true); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := bob.Setstat("/y", Attrs{Atime: when, Mtime: when, HasTimes: true}); !errors.Is(err, ErrDenied) {
		t.Errorf("setstat after renaming an expired upload: %v", err)
	}
}

// Review finding: read paths do not create per-user state, and state that
// becomes empty is dropped (zero-config accepts any user name).
func TestUserStateBounded(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	for i := range 100 {
		s := session(t, tbl, fmt.Sprintf("u%d", i), tbl.FullAccess())
		if _, err := s.Stat("/inbox/a.txt"); err != nil {
			t.Fatal(err)
		}
		f, err := s.OpenRead("/inbox/a.txt")
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	if n := len(tbl.users); n != 0 {
		t.Errorf("%d user states after reads only", n)
	}
	s := session(t, tbl, "w", tbl.FullAccess())
	if _, err := upload(t, s, "/inbox/n.txt", put, "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("/inbox/n.txt"); err != nil {
		t.Fatal(err)
	}
	if n := len(tbl.users); n != 0 {
		t.Errorf("%d user states after the only entry was removed", n)
	}
}
