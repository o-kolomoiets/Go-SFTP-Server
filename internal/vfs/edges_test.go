// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestListPermission checks that without list a user can neither stat nor
// list inside a mount, but can still see the mount and read a file whose
// name they know.
func TestListPermission(t *testing.T) {
	t.Parallel()

	tbl, _ := permFixture(t, DefaultMountOptions())
	// Two mounts, so that the session is not flattened.
	s := session(t, tbl, "bob", []Grant{{Mount: "inbox", Perm: PermRead}, {Mount: "docs", Perm: PermRead}})
	if _, err := s.Stat("inbox/a.txt"); !errors.Is(err, ErrDenied) {
		t.Errorf("Stat without list: %v, want ErrDenied", err)
	}
	if _, err := s.ReadDir("inbox"); !errors.Is(err, ErrDenied) {
		t.Errorf("ReadDir without list: %v, want ErrDenied", err)
	}
	if fi, err := s.Stat("inbox"); err != nil || !fi.IsDir() {
		t.Errorf("Stat of the mount = %v, %v; want a directory", fi, err)
	}
	f, err := s.OpenRead("inbox/a.txt")
	if err != nil {
		t.Fatalf("OpenRead with read: %v", err)
	}
	f.Close()

	fi, err := s.Stat("/")
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Sys() != nil {
		t.Errorf("Stat(/) = dir %v, Sys %v; want a directory without Sys", fi.IsDir(), fi.Sys())
	}
}

