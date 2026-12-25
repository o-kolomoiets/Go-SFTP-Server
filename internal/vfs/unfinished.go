// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"errors"
	"io/fs"
	"math"
	"os"
	"slices"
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
// An upload marks its file when it ends unfinished, and while it runs, since a
// crash or a power cut leaves no time for it: before its second write, and
// then every markEvery.
// An upload of a single write is soon sent again, and marking each would slow
// down small ones. The mark goes when an upload of the user ends well, when
// another user changes the file, and when the user renames the file, by which
// a client says that it is whole. It stays, but gives nobody the right to
// continue the file, when the user uploads to the file's name again and the
// bytes go to another file, and when bytes are missing in the middle of it.
//
// An upload to a file that is not the user's own marks it while it runs, too,
// but as nobody's: the next one has to know that there can be a gap, and
// nobody gets the right to continue the file by it.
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
// and found so many bytes in the file when it began. There is no name after
// the space when the file was not the user's own. ";no-resume" in front of the
// space says that nobody may continue the file by the mark.
type mark struct {
	user     string    // "": nobody's
	size     int64     // of the file when the upload ended; -1 while it runs
	at       time.Time // the file's modification time when a running upload set the mark
	from     int64     // the size of the file that a running upload did not write
	noResume bool      // the user has sent the file again since, or bytes are missing in it
}

const noResume = "no-resume"

func (m mark) running() bool { return m.size < 0 }

func (m mark) String() string {
	state := strconv.FormatInt(m.size, 10)
	if m.running() {
		state = m.at.UTC().Format(time.RFC3339) + "+" + strconv.FormatInt(m.from, 10)
	}
	if m.noResume {
		state += ";" + noResume
	}
	return state + " " + m.user
}

