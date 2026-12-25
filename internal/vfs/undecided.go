// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
)

// undecided belongs to an upload that a client opened with WRITE|CREAT but
// neither TRUNC nor APPEND on an existing file (ROADMAP §6.2 row 3, ADR
// 0017). These flags do not say what the client is about to send: OpenSSH scp
// and SSH.NET send a file from its beginning, WinSCP and JSch the rest of one
// whose upload broke off. The first write does: at offset 0 it begins an
// upload like any other, by the conflict policy; further on it continues the
// file, as after an OPEN with APPEND. Until then the handle has opened,
// created and changed nothing, and a client that closes it without a write
// has changed nothing either.
type undecided struct {
	requested string // the opened name, mount-relative; WriteHandle.rel is the file it stands for
	fl        OpenFlags
	follow    func(path string) // see Follow

	upload atomic.Pointer[WriteHandle] // what the first write began; set under mu

	mu     sync.Mutex
	sized  bool  // a truncation began the upload, and no write has come
	err    error // why the first write began nothing, or may not go on: the answer to all that follows
	closed bool
}

// leavesOpen reports whether an OPEN of an existing file with the flags fl
// leaves open what the client is about to do. Under overwrite it does not: the
// file is written in place, at any offset.
func (v *view) leavesOpen(fl OpenFlags) bool {
	return fl.Creat && !fl.Trunc && !fl.Append && !fl.Excl && (!v.replaces() || v.opts().AtomicUploads)
}

// regular returns the regular file at rel, or nil.
func (v *view) regular(rel string) fs.FileInfo {
	if fi, err := v.root.Stat(rel); err == nil && fi.Mode().IsRegular() {
		return fi
	}
	return nil
}

// openUndecided returns the handle of an upload to rel whose first write
// decides what it opens. file is rel or, through a stat redirect, the copy
// whose size the client was told. What no first write could make right is
// refused now.
func (s *Session) openUndecided(v *view, rel, file string, fl OpenFlags) (*WriteHandle, error) {
	cur := v.regular(rel)
	if cur != nil {
		if err := v.mayReplace(rel); err != nil && !s.mayResume(v, file) {
			return nil, err
		}
	}
	h := &WriteHandle{s: s, v: v, rel: file, conflict: ConflictNone, inPlace: true}
	h.und = &undecided{requested: rel, fl: fl}
	h.virtual = s.virtual(v, file)
	h.key = h.virtual
	s.addWriter(h)
	s.answered(v, rel, file, cur)
	return h, nil
}

// Follow calls f with the client path of the upload's file once the first
// write has decided it, if that is still open: FSTAT and FSETSTAT on the
// handle have to reach that file. It is called before any other method.
func (h *WriteHandle) Follow(f func(path string)) {
	if h.und != nil {
		h.und.follow = f
	}
}

// now returns the upload that the first write to h began, or h itself.
func (h *WriteHandle) now() *WriteHandle {
	if h.und != nil {
		if u := h.und.upload.Load(); u != nil {
			return u
		}
	}
	return h
}

// settled returns the upload that the client's requests on h are about, or
// why it was refused; nil when it has not begun.
func (h *WriteHandle) settled() (*WriteHandle, error) {
	d := h.und
	if d == nil {
		return h, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, repeated{d.err}
	}
	return d.upload.Load(), nil
}

// Idle reports whether the client has sent nothing, and nothing was refused:
// then nothing has been opened or changed.
func (h *WriteHandle) Idle() bool {
	u, err := h.settled()
	return u == nil && err == nil
}

// begin returns the upload that a write at off belongs to, which the first
// one begins. Requests of a session come in the client's order (the gate of
// sftpd), so the first one has the offset where the client starts.
func (h *WriteHandle) begin(off int64) (*WriteHandle, error) {
	d := h.und
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.upload.Load()
	switch {
	case d.err != nil:
		return nil, repeated{d.err}
	case u != nil && d.sized && off != 0:
		// The client goes on as if the file still had its bytes.
		d.err = ErrPastEnd
		if u.reserved {
			_ = u.truncate(0) // nothing in it is the client's: Close removes it
		}
		return nil, d.err
	case u != nil:
		d.sized = false
		return u, nil
	}
	return h.decide(off)
}

