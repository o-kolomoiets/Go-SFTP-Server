// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"math"
	"slices"
	"sync"
)

// coverage tells which bytes of a file are there: those it had when an
// upload opened it, and those the upload wrote. The writes of an upload run
// in parallel and may fail, so there can be gaps between them.
type coverage struct {
	mu    sync.Mutex
	size  int64  // of the file, unless somebody else changes it
	whole int64  // every byte below it is there
	above []span // what is there above it, in order and apart from each other
	many  bool   // there were more than maxSpans, and what they were is forgotten
	tried int64  // how far the writes that failed would have come; see failed
}

type span struct{ from, to int64 }

// maxSpans is more than the writes of a client that sends a file from its
// beginning to its end can leave above a gap, as only a few run at a time.
// One that writes here and there, such as a program on sshfs, may leave any
// number.
const maxSpans = 64

// opened starts with a file of size bytes.
func (c *coverage) opened(size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size, c.whole = size, size
}

// wrote adds n bytes at off.
func (c *coverage) wrote(off, n int64) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	w := span{off, off + n}
	c.size = max(c.size, w.to)
	// w takes in the spans i to j-1, which it touches.
	i, _ := slices.BinarySearchFunc(c.above, w.from, func(s span, from int64) int { return cmp.Compare(s.to, from) })
	j := i
	for ; j < len(c.above) && c.above[j].from <= w.to; j++ {
		w = span{min(w.from, c.above[j].from), max(w.to, c.above[j].to)}
	}
	switch {
	case w.from <= c.whole:
		c.whole = max(c.whole, w.to)
		c.above = slices.Delete(c.above, i, j)
	case c.many:
	case j == i && len(c.above) == maxSpans:
		c.above, c.many = nil, true
	default:
		c.above = slices.Replace(c.above, i, j, w)
	}
}

// failed adds a write up to end that failed. Its first bytes may be there
// all the same, and the file have grown: on a full disk the system writes
// what fits, and os.File.WriteAt does not say how much that was.
func (c *coverage) failed(end int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tried = max(c.tried, end)
}

// cut follows a truncation of the file, which may also grow it.
func (c *coverage) cut(size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size, c.tried = size, min(c.tried, size)
	if size <= c.whole {
		c.whole, c.above, c.many = size, nil, false
		return
	}
	c.above = slices.DeleteFunc(c.above, func(s span) bool { return s.from >= size })
	if n := len(c.above); n > 0 {
		c.above[n-1].to = min(c.above[n-1].to, size)
	}
}

// ends returns the size of the file, where its first gap begins, which is
// the size when there is none, and where the last bytes above that end, or
// math.MaxInt64 when that is not known. Writes that failed can have made the
// file larger than size, up to last.
func (c *coverage) ends() (size, whole, last int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	last = max(c.whole, c.tried)
	if n := len(c.above); n > 0 {
		last = max(last, c.above[n-1].to)
	}
	if c.many {
		last = math.MaxInt64
	}
	return c.size, c.whole, last
}
