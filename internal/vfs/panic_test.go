// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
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
	atOnce := func(h *WriteHandle) { h.v = new(view) }
	last := func(h *WriteHandle) { h.s.t.now = func() time.Time { panic("test") } } // once the file is closed
	for name, tt := range map[string]struct {
		atomic, aborted bool
		spoil           func(h *WriteHandle)
	}{
		"in place":             {false, false, file},
		"in place, broken off": {false, true, file},
		"atomic":               {true, false, file},
		"at once":              {false, false, atOnce},
		"atomic, at once":      {true, false, atOnce},
		"at last":              {false, false, last},
		"atomic, at last":      {true, false, last},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !strings.HasSuffix(name, "at last") {
				testutil.NeedMemoryFaults(t)
			}
			opts := DefaultMountOptions()
			opts.OnConflict, opts.AtomicUploads = ConflictOverwrite, tt.atomic
			tbl := inbox(t, t.TempDir(), opts)
			s := as(t, tbl, "alice", "full")
			h, err := s.OpenWrite("a.bin", put)
			if err != nil {
				t.Fatal(err)
			}
			f, now := h.f, tbl.now
			defer f.Close()
			tt.spoil(h)
			panics(t, func() { _ = h.Close(tt.aborted) })
			tbl.now = now
			isFree(t, tbl)
			if h.f == f && !isClosed(f) {
				t.Error("the file is still open")
			}
			if (name == "in place" || name == "at last") && len(s.writers) != 0 {
				t.Error("the session counts the upload as open")
			}
			piece(t, as(t, tbl, "bob", "full"), "a.bin", "piece")
		})
	}
}

// The end of a session closes the uploads that a panic left open.
func TestSessionClosesUploads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	h, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	still, err := other.OpenWrite("b.bin", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("piece"), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !isClosed(h.f) {
		t.Error("the upload's file is still open")
	}
	if fi, err := os.Stat(filepath.Join(dir, "a.bin")); err != nil || other.arrived(h.v, h.rel, fi) {
		t.Errorf("the upload counts as complete: %v", err)
	}
	if err := still.Close(false); err != nil {
		t.Errorf("the upload of another session: %v", err)
	}
	isFree(t, tbl)
}

// A write that panics gives up its turn for a large growth.
func TestLargeGrowthPanics(t *testing.T) {
	t.Parallel()
	testutil.NeedMemoryFaults(t)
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
// yet, and does not become that upload's. A file that was there before is
// busy.
func TestNewFileIsNotBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	s, bob := as(t, tbl, "alice", "full"), as(t, tbl, "bob", "full")
	ending, err := s.OpenWrite("a.bin", put)
	if err != nil {
		t.Fatal(err)
	}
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

	ended := make(chan error, 1)
	func() {
		tbl.umu.Lock() // which the end needs once the file is closed
		defer tbl.umu.Unlock()
		go func() { ended <- ending.Close(false) }()
		for start := time.Now(); !ending.closed.Load(); time.Sleep(time.Millisecond) {
			if time.Since(start) > 20*time.Second {
				t.Fatal("the end of the upload does not say that it closes the file")
			}
		}
		if _, _, err := s.resumed(ending.v, &WriteHandle{rel: "a.bin", f: open()}, true); !errors.Is(err, ErrBusy) {
			t.Errorf("a file whose upload is ending: %v, want ErrBusy", err)
		}
		h, err := bob.reservedHandle(bob.views[0], "a.bin", open(), ConflictNone)
		if err != nil {
			t.Fatalf("a new file with the number of one that is gone: %v", err)
		}
		defer h.giveBack()
		if s.uploading(ending.v, h.ino) {
			t.Error("the new file counts as the one that alice has open")
		}
	}()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "a.bin")); err != nil || s.arrived(ending.v, "a.bin", fi) {
		t.Errorf("the new file counts as the one that alice uploaded: %v", err)
	}
}

// Until the upload that made a file has claimed it, another one can open it,
// write it and be done. The first would write over that.
func TestNewFileIsWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := DefaultMountOptions()
	opts.OnConflict = ConflictOverwrite
	tbl := inbox(t, dir, opts)
	s := as(t, tbl, "alice", "full")
	f, err := os.OpenFile(filepath.Join(dir, "a.bin"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	piece(t, as(t, tbl, "bob", "full"), "a.bin", "piece")
	if _, err := s.reservedHandle(s.views[0], "a.bin", f, ConflictNone); !errors.Is(err, ErrBusy) {
		t.Errorf("a file that another upload wrote meanwhile: %v, want ErrBusy", err)
	}
	if !isClosed(f) {
		t.Error("the file is still open")
	}
	isFree(t, tbl)
}