// parseMark returns the mark a value stands for, or the zero mark, which is
// nobody's.
func parseMark(value string) mark {
	state, user, _ := strings.Cut(value, " ")
	state, flag, flagged := strings.Cut(state, ";")
	if flagged && flag != noResume {
		return mark{}
	}
	if size, err := strconv.ParseInt(state, 10, 64); err == nil && size >= 0 {
		return mark{user: user, size: size, noResume: flagged}
	}
	when, start, _ := strings.Cut(state, "+")
	at, err := time.Parse(time.RFC3339, when)
	if from, err2 := strconv.ParseInt(start, 10, 64); err == nil && err2 == nil && from >= 0 {
		return mark{user: user, size: -1, at: at, from: from, noResume: flagged}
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

// crashed reports whether gosftpd or the host stopped while an upload wrote
// the marked file, which is as that left it: it can have a gap that the client
// did not make.
func (m mark) crashed(fi fs.FileInfo) bool {
	return m.running() && !m.noResume && m.fits(fi)
}

// markOn returns the mark of f, and whether f has one at all.
func markOn(f *os.File) (m mark, marked bool) {
	value, err := getxattr(f, unfinishedAttr)
	if err != nil {
		return mark{}, false
	}
	return parseMark(value), true
}

// readMark notes the mark of the file that the upload goes on with. Other
// sessions know of the upload already, and may make it one that nobody
// continues, see passOver.
func (h *WriteHandle) readMark() {
	h.marking.Lock()
	defer h.marking.Unlock()
	h.opened, h.marked = markOn(h.f)
	h.last = h.opened
	if h.marked || h.owned && !h.truncOpen {
		// The first write makes the mark wrong, or a long resume lost by a
		// crash. The one in front of it may be about to land.
		h.markDue.Store(0)
		h.gapThen = -1
	}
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
	size, whole, _ := h.there.ends()
	gap := int64(-1)
	if whole < size {
		gap = whole
	}
	// When the first gap is where it was the last time, no write is about to
	// fill it: the client writes here and there, see inOrder.
	stuck := gap >= 0 && gap == h.gapThen
	h.gapThen = gap
	h.markRunning(stuck)
}

// markAhead marks the file before the second write of an upload changes it.
// The first one runs alone (see the gate of sftpd), so whenever a crash
// leaves a gap, the file has a mark that tells the next upload to look for it.
func (h *WriteHandle) markAhead() {
	if h.ahead.Load() || h.written.Load() == 0 {
		return
	}
	h.marking.Lock()
	defer h.marking.Unlock()
	if !h.ahead.Load() {
		h.markRunning(false)
		h.ahead.Store(true) // not before: the writes that see it do not wait
	}
}

// markRunning marks the file of an upload unless that has ended; h.marking
// is held. Nobody may continue one with a gap that stays, so a file that is
// not the user's own has no mark then.
func (h *WriteHandle) markRunning(gapStays bool) {
	if h.markDue.Load() == markNever {
		return
	}
	stays := gapStays || !h.inOrder()
	user := h.s.user
	if !h.owned {
		if user = ""; stays {
			h.unmark()
			return
		}
	}
	if fi, err := h.f.Stat(); err == nil {
		h.mark(mark{user: user, size: -1, at: fi.ModTime(), from: h.openSize.Load(), noResume: stays})
	}
}

// ended brings the file's mark up to date when the upload ends: finished is
// whether the client closed it with nothing refused or failed. That is all a
// server can know: a client that cancels an upload closes it like one that
// has sent everything.
func (h *WriteHandle) ended(finished bool) {
	h.markDue.Store(markNever)
	h.marking.Lock() // a write may be setting the mark
	defer h.marking.Unlock()
	if finished || h.renamedWhole() {
		h.unmark()
	} else if fi, err := h.f.Stat(); err == nil {
		m := mark{user: h.s.user, size: fi.Size(), noResume: h.broken.Load()}
		if !h.owned {
			m.user = ""
		}
		h.mark(m)
	}
}

// renamed notes that the user has renamed the file on another connection, and
// said by that that it is whole: the one of this upload may have broken after
// the last byte, which a server can learn much later.
func (h *WriteHandle) renamed() {
	h.marking.Lock()
	defer h.marking.Unlock()
	if h.lacks() {
		return // it is not
	}
	h.unmark()
	h.ahead.Store(false) // if the client writes on, it marks the file again
	h.renamedAt.Store(h.written.Load() + 1)
}

// renamedWhole reports whether the user has done so, and nothing was written to
// the file since, or did not get into it.
func (h *WriteHandle) renamedWhole() bool {
	return h.renamedAt.Load() == h.written.Load()+1 && !h.lacks()
}

// lacks reports whether bytes that the client sent are known to be missing in
// the file: in front of its end, or because a write was refused.
func (h *WriteHandle) lacks() bool {
	size, whole, _ := h.there.ends()
	return whole < size || h.lost.Load() != math.MaxInt64 || h.Refused()
}

// mark marks the file; h.marking is held.
func (h *WriteHandle) mark(m mark) {
	m.noResume = m.noResume || h.passed.Load()
	if setxattr(h.f, unfinishedAttr, m.String()) == nil {
		h.marked, h.last = true, m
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

// checkOrder marks the file of an upload that is still running as one that
// nobody may continue once it is not inOrder any more: gosftpd may be killed
// before a write comes to mark the file again.
func (h *WriteHandle) checkOrder() {
	if h.inOrder() {
		return
	}
	h.marking.Lock()
	defer h.marking.Unlock()
	if h.marked && !h.last.noResume {
		h.markRunning(true)
	}
}

// passOver notes that the client uploads to the name of the file at rel
// again, and that the bytes go to another file: a copy, or a temporary file.
// A client that resumes by this name afterwards means the newer upload, so
// what the user left here must not be continued: neither a piece nor, once
// it has ended, an upload that still runs. The file stays known as one that
// is not whole, see moves.
func (s *Session) passOver(v *view, rel string) {
	if f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0); err == nil {
		defer f.Close()
		if fi, err := f.Stat(); err == nil {
			s.passOverOpen(fi) // they mark the file themselves
			if m, _ := markOn(f); m.user != "" && m.user == s.user && !m.noResume {
				m.noResume = true
				own := s.isCreated(v, rel)
				if setxattr(f, unfinishedAttr, m.String()) == nil && own {
					s.refreshCreated(v, rel) // else the changed file seems to be somebody else's
				}
			}
			s.passOverOpen(fi) // one that has begun meanwhile
		}
	}
	s.uploadedAgain(v, rel, true)
}

// passOverOpen is passOver for the uploads of the user that have fi open.
func (s *Session) passOverOpen(fi os.FileInfo) {
	for _, h := range s.t.writersOf(fi) {
		if h.s.user == s.user {
			h.passOver()
		}
	}
}

func (h *WriteHandle) passOver() {
	h.passed.Store(true)
	h.marking.Lock()
	defer h.marking.Unlock()
	if h.marked && !h.last.noResume {
		h.mark(h.last)
	}
}

// endMark ends the mark on a file that the user has renamed to rel, if it is
// theirs or nobody's: a client that sends files under a temporary name renames
// them once they are whole, also when its connection broke right before it
// could say so. fi is the file. One that an upload still writes keeps its mark,
// unless that is the user's on another connection, see renamed.
func (s *Session) endMark(v *view, rel string, fi fs.FileInfo) {
	if !fi.Mode().IsRegular() {
		return
	}
	writers := s.t.writersOf(fi)
	for _, w := range writers {
		if w.s.user == s.user && w.s != s {
			w.renamed()
		}
	}
	if len(writers) > 0 {
		return
	}
	f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return
	}
	defer f.Close()
	m, marked := markOn(f)
	nobodys := m.user == "" && (!m.running() || v.replaces()) // else it can have a gap that was not looked for, see damaged
	if marked && (m.user == s.user || nobodys) {
		_ = removexattr(f, unfinishedAttr)
	}
}

// unfinishedAt reports whether the file at rel is known not to be whole: an
// upload is writing it, or one broke off or was refused, and nobody has
// changed the file since.
func (s *Session) unfinishedAt(v *view, rel string) bool {
	fi, err := v.root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if slices.ContainsFunc(s.t.writersOf(fi), func(w *WriteHandle) bool { return !w.renamedWhole() }) {
		return true
	}
	if e, ok := s.entry(v, rel); ok && e.unfinished && e.id.matches(fi) {
		return true
	}
	f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	m, marked := markOn(f)
	return marked && m.fits(fi)
}

// maxSpread is more than a client that sends a file from its beginning to
// its end, if not quite in order, has on the way at a time, and so more than
// can lie above a write that did not get into the file: OpenSSH sends up to 65
// writes of 255 KiB before it waits for an answer, PuTTY hundreds of 4 KiB.
const maxSpread = 20 << 20

// gapRange is how far back from the end of a file a power cut can have left a
// gap, or gosftpd that was killed while a client wrote here and there. One
// further back is part of the file, and so is one that the upload found there.
const gapRange = 64 << 20

// gapMargin is what is cut off in front of a gap that a file system found:
// it finds whole blocks only, and the block before may be written in part.
const gapMargin = 1 << 20

// Lose notes that the session did not carry out a write at off, so that
// Close treats it like one that failed: the file ends in front of it, and its
// user can resume it.
func (h *WriteHandle) Lose(off int64) { h.now().lose(off) }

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
// missing: the client may have sent what lies above it before the write that
// did not get into the file. Nothing in front of the gap is cut,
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

// gapIn returns where the first gap begins that a crash can have left in the
// piece f with the mark m: what the file had when its upload began stays. A
// gosftpd that is killed leaves none in a file that was sent in order, as the
// session writes it in that order: not every file system would tell. APFS can
// fill a gap with zeros that a write behind the end of the file leaves.
func gapIn(f *os.File, m mark, size int64) (gap int64, ok bool) {
	gap, ok = firstGap(f, m.from, max(size-gapRange, m.from))
	return gap, ok && gap < size
}

// cutAtGap ends the piece of an upload that a crash or a power cut stopped
// in front of a gap: nobody could do it then, as endWhole does. The client may
// have asked for the file's size before, and would go on where the file ended,
// or take it for whole: see checkStart and nothingSent.
func (h *WriteHandle) cutAtGap(size int64) (cut bool, err error) {
	gap, ok := gapIn(h.f, h.opened, size)
	if !ok {
		return false, nil
	}
	keep := max(gap-gapMargin, h.opened.from)
	if err := h.f.Truncate(keep); err != nil {
		return false, osError(err)
	}
	h.truncated(keep)
	h.startMax, h.startErr = keep, ErrCutBack
	h.s.sizes.shorter(h.v, h.rel, size)
	h.marking.Lock()
	defer h.marking.Unlock()
	h.mark(mark{user: h.opened.user, size: keep})
	return true, nil
}

// checkStart refuses an upload that goes on behind the end of the file: its
// client has another size in mind, and would leave a gap. The first write
// says so, which the client sent first (see the gate of sftpd).
func (h *WriteHandle) checkStart(off int64) error {
	if h.startErr == nil {
		return nil
	}
	if !h.begun.Swap(true) && off > h.startMax && (h.startGone == 0 || off == h.startGone) {
		h.behind.Store(true)
	}
	if h.behind.Load() {
		return h.startErr
	}
	return nil
}

// checkSize is checkStart for a truncation. One that comes before the first
// write may make a file larger, but not one that was cut off: the client
// would not learn of it.
func (h *WriteHandle) checkSize(size int64) error {
	if h.behind.Load() || errors.Is(h.startErr, ErrCutBack) && !h.begun.Load() && size > h.startMax {
		return h.startErr
	}
	return nil
}

// A client that finds its file at the full size has nothing left to send: it
// opens the file and closes it, as WinSCP does, and gives it its final name, or
// only does that. Nobody would look for the gap that a crash has left in the
// file then, nor notice that the file is gone or became shorter since the
// client asked for its size: another upload has failed, for one. So these
// requests are refused as the first write would be.

// nothingSent returns why the client of the upload, which is about to be
// closed, must not take the file for whole: nil when it has sent something, or
// the file is what it was told.
func (h *WriteHandle) nothingSent() error {
	if h.written.Load() > 0 {
		h.s.sizes.forget(h.v, h.requested, h.rel)
		return nil
	}
	fi, err := h.f.Stat()
	if err != nil {
		return osError(err)
	}
	told, ok := h.s.sizes.of(h.v, h.requested, h.rel)
	if !ok || told <= fi.Size() {
		return nil // also after the file was cut: the client has asked since
	}
	h.s.sizes.shorter(h.v, cmp.Or(h.target, h.rel), told)
	if errors.Is(h.startErr, ErrCutBack) {
		return ErrCutBack
	}
	return ErrPastEnd
}

// renamesPiece is nothingSent for a client that renames the file fi at rel,
// which it calls asked: that says that the file is whole, see endMark. Once
// the client has learned the size, it can rename the piece as it is: a person
// may want it out of the way.
func (s *Session) renamesPiece(v *view, asked, rel string, fi fs.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return nil
	}
	if told, ok := s.sizes.of(v, asked, rel); ok && told > fi.Size() && s.unfinishedAt(v, rel) {
		s.sizes.shorter(v, rel, told)
		return ErrCutBack
	}
	return s.missing(v, rel, fi)
}

// missing returns why the file fi at rel is known to miss bytes in front of its
// end, or nil. A piece with a gap that a crash has left is cut in front of it
// first, as the next upload to it would do. One that an upload still writes
// ends where that has lost bytes, once it ends; else the rest is on its way.
func (s *Session) missing(v *view, rel string, fi fs.FileInfo) error {
	for _, w := range s.t.writersOf(fi) {
		if w.lost.Load() < fi.Size() {
			return ErrBusy
		}
	}
	if !s.damaged(v, rel) {
		return nil
	}
	f, err := v.root.OpenFile(rel, os.O_WRONLY|oNonblock, 0)
	if err != nil {
		return osError(err)
	}
	h, now, err := s.resumed(v, &WriteHandle{rel: rel, f: f}, false)
	switch {
	case errors.Is(err, ErrBusy):
		return nil // somebody goes on with it
	case err != nil:
		return err
	}
	defer h.giveBack()
	if !h.opened.crashed(now) {
		return nil
	}
	cut, err := h.cutAtGap(now.Size())
	if cut {
		return ErrCutBack
	}
	return err
}

// damaged reports whether the file at rel is a piece with such a gap that the
// user may go on with. It opens the file to read, like notUnfinished.
func (s *Session) damaged(v *view, rel string) bool {
	f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	m, _ := markOn(f)
	if !m.crashed(fi) || m.user != s.user && !v.replaces() {
		return false
	}
	_, ok := gapIn(f, m, fi.Size())
	return ok
}
