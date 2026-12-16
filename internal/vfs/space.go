// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"math"
	"math/bits"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// freeCheckBytes is how much the uploads on one filesystem write between two
// checks of its free space against min_free_space: one fstatfs per MiB
// costs nothing next to the writes. Every write past the MiB checks, until
// one finds enough; once a check finds too little, every write there
// checks until one finds enough again. So all uploads together take at
// most a MiB below the limit, plus the writes already past their check.
// The filesystem is the one the kernel names by a device number: Btrfs
// subvolumes and ZFS datasets of one pool each count their own MiB.
const freeCheckBytes = 1 << 20

// spaceKey names a filesystem, by device number, and a min_free_space.
type spaceKey struct {
	dev   uint64
	limit int64
}

// space is what the uploads on one filesystem with one min_free_space have
// in common.
type space struct {
	written   atomic.Int64 // bytes the uploads grew their files by, in total
	checkedAt atomic.Int64 // written as it was before the last check that found enough
	low       atomic.Bool  // the last check found too little: every write checks
	growing   sync.Mutex   // held across a growth of a MiB or more: its check and its write
}

// checked records a check that found enough, which read written as
// snap before looking: bytes counted since then still count, also when an
// older check ends after a newer one.
func (sp *space) checked(snap int64) { storeMax(&sp.checkedAt, snap) }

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
	hi, b := bits.Mul64(st.BlocksAvail, st.FragmentSize)
	if hi != 0 || b > math.MaxInt64 {
		return math.MaxInt64, true
	}
	return int64(b), true
}

// watchSpace makes the writes of the upload h opened check min_free_space
// on the filesystem of its file, which is where its bytes go (a symlink or
// a bind mount can put it elsewhere than its directory), and refuses it
// while that filesystem is low. An upload whose file cannot be looked at
// is refused; one on a filesystem that cannot tell its free space is not.
// The file's size now is what the upload did not write.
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
	h.space, h.minFree = sp, limit
	h.openSize.Store(fi.Size())
	h.spaceOff.Store(math.MaxInt64)
	h.end.Store(fi.Size())
	return nil
}

// checkSpace is called before a write of n bytes at off, or a truncation to
// off+n (n = 0), and done after it. The file may grow by more than n: a
// filesystem without sparse files fills a gap with blocks, and the gap
// must be written later anyway.
//
// A growth of a MiB or more is checked at once, against min_free_space
// plus the growth, and one at a time on a filesystem until done: without
// sparse files, the next one sees the blocks this one took (the growth is
// measured again once it is its turn). A smaller one is added to what the
// uploads on the filesystem wrote since a check last found enough, and
// checks once that reaches a MiB. The end the upload was checked up to
// moves only when the check passes, so a refused write leaves nothing a
// truncation could then take unchecked. Once refused, an upload stays
// refused.
func (h *WriteHandle) checkSpace(off, n int64) (done func(), err error) {
	done = func() {}
	end := int64(-1)
	if off >= 0 && off <= math.MaxInt64-n {
		end = off + n
	}
	growth := func() int64 {
		if end < 0 {
			return n
		}
		return max(n, end-h.end.Load())
	}
	sp := h.space
	grow := growth()
	if grow >= freeCheckBytes && !h.noSpace.Load() {
		sp.growing.Lock()
		if grow = growth(); grow >= freeCheckBytes {
			done = sp.growing.Unlock
		} else {
			sp.growing.Unlock()
		}
	}
	if h.noSpace.Load() {
		done()
		return func() {}, ErrNoSpace
	}
	low := sp.low.Load()
	due, need := low, h.minFree
	switch {
	case grow >= freeCheckBytes:
		due, need = true, satAdd(need, grow)
	case grow > 0 && !due:
		due = sp.written.Add(grow)-sp.checkedAt.Load() >= freeCheckBytes
	}
	if due {
		if err := h.checkNow(low, need); err != nil {
			done()
			return func() {}, err
		}
	}
	storeMax(&h.end, end)
	return done, nil
}

// checkNow runs a check of checkSpace: it refuses the upload while its
// filesystem has less free space than min_free_space, or than need for a
// large growth. A check that finds enough starts the count again. A
// filesystem that cannot tell keeps the last check: low.
func (h *WriteHandle) checkNow(low bool, need int64) error {
	sp := h.space
	snap := sp.written.Load()
	avail, ok := freeSpace(statfs(h.f))
	switch {
	case !ok && !low:
		sp.checked(snap)
		return nil
	case !ok:
	case avail < h.minFree:
		sp.low.Store(true)
	default:
		sp.low.Store(false)
		sp.checked(snap)
		if avail >= need {
			return nil
		}
	}
	h.noSpace.Store(true)
	return ErrNoSpace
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
	if off >= 0 {
		storeMin(&h.spaceOff, off)
	}
}

// cutAtRefusal ends an upload kept in place, and refused for min_free_space,
// where its first refused write began: writes running at the same time may
// have landed above it, and a resume from the file's size would keep the
// gap. Only bytes this upload wrote are cut.
func (h *WriteHandle) cutAtRefusal() {
	off := h.spaceOff.Load()
	if !h.noSpace.Load() || off < h.openSize.Load() || off == math.MaxInt64 {
		return
	}
	if fi, err := h.f.Stat(); err == nil && fi.Size() > off {
		_ = h.f.Truncate(off)
	}
}

// truncated records a truncation of the file to size: the bytes above it
// are the upload's from now on, and may be cut, and growing the file past
// it again is checked.
func (h *WriteHandle) truncated(size int64) {
	storeMin(&h.openSize, size)
	storeMin(&h.end, size)
}

// storeMax raises a to v, if v is higher.
func storeMax(a *atomic.Int64, v int64) {
	for cur := a.Load(); v > cur; cur = a.Load() {
		if a.CompareAndSwap(cur, v) {
			return
		}
	}
}

// storeMin lowers a to v, if v is lower.
func storeMin(a *atomic.Int64, v int64) {
	for cur := a.Load(); v < cur; cur = a.Load() {
		if a.CompareAndSwap(cur, v) {
			return
		}
	}
}
