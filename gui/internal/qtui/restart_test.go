// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// restartingWith has w restart while partner is connected, and waits until the
// server that is to go takes no more connections: it has begun to stop.
func restartingWith(t *testing.T, w *Window, key string) (end func()) {
	t.Helper()
	end = connect(t, w, "partner", key)
	d := on(func() supervisor.Details { return w.shown })
	addr := net.JoinHostPort(gosftpdtest.Reachable(t, d.Host, d.Addresses), strconv.Itoa(d.Port))
	mainthread.Wait(func() { w.restart("") })
	dialer := net.Dialer{Timeout: time.Second}
	waitFor(t, "the server to stop", func() bool {
		c, err := dialer.DialContext(t.Context(), "tcp", addr)
		if err == nil {
			_ = c.Close()
		}
		return err != nil
	})
	return end
}

// A window closed during a restart stops sharing instead, says whom that
// waits for, and offers Stop now.
func TestCloseDuringRestart(t *testing.T) {
	for what, close := range map[string]func(t *testing.T, w *Window, key string){
		"before it stops the server": func(_ *testing.T, w *Window, _ string) {
			mainthread.Wait(func() { w.restart(""); w.win.Close() })
		},
		"while it waits": func(t *testing.T, w *Window, key string) {
			t.Helper()
			restartingWith(t, w, key)
			mainthread.Wait(func() {
				if s := w.status.Text(); s != "Restarting: waiting up to 30 s for partner to disconnect. Restart now ends their connections." {
					t.Errorf("status before: %q", s)
				}
				w.win.Close()
			})
			waitFor(t, "Stop now", func() bool { return w.state == stopping && w.stopNow.IsEnabled() })
			mainthread.Wait(func() {
				if s := w.status.Text(); s != "Closing: waiting up to 30 s for partner to disconnect. Stop now ends their connections." || w.restartNow.IsVisible() {
					t.Errorf("status %q, Restart now visible %v", s, w.restartNow.IsVisible())
				}
				w.stopNow.Click()
			})
		},
	} {
		t.Run(what, func(t *testing.T) {
			w, a, inbox := newWindow(t, Options{})
			key := share(t, w, inbox)
			quits := 0
			mainthread.Wait(func() { w.quit = func() { quits++ } })
			close(t, w, key)
			waitFor(t, "the quit", func() bool { return quits > 0 })
			if s := status(w); a.Sharing() || strings.HasPrefix(s, "Error: ") {
				t.Errorf("sharing %v, status %q", a.Sharing(), s)
			}
		})
	}
}

// A window closed while its server starts stops it again once it serves.
func TestCloseDuringStart(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, a := shared(t, inbox)
	quits := 0
	mainthread.Wait(func() {
		w.quit = func() { quits++ }
		w.start.Click()
		w.quitDone = true // closed once it is too late not to start it
	})
	waitFor(t, "the quit", func() bool { return quits > 0 })
	if a.Sharing() {
		t.Error("the server serves on")
	}
}

// A folder that goes away while the server stops to restart: the window
// says that sharing stopped, and once the folder is back, how to go on.
func TestRestartFails(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	end := restartingWith(t, w, share(t, w, inbox))
	rename(t, inbox, inbox+".away")
	end()
	settled(t, w, "the restart to fail", idle)
	if s := status(w); a.Sharing() || !strings.HasPrefix(s, "Error: The server stopped to restart and did not start again. The folder Inbox was not found") {
		t.Errorf("sharing %v, status %q", a.Sharing(), s)
	}
	rename(t, inbox+".away", inbox)
	look(t, w)
	if s := status(w); s != "The folder Inbox is there again. Press Start sharing to share these folders again." {
		t.Errorf("status with the folder back: %q", s)
	}
}

// An error stays on the screen: what waits for a restart then waits for
// Restart now, or for the next change.
func TestErrorHoldsRestart(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	end := connect(t, w, "partner", share(t, w, inbox))
	pid := on(func() int { return w.shown.PID })
	needsRestart(t, a)
	access := func(perm string) { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": perm}) }
	mainthread.Wait(func() { access("full") })
	settled(t, w, "partner's access", sharing)
	mainthread.Wait(func() {
		if len(w.serves.pending) == 0 {
			t.Error("nothing waits for a restart")
		}
		w.AddFolder(inbox + "/{user}") // refused before gosftpd is asked
	})
	refusal := status(w)
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 })
	mainthread.Wait(func() {
		w.tick()
		if s := w.status.Text(); !strings.HasPrefix(s, "Error: ") || s != refusal || w.state != sharing {
			t.Errorf("state %d, status %q", w.state, s)
		}
		if got := w.waiting.Text(); !strings.HasSuffix(got, "Press Restart now to have it do so.") || !w.restartNow.IsVisible() {
			t.Errorf("waiting: %q, Restart now visible %v", got, w.restartNow.IsVisible())
		}
		access("upload")
	})
	waitFor(t, "the restart after the next change", func() bool { return w.state == sharing && w.shown.PID != pid })
}

