// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"time"
)

// dirInfo is a synthetic directory: the virtual root or a mount root.
type dirInfo struct {
	name    string
	perm    fs.FileMode
	modTime time.Time
}

func (d dirInfo) Name() string       { return d.name }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return fs.ModeDir | d.perm }
func (d dirInfo) ModTime() time.Time { return d.modTime }
func (d dirInfo) IsDir() bool        { return true }
func (d dirInfo) Sys() any           { return nil }

// namedInfo is a file's info under another name.
type namedInfo struct {
	fs.FileInfo
	name string
}

func (n namedInfo) Name() string { return n.name }

func (t *Table) rootInfo() fs.FileInfo {
	return dirInfo{name: "/", perm: 0o555, modTime: t.started}
}

// mountInfo describes a mount root as the session sees it: writable if the
// user may change anything in it.
func (s *Session) mountInfo(v *view) (fs.FileInfo, error) {
	fi, err := v.root.Stat(".")
	if err != nil {
		return nil, osError(err)
	}
	name := v.name()
	if s.flatten {
		name = "/"
	}
	perm := fs.FileMode(0o555)
	if v.perm&permModify != 0 {
		perm = 0o755
	}
	return dirInfo{name: name, perm: perm, modTime: fi.ModTime()}, nil
}

// visible reports whether a directory entry type is shown to clients:
// FIFOs, sockets and devices are hidden and never opened.
func visible(mode fs.FileMode) bool {
	return mode.IsRegular() || mode.IsDir() || mode&fs.ModeSymlink != 0
}

// Lister pages through directory entries; it matches the shape of
// github.com/pkg/sftp's ListerAt.
type Lister interface {
	ListAt(ls []os.FileInfo, offset int64) (int, error)
	Close() error
}

// sliceLister serves a fixed list.
type sliceLister []fs.FileInfo

func (l sliceLister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(ls, l[offset:])
	if offset+int64(n) >= int64(len(l)) {
		return n, io.EOF
	}
	return n, nil
}

func (sliceLister) Close() error { return nil }

// dirLister reads a directory lazily, in batches. pkg/sftp asks for a
// listing's entries in order, one call at a time (READDIR goes to its one
// worker for everything but READ and WRITE), so the entries before the
// offset a call asks for were sent and are dropped: a listing of any size
// holds no more than a batch and a page of entries, where it held every
// entry until the client closed it (W3, docs/benchmarks.md).
type dirLister struct {
	f         *os.File
	hideLinks bool   // symlinks = "deny"
	hide      string // an entry not listed: the versions directory
	entries   []fs.FileInfo
	base      int64 // the offset of entries[0]
	done      bool
	err       error
}

const readDirBatch = 256

// errListingOrder answers a call for entries already dropped, which a
// client gets only by sending a READ with a directory's handle next to
// its READDIRs.
var errListingOrder = errors.New("the listing has moved past this offset")

func (l *dirLister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset < l.base {
		return 0, errListingOrder
	}
	l.drop(offset)
	for !l.done && l.base+int64(len(l.entries)) < offset+int64(len(ls)) {
		des, err := l.f.ReadDir(readDirBatch)
		for _, de := range des {
			if !visible(de.Type()) || (l.hideLinks && de.Type()&fs.ModeSymlink != 0) || isTempName(de.Name()) || de.Name() == l.hide {
				continue
			}
			fi, err := de.Info()
			if err != nil {
				continue // removed while listing
			}
			l.entries = append(l.entries, fi)
		}
		if err != nil {
			l.done = true
			if err != io.EOF {
				l.err = osError(err)
			}
		}
		l.drop(offset) // an offset past what was read before
	}
	if offset > l.base || len(l.entries) == 0 {
		if l.err != nil {
			return 0, l.err
		}
		return 0, io.EOF
	}
	n := copy(ls, l.entries)
	if l.done && l.err == nil && n >= len(l.entries) {
		return n, io.EOF
	}
	return n, nil
}

// drop removes the entries before offset.
func (l *dirLister) drop(offset int64) {
	k := int(min(offset-l.base, int64(len(l.entries))))
	if k <= 0 {
		return
	}
	n := copy(l.entries, l.entries[k:])
	clear(l.entries[n:])
	l.entries = l.entries[:n]
	l.base += int64(k)
}

func (l *dirLister) Close() error { return l.f.Close() }
