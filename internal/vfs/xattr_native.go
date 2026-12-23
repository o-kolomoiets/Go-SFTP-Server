// SPDX-License-Identifier: Apache-2.0

//go:build linux || freebsd || netbsd

package vfs

import "os"

// keepsXattrs reports whether the file system of f keeps extended
// attributes itself, where no client reaches them; see xattr_darwin.go.
func keepsXattrs(*os.File) bool { return true }
