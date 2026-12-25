// SPDX-License-Identifier: Apache-2.0

// Package sftpd adapts github.com/pkg/sftp's request server to the VFS:
// it enforces the handle limit, maps errors to fixed client messages,
// writes audit events and counts operations.
package sftpd

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/hooks"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// DefaultMaxHandles bounds open files and directories per SFTP session.
const DefaultMaxHandles = 64

var extensionsOnce sync.Once

// setExtensions advertises only the extensions that are implemented (the
// pkg/sftp default also lists hardlink). SetSFTPExtensions writes a package
// global, so it runs exactly once, before any request server.
func setExtensions() {
	extensionsOnce.Do(func() {
		exts := []string{"posix-rename@openssh.com"}
		if vfs.StatFSSupported {
			exts = append(exts, "statvfs@openssh.com")
		}
		if err := sftp.SetSFTPExtensions(exts...); err != nil {
			panic(err)
		}
	})
}

// virtualID is the uid and gid of every file as clients see it: host
// accounts are never shown. Long listings show the user's own name.
const virtualID = 1000

// ownedInfo hides the host owner of a file.
type ownedInfo struct{ os.FileInfo }

func (ownedInfo) Uid() uint32 { return virtualID } //nolint:revive // name required by sftp.FileInfoUidGid
func (ownedInfo) Gid() uint32 { return virtualID }
func (ownedInfo) Sys() any    { return nil }

// Handler serves one SFTP session.
type Handler struct {
	s          *vfs.Session
	audit      *audit.Logger
	log        *slog.Logger
	metrics    *obs.Metrics
	maxHandles int
	hooks      *hooks.Dispatcher
	connID     string

	// See serve.go.
	gate     *Gate          // of Serve; nil before it
	hangUp   func()         // of Serve
	aborting sync.WaitGroup // abort, after a panic
	running  sync.WaitGroup // the operations in progress
	mu       sync.Mutex
	over     bool                  // no operation begins any more
	internal bool                  // because of a panic
	handles  int                   // files and directories open or being opened
	open     map[openFile]struct{} // those open
}

// New returns a handler for the session; m may be nil. maxHandles <= 0
// means DefaultMaxHandles.
func New(s *vfs.Session, al *audit.Logger, log *slog.Logger, m *obs.Metrics, maxHandles int) *Handler {
	setExtensions()
	if maxHandles <= 0 {
		maxHandles = DefaultMaxHandles
	}
	return &Handler{s: s, audit: al, log: log, metrics: m, maxHandles: maxHandles, open: map[openFile]struct{}{}}
}

// Handlers returns the pkg/sftp handler set.
func (h *Handler) Handlers() sftp.Handlers {
	return sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h}
}

func durationAttr(d time.Duration) slog.Attr { return slog.Int64("duration_ms", d.Milliseconds()) }

// closeError maps the error of closing a download or a listing for the
// client: the error of an os.Root file names its host path, and pkg/sftp
// sends the text of an error it does not know as it is.
func (h *Handler) closeError(op, path string, err error) error {
	if err == nil {
		return nil
	}
	h.log.Debug("closing failed", "op", op, "path", path, "err", err)
	_, st := toStatus(err)
	return st
}

// fail ends a failed operation: it maps err for the client, logs the
// original, audits a denial and counts the operation.
func (h *Handler) fail(op, path string, err error) error {
	result, st := h.refuse(op, path, err)
	h.metrics.Operation(op, result)
	if errors.Is(err, vfs.ErrConflict) && op != "fs.setstat" { // that is an upload's, which counts it when it ends
		h.metrics.Conflict(op, "rejected")
	}
	return st
}

// refuse maps err for the client, logs the original and audits a denial, but
// not each time that an upload which was refused gets the same answer; the
// operation goes on (a refused write of an upload).
func (h *Handler) refuse(op, path string, err error) (string, error) {
	result, st := toStatus(err)
	h.log.Debug("sftp request failed", "op", op, "path", path, "err", err)
	if result == "denied" && !vfs.Repeated(err) {
		h.event("fs.denied", path, slog.String("op", op), slog.String("path", path), slog.String("reason", st.Error()), slog.String("result", "denied"))
	}
	return result, st
}

