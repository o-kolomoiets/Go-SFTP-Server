// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// OpenFlags are the SFTP open flags relevant to writing.
type OpenFlags struct {
	Read, Write, Append, Creat, Trunc, Excl bool
}

// Conflict outcomes recorded for an upload.
const (
	ConflictNone        = "none"
	ConflictRenamed     = "renamed"
	ConflictOverwritten = "overwritten"
	ConflictVersioned   = "versioned"
)

// WriteHandle is an open upload.
type WriteHandle struct {
	und *undecided // the first write decides what the upload is, or decided it; nil: the OPEN did

	s         *Session
	v         *view
	rel       string
	f         *os.File
	virtual   string // final client path
	conflict  string
	reserved  bool        // the file was created by this upload
	owned     bool        // the file is the user's: reserved, or a resume of the user's upload
	id        fs.FileInfo // identity of the created file
	ino       fs.FileInfo // the open file, for the table's writer registry
	guarded   bool        // append-only resume: bytes below minOffset are immutable
	inPlace   bool        // opened an existing file and did not truncate it: a resume, or an overwrite without TRUNC
	truncOpen bool        // an overwrite in place with TRUNC: OpenWrite truncates once min_free_space passed
	minOffset int64
	maxSize   int64        // max_file_size; 0: no limit
	openSize  atomic.Int64 // the file's size at open, lowered by truncations: what the upload did not write
	there     coverage     // which bytes of the file are there
	lost      atomic.Int64 // from where on bytes the client sent are missing in the file, or math.MaxInt64; see lose
	sizing    sync.RWMutex // held while the file is truncated, and for reading by its writes: there and lost follow the file
	// min_free_space, checked while writing (see space.go); space is nil
	// when it is not.
	space   *space
	minFree int64
	end     atomic.Int64 // the highest end of a write or truncation that passed the check, at least the size at open
	// For an upload through a temporary file (see publish.go): rel is the
	// temporary file until Close publishes it under target.
	target    string
	excl      bool   // the client opened with EXCL: publishing never replaces or renames
	version   string // where publishing moved the replaced file
	key       string // the session's writers map key: the virtual path at open
	requested string // the opened name, which rel can differ from; see start
	alone     bool   // the first write began the upload: see sending
	written   atomic.Int64
	refused   atomic.Bool  // a write or truncation past max_file_size
	noSpace   atomic.Bool  // a write refused for min_free_space
	immutable atomic.Bool  // a write or truncation refused by the append-only guard
	failed    atomic.Bool  // a write or truncation failed in the file system (ENOSPC, EIO)
	changed   atomic.Bool  // this upload truncated the file
	opened    mark         // the file's mark when the upload opened it, see unfinished.go
	markDue   atomic.Int64 // when a write brings the mark up to date next, in Unix nanoseconds; markNever: not at all
	marking   sync.Mutex   // held while the mark is changed
	marked    bool         // the file has a mark, which is last; under marking
	last      mark
	ahead     atomic.Bool  // the file was marked, as it has to be before the second write: see markAhead
	renamedAt atomic.Int64 // 1 + what was written when the user renamed the file on another connection; 0: they have not
	gapThen   int64        // where the first gap began when a write last came to mark the file, or -1; under marking
	passed    atomic.Bool  // the user uploaded to the file's name again: see passOver
	broken    atomic.Bool  // the file is not what the client sent up to its size: see endWhole
	startMax  int64        // with startErr: where the first write may begin at most
	startGone int64        // with startErr, if not 0: only where it may not, the size that the file had: see expect
	startErr  error        // why it may not begin further on; nil: it may, see checkStart
	begun     atomic.Bool  // with startErr: the first write has come
	behind    atomic.Bool  // it began too far on, and nothing of this upload gets into the file
	refusal   sync.Once    // for the first request that was refused or failed: see fails
	closed    atomic.Bool  // Close has come to closing the file: see claim
	gone      atomic.Bool  // the file was removed, and a new one has its inode number: see claim
	closeOnce sync.Once
	closeErr  error
	info      fs.FileInfo // the file when it was closed
}

