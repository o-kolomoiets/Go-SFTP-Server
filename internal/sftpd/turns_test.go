// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// Whatever the order in which pkg/sftp's goroutines come to write, the writes
// are carried out in the order in which the gate passed them on.
func TestTurns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var tt turns
		for round := range 3 { // the later ones use the turns of the first again
			offsets := []int64{0, 10, 20, 20, 5, 30, 1 << 40}
			for _, off := range offsets {
				tt.add(off)
			}
			var ran []int64
			for i, off := range slices.Backward(offsets) {
				go func() {
					n := tt.wait(off)
					ran = append(ran, off)
					tt.over(n)
				}()
				synctest.Wait()
				if i > 0 && len(ran) > 0 {
					t.Fatalf("round %d: the write %d ran before the first", round, i)
				}
			}
			if !slices.Equal(ran, offsets) {
				t.Errorf("round %d: the writes ran at %v, want %v", round, ran, offsets)
			}
			if len(tt.queue) != 0 || len(tt.spare) != len(offsets) {
				t.Errorf("round %d: %d turns are left and %d to use again, want 0 and %d", round, len(tt.queue), len(tt.spare), len(offsets))
			}
		}
		// Those without a turn do not wait.
		tt.add(0)
		tt.over(tt.wait(1))
		(*turns)(nil).over((*turns)(nil).wait(0))
		if len(tt.queue) != 1 {
			t.Errorf("%d turns, want the one that nobody took", len(tt.queue))
		}
	})
}

// Once the turns are stopped, no write waits for one that will not end.
func TestTurnsStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tt := &newUpload().turns
		var over atomic.Int32
		write := func(off int64) {
			tt.over(tt.wait(off))
			over.Add(1)
		}
		for off := range int64(4) {
			tt.add(off)
		}
		tt.wait(0) // and is never over
		go write(1)
		go write(2)
		synctest.Wait()
		if over.Load() != 0 {
			t.Fatal("they did not wait")
		}
		tt.stop()
		tt.stop()
		(*turns)(nil).stop()
		tt.add(4)
		for _, off := range []int64{4, 3, 0} {
			go write(off)
		}
		synctest.Wait()
		if over.Load() != 5 {
			t.Errorf("%d writes are over, want 5", over.Load())
		}
	})
}

// The gate gives a turn to every WRITE that pkg/sftp passes to an upload, and
// to nothing else: one that no write takes would hold up all later ones.
func TestGateGivesTurns(t *testing.T) {
	t.Parallel()
	g := NewGate(rwc{bytes.NewReader(nil), io.Discard})
	pass := func(p, answer []byte) {
		t.Helper()
		if err := g.admit(p); err != nil {
			t.Fatal(err)
		}
		if _, err := g.Write(answer); err != nil {
			t.Fatal(err)
		}
	}
	status := pkt(fxpStatus, uint32(1), uint32(0), "", "")
	pass(pkt(fxpOpen, uint32(1), "a", uint32(2|8), uint32(0)), pkt(fxpHandle, uint32(1), "1"))
	first := g.writes()
	pass(pkt(fxpOpen, uint32(1), "b", uint32(1), uint32(0)), pkt(fxpHandle, uint32(1), "2")) // a download
	pass(pkt(fxpOpen, uint32(1), "c", uint32(2|8), uint32(0)), pkt(fxpHandle, uint32(1), "3"))
	second := g.writes()
	for _, p := range [][]byte{
		pkt(fxpWrite, uint32(1), "1", uint64(7), "abc"),
		pkt(fxpWrite, uint32(1), "3", uint64(1), "x"),
		pkt(fxpWrite, uint32(1), "2", uint64(2), "x"), // of the download
		pkt(fxpWrite, uint32(1), "4", uint64(3), "x"), // of nothing
		pkt(fxpWrite, uint32(1), "1", uint64(10), ""),
		pkt(fxpWrite, uint32(1), "1", uint64(4))[:20], // cut off
		pkt(fxpRead, uint32(1), "1", uint64(5), uint32(1)),
		pkt(fxpFstat, uint32(1), "1"),
		pkt(fxpWrite, uint32(1), "1", ^uint64(0), "x"),
		pkt(fxpWrite, uint32(1), "1", uint64(0), "x"),
		pkt(fxpClose, uint32(1), "3"),
		pkt(fxpWrite, uint32(1), "3", uint64(6), "x"),
	} {
		pass(p, status)
	}
	for name, tt := range map[string]struct {
		turns *turns
		want  []int64
	}{"the first upload": {first, []int64{7, 10, -1, 0}}, "the second": {second, []int64{1}}} {
		var got []int64
		for _, n := range tt.turns.queue {
			got = append(got, n.off)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s has turns for writes at %v, want %v", name, got, tt.want)
		}
	}
}

