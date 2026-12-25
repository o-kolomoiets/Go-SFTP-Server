// SPDX-License-Identifier: Apache-2.0

package vfs

import "time"

// recorded holds one kind of a user's entries (owned files, redirects, what
// was sent to a name): a map, and a list of the entries in the order
// they were last set, oldest first. An entry expires a fixed time after it was
// last set, so the list is also in the order the entries expire, apart from
// entries an open upload holds, which do not expire. Making room therefore
// takes the oldest entries from the front of the list instead of scanning the
// map: with thousands of entries, a scan for every new file cost W2 (10 000
// small uploads) 12% of its CPU time (docs/benchmarks.md).
type recorded[K comparable, V any] struct {
	m          map[K]*recordEntry[K, V]
	head, tail *recordEntry[K, V] // the oldest and the newest
}

type recordEntry[K comparable, V any] struct {
	k          K
	v          V
	prev, next *recordEntry[K, V]
}

func newRecorded[K comparable, V any]() recorded[K, V] {
	return recorded[K, V]{m: map[K]*recordEntry[K, V]{}}
}

func (r *recorded[K, V]) len() int { return len(r.m) }

func (r *recorded[K, V]) get(k K) (V, bool) {
	if e := r.m[k]; e != nil {
		return e.v, true
	}
	var zero V
	return zero, false
}

// set sets the entry of k and makes it the newest.
func (r *recorded[K, V]) set(k K, v V) {
	e := r.m[k]
	if e == nil {
		e = &recordEntry[K, V]{k: k}
		r.m[k] = e
	} else {
		r.unlink(e)
	}
	e.v = v
	e.prev, e.next = r.tail, nil
	if r.tail != nil {
		r.tail.next = e
	} else {
		r.head = e
	}
	r.tail = e
}

// replace changes the value of k's entry in its place, if there is one: for
// a change that leaves the entry's expiry as it is.
func (r *recorded[K, V]) replace(k K, v V) {
	if e := r.m[k]; e != nil {
		e.v = v
	}
}

func (r *recorded[K, V]) delete(k K) {
	if e := r.m[k]; e != nil {
		r.unlink(e)
		delete(r.m, k)
	}
}

// deleteFunc deletes the entries for which f holds.
func (r *recorded[K, V]) deleteFunc(f func(K, V) bool) {
	for e := r.head; e != nil; {
		next := e.next
		if f(e.k, e.v) {
			r.delete(e.k)
		}
		e = next
	}
}

func (r *recorded[K, V]) unlink(e *recordEntry[K, V]) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		r.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		r.tail = e.prev
	}
	e.prev, e.next = nil, nil
}

// makeRoom keeps r below limit before a new entry: expired entries go
// first, then the one that expires soonest (the newest entry is the one a
// client is about to use). until returns when an entry expires and whether
// an open upload holds it. A held entry is never dropped, so with every
// entry held r grows past limit, by no more than the uploads the user has
// open, until their entries expire after the uploads ended.
//
// The entries not held are in the order they expire, so the expired ones
// come first, and the first entry not held that has not expired is the one
// that expires soonest: the walk ends there, passing over held entries
// only.
func makeRoom[K comparable, V any](r *recorded[K, V], limit int, now time.Time, until func(V) (time.Time, bool)) {
	if r.len() < limit {
		return
	}
	for e := r.head; e != nil; {
		next := e.next
		switch u, held := until(e.v); {
		case held:
		case now.After(u):
			r.delete(e.k)
		default:
			if r.len() >= limit {
				r.delete(e.k)
			}
			return
		}
		e = next
	}
}

// deleteExpired removes the entries not held that expired before now.
func deleteExpired[K comparable, V any](r *recorded[K, V], now time.Time, until func(V) (time.Time, bool)) {
	for e := r.head; e != nil; {
		next := e.next
		switch u, held := until(e.v); {
		case held:
		case now.After(u):
			r.delete(e.k)
		default:
			return
		}
		e = next
	}
}
