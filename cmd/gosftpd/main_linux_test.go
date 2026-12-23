// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"runtime"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// TestMainThreadIsMains: no goroutine but main runs on the main thread, where
// a call that waits for a disk would keep gosftpd from getting its signals.
func TestMainThreadIsMains(t *testing.T) {
	t.Parallel()
	const n = 50
	var wg sync.WaitGroup
	all := make(chan struct{}) // closed once each has a thread of its own
	threads := make(chan int, n)
	for range n {
		wg.Go(func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			threads <- unix.Gettid()
			<-all
		})
	}
	for range n {
		if <-threads == os.Getpid() {
			t.Error("a goroutine runs on the main thread")
		}
	}
	close(all)
	wg.Wait()
}
