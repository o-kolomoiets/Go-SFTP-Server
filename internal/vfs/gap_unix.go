// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin || freebsd

package vfs

import (
	"os"

	"golang.org/x/sys/unix"
)

// firstGap returns where the first gap of f above from begins, or the size
// of f. A gap that from lies in began further back and does not count. ok is
// false where the file system cannot tell.
func firstGap(f *os.File, from int64) (gap int64, ok bool) {
	err := onFD(f, func(fd int) (err error) {
		if from > 0 {
			if from, err = unix.Seek(fd, from, unix.SEEK_DATA); err != nil {
				return err
			}
		}
		gap, err = unix.Seek(fd, from, unix.SEEK_HOLE)
		return err
	})
	return gap, err == nil
}