// Path returns the client path the data is written to; with the rename
// policy it differs from the requested one.
func (h *WriteHandle) Path() string { return h.now().virtual }

// Conflict returns ConflictNone, ConflictRenamed, ConflictOverwritten or
// ConflictVersioned. For an upload through a temporary file it is known
// once the upload is closed.
func (h *WriteHandle) Conflict() string { return h.now().conflict }

// Version returns the client path the replaced file was moved to under
// on_conflict = "version", or "".
func (h *WriteHandle) Version() string {
	h = h.now()
	if h.version == "" {
		return ""
	}
	return h.s.virtual(h.v, h.version)
}

// Refused reports whether a write or truncation was refused, for
// max_file_size, min_free_space, by the append-only guard or for beginning
// behind the end of the file: the upload is incomplete.
func (h *WriteHandle) Refused() bool {
	h = h.now()
	return h.refused.Load() || h.noSpace.Load() || h.immutable.Load() || h.behind.Load()
}

// Failed reports whether a write or truncation failed in the file system
// (a full disk, an I/O error): the upload is incomplete.
func (h *WriteHandle) Failed() bool { return h.now().failed.Load() }

// Written returns the number of bytes written so far.
func (h *WriteHandle) Written() int64 { return h.now().written.Load() }

// StartOffset returns the size of the file when an append-only resume
// opened it; ok is false for other uploads.
func (h *WriteHandle) StartOffset() (offset int64, ok bool) {
	h = h.now()
	return h.minOffset, h.guarded
}

// WriteAt writes at an absolute offset. A resumed upload may not write
// below the size the file had when it was opened, and no upload past
// max_file_size (checked on the end of the write, so a sparse file cannot
// slip past it). Once its filesystem has less free space than
// min_free_space (see space.go), every further write of the upload is
// refused. Once bytes are missing in the file (see lose), so are the writes
// behind them, but not those in front, which may have been sent before. The
// first write can decide which file the upload goes to, see undecided.
func (h *WriteHandle) WriteAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil // says nothing, not even where the client begins
	}
	if h.und != nil {
		u, err := h.begin(off)
		if err != nil {
			return 0, err
		}
		h = u
	}
	noted := false // whether h knows what became of the bytes
	defer func() {
		if !noted { // a panic
			h.there.failed(off + int64(len(p)))
			h.lose(off)
		}
	}()
	n, err := h.writeAt(p, off, &noted)
	noted = true
	h.fails(err)
	return n, err
}

// fails is told of the error that a request of the upload ends with.
func (h *WriteHandle) fails(err error) {
	if err != nil && !h.untouched() && (h.Refused() || h.Failed()) {
		h.refusal.Do(func() { h.s.uploadFails(h) }) // no answer is sent before that
	}
}

// untouched reports whether the upload opened a file to go on with it, and has
// left it as it was, or was refused because that is gone.
func (h *WriteHandle) untouched() bool {
	return (h.inPlace || h.behind.Load()) && h.written.Load() == 0 && !h.changed.Load()
}

func (h *WriteHandle) writeAt(p []byte, off int64, noted *bool) (int, error) {
	if err := h.checkStart(off); err != nil {
		return 0, err
	}
	if h.guarded && off < h.minOffset {
		h.immutable.Store(true)
		if off+int64(len(p)) > h.minOffset {
			h.lose(h.minOffset)
		}
		return 0, ErrImmutable
	}
	if lost := h.lost.Load(); lost != math.MaxInt64 && off > lost-int64(len(p)) {
		h.lose(off) // it may begin in front of the first one
		return 0, h.lostBy()
	}
	if h.maxSize > 0 && (off < 0 || off > h.maxSize-int64(len(p))) {
		h.refused.Store(true)
		return 0, ErrTooLarge
	}
	if h.space != nil {
		done, err := h.checkSpace(off, int64(len(p)))
		if err != nil {
			h.lose(off)
			return 0, err
		}
		defer done()
	}
	h.markAhead()
	n, err := h.write(p, off, noted)
	if n > 0 {
		h.wrote(n)
	}
	return n, osError(err)
}

