// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// An upload that ends before all of the file arrived leaves a piece, and
// under resume = "own" only the user who uploaded it may continue it (ADR
// 0015). What the table remembers about users' files (users.go) lasts an
// hour and ends with the process, so the file itself says that it is
// unfinished, and whose it is, in an extended attribute: its mark. Clients
// can neither read nor set extended attributes.
//
// An upload marks its file when it ends unfinished, and every markEvery
// while it runs: a crash or a power cut leaves no time for it. A shorter
// upload is soon sent again, and marking each would slow down small ones.
// The mark goes when an upload of the user ends well, when another user
// changes the file, and when the user uploads to the file's name again and
// the bytes go to another file.
//
// Marking is best effort: on a file system without extended attributes only
// the table's memory tells whose a file is.
const (
	unfinishedAttr = "user.gosftpd.unfinished"
	markEvery      = 10 * time.Second
	// markFits is how far the last write of an upload that was killed may
	// be from its last mark: more than markEvery, as a slow disk may hold
	// up the write that renews the mark.
	markFits  = time.Minute
	markNever = math.MaxInt64
)

// mark says whose unfinished upload a file is, and how the upload left the
// file: once somebody else has written to it, as a program on the host may,
// it is the user's piece no more. The attribute's value is "1048576 alice"
// for an upload that ended with so many bytes in the file, and
// "2026-12-23T08:00:00Z+1048576 alice" for one that was still running then
// and found so many bytes in the file when it began.
type mark struct {
	user string
	size int64     // of the file when the upload ended; -1 while it runs
	at   time.Time // the file's modification time when a running upload set the mark
	from int64     // the size of the file that a running upload did not write
}

func (m mark) running() bool { return m.user != "" && m.size < 0 }

func (m mark) String() string {
	if m.running() {
		return m.at.UTC().Format(time.RFC3339) + "+" + strconv.FormatInt(m.from, 10) + " " + m.user
	}
	return strconv.FormatInt(m.size, 10) + " " + m.user
}

// parseMark returns the mark a value stands for, or the zero mark, which is
// nobody's.
func parseMark(value string) mark {
	state, user, _ := strings.Cut(value, " ")
	if size, err := strconv.ParseInt(state, 10, 64); err == nil && size >= 0 {
		return mark{user: user, size: size}
	}
	when, start, _ := strings.Cut(state, "+")
	at, err := time.Parse(time.RFC3339, when)
	if from, err2 := strconv.ParseInt(start, 10, 64); err == nil && err2 == nil && from >= 0 {
		return mark{user: user, size: -1, at: at, from: from}
	}
	return mark{}
}

// fits reports whether the marked file is still as the upload left it. A
// killed upload could not say how: its last write came soon after its last
// mark, or a little before when the clock was set back.
func (m mark) fits(fi fs.FileInfo) bool {
	if !m.running() {
		return m.size == fi.Size()
	}
	return fi.Size() >= m.from && fi.ModTime().Sub(m.at).Abs() <= markFits
}

// markOn returns the mark of f, and whether f has one at all.
func markOn(f *os.File) (m mark, marked bool) {
	value, err := getxattr(f, unfinishedAttr)
	if err != nil {
		return mark{}, false
	}
	return parseMark(value), true
}

// wrote counts n bytes that the upload wrote, 0 for a truncation, and sets
// or ends the mark when that is due.
func (h *WriteHandle) wrote(n int) {
	h.written.Add(int64(n))
	due := h.markDue.Load()
	if due == markNever {
		return
	}
	now := h.s.t.now()
	if now.UnixNano() < due || !h.markDue.CompareAndSwap(due, now.Add(markEvery).UnixNano()) {
		return // or another write does it
	}
	h.marking.Lock()
	defer h.marking.Unlock()
	switch {
	case h.markDue.Load() == markNever: // the upload ended meanwhile
	case !h.owned:
		if h.unmark(); !h.marked {
			h.markDue.Store(markNever)
		}
	default:
		h.markRunning()
	}
}

// markRunning marks the file of an upload that is still running; h.marking
// is held. When its first gap is where it was the last time, no write is
// about to fill it: the client writes here and there, see inOrder.
func (h *WriteHandle) markRunning() {
	size, whole, _ := h.there.ends()
	gap := int64(-1)
	if whole < size {
		gap = whole
	}
	stuck := gap >= 0 && gap == h.gapThen
	h.gapThen = gap
	if stuck || !h.inOrder() {
		h.unmark()
	} else if fi, err := h.f.Stat(); err == nil {
		h.mark(mark{user: h.s.user, size: -1, at: fi.ModTime(), from: h.openSize.Load()})
	}
}

// ended brings the mark of the user's own file up to date when the upload
// ends: finished is whether the client closed it with nothing refused or
// failed. That is all a server can know: a client that cancels an upload
// closes it like one that has sent everything.
func (h *WriteHandle) ended(finished bool) {
	h.markDue.Store(markNever)
	h.marking.Lock() // a write may be setting the mark
	defer h.marking.Unlock()
	if finished || h.broken.Load() {
		h.unmark()
	} else if fi, err := h.f.Stat(); err == nil {
		h.mark(mark{user: h.s.user, size: fi.Size()})
	}
}

// mark marks the file; h.marking is held.
func (h *WriteHandle) mark(m mark) {
	if m.user == "" || h.passed.Load() {
		return
	}
	if setxattr(h.f, unfinishedAttr, m.String()) == nil {
		h.marked = true
	}
	if h.passed.Load() { // meanwhile, see passOver
		h.unmark()
	}
}