// decide begins the upload of a client that starts at off; h.und.mu is held.
func (h *WriteHandle) decide(off int64) (*WriteHandle, error) {
	s, v, d := h.s, h.v, h.und
	if d.closed {
		return nil, os.ErrClosed
	}
	d.err = errWriteFailed // unless what follows does not panic
	var u *WriteHandle
	var err error
	if off == 0 {
		s.clearRedirect(v, d.requested)
		s.sizes.forget(v, d.requested, h.rel)
		u, err = s.openWrite(v, d.requested, d.fl)
	} else {
		u, err = s.openWrite(v, h.rel, OpenFlags{Write: true, Append: true})
		if err == nil && off != u.minOffset {
			u.giveBack()
			if err = ErrPastEnd; off < u.minOffset {
				err = ErrImmutable
			}
		}
	}
	if err == nil {
		// Programs that open a file this way do not clean up on another
		// connection. What comes there is a user who removes the older file
		// to make room.
		u.alone = true
		u, err = s.start(v, d.requested, u)
	}
	d.err = err
	if err != nil {
		if off == 0 {
			// Its OPEN was not refused, so the client may clean up.
			s.note(v, d.requested, sending{failed: true, alone: true})
		}
		return nil, err
	}
	s.removeWriter(h) // u is one
	d.upload.Store(u)
	if d.follow != nil {
		d.follow(u.virtual)
	}
	return u, nil
}

// resizing returns the upload that a truncation to size belongs to. One that
// comes before any write begins an upload from the beginning of the file, as
// OpenSSH scp of an empty file, unless it leaves a file with data as it is:
// then the upload is nil.
func (h *WriteHandle) resizing(size int64) (*WriteHandle, error) {
	d := h.und
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, repeated{d.err}
	}
	if u := d.upload.Load(); u != nil {
		return u, nil
	}
	if fi, err := h.v.root.Stat(h.rel); size > 0 && err == nil && fi.Size() == size {
		return nil, nil // nothing to truncate, and nothing decided
	}
	u, err := h.decide(0)
	d.sized = err == nil
	return u, err
}

// closeUndecided is Close of an upload whose first write decides, or decided,
// what it opened.
func (h *WriteHandle) closeUndecided(aborted bool) error {
	d := h.und
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	defer h.s.removeWriter(h)
	if u := d.upload.Load(); u != nil {
		if fi, err := u.f.Stat(); d.sized && d.err == nil && err == nil && fi.Size() > 0 {
			// The client has set the size of the file, and sent nothing.
			d.err = ErrImmutable
			if u.reserved {
				_ = u.truncate(0) // Close removes it
			}
		}
		return cmp.Or(d.err, u.Close(aborted || d.err != nil))
	}
	switch {
	case d.err != nil:
		return repeated{d.err}
	case aborted:
		return nil
	}
	if d.err = h.nothingLeft(); d.err == nil && h.rel != d.requested {
		h.s.goesOn(h.v, d.requested, h.rel)
	}
	return d.err
}

// nothingLeft is nothingSent for a client that has sent nothing at all.
func (h *WriteHandle) nothingLeft() error {
	fi, _ := h.v.root.Stat(h.rel)
	var size int64
	if fi != nil { // it is not gone
		size = fi.Size()
	}
	if told, ok := h.s.sizes.of(h.v, h.und.requested, h.rel); ok && told > size {
		h.s.sizes.shorter(h.v, h.rel, told)
		return ErrPastEnd
	}
	if fi == nil {
		return nil // as when it goes after the CLOSE
	}
	return h.s.missing(h.v, h.rel, fi)
}

// repeated is the answer that an upload was refused with, given once more.
type repeated struct{ error }

func (r repeated) Unwrap() error { return r.error }

// Repeated reports whether err answers a request on an upload that was refused
// with it before.
func Repeated(err error) bool {
	var r repeated
	return errors.As(err, &r)
}
