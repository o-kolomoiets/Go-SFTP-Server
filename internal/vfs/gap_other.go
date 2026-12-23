// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin && !freebsd

package vfs

import "os"

// firstGap cannot tell here.
func firstGap(*os.File, int64, int64) (gap int64, ok bool) { return 0, false }
