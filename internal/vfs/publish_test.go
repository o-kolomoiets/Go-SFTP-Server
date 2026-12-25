// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// shareFixture returns a session with full access to one mount "share"
// (base/share with a.txt) whose options mod changes.
func shareFixture(t *testing.T, mod func(*MountOptions)) (*Session, string) {
	t.Helper()
	base := t.TempDir()
	share := filepath.Join(base, "share")
	mustWrite(t, filepath.Join(share, "a.txt"), "original")
	o := DefaultMountOptions()
	mod(&o)
	tbl, err := Open([]MountSpec{{Name: "share", Path: share, Options: o}}, Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tbl.Close() })
	return session(t, tbl, "alice", tbl.FullAccess()), share
}

// tempFiles returns the temporary upload files in dir.
func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, de := range des {
		if isTempName(de.Name()) {
			out = append(out, de.Name())
		}
	}
	return out
}

func listNames(t *testing.T, s *Session, vp string) []string {
	t.Helper()
	l, err := s.ReadDir(vp)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	buf := make([]os.FileInfo, 100)
	n, err := l.ListAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	var names []string
	for _, fi := range buf[:n] {
		names = append(names, fi.Name())
	}
	return names
}

func TestAtomicUpload(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(o *MountOptions) { o.AtomicUploads = true })
	h, err := s.OpenWrite("new.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("data"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(share, "new.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the target exists before the upload is closed: %v", err)
	}
	tmp := tempFiles(t, share)
	if len(tmp) != 1 || !strings.HasSuffix(tmp[0], tempSuffix) {
		t.Fatalf("temporary files = %q, want one", tmp)
	}
	if fi, err := os.Stat(filepath.Join(share, tmp[0])); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("temporary file: %v, %v; want mode 0600", fi.Mode(), err)
	}
	// FSTAT on the open handle arrives as a STAT of the name.
	if fi, err := s.Stat("new.txt"); err != nil || fi.Size() != 4 || fi.Name() != "new.txt" {
		t.Errorf("Stat of the open upload = %v, %v", fi, err)
	}
	if names := listNames(t, s, "/"); slices.ContainsFunc(names, isTempName) {
		t.Errorf("listing shows the temporary file: %q", names)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if h.Path() != "/new.txt" || h.Conflict() != ConflictNone {
		t.Errorf("upload = %q (%s)", h.Path(), h.Conflict())
	}
	if got := readFile(t, filepath.Join(share, "new.txt")); got != "data" {
		t.Errorf("new.txt = %q", got)
	}
	fi, err := os.Stat(filepath.Join(share, "new.txt"))
	if want := DefaultMountOptions().filePerm(); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != want {
		t.Errorf("published file: %v, %v; want mode %v", fi.Mode(), err, want)
	}
	if tmp := tempFiles(t, share); len(tmp) != 0 {
		t.Errorf("temporary files left: %q", tmp)
	}
	// The uploader may set the times of what it just wrote.
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.Setstat("new.txt", Attrs{Atime: mtime, Mtime: mtime, HasTimes: true}); err != nil {
		t.Errorf("Setstat on the published file: %v", err)
	}
}

// WinSCP uploads to a.txt.filepart and renames it; an uploader without the
// rename permission may do that with the file it just published.
func TestAtomicUploadIsOwned(t *testing.T) {
	t.Parallel()

	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	tbl, base := permFixture(t, opts)
	s := session(t, tbl, "partner", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	if _, err := upload(t, s, "/b.txt.filepart", put, "data"); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.Setstat("/b.txt.filepart", Attrs{Atime: mtime, Mtime: mtime, HasTimes: true}); err != nil {
		t.Errorf("setting the times of an own upload: %v", err)
	}
	if _, err := s.Rename("/b.txt.filepart", "/b.txt", false); err != nil {
		t.Errorf("renaming an own upload: %v", err)
	}
	if got := readFile(t, filepath.Join(base, "inbox", "b.txt")); got != "data" {
		t.Errorf("b.txt = %q", got)
	}
	if _, err := s.Rename("/a.txt", "/c.txt", false); !errors.Is(err, ErrDenied) {
		t.Errorf("renaming someone else's file: %v, want ErrDenied", err)
	}
}

func TestAtomicUploadAborted(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(o *MountOptions) {
		o.AtomicUploads = true
		o.OnConflict = ConflictOverwrite
	})
	for _, name := range []string{"new.txt", "a.txt"} {
		h, err := s.OpenWrite(name, put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("partial"), 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(share, "new.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an aborted upload created its target: %v", err)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "original" {
		t.Errorf("an aborted overwrite changed the file: %q", got)
	}
	if tmp := tempFiles(t, share); len(tmp) != 0 {
		t.Errorf("temporary files left: %q", tmp)
	}
}

func TestAtomicResumeRefused(t *testing.T) {
	t.Parallel()

	s, _ := shareFixture(t, func(o *MountOptions) { o.AtomicUploads = true })
	for _, fl := range []OpenFlags{{Write: true}, {Write: true, Append: true}} {
		if _, err := s.OpenWrite("a.txt", fl); !errors.Is(err, ErrResumeDisabled) {
			t.Errorf("resume %+v: %v, want ErrResumeDisabled", fl, err)
		}
	}
}

// The conflict policy applies when the upload is published: another file
// may have appeared under the name in the meantime.
// An exclusive create through a temporary file fails at Close when the
// name was taken meanwhile, whatever the policy: EXCL never replaces a file
// nor lands under another name.
func TestAtomicExclAtPublish(t *testing.T) {
	t.Parallel()

	for _, policy := range []ConflictPolicy{ConflictReject, ConflictOverwrite, ConflictRename, ConflictVersion} {
		t.Run(string(policy), func(t *testing.T) {
			t.Parallel()

			s, share := shareFixture(t, func(o *MountOptions) {
				o.AtomicUploads = true
				o.OnConflict = policy
			})
			excl := put
			excl.Excl = true
			h, err := s.OpenWrite("new.txt", excl)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("upload"), 0); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(share, "new.txt"), "other")
			if err := h.Close(false); !errors.Is(err, ErrExists) {
				t.Fatalf("Close: %v, want ErrExists", err)
			}
			if got := readFile(t, filepath.Join(share, "new.txt")); got != "other" {
				t.Errorf("new.txt = %q, want the other client's file", got)
			}
			entries, err := os.ReadDir(share)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != "new.txt" && e.Name() != "a.txt" {
					t.Errorf("left in the mount: %s", e.Name())
				}
			}
		})
	}
}