// write writes to the file and notes what got into it.
func (h *WriteHandle) write(p []byte, off int64, noted *bool) (int, error) {
	h.sizing.RLock()
	defer h.sizing.RUnlock()
	n, err := h.f.WriteAt(p, off)
	h.there.wrote(off, int64(n))
	if err != nil {
		h.there.failed(off + int64(len(p)))
		h.failed.Store(true)
		h.lose(off + int64(n))
	}
	*noted = true
	h.checkOrder()
	return n, err
}

// truncate sets the file size; a resumed upload may not cut existing data
// (OpenSSH truncates to the old size after an interrupted reput, which is
// allowed).
func (h *WriteHandle) truncate(size int64) (err error) {
	if h.und != nil {
		u, err := h.resizing(size)
		if u == nil {
			return err
		}
		h = u
	}
	defer func() { h.fails(err) }()
	if err := h.checkSize(size); err != nil {
		return err
	}
	if h.guarded && size < h.minOffset {
		h.immutable.Store(true)
		return ErrImmutable
	}
	if h.maxSize > 0 && size > h.maxSize {
		h.refused.Store(true)
		return ErrTooLarge
	}
	if h.space != nil && size > h.end.Load() {
		done, err := h.checkSpace(size, 0)
		if err != nil {
			return err
		}
		defer done()
	}
	if err := h.resize(size); err != nil {
		h.failed.Store(true)
		return osError(err)
	}
	h.changed.Store(true)
	h.s.sizes.forget(h.v, h.requested, h.rel)
	h.wrote(0)
	return nil
}

// resize truncates the file once the writes that run have ended.
func (h *WriteHandle) resize(size int64) error {
	h.sizing.Lock()
	defer h.sizing.Unlock()
	if err := h.f.Truncate(size); err != nil {
		return err
	}
	h.truncated(size)
	h.checkOrder()
	return nil
}

// removeIfUnused deletes the file this upload created, if it is still empty
// and still at its path: the session may have renamed it, and another user
// may have put a file there or written into it since.
func (h *WriteHandle) removeIfUnused() bool {
	cur, err := h.f.Stat()
	if err != nil || cur.Size() != 0 || h.id == nil || !os.SameFile(cur, h.id) {
		return false
	}
	onDisk, err := h.v.root.Lstat(h.rel)
	if err != nil || !os.SameFile(cur, onDisk) {
		return false
	}
	return removeEntry(h.v.root, h.rel, false) == nil
}

// claim registers h as the only writer of its file. A file another upload
// (of any session) has open cannot be opened in place: the new writer would
// change bytes the other one wrote, behind its back.
func (t *Table) claim(h *WriteHandle) error {
	ino, err := h.f.Stat()
	if err != nil {
		return osError(err)
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	for _, w := range t.writing {
		if !os.SameFile(w.ino, ino) {
			continue
		}
		// A file that was removed frees its inode number once it is closed, a
		// moment before release: one that h just created can have it.
		if !h.reserved || !w.closed.Load() {
			return ErrBusy
		}
		w.gone.Store(true)
	}
	h.ino = ino
	t.writing = append(t.writing, h)
	return nil
}

func (t *Table) release(h *WriteHandle) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	t.writing = slices.DeleteFunc(t.writing, func(w *WriteHandle) bool { return w == h })
}

// claimedBy returns the uploads of the session s that have a file open.
func (t *Table) claimedBy(s *Session) []*WriteHandle {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	var hs []*WriteHandle
	for _, h := range t.writing {
		if h.s == s {
			hs = append(hs, h)
		}
	}
	return hs
}

// store counts an upload that is being closed on the mount with a host path,
// or, with n = -1, one that was.
func (t *Table) store(hostPath string, n int) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	if t.storing == nil {
		t.storing = map[string]int{}
	}
	if t.storing[hostPath] += n; t.storing[hostPath] == 0 {
		delete(t.storing, hostPath)
	}
}

// Storing returns the host paths of the mounts, of all generations of t, on
// which uploads are being closed: their data has arrived, or their
// connection has ended, and the disk may still have to write it.
func (t *Table) Storing() []string {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	return slices.Collect(maps.Keys(t.storing))
}

