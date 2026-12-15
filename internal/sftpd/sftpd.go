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
	"sync/atomic"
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
	maxHandles int32
	open       atomic.Int32
	hooks      *hooks.Dispatcher
	connID     string
}

// New returns a handler for the session; m may be nil. maxHandles <= 0
// means DefaultMaxHandles.
func New(s *vfs.Session, al *audit.Logger, log *slog.Logger, m *obs.Metrics, maxHandles int) *Handler {
	setExtensions()
	if maxHandles <= 0 {
		maxHandles = DefaultMaxHandles
	}
	return &Handler{s: s, audit: al, log: log, metrics: m, maxHandles: int32(min(maxHandles, 1<<20))}
}

// Handlers returns the pkg/sftp handler set.
func (h *Handler) Handlers() sftp.Handlers {
	return sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h}
}

func (h *Handler) acquire() bool {
	if h.open.Add(1) > h.maxHandles {
		h.open.Add(-1)
		return false
	}
	return true
}

func (h *Handler) release() { h.open.Add(-1) }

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
	if errors.Is(err, vfs.ErrConflict) {
		h.metrics.Conflict(op, "rejected")
	}
	return st
}

// refuse maps err for the client, logs the original and audits a denial;
// the operation goes on (a refused write of an upload).
func (h *Handler) refuse(op, path string, err error) (string, error) {
	result, st := toStatus(err)
	h.log.Debug("sftp request failed", "op", op, "path", path, "err", err)
	if result == "denied" {
		h.event("fs.denied", path, slog.String("op", op), slog.String("path", path), slog.String("reason", st.Error()), slog.String("result", "denied"))
	}
	return result, st
}

// Fileread implements sftp.FileReader.
func (h *Handler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	if !h.acquire() {
		return nil, h.fail("fs.download", r.Filepath, errTooManyHandles)
	}
	f, err := h.s.OpenRead(r.Filepath)
	if err != nil {
		h.release()
		return nil, h.fail("fs.download", r.Filepath, err)
	}
	return &reader{h: h, f: f, path: r.Filepath, start: time.Now()}, nil
}

// Filewrite implements sftp.FileWriter.
func (h *Handler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if !h.audit.Healthy() {
		return nil, h.fail("fs.upload", r.Filepath, errAuditUnavailable)
	}
	if !h.acquire() {
		return nil, h.fail("fs.upload", r.Filepath, errTooManyHandles)
	}
	pf := r.Pflags()
	fl := vfs.OpenFlags{Read: pf.Read, Write: pf.Write, Append: pf.Append, Creat: pf.Creat, Trunc: pf.Trunc, Excl: pf.Excl}
	wh, err := h.s.OpenWrite(r.Filepath, fl)
	if err != nil {
		h.release()
		return nil, h.fail("fs.upload", r.Filepath, err)
	}
	w := &writer{h: h, wh: wh, requested: r.Filepath, flags: flagString(fl), start: time.Now()}
	// FSTAT/FSETSTAT on this handle are resolved through r.Filepath: point it
	// at the file actually written, so "put -p" updates the copy and never
	// the original.
	r.Filepath = wh.Path()
	return w, nil
}

// Filecmd implements sftp.FileCmder.
func (h *Handler) Filecmd(r *sftp.Request) error {
	op := "fs." + strings.ToLower(r.Method)
	if r.Method == "Symlink" || r.Method == "Link" {
		return h.fail(op, r.Filepath, vfs.ErrUnsupported)
	}
	if !h.audit.Healthy() {
		return h.fail(op, r.Filepath, errAuditUnavailable)
	}
	var err error
	attrs := []slog.Attr{slog.String("path", r.Filepath)}
	f := fileEvent{path: r.Filepath}
	switch r.Method {
	case "Setstat":
		var w vfs.Where
		w, err = h.setstat(r)
		// Hooks hear only of times set on the named file itself.
		f.where, f.skip = func() vfs.Where { return w }, w.HostPath == ""
	case "Rename":
		var m vfs.Moved
		m, err = h.s.Move(r.Filepath, r.Target, false)
		attrs = append(attrs, slog.String("target_path", r.Target), slog.String("final_path", m.Final))
		if m.Uploaded {
			attrs = append(attrs, slog.Bool("uploaded", true))
		}
		f.final, f.target, f.uploaded = m.Final, r.Target, m.Uploaded
		f.where = func() vfs.Where { return m.Where }
	case "Mkdir":
		err = h.s.Mkdir(r.Filepath)
	case "Rmdir":
		err = h.s.Rmdir(r.Filepath)
		f.gone = true
	case "Remove":
		err = h.s.Remove(r.Filepath)
		f.gone = true
	default:
		err = errUnsupportedMethod
	}
	if err != nil {
		return h.fail(op, r.Filepath, err)
	}
	attrs = h.event(op, r.Filepath, append(attrs, slog.String("result", "ok"))...)
	h.metrics.Operation(op, "ok")
	h.notify(op, f, attrs)
	return nil
}

