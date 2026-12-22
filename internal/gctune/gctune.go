// SPDX-License-Identifier: Apache-2.0

// Package gctune lets more garbage pile up between garbage collections,
// with a ballast: memory gosftpd allocates once and never uses.
//
// Go's default (GOGC=100) collects whenever the heap has doubled since the
// last collection, and not before it reaches 4 MiB. With the 2–3 MiB live
// heap of a transfer, which allocates more than it moves (a buffer for
// every SSH and SFTP packet), that is a collection for every few MiB moved:
// up to 40% of a transfer's CPU time (ADR 0014). The collector counts the
// ballast as live heap, so its goal grows by twice the ballast's size, and
// the garbage it lets pile up by the ballast's size.
package gctune

import (
	"os"
)

// BallastSize is the ballast's size.
const BallastSize = 8 << 20

// ballast stays reachable for the life of the process.
var ballast []byte

// Start allocates the ballast, unless GOGC is set in the environment to
// something other than an empty string (the operator's setting stays) or
// Start has already run. It reports whether it did. Call it first in
// main: memory the process has not used before is not written to, so the
// ballast's pages take address space but no physical memory.
func Start() bool {
	if os.Getenv("GOGC") != "" || ballast != nil {
		return false
	}
	ballast = make([]byte, BallastSize)
	return true
}