// openedHandle claims the file of a new handle of v; on failure the file is
// closed. The handle is complete before claim publishes it to other
// sessions (isCreated reads its session and view).
func (s *Session) openedHandle(v *view, h *WriteHandle) (*WriteHandle, error) {
	h.s, h.v = s, v
	h.lost.Store(math.MaxInt64)
	h.markDue.Store(s.t.now().Add(markEvery).UnixNano())
	if err := s.t.claim(h); err != nil {
		_ = h.f.Close()
		return nil, err
	}
	return h, nil
}

// reservedHandle returns a handle for a file this upload just created.
func (s *Session) reservedHandle(v *view, rel string, f *os.File, conflict string) (*WriteHandle, error) {
	h, err := s.openedHandle(v, &WriteHandle{rel: rel, f: f, conflict: conflict, reserved: true, owned: true})
	if err != nil {
		return nil, err
	}
	h.id = h.ino
	// Another upload can have opened the file in place, written it and closed
	// it before the claim.
	if fi, err := h.f.Stat(); err != nil || fi.Size() > 0 {
		h.giveBack()
		return nil, cmp.Or(osError(err), ErrBusy)
	}
	return h, nil
}

// resumed claims the file of an upload written in place; own makes it the
// user's. It also returns the file as it is once this is its only writer.
func (s *Session) resumed(v *view, h *WriteHandle, own bool) (*WriteHandle, fs.FileInfo, error) {
	h.owned = own // before claim publishes h: isCreated of other sessions reads it
	h, err := s.openedHandle(v, h)
	if err != nil {
		return nil, nil, err
	}
	fi, err := h.f.Stat()
	if err != nil {
		h.giveBack()
		return nil, nil, osError(err)
	}
	h.openSize.Store(fi.Size())
	h.there.opened(fi.Size())
	h.readMark()
	if own {
		h.id = h.ino // read only by this session
	}
	return h, fi, nil
}

// giveBack closes the file of an upload that is refused after it claimed
// the file.
func (h *WriteHandle) giveBack() {
	h.s.t.release(h)
	_ = h.f.Close()
}

// arrived reports whether the upload, being closed, marks its file as
// arrived: closed by the client with nothing refused or failed and no
// error, the cases sftpd audits as ok. That is all a server can know: a
// client that cancels closes normally too.
func (h *WriteHandle) arrived(aborted bool) bool {
	return !aborted && !h.Refused() && !h.failed.Load() && h.closeErr == nil
}

// Fresh reports whether hooks should hear of this upload (ADR 0010). An
// upload that wrote an existing file in place without truncating it is
// news only if it changed the file; an append-only resume, which needs
// only write, also only if the file was the user's when it opened, so that
// nobody sharing a mount can fire hooks on another user's file.
func (h *WriteHandle) Fresh() bool {
	switch h = h.now(); {
	case h.guarded:
		return h.owned && h.written.Load() > 0
	case h.inPlace:
		return h.written.Load() > 0 || h.changed.Load()
	}
	return true
}

// Located returns the file of a closed upload with its identity, for hooks.
func (h *WriteHandle) Located() Where {
	h = h.now()
	return Where{Mount: h.v.name(), HostPath: h.v.hostPath(h.rel), Info: h.info}
}

