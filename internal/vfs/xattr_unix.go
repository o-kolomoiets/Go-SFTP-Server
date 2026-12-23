// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin || freebsd || netbsd

package vfs

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// maxXattr is the longest value of an extended attribute gosftpd uses. It
// has the user's name in it: those of configured users have at most 32
// bytes; without a configuration file a client may call itself anything.
const maxXattr = 255

var (
	errXattrTooLong = errors.New("value too long for an extended attribute")
	errNoXattrs     = errors.New("the file system does not keep extended attributes itself")
)

// getxattr returns the value of an extended attribute of f.
func getxattr(f *os.File, name string) (string, error) {
	if !keepsXattrs(f) {
		return "", errNoXattrs
	}
	var buf [maxXattr]byte
	var n int
	err := onFD(f, func(fd int) (err error) {
		n, err = unix.Fgetxattr(fd, name, buf[:])
		return err
	})
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

func setxattr(f *os.File, name, value string) error {
	if len(value) > maxXattr {
		return errXattrTooLong
	}
	if !keepsXattrs(f) {
		return errNoXattrs
	}
	return onFD(f, func(fd int) error { return unix.Fsetxattr(fd, name, []byte(value), 0) })
}

func removexattr(f *os.File, name string) error {
	return onFD(f, func(fd int) error { return unix.Fremovexattr(fd, name) })
}

// onFD calls fn with the descriptor of f, which stays open meanwhile, again
// when a signal interrupted it (network and FUSE file systems).
func onFD(f *os.File, fn func(fd int) error) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	err = c.Control(func(fd uintptr) {
		for {
			if ferr = fn(int(fd)); !errors.Is(ferr, unix.EINTR) {
				return
			}
		}
	})
	return errors.Join(err, ferr)
}
