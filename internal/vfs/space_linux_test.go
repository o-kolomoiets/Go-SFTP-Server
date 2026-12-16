// SPDX-License-Identifier: Apache-2.0

//go:build linux

package vfs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// mountChildEnv marks the copy of the test binary inMountNamespace starts.
const mountChildEnv = "GOSFTPD_VFS_MOUNT_CHILD"

// inMountNamespace reports whether this process is the copy of the test
// binary that runs t as root in a mount namespace of its own (through
// sudo -n when this user is not root); otherwise it starts that copy and
// reports its result. Without sudo or unshare, t is skipped, or fails where
// GOSFTPD_TEST_REQUIRE_SANDBOX is set (the CI's Linux cells).
func inMountNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv(mountChildEnv) == "1" {
		return true
	}
	missing := func(why string) {
		if os.Getenv("GOSFTPD_TEST_REQUIRE_SANDBOX") != "" {
			t.Fatal(why)
		}
		t.Skip(why)
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		missing("unshare is needed: " + err.Error())
	}
	argv := []string{
		"unshare", "--mount", "--propagation", "private", "--",
		"env", mountChildEnv + "=1", os.Args[0], "-test.run", "^" + t.Name() + "$", "-test.count=1", "-test.v",
	}
	if os.Geteuid() != 0 {
		if out, err := exec.CommandContext(t.Context(), "sudo", "-n", "true").CombinedOutput(); err != nil {
			missing("passwordless sudo is needed: " + err.Error() + " " + string(out))
		}
		argv = append([]string{"sudo", "-n"}, argv...)
	}
	out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput()
	switch {
	case err != nil && !bytes.Contains(out, []byte("=== RUN")):
		missing(fmt.Sprintf("no mount namespace (unshare needs CAP_SYS_ADMIN): %v %s", err, out))
	case err != nil:
		t.Fatalf("in a mount namespace: %v\n%s", err, out)
	case bytes.Contains(out, []byte("--- SKIP: "+t.Name())):
		t.Skipf("skipped in the mount namespace:\n%s", out)
	case !bytes.Contains(out, []byte("--- PASS: "+t.Name())):
		t.Fatalf("in a mount namespace, the test did not pass:\n%s", out)
	}
	return false
}

// A file bind-mounted from a full filesystem into a directory with room:
// the check before the open looks at the directory and lets it through,
// the check of the opened file refuses it. An overwrite with TRUNC leaves
// the old file as it was, and the refusal makes the file's filesystem low,
// not the directory's.
func TestMinFreeSpaceBindMountedFile(t *testing.T) {
	t.Parallel()
	if !inMountNamespace(t) {
		return
	}
	base := t.TempDir()
	small, share := filepath.Join(base, "small"), filepath.Join(base, "share")
	mustWrite(t, filepath.Join(small, "data.bin"), "precious data")
	mustWrite(t, filepath.Join(share, "data.bin"), "")
	if err := unix.Mount("tmpfs", small, "tmpfs", 0, "size=1m"); err != nil {
		t.Fatalf("mount tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(small, unix.MNT_DETACH) })
	mustWrite(t, filepath.Join(small, "data.bin"), "precious data")
	if err := unix.Mount(filepath.Join(small, "data.bin"), filepath.Join(share, "data.bin"), "", unix.MS_BIND, ""); err != nil {
		t.Fatalf("bind mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(filepath.Join(share, "data.bin"), unix.MNT_DETACH) })
	const limit = 2 << 20 // more than the tmpfs has
	d, err := os.Open(share)
	if err != nil {
		t.Fatal(err)
	}
	avail, ok := freeSpace(statfs(d))
	d.Close()
	if !ok || avail < 2*limit {
		t.Skipf("the test directory has %d bytes free", avail)
	}

	o := DefaultMountOptions()
	o.MinFreeSpace, o.OnConflict = limit, ConflictOverwrite
	tbl, err := Open([]MountSpec{{Name: "share", Path: share, Options: o}}, Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	s := session(t, tbl, "alice", tbl.FullAccess())
	for _, fl := range []OpenFlags{put, {Write: true, Creat: true}, reput} {
		if _, err := s.OpenWrite("data.bin", fl); !errors.Is(err, ErrNoSpace) {
			t.Errorf("%+v to a file on a full filesystem: %v, want ErrNoSpace", fl, err)
		}
	}
	if got := readFile(t, filepath.Join(share, "data.bin")); got != "precious data" {
		t.Errorf("the refused uploads changed the file to %q", got)
	}
	small1, err := os.Stat(filepath.Join(share, "data.bin"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.Stat(share)
	if err != nil {
		t.Fatal(err)
	}
	if !s.t.space(device(small1), limit).low.Load() || s.t.space(device(dir), limit).low.Load() {
		t.Error("the refusal did not make the file's filesystem low, and only it")
	}
	h, err := s.OpenWrite("new.bin", put)
	if err != nil {
		t.Fatalf("an upload to the filesystem with room: %v", err)
	}
	if _, err := h.WriteAt([]byte("x"), 0); err != nil {
		t.Error(err)
	}
	if err := h.Close(false); err != nil {
		t.Error(err)
	}
}