// gosftpd reads its configuration again by itself once a disk that did not
// answer does. What waits for a restart then, the window takes up as after a
// change.
func TestRestartWithoutChange(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	end := connect(t, w, "partner", share(t, w, inbox))
	pid := on(func() int { return w.shown.PID })
	log, err := os.OpenFile(a.G.Layout.AuditLog(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if _, err := log.WriteString(`{"event":"server.reload","result":"ok","restart_required":"mounts.Inbox.path","trigger":"disk"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the window to say what waits", func() bool {
		return strings.HasPrefix(w.waiting.Text(), "The server has to start again to share the folder Inbox. It does so by itself once nobody is connected.") && w.restartNow.IsVisible()
	})
	end()
	waitFor(t, "the restart", func() bool { return w.state == sharing && w.shown.PID != pid && w.waiting.Text() == "" })
}

// needsRestart changes a setting by hand that gosftpd takes up only when it
// starts again.
func needsRestart(t *testing.T, a *app.App) {
	t.Helper()
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "host_key_auto_generate = true", "host_key_auto_generate = false", 1)
	})
}

// Whoever connected while a change ran, or since the last look at the log,
// counts: they are not cut off by a restart, and keep the access they had.
func TestConnectedDuringChange(t *testing.T) {
	w, a, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	pid := on(func() int { return w.shown.PID })
	mainthread.Wait(w.poll.Stop) // no look at the log but those of the change
	session := func() {
		d := on(func() supervisor.Details { return w.shown })
		gosftpdtest.Session(t, gosftpdtest.Reachable(t, d.Host, d.Addresses), d.Port, d.KnownHosts, "partner", key)
		waitFor(t, "partner in the log", func() bool { s, _ := a.Poll(); return len(s) > 0 })
	}
	needsRestart(t, a)
	mainthread.Wait(func() {
		w.do(change{done: "Read again.", run: func(ctx context.Context, _ app.Current) (app.Change, error) {
			c, err := a.Recheck(ctx)
			session()
			return c, err
		}})
	})
	settled(t, w, "the change", sharing)
	mainthread.Wait(func() {
		if !strings.Contains(w.waiting.Text(), "partner is connected now") || w.shown.PID != pid {
			t.Errorf("waiting: %q, restarted %v", w.waiting.Text(), w.shown.PID != pid)
		}
	})
}

// Who turns out to be connected only once a restart or a stop has begun is
// named as one that it waits for.
func TestWaitsForLatecomer(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	key := share(t, w, inbox)
	for _, tc := range []struct {
		press func()
		want  string
		after state
	}{
		{func() { w.restart("") }, "Restarting: waiting up to 30 s for partner to disconnect. Restart now ends their connections.", sharing},
		{w.stopClicked, "Stopping: waiting up to 30 s for partner to disconnect. Stop now ends their connections.", idle},
	} {
		end := connect(t, w, "partner", key)
		mainthread.Wait(func() {
			w.who = nil // the log came late
			tc.press()
			if s := w.status.Text(); strings.Contains(s, "partner") {
				t.Errorf("at first: %q", s)
			}
		})
		waitFor(t, tc.want, func() bool { return w.status.Text() == tc.want })
		end()
		settled(t, w, "the end of it", tc.after)
	}
}

// Restart now, pressed twice with the keyboard, does not stop sharing: the
// focus never moves on to Stop sharing.
func TestRestartNowFocus(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	end := connect(t, w, "partner", share(t, w, inbox))
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "read"}) })
	settled(t, w, "partner's access", sharing)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		w.restartNow.SetFocus()
		w.restartNow.Click()
	})
	waitFor(t, "the restart to wait", func() bool { return w.state == restarting && same(w.win.FocusWidget(), w.restartNow.QWidget) })
	end()
	settled(t, w, "the restart", sharing)
	mainthread.Wait(func() {
		if f := w.win.FocusWidget(); !same(f, w.status.QWidget) {
			t.Errorf("the focus is on Stop sharing: %v, or elsewhere than on the status", same(f, w.stop.QWidget))
		}
	})
}