// TestMoveAcrossMounts checks that a rename between two writable mounts is
// refused as unsupported and leaves both mounts as they were.
func TestMoveAcrossMounts(t *testing.T) {
	t.Parallel()

	tbl, base := permFixture(t, DefaultMountOptions())
	s := session(t, tbl, "alice", tbl.FullAccess())
	for _, posix := range []bool{false, true} {
		if _, err := s.Rename("/inbox/a.txt", "/docs/a.txt", posix); !errors.Is(err, ErrUnsupported) {
			t.Errorf("Rename across mounts (posix %v): %v, want ErrUnsupported", posix, err)
		}
	}
	if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "original" {
		t.Errorf("inbox/a.txt = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(base, "docs", "a.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("docs/a.txt appeared: %v", err)
	}
}

// TestValidateModes checks that an unknown resume mode and symlink policy
// are both reported.
func TestValidateModes(t *testing.T) {
	t.Parallel()

	o := DefaultMountOptions()
	o.Resume = "sometimes"
	o.Symlinks = "follow-all"
	err := o.Validate()
	if err == nil {
		t.Fatal("Validate accepted unknown modes")
	}
	for _, want := range []string{`"sometimes"`, `"follow-all"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Validate error %q does not name %s", err, want)
		}
	}
}

// TestOverlapSkipsInvalidPath checks that a mount with an invalid path is
// reported once, for its path, and not compared with later mounts.
func TestOverlapSkipsInvalidPath(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	o := DefaultMountOptions()
	err := ValidateSpecs([]MountSpec{
		{Name: "bad", Path: "relative/dir", Options: o},
		{Name: "good", Path: filepath.Join(base, "good"), Options: o},
	})
	if err == nil {
		t.Fatal("ValidateSpecs accepted a relative path")
	}
	if msg := err.Error(); !strings.Contains(msg, "not absolute") || strings.Contains(msg, "overlap") {
		t.Errorf("ValidateSpecs error = %q, want only the relative path", msg)
	}
}

// atomicFixture returns a session on "share" (base/share with a.txt) with
// atomic uploads, the overwrite policy and perm.
func atomicFixture(t *testing.T, perm Perm) (*Session, string) {
	t.Helper()
	share := filepath.Join(t.TempDir(), "share")
	mustWrite(t, filepath.Join(share, "a.txt"), "original")
	o := DefaultMountOptions()
	o.AtomicUploads = true
	o.OnConflict = ConflictOverwrite
	tbl, err := Open([]MountSpec{{Name: "share", Path: share, Options: o}}, Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tbl.Close() })
	return session(t, tbl, "alice", []Grant{{Mount: "share", Perm: perm}}), share
}

// TestAtomicTargetAppears checks an atomic upload of a new name whose
// target appears before the upload is closed: without overwrite it is not
// published, and a directory there is never replaced. Either way the
// temporary file goes.
func TestAtomicTargetAppears(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		perm   Perm
		appear func(t *testing.T, path string)
		want   error
	}{
		{"file without overwrite", PermList | PermRead | PermWrite, func(t *testing.T, p string) {
			t.Helper()
			mustWrite(t, p, "theirs")
		}, ErrDenied},
		{"directory", PermAll, func(t *testing.T, p string) {
			t.Helper()
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, ErrIsDir},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, share := atomicFixture(t, c.perm)
			h, err := s.OpenWrite("n.txt", put)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("mine"), 0); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(share, "n.txt")
			c.appear(t, target)
			if err := h.Close(false); !errors.Is(err, c.want) {
				t.Errorf("Close = %v, want %v", err, c.want)
			}
			if fi, err := os.Lstat(target); err != nil {
				t.Errorf("the target that appeared is gone: %v", err)
			} else if fi.Mode().IsRegular() && readFile(t, target) != "theirs" {
				t.Errorf("n.txt = %q, want theirs", readFile(t, target))
			}
			if tmp := tempFiles(t, share); len(tmp) > 0 {
				t.Errorf("temporary files left: %v", tmp)
			}
		})
	}
}

// TestOverwriteOnlyPermission checks what overwrite without write allows:
// replacing a file in place, but neither a resume (which adds to the file)
// nor an upload under a new name.
func TestOverwriteOnlyPermission(t *testing.T) {
	t.Parallel()

	perm := PermList | PermRead | PermOverwrite
	for _, policy := range []ConflictPolicy{ConflictOverwrite, ConflictRename} {
		t.Run(string(policy), func(t *testing.T) {
			t.Parallel()
			opts := DefaultMountOptions()
			opts.OnConflict = policy
			tbl, base := permFixture(t, opts)
			s := session(t, tbl, "bob", []Grant{{Mount: "inbox", Perm: perm}, {Mount: "docs", Perm: PermList}})
			if _, err := s.OpenWrite("inbox/a.txt", OpenFlags{Write: true, Append: true}); !errors.Is(err, ErrDenied) {
				t.Errorf("APPEND: %v, want ErrDenied", err)
			}
			_, err := upload(t, s, "inbox/a.txt", put, "new")
			if policy == ConflictRename {
				if !errors.Is(err, ErrDenied) {
					t.Errorf("upload to a free name: %v, want ErrDenied", err)
				}
				if got := listNames(t, session(t, tbl, "alice", tbl.FullAccess()), "inbox"); len(got) != 1 {
					t.Errorf("inbox = %v, want only a.txt", got)
				}
				return
			}
			if err != nil {
				t.Errorf("overwrite: %v", err)
			}
			if got := readFile(t, filepath.Join(base, "inbox", "a.txt")); got != "new" {
				t.Errorf("a.txt = %q, want new", got)
			}
		})
	}
}

// TestUserStatesFull checks the cap on users with recorded state: once it is
// reached, expired state is swept to make room, and with nothing to sweep a
// new user's upload still works, only without being recorded.
func TestUserStatesFull(t *testing.T) {
	t.Parallel()

	s, base := fixture(t, ConflictOverwrite)
	share := filepath.Join(base, "share")
	tbl := s.t
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tbl.now = func() time.Time { return now }

	tbl.umu.Lock()
	for i := range maxUserStates {
		st := &userState{owned: newRecorded[userKey, ownEntry](), redirects: newRecorded[userKey, redirect]()}
		k := userKey{rel: "f"}
		if i%2 == 0 {
			st.owned.set(k, ownEntry{until: now.Add(time.Minute)})
		} else {
			st.redirects.set(k, redirect{final: "g", until: now.Add(time.Minute)})
		}
		tbl.users[fmt.Sprintf("u%d", i)] = st
	}
	if len(tbl.users) != maxUserStates {
		tbl.umu.Unlock()
		t.Fatalf("filled %d users, want %d", len(tbl.users), maxUserStates)
	}
	tbl.umu.Unlock()

	zed := session(t, tbl, "zed", tbl.FullAccess())
	if _, err := upload(t, zed, "z.txt", put, "z"); err != nil {
		t.Fatalf("upload with the user table full: %v", err)
	}
	if got := readFile(t, filepath.Join(share, "z.txt")); got != "z" {
		t.Errorf("z.txt = %q", got)
	}
	tbl.umu.Lock()
	_, recorded := tbl.users["zed"]
	tbl.umu.Unlock()
	if recorded {
		t.Error("zed's upload was recorded past the cap")
	}

	now = now.Add(2 * time.Minute) // everything recorded has expired
	if _, err := upload(t, zed, "z2.txt", put, "z"); err != nil {
		t.Fatal(err)
	}
	tbl.umu.Lock()
	n, st := len(tbl.users), tbl.users["zed"]
	tbl.umu.Unlock()
	if st == nil || n != 1 {
		t.Errorf("after the sweep: %d users, zed recorded %v; want only zed", n, st != nil)
	}
}
