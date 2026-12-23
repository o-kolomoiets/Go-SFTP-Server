// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"errors"
	"io/fs"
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

// Missing returns the names of the folders that are not there now, or do
// not answer. It may take statTimeout: not for the window's thread.
func (a *App) Missing(folders []supervisor.Folder) []string {
	looks := make([]*look, len(folders))
	for i, f := range folders {
		if !f.Create { // else gosftpd makes it
			looks[i] = a.looks.at(f.Dir())
		}
	}
	var names []string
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
				names = append(names, f.Name)
			}
		default:
			names = append(names, f.Name)
		}
	}
	return names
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
	done  chan struct{} // closed once there is known
	there bool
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
		// What may not be looked at is for gosftpd to report.
		l.there = err == nil && fi.IsDir() || errors.Is(err, fs.ErrPermission)
		ls.mu.Lock()
		delete(ls.open, dir)
		ls.mu.Unlock()
		close(l.done)
	}()
	return l
}
