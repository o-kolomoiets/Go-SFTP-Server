// SPDX-License-Identifier: Apache-2.0

// Command gosftpd turns a folder into an SFTP drop-box with an audit log.
package main

import (
	"context"
	"os"

	"github.com/o-kolomoiets/go-sftp-server/internal/cli"
	"github.com/o-kolomoiets/go-sftp-server/internal/gctune"
	"github.com/o-kolomoiets/go-sftp-server/internal/sandbox"
)

func main() {
	start()
	os.Exit(cli.Run(context.Background(), os.Args))
}

// start runs before the commands.
func start() {
	// Before anything else: serve starts gosftpd again to try the
	// Landlock calls under a seccomp filter (ADR 0011).
	sandbox.ProbeMain()
	// Next, while the memory it gets has not been used, so that it is
	// not written to: the heap goal 16 MiB larger, for fewer collections
	// (ADR 0014).
	gctune.Start()
}
