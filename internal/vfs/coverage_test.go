// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// coverage agrees with a map of the file's bytes and a list of the writes,
// whatever is written and cut in whatever order. Bytes that a failed write
// left count as missing, but for the end of what may be there.
func TestCoverage(t *testing.T) {
	t.Parallel()
	const n = 60 // bytes a file may have
	for seed := range uint64(2000) {
		r := rand.New(rand.NewPCG(seed, 0))
		var (
			c              coverage
			there, landed  [n]bool // what coverage hears of, and that with what failed writes left
			size, realSize int
			most           int   // where the failed writes ended
			writes         []int // where those began that brought bytes
			trimmed        bool  // a cut above the first gap, which may leave the count of writes too high
		)
		size = r.IntN(n / 2)
		realSize = size
		c.opened(int64(size))
		for i := range size {
			there[i], landed[i] = true, true
		}
		for step := range 25 {
			off, length := r.IntN(n), r.IntN(6)
			switch {
			case r.IntN(8) == 0:
				c.cut(int64(off))
				size, realSize, most = off, off, min(most, off)
				for i := off; i < n; i++ {
					there[i], landed[i] = false, false
				}
				writes = slices.DeleteFunc(writes, func(from int) bool { return from >= off })
				trimmed = true
			case off+length > n:
				continue
			case seed%2 == 1 && r.IntN(6) == 0:
				c.failed(int64(off + length))
				most = max(most, off+length)
				for i := off; i < off+r.IntN(length+1); i++ {
					landed[i], realSize = true, max(realSize, i+1)
				}
			default:
				reached := c.wrote(int64(off), int64(length))
				for i := off; i < off+length; i++ {
					there[i], landed[i] = true, true
					size, realSize = max(size, off+length), max(realSize, off+length)
				}
				if length == 0 {
					break
				}
				writes = append(writes, off)
				if _, reach := c.overtook(); reached != reach {
					t.Fatalf("seed %d, step %d: a write reached %d above the first gap, want %d", seed, step, reached, reach)
				}
			}
			whole := 0
			for whole < size && there[whole] {
				whole++
			}
			last, reach := whole, 0
			for i := whole; i < n; i++ {
				if landed[i] {
					last = i + 1
				}
				if there[i] {
					reach = i + 1 - whole
				}
			}
			above := 0
			for _, from := range writes {
				if from > whole {
					above++
				}
			}
			trimmed = trimmed && len(c.above) > 0
			if gotAbove, gotReach := c.overtook(); gotReach != int64(reach) || gotAbove < above || gotAbove > above && !trimmed {
				t.Fatalf("seed %d, step %d: %d writes, %d bytes above the first gap, want %d, %d", seed, step, gotAbove, gotReach, above, reach)
			}
			gotSize, gotWhole, gotLast := c.ends()
			if gotSize != int64(size) || gotWhole != int64(whole) || gotLast < int64(last) || gotLast > int64(max(last, most)) {
				t.Fatalf("seed %d, step %d: size, first gap, last end = %d, %d, %d, want %d, %d, %d",
					seed, step, gotSize, gotWhole, gotLast, size, whole, last)
			}
			if int64(realSize) < gotSize || int64(realSize) > max(gotSize, gotLast) {
				t.Fatalf("seed %d, step %d: a file of %d bytes, want %d to %d", seed, step, realSize, gotSize, max(gotSize, gotLast))
			}
			for i, s := range c.above {
				if s.from >= s.to || s.from <= c.whole || i > 0 && s.from <= c.above[i-1].to {
					t.Fatalf("seed %d, step %d: %v above %d", seed, step, c.above, c.whole)
				}
			}
		}
	}
}

// A client can make as many gaps as it likes: they do not take up memory
// without end, and once their number is too high nothing is known about
// them until the file is cut in front of them.
func TestCoverageManyGaps(t *testing.T) {
	t.Parallel()
	var c coverage
	c.wrote(0, 1)
	check := func(what string, size, whole, last int64) {
		t.Helper()
		if s, w, l := c.ends(); s != size || w != whole || l != last {
			t.Errorf("%s: size, first gap, last end = %d, %d, %d, want %d, %d, %d", what, s, w, l, size, whole, last)
		}
	}
	for i := range int64(maxSpans) {
		c.wrote(10*(i+1), 1)
	}
	check("as many as are kept", 10*maxSpans+1, 1, 10*maxSpans+1)
	c.wrote(15, 1)
	check("one more", 10*maxSpans+1, 1, math.MaxInt64)
	c.wrote(100000, 1)
	check("and another", 100001, 1, math.MaxInt64)
	if len(c.above) != 0 {
		t.Errorf("%d spans are kept", len(c.above))
	}
	if _, reach := c.overtook(); reach != math.MaxInt64 {
		t.Errorf("bytes reach %d above the first gap, want what stands for not known", reach)
	}
	c.wrote(1, 9)
	check("the first gap filled", 100001, 10, math.MaxInt64)
	c.cut(20)
	check("cut above the gap", 20, 10, math.MaxInt64)
	c.cut(10)
	check("cut in front of the gap", 10, 10, 10)
	c.wrote(12, 1)
	check("written again", 13, 10, 13)
}