func TestAtomicConflictAtPublish(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		policy   ConflictPolicy
		err      error
		path     string
		conflict string
		target   string
	}{
		{ConflictReject, ErrConflict, "/new.txt", ConflictNone, "other"},
		{ConflictOverwrite, nil, "/new.txt", ConflictOverwritten, "upload"},
		{ConflictRename, nil, "/new (1).txt", ConflictRenamed, "other"},
		{ConflictVersion, nil, "/new.txt", ConflictVersioned, "upload"},
	} {
		t.Run(string(tc.policy), func(t *testing.T) {
			t.Parallel()

			s, share := shareFixture(t, func(o *MountOptions) {
				o.AtomicUploads = true
				o.OnConflict = tc.policy
			})
			h, err := s.OpenWrite("new.txt", put)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("upload"), 0); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(share, "new.txt"), "other")
			if err := h.Close(false); !errors.Is(err, tc.err) {
				t.Fatalf("Close: %v, want %v", err, tc.err)
			}
			if tc.err == nil && (h.Path() != tc.path || h.Conflict() != tc.conflict) {
				t.Errorf("upload = %q (%s), want %q (%s)", h.Path(), h.Conflict(), tc.path, tc.conflict)
			}
			if got := readFile(t, filepath.Join(share, "new.txt")); got != tc.target {
				t.Errorf("new.txt = %q, want %q", got, tc.target)
			}
			if tmp := tempFiles(t, share); len(tmp) != 0 {
				t.Errorf("temporary files left: %q", tmp)
			}
			if tc.policy == ConflictRename {
				// rclone stats the requested name after an upload.
				if fi, err := s.Stat("new.txt"); err != nil || fi.Size() != int64(len("upload")) {
					t.Errorf("Stat of the requested name does not follow the rename: %v", err)
				}
			}
		})
	}
}

// OpenSSH scp truncates and sets the times by name while the upload is
// open: with atomic uploads they must reach the temporary file.
func TestAtomicScpOverwrite(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(o *MountOptions) {
		o.AtomicUploads = true
		o.OnConflict = ConflictOverwrite
	})
	h, err := s.OpenWrite("a.txt", OpenFlags{Write: true, Creat: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.Setstat("a.txt", Attrs{Size: 3, HasSize: true, Atime: mtime, Mtime: mtime, HasTimes: true}); err != nil {
		t.Fatalf("Setstat on the open upload: %v", err)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "original" {
		t.Errorf("Setstat changed the target before the upload was closed: %q", got)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "new" {
		t.Errorf("a.txt = %q, want %q", got, "new")
	}
	if fi, err := os.Stat(filepath.Join(share, "a.txt")); err != nil || !fi.ModTime().Equal(mtime) {
		t.Errorf("mtime = %v, %v; want %v", fi.ModTime(), err, mtime)
	}
}

func TestTempNamesReserved(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(*MountOptions) {})
	const name = ".gosftpd-0123456789abcdef.part"
	mustWrite(t, filepath.Join(share, name), "someone's upload")
	if names := listNames(t, s, "/"); slices.Contains(names, name) {
		t.Errorf("listing shows %s: %q", name, names)
	}
	for op, err := range map[string]error{
		"stat":       func() error { _, err := s.Stat(name); return err }(),
		"read":       func() error { _, err := s.OpenRead(name); return err }(),
		"write":      func() error { _, err := s.OpenWrite(name, put); return err }(),
		"write new":  func() error { _, err := s.OpenWrite(".gosftpd-x", put); return err }(),
		"mkdir":      s.Mkdir(".gosftpd-dir"),
		"below":      func() error { _, err := s.OpenWrite(".gosftpd-dir/f", put); return err }(),
		"remove":     s.Remove(name),
		"rename to":  func() error { _, err := s.Rename("a.txt", ".gosftpd-1.part", false); return err }(),
		"rename src": func() error { _, err := s.Rename(name, "b.txt", false); return err }(),
	} {
		if !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v, want ErrDenied", op, err)
		}
	}
	if got := readFile(t, filepath.Join(share, name)); got != "someone's upload" {
		t.Errorf("temporary file changed: %q", got)
	}
	// Case-insensitive filesystems (macOS, Windows) would resolve these to
	// the reserved names.
	for _, p := range []string{".GOSFTPD-0123456789abcdef.part", ".Gosftpd-x", "d/.gosftpD-x"} {
		if _, err := s.OpenWrite(p, put); !errors.Is(err, ErrDenied) {
			t.Errorf("OpenWrite(%q) = %v, want ErrDenied", p, err)
		}
	}
}

// Review finding: an upload aborted or refused leaves the directory empty
// to the client, so RMDIR must not fail on temporary files left by a crash.
func TestRmdirRemovesOrphanTemp(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(o *MountOptions) { o.AtomicUploads = true })
	mustWrite(t, filepath.Join(share, "d", ".gosftpd-0123456789abcdef.part"), "crash")
	if err := s.Rmdir("d"); err != nil {
		t.Errorf("Rmdir with an orphan temporary file: %v", err)
	}
	if err := s.Mkdir("e"); err != nil {
		t.Fatal(err)
	}
	h, err := s.OpenWrite("e/f.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Rmdir("e"); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Rmdir under an open upload: %v, want ErrNotEmpty", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(share, "g", ".gosftpd-1.part"), "crash")
	mustWrite(t, filepath.Join(share, "g", "file"), "x")
	if err := s.Rmdir("g"); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Rmdir of a directory with a file: %v, want ErrNotEmpty", err)
	}
	if _, err := os.Stat(filepath.Join(share, "g", ".gosftpd-1.part")); err != nil {
		t.Errorf("temporary file next to a real file removed: %v", err)
	}
}

