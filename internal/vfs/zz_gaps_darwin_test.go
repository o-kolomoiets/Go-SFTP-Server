package vfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func zzSeek(f *os.File, off int64, whence int) (r int64, err error) {
	_ = onFD(f, func(fd int) error {
		r, err = unix.Seek(fd, off, whence)
		return nil
	})
	return r, err
}

func zzSay(r int64, err error) string {
	if err != nil {
		return "error " + unix.ErrnoName(err.(unix.Errno))
	}
	return fmt.Sprint(r)
}

// zzWalk lists the holes that the file system tells of from pos on.
func zzWalk(f *os.File, pos, size int64) string {
	var b strings.Builder
	for n := 0; pos < size && n < 40; n++ {
		h, err := zzSeek(f, pos, unix.SEEK_HOLE)
		if err != nil || h >= size {
			fmt.Fprintf(&b, " data %d-%d (%s)", pos, size, zzSay(h, err))
			break
		}
		d, err2 := zzSeek(f, h, unix.SEEK_DATA)
		fmt.Fprintf(&b, " data %d-%d hole %d-%s", pos, h, h, zzSay(d, err2))
		if err2 != nil || d <= h {
			break
		}
		pos = d
	}
	return b.String()
}

// zzPhys tells which blocks around the hole have a place on the disk.
func zzPhys(f *os.File, from, to int64) string {
	var b strings.Builder
	for off := from; off < to; off += 4096 {
		var l [20]byte
		binary.LittleEndian.PutUint64(l[4:], 4096)
		binary.LittleEndian.PutUint64(l[12:], uint64(off))
		var e unix.Errno
		_ = onFD(f, func(fd int) error {
			_, _, e = unix.Syscall(unix.SYS_FCNTL, uintptr(fd), 65, uintptr(unsafe.Pointer(&l[0]))) // F_LOG2PHYS_EXT
			return nil
		})
		if e != 0 {
			fmt.Fprintf(&b, " %d:%s", off, unix.ErrnoName(e))
		} else {
			fmt.Fprintf(&b, " %d:%d+%d", off, int64(binary.LittleEndian.Uint64(l[12:])), int64(binary.LittleEndian.Uint64(l[4:])))
		}
	}
	return b.String()
}

// zzZero returns the first whole block of zeros in the file from from on, and
// where it ends.
func zzZero(path string, from, block int64) (int64, int64) {
	b, err := os.ReadFile(path)
	if err != nil {
		return -1, -1
	}
	start, end := int64(-1), int64(-1)
	for off := (from + block - 1) / block * block; off+block <= int64(len(b)); off += block {
		zero := !slices.ContainsFunc(b[off:off+block], func(c byte) bool { return c != 0 })
		switch {
		case zero && start < 0:
			start, end = off, off+block
		case zero:
			end = off + block
		case start >= 0:
			return start, end
		}
	}
	return start, end
}

type zzCount struct{ holes, missed, early, none atomic.Int64 }

var (
	zzPlain, zzSynced zzCount
	zzCalls           atomic.Int64
	zzShown           atomic.Int64
)

func zzBlocks(f *os.File) int64 {
	var st unix.Stat_t
	_ = onFD(f, func(fd int) error { return unix.Fstat(fd, &st) })
	return st.Blocks
}

