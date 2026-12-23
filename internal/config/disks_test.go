// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// slowDisk is a disk whose looks take as long as they are told when they
// begin.
type slowDisk struct {
	mu    sync.Mutex
	takes time.Duration
	hangs chan struct{} // closed when what hangs answers; nil: it does not hang
	looks int
}

func (s *slowDisk) look() {
	s.mu.Lock()
	takes, hangs := s.takes, s.hangs
	s.looks++
	s.mu.Unlock()
	if hangs != nil {
		<-hangs
	}
	time.Sleep(takes)
}

func (s *slowDisk) looked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.looks
}

// answersIn has the looks from now on take d.
func (s *slowDisk) answersIn(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takes, s.hangs = d, nil
}

// hang has the looks from now on wait until back is called.
func (s *slowDisk) hang() (back func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hangs := make(chan struct{})
	s.takes, s.hangs = 0, hangs
	return func() {
		s.answersIn(0)
		close(hangs)
	}
}

// A disk that does not answer is named after Patience, and at once when it is
// asked again soon after; the others are not affected.
func TestDisks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const (
			s        = time.Second
			patience = 5 * s
		)
		nas := filepath.FromSlash("/nas")
		homes := filepath.Join(nas, "{user}")
		disk := &slowDisk{}
		d := &Disks{Patience: patience, Look: func(dir string) {
			if dir == nas {
				disk.look()
			}
		}}
		looked := 0
		// asked asks the disks of three paths, of which nas is silent or
		// not, and compares how long that took. again says that nas is
		// looked at once more, not only waited for.
		asked := func(silent, again bool, took time.Duration) {
			t.Helper()
			start := time.Now()
			got := d.Silent([]string{"/srv/a", homes, "/srv/b"})
			if silent != slices.Equal(got, []string{homes}) || !silent && len(got) > 0 {
				t.Errorf("silent: %q, want %v", got, silent)
			}
			if got := time.Since(start); got != took {
				t.Errorf("asking took %v, want %v", got, took)
			}
			synctest.Wait()
			if again {
				looked++
			}
			if n := disk.looked(); n != looked {
				t.Errorf("looked at %d times so far, want %d", n, looked)
				looked = n
			}
		}
		answered := func() bool {
			synctest.Wait()
			select {
			case <-d.Answer(nas):
				return true
			default:
				return false
			}
		}

		asked(false, true, 0)
		back := disk.hang()
		asked(true, true, patience)
		if answered() {
			t.Error("the disk answered")
		}
		// Later it is asked again, for a second: another disk may be there.
		backToo := disk.hang()
		asked(true, true, s)
		asked(true, false, 0)
		time.Sleep(patience)
		disk.answersIn(0)
		asked(false, true, 0)
		if !answered() {
			t.Error("the other disk did not answer")
		}
		// The first two looks, which return only now, say nothing of it.
		back()
		backToo()
		synctest.Wait()
		back = disk.hang()
		asked(true, true, patience)
		time.Sleep(20 * s)
		back()
		if !answered() {
			t.Error("the disk did not answer")
		}

		// After it was late it gets twice the time it took, up to three
		// times the usual.
		back = disk.hang()
		asked(true, true, 3*patience)
		back()
		synctest.Wait()
		for _, late := range []time.Duration{6 * s, 11 * s, 14 * s} {
			disk.answersIn(late)
			asked(false, true, late)
		}
		disk.answersIn(0)
		asked(false, true, 0)
		disk.answersIn(6 * s) // it is not known as slow any more
		asked(true, true, patience)
		time.Sleep(s)
		if !answered() {
			t.Error("the disk did not answer after 6 s")
		}

		// Only so many looks wait at a time.
		back = disk.hang()
		before := disk.looked()
		for range 2 * maxLooks {
			d.Silent([]string{nas})
			time.Sleep(time.Minute)
		}
		if got := disk.looked() - before; got != maxLooks {
			t.Errorf("%d looks wait, want %d", got, maxLooks)
		}
		back()
		synctest.Wait()
		looked = disk.looked()
		asked(false, true, 0)
		if len(d.dirs) != 0 {
			t.Errorf("%d directories are still known", len(d.dirs))
		}
	})
	if got := (*Disks)(nil).Silent([]string{"/srv"}); got != nil {
		t.Errorf("no disks: %q", got)
	}
}

// Nothing looks at a mount whose disk does not answer: a start refuses it,
// and a reload leaves it to the mount table. A file that gosftpd trusts must
// not lie in it all the same.
func TestCheckSilentMount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key := filepath.Join(dir, "etc", "key")
	if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Whoever looked at it would find that it covers the key.
	nas := filepath.Join(dir, "nas")
	if err := os.Symlink(filepath.Dir(key), nas); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	c := Default()
	c.Server.HostKeys = []string{key}
	c.Mounts = map[string]*Mount{"nas": {Path: filepath.Join(nas, "{user}")}}
	silent := c.MountPaths()

	_, _, err := c.checkFS(false, nil, silent)
	if want := "mounts.nas.path: " + nas + " does not answer: "; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "covers") {
		t.Errorf("at the start: %v, want %q", err, want)
	}
	live := []LiveMount{{Name: "old", Path: nas}}
	if warns, unavailable, err := c.CheckFSReload(live, append(silent, nas)); err != nil || len(warns)+len(unavailable) != 0 {
		t.Errorf("at a reload: %v, warnings %q, unavailable %q", err, warns, unavailable)
	}
	c.Server.HostKeys = []string{filepath.Join(nas, "key")}
	if _, _, err := c.CheckFSReload(live, append(silent, nas)); err == nil || strings.Count(err.Error(), "covers the host key") != 2 {
		t.Errorf("with the host key in it: %v", err)
	}
}
