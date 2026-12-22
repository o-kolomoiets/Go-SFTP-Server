// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package gctune

import "errors"

// Resident needs mincore(2); it is measured on Linux only.
func Resident() (resident, size int, err error) {
	return 0, len(ballast), errors.ErrUnsupported
}
