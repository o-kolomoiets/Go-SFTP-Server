// SPDX-License-Identifier: Apache-2.0

package config

import (
	"syscall"
	"testing"
	"time"
)

// A disk may answer everything but the open of a directory, which gosftpd
// makes too: a look at it does the same, so that it waits as long as a disk
// is given, and not the start for ever.
func TestLookOpens(t *testing.T) {
	dir := t.TempDir()
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if _, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	(&Disks{Patience: time.Minute}).Silent([]string{dir})
	if n, err := syscall.Read(fd, make([]byte, 4096)); err != nil || n < syscall.SizeofInotifyEvent {
		t.Errorf("%s was not opened: %v", dir, err)
	}
}