// Fileread implements sftp.FileReader.
func (h *Handler) Fileread(r *sftp.Request) (_ io.ReaderAt, err error) {
	if !h.begin() {
		return nil, errInternal
	}
	defer h.end("fs.download", r.Filepath, &err, nil)
	if !h.acquire() {
		return nil, h.fail("fs.download", r.Filepath, errTooManyHandles)
	}
	f, err := h.s.OpenRead(r.Filepath)
	if err != nil {
		h.release(nil)
		return nil, h.fail("fs.download", r.Filepath, err)
	}
	rd := &reader{h: h, f: f, path: r.Filepath, start: time.Now()}
	h.keep(rd)
	return rd, nil
}

// Filewrite implements sftp.FileWriter.
func (h *Handler) Filewrite(r *sftp.Request) (_ io.WriterAt, err error) {
	if !h.begin() {
		return nil, errInternal
	}
	var fl vfs.OpenFlags
	start, requested := time.Now(), r.Filepath
	defer h.end("fs.upload", requested, &err, func() []slog.Attr {
		// It may have created the file, or emptied it.
		return append(uploadAttrs(requested, requested, vfs.ConflictNone, flagString(fl), 0), durationAttr(time.Since(start)))
	})
	if !h.audit.Healthy() {
		return nil, h.fail("fs.upload", r.Filepath, errAuditUnavailable)
	}
	if !h.acquire() {
		return nil, h.fail("fs.upload", r.Filepath, errTooManyHandles)
	}
	pf := r.Pflags()
	fl = vfs.OpenFlags{Read: pf.Read, Write: pf.Write, Append: pf.Append, Creat: pf.Creat, Trunc: pf.Trunc, Excl: pf.Excl}
	wh, err := h.s.OpenWrite(r.Filepath, fl)
	if err != nil {
		h.release(nil)
		return nil, h.fail("fs.upload", r.Filepath, err)
	}
	w := &writer{h: h, wh: wh, turns: h.gate.writes(), requested: requested, flags: flagString(fl), start: time.Now()}
	h.keep(w)
	// FSTAT/FSETSTAT on this handle are resolved through r.Filepath: point it
	// at the file actually written, so "put -p" updates the copy and never
	// the original. The gate keeps the write that decides it apart from them,
	// and a truncation that does runs in one goroutine with them.
	r.Filepath = wh.Path()
	wh.Follow(func(path string) { r.Filepath = path })
	return w, nil
}

// Filecmd implements sftp.FileCmder.
func (h *Handler) Filecmd(r *sftp.Request) (err error) {
	op := "fs." + strings.ToLower(r.Method)
	if r.Method == "Symlink" || r.Method == "Link" {
		return h.unsupported(op, r.Filepath)
	}
	if !h.begin() {
		return errInternal
	}
	defer h.end(op, r.Filepath, &err, func() []slog.Attr {
		if r.Method == "Rename" {
			return renameAttrs(r, vfs.Moved{Final: r.Target})
		}
		return []slog.Attr{slog.String("path", r.Filepath)}
	})
	if !h.audit.Healthy() {
		return h.fail(op, r.Filepath, errAuditUnavailable)
	}
	attrs := []slog.Attr{slog.String("path", r.Filepath)}
	f := fileEvent{path: r.Filepath}
	switch r.Method {
	case "Setstat":
		var c vfs.Changed
		c, err = h.setstat(r)
		// Hooks hear only of times set on the named file itself.
		f.where, f.skip = func() vfs.Where { return c.Where }, c.Where.HostPath == ""
		attrs = append(attrs, actualPath(c.Actual)...)
	case "Rename":
		var m vfs.Moved
		m, err = h.s.Move(r.Filepath, r.Target, false)
		attrs = renameAttrs(r, m)
		if m.Uploaded {
			attrs = append(attrs, slog.Bool("uploaded", true))
		}
		f.final, f.target, f.actual, f.uploaded = m.Final, r.Target, m.Actual, m.Uploaded
		f.where = func() vfs.Where { return m.Where }
	case "Mkdir":
		err = h.s.Mkdir(r.Filepath)
	case "Rmdir":
		err = h.s.Rmdir(r.Filepath)
		f.gone = true
	case "Remove":
		f.actual, err = h.s.RemoveAt(r.Filepath)
		f.gone = true
		attrs = append(attrs, actualPath(f.actual)...)
	default:
		err = errUnsupportedMethod
	}
	if err != nil {
		return h.fail(op, r.Filepath, err)
	}
	h.changed(op, f, "", attrs)
	return nil
}

