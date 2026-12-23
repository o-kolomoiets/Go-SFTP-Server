// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// What a panic must not leave behind (ADR 0016): a file that stays busy, or a
// lock that stays held.

// panics calls f, which has to panic.
func panics(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	f()
}

// isFree checks that no upload is counted as open or being closed.
func isFree(t *testing.T, tbl *Table) {
	t.Helper()
	tbl.wmu.Lock()
	defer tbl.wmu.Unlock()
	if len(tbl.writing) != 0 || len(tbl.storing) != 0 {
		t.Errorf("%d uploads have a file open, %v are closed", len(tbl.writing), tbl.storing)
	}
}

// isClosed tells whether f was closed before; it is closed now. Only a second
// Close says so in the same way on every system: Stat does not on Windows.
func isClosed(f *os.File) bool { return errors.Is(f.Close(), os.ErrClosed) }

func TestClosePanics(t *testing.T) {
	t.Parallel()
	file := func(h *WriteHandle) { h.f = new(os.File) } // whose methods panic
	for name, tt := range map[string]struct {
		atomic, aborted bool
		spoil           func(h *WriteHandle)
	}{
		"in place":             {false, false, file},
		"in place, broken off": {false, true, file},
		"atomic":               {true, false, file},
		"at once":              {false, false, func(h *WriteHandle) { h.v = new(view) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := DefaultMountOptions()
			opts.OnConflict, opts.AtomicUploads = ConflictOverwrite, tt.atomic
			tbl := inbox(t, t.TempDir(), opts)
			s := as(t, tbl, "alice", "full")
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			f := h.f
			defer f.Close()
			tt.spoil(h)
			panics(t, func() { _ = h.Close(tt.aborted) })
			isFree(t, tbl)
			if h.f == f && !isClosed(f) {
				t.Error("the file is still open")
			}
			if name == "in place" && len(s.writers) != 0 {
				t.Error("the session counts the upload as open")
			}
			piece(t, as(t, tbl, "bob", "full"), "a.bin", "piece")
		})
	}
}

// The end of a session closes the uploads that a panic left open.
func TestSessionClosesUploads(t *testing.T) {
	t.Parallel()
	tbl := inbox(t, t.TempDir(), DefaultMountOptions())
	s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	still, err := other.OpenWrite("b.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !isClosed(h.f) {
		t.Error("the upload's file is still open")
	}
	if err := still.Close(false); err != nil {
		t.Errorf("the upload of another session: %v", err)
	}
	isFree(t, tbl)
}

// A write that panics gives up its turn for a large growth.
func TestLargeGrowthPanics(t *testing.T) {
	t.Parallel()
	s, _ := freeSpaceFixture(t, func(*MountOptions) {})
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	f := h.f
	h.f = new(os.File)
	panics(t, func() { _, _ = h.WriteAt(make([]byte, freeCheckBytes), 0) })
	if !h.space.growing.TryLock() {
		t.Fatal("every other large growth waits for ever")
	}
	h.space.growing.Unlock()
	h.f = f
	if err := h.Close(true); err != nil {
		t.Error(err)
	}
}

// The inode number of a file that is gone can be that of the next new one,
// which is not busy although the end of the upload to the old one is not over
// yet. A file that was there before is.
func TestNewFileIsNotBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	ending, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	defer ending.Close(false)
	open := func() *os.File {
		f, err := os.OpenFile(filepath.Join(dir, "a.bin"), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if _, err := s.reservedHandle(ending.v, "a.bin", open(), ConflictNone); !errors.Is(err, ErrBusy) {
		t.Errorf("a new file with the number of one that is being written: %v, want ErrBusy", err)
	}
	ending.closed.Store(true)
	if _, _, err := s.resumed(ending.v, &WriteHandle{rel: "a.bin", f: open()}, true); !errors.Is(err, ErrBusy) {
		t.Errorf("a file whose upload is ending: %v, want ErrBusy", err)
	}
	h, err := s.reservedHandle(ending.v, "a.bin", open(), ConflictNone)
	if err != nil {
		t.Fatalf("a new file with the number of one that is gone: %v", err)
	}
	h.giveBack()
}