// Review finding: an inside symlink at the name is a conflict like any file
// under rename; under version it is refused at open, not after the upload.
func TestAtomicUploadOverSymlink(t *testing.T) {
	t.Parallel()

	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion, ConflictOverwrite} {
		s, share := shareFixture(t, func(o *MountOptions) {
			o.AtomicUploads = true
			o.OnConflict = policy
		})
		symlink(t, "a.txt", filepath.Join(share, "link.txt"))
		h, err := s.OpenWrite("link.txt", put)
		if policy != ConflictRename {
			if !errors.Is(err, ErrNotRegular) {
				t.Errorf("%s: OpenWrite over a symlink = %v, want ErrNotRegular", policy, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("x"), 0); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(false); err != nil || h.Path() != "/link (1).txt" {
			t.Errorf("rename: %v, %q", err, h.Path())
		}
		if got := readFile(t, filepath.Join(share, "a.txt")); got != "original" {
			t.Errorf("rename: a.txt = %q", got)
		}
	}
}

// Review finding: the upload handle proves ownership after publishing, even
// if the ownership entry was evicted while the upload was open.
func TestAtomicOwnSurvivesEviction(t *testing.T) {
	t.Parallel()

	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	tbl, base := permFixture(t, opts)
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
	fi, err := os.Stat(filepath.Join(base, "inbox", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxOwned {
		c2.own(v, fmt.Sprintf("f%d", i), fi, false)
	}
	if err := big.Close(false); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Rename("/big.bin.abcd.partial", "/big.bin", true); err != nil {
		t.Errorf("rename after eviction: %v", err)
	}
}

// versionFixture returns a session on a mount with on_conflict = "version"
// whose clock is set by the returned function.
func versionFixture(t *testing.T, mod func(*MountOptions)) (*Session, string, func(time.Time)) {
	t.Helper()
	s, share := shareFixture(t, func(o *MountOptions) {
		o.OnConflict = ConflictVersion
		mod(o)
	})
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.t.now = func() time.Time { return now }
	return s, share, func(t time.Time) { now = t }
}

func TestVersionUpload(t *testing.T) {
	t.Parallel()

	s, share, _ := versionFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("v2"), 0); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "original" {
		t.Errorf("a.txt changed before the upload was closed: %q", got)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	const v1 = "/.versions/a.txt/a.20260102T030405Z.txt"
	if h.Path() != "/a.txt" || h.Conflict() != ConflictVersioned || h.Version() != v1 {
		t.Errorf("upload = %q (%s), version %q; want version %q", h.Path(), h.Conflict(), h.Version(), v1)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "v2" {
		t.Errorf("a.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(share, filepath.FromSlash(v1))); got != "original" {
		t.Errorf("version = %q", got)
	}

	// A second version in the same second gets a counter.
	h, err = upload(t, s, "a.txt", put, "v3")
	if err != nil || h.Version() != "/.versions/a.txt/a.20260102T030405Z-1.txt" {
		t.Errorf("second upload: %v, version %q", err, h.Version())
	}
	// A new file is not a conflict.
	if h, err := upload(t, s, "sub.txt", put, "x"); err != nil || h.Conflict() != ConflictNone || h.Version() != "" {
		t.Errorf("new file: %v, %s, %q", err, h.Conflict(), h.Version())
	}
	if tmp := tempFiles(t, share); len(tmp) != 0 {
		t.Errorf("temporary files left: %q", tmp)
	}

	// Clients read versions but cannot change them. The directory is not
	// listed, so that sync tools do not try to delete it.
	if names := listNames(t, s, "/"); slices.Contains(names, ".versions") {
		t.Errorf("the versions directory is listed: %q", names)
	}
	if names := listNames(t, s, "/.versions/a.txt"); len(names) != 2 {
		t.Errorf("versions of a.txt = %q", names)
	}
	f, err := s.OpenRead(v1)
	if err != nil {
		t.Fatalf("reading a version: %v", err)
	}
	_ = f.Close()
	for op, err := range map[string]error{
		"write":     func() error { _, err := s.OpenWrite(v1, put); return err }(),
		"write new": func() error { _, err := s.OpenWrite("/.versions/new.txt", put); return err }(),
		"mkdir":     s.Mkdir("/.versions/dir"),
		"remove":    s.Remove(v1),
		"rmdir":     s.Rmdir("/.versions/a.txt"),
		"rename":    func() error { _, err := s.Rename(v1, "/old.txt", false); return err }(),
		"rename in": func() error { _, err := s.Rename("/a.txt", "/.versions/a.txt/x", false); return err }(),
		"setstat":   s.Setstat(v1, Attrs{Mtime: time.Now(), Atime: time.Now(), HasTimes: true}),
		"rename vd": func() error { _, err := s.Rename("/.versions", "/v", false); return err }(),
	} {
		if !errors.Is(err, ErrDenied) {
			t.Errorf("%s in the versions directory: %v, want ErrDenied", op, err)
		}
	}
}

func TestVersionNeedsOnlyWrite(t *testing.T) {
	t.Parallel()

	opts := DefaultMountOptions()
	opts.OnConflict = ConflictVersion
	opts.Versions.Keep = 2
	tbl, base := permFixture(t, opts)
	s := session(t, tbl, "partner", []Grant{{Mount: "inbox", Perm: mustPerm(t, "upload")}})
	h, err := upload(t, s, "/a.txt", put, "new")
	if err != nil || h.Conflict() != ConflictVersioned {
		t.Fatalf("replacing a file with write only: %v (%s)", err, h.Conflict())
	}
	first := filepath.Join(base, "inbox", filepath.FromSlash(h.Version()))
	if got := readFile(t, first); got != "original" {
		t.Errorf("version = %q", got)
	}

	// Review finding: a user who may only write must not push the original
	// out of the versions directory by uploading keep times.
	for i := range 5 {
		if _, err := upload(t, s, "/a.txt", put, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := readFile(t, first); got != "original" {
		t.Errorf("the original version is gone or changed: %q", got)
	}
	dir := filepath.Join(base, "inbox", ".versions", "a.txt")
	count := func() int {
		des, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(des)
	}
	if n := count(); n != 6 {
		t.Errorf("%d versions after 6 uploads with write only, want 6", n)
	}
	// A user who may overwrite applies keep.
	full := session(t, tbl, "alice", []Grant{{Mount: "inbox", Perm: PermAll}})
	if _, err := upload(t, full, "/a.txt", put, "last"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Errorf("%d versions after an upload with overwrite, want keep = 2", n)
	}
}

func TestVersionRetention(t *testing.T) {
	t.Parallel()

	s, share, setNow := versionFixture(t, func(o *MountOptions) {
		o.Versions = VersionsOptions{Dir: "old", Keep: 3, MaxAge: 10 * time.Hour}
	})
	dir := filepath.Join(share, "old", "a.txt")
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	versions := func() []string {
		des, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, de := range des {
			names = append(names, de.Name())
		}
		return names
	}
	mustWrite(t, filepath.Join(dir, "notes"), "not a version") // kept
	for i := range 5 {
		setNow(start.Add(time.Duration(i) * time.Hour))
		if _, err := upload(t, s, "a.txt", put, "x"); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"a.20260102T020000Z.txt", "a.20260102T030000Z.txt", "a.20260102T040000Z.txt", "notes"}
	if got := versions(); !slices.Equal(got, want) {
		t.Errorf("after 5 uploads with keep = 3: %q, want %q", got, want)
	}

	setNow(start.Add(13*time.Hour + time.Minute))
	if _, err := upload(t, s, "a.txt", put, "x"); err != nil {
		t.Fatal(err)
	}
	want = []string{"a.20260102T040000Z.txt", "a.20260102T130100Z.txt", "notes"}
	if got := versions(); !slices.Equal(got, want) {
		t.Errorf("with max_age = 10h: %q, want %q", got, want)
	}
}

func TestVersionMove(t *testing.T) {
	t.Parallel()

	s, share, _ := versionFixture(t, func(*MountOptions) {})
	mustWrite(t, filepath.Join(share, "b.txt"), "b")
	if _, err := s.Move("b.txt", "a.txt", false); !errors.Is(err, ErrExists) {
		t.Errorf("v3 rename over a file: %v, want ErrExists", err)
	}
	m, err := s.Move("b.txt", "a.txt", true)
	const v1 = "/.versions/a.txt/a.20260102T030405Z.txt"
	if err != nil || m.Final != "/a.txt" || m.Conflict != ConflictVersioned || m.Version != v1 {
		t.Fatalf("posix-rename = %+v, %v", m, err)
	}
	if got := readFile(t, filepath.Join(share, "a.txt")); got != "b" {
		t.Errorf("a.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(share, filepath.FromSlash(v1))); got != "original" {
		t.Errorf("version = %q", got)
	}

	if err := s.Mkdir("dir"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move("dir", "a.txt", true); !errors.Is(err, ErrNotRegular) {
		t.Errorf("directory over a file: %v, want ErrNotRegular", err)
	}
	mustWrite(t, filepath.Join(share, "c.txt"), "c")
	if _, err := s.Move("c.txt", "dir", true); !errors.Is(err, ErrIsDir) {
		t.Errorf("file over a directory: %v, want ErrIsDir", err)
	}
	if got := readFile(t, filepath.Join(share, "c.txt")); got != "c" {
		t.Errorf("c.txt = %q", got)
	}
}

func TestMaxFileSize(t *testing.T) {
	t.Parallel()

	for _, atomic := range []bool{false, true} {
		s, share := shareFixture(t, func(o *MountOptions) {
			o.MaxFileSize = 10
			o.AtomicUploads = atomic
		})
		h, err := s.OpenWrite("big.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("0123456789"), 0); err != nil {
			t.Errorf("atomic %v: writing max_file_size bytes: %v", atomic, err)
		}
		for _, w := range []struct {
			off int64
			n   int
		}{{9, 2}, {10, 1}, {1 << 40, 1}, {math.MaxInt64, 1}, {-1, 1}} {
			if _, err := h.WriteAt(make([]byte, w.n), w.off); !errors.Is(err, ErrTooLarge) {
				t.Errorf("atomic %v: %d bytes at %d: %v, want ErrTooLarge", atomic, w.n, w.off, err)
			}
		}
		if err := s.Setstat("big.bin", Attrs{Size: 11, HasSize: true}); !errors.Is(err, ErrTooLarge) {
			t.Errorf("atomic %v: truncate past the limit: %v, want ErrTooLarge", atomic, err)
		}
		if err := s.Setstat("big.bin", Attrs{Size: 5, HasSize: true}); err != nil {
			t.Errorf("atomic %v: truncate below the limit: %v", atomic, err)
		}
		if !h.Refused() {
			t.Errorf("atomic %v: Refused() = false", atomic)
		}
		// A refused write leaves an incomplete file: an atomic upload is
		// not published, and closing it fails.
		if err := h.Close(false); atomic != errors.Is(err, ErrTooLarge) {
			t.Errorf("atomic %v: Close = %v", atomic, err)
		}
		got, err := os.ReadFile(filepath.Join(share, "big.bin"))
		switch {
		case atomic && !errors.Is(err, fs.ErrNotExist):
			t.Errorf("an atomic upload with a refused write was published: %q, %v", got, err)
		case !atomic && string(got) != "01234":
			t.Errorf("big.bin = %q, %v", got, err)
		}
		if tmp := tempFiles(t, share); len(tmp) != 0 {
			t.Errorf("temporary files left: %q", tmp)
		}
	}
}

func TestMinFreeSpace(t *testing.T) {
	t.Parallel()

	if !StatFSSupported {
		t.Skip("no statfs on this platform")
	}
	s, _ := shareFixture(t, func(o *MountOptions) { o.MinFreeSpace = math.MaxInt64 })
	if _, err := s.OpenWrite("new.txt", put); !errors.Is(err, ErrNoSpace) {
		t.Errorf("upload with too little free space: %v, want ErrNoSpace", err)
	}
	f, err := s.OpenRead("a.txt")
	if err != nil {
		t.Errorf("reading with too little free space: %v", err)
	} else {
		_ = f.Close()
	}

	s, _ = shareFixture(t, func(o *MountOptions) { o.MinFreeSpace = 0 })
	if _, err := upload(t, s, "new.txt", put, "x"); err != nil {
		t.Errorf("min_free_space = 0: %v", err)
	}
}

// freeSpaceFixture is shareFixture with min_free_space = 1, which the
// tests raise on open handles to play a filesystem that fills up. It skips
// where statfs reports no free space to compare.
func freeSpaceFixture(t *testing.T, mod func(*MountOptions)) (*Session, string) {
	t.Helper()
	if !StatFSSupported {
		t.Skip("no statfs on this platform")
	}
	s, share := shareFixture(t, func(o *MountOptions) {
		o.MinFreeSpace = 1
		mod(o)
	})
	d, err := os.Open(share)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if st, err := statfs(d); err != nil || st.Blocks == 0 {
		t.Skipf("statfs reports no size here: %v, %v", st, err)
	}
	return s, share
}

// min_free_space is checked again while an upload writes: once the
// filesystem is below it, every further write of the upload is refused, and
// an atomic upload is not published.
func TestMinFreeSpaceWhileWriting(t *testing.T) {
	t.Parallel()

	half := make([]byte, freeCheckBytes/2)
	for _, atomic := range []bool{false, true} {
		s, share := freeSpaceFixture(t, func(o *MountOptions) { o.AtomicUploads = atomic })
		h, err := s.OpenWrite("big.bin", put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt(half, 0); err != nil {
			t.Fatalf("atomic %v: %v", atomic, err)
		}
		h.minFree = math.MaxInt64 // the filesystem fills up meanwhile
		if _, err := h.WriteAt(half, int64(len(half))); !errors.Is(err, ErrNoSpace) {
			t.Errorf("atomic %v: a write past the next check: %v, want ErrNoSpace", atomic, err)
		}
		h.minFree = 1 // a refused upload stays refused
		if _, err := h.WriteAt([]byte("x"), int64(len(half))); !errors.Is(err, ErrNoSpace) {
			t.Errorf("atomic %v: the next write: %v, want ErrNoSpace", atomic, err)
		}
		if !h.Refused() || h.Written() != int64(len(half)) {
			t.Errorf("atomic %v: Refused() = %v, Written() = %d", atomic, h.Refused(), h.Written())
		}
		if err := h.Close(false); atomic != errors.Is(err, ErrNoSpace) {
			t.Errorf("atomic %v: Close = %v", atomic, err)
		}
		fi, err := os.Stat(filepath.Join(share, "big.bin"))
		switch {
		case atomic && !errors.Is(err, fs.ErrNotExist):
			t.Errorf("an atomic upload refused for min_free_space was published: %v", err)
		case !atomic && (err != nil || fi.Size() != int64(len(half))):
			t.Errorf("the file of an upload refused for min_free_space: %v, %v", fi, err)
		}
	}
}

// The uploads on one filesystem share the count of bytes written since the
// last check, and a check that finds too little makes every write there
// check: many uploads together take about a MiB below the limit, not a MiB
// each.
func TestMinFreeSpaceShared(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	chunk := make([]byte, freeCheckBytes*6/10)
	var hs []*WriteHandle
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		h, err := s.OpenWrite(name, put)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close(false)
		hs = append(hs, h)
	}
	if _, err := hs[0].WriteAt(chunk, 0); err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		h.minFree = math.MaxInt64
	}
	// 1.2 MiB written by two uploads: the second one's write is checked.
	if _, err := hs[1].WriteAt(chunk, 0); !errors.Is(err, ErrNoSpace) {
		t.Errorf("the write that passed a MiB on the filesystem: %v, want ErrNoSpace", err)
	}
	// Now every write there is checked, also a small one of another upload.
	if _, err := hs[2].WriteAt([]byte("x"), 0); !errors.Is(err, ErrNoSpace) {
		t.Errorf("a byte while the filesystem is low: %v, want ErrNoSpace", err)
	}
	// So is a truncation that grows a file.
	if err := hs[0].truncate(int64(len(chunk)) + 1); !errors.Is(err, ErrNoSpace) {
		t.Errorf("growing a file while the filesystem is low: %v, want ErrNoSpace", err)
	}
	// A check that finds enough again ends it, for new uploads too.
	h, err := s.OpenWrite("d.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	if _, err := h.WriteAt([]byte("x"), 0); err != nil {
		t.Errorf("a byte once there is room again: %v", err)
	}
}

// A sparse write counts the gap it leaves: on a filesystem without sparse
// files, the gap takes blocks too.
func TestMinFreeSpaceSparse(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("sparse.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	h.minFree = math.MaxInt64
	if _, err := h.WriteAt([]byte("x"), 1<<30); !errors.Is(err, ErrNoSpace) {
		t.Errorf("one byte a GiB past the end: %v, want ErrNoSpace", err)
	}
}

// Writes run at the same time on one handle: one above the refused one can
// land first. The kept file is cut where the first refused write began, so
// a resume from its size leaves no gap.
func TestMinFreeSpaceCutsAtRefusal(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(o *MountOptions) { o.OnConflict = ConflictOverwrite })
	h, err := s.OpenWrite("big.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	const k = 1 << 10
	if _, err := h.WriteAt(bytes.Repeat([]byte("a"), 512*k), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt(bytes.Repeat([]byte("c"), 32*k), 768*k); err != nil {
		t.Fatal(err)
	}
	h.minFree = math.MaxInt64
	if _, err := h.WriteAt(bytes.Repeat([]byte("b"), 256*k), 512*k); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("the write that passed a MiB: %v, want ErrNoSpace", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(share, "big.bin"))
	if err != nil || !bytes.Equal(got, bytes.Repeat([]byte("a"), 512*k)) {
		t.Errorf("kept %d bytes, want the 512 KiB before the refused write: %v", len(got), err)
	}

	// An overwrite in place cuts only what it wrote: the old file ran past
	// the refused write.
	old := bytes.Repeat([]byte("o"), 2*freeCheckBytes)
	if err := os.WriteFile(filepath.Join(share, "old.bin"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err = s.OpenWrite("old.bin", OpenFlags{Write: true, Creat: true})
	if err != nil {
		t.Fatal(err)
	}
	h.minFree = math.MaxInt64
	h.space.low.Store(true)
	if _, err := h.WriteAt([]byte("n"), 0); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("an overwrite while low: %v, want ErrNoSpace", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(share, "old.bin")); err != nil || !bytes.Equal(got, old) {
		t.Errorf("an overwrite in place refused for space changed the old file: %d bytes, %v", len(got), err)
	}
}

// A client may go back and write a header last. When that is refused too,
// the file keeps what arrived, but nobody may continue it: its size does not
// say that the header is missing.
func TestMinFreeSpaceHeaderRefused(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("rec.mkv", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("....data"), 0); err != nil {
		t.Fatal(err)
	}
	h.minFree = math.MaxInt64
	h.space.low.Store(true)
	for _, off := range []int64{8, 0} {
		if _, err := h.WriteAt([]byte("head"), off); !errors.Is(err, ErrNoSpace) {
			t.Fatalf("a write at %d while low: %v, want ErrNoSpace", off, err)
		}
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(share, "rec.mkv")); got != "....data" {
		t.Errorf("the file is %q", got)
	}
	resumes(t, s, "rec.mkv", "without its header", ErrNotOwnUpload)
}

// A growth of a MiB or more (a sparse write, a truncation) is checked at
// once, against min_free_space plus the growth: the file needs that room
// in the end. It refuses the upload without making the filesystem low for
// the others.
func TestMinFreeSpaceGrowth(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(*MountOptions) {})
	d, err := os.Open(share)
	if err != nil {
		t.Fatal(err)
	}
	avail, ok := freeSpace(statfs(d))
	d.Close()
	if !ok {
		t.Fatal("statfs failed")
	}
	// Past the free space even from the end of the first write, with room
	// for what the tests running alongside free meanwhile.
	past := avail + 256<<20
	h, err := s.OpenWrite("sparse.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	if _, err := h.WriteAt([]byte("x"), 2*freeCheckBytes); err != nil {
		t.Errorf("a byte 2 MiB in, with room for the gap: %v", err)
	}
	if _, err := h.WriteAt([]byte("x"), past); !errors.Is(err, ErrNoSpace) {
		t.Errorf("a byte past the free space: %v, want ErrNoSpace", err)
	}
	if h.space.low.Load() {
		t.Error("a growth that does not fit made the filesystem low")
	}

	h2, err := s.OpenWrite("grown.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close(false)
	if err := h2.truncate(past); !errors.Is(err, ErrNoSpace) {
		t.Errorf("growing a file past the free space: %v, want ErrNoSpace", err)
	}
	if fi, err := os.Stat(filepath.Join(share, "grown.bin")); err != nil || fi.Size() != 0 {
		t.Errorf("the refused truncation changed the file: %v, %v", fi, err)
	}
}

// A write ending at the largest offset is checked for itself: its growth
// does not overflow the count the uploads on the filesystem share, which
// would end the checks until a restart.
func TestMinFreeSpaceHugeOffset(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("far.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	if _, err := h.WriteAt([]byte("x"), math.MaxInt64-1); err == nil {
		t.Error("a byte at the largest offset was written")
	}
	if c := h.space.written.Load() - h.space.checkedAt.Load(); c < 0 || c >= freeCheckBytes {
		t.Errorf("the shared count is %d after the write", c)
	}
	h2, err := s.OpenWrite("next.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close(false)
	h2.minFree = math.MaxInt64
	chunk := make([]byte, freeCheckBytes/2)
	_, err = h2.WriteAt(chunk, 0)
	if err == nil {
		_, err = h2.WriteAt(chunk, int64(len(chunk)))
	}
	if !errors.Is(err, ErrNoSpace) {
		t.Errorf("a MiB written after it was not checked: %v", err)
	}
}

// Uploads writing at the same time on a filesystem that fills up: together
// they get through less than a MiB, not a MiB each, and then all of them
// are refused.
func TestMinFreeSpaceConcurrent(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	const n, chunk = 4, 64 << 10
	hs := make([]*WriteHandle, n)
	for i := range hs {
		h, err := s.OpenWrite(fmt.Sprintf("f%d.bin", i), put)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close(false)
		h.minFree = math.MaxInt64 // full from the start
		hs[i] = h
	}
	var wg sync.WaitGroup
	for _, h := range hs {
		wg.Go(func() {
			p := make([]byte, chunk)
			for off := int64(0); ; off += chunk {
				if _, err := h.WriteAt(p, off); err != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	var total int64
	for _, h := range hs {
		total += h.Written()
		if !h.Refused() {
			t.Error("an upload was not refused")
		}
	}
	if limit := int64(freeCheckBytes); total >= limit {
		t.Errorf("%d bytes written once the filesystem was full, want less than %d", total, limit)
	}
}

// A write refused far past the end leaves nothing a truncation could take
// unchecked: the end the upload was checked up to did not move.
func TestMinFreeSpaceTruncateAfterRefusal(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("t.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	h.minFree = math.MaxInt64
	if _, err := h.WriteAt([]byte("x"), 1<<40); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("a byte a TiB in: %v, want ErrNoSpace", err)
	}
	h.minFree = 1
	if err := h.truncate(freeCheckBytes); !errors.Is(err, ErrNoSpace) {
		t.Errorf("growing the file of a refused upload: %v, want ErrNoSpace", err)
	}
	if fi, err := os.Stat(filepath.Join(share, "t.bin")); err != nil || fi.Size() != 0 {
		t.Errorf("the file grew: %v, %v", fi, err)
	}
}

// After the upload truncates the file it opened (OpenSSH scp opens with
// WRITE|CREAT and truncates with FSETSTAT), everything above the new size
// is the upload's: a refusal cuts it like a new file's.
func TestMinFreeSpaceCutAfterTruncate(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(o *MountOptions) { o.OnConflict = ConflictOverwrite })
	if err := os.WriteFile(filepath.Join(share, "old.bin"), bytes.Repeat([]byte("o"), 2*freeCheckBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := s.OpenWrite("old.bin", OpenFlags{Write: true, Creat: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.truncate(0); err != nil {
		t.Fatal(err)
	}
	const k = 1 << 10
	if _, err := h.WriteAt(bytes.Repeat([]byte("a"), 32*k), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt(bytes.Repeat([]byte("c"), 32*k), 64*k); err != nil {
		t.Fatal(err)
	}
	h.minFree = math.MaxInt64
	h.space.low.Store(true)
	if _, err := h.WriteAt(bytes.Repeat([]byte("b"), 32*k), 32*k); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("the write while low: %v, want ErrNoSpace", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(share, "old.bin")); err != nil || !bytes.Equal(got, bytes.Repeat([]byte("a"), 32*k)) {
		t.Errorf("kept %d bytes, want the 32 KiB before the refused write: %v", len(got), err)
	}
}

// Growths of a MiB or more on one filesystem are checked one at a time,
// each after the last one's write: without sparse files, the next check
// sees the blocks it took. Smaller writes do not wait.
func TestMinFreeSpaceLargeGrowthsInTurn(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	h.space.growing.Lock() // a large growth under way
	if _, err := h.WriteAt([]byte("x"), 0); err != nil {
		t.Fatalf("a small write: %v", err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := h.WriteAt([]byte("x"), 4*freeCheckBytes)
		errc <- err
	}()
	select {
	case err := <-errc:
		t.Fatalf("a large growth did not wait for the one under way: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	h.space.growing.Unlock()
	if err := <-errc; err != nil {
		t.Errorf("the large growth after the other: %v", err)
	}

	// The turn lasts until the write is done.
	done, err := h.checkSpace(8*freeCheckBytes, 1)
	if err != nil {
		t.Fatal(err)
	}
	if h.space.growing.TryLock() {
		t.Error("the turn of a large growth ended before its write")
		h.space.growing.Unlock()
	}
	done()

	// A large growth that waited is refused if its upload was meanwhile.
	h.space.growing.Lock()
	go func() {
		_, err := h.WriteAt([]byte("x"), 16*freeCheckBytes)
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	h.noSpace.Store(true)
	h.space.growing.Unlock()
	if err := <-errc; !errors.Is(err, ErrNoSpace) {
		t.Errorf("a large growth of an upload refused while it waited: %v, want ErrNoSpace", err)
	}
}

// An overwrite with TRUNC is checked from the empty file it truncates to:
// writing or truncating up to the old size grows the file again.
func TestMinFreeSpaceTruncOpenCountsFromZero(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(o *MountOptions) { o.OnConflict = ConflictOverwrite })
	if err := os.WriteFile(filepath.Join(share, "old.bin"), make([]byte, 8*freeCheckBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := s.OpenWrite("old.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	h.minFree = math.MaxInt64
	if _, err := h.WriteAt([]byte("x"), 7*freeCheckBytes); !errors.Is(err, ErrNoSpace) {
		t.Errorf("a byte 7 MiB into the truncated file: %v, want ErrNoSpace", err)
	}
	h.minFree = 1
	if err := h.truncate(8 * freeCheckBytes); !errors.Is(err, ErrNoSpace) {
		t.Errorf("growing it back to the old size: %v, want ErrNoSpace", err)
	}
}

// A check that read the count before newer writes were counted, and ends
// after them, does not drop them: they still lead to the next check.
func TestMinFreeSpaceOldCheckKeepsCount(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	sp := h.space
	sp.written.Add(freeCheckBytes) // by uploads that then check
	snap := sp.written.Load()      // a check reads the count, and runs
	sp.written.Add(freeCheckBytes / 2)
	sp.checked(snap) // and finds enough
	h.minFree = math.MaxInt64
	if _, err := h.WriteAt(make([]byte, freeCheckBytes/2), 0); !errors.Is(err, ErrNoSpace) {
		t.Errorf("the write that makes a MiB since the check read the count: %v, want ErrNoSpace", err)
	}
}

// A filesystem that cannot tell its free space keeps the last check: a
// write passes while it found enough, and is refused while it found too
// little.
func TestMinFreeSpaceUnknownKeepsLastCheck(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close(true) }()
	_ = h.f.Close() // statfs fails from now on
	done, err := h.checkSpace(0, 2*freeCheckBytes)
	done()
	if err != nil {
		t.Errorf("a check that cannot tell, after one that found enough: %v", err)
	}
	h.space.low.Store(true)
	if _, err := h.checkSpace(0, 1); !errors.Is(err, ErrNoSpace) {
		t.Errorf("a check that cannot tell, after one that found too little: %v, want ErrNoSpace", err)
	}
}

// A check that finds too little makes every write on the filesystem check
// at once, also a small one of another upload long before the next MiB.
func TestMinFreeSpaceLowChecksEveryWrite(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	var hs [2]*WriteHandle
	for i, name := range []string{"a.bin", "b.bin"} {
		h, err := s.OpenWrite(name, put)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close(false)
		h.minFree = math.MaxInt64
		hs[i] = h
	}
	if _, err := hs[0].WriteAt([]byte("x"), 4*freeCheckBytes); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("a large growth on a full filesystem: %v, want ErrNoSpace", err)
	}
	if _, err := hs[1].WriteAt([]byte("x"), 0); !errors.Is(err, ErrNoSpace) {
		t.Errorf("a byte of another upload once a check found too little: %v, want ErrNoSpace", err)
	}
}

// A write that finds enough room again ends the checking of every write,
// for the other uploads on the filesystem too.
func TestMinFreeSpaceRecovers(t *testing.T) {
	t.Parallel()

	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	h.space.low.Store(true)
	if _, err := h.WriteAt([]byte("x"), 0); err != nil {
		t.Fatalf("a byte with room on the filesystem: %v", err)
	}
	if h.space.low.Load() {
		t.Error("a write that found room left the filesystem low")
	}
}

// A resume refused for min_free_space at the size the file had is cut back
// to that size, dropping only what landed above it.
func TestMinFreeSpaceResumeCut(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(o *MountOptions) { o.Resume = ResumeAppendOnly })
	const k = 1 << 10
	old := bytes.Repeat([]byte("o"), 512*k)
	if err := os.WriteFile(filepath.Join(share, "part.bin"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := s.OpenWrite("part.bin", reput)
	if err != nil {
		t.Fatal(err)
	}
	h.begun.Store(true) // with the write at 512 KiB, which is still to run
	if _, err := h.WriteAt(bytes.Repeat([]byte("c"), 32*k), 768*k); err != nil {
		t.Fatal(err)
	}
	h.minFree = math.MaxInt64
	h.space.low.Store(true)
	if _, err := h.WriteAt([]byte("n"), 512*k); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("the resumed write while low: %v, want ErrNoSpace", err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(share, "part.bin")); err != nil || !bytes.Equal(got, old) {
		t.Errorf("kept %d bytes, want the 512 KiB the resume started from: %v", len(got), err)
	}
}

// The file an upload opened is checked too, on its own filesystem, which
// keys the state its writes share (TestMinFreeSpaceBindMountedFile, on
// Linux, puts the file on another filesystem than its directory).
func TestMinFreeSpaceChecksOpenedFile(t *testing.T) {
	t.Parallel()

	s, share := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("new.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(false)
	fi, err := os.Stat(filepath.Join(share, "new.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if h.space != s.t.space(device(fi), 1) {
		t.Error("the upload does not count on the filesystem of its file")
	}
	if err := s.watchSpace(h, math.MaxInt64); !errors.Is(err, ErrNoSpace) {
		t.Errorf("an opened file on a full filesystem: %v, want ErrNoSpace", err)
	}
	if !s.t.space(device(fi), math.MaxInt64).low.Load() {
		t.Error("the refusal did not make the filesystem low")
	}
}

// An upload that has not written for longer than TempMaxAge keeps its
// temporary file: the janitor removes only what no open upload writes.
func TestCleanTempKeepsOpenUploads(t *testing.T) {
	t.Parallel()

	s, share := shareFixture(t, func(o *MountOptions) { o.AtomicUploads = true })
	h, err := s.OpenWrite("new.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("upload"), 0); err != nil {
		t.Fatal(err)
	}
	tmp := tempFiles(t, share)
	if len(tmp) != 1 {
		t.Fatalf("temporary files: %q", tmp)
	}
	old := time.Now().Add(-TempMaxAge - time.Hour)
	if err := os.Chtimes(filepath.Join(share, tmp[0]), old, old); err != nil {
		t.Fatal(err)
	}
	if n := s.t.CleanTemp(t.Context()); n != 0 {
		t.Errorf("CleanTemp removed %d files of an open upload", n)
	}
	if err := h.Close(false); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := readFile(t, filepath.Join(share, "new.txt")); got != "upload" {
		t.Errorf("new.txt = %q, want the upload", got)
	}
}

func TestCleanTemp(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	share := filepath.Join(base, "share")
	homes := filepath.Join(base, "homes")
	old := time.Now().Add(-TempMaxAge - time.Hour)
	files := map[string]bool{ // path: removed
		filepath.Join(share, ".gosftpd-1.part"):                  true,
		filepath.Join(share, "sub", ".gosftpd-2.part"):           true,
		filepath.Join(homes, "alice", ".gosftpd-3.part"):         true,
		filepath.Join(share, ".gosftpd-new.part"):                false, // recent
		filepath.Join(share, "upload.part"):                      false, // not ours
		filepath.Join(share, ".gosftpd-notes"):                   false,
		filepath.Join(share, ".gosftpd-dir.part", "kept.txt"):    false,
		filepath.Join(base, "outside", ".gosftpd-outside.part"):  false,
		filepath.Join(homes, "alice", "sub", ".gosftpd-4.part"):  true,
		filepath.Join(homes, "bob", ".gosftpd-5.part", "x.part"): false,
	}
	ro := filepath.Join(base, "ro")
	files[filepath.Join(ro, ".gosftpd-6.part")] = false // the server does not write there
	for p := range files {
		mustWrite(t, p, "x")
		if !strings.HasSuffix(p, "new.part") {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Chtimes(filepath.Join(share, ".gosftpd-dir.part"), old, old); err != nil {
		t.Fatal(err)
	}
	roSpec := spec("ro", ro, ConflictRename)
	roSpec.ReadOnly = true
	tbl, err := Open([]MountSpec{
		spec("share", share, ConflictRename),
		spec("home", filepath.Join(homes, UserPlaceholder), ConflictRename),
		roSpec,
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if n := tbl.CleanTemp(stopped); n != 0 {
		t.Errorf("CleanTemp removed %d files after the stop", n)
	}
	if n := tbl.CleanTemp(t.Context()); n != 4 {
		t.Errorf("CleanTemp removed %d files, want 4", n)
	}
	for p, removed := range files {
		_, err := os.Stat(p)
		if removed != errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: removed %v, want %v (%v)", p, !removed, removed, err)
		}
	}
}