// changed audits, counts and reports a change that was made. After its event
// a panic only ends the session: the change was made all the same.
func (h *Handler) changed(op string, f fileEvent, conflict string, attrs []slog.Attr) {
	attrs = h.event(op, f.path, append(attrs, slog.String("result", "ok"))...)
	defer h.guard(op, f.path, new(error))
	h.metrics.Operation(op, "ok")
	if conflict != "" {
		h.metrics.Conflict(op, conflict)
	}
	h.notify(op, f, attrs)
}

// PosixRename implements sftp.PosixRenameFileCmder.
func (h *Handler) PosixRename(r *sftp.Request) (err error) {
	if !h.begin() {
		return errInternal
	}
	defer h.end("fs.rename", r.Filepath, &err, func() []slog.Attr { return renameAttrs(r, vfs.Moved{Final: r.Target}) })
	if !h.audit.Healthy() {
		return h.fail("fs.rename", r.Filepath, errAuditUnavailable)
	}
	m, err := h.s.Move(r.Filepath, r.Target, true)
	if err != nil {
		return h.fail("fs.rename", r.Filepath, err)
	}
	attrs := append(renameAttrs(r, m), slog.String("conflict", m.Conflict))
	if m.Version != "" {
		attrs = append(attrs, slog.String("version_path", m.Version))
	}
	if m.Uploaded {
		attrs = append(attrs, slog.Bool("uploaded", true))
	}
	h.changed("fs.rename", fileEvent{
		path: r.Filepath, final: m.Final, target: r.Target, actual: m.Actual, uploaded: m.Uploaded,
		where: func() vfs.Where { return m.Where },
	}, m.Conflict, attrs)
	return nil
}

// renameAttrs are the audit fields of the rename m.
func renameAttrs(r *sftp.Request, m vfs.Moved) []slog.Attr {
	return append([]slog.Attr{
		slog.String("path", r.Filepath),
		slog.String("target_path", r.Target),
		slog.String("final_path", m.Final),
	}, actualPath(m.Actual)...)
}

// actualPath is the audit field of a change to the file at actual that a client
// asked for by the name it had uploaded that file to.
func actualPath(actual string) []slog.Attr {
	if actual == "" {
		return nil
	}
	return []slog.Attr{slog.String("actual_path", actual)}
}

func (h *Handler) setstat(r *sftp.Request) (vfs.Changed, error) {
	af := r.AttrFlags()
	if !af.Size && !af.Acmodtime {
		return vfs.Changed{}, nil // permissions and ownership are not settable; ignore quietly
	}
	fa := r.Attributes()
	if fa == nil {
		return vfs.Changed{}, errBadAttributes
	}
	var a vfs.Attrs
	if af.Size {
		if fa.Size > 1<<62 {
			return vfs.Changed{}, errBadAttributes
		}
		a.Size, a.HasSize = int64(fa.Size), true
	}
	if af.Acmodtime {
		a.Atime, a.Mtime, a.HasTimes = time.Unix(int64(fa.Atime), 0), time.Unix(int64(fa.Mtime), 0), true
	}
	return h.s.SetstatAt(r.Filepath, a)
}

// Filelist implements sftp.FileLister.
func (h *Handler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	switch r.Method {
	case "List":
		return h.list(r.Filepath)
	case "Stat":
		return h.stat(r.Filepath, (*vfs.Session).Stat)
	default: // Readlink: links are never exposed
		return nil, h.unsupported("fs.readlink", r.Filepath)
	}
}

// unsupported refuses a request about links.
func (h *Handler) unsupported(op, path string) (err error) {
	if !h.begin() {
		return errInternal
	}
	defer h.end(op, path, &err, nil)
	return h.fail(op, path, vfs.ErrUnsupported)
}

// Lstat implements sftp.LstatFileLister.
func (h *Handler) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	return h.stat(r.Filepath, (*vfs.Session).Lstat)
}

// RealPath implements sftp.RealPathFileLister: only virtual paths are returned.
func (h *Handler) RealPath(p string) (_ string, err error) {
	defer h.guard("fs.realpath", p, &err)
	return h.s.RealPath(p), nil
}

// LookupUserName implements sftp.NameLookupFileLister for long listings.
func (h *Handler) LookupUserName(uid string) string { return h.lookupName(uid) }

// LookupGroupName implements sftp.NameLookupFileLister for long listings.
func (h *Handler) LookupGroupName(gid string) string { return h.lookupName(gid) }