// Close finishes the upload. When aborted (the connection broke), or refused
// for where it began or because the file that it went on with is gone, and no
// byte was written to a file this upload created, the empty file is removed.
func (h *WriteHandle) Close(aborted bool) error {
	if h.und != nil {
		return h.closeUndecided(aborted)
	}
	h.closeOnce.Do(func() {
		// Until the end no other upload can change the file. What is deferred
		// frees it after a panic too.
		defer h.s.t.release(h)
		defer h.f.Close()
		h.s.t.store(h.v.m.hostPath, 1)
		defer h.s.t.store(h.v.m.hostPath, -1)
		if h.target != "" {
			h.closeErr = h.closeTemp(aborted)
			return
		}
		finished, removed := false, false
		defer func() {
			h.s.unregister(h, removed)
			// The stat redirect that OpenWrite set for this upload lasts
			// RedirectTTL from its end, also of an interrupted one, which a
			// resume continues.
			h.s.uploadEnds(h, finished && h.closeErr == nil, removed)
		}()
		finished = !aborted && !h.Refused() && !h.Failed()
		if !finished {
			h.endWhole()
		}
		var why error
		if finished {
			why = h.nothingSent()
			finished = why == nil
		}
		removed = (aborted || h.behind.Load() || why != nil) &&
			h.reserved && h.written.Load() == 0 && h.removeIfUnused()
		// A resume that wrote nothing changed nothing: its entry (ADR 0010)
		// and the file's mark stay as they were.
		wrote := h.written.Load() > 0 || h.changed.Load()
		record := h.owned && !removed && (h.reserved || wrote || h.Failed())
		if record || wrote {
			h.ended(finished)
		}
		var st fs.FileInfo
		if !removed {
			st, _ = h.f.Stat()
			h.info = st
		}
		h.closed.Store(true)
		h.closeErr = cmp.Or(osError(h.f.Close()), why)
		if record && st != nil {
			h.s.closedCreated(h, st, h.arrived(aborted))
		}
	})
	return h.closeErr
}

// OpenWrite opens vp for an upload, applying the mount's conflict policy:
//
//   - a new file needs the write permission;
//   - EXCL on an existing file always fails;
//   - APPEND, or WRITE without CREAT and TRUNC, is a resume: see openResume;
//   - WRITE|CREAT without TRUNC can be either: the first write tells, see
//     undecided;
//   - any other write to an existing file is a conflict: rename (write to a
//     new name, needs write), reject, or overwrite (needs overwrite).
func (s *Session) OpenWrite(vp string, fl OpenFlags) (*WriteHandle, error) {
	v, rel, err := s.resolve(vp)
	switch {
	case errors.Is(err, fs.ErrNotExist) && s.topLevel(vp):
		return nil, ErrDenied // creating entries in the virtual root
	case err != nil:
		return nil, err
	case v == nil:
		return nil, ErrDenied
	case rel == ".":
		return nil, ErrIsDir
	case v.m.readOnly, v.perm&(PermWrite|PermOverwrite) == 0, inVersions(v.opts(), rel):
		return nil, ErrDenied
	}
	if err := s.checkFree(v, rel); err != nil {
		return nil, err
	}

	if v.leavesOpen(fl) {
		if file := s.lastTold(v, rel); v.regular(rel) != nil || file != rel && v.regular(file) != nil {
			return s.openUndecided(v, rel, file, fl)
		}
	}
	file := rel
	if isResume(fl) {
		// OpenSSH reput stats the name right before it resumes at the size it
		// got: through a stat redirect, the size of the user's copy. The resume
		// must go to that copy too, never to the original. PuTTY and FileZilla
		// ask for the size of what they have opened.
		file = s.shown(v, rel)
	} else {
		s.clearRedirect(v, rel)
	}
	h, err := s.openWrite(v, file, fl)
	if err != nil {
		return nil, err
	}
	if fl.Trunc || fl.Excl {
		s.sizes.forget(v, rel, h.rel) // the client does not go on with a file
	} else {
		s.answered(v, rel, file, h.ino)
	}
	return s.start(v, rel, h)
}

// start completes the upload h of a client that opened requested.
func (s *Session) start(v *view, requested string, h *WriteHandle) (*WriteHandle, error) {
	if limit := v.opts().MinFreeSpace; limit > 0 && StatFSSupported {
		if err := s.watchSpace(h, limit); err != nil {
			_ = h.Close(true) // removes a file this upload created
			return nil, err
		}
	}
	if h.truncOpen {
		// After the check of the opened file: a refused upload leaves
		// the old file as it was.
		if err := h.truncate(0); err != nil {
			_ = h.Close(true)
			return nil, err
		}
	}
	if h.rel != requested {
		s.passOver(v, requested)
	}
	s.uploadedAgain(v, h.rel, false)
	h.maxSize = v.opts().MaxFileSize
	name := h.rel
	if h.target != "" {
		name = h.target // the name is given when the upload is closed
	}
	h.virtual = s.virtual(v, name)
	h.key = h.virtual
	s.register(h)
	h.requested = requested
	e := sending{final: name, file: h.ino, open: h, alone: h.alone}
	if h.target != "" {
		e.final = ""
	}
	if name == requested {
		s.wentThere(v, requested, e)
	} else {
		s.wentElsewhere(v, requested, name, e)
	}
	return h, nil
}

