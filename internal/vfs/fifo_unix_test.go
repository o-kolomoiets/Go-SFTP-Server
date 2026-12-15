// SPDX-License-Identifier: Apache-2.0

//go:build unix

package vfs

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFIFONotOpened(t *testing.T) {
	t.Parallel()

	s, base := fixture(t, ConflictOverwrite)
	mkfifo(t, filepath.Join(base, "share", "p"))
	done := make(chan error, 1)
	go func() {
		f, err := s.OpenRead("p")
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Errorf("OpenRead(fifo) error = %v, want ErrNotRegular", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO blocked")
	}
	if _, err := s.OpenWrite("p", put); !errors.Is(err, ErrNotRegular) {
		t.Errorf("OpenWrite(fifo) error = %v, want ErrNotRegular", err)
	}
}

// TestFIFONotOpenedAsDirectory: a FIFO where a request names a directory
// (a listing of it, or a name inside it) fails at once. Opening it would
// block until someone writes to the FIFO, and with it the session.
func TestFIFONotOpenedAsDirectory(t *testing.T) {
	t.Parallel()

	s, base := fixture(t, ConflictOverwrite)
	mkfifo(t, filepath.Join(base, "share", "p"))
	ops := []struct {
		name string
		op   func() error
	}{
		{"ReadDir", func() error {
			l, err := s.ReadDir("p")
			if l != nil {
				l.Close()
			}
			return err
		}},
		{"Rename into", func() error { _, err := s.Rename("a.txt", "p/x", false); return err }},
		{"posix-rename into", func() error { _, err := s.Rename("a.txt", "p/x", true); return err }},
		{"Rename out of", func() error { _, err := s.Rename("p/x", "b.txt", true); return err }},
		{"Remove inside", func() error { return s.Remove("p/x") }},
		{"Rmdir inside", func() error { return s.Rmdir("p/x") }},
		{"Rmdir", func() error { return s.Rmdir("p") }},
		{"Mkdir inside", func() error { return s.Mkdir("p/x") }},
		{"OpenWrite inside", func() error {
			h, err := s.OpenWrite("p/x", put)
			if h != nil {
				h.Close(true)
			}
			return err
		}},
	}
	for _, o := range ops {
		done := make(chan error, 1)
		go func() { done <- o.op() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: no error", o.name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: blocked on the FIFO", o.name)
		}
	}
}
