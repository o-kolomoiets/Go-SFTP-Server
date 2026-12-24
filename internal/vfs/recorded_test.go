// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"
)

// scanRoom is makeRoom as it was before recorded kept its entries in
// order: a scan of the whole map for every new entry once it is full.
func scanRoom(m map[userKey]redirect, limit int, now time.Time) {
	if len(m) < limit {
		return
	}
	var (
		soonest userKey
		first   time.Time
		found   bool
	)
	for k, v := range m {
		u, held := redirUntil(v)
		switch {
		case held:
		case now.After(u):
			delete(m, k)
		case !found || u.Before(first):
			soonest, first, found = k, u, true
		}
	}
	if len(m) >= limit && found {
		delete(m, soonest)
	}
}

// TestRecordedAsScan: whatever is set, held, released, deleted and swept,
// recorded keeps the same entries as the scan it replaced.
func TestRecordedAsScan(t *testing.T) {
	t.Parallel()

	held := &WriteHandle{}
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 1))
		const limit, keys = 16, 40
		r := newRecorded[userKey, redirect]()
		ref := map[userKey]redirect{}
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		for step := range 3000 {
			// The clock never stands still: two entries set at once
			// would tie, and the scan broke ties in map order.
			now = now.Add(time.Duration(1 + rng.Int64N(int64(RedirectTTL/8))))
			k := userKey{rel: strconv.Itoa(rng.IntN(keys))}
			switch op := rng.IntN(10); {
			case op < 5: // a new redirect, held by an upload or not
				v := redirect{final: "f", until: now.Add(RedirectTTL)}
				if rng.IntN(4) == 0 {
					v.open = held
				}
				if _, ok := r.get(k); !ok {
					makeRoom(&r, limit, now, redirUntil)
				}
				r.set(k, v)
				if _, ok := ref[k]; !ok {
					scanRoom(ref, limit, now)
				}
				ref[k] = v
			case op < 7: // the upload holding it is closed
				if v, ok := r.get(k); ok && v.open != nil {
					r.set(k, redirect{final: v.final, until: now.Add(RedirectTTL)})
					ref[k] = redirect{final: v.final, until: now.Add(RedirectTTL)}
				}
			case op < 8:
				r.delete(k)
				delete(ref, k)
			case op < 9: // a change that keeps the expiry
				if v, ok := r.get(k); ok {
					v.final = "g"
					r.replace(k, v)
					ref[k] = v
				}
			default:
				deleteExpired(&r, now, redirUntil)
				for k, v := range ref {
					if u, h := redirUntil(v); !h && now.After(u) {
						delete(ref, k)
					}
				}
			}
			checkRecorded(t, &r)
			got := slices.SortedFunc(maps.Keys(r.m), cmpKey)
			want := slices.SortedFunc(maps.Keys(ref), cmpKey)
			if !slices.Equal(got, want) {
				t.Fatalf("seed %d, step %d: entries %v, the scan kept %v", seed, step, got, want)
			}
			for k, v := range ref {
				if g, _ := r.get(k); g != v {
					t.Fatalf("seed %d, step %d: %v = %+v, want %+v", seed, step, k, g, v)
				}
			}
		}
	}
}

func cmpKey(a, b userKey) int {
	if a.rel < b.rel {
		return -1
	}
	if a.rel > b.rel {
		return 1
	}
	return 0
}

// checkRecorded checks that the list holds exactly the map's entries,
// linked both ways.
func checkRecorded[K comparable, V any](t *testing.T, r *recorded[K, V]) {
	t.Helper()
	n := 0
	var prev *recordEntry[K, V]
	for e := r.head; e != nil; e = e.next {
		if e.prev != prev || r.m[e.k] != e {
			t.Fatalf("entry %v is linked wrong", e.k)
		}
		prev = e
		n++
	}
	if r.tail != prev || n != r.len() {
		t.Fatalf("the list has %d entries, the map %d", n, r.len())
	}
}

// BenchmarkOwnFull: a new file of a user whose record is full (W2 past
// 4096 files) takes the oldest entry off the front, without a scan.
func BenchmarkOwnFull(b *testing.B) {
	r := newRecorded[userKey, ownEntry]()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := range maxOwned {
		now = now.Add(time.Millisecond)
		r.set(userKey{rel: strconv.Itoa(i)}, ownEntry{until: now.Add(OwnTTL)})
	}
	b.ResetTimer()
	for i := range b.N {
		now = now.Add(time.Millisecond)
		makeRoom(&r, maxOwned, now, ownUntil)
		r.set(userKey{rel: "n" + strconv.Itoa(i)}, ownEntry{until: now.Add(OwnTTL)})
	}
}
