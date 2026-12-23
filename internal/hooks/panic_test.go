// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"log/slog"
	"net/http"
	"strings"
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
