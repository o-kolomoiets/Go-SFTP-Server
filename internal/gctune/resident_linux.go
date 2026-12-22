// SPDX-License-Identifier: Apache-2.0

package gctune

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Resident returns how many bytes of the ballast are in physical memory,
// by mincore(2), and the ballast's size: 0 and 0 before Start.
func Resident() (resident, size int, err error) {
	if len(ballast) == 0 {
		return 0, 0, nil
	}
	page := os.Getpagesize()
	vec := make([]byte, (len(ballast)+page-1)/page)
	// The ballast is a large object, which starts at a page boundary.
	_, _, e := unix.Syscall(unix.SYS_MINCORE,
		uintptr(unsafe.Pointer(&ballast[0])),
		uintptr(len(ballast)),
		uintptr(unsafe.Pointer(&vec[0])))
	if e != 0 {
		return 0, 0, e
	}
	for _, v := range vec {
		if v&1 != 0 {
			resident += page
		}
	}
	return resident, len(ballast), nil
}
