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

// checkFree refuses a new upload to rel, before its file is opened, while
// the filesystem of its directory has less free space than min_free_space:
// a refused upload then creates or truncates nothing. watchSpace checks
// the opened file again, so a directory that cannot be opened here is not
// refused.
func (s *Session) checkFree(v *view, rel string) error {
	limit := v.opts().MinFreeSpace
	if limit <= 0 || !StatFSSupported {
		return nil
	}
	d, err := openDir(v.root, filepath.Dir(rel))
	if err != nil {
		return nil // opening the file fails too, or watchSpace refuses it
	}
	defer d.Close()
	if avail, ok := freeSpace(statfs(d)); ok && avail < limit {
		return ErrNoSpace
	}
	return nil
}

// freeSpace returns the bytes statfs found free for unprivileged users; ok
// is false for a filesystem that cannot tell (an error, or no blocks at
// all, as FUSE filesystems without statfs), which is never refused.
func freeSpace(st *StatFS, err error) (avail int64, ok bool) {
	if err != nil || st.Blocks == 0 {
		return 0, false
	}
	b := st.BlocksAvail * st.FragmentSize
	if b > math.MaxInt64 {
		return math.MaxInt64, true
	}
	return int64(b), true
}

// watchSpace makes the writes of the upload h opened check min_free_space
// on the filesystem of its file, which is where its bytes go (a symlink or
// a bind mount can put it elsewhere than its directory), and refuses it
// while that filesystem is low. It fails closed: an upload whose file
// cannot be looked at is refused. The file's size now is what the upload
// did not write.
func (s *Session) watchSpace(h *WriteHandle, limit int64) error {
	fi, err := h.f.Stat()
	if err != nil {
		return osError(err)
	}
	sp := s.t.space(device(fi), limit)
	if avail, ok := freeSpace(statfs(h.f)); ok {
		if avail < limit {
			sp.low.Store(true)
			return ErrNoSpace
		}
		sp.low.Store(false)
	}
	h.space, h.minFree, h.openSize = sp, limit, fi.Size()
	h.spaceOff.Store(math.MaxInt64)
	h.end.Store(fi.Size())
	return nil
}

// checkSpace is called before a write of n bytes at off, or a truncation to
// off+n (n = 0). The file may grow by more than n: a filesystem without
// sparse files fills a gap with blocks, and the gap must be written later
// anyway. A growth of a MiB or more is checked at once, against
// min_free_space plus the growth; a smaller one is added to what the
// uploads on the filesystem wrote since its last check, which checks once
// that reaches a MiB. Once refused, an upload stays refused.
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
	need := h.minFree
	switch {
	case grow >= freeCheckBytes:
		due = true
		need = satAdd(need, grow)
	case grow > 0 && !due:
		sp.unchecked.Add(grow)
		for c := sp.unchecked.Load(); c >= freeCheckBytes; c = sp.unchecked.Load() {
			if sp.unchecked.CompareAndSwap(c, 0) {
				due = true
				break
			}
		}
	}
	if !due {
		return nil
	}
	avail, ok := freeSpace(statfs(h.f))
	if !ok {
		return nil // cannot tell: the last check stands
	}
	if avail < h.minFree {
		sp.low.Store(true)
		h.noSpace.Store(true)
		return ErrNoSpace
	}
	sp.low.Store(false)
	if avail < need {
		h.noSpace.Store(true)
		return ErrNoSpace
	}
	return nil
}

// satAdd adds two non-negative int64s, up to math.MaxInt64.
func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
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