func (s *Session) openWrite(v *view, rel string, fl OpenFlags) (*WriteHandle, error) {
	opts := v.opts()
	fi, err := v.root.Stat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !fl.Creat {
			return nil, fs.ErrNotExist
		}
		if !v.perm.Has(PermWrite) {
			return nil, ErrDenied
		}
		return s.openNew(v, rel, fl)
	case err != nil:
		return nil, osError(err)
	case fi.IsDir():
		return nil, ErrIsDir
	case !fi.Mode().IsRegular():
		return nil, ErrNotRegular
	case fl.Excl:
		return nil, ErrExists
	case isResume(fl) && opts.AtomicUploads:
		return nil, ErrResumeDisabled // an atomic upload has nothing to continue
	case isResume(fl):
		return s.openResume(v, rel, fl.Append)
	}

	return s.openConflict(v, rel, fl)
}

// openNew opens an upload to rel, where there is no file. The client may be
// about to go on with one that is gone since it asked for the size: with APPEND
// it says so, and without TRUNC its first write does, if it begins at that size
// (programs on sshfs create files and write anywhere). It would leave a gap in
// place of what is gone, see checkStart.
func (s *Session) openNew(v *view, rel string, fl OpenFlags) (*WriteHandle, error) {
	opts := v.opts()
	var h *WriteHandle
	var err error
	if opts.AtomicUploads {
		h, err = s.tempHandle(v, rel)
	} else {
		var f *os.File
		if f, err = v.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, opts.filePerm()); err != nil {
			// Lost a race, or rel is a dangling symlink: do not follow it.
			return nil, osError(err)
		}
		h, err = s.reservedHandle(v, rel, f, ConflictNone)
	}
	if err != nil {
		return nil, err
	}
	h.excl = opts.AtomicUploads && fl.Excl
	switch {
	case fl.Trunc, fl.Excl && !fl.Append:
	case fl.Append:
		h.startErr = ErrPastEnd
	default:
		h.expect(0)
	}
	return h, nil
}

// expect is told the size of the file that a client may go on with by writing
// anywhere: if it was told a larger one, it must not begin there.
func (h *WriteHandle) expect(size int64) {
	if told, _ := h.s.sizes.of(h.v, cmp.Or(h.target, h.rel)); told > size {
		h.startGone, h.startErr = told, ErrPastEnd
	}
}

// replaces reports whether the user may replace every file, and so go on with
// it, too.
func (v *view) replaces() bool {
	return v.opts().OnConflict == ConflictOverwrite && v.perm.Has(PermOverwrite)
}

// mayReplace returns why the policy refuses every upload over the existing
// file at rel.
func (v *view) mayReplace(rel string) error {
	opts := v.opts()
	needs := PermWrite // under version the old file is kept
	switch opts.OnConflict {
	case ConflictReject:
		return ErrConflict
	case ConflictOverwrite:
		needs = PermOverwrite
	case ConflictRename, ConflictVersion:
	}
	if !v.perm.Has(needs) {
		return ErrDenied
	}
	if opts.OnConflict == ConflictVersion || opts.OnConflict == ConflictOverwrite && opts.AtomicUploads {
		// Only a file is replaced, not a symlink: refuse now, not after
		// the transfer.
		return regularTarget(v.root, rel)
	}
	return nil
}