// PosixRename implements sftp.PosixRenameFileCmder.
func (h *Handler) PosixRename(r *sftp.Request) error {
	if !h.audit.Healthy() {
		return h.fail("fs.rename", r.Filepath, errAuditUnavailable)
	}
	m, err := h.s.Move(r.Filepath, r.Target, true)
	if err != nil {
		return h.fail("fs.rename", r.Filepath, err)
	}
	attrs := []slog.Attr{
		slog.String("path", r.Filepath), slog.String("target_path", r.Target),
		slog.String("final_path", m.Final), slog.String("conflict", m.Conflict),
	}
	if m.Version != "" {
		attrs = append(attrs, slog.String("version_path", m.Version))
	}
	if m.Uploaded {
		attrs = append(attrs, slog.Bool("uploaded", true))
	}
	attrs = h.event("fs.rename", r.Filepath, append(attrs, slog.String("result", "ok"))...)
	h.metrics.Operation("fs.rename", "ok")
	h.metrics.Conflict("fs.rename", m.Conflict)
	h.notify("fs.rename", fileEvent{
		path: r.Filepath, final: m.Final, target: r.Target, uploaded: m.Uploaded,
		where: func() vfs.Where { return m.Where },
	}, attrs)
	return nil
}

func (h *Handler) setstat(r *sftp.Request) (vfs.Where, error) {
	af := r.AttrFlags()
	if !af.Size && !af.Acmodtime {
		return vfs.Where{}, nil // permissions and ownership are not settable; ignore quietly
	}
	fa := r.Attributes()
	if fa == nil {
		return vfs.Where{}, errBadAttributes
	}
	var a vfs.Attrs
	if af.Size {
		if fa.Size > 1<<62 {
			return vfs.Where{}, errBadAttributes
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
		if !h.acquire() {
			return nil, h.fail("fs.list", r.Filepath, errTooManyHandles)
		}
		l, err := h.s.ReadDir(r.Filepath)
		if err != nil {
			h.release()
			return nil, h.fail("fs.list", r.Filepath, err)
		}
		h.event("fs.list", r.Filepath, slog.String("path", r.Filepath), slog.String("result", "ok"))
		h.metrics.Operation("fs.list", "ok")
		return &lister{Lister: l, h: h, path: r.Filepath}, nil
	case "Stat":
		return h.stat(r.Filepath, h.s.Stat)
	default: // Readlink: links are never exposed
		return nil, h.fail("fs.readlink", r.Filepath, vfs.ErrUnsupported)
	}
}

// Lstat implements sftp.LstatFileLister.
func (h *Handler) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	return h.stat(r.Filepath, h.s.Lstat)
}

// RealPath implements sftp.RealPathFileLister: only virtual paths are returned.
func (h *Handler) RealPath(p string) (string, error) {
	return h.s.RealPath(p), nil
}

// LookupUserName implements sftp.NameLookupFileLister for long listings.
func (h *Handler) LookupUserName(uid string) string { return h.lookupName(uid) }

// LookupGroupName implements sftp.NameLookupFileLister for long listings.
func (h *Handler) LookupGroupName(gid string) string { return h.lookupName(gid) }

func (h *Handler) lookupName(id string) string {
	if id == strconv.Itoa(virtualID) {
		return h.s.User()
	}
	return id
}

// StatVFS implements sftp.StatVFSFileCmder (statvfs@openssh.com, "df").
func (h *Handler) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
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

func (h *Handler) stat(p string, fn func(string) (os.FileInfo, error)) (sftp.ListerAt, error) {
	fi, err := fn(p)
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

func (l *lister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	l.mu.Lock()
	n, err := l.Lister.ListAt(ls, offset)
	l.mu.Unlock()
	for i := range ls[:n] {
		ls[i] = ownedInfo{ls[i]}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		_, st := toStatus(err)
		return n, st
	}
	return n, err
}

func (l *lister) Close() error {
	var err error
	l.once.Do(func() {
		l.mu.Lock()
		err = l.h.closeError("fs.list", l.path, l.Lister.Close())
		l.mu.Unlock()
		l.h.release()
	})
	return err
}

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
