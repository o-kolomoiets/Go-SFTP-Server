// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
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
// there than the last one that could be shared.
func (a *App) compare(found *Found, f supervisor.Folder, l *look) {
	if l.dir == nil && (l.there || l.closed) {
		return // there, but not to be looked at
	}
	dir := f.Dir()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen == nil {
		a.seen, a.known = map[string]fs.FileInfo{}, map[string]fs.FileInfo{}
	}
	a.seen[dir] = l.dir
	if a.srv != nil {
		shared, opened := a.shared[dir]
		switch {
		case !opened && l.dir != nil: // a new folder, which gosftpd has just opened
			a.shared[dir] = l.dir
		case opened && shared == nil && l.dir == nil:
		case !os.SameFile(shared, l.dir):
			found.Stale = true
		}
	}
	known := a.known[dir]
	switch {
	case l.dir == nil:
		if known != nil && !sameDisk(known, l.above) {
			// Gone with its disk, on which it may have another number
			// once that is back: nothing tells then which one it is.
			delete(a.known, dir)
		}
		return
	case l.closed: // Replaced tells of it once it can be shared
		return
	case known != nil && !os.SameFile(known, l.dir) && !slices.Contains(a.replaced, f.Name):
		a.replaced = append(a.replaced, f.Name)
	}
	a.known[dir] = l.dir
}

// sameDisk reports whether a and b are on the same disk; nil is on none.
func sameDisk(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	x, _ := a.Sys().(*syscall.Stat_t)
	y, _ := b.Sys().(*syscall.Stat_t)
	return x != nil && y != nil && x.Dev == y.Dev
}

// Replaced returns the names of the folders where a look found another
// directory than the last one that could be shared, for the window to say
// so, once: those of missing, which cannot be shared now, only later. One
// that is gone with its disk is not compared with what is there later. Nor
// is a directory noticed that was made anew in place of a deleted one and
// got its number, as on ext4: gosftpd, while it shares, keeps the old one
// open and with it the number.
func (a *App) Replaced(missing []string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var names, later []string
	for _, name := range a.replaced {
		if slices.Contains(missing, name) {
			later = append(later, name)
		} else {
			names = append(names, name)
		}
	}
	a.replaced = later
	return names
}

// forgetOthers forgets what was where no folder of folders is: one that is
// removed and added again later is a new one.
func (a *App) forgetOthers(folders []supervisor.Folder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	other := func(dir string, _ fs.FileInfo) bool {
		return !slices.ContainsFunc(folders, func(f supervisor.Folder) bool { return f.Dir() == dir })
	}
	maps.DeleteFunc(a.seen, other)
	maps.DeleteFunc(a.known, other)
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
	stat   func(string) (fs.FileInfo, error) // os.Stat; tests replace it,
	access func(string, uint32) error        // and syscall.Access
	mu     sync.Mutex
	open   map[string]*look
}

type look struct {
	done   chan struct{} // closed once the rest is known
	there  bool          // gosftpd can open it, as far as a look tells
	dir    fs.FileInfo   // the directory that is there, nil for none or one not to be looked at
	above  fs.FileInfo   // when none is there: the nearest thing that is, the file in its place or a directory above it
	closed bool          // it is there, but this user has no permission to open it
	locked bool          // nor to write to it
}

// ask looks for the directory dir with stat and access. It does not open
// it, which would have macOS ask the person about a folder that it
// protects. That macOS keeps one from programs (EPERM) is for gosftpd to
// report: only the permissions of the folder count here (EACCES).
func (l *look) ask(dir string, stat func(string) (fs.FileInfo, error), access func(string, uint32) error) {
	const mayOpen, mayWrite = 4 | 1, 2 // R_OK|X_OK, W_OK
	fi, err := stat(dir)
	switch {
	case err == nil && fi.IsDir():
		l.dir = fi
		l.closed = errors.Is(access(dir, mayOpen), syscall.EACCES)
		l.there = !l.closed
		err = access(dir, mayWrite)
		l.locked = errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EROFS)
	case errors.Is(err, syscall.EACCES): // in a directory that may not be searched
		l.closed = true
	case errors.Is(err, fs.ErrPermission):
		l.there = true
	default:
		l.above = fi
		for err != nil && dir != filepath.Dir(dir) {
			dir = filepath.Dir(dir)
			l.above, err = stat(dir)
		}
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
	stat, access := ls.stat, ls.access
	if stat == nil {
		stat = os.Stat
	}
	if access == nil {
		access = syscall.Access
	}
	go func() {
		l.ask(dir, stat, access)
		ls.mu.Lock()
		delete(ls.open, dir)
		ls.mu.Unlock()
		close(l.done)
	}()
	return l
}
