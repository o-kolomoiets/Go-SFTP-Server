// SPDX-License-Identifier: Apache-2.0

package sftpd

import "sync"

// turns lets the writes of an upload into its file one at a time, in the
// order in which the client sent them. pkg/sftp carries them out in several
// goroutines, and a write that overtakes another leaves a gap in the file when
// gosftpd is killed between the two (ADR 0015). So the gate gives every write
// that it passes on a turn, and the upload waits for it. This costs no speed:
// most file systems let only one write at a time into a file themselves.
type turns struct {
	mu      sync.Mutex
	queue   []*turn // of the writes passed on and not over yet; the first one runs
	spare   []*turn // of those that are over, for later ones
	stopped bool
	free    chan struct{} // closed once they are stopped
}

// turn is the turn of one write.
type turn struct {
	off   int64
	taken bool          // by the write that waits for it, or runs
	come  chan struct{} // gets a value when it has come
}

// add gives a write at off a turn after all others.
func (t *turns) add(off int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var n *turn
	if i := len(t.spare) - 1; i >= 0 {
		n, t.spare = t.spare[i], t.spare[:i]
	} else {
		n = &turn{come: make(chan struct{}, 1)}
	}
	n.off, n.taken = off, false
	if t.queue = append(t.queue, n); len(t.queue) == 1 {
		n.come <- struct{}{}
	}
}

// wait returns when the turn of a write at off has come, which lasts until
// over, or when the turns are stopped. A write that was given none does not
// wait. pkg/sftp's goroutines take the writes in the order in which the gate
// passed them on, so none of them waits for one that no goroutine is left for.
func (t *turns) wait(off int64) *turn {
	n := t.take(off)
	if n != nil {
		select {
		case <-n.come:
		case <-t.free:
		}
	}
	return n
}

// take returns the first turn of a write at off that is not taken.
func (t *turns) take(off int64) *turn {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, n := range t.queue {
		if n.off == off && !n.taken {
			n.taken = true
			return n
		}
	}
	return nil
}

// over ends the turn n, which wait returned.
func (t *turns) over(n *turn) {
	if n == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return
	}
	copy(t.queue, t.queue[1:])
	t.queue = t.queue[:len(t.queue)-1]
	t.spare = append(t.spare, n)
	if len(t.queue) > 0 {
		t.queue[0].come <- struct{}{}
	}
}

// stop ends all waiting, now and later. After a panic in the turns nobody may
// get the next one, and the session, which is ending, would never end.
func (t *turns) stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopped {
		t.stopped = true
		close(t.free)
	}
}
