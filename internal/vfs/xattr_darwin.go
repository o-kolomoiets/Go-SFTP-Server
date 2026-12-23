// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"os"

	"golang.org/x/sys/unix"
)

// keepsXattrs reports whether the file system of f keeps extended
// attributes itself. For others (FAT, exFAT, network shares) macOS puts them
// into a file "._NAME" next to NAME, which a client could upload: it would
// mark another user's file as its own.
func keepsXattrs(f *os.File) bool {
	var st unix.Statfs_t
	if err := onFD(f, func(fd int) error { return unix.Fstatfs(fd, &st) }); err != nil {
		return false
	}
	switch unix.ByteSliceToString(st.Fstypename[:]) {
	case "apfs", "hfs":
		return true
	}
	return false
}
