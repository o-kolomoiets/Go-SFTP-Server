// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package vfs

import "os"

const oNonblock = 0

// openDir opens the directory rel; without FIFOs there is nothing to guard.
func openDir(root *os.Root, rel string) (*os.File, error) {
	return root.Open(rel)
}
