// SPDX-License-Identifier: Apache-2.0

//go:build unix

package vfs

import (
	"os"
	"syscall"
)

// oNonblock keeps opening a FIFO from blocking a worker; regular files
// ignore it.
const oNonblock = syscall.O_NONBLOCK

// openDir opens the directory rel. With O_DIRECTORY the kernel refuses
// anything else before opening it, so a FIFO or a device where a client
// names a directory fails at once instead of blocking the worker that
// serves the session.
func openDir(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY, 0)
}
