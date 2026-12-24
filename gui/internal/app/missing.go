// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// Unshared are the names of the folders that cannot be shared now: gosftpd
// does not start while there is one. One that runs shares the others.
type Unshared struct {
	// Missing are all of them: not where they were, because they were
	// moved, renamed or deleted, on a disk that is not connected or does
	// not answer, or closed.
	Missing []string
	// Closed are those of Missing that are there, but that this user has
	// no permission to open.
	Closed []string
	// Reachable are those of Closed that gosftpd shares all the same, as it
	// has them open, and where that is something: this user may not list the
	// folder, but use what is in it by name.
	Reachable []string
	// Shut are those of Closed that gosftpd shares, but where whoever
	// connects now gets nothing, unlike those connected before: they hold a
	// folder of each person's own, which gosftpd opens for them then.
	Shut []string
}

// MissingError is a start that was not made because of folders that cannot
// be shared now.
type MissingError struct{ Unshared }

func (e *MissingError) Error() string {
	return "folders that cannot be shared now: " + strings.Join(e.Missing, ", ")
}

// statTimeout is how long a look waits for the folders: one on a network
// disk that does not answer would otherwise hold the window up.
const statTimeout = 3 * time.Second

// Found is what a look for the shared folders found.
type Found struct {
	Unshared
	// Dirs are the directories of the folders, by name, without those that
	// a look cannot tell.
	Dirs map[string]fs.FileInfo
	// Stale is set when gosftpd has to look too (Recheck), as it does not by
	// itself: it keeps a directory open, and shares it on, also when it is
	// moved or deleted, or one above it is closed.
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
	wait, cancel := context.WithTimeout(context.Background(), statTimeout)
	defer cancel()
	for _, l := range looks {
		if l != nil {
			select {
			case <-l.done:
			case <-wait.Done():
			}
		}
	}

	found := Found{Dirs: map[string]fs.FileInfo{}}
	a.mu.Lock()
	if a.srv != nil {
		_ = a.pollLocked() // which of them gosftpd shares
	}
	a.replaced = nil
	for i, f := range folders {
		l := looks[i]
		if l == nil {
			continue
		}
		select {
		case <-l.done:
			if !l.there || l.dir != nil { // else it is not to be looked at
				a.takeLocked(&found, f, l)
			}
		default:
			// Its disk does not answer. There is nothing to ask gosftpd for:
			// it waits for the disk itself, and reads its configuration again
			// once that does.
			found.Missing = append(found.Missing, f.Name)
		}
	}
	sharing, refused := a.srv != nil, a.refused
	a.mu.Unlock()
	found.Stale = sharing && (found.Stale || refused != nil && refused())
	return found
}

// takeLocked adds to found what l, a look for the folder f, found, and
// keeps it for the looks that follow. a.mu is held.
func (a *App) takeLocked(found *Found, f supervisor.Folder, l *look) {
	dir := f.Dir()
	l = a.sawLocked(dir, l)
	if !l.there {
		found.Missing = append(found.Missing, f.Name)
	}
	if l.dir != nil {
		found.Dirs[f.Name] = l.dir
	}
	if l.closed {
		found.Closed = append(found.Closed, f.Name)
		switch {
		case a.srv == nil || l.dir == nil || slices.Contains(a.activity.Unavailable, f.Name):
		case l.passable:
			found.Reachable = append(found.Reachable, f.Name)
		case f.PerPerson():
			found.Shut = append(found.Shut, f.Name)
		}
	}
	if a.srv != nil {
		switch was, ok := a.asked[dir]; {
		case !ok && l.there: // a new folder, which gosftpd has just opened
			a.asked[dir] = l
		case was == nil || !l.same(was) || a.disputedLocked(f.Name, dir, l):
			// It stays so until gosftpd is asked, whatever is there next: it
			// may have looked in between.
			a.asked[dir] = nil
			found.Stale = true
		}
	}

	// Which directory is the shared one, for Replaced.
	known := a.known[dir]
	switch {
	case l.closed: // Replaced tells of it once it can be shared
	case l.dir == nil:
		if known != nil && !sameDisk(known, l.above) {
			// Gone with its disk, on which it may have another number
			// once that is back: nothing tells then which one it is.
			delete(a.known, dir)
		}
	case known == nil:
		if a.known == nil {
			a.known = map[string]fs.FileInfo{}
		}
		a.known[dir] = l.dir
	case !os.SameFile(known, l.dir):
		a.replaced = append(a.replaced, f)
	}
}

