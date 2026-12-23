// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A disk that does not answer is named after Patience, at once when it is
// asked again, and holds up one goroutine; the others are not affected.
func TestDisks(t *testing.T) {
	t.Parallel()
	nas := filepath.FromSlash("/nas")
	homes := filepath.Join(nas, "{user}")
	looks := make(chan (<-chan struct{}), 1)
	d := &Disks{Patience: 50 * time.Millisecond, Look: func(dir string) {
		if dir == nas {
			<-<-looks // blocks for ever when asked more often than expected
		}
	}}
	silent := func(paths ...string) []string {
		t.Helper()
		start := time.Now()
		defer func() {
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("asking %q took %v", paths, took)
			}
		}()
		return d.Silent(paths)
	}
	for range 2 { // it may stop answering again
		back := make(chan struct{})
		looks <- back
		if got := silent("/srv/a", homes, "/srv/b"); !slices.Equal(got, []string{homes}) {
			t.Fatalf("silent: %q", got)
		}
		d.mu.Lock()
		q := d.asked[nas]
		if since := time.Since(q.since); since < 50*time.Millisecond {
			t.Errorf("given up on after %v", since)
		}
		d.asked[nas] = question{since: time.Now().Add(-time.Hour), answer: q.answer}
		d.mu.Unlock()
		d.Patience = time.Minute
		if got := silent(nas); !slices.Equal(got, []string{nas}) {
			t.Fatalf("silent when asked again: %q", got)
		}
		d.Patience = 50 * time.Millisecond
		answer := d.Answer(nas)
		select {
		case <-answer:
			t.Error("the disk answered")
		default:
		}
		close(back)
		<-answer
	}
	back := make(chan struct{})
	close(back)
	looks <- back
	d.Patience = time.Minute
	if got := silent(nas); len(got) != 0 {
		t.Errorf("silent once it is back: %q", got)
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
