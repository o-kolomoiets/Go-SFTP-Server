// SPDX-License-Identifier: Apache-2.0

package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// A session that ends in a panic before its client could ask for anything
// has opened its user's home directories. They are closed all the same.
func TestPanicClosesHomes(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	home := filepath.Join(base, "homes", "alice")
	for _, dir := range []string{home, filepath.Join(base, "missing")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	e := startTrap(t, func(c *Config) {
		tbl, err := vfs.Open([]vfs.MountSpec{
			{Name: "home", Path: filepath.Join(base, "homes", vfs.UserPlaceholder), Options: vfs.DefaultMountOptions()},
			{Name: "none", Path: filepath.Join(base, "missing", vfs.UserPlaceholder), Options: vfs.DefaultMountOptions()},
		}, vfs.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tbl.Close() })
		c.Mounts = tbl
	})
	held := func() bool {
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		for _, fd := range fds {
			if p, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && strings.HasPrefix(p, home) {
				return true
			}
		}
		return false
	}

	conn := e.connect(t)
	c, _ := session(t, conn)
	if !held() {
		t.Fatal("a session does not hold the home directory open")
	}
	c.Close()

	e.trap.arm("fs.denied") // for the mount in which alice has none
	if c, err := sftp.NewClient(conn); err == nil {
		c.Close()
		t.Error("the session began although its beginning panicked")
	}
	// Not much later: the garbage collector closes them too.
	waitFor(t, func() bool { return strings.Count(e.trap.String(), `"event":"session.end"`) == 2 })
	if held() {
		t.Error("the home directory is still open")
	}
	if n := e.panics(); n != 1 {
		t.Errorf("%v panics counted, want 1:\n%s", n, e.log)
	}
}