// disputedLocked reports whether gosftpd says otherwise than l, a look at the
// directory dir of the folder named name: that it shares one that is gone,
// or does not share one that is there. It looked at another moment then, as
// it does by itself when a disk answers again. It is asked for that once: it
// may also have a reason that no look tells. a.mu is held.
func (a *App) disputedLocked(name, dir string, l *look) bool {
	if a.activity.Reloads == a.askedAt {
		return false // it has not looked since it was asked
	}
	waits := SharedByRestart(a.activity.Pending, name)
	shared := !slices.Contains(a.activity.Unavailable, name)
	if shared && l.dir != nil || !shared && (!l.there || waits) {
		delete(a.disputed, dir)
		return false
	}
	if was := a.disputed[dir]; was != nil && l.same(was) {
		return false
	}
	if a.disputed == nil {
		a.disputed = map[string]*look{}
	}
	a.disputed[dir] = l
	return true
}

// mountKey matches a mount's key: $1 or $2 is the mount's name, $3 the key.
var mountKey = regexp.MustCompile(`^mounts\.(?:"(.+)"|(.+))\.([a-z_]+)$`)

// MountOf returns the name of the folder and the key that k, a key of the
// configuration, sets; "" for one that is not a folder's.
func MountOf(k string) (folder, key string) {
	if m := mountKey.FindStringSubmatch(k); m != nil {
		return m[1] + m[2], m[3]
	}
	return "", ""
}

// SharedByRestart reports whether pending, the settings that wait for a
// restart, tell that gosftpd shares the folder named name only then.
func SharedByRestart(pending []string, name string) bool {
	return slices.ContainsFunc(pending, func(k string) bool {
		folder, key := MountOf(k)
		return folder == name && key == "path"
	})
}

// sawLocked keeps l as what the last look at the directory dir found, and
// returns it, or the later one there is: a look for several folders takes as
// long as the slowest disk. a.mu is held.
func (a *App) sawLocked(dir string, l *look) *look {
	if last := a.seen[dir]; last != nil && last.n > l.n {
		return last
	}
	if a.seen == nil {
		a.seen = map[string]*look{}
	}
	a.seen[dir] = l
	return l
}

// asksLocked records that gosftpd is about to look for the folders, as it
// does when it starts or reads its configuration. What the last look saw may
// be a little old: then the next one finds something else, and gosftpd is
// asked once more than it had to be. a.mu is held.
func (a *App) asksLocked() {
	a.refused, a.askedAt = nil, a.activity.Reloads
	a.asked = maps.Clone(a.seen)
	if a.asked == nil {
		a.asked = map[string]*look{}
	}
	a.opened = maps.Clone(a.asked)
}

// Opened returns the directories of folders, by name, that the last look
// found before gosftpd was asked to look for them: those that it opened.
func (a *App) Opened(folders []supervisor.Folder) map[string]fs.FileInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	dirs := map[string]fs.FileInfo{}
	for _, f := range folders {
		if l := a.opened[f.Dir()]; l != nil && l.dir != nil {
			dirs[f.Name] = l.dir
		}
	}
	return dirs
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

// Replaced returns the names of the folders where the last look found
// another directory than the one that was shared as that before, or found
// first, for the window to say so. One that is gone with its disk is not
// compared with what is there later. Nor is a directory noticed that was
// made anew in place of a deleted one and got its number, as on ext4. No
// other one gets it while gosftpd holds the deleted one: open, until a look
// finds it gone, or by a rule of Landlock.
func (a *App) Replaced() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := make([]string, 0, len(a.replaced))
	for _, f := range a.replaced {
		names = append(names, f.Name)
	}
	return names
}