func (h *Handler) lookupName(id string) string {
	defer h.guard("fs.list", "", new(error))
	if id == strconv.Itoa(virtualID) {
		return h.s.User()
	}
	return id
}

// StatVFS implements sftp.StatVFSFileCmder (statvfs@openssh.com, "df").
func (h *Handler) StatVFS(r *sftp.Request) (_ *sftp.StatVFS, err error) {
	if !h.begin() {
		return nil, errInternal
	}
	defer h.end("fs.statvfs", r.Filepath, &err, nil)
	st, err := h.s.StatFS(r.Filepath)
	if err != nil {
		return nil, h.fail("fs.statvfs", r.Filepath, err)
	}
	h.metrics.Operation("fs.statvfs", "ok")
	const stRdonly, stNosuid = 0x1, 0x2 // statvfs f_flag bits
	flag := uint64(stNosuid)
	if st.ReadOnly {
		flag |= stRdonly
	}
	return &sftp.StatVFS{
		Bsize:   st.BlockSize,
		Frsize:  st.FragmentSize,
		Blocks:  st.Blocks,
		Bfree:   st.BlocksFree,
		Bavail:  st.BlocksAvail,
		Files:   st.Files,
		Ffree:   st.FilesFree,
		Favail:  st.FilesAvail,
		Fsid:    st.ID,
		Flag:    flag,
		Namemax: st.NameMax,
	}, nil
}

func (h *Handler) list(p string) (_ sftp.ListerAt, err error) {
	if !h.begin() {
		return nil, errInternal
	}
	defer h.end("fs.list", p, &err, nil)
	if !h.acquire() {
		return nil, h.fail("fs.list", p, errTooManyHandles)
	}
	dir, err := h.s.ReadDir(p)
	if err != nil {
		h.release(nil)
		return nil, h.fail("fs.list", p, err)
	}
	l := &lister{Lister: dir, h: h, path: p}
	h.keep(l)
	h.event("fs.list", p, slog.String("path", p), slog.String("result", "ok"))
	h.metrics.Operation("fs.list", "ok")
	return l, nil
}

func (h *Handler) stat(p string, fn func(*vfs.Session, string) (os.FileInfo, error)) (_ sftp.ListerAt, err error) {
	if !h.begin() {
		return nil, errInternal
	}
	defer h.end("fs.stat", p, &err, nil)
	fi, err := fn(h.s, p)
	if err != nil {
		return nil, h.fail("fs.stat", p, err)
	}
	h.event("fs.stat", p, slog.String("path", p), slog.String("result", "ok"))
	h.metrics.Operation("fs.stat", "ok")
	return statLister{ownedInfo{fi}}, nil
}

type statLister []os.FileInfo

func (l statLister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	return copy(ls, l[offset:]), io.EOF
}

// lister is an open directory. pkg/sftp lists it for a READDIR, and in its
// parallel workers for a READ or WRITE that a client sends with the
// directory's handle: mu keeps the vfs lister to one call at a time.
type lister struct {
	vfs.Lister
	h    *Handler
	path string
	mu   sync.Mutex
	once sync.Once
}

func (l *lister) ListAt(ls []os.FileInfo, offset int64) (n int, err error) {
	if !l.h.begin() {
		return 0, errInternal
	}
	defer l.h.running.Done()
	defer l.h.guard("fs.list", l.path, &err)
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err = l.Lister.ListAt(ls, offset)
	for i := range ls[:n] {
		ls[i] = ownedInfo{ls[i]}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		_, st := toStatus(err)
		return n, st
	}
	return n, err
}

func (l *lister) Close() (err error) {
	defer l.h.guard("fs.list", l.path, &err)
	l.once.Do(func() {
		defer l.h.release(l)
		l.mu.Lock()
		defer l.mu.Unlock()
		err = l.h.closeError("fs.list", l.path, l.Lister.Close())
	})
	return err
}

// TransferError implements openFile.
func (*lister) TransferError(error) {}

func flagString(fl vfs.OpenFlags) string {
	var parts []string
	for _, f := range []struct {
		on   bool
		name string
	}{
		{fl.Read, "READ"},
		{fl.Write, "WRITE"},
		{fl.Append, "APPEND"},
		{fl.Creat, "CREAT"},
		{fl.Trunc, "TRUNC"},
		{fl.Excl, "EXCL"},
	} {
		if f.on {
			parts = append(parts, f.name)
		}
	}
	return strings.Join(parts, "+")
}
