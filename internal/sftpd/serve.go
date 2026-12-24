// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"io"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/pkg/sftp"
)

// A panic ends the session it happens in, and nothing else (ADR 0016). Go
// lets a panic be recovered only in the goroutine it happens in, else it
// ends the process with every other session, and pkg/sftp calls a session's
// methods in goroutines of its own. So each of them recovers from a panic
// itself: a request begins with
//
//	if !h.begin() {
//		return errInternal
//	}
//	defer h.end("fs.mkdir", path, &err, nil)

// errInternal answers a request that panicked, and those after it.
var errInternal error = status{sftp.ErrSSHFxFailure, "internal server error; the session ends"}

// answerWait bounds how long a session that a panic ends waits until the
// requests that came before are answered.
const answerWait = time.Second

// openFile is a file or directory that the session has open.
type openFile interface {
	// TransferError says that the session ends before the client closed it.
	TransferError(error)
	io.Closer
}

// Serve serves the session over rwc until the client ends it, or something
// in it panics. Then it calls hangUp, once, to end the session for the
// client; reads from rwc have to end after that. When Serve returns, no
// request runs any more, and what the session had open is closed. All requests
// are answered then, unless the client sent what is no SFTP or is gone, or a
// panic ended the session and the client did not read the answers in time.
func (h *Handler) Serve(rwc io.ReadWriteCloser, hangUp func()) error {
	h.gate, h.hangUp = h.Gate(rwc), hangUp
	err := h.serve()
	h.finish()
	h.aborting.Wait()
	h.closeAll()
	if h.broken() {
		return errInternal
	}
	return err
}

// serve runs pkg/sftp's request server, which reads the client's packets in
// this goroutine. If that panics, its others still end what they have begun.
func (h *Handler) serve() (err error) {
	defer h.guard("", "", &err)
	return sftp.NewRequestServer(h.gate, h.Handlers(), sftp.WithStartDirectory("/")).Serve()
}

// begin notes that an operation begins. It reports false, and the operation
// must not run, once one has panicked, since nobody knows what state that
// left the session in, or once the session has ended.
func (h *Handler) begin() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.over {
		return false
	}
	h.running.Add(1)
	return true
}

// end, deferred, ends the request op on path that began. If it panicked,
// *err becomes errInternal and the session ends. change, unless nil, returns
// the audit fields of a request that changes files: it is audited then, as
// it may have made the change (see changed for one that has).
func (h *Handler) end(op, path string, err *error, change func() []slog.Attr) {
	defer h.running.Done()
	v := recover()
	if v == nil {
		return
	}
	*err = errInternal
	h.panicked(v, op, path)
	defer h.guard(op, path, err) // the audit log may be what panicked
	h.metrics.Operation(op, "error")
	if change != nil {
		h.event(op, path, append(change(), slog.String("result", "error"))...)
	}
}

// guard is end for what runs without begin.
func (h *Handler) guard(op, path string, err *error) {
	if v := recover(); v != nil {
		*err = errInternal
		h.panicked(v, op, path)
	}
}

// panicked reports a panic, and ends the session unless it is ending.
func (h *Handler) panicked(v any, op, path string) {
	var args []any
	if op != "" {
		args = []any{"op", op, "path", path}
	}
	h.metrics.Recovered(h.log, v, "internal error in an SFTP session, which ends now; the server goes on", args...)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.over && h.gate != nil {
		h.aborting.Go(h.abort)
	}
	h.over, h.internal = true, true
}

// abort ends the session for the client after a panic, once the requests
// before it are answered. What it has open is closed even if the client does
// not react, and the client told even if a disk does not answer.
func (h *Handler) abort() {
	defer h.guard("", "", new(error))
	h.gate.settle(answerWait)
	h.aborting.Go(h.closeAll)
	h.hangUp()
}

// broken reports whether something in the session has panicked.
func (h *Handler) broken() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.internal
}

// finish lets no more operations begin, and no panic after it call abort.
func (h *Handler) finish() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.over = true
}

// closeAll closes what the session has open, once its last operation has
// ended and no more can begin. After a session without a panic pkg/sftp has
// closed everything.
func (h *Handler) closeAll() {
	defer h.guard("", "", new(error))
	h.running.Wait()
	for _, f := range h.opened() {
		f.TransferError(io.ErrUnexpectedEOF)
		_ = f.Close()
	}
}

// acquire takes a handle for a file or directory that is to be opened; it
// reports false when the session has as many as it may.
func (h *Handler) acquire() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.handles >= h.maxHandles {
		return false
	}
	h.handles++
	return true
}

// keep notes what a handle was taken for.
func (h *Handler) keep(f openFile) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open[f] = struct{}{}
}

// release gives back the handle of f, or, with nil, one whose file could not
// be opened.
func (h *Handler) release(f openFile) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handles--
	delete(h.open, f)
}

func (h *Handler) opened() []openFile {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Collect(maps.Keys(h.open))
}
