// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

func TestMayEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		silent, storing []string
		want            bool
	}{
		{"every disk answers", nil, nil, true},
		{"every disk answers, and one stores", nil, []string{"/a"}, true},
		{"one does not", []string{"/a"}, nil, false},
		{"one does not, which stores", []string{"/a"}, []string{"/a"}, false},
		{"one does not, and another stores", []string{"/a"}, []string{"/a", "/b"}, true},
	} {
		if got := mayEnd(tc.silent, tc.storing); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A stop waits for the connections it has closed while the disks answer, but
// not for ever, and gives them up once a disk does not. Before the end of the
// drain, and once they have ended, it gives nothing up.
func TestGiveUp(t *testing.T) {
	t.Parallel()
	const patience, drain = 5 * time.Second, 30 * time.Second
	for _, tc := range []struct {
		name string
		hung string        // the mount whose disk does not answer
		end  time.Duration // when the connections have ended, 0 for never
		want time.Duration // after the end of the drain; 0 for never
	}{
		{name: "every disk answers", want: storePatience},
		{name: "a disk does not", hung: "nas", want: patience},
		{name: "a disk does not, but the connections end", hung: "nas", end: drain + time.Second},
		{name: "the connections end during the drain", end: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			files(t, dir, map[string]string{"data/": "", "nas/": ""})
			var specs []vfs.MountSpec
			for _, name := range []string{"data", "nas"} {
				specs = append(specs, vfs.MountSpec{Name: name, Path: filepath.Join(dir, name), Options: vfs.DefaultMountOptions()})
			}
			table, err := vfs.Open(specs, vfs.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer table.Close()
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				r := &running{log: slog.New(testutil.NoPanics(t, nil)), disks: &config.Disks{Patience: patience, Look: func(path string) {
					if tc.hung != "" && filepath.Base(path) == tc.hung {
						<-answer
					}
				}}}
				r.inUse.Store(&inUse{tables: []*vfs.Table{table}})
				began := time.Now()
				drained, cancel := context.WithTimeout(t.Context(), drain)
				defer cancel()
				waiting, ended := context.WithCancel(t.Context())
				defer ended()
				if tc.end > 0 {
					time.AfterFunc(tc.end, ended)
				}
				select {
				case <-r.giveUp(waiting, drained):
					if got := time.Since(began) - drain; got != tc.want || tc.want == 0 {
						t.Errorf("given up %v after the drain, want %v", got, tc.want)
					}
				case <-time.After(time.Hour):
					if tc.want != 0 {
						t.Error("never given up")
					}
				}
				close(answer)
			})
		})
	}
}

func TestWaitAtMost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		end := make(chan struct{})
		wait := func(ctx context.Context, want bool, after time.Duration) {
			t.Helper()
			began := time.Now()
			if got := waitAtMost(ctx, &wg, 5*time.Second); got != want || time.Since(began) != after {
				t.Errorf("%v after %v, want %v after %v", got, time.Since(began), want, after)
			}
		}
		wait(t.Context(), true, 0)
		wg.Go(func() { <-end })
		wait(t.Context(), false, 5*time.Second)
		hurry, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		wait(hurry, false, time.Second+100*time.Millisecond)
		wait(hurry, false, 100*time.Millisecond) // hurried from the beginning
		time.AfterFunc(3*time.Second, func() { close(end) })
		wait(t.Context(), true, 3*time.Second)
		wait(hurry, true, 0)
	})
}
