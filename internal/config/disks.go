// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// Disks asks the disks of mounts whether they answer. A network disk whose
// server is gone, or a disk that fails, holds up every call that looks at
// it, for minutes or for ever, and nothing ends such a call: who can go on
// without the disk asks first.
type Disks struct {
	// Patience is how long a disk may take to answer. One that took
	// longer the last time gets up to three times as long: a slow disk is
	// served, instead of being asked again and again.
	Patience time.Duration
	// Look looks at a directory; nil for what the checks of a mount do
	// (tests replace it).
	Look func(dir string)
	// Recovered, if set, gets the value of a panic in a look, which then
	// counts as an answer. Without it a panic ends the process.
	Recovered func(v any)

	mu   sync.Mutex
	dirs map[string]*looks
}

// looks are the looks at one directory.
type looks struct {
	last question // the newest
	open int      // how many have not returned
	// late is how long the newest took, if Patience was over by then.
	late time.Duration
}

// question is a look at a disk.
type question struct {
	since    time.Time
	patience time.Duration
	answer   chan struct{} // closed once it has returned
}

// maxLooks is how many looks at one directory may wait at a time: each
// holds up a thread.
const maxLooks = 32

// Silent returns those of the mount paths whose disk does not answer within
// Patience, counted from when it was asked: the disks are asked all at once.
// One that has not answered an earlier question is asked again, as another
// disk may be there by now, but that takes a fifth of the time. A nil d asks
// none and names none.
func (d *Disks) Silent(paths []string) []string {
	if d == nil {
		return nil
	}
	type asked struct {
		path string
		question
	}
	var all []asked
	for _, p := range paths {
		all = append(all, asked{p, d.ask(p)})
	}
	var silent []string
	for _, q := range all {
		select {
		case <-q.answer:
			continue
		case <-time.After(time.Until(q.since.Add(q.patience))):
		}
		select { // both may have been ready
		case <-q.answer:
		default:
			silent = append(silent, q.path)
		}
	}
	return silent
}

// Answer returns a channel that is closed once the disk of a mount path
// that Silent named answers.
func (d *Disks) Answer(path string) <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l := d.dirs[hostDir(path)]; l != nil {
		return l.last.answer
	}
	answered := make(chan struct{})
	close(answered)
	return answered
}

// ask looks at the directory of a mount path, unless the last look at it
// began less than Patience ago and has not returned.
func (d *Disks) ask(path string) question {
	dir := hostDir(path)
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.dirs[dir]
	if l == nil {
		l = &looks{}
		if d.dirs == nil {
			d.dirs = map[string]*looks{}
		}
		d.dirs[dir] = l
	}
	q := question{since: time.Now(), patience: d.Patience, answer: make(chan struct{})}
	switch {
	case l.waits():
		if q.since.Sub(l.last.since) < d.Patience || l.open >= maxLooks {
			return l.last
		}
		q.patience /= 5
	case l.late > 0:
		q.patience = min(2*l.late, 3*d.Patience)
	}
	l.last = q
	l.open++
	look := d.Look
	if look == nil {
		look = lookAt
	}
	go func() {
		defer d.contain()
		defer d.looked(dir, l, q)
		look(dir)
	}()
	return q
}

// contain is to be deferred by a look (ADR 0016).
func (d *Disks) contain() {
	if d.Recovered == nil {
		return
	}
	if v := recover(); v != nil {
		d.Recovered(v)
	}
}

// looked notes that the look q at dir has returned.
func (d *Disks) looked(dir string, l *looks, q question) {
	took := time.Since(q.since)
	d.mu.Lock()
	defer d.mu.Unlock()
	close(q.answer)
	l.open--
	if q.answer == l.last.answer { // else another one says how it is now
		if l.late = 0; took >= d.Patience {
			l.late = took
		}
	}
	if l.open == 0 && l.late == 0 {
		delete(d.dirs, dir)
	}
}

// waits reports whether the newest look has not returned.
func (l *looks) waits() bool {
	if l.open == 0 {
		return false
	}
	select {
	case <-l.last.answer:
		return false
	default:
		return true
	}
}

// lookAt does what the checks of a mount and opening it will: while stat may
// be answered from memory for a while after a network disk is gone, statfs is
// not, and a disk may answer both and yet hold up whoever opens a directory.
func lookAt(dir string) {
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		_, _ = statfsReadOnly(dir)
		_ = vfs.CheckDir(dir)
	}
}

// hostDir is the directory of a mount path: for one with a home directory
// per user ({user}), the one above them.
func hostDir(path string) string {
	if filepath.Base(path) == vfs.UserPlaceholder {
		return filepath.Dir(path)
	}
	return path
}
