// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/sdnotify"
)

// hookGrace is the least time hooks get after the SFTP drain.
const hookGrace = 5 * time.Second

// stopSlack is what a stop may take beyond shutdown_timeout: hookGrace, the
// pipes of a killed hook program, cleanTemp (1 s), closing the audit log.
// The packaged unit's TimeoutStopSec is the default shutdown_timeout plus
// this, or more. giveUp asks for the time that disks need beyond it.
const stopSlack = 10 * time.Second

// storePatience is how long a stop waits for the connections it has closed
// while the disks answer: a slow one may still store an upload.
const storePatience = time.Minute

// waitAtMost waits until the goroutines of wg have ended, for d at most, and
// when ctx is done only a moment longer. It reports whether they have.
func waitAtMost(ctx context.Context, wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	case <-ctx.Done():
	}
	select {
	case <-done:
		return true
	case <-time.After(min(d, 100*time.Millisecond)):
		return false
	}
}

// giveUp returns a channel that is closed when a stop is to go on without
// connections that it closed at the end of drain and that have not ended:
// a disk does not answer, or they take longer than storePatience. Once ctx is
// done, it closes nothing and looks at no disk any more. It runs in wg.
func (r *running) giveUp(ctx, drain context.Context, wg *sync.WaitGroup) <-chan struct{} {
	ch := make(chan struct{})
	wg.Go(func() {
		defer r.metrics.Contain(r.log, "internal error while stopping; the stop goes on", func() { close(ch) })
		select {
		case <-ctx.Done():
		case <-drain.Done():
		}
		end := time.Now().Add(storePatience)
		for wait := ctx.Err() == nil; wait; {
			wait = r.disksWork(ctx) && time.Now().Before(end)
		}
		if ctx.Err() == nil {
			close(ch)
		}
	})
	return ch
}

// disksWork takes r.disks.Patience, or as long as a slow disk needs to
// answer, and reports whether the connections that a stop has closed may
// still end: every disk answers, or one that does stores an upload.
func (r *running) disksWork(ctx context.Context) bool {
	// systemd would end the stop after TimeoutStopSec.
	if err := sdnotify.ExtendTimeout(3*r.disks.Patience + stopSlack); err != nil {
		r.log.DebugContext(ctx, "sd_notify", "err", err)
	}
	least := time.After(r.disks.Patience)
	use := r.inUse.Load()
	var paths []string
	for _, t := range use.tables {
		for _, m := range t.Mounts() {
			paths = append(paths, m.HostPath())
		}
	}
	silent := r.disks.Silent(paths)
	select {
	case <-ctx.Done():
		return false
	case <-least:
	}
	return mayEnd(silent, use.tables[0].Storing()) // the tables share what they know of uploads
}

// mayEnd reports whether connections that a stop has closed may still end:
// no disk is silent, or uploads are being stored on one that is not.
func mayEnd(silent, storing []string) bool {
	return len(silent) == 0 || slices.ContainsFunc(storing, func(path string) bool { return !slices.Contains(silent, path) })
}
