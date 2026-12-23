// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// MissingError is a start that was not made because folders are not where
// the configuration has them: gosftpd does not start without them.
type MissingError struct {
	Names []string // of the folders
}

func (e *MissingError) Error() string {
	return "folders that were not found: " + strings.Join(e.Names, ", ")
}

// statTimeout is how long Missing waits for the folders: one on a network
// disk that does not answer would otherwise hold the window up.
const statTimeout = 3 * time.Second

// Found is what a look for the shared folders found.
type Found struct {
	// Missing are the names of the folders that are not there, or on a
	// disk that does not answer.
	Missing []string
	// Replaced are those of the folders where another directory is now
	// than the one that gosftpd shares.
	Replaced []string
	// Stale is set when gosftpd has to look too (Recheck), which it does
	// not by itself: it keeps a directory open, and shares it on, also
	// when it is moved or deleted.
	Stale bool
}

// Missing returns the names of the folders that are not there now, or do
// not answer. As Look, it is not for the window's thread.
func (a *App) Missing(folders []supervisor.Folder) []string { return a.Look(folders).Missing }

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
			a.compare(&found, f, looks[i])
		default:
			found.Missing = append(found.Missing, f.Name)
		}
	}
	return found
}

// compare adds to found what l, a look for the folder f, says of what
// gosftpd shares as f.
func (a *App) compare(found *Found, f supervisor.Folder, l *look) {
	if l.there && l.dir == nil {
		return // there, but not to be looked at
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen == nil {
		a.seen = map[string]fs.FileInfo{}
	}
	a.seen[f.Dir()] = l.dir
	if a.srv == nil {
		return
	}
	switch shared, known := a.shared[f.Dir()]; {
	case !known: // a new folder, which gosftpd has just opened
		a.shared[f.Dir()] = l.dir
	case shared == nil && l.dir == nil:
	case shared == nil || l.dir == nil:
		found.Stale = true
	case !os.SameFile(shared, l.dir):
		found.Stale = true
		found.Replaced = append(found.Replaced, f.Name)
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
	done  chan struct{} // closed once there and dir are known
	there bool
	dir   fs.FileInfo // the directory that is there, nil for none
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
		fi, err := stat(dir)
		if err == nil && fi.IsDir() {
			l.dir = fi
		}
		// What may not be looked at is for gosftpd to report.
		l.there = l.dir != nil || errors.Is(err, fs.ErrPermission)
		ls.mu.Lock()
		delete(ls.open, dir)
		ls.mu.Unlock()
		close(l.done)
	}()
	return l
}