// Told has Replaced leave out the folders of names from now on, until yet
// another directory is there: the window has said that those that are there
// now are shared.
func (a *App) Told(names []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.replaced = slices.DeleteFunc(a.replaced, func(f supervisor.Folder) bool {
		if !slices.Contains(names, f.Name) {
			return false
		}
		if l := a.seen[f.Dir()]; l != nil && l.dir != nil {
			a.known[f.Dir()] = l.dir
		}
		return true
	})
}

// forgetOthers forgets what was where no folder of folders is: one that is
// removed and added again later is a new one.
func (a *App) forgetOthers(folders []supervisor.Folder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	other := func(dir string) bool {
		return !slices.ContainsFunc(folders, func(f supervisor.Folder) bool { return f.Dir() == dir })
	}
	maps.DeleteFunc(a.seen, func(dir string, _ *look) bool { return other(dir) })
	maps.DeleteFunc(a.disputed, func(dir string, _ *look) bool { return other(dir) })
	maps.DeleteFunc(a.known, func(dir string, _ fs.FileInfo) bool { return other(dir) })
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
		if l.dir != nil {
			// Before gosftpd opens it: it is shared next, or was already.
			a.mu.Lock()
			a.sawLocked(dir, l)
			a.mu.Unlock()
		}
		return Place{Missing: !l.there && !l.closed, Closed: l.closed, Locked: l.locked}
	case <-time.After(statTimeout):
		return Place{Missing: true}
	}
}

// looks are the looks for directories under way. A disk that does not
// answer holds up the one goroutine that asked it, not one more every
// time somebody asks.
type looks struct {
	stat   func(string) (fs.FileInfo, error) // statDir; tests replace it,
	access func(string, uint32) error        // and syscall.Access
	mu     sync.Mutex
	open   map[string]*look
	n      int // the looks so far
}

type look struct {
	n      int           // later looks have a higher one
	done   chan struct{} // closed once the rest is known
	there  bool          // gosftpd can open it, as far as a look tells
	dir    fs.FileInfo   // the directory that is there, nil for none or one not to be looked at
	above  fs.FileInfo   // when none is there: the nearest thing that is, the file in its place or a directory above it
	closed bool          // it is there, but this user has no permission to open it
	locked bool          // nor to write to it
	// passable is set when this user may use what is in dir by name, which
	// may be when dir is closed: when they may not list it.
	passable bool
}

// same reports whether l and other found the same: a directory, closed to
// this user or not, or none.
func (l *look) same(other *look) bool {
	return l.closed == other.closed && (l.dir == nil) == (other.dir == nil) && (l.dir == nil || os.SameFile(l.dir, other.dir))
}

// statDir is os.Stat for a directory. On Linux the slash at the end mounts
// a disk that is mounted on demand, as opening the directory does: without
// it there is another directory, the mount point, until gosftpd starts.
func statDir(dir string) (fs.FileInfo, error) {
	if runtime.GOOS == "linux" {
		dir += "/"
	}
	return os.Stat(dir)
}

// ask looks for the directory dir with stat and access. It does not open
// it, which would have macOS ask the person about a folder that it
// protects. That macOS keeps one from programs (EPERM) is for gosftpd to
// report: only the permissions of the folder count here (EACCES).
func (l *look) ask(dir string, stat func(string) (fs.FileInfo, error), access func(string, uint32) error) {
	const mayOpen, mayWrite, mayPass = 4 | 1, 2, 1 // R_OK|X_OK, W_OK, X_OK
	fi, err := stat(dir)
	switch {
	case err == nil && fi.IsDir():
		l.dir = fi
		l.closed = errors.Is(access(dir, mayOpen), syscall.EACCES)
		l.passable = !l.closed || !errors.Is(access(dir, mayPass), syscall.EACCES)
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
	ls.n++
	l := &look{n: ls.n, done: make(chan struct{})}
	if ls.open == nil {
		ls.open = map[string]*look{}
	}
	ls.open[dir] = l
	stat, access := ls.stat, ls.access
	if stat == nil {
		stat = statDir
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
