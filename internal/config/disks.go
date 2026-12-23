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
	// Patience is how long a disk may take to answer.
	Patience time.Duration
	// Look looks at a directory; nil for what the checks of a mount do
	// (tests replace it).
	Look func(dir string)

	mu    sync.Mutex
	asked map[string]question // by directory, while it does not answer
}

// question is a look at a disk that has not returned.
type question struct {
	since  time.Time
	answer chan struct{} // closed with it
}

// Silent returns those of the mount paths whose disk does not answer within
// Patience, counted from when it was first asked: the disks are asked all
// at once, and one that was silent before takes no more time. A nil d asks
// none and names none.
func (d *Disks) Silent(paths []string) []string {
	if d == nil {
		return nil
	}
	questions := make([]question, len(paths))
	for i, p := range paths {
		questions[i] = d.ask(p)
	}
	var silent []string
	for i, q := range questions {
		select {
		case <-q.answer:
			continue
		case <-time.After(time.Until(q.since.Add(d.Patience))):
		}
		select { // both may have been ready
		case <-q.answer:
		default:
			silent = append(silent, paths[i])
		}
	}
	return silent
}

// Answer returns a channel that is closed once the disk of a mount path
// answers.
func (d *Disks) Answer(path string) <-chan struct{} { return d.ask(path).answer }

// ask looks at the directory of a mount path, unless a look at it has not
// returned yet: a silent disk holds up one goroutine, however often it is
// asked.
func (d *Disks) ask(path string) question {
	dir := hostDir(path)
	d.mu.Lock()
	defer d.mu.Unlock()
	if q, ok := d.asked[dir]; ok {
		return q
	}
	if d.asked == nil {
		d.asked = map[string]question{}
	}
	q := question{since: time.Now(), answer: make(chan struct{})}
	d.asked[dir] = q
	look := d.Look
	if look == nil {
		look = lookAt
	}
	go func() {
		look(dir)
		d.mu.Lock()
		delete(d.asked, dir)
		d.mu.Unlock()
		close(q.answer)
	}()
	return q
}

// lookAt does what checkMount will: while stat may be answered from memory
// for a while after a network disk is gone, statfs is not.
func lookAt(dir string) {
	if _, err := os.Stat(dir); err == nil {
		_, _ = statfsReadOnly(dir)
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