// A write waits for its turn before it does anything, and a panic in one does
// not hold up the next.
func TestWritesWaitForTheirTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, _ := brokenSession()
		w := &writer{h: h, turns: new(turns)}
		w.turns.add(0)
		w.turns.add(1)
		var over atomic.Int32
		for _, off := range []int64{1, 0} {
			go func() {
				_, _ = w.WriteAt([]byte("x"), off)
				over.Add(1)
			}()
			synctest.Wait()
			if off == 1 && (over.Load() > 0 || h.broken()) {
				t.Error("the second write did not wait for the first")
			}
		}
		if over.Load() != 2 || !h.broken() {
			t.Errorf("%d writes are over, want 2, of which the first panicked", over.Load())
		}
	})
}

// A panic in the turns ends the session as any other does, and holds up none
// of the writes that wait.
func TestPanicInTheTurns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		share := t.TempDir()
		h, _ := panicky(t, share, vfs.DefaultMountOptions(), io.Discard)
		put, err := h.Filewrite(&sftp.Request{Method: "Put", Filepath: "/a.txt", Flags: writeCreat})
		if err != nil {
			t.Fatal(err)
		}
		w := put.(*writer)
		w.turns = &newUpload().turns
		write := func(off int64) error { _, err := w.WriteAt([]byte("x"), off); return err }
		for off := range int64(4) {
			w.turns.add(off)
		}
		if err := write(0); err != nil {
			t.Fatal(err)
		}
		waits := make(chan error, 1)
		go func() { waits <- write(3) }()
		synctest.Wait()
		w.turns.queue[1].come = make(chan struct{})
		close(w.turns.queue[1].come) // so that nobody can pass on this turn
		if err := write(1); !errors.Is(err, errInternal) {
			t.Errorf("the write after which the turns panicked: %v, want %v", err, errInternal)
		}
		synctest.Wait()
		select {
		case err := <-waits:
			if !errors.Is(err, errInternal) {
				t.Errorf("the write that waited: %v, want %v", err, errInternal)
			}
		default:
			t.Fatal("a write still waits")
		}
		if err := write(2); !errors.Is(err, errInternal) || !h.broken() {
			t.Errorf("a later write: %v, want %v", err, errInternal)
		}
		if err := w.Close(); !errors.Is(err, errInternal) {
			t.Errorf("Close: %v, want %v", err, errInternal)
		}
		if got, err := os.ReadFile(filepath.Join(share, "a.txt")); err != nil || string(got) != "xx" {
			t.Errorf("the file has %q, %v; want what the first two writes sent", got, err)
		}
	})
}

// An upload waits for the turns that the gate gives its own writes.
func TestUploadsTakeTheGatesTurns(t *testing.T) {
	t.Parallel()
	h, _ := panicky(t, t.TempDir(), vfs.DefaultMountOptions(), io.Discard)
	c := dial(h)
	defer func() { _ = c.close(t) }()
	for _, p := range [][]byte{
		pkt(fxpInit, uint32(3)),
		pkt(fxpOpen, uint32(1), "1", uint32(writeCreat), uint32(0)),
		pkt(fxpOpen, uint32(2), "2", uint32(writeCreat), uint32(0)),
	} {
		if _, err := c.w.Write(p); err != nil {
			t.Fatal(err)
		}
		if _, err := readAnswer(c.answers); err != nil {
			t.Fatal(err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for f := range h.open {
		w, ok := f.(*writer)
		if !ok {
			t.Fatalf("a %T is open", f)
		}
		// pkg/sftp counts the handles from 1, and the files have their names.
		if up := h.gate.uploads[w.requested[1:]]; up == nil || w.turns != &up.turns {
			t.Errorf("the upload of %s waits for other turns than those of its writes", w.requested)
		}
	}
	if len(h.open) != 2 {
		t.Errorf("%d uploads are open, want 2", len(h.open))
	}
}