// openConflict opens an upload to an existing file by the conflict policy.
func (s *Session) openConflict(v *view, rel string, fl OpenFlags) (*WriteHandle, error) {
	if err := v.mayReplace(rel); err != nil {
		return nil, err
	}
	opts := v.opts()
	switch opts.OnConflict {
	case ConflictReject:
		return nil, ErrConflict
	case ConflictVersion:
		return s.tempHandle(v, rel)
	case ConflictOverwrite:
		if opts.AtomicUploads {
			return s.tempHandle(v, rel)
		}
		// Not O_TRUNC: truncate only once this is the file's only writer.
		f, err := v.root.OpenFile(rel, os.O_WRONLY|oNonblock, 0)
		if err != nil {
			return nil, osError(err)
		}
		if err := requireRegular(f); err != nil {
			_ = f.Close()
			return nil, err
		}
		// Writing the user's own file in place keeps it the user's, as a
		// resume does; checked on the open file before a truncation.
		_, own, _, _ := s.look(v, rel, f)
		h, now, err := s.resumed(v, &WriteHandle{rel: rel, f: f, conflict: ConflictOverwritten, inPlace: !fl.Trunc, truncOpen: fl.Trunc}, own)
		if err == nil && !fl.Trunc {
			if h.opened.crashed(now) {
				_, err = h.cutAtGap(now.Size())
			}
			h.expect(now.Size())
		}
		if err != nil {
			if h != nil {
				h.giveBack()
			}
			return nil, err
		}
		return h, nil
	case ConflictRename:
		if opts.AtomicUploads {
			return s.tempHandle(v, rel) // the free name is chosen on Close
		}
		var f *os.File
		final, err := opts.freeName(rel, func(cand string) error {
			var err error
			f, err = v.root.OpenFile(cand, os.O_WRONLY|os.O_CREATE|os.O_EXCL, opts.filePerm())
			return err
		})
		if err != nil {
			return nil, err
		}
		return s.reservedHandle(v, final, f, ConflictRenamed)
	}
	return nil, fmt.Errorf("unknown conflict policy %q", opts.OnConflict)
}

// isResume reports whether open flags continue an existing file: APPEND, or
// WRITE without CREAT and TRUNC (ROADMAP §6.2 rows 4 and 5).
func isResume(fl OpenFlags) bool { return fl.Append || (!fl.Creat && !fl.Trunc) }

