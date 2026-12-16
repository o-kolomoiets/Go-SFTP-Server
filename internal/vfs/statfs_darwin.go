// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// StatFSSupported reports whether StatFS works on this platform.
const StatFSSupported = true

func statfs(d *os.File) (*StatFS, error) {
	var st unix.Statfs_t
	if err := fstatfs(d, &st); err != nil {
		return nil, &os.PathError{Op: "fstatfs", Path: ".", Err: err}
	}
	return &StatFS{
		BlockSize:    uint64(st.Bsize),
		FragmentSize: uint64(st.Bsize),
		Blocks:       st.Blocks,
		BlocksFree:   st.Bfree,
		BlocksAvail:  st.Bavail,
		Files:        st.Files,
		FilesFree:    st.Ffree,
		FilesAvail:   st.Ffree,
		ID:           fsid(st.Fsid.Val),
		ReadOnly:     st.Flags&unix.MNT_RDONLY != 0,
		NameMax:      maxNameLen,
	}, nil
}

// device returns the device number of the filesystem holding fi.
func device(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev) //nolint:gosec // G115: int32, used as a key
	}
	return 0
}
