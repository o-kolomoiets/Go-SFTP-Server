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
	frsize := nonNegative(st.Frsize)
	if frsize == 0 {
		frsize = nonNegative(st.Bsize)
	}
	return &StatFS{
		BlockSize:    nonNegative(st.Bsize),
		FragmentSize: frsize,
		Blocks:       st.Blocks,
		BlocksFree:   st.Bfree,
		BlocksAvail:  st.Bavail,
		Files:        st.Files,
		FilesFree:    st.Ffree,
		FilesAvail:   st.Ffree,
		ID:           fsid(st.Fsid.Val),
		ReadOnly:     st.Flags&unix.ST_RDONLY != 0,
		NameMax:      nonNegative(st.Namelen),
	}, nil
}

// device returns the device number of the filesystem holding fi.
func device(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev) //nolint:unconvert // uint32 on some architectures
	}
	return 0
}