// unmark ends the file's mark, also another user's; h.marking is held.
func (h *WriteHandle) unmark() {
	if h.marked && removexattr(h.f, unfinishedAttr) == nil {
		h.marked = false
	}
}

// inOrder reports whether the file is what a client can have left so far
// that sends it from its beginning to its end: it does not go on far above
// its first gap, and no bytes are lost in front of that, which the client
// must have sent again. After a crash nobody may append to any other file:
// that would cut it at one of its gaps, or leave in it what was not replaced
// as the client asked.
func (h *WriteHandle) inOrder() bool {
	size, whole, _ := h.there.ends()
	return size-whole <= maxSpread && h.lost.Load() >= whole
}

// checkOrder takes the mark of an upload that is still running off a file
// that is not inOrder any more: gosftpd may be killed before a write comes
// to mark the file again.
func (h *WriteHandle) checkOrder() {
	if h.inOrder() {
		return
	}
	h.marking.Lock()
	defer h.marking.Unlock()
	if h.markDue.Load() != markNever {
		h.unmark()
	}
}

// passOver notes that the client uploads to the name of the file at rel
// again, and that the bytes go to another file: a copy, or a temporary file.
// A client that resumes by this name afterwards means the newer upload, so
// what the user left here must not be continued: neither a piece nor, once
// it has ended, an upload that still runs.
func (s *Session) passOver(v *view, rel string) {
	if f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0); err == nil {
		defer f.Close()
		if fi, err := f.Stat(); err == nil {
			s.passOverOpen(fi) // before the mark goes: it sets none after that
			if m, _ := markOn(f); m.user != "" && m.user == s.user {
				own := s.isCreated(v, rel)
				if removexattr(f, unfinishedAttr) == nil && own {
					s.refreshCreated(v, rel) // else the changed file seems to be somebody else's
				}
			}
		}
	}
	s.uploadedAgain(v, rel, true)
}

// passOverOpen is passOver for an upload of the user that has fi open.
func (s *Session) passOverOpen(fi os.FileInfo) {
	t := s.t
	t.wmu.Lock()
	defer t.wmu.Unlock()
	for _, h := range t.writing {
		if h.s.user == s.user && os.SameFile(h.ino, fi) {
			h.passed.Store(true)
		}
	}
}

// maxSpread is more than a client that sends a file from its beginning to
// its end has on the way at a time, and so more than can lie above a write
// that did not get into the file: OpenSSH sends up to 65 writes of 255 KiB
// before it waits for an answer, PuTTY hundreds of 4 KiB.
const maxSpread = 20 << 20

// gapRange is how far back from the end of a file a crash can have left a
// gap. One further back is part of the file, and so is one that the upload
// found there.
const gapRange = 64 << 20

// gapMargin is what is cut off in front of a gap that a file system found:
// it finds whole blocks only, and the block before may be written in part.
const gapMargin = 1 << 20

// Lose notes that the session did not carry out a write at off, so that
// Close treats it like one that failed: the file ends in front of it, and its
// user can resume it.
func (h *WriteHandle) Lose(off int64) { h.lose(off) }

// lose notes that the bytes from off on did not get into the file, though
// the client sent them.
func (h *WriteHandle) lose(off int64) {
	if off < 0 {
		return
	}
	storeMin(&h.lost, off)
	h.checkOrder()
}

// lostBy returns why bytes are missing in the file.
func (h *WriteHandle) lostBy() error {
	switch {
	case h.noSpace.Load():
		return ErrNoSpace
	case h.immutable.Load():
		return ErrImmutable
	}
	return errWriteFailed
}

// endWhole ends the file of an upload that did not end well where its first
// gap begins, so that a resume from its size goes on where bytes are
// missing: writes that ran at the same time as one that did not get into
// the file may have landed above it. Nothing in front of the gap is cut,
// and nothing at all unless it is a lost write that left the gap and no more
// than maxSpread lies above it: a client that writes here and there, such as
// a program on sshfs, may remember what the server took, and send only what
// is missing later. Nobody may continue a file that keeps its gap, nor one
// in which bytes were not replaced as the client asked, or that somebody
// else changed meanwhile.
func (h *WriteHandle) endWhole() {
	size, whole, last := h.there.ends()
	lost := h.lost.Load()
	fi, err := h.f.Stat()
	switch {
	case err != nil || fi.Size() < size || fi.Size() > max(size, last) || lost < whole:
	case fi.Size() == whole:
		return
	case lost == whole && last-whole <= maxSpread && h.f.Truncate(whole) == nil:
		return
	}
	h.broken.Store(true)
}

// cutAtGap ends the piece of an upload that a crash or a power cut stopped
// in front of a gap: nobody could do it then, as endWhole does. What the
// file had when that upload began stays. It returns ErrCutBack if there was
// a gap: the client asked for the file's size before, and has to ask again.
func (h *WriteHandle) cutAtGap(size int64) error {
	from := h.opened.from
	gap, ok := firstGap(h.f, from, max(size-gapRange, from))
	if !ok || gap >= size {
		return nil
	}
	keep := max(gap-gapMargin, from)
	if err := h.f.Truncate(keep); err != nil {
		return osError(err)
	}
	h.marking.Lock()
	defer h.marking.Unlock()
	h.mark(mark{user: h.opened.user, size: keep})
	return ErrCutBack
}
