// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Programs on the host often wait for a file to be closed after writing. A
// user who is refused must not set them off for another user's file.
func TestRefusedResumeIsNoWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	alice, bob := as(t, tbl, "alice", "upload"), as(t, tbl, "bob", "upload")
	if _, err := upload(t, alice, "a.txt", put, "alice's"); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, filepath.Join(dir, "a.txt"), unix.IN_CLOSE_WRITE|unix.IN_MODIFY|unix.IN_ATTRIB); err != nil {
		t.Fatal(err)
	}
	seen := func() bool {
		n, err := unix.Read(fd, make([]byte, 4096))
		if err != nil && !errors.Is(err, unix.EAGAIN) {
			t.Fatal(err)
		}
		return n > 0
	}
	resumes(t, bob, "a.txt", "another user's file", ErrNotOwnUpload)
	if seen() {
		t.Error("a refused resume looks like a write to programs on the host")
	}
	resumes(t, alice, "a.txt", "one's own file", nil)
	if !seen() {
		t.Error("a resume was not seen at all")
	}
}
