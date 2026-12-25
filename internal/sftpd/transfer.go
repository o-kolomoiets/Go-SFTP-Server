// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// reader is an open download. pkg/sftp calls TransferError before Close
// when the session ends with the handle still open.
type reader struct {
	h     *Handler
	f     *os.File
	path  string
	start time.Time
	n     atomic.Int64

	aborted atomic.Bool
	broken  atomic.Bool // a read panicked, or came after a panic
	once    sync.Once
}

func (r *reader) ReadAt(p []byte, off int64) (n int, err error) {
	if !r.h.begin() {
		r.broken.Store(true)
		return 0, errInternal
	}
	defer r.h.running.Done()
	defer func() {
		if v := recover(); v != nil {
			n, err = 0, errInternal
			r.h.panicked(v, "fs.download", r.path)
			r.broken.Store(true)
		}
	}()
	n, err = r.f.ReadAt(p, off)
	r.n.Add(int64(n))
	r.h.metrics.Transferred(false, n)
	if err != nil && !errors.Is(err, io.EOF) {
		r.h.log.Debug("read failed", "path", r.path, "err", err)
		_, st := toStatus(err)
		return n, st
	}
	return n, err
}

func (r *reader) TransferError(error) { r.aborted.Store(true) }

func (r *reader) Close() (err error) {
	defer r.h.guard("fs.download", r.path, &err)
	r.once.Do(func() {
		defer r.h.release(r)
		result := "error" // unless what follows does not panic
		var fi os.FileInfo
		defer func() { r.closed(result, fi) }()
		fi, _ = r.f.Stat() // the file read, for hooks
		err = r.h.closeError("fs.download", r.path, r.f.Close())
		switch {
		case r.broken.Load(): // the session ends because of it
			err = errInternal
		case r.aborted.Load():
			result = "aborted"
		default:
			result = "ok"
		}
	})
	return err
}

// closed audits, counts and reports the download that has ended.
func (r *reader) closed(result string, fi os.FileInfo) {
	d := time.Since(r.start)
	attrs := r.h.event("fs.download", r.path,
		slog.String("path", r.path),
		slog.Int64("bytes", r.n.Load()),
		durationAttr(d),
		slog.String("result", result))
	defer r.h.guard("fs.download", r.path, new(error)) // it ended as the event says
	r.h.metrics.Operation("fs.download", result)
	r.h.metrics.TransferClosed(false, d)
	if result == "ok" {
		r.h.notify("fs.download", fileEvent{path: r.path, where: func() vfs.Where {
			w := r.h.s.Locate(r.path)
			w.Info = fi
			return w
		}}, attrs)
	}
}

// writer is an open upload.
type writer struct {
	h         *Handler
	wh        *vfs.WriteHandle
	turns     *turns // of its writes; see WriteAt
	requested string
	flags     string
	start     time.Time

	aborted atomic.Bool
	broken  atomic.Bool // a write panicked, or came after a panic: see lose
	denied  atomic.Bool // a write was refused (append-only guard, max_file_size, the conflict policy, …)
	once    sync.Once
}

// WriteAt carries out a write when its turn has come.
func (w *writer) WriteAt(p []byte, off int64) (n int, err error) {
	defer func() {
		if v := recover(); v != nil { // from the turns
			n, err = 0, errInternal
			w.h.panicked(v, "fs.upload", w.requested)
			w.turns.stop()
			w.lose(off)
		}
	}()
	defer w.turns.over(w.turns.wait(off))
	return w.write(p, off)
}

func (w *writer) write(p []byte, off int64) (n int, err error) {
	if !w.h.begin() {
		w.lose(off)
		return 0, errInternal
	}
	defer w.h.running.Done()
	defer func() {
		if v := recover(); v != nil {
			n, err = 0, errInternal
			w.h.panicked(v, "fs.upload", w.requested)
			w.broken.Store(true) // w.wh knows whether the bytes are missing
		}
	}()
	n, err = w.wh.WriteAt(p, off)
	w.h.metrics.Transferred(true, n)
	if err != nil {
		result, st := toStatus(err)
		if result == "denied" && !w.denied.Swap(true) {
			_, st = w.h.refuse("fs.upload", w.wh.Path(), err) // one fs.denied per upload
			return n, st
		}
		w.h.log.Debug("write failed", "path", w.wh.Path(), "err", err)
		return n, st
	}
	return n, nil
}

// lose notes that a write at off came after a panic and was not carried out.
func (w *writer) lose(off int64) {
	defer w.h.guard("fs.upload", w.requested, new(error))
	w.broken.Store(true)
	w.wh.Lose(off)
}

func (w *writer) TransferError(error) { w.aborted.Store(true) }

func (w *writer) Close() (err error) {
	defer w.h.guard("fs.upload", w.requested, &err)
	w.once.Do(func() {
		defer w.h.release(w)
		result := "error" // unless what follows does not panic
		defer func() { w.closed(result, err) }()
		aborted, broken := w.aborted.Load(), w.broken.Load()
		err = w.wh.Close(aborted || broken)
		switch {
		case broken: // the session ends because of it
			err = errInternal
		case aborted:
			result = "aborted"
		case w.denied.Load(), w.wh.Refused():
			result = "denied"
		case w.wh.Failed(): // a write failed in the file system: the file is incomplete
		case err != nil:
			// An atomic upload is published on close, by the conflict policy;
			// one that sent nothing may go on with a file that is not whole.
			if r, _ := w.h.refuse("fs.upload", w.wh.Path(), err); r == "denied" {
				result = "denied"
			}
		default:
			result = "ok"
		}
	})
	if err != nil && !errors.Is(err, errInternal) {
		_, err = toStatus(err)
	}
	return err
}

// closed audits, counts and reports the upload that has ended with err. One of
// an existing file that the client has sent nothing for was none: the file is
// as it was.
func (w *writer) closed(result string, err error) {
	if w.wh.Idle() {
		return
	}
	d := time.Since(w.start)
	attrs := uploadAttrs(w.requested, w.wh.Path(), w.wh.Conflict(), w.flags, w.wh.Written())
	if off, ok := w.wh.StartOffset(); ok {
		attrs = append(attrs, slog.Int64("start_offset", off))
	}
	if v := w.wh.Version(); v != "" {
		attrs = append(attrs, slog.String("version_path", v))
	}
	attrs = append(attrs, durationAttr(d), slog.String("result", result))
	attrs = w.h.event("fs.upload", w.requested, attrs...)
	defer w.h.guard("fs.upload", w.requested, new(error)) // it ended as the event says
	w.h.metrics.Operation("fs.upload", result)
	w.h.metrics.TransferClosed(true, d)
	w.h.metrics.Conflict("fs.upload", w.wh.Conflict())
	if errors.Is(err, vfs.ErrConflict) { // an atomic upload under on_conflict = "reject"
		w.h.metrics.Conflict("fs.upload", "rejected")
	}
	if result == "ok" && w.wh.Fresh() { // not a change-less in-place upload or a resume of another user's file
		w.h.notify("fs.upload", fileEvent{path: w.requested, final: w.wh.Path(), where: w.wh.Located}, attrs)
	}
}

// uploadAttrs are the audit fields that every upload has; its duration and
// its result follow.
func uploadAttrs(requested, final, conflict, flags string, bytes int64) []slog.Attr {
	return []slog.Attr{
		slog.String("path", requested),
		slog.String("final_path", final),
		slog.String("conflict", conflict),
		slog.String("open_flags", flags),
		slog.Int64("bytes", bytes),
	}
}
