// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// MissingError is a start that was not made because folders are not where
// the configuration has them, or are closed to this user: gosftpd does not
// start without them.
type MissingError struct {
	Names  []string // of the folders
	Closed []string // those of Names that are there, but closed
}

func (e *MissingError) Error() string {
	return "folders that cannot be shared now: " + strings.Join(e.Names, ", ")
}

// statTimeout is how long a look waits for the folders: one on a network
// disk that does not answer would otherwise hold the window up.
const statTimeout = 3 * time.Second

// Found is what a look for the shared folders found.
type Found struct {
	// Missing are the names of the folders that gosftpd cannot share now:
	// not there, on a disk that does not answer, or closed.
	Missing []string
	// Closed are those of Missing that are there, but that this user has
	// no permission to open.
	Closed []string
	// Stale is set when gosftpd has to look too (Recheck), which it does
	// not by itself: it keeps a directory open, and shares it on, also
	// when it is moved or deleted.
	Stale bool
}

// Look looks for the folders. It may take statTimeout: not for the
// window's thread.
func (a *App) Look(folders []supervisor.Folder) Found {
	looks := make([]*look, len(folders))
	for i, f := range folders {
		if !f.Create { // else gosftpd makes it
			looks[i] = a.looks.at(f.Dir())
		}
	}
	var found Found
	timeout := time.NewTimer(statTimeout)
	defer timeout.Stop()
	late := false
	for i, f := range folders {
		if looks[i] == nil {
			continue
		}
		if !late {
			select {
			case <-looks[i].done:
			case <-timeout.C:
				late = true
			}
		}
		select {
		case <-looks[i].done:
			if !looks[i].there {
				found.Missing = append(found.Missing, f.Name)
			}
			if looks[i].closed {
				found.Closed = append(found.Closed, f.Name)
			}
			a.compare(&found, f, looks[i])
		default:
			found.Missing = append(found.Missing, f.Name)
		}
	}
	return found
}

// compare adds to found what l, a look for the folder f, says of what
// gosftpd shares as f, and keeps for Replaced that another directory is
// there now.
func (a *App) compare(found *Found, f supervisor.Folder, l *look) {
	if l.dir == nil && (l.there || l.closed) {
		return // there, but not to be looked at
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen == nil {
		a.seen = map[string]fs.FileInfo{}
	}
	before := a.seen[f.Dir()]
	a.seen[f.Dir()] = l.dir
	if a.srv != nil {
		shared, known := a.shared[f.Dir()]
		if !known { // a new folder, which gosftpd has just opened
			a.shared[f.Dir()] = l.dir
			return
		}
		before = shared
	}
	switch {
	case before == nil && l.dir == nil:
	case before == nil || l.dir == nil:
		found.Stale = found.Stale || a.srv != nil
	case !os.SameFile(before, l.dir):
		found.Stale = found.Stale || a.srv != nil
		if !slices.Contains(a.replaced, f.Name) {
			a.replaced = append(a.replaced, f.Name)
		}
	}
}

// Replaced returns the names of the folders where a look found another
// directory than the one before it did, or than gosftpd shares: for the
// window to say so, once.
func (a *App) Replaced() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := a.replaced
	a.replaced = nil
	return names
}

// forgetOthers forgets what was where no folder of folders is: one that is
// removed and added again later is a new one.
func (a *App) forgetOthers(folders []supervisor.Folder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	maps.DeleteFunc(a.seen, func(dir string, _ fs.FileInfo) bool {
		return !slices.ContainsFunc(folders, func(f supervisor.Folder) bool { return f.Dir() == dir })
	})
	a.replaced = slices.DeleteFunc(a.replaced, func(name string) bool {
		return !slices.ContainsFunc(folders, func(f supervisor.Folder) bool { return f.Name == name })
	})
}

// Place is a folder that somebody wants to share, as a look finds it.
type Place struct {
	Missing bool // there is no folder there, or its disk does not answer
	Closed  bool // this user has no permission to open it
	Locked  bool // this user has no permission to write to it
}

// At looks at the folder dir, which is not shared yet. As Look, it is not
// for the window's thread.
func (a *App) At(dir string) Place {
	l := a.looks.at(dir)
	select {
	case <-l.done:
		return Place{Missing: !l.there && !l.closed, Closed: l.closed, Locked: l.locked}
	case <-time.After(statTimeout):
		return Place{Missing: true}
	}
}

// opensLocked records that gosftpd opens the folders now, as it does when
// it starts or reads its configuration. What the last look saw may be a
// little old: then the next one finds another directory, and gosftpd is
// asked once more than it had to be. a.mu is held.
func (a *App) opensLocked() {
	a.shared = maps.Clone(a.seen)
	if a.shared == nil {
		a.shared = map[string]fs.FileInfo{}
	}
}

// looks are the looks for directories under way. A disk that does not
// answer holds up the one goroutine that asked it, not one more every
// time somebody asks.
type looks struct {
	stat func(string) (fs.FileInfo, error) // os.Stat; tests replace it
	mu   sync.Mutex
	open map[string]*look
}

type look struct {
	done   chan struct{} // closed once the rest is known
	there  bool          // gosftpd can open it, as far as a look tells
	dir    fs.FileInfo   // the directory that is there, nil for none or one not to be looked at
	closed bool          // it is there, but this user has no permission to open it
	locked bool          // nor to write to it
}

// ask looks for the directory dir with stat. It does not open it, which
// would have macOS ask the person about a folder that it protects. That
// macOS keeps one from programs (EPERM) is for gosftpd to report: only the
// permissions of the folder count here (EACCES).
func (l *look) ask(dir string, stat func(string) (fs.FileInfo, error)) {
	const mayOpen, mayWrite = 4 | 1, 2 // R_OK|X_OK, W_OK
	fi, err := stat(dir)
	switch {
	case err == nil && fi.IsDir():
		l.dir = fi
		l.closed = errors.Is(syscall.Access(dir, mayOpen), syscall.EACCES)
		l.there = !l.closed
		err = syscall.Access(dir, mayWrite)
		l.locked = errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EROFS)
	case errors.Is(err, syscall.EACCES): // in a directory that may not be searched
		l.closed = true
	case errors.Is(err, fs.ErrPermission):
		l.there = true
	}
}

// at returns the look for the directory dir: the one under way, if any.
func (ls *looks) at(dir string) *look {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if l := ls.open[dir]; l != nil {
		return l
	}
	l := &look{done: make(chan struct{})}
	if ls.open == nil {
		ls.open = map[string]*look{}
	}
	ls.open[dir] = l
	stat := ls.stat
	if stat == nil {
		stat = os.Stat
	}
	go func() {
		l.ask(dir, stat)
		ls.mu.Lock()
		delete(ls.open, dir)
		ls.mu.Unlock()
		close(l.done)
	}()
	return l
}
