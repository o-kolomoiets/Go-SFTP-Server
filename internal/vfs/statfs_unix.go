// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin || freebsd

package vfs

import (
	"os"

	"golang.org/x/sys/unix"
)

// fstatfs runs fstatfs on f's descriptor, which stays open meanwhile even if
// another goroutine closes f (an upload's handle can be closed while one of
// its writes checks the free space).
func fstatfs(f *os.File, st *unix.Statfs_t) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = unix.Fstatfs(int(fd), st) }); err != nil {
		return err
	}
	return serr
}

// fsid packs the two words of a filesystem ID into one number.
func fsid(val [2]int32) uint64 {
	return uint64(uint32(val[0]))<<32 | uint64(uint32(val[1])) //nolint:gosec // G115: bit reinterpretation is intended
}