func zzProbe(t *testing.T, f *os.File, from, size int64) (int64, bool) {
	c := &zzPlain
	synced := zzCalls.Add(1)%2 == 0
	if synced {
		c = &zzSynced
		_ = onFD(f, unix.Fsync)
	}
	gap, err := zzSeek(f, from, unix.SEEK_HOLE)
	blocks := zzBlocks(f)
	z, end := zzZero(f.Name(), from, 4096)
	found := err == nil && gap < size
	switch {
	case z < 0:
		c.none.Add(1)
		return gap, found
	case found && gap < z:
		c.early.Add(1)
	case found && gap == z:
	default:
		c.missed.Add(1)
		if zzShown.Add(1) <= 25 {
			var b strings.Builder
			fmt.Fprintf(&b, "MISSED (fsync before: %v): %s of %d bytes, from %d: hole %d-%d, SEEK_HOLE says %s, blocks %d\n", synced, filepath.Base(f.Name()), size, from, z, end, zzSay(gap, err), blocks)
			for range 3 {
				fmt.Fprintf(&b, "   again: %s", zzSay(zzSeek(f, from, unix.SEEK_HOLE)))
			}
			fmt.Fprintf(&b, "\n   map: %s\n   phys: %s\n", zzWalk(f, 0, size), zzPhys(f, max(z-8192, 0), end+8192))
			for _, d := range []time.Duration{time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second} {
				time.Sleep(d)
				fmt.Fprintf(&b, "   after %v: %s", d, zzSay(zzSeek(f, from, unix.SEEK_HOLE)))
			}
			_ = onFD(f, unix.Fsync)
			fmt.Fprintf(&b, "\n   after fsync: %s, blocks %d\n   map: %s\n   phys: %s\n", zzSay(zzSeek(f, from, unix.SEEK_HOLE)), zzBlocks(f), zzWalk(f, 0, size), zzPhys(f, max(z-8192, 0), end+8192))
			_, ferr := unix.FcntlInt(f.Fd(), unix.F_FULLFSYNC, 0)
			fmt.Fprintf(&b, "   after F_FULLFSYNC (%v): %s", ferr, zzSay(zzSeek(f, from, unix.SEEK_HOLE)))
			t.Log(b.String())
		}
	}
	return z, true
}

// TestZZGaps is TestUploadsBrokenOffAndResumed again and again.
func TestZZGaps(t *testing.T) {
	needMarks(t)
	needGaps(t)
	src := make([]byte, 5<<19)
	fill := rand.NewChaCha8([32]byte{})
	_, _ = fill.Read(src)
	zzGap = func(f *os.File, from, size int64) (int64, bool) { return zzProbe(t, f, from, size) }
	stop := time.Now().Add(4 * time.Minute)
	var wg sync.WaitGroup
	var n atomic.Uint64
	for range 6 {
		wg.Go(func() {
			for time.Now().Before(stop) {
				if err := zzOne(t, src, n.Add(1)-1); err != nil {
					t.Log(err)
				}
			}
		})
	}
	wg.Wait()
	t.Logf("%d sequences", n.Load())
	for _, c := range []struct {
		what string
		c    *zzCount
	}{{"at once", &zzPlain}, {"after fsync", &zzSynced}} {
		t.Logf("%s: %d crashes with a hole not found, %d found too early, %d without a whole block", c.what, c.c.missed.Load(), c.c.early.Load(), c.c.none.Load())
	}
	t.Logf("%d calls", zzCalls.Load())
}

func zzOne(t *testing.T, src []byte, seed uint64) error {
	r := rand.New(rand.NewPCG(seed%60, 0))
	dir, err := os.MkdirTemp("", "zz")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.bin")
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
	size := int64(8<<10 + r.IntN(57<<10))
	var open []*WriteHandle
	defer func() {
		for _, h := range open {
			_ = h.f.Close()
		}
	}()
	for end := ""; end != "well"; {
		have := int64(0)
		if fi, err := os.Stat(path); err == nil {
			have = fi.Size()
		}
		fl := put
		switch {
		case have == int64(len(src)) && end == "killed":
			end = "well"
			continue
		case end != "":
			fl = reput
		}
		h, err := s.OpenWrite("a.bin", fl)
		if errors.Is(err, ErrCutBack) && end != "cut" {
			end = "cut"
			continue
		}
		if err != nil {
			return fmt.Errorf("seed %d: after an upload that ended %q with %d bytes: %w", seed, end, have, err)
		}
		open = append(open, h)
		sent := have
		for end = "well"; sent < int64(len(src)) && end == "well"; {
			if r.IntN(2) == 0 {
				h.markDue.Store(0)
			}
			alone := 0
			if sent == have {
				alone = 1
			}
			var window []part
			for ; len(window) < 8 && sent < int64(len(src)); sent = window[len(window)-1].to {
				window = append(window, part{sent, min(sent+size, int64(len(src)))})
			}
			rest := window[alone:]
			r.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
			if r.IntN(12) == 0 && len(window) > 1 {
				window, end = window[:2+r.IntN(len(window)-1)], "killed"
			}
			for _, w := range window {
				if r.IntN(80) == 0 && end != "killed" {
					_, end = failWrite(t, h, string(src[w.from:w.to]), w.from, r.IntN(2)*r.IntN(int(w.to-w.from))), "failed"
				} else if _, err := h.WriteAt(src[w.from:w.to], w.from); err != nil && end != "failed" {
					return err
				}
			}
			if end == "well" && r.IntN(12) == 0 {
				end = "broken off"
			}
		}
		switch end {
		case "killed":
			s = as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload")
			continue
		case "failed":
			if r.IntN(2) == 0 {
				_ = h.truncate(sent)
			}
		}
		if err := h.Close(end == "broken off"); err != nil {
			return err
		}
		got := readFile(t, path)
		if len(got) > len(src) || got != string(src[:len(got)]) || end == "well" && len(got) != len(src) {
			return fmt.Errorf("seed %d: the %d bytes of an upload that ended %q are not those that were sent", seed, len(got), end)
		}
	}
	return nil
}

