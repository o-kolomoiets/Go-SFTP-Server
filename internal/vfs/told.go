// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"maps"
	"path/filepath"
	"slices"
	"sync"
)

// toldSizes is what the client of a session was told of the sizes of files. A
// client that goes on with a file begins at the size that it was told. One
// that was told the size it wants to have takes the file for whole and sends
// nothing. Both are wrong when the file is gone or became shorter since.
type toldSizes struct {
	mu   sync.Mutex
	last []toldSize // of the files that the client asked for last, the very last at the end

	// Of files that are shorter than the client was told, or may have been
	// told: other questions do not make it learn that.
	outdated map[place]int64
}

type toldSize struct {
	v     *view
	names []string // by which the client may call the file
	size  int64
}

// place is a name in a mount.
type place struct {
	v   *view
	rel string
}

// These bound what is remembered for a session.
const (
	maxLast     = 32
	maxOutdated = 1024
)

func (l toldSize) of(v *view, names []string) bool {
	return l.v == v && slices.ContainsFunc(names, func(rel string) bool { return slices.Contains(l.names, rel) })
}

// tell notes that the client was told the size of the file of these names.
func (s *toldSizes) tell(v *view, size int64, names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = slices.DeleteFunc(s.last, func(l toldSize) bool { return l.of(v, names) })
	if len(s.last) == maxLast {
		s.last = slices.Delete(s.last, 0, 1)
	}
	s.last = append(s.last, toldSize{v, names, size})
	for _, rel := range names {
		delete(s.outdated, place{v, rel})
	}
}

// of returns the size that the client was told last of a file of one of these
// names, if that is known.
func (s *toldSizes) of(v *view, names ...string) (size int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rel := range names {
		if size, ok := s.outdated[place{v, rel}]; ok {
			return size, true
		}
	}
	for _, l := range slices.Backward(s.last) {
		if l.of(v, names) {
			return l.size, true
		}
	}
	return 0, false
}

// shorter notes that the client may take the file for one of this size, though
// it is shorter, until it is told anew.
func (s *toldSizes) shorter(v *view, rel string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outdated == nil || len(s.outdated) >= maxOutdated {
		s.outdated = map[place]int64{}
	}
	s.outdated[place{v, rel}] = size
}

// forget is called when the client has changed the files of these names
// itself, or was told that they are gone.
func (s *toldSizes) forget(v *view, names ...string) {
	s.forgetWhere(func(p place) bool { return p.v == v && slices.Contains(names, p.rel) })
}

// forgetIn is called when the client lists a directory: it is told the sizes
// that count from then on.
func (s *toldSizes) forgetIn(v *view, dir string) {
	s.forgetWhere(func(p place) bool { return p.v == v && filepath.Dir(p.rel) == dir })
}

func (s *toldSizes) forgetWhere(match func(place) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = slices.DeleteFunc(s.last, func(l toldSize) bool {
		return slices.ContainsFunc(l.names, func(rel string) bool { return match(place{l.v, rel}) })
	})
	maps.DeleteFunc(s.outdated, func(p place, _ int64) bool { return match(p) })
}