// openResume opens an existing file to continue an upload (OpenSSH reput,
// paramiko mode "a", Cyberduck). It may not go to another name: the client
// writes at the offset where it stopped. Under resume = "own" (ADR 0015)
// the file must be the user's own unfinished upload, unless they could
// replace it (the overwrite policy and the overwrite permission). The
// append-only guard keeps the existing bytes unchanged; only WRITE without
// APPEND, by a user who could replace the file, is a plain write.
//
// Offsets are used as sent, also with APPEND: requests are served in
// parallel, so "write at the end" would reorder pipelined writes (OpenSSH
// reput sends correct offsets). A client that sends offset 0 for APPEND
// gets "existing data is immutable" instead of overwriting the file.
func (s *Session) openResume(v *view, rel string, appendOnly bool) (*WriteHandle, error) {
	opts := v.opts()
	replaces := v.replaces()
	plain := !appendOnly && replaces
	switch {
	case plain:
	case opts.Resume == ResumeOff:
		return nil, ErrResumeDisabled
	case !v.perm.Has(PermWrite):
		return nil, ErrDenied
	}
	mine := opts.Resume == ResumeOwn && !replaces
	if mine && s.notUnfinished(v, rel) {
		return nil, ErrNotOwnUpload
	}
	f, err := v.root.OpenFile(rel, os.O_WRONLY|oNonblock, 0)
	if err != nil {
		return nil, osError(err)
	}
	// A resume of the user's own upload keeps the file the user's: its
	// close records the file again (ADR 0010). Checked on the open file,
	// not by its name, which another connection could change meanwhile.
	fi, own, _, err := s.look(v, rel, f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	h := &WriteHandle{rel: rel, f: f, conflict: ConflictNone, guarded: true, inPlace: true}
	if plain {
		h.conflict, h.guarded = ConflictOverwritten, false
	}
	h, now, err := s.resumed(v, h, own)
	if err != nil {
		return nil, err
	}
	// An upload that had the file open may have ended before this one claimed
	// it, and left the file changed, or as one that nobody may continue.
	_, unfinished := s.left(v, rel, h.opened, now)
	cut := false
	switch {
	case !plain && own && !identify(fi).matches(now):
		err = ErrBusy
	case mine && !unfinished:
		err = ErrNotOwnUpload
	case h.opened.crashed(now) && (h.opened.user == s.user || replaces):
		cut, err = h.cutAtGap(now.Size())
	}
	if err == nil && cut && appendOnly {
		err = ErrCutBack // the client has asked for the size: OpenSSH does before it opens the file
	}
	if err != nil {
		h.giveBack()
		return nil, err
	}
	if h.guarded {
		h.minOffset = h.openSize.Load() // nothing below it can change: this is the only writer
	}
	switch {
	case cut:
	case h.guarded:
		h.startMax, h.startErr = h.minOffset, ErrPastEnd
	default:
		h.expect(now.Size())
	}
	return h, nil
}

// notUnfinished reports whether the file at rel is known not to be an
// unfinished upload of the user. It opens it to read: closing a file that was
// open for writing tells the host's programs that it was written (inotify),
// and no user may do that to another user's file.
func (s *Session) notUnfinished(v *view, rel string) bool {
	f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	_, _, unfinished, err := s.look(v, rel, f)
	return err == nil && !unfinished
}

// mayResume reports whether openResume may continue the file at rel, for a
// user who may not replace it, as far as that can be told without opening the
// file for writing.
func (s *Session) mayResume(v *view, rel string) bool {
	opts := v.opts()
	switch {
	case opts.AtomicUploads, opts.Resume == ResumeOff, !v.perm.Has(PermWrite):
		return false
	case opts.Resume == ResumeOwn:
		return !s.notUnfinished(v, rel)
	}
	return true
}

// freeName tries the rename template with n = 1 … MaxRenameAttempts next to
// rel, then with a timestamp, calling try for each candidate until it does
// not fail with fs.ErrExist. try must create or claim the candidate
// atomically.
func (o *MountOptions) freeName(rel string, try func(cand string) error) (string, error) {
	dir, base := filepath.Split(rel)
	stem, ext := splitExt(base, o.CompoundExts)
	for n, tried := 1, 0; tried < o.MaxRenameAttempts; n++ {
		cand := filepath.Join(dir, candidate(o.RenameTemplate, stem, strconv.Itoa(n), ext))
		if cand == rel {
			continue // a shortened stem gave back the original name
		}
		tried++
		err := try(cand)
		if err == nil {
			return cand, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", osError(err)
		}
	}
	// Many copies already: avoid an O(n²) scan with a unique name.
	var b [2]byte
	_, _ = rand.Read(b[:])
	tag := time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
	cand := filepath.Join(dir, candidate(o.RenameTemplate, stem, tag, ext))
	if err := try(cand); err != nil {
		return "", osError(err)
	}
	return cand, nil
}

// splitExt splits "report.tar.gz" into "report" and ".tar.gz" when
// ".tar.gz" is one of compound. A leading dot does not start an extension:
// ".env" has none.
func splitExt(name string, compound []string) (stem, ext string) {
	lower := strings.ToLower(name)
	for _, ce := range compound {
		if strings.HasSuffix(lower, strings.ToLower(ce)) && len(name) > len(ce) {
			return name[:len(name)-len(ce)], name[len(name)-len(ce):]
		}
	}
	ext = filepath.Ext(name)
	if ext == name {
		return name, ""
	}
	return name[:len(name)-len(ext)], ext
}

// candidate expands the rename template, shortening stem so the name fits
// maxNameLen bytes without splitting a UTF-8 sequence. An extension too long
// to keep is shortened as part of the stem.
func candidate(tmpl, stem, n, ext string) string {
	expand := func(stem string) string {
		return strings.NewReplacer("{stem}", stem, "{n}", n, "{ext}", ext).Replace(tmpl)
	}
	if len(expand("")) > maxNameLen/2 {
		stem, ext = stem+ext, ""
	}
	stems := max(strings.Count(tmpl, "{stem}"), 1)
	limit := max((maxNameLen-len(expand("")))/stems, 1)
	for len(stem) > limit {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return expand(stem)
}