// TestZZSizes leaves out one of eight writes, and asks at once.
func TestZZSizes(t *testing.T) {
	src := make([]byte, 4<<20)
	fill := rand.NewChaCha8([32]byte{1})
	_, _ = fill.Read(src)
	dir := t.TempDir()
	type key struct {
		size, base int64
		synced     bool
	}
	type count struct{ holes, missed, early int }
	counts := map[key]*count{}
	var keys []key
	r := rand.New(rand.NewPCG(1, 2))
	stop := time.Now().Add(2 * time.Minute)
	shown := 0
	for i := 0; time.Now().Before(stop); i++ {
		for _, size := range []int64{4096, 8192, 11531, 16384, 32768, 65536, 261120} {
			for _, base := range []int64{0, 1 << 20, 1<<20 + 1234} {
				k := key{size, base, i%2 == 1}
				c := counts[k]
				if c == nil {
					c = &count{}
					counts[k] = c
					keys = append(keys, k)
				}
				path := filepath.Join(dir, "x")
				if err := os.WriteFile(path, src[:base], 0o600); err != nil {
					t.Fatal(err)
				}
				f, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				order := r.Perm(8)
				out := r.IntN(7) // the last one is always there
				for _, n := range order {
					if n == out {
						continue
					}
					off := base + int64(n)*size
					if _, err := f.WriteAt(src[off:off+size], off); err != nil {
						t.Fatal(err)
					}
				}
				g, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if k.synced {
					_ = onFD(g, unix.Fsync)
				}
				gap, err := zzSeek(g, base, unix.SEEK_HOLE)
				blocks := zzBlocks(g)
				z, end := zzZero(path, base, 4096)
				full := base + 8*size
				if z >= 0 {
					c.holes++
					switch {
					case err == nil && gap < z:
						c.early++
					case err != nil || gap > z:
						c.missed++
						if shown++; shown <= 12 {
							t.Logf("MISSED write of %d from %d, order %v without %d, fsync %v: hole %d-%d, says %s, blocks %d, again %s\n   map: %s\n   phys: %s", size, base, order, out, k.synced, z, end, zzSay(gap, err), blocks, zzSay(zzSeek(g, base, unix.SEEK_HOLE)), zzWalk(g, 0, full), zzPhys(g, max(z-8192, 0), end+8192))
						}
					}
				}
				_ = g.Close()
				_ = f.Close()
				_ = os.Remove(path)
			}
		}
	}
	for _, k := range keys {
		c := counts[k]
		t.Logf("writes of %6d from %7d, fsync %-5v: %5d with a hole, %4d not found, %4d too early", k.size, k.base, k.synced, c.holes, c.missed, c.early)
	}
}

// TestZZData: does SEEK_DATA jump over the next hole?
func TestZZData(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b := make([]byte, 1<<20)
	for i := range b {
		b[i] = 1
	}
	for _, off := range []int64{0, 1 << 20, 4 << 20, 8 << 20} {
		if _, err := f.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	for _, off := range []int64{0, 4096, 1 << 20, 3 << 19, 2 << 20, 3 << 20, 4 << 20, 9 << 19, 5 << 20, 8 << 20, 17 << 19} {
		t.Logf("at %8d: data at %s, hole at %s", off, zzSay(zzSeek(f, off, unix.SEEK_DATA)), zzSay(zzSeek(f, off, unix.SEEK_HOLE)))
	}
}
