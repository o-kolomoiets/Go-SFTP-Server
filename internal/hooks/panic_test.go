// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
)

// A panic fails the event whose delivery panicked, and the hook goes on with
// the next one.
func TestPanicFailsTheEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := obs.NewMetrics("test")
		var logs logBuf
		log := slog.New(slog.NewTextHandler(&logs, nil))
		ft := &fakeTransport{fn: func(n int, _ *http.Request) (*http.Response, error) {
			if n%2 == 1 {
				panic("test")
			}
			return reply(http.StatusNoContent), nil
		}}
		d := New(Options{Log: log, Metrics: m, Transport: ft})
		d.Update([]Spec{webhookSpec("notify")}) // with one worker
		const events = 10
		for range events {
			d.Notify(upload("alice", "/report.pdf"))
		}
		synctest.Wait()
		for series, want := range map[string]float64{
			"gosftpd_panics_total": events / 2,
			`gosftpd_hook_deliveries_total{result="failed",type="webhook"}`: events / 2,
			`gosftpd_hook_deliveries_total{result="ok",type="webhook"}`:     events / 2,
		} {
			if got := value(m, series); got != want {
				t.Errorf("%s = %v, want %v", series, got, want)
			}
		}
		if n := d.QueueLength(); n != 0 {
			t.Errorf("%d events still counted as being delivered", n)
		}
		if n := strings.Count(logs.String(), `msg="hook failed" hook=notify event=fs.upload user=alice path=/report.pdf reason="internal error"`); n != events/2 {
			t.Errorf("%d reports of a panic, want %d:\n%s", n, events/2, logs.String())
		}
		d.Close(time.Now().Add(time.Second))
	})
}

// trapLog panics once, at a record with this message, and drops the others.
type trapLog struct {
	slog.Handler // slog.DiscardHandler
	msg          string
	sprung       *atomic.Bool
}

func (trapLog) Enabled(context.Context, slog.Level) bool { return true }

func (h trapLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.msg && h.sprung.CompareAndSwap(false, true) {
		panic("test")
	}
	return nil
}

// An Update that panics while it reports has changed the hooks all the same:
// the next one works, and so do the hooks.
func TestUpdateAfterPanic(t *testing.T) {
	t.Parallel()

	pdf := webhookSpec("notify")
	pdf.Glob = []string{"*.pdf"}
	for msg, next := range map[string][]Spec{
		"hook changed: pending events dropped": {pdf},
		"hook removed: pending events dropped": {webhookSpec("other")},
	} {
		t.Run(msg, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				ft := &fakeTransport{fn: func(int, *http.Request) (*http.Response, error) {
					<-release
					return reply(http.StatusNoContent), nil
				}}
				var sprung atomic.Bool
				d := New(Options{Log: slog.New(trapLog{slog.DiscardHandler, msg, &sprung}), Transport: ft})
				d.Update([]Spec{webhookSpec("notify"), webhookSpec("gone")})
				d.Notify(upload("alice", "/held.pdf"))
				synctest.Wait()
				d.Notify(upload("alice", "/dropped.txt"))
				for range 2 {
					func() {
						defer func() { _ = recover() }()
						d.Update(next)
					}()
				}
				if !sprung.Load() {
					t.Error("nothing panicked")
				}
				d.Update(next)
				if got := *d.set.Load(); len(got) != 1 || got[0].name != next[0].Name {
					t.Errorf("the hooks in use are not the new ones: %v", got)
				}
				close(release)
				d.Notify(upload("alice", "/new.pdf"))
				synctest.Wait()
				if n := ft.count(); n != 3 {
					t.Errorf("%d deliveries, want two of /held.pdf and one of /new.pdf", n)
				}
				d.Close(time.Now().Add(time.Second))
			})
		})
	}
}
