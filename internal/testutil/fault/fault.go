// SPDX-License-Identifier: Apache-2.0

// Package fault lets a chosen statement of gosftpd panic, for the check of
// ADR 0016 that a panic ends no more than it may. test/faults compiles a copy
// of the program with a call of P in front of every statement and has the
// tests of internal/cli run it. Nothing else uses this package.
package fault

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

var (
	armed atomic.Int64 // the place that panics when it is reached, 0 for none
	fired atomic.Bool

	recording atomic.Bool
	mu        sync.Mutex
	reached   = map[int64]bool{}
)

// P is the place with the number n, counted from 1.
func P(n int64) {
	if recording.Load() {
		mu.Lock()
		reached[n] = true
		mu.Unlock()
	}
	if armed.Load() == n && armed.CompareAndSwap(n, 0) {
		fired.Store(true)
		panic("fault")
	}
}

// Arm lets place n panic when it is reached next, and only then.
func Arm(n int64) {
	fired.Store(false)
	armed.Store(n)
}

// Disarm ends that, and reports whether the place has panicked.
func Disarm() bool {
	armed.Store(0)
	return fired.Load()
}

// Record returns the places that are reached while f runs.
func Record(f func()) []int64 {
	recording.Store(true)
	f()
	recording.Store(false)
	mu.Lock()
	defer mu.Unlock()
	places := slices.Sorted(maps.Keys(reached))
	clear(reached)
	return places
}

// Harm is what a panic does beyond the one session, connection, reload or
// background task that it may end.
type Harm int

// From nothing to the worst.
const (
	None       Harm = iota
	Leaves          // something stays: a goroutine, an open file, a wrong count
	Unreported      // the log, the counter or the audit log does not say all of it
	Breaks          // something does not work any more, for others or afterwards
	Crashes         // the server ends
	Failed          // no result: the check itself failed
)

func (h Harm) String() string {
	return [...]string{"does no harm", "leaves something behind", "is not reported", "breaks something", "ends the server", "cannot be checked"}[h]
}

// Result is what came of one place.
type Result struct {
	Reached bool     // it has panicked
	Harm    Harm     // the worst of it
	Details []string // all of it
	Log     string   // the server's, if there is harm
	Places  []int64  `json:",omitempty"` // of a recording: those reached
}

// Add notes a harm.
func (r *Result) Add(h Harm, details ...string) {
	if len(details) == 0 {
		return
	}
	r.Harm = max(r.Harm, h)
	r.Details = append(r.Details, details...)
}
