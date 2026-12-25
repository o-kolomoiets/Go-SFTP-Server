// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin || freebsd

package vfs

import (
	"os"

	"golang.org/x/sys/unix"
)

// firstGap returns where the first gap of f begins that is not below start,
// or the size of f. The search begins at from: a gap that from lies in, when
// that is above start, began further back and does not count. ok is false
// where the file system cannot tell.
func firstGap(f *os.File, start, from int64) (gap int64, ok bool) {
	err := onFD(f, func(fd int) (err error) {
		if gap, err = unix.Seek(fd, from, unix.SEEK_HOLE); err != nil || gap > from || from == start {
			return err
		}
		// Only from inside a gap: inside data, some versions of macOS answer
		// SEEK_DATA with the next data, behind the gap that is looked for
		// (gnulib's lseek.c works around that).
		if from, err = unix.Seek(fd, from, unix.SEEK_DATA); err != nil {
			return err
		}
		gap, err = unix.Seek(fd, from, unix.SEEK_HOLE)
		return err
	})
	return gap, err == nil
}
