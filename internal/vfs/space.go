// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"math"
	"path/filepath"
	"sync/atomic"
)

// freeCheckBytes is how much the uploads on one filesystem write between two
// checks of its free space against min_free_space: one fstatfs per MiB
// costs nothing next to the writes. Once a check finds too little, every
// write there checks until one finds enough again, so all uploads together
// take about a MiB below the limit, plus the writes under way at that
// moment.
const freeCheckBytes = 1 << 20

// spaceKey names a filesystem, by device number, and a min_free_space.
type spaceKey struct {
	dev   uint64
	limit int64
}

// space is what the uploads on one filesystem with one min_free_space have
// in common.
type space struct {
	unchecked atomic.Int64 // bytes written since the last check
	low       atomic.Bool  // the last check found too little: every write checks
}

// space returns the shared state of the uploads on device dev under limit.
func (r *registry) space(dev uint64, limit int64) *space {
	r.smu.Lock()
	defer r.smu.Unlock()
	k := spaceKey{dev, limit}
	sp := r.spaces[k]
	if sp == nil {
		if r.spaces == nil {
			r.spaces = map[spaceKey]*space{}
		}
		sp = &space{}
		r.spaces[k] = sp
	}
	return sp
}

// checkFree refuses a new upload to rel while the filesystem of its
// directory has less free space than min_free_space, and returns the state
// its writes check against (nil: no checks, as on platforms without statfs).
// The directory, not the mount's root: a directory inside a mount can be
// another filesystem.
func (s *Session) checkFree(v *view, rel string) (*space, error) {
	limit := v.opts().MinFreeSpace
	if limit <= 0 || !StatFSSupported {
		return nil, nil
	}
	d, err := openDir(v.root, filepath.Dir(rel))
	if err != nil {
		return nil, nil // opening the file fails too
	}
	defer d.Close()
	st, err := statfs(d)
	if lowOnSpace(st, err, limit) {
		return nil, ErrNoSpace
	}
	fi, err := d.Stat()
	if err != nil {
		return nil, nil
	}
	sp := s.t.space(device(fi), limit)
	sp.low.Store(false) // this check found enough
	return sp, nil
}

// lowOnSpace reports whether statfs found less free space than limit. A
// filesystem that cannot report its free space (an error, or no blocks at
// all, as FUSE filesystems without statfs) is not refused.
func lowOnSpace(st *StatFS, err error, limit int64) bool {
	return limit > 0 && err == nil && st.Blocks > 0 && st.BlocksAvail*st.FragmentSize < uint64(limit)
}

// watchSpace makes h's writes check min_free_space on sp. The file's size
// now is what the upload did not write.
func (h *WriteHandle) watchSpace(sp *space, limit int64) {
	h.space, h.minFree = sp, limit
	h.spaceOff.Store(math.MaxInt64)
	if fi, err := h.f.Stat(); err == nil {
		h.openSize = fi.Size()
	}
	h.end.Store(h.openSize)
}

// checkSpace is called before a write of n bytes at off, or a truncation to
// off+n (n = 0): it counts the bytes the file may grow by, at least n (a
// file system without sparse files fills a gap with blocks), and checks the
// free space when it is due. Once refused, an upload stays refused.
func (h *WriteHandle) checkSpace(off, n int64) error {
	if h.noSpace.Load() {
		return ErrNoSpace
	}
	grow := n
	if off >= 0 && off <= math.MaxInt64-n {
		end := off + n
		for prev := h.end.Load(); end > prev; prev = h.end.Load() {
			if h.end.CompareAndSwap(prev, end) {
				grow = max(grow, end-prev)
				break
			}
		}
	}
	sp := h.space
	due := sp.low.Load()
	if !due && grow > 0 {
		if c := sp.unchecked.Add(grow); c >= freeCheckBytes {
			sp.unchecked.Add(-c)
			due = true
		}
	}
	if !due {
		return nil
	}
	if st, err := statfs(h.f); lowOnSpace(st, err, h.minFree) {
		sp.low.Store(true)
		h.noSpace.Store(true)
		return ErrNoSpace
	}
	sp.low.Store(false)
	return nil
}

// refusedAt records a write at off refused for min_free_space.
func (h *WriteHandle) refusedAt(off int64) {
	for cur := h.spaceOff.Load(); off >= 0 && off < cur; cur = h.spaceOff.Load() {
		if h.spaceOff.CompareAndSwap(cur, off) {
			return
		}
	}
}

// cutAtRefusal ends an upload kept in place, and refused for min_free_space,
// where its first refused write began: writes running at the same time may
// have landed above it, and a resume from the file's size would keep the
// gap. Only bytes this upload wrote are cut.
func (h *WriteHandle) cutAtRefusal() {
	off := h.spaceOff.Load()
	if !h.noSpace.Load() || off < h.openSize || off == math.MaxInt64 {
		return
	}
	if fi, err := h.f.Stat(); err == nil && fi.Size() > off {
		_ = h.f.Truncate(off)
	}
}
