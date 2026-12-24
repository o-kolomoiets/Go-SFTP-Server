// SPDX-License-Identifier: Apache-2.0

//go:build unix

package supervisor

import (
	"io/fs"
	"os"
	"syscall"
)

// owner is the number of the user that fi belongs to, -1 for unknown.
func owner(fi fs.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// ownedByUs reports whether fi, from Lstat, belongs to this process's user.
func ownedByUs(fi fs.FileInfo) bool { return owner(fi) == os.Getuid() }
