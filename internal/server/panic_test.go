// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// trap is an audit output that panics, once armed, at the next event of a
// name, and works again after that.
type trap struct {
	syncBuffer
	event  atomic.Pointer[string]
	sprung atomic.Int32
}

func (p *trap) arm(event string) {
	text := `"event":"` + event + `"`
	p.event.Store(&text)
}

func (p *trap) Write(b []byte) (int, error) {
	if s := p.event.Load(); s != nil && bytes.Contains(b, []byte(*s)) && p.event.CompareAndSwap(s, nil) {
		p.sprung.Add(1)
		panic("test")
	}
	return p.syncBuffer.Write(b)
}

type trapEnv struct {
	*env
	trap *trap
	al   *audit.Logger
	log  *syncBuffer
	m    *obs.Metrics
}

func startTrap(t *testing.T, tweak func(*Config)) *trapEnv {
	t.Helper()
	e := &trapEnv{trap: &trap{}, log: &syncBuffer{}, m: obs.NewMetrics("test")}
	e.env = startWith(t, startOpts{policy: vfs.ConflictRename, panics: true, tweak: func(c *Config) {
		e.al = mustAudit(t, e.trap, []string{
			audit.CategoryConn, audit.CategoryAuth, audit.CategorySession, audit.CategoryTransfer, audit.CategoryModify, audit.CategoryDenied,
			audit.CategoryList, audit.CategoryStat,
		})
		c.Audit = e.al
		c.Log = slog.New(slog.NewTextHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		c.Metrics = e.m
		tweak(c)
	}})
	return e
}

func (e *trapEnv) panics() float64 {
	v, _ := e.m.Value("gosftpd_panics_total")
	return v
}

// connect logs in as alice.
func (e *trapEnv) connect(t *testing.T) *ssh.Client {
	t.Helper()
	conn, err := e.dial(t, e.userKey)
	if err != nil {
		t.Fatalf("a login after a panic elsewhere: %v\n%s", err, e.log)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// session starts an SFTP session of conn. The channel gets its exit status
// when it ends.
func session(t *testing.T, conn *ssh.Client) (*sftp.Client, <-chan uint32) {
	t.Helper()
	var (
		ch   ssh.Channel
		reqs <-chan *ssh.Request
	)
	// The place of a session that ended is free a moment after its client
	// hears of that.
	waitFor(t, func() bool {
		var (
			err  error
			full *ssh.OpenChannelError
		)
		if ch, reqs, err = conn.OpenChannel("session", nil); err != nil && !errors.As(err, &full) {
			t.Fatal(err)
		}
		return err == nil
	})
	status := make(chan uint32, 1)
	go func() {
		for req := range reqs {
			var st struct{ Status uint32 }
			if req.Type == "exit-status" && ssh.Unmarshal(req.Payload, &st) == nil {
				status <- st.Status
			}
		}
		close(status)
	}()
	if ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{"sftp"})); err != nil || !ok {
		t.Fatalf("subsystem request: %v, %v", ok, err)
	}
	c, err := sftp.NewClientPipe(ch, ch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, status
}

// A panic in one session ends that session, and only that: transfers of
// another session of the connection and of another connection go on, and what
// the session had open and its place among the sessions are free again.
func TestPanicEndsOnlyItsSession(t *testing.T) {
	t.Parallel()

	now := time.Now()
	for event, tc := range map[string]struct {
		do     func(c *sftp.Client) error
		denied bool // the event says so whatever happens
	}{
		"fs.mkdir":   {do: func(c *sftp.Client) error { return c.Mkdir("/dir") }},
		"fs.rmdir":   {do: func(c *sftp.Client) error { return c.RemoveDirectory("/empty") }},
		"fs.remove":  {do: func(c *sftp.Client) error { return c.Remove("/a.txt") }},
		"fs.rename":  {do: func(c *sftp.Client) error { return c.Rename("/a.txt", "/b.txt") }},
		"fs.setstat": {do: func(c *sftp.Client) error { return c.Chtimes("/a.txt", now, now) }},
		"fs.stat":    {do: func(c *sftp.Client) error { _, err := c.Stat("/a.txt"); return err }},
		"fs.list":    {do: func(c *sftp.Client) error { _, err := c.ReadDir("/"); return err }},
		"fs.denied":  {do: func(c *sftp.Client) error { return c.RemoveDirectory("/") }},
		"fs.download": {do: func(c *sftp.Client) error {
			f, err := c.Open("/a.txt")
			if err != nil {
				return nil //nolint:nilerr // too early: the event comes at the end
			}
			_, _ = io.ReadAll(f)
			return f.Close()
		}},
		"fs.upload": {do: func(c *sftp.Client) error {
			f, err := c.Create("/new.txt")
			if err != nil {
				return nil //nolint:nilerr // too early: the event comes at the end
			}
			_, _ = f.Write([]byte("new"))
			return f.Close()
		}},
	} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			e := startTrap(t, func(c *Config) { c.MaxSessionsPerConn = 2 })
			if err := os.Mkdir(filepath.Join(e.share, "empty"), 0o750); err != nil {
				t.Fatal(err)
			}
			conn := e.connect(t)
			a, status := session(t, conn)
			b, _ := session(t, conn)
			c, _ := session(t, e.connect(t))

			// Transfers under way in the others.
			var others []*sftp.File
			for i, cl := range []*sftp.Client{b, c} {
				f, err := cl.Create(fmt.Sprintf("/other%d.txt", i))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Write([]byte("first half, ")); err != nil {
					t.Fatal(err)
				}
				others = append(others, f)
			}
			unfinished, err := a.Create("/unfinished.txt")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := unfinished.Write([]byte("half, ")); err != nil {
				t.Fatal(err)
			}

			e.trap.arm(event)
			if err := tc.do(a); err == nil {
				t.Error("the request that panicked was answered as if it had not")
			}
			select {
			case st, ok := <-status:
				if !ok || st != 1 {
					t.Errorf("exit status %d, %v; want 1", st, ok)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("the session did not end\n%s", e.log)
			}
			if _, err := a.Getwd(); err == nil {
				t.Error("the session serves requests after a panic")
			}

			for i, f := range others {
				if _, err := f.Write([]byte("second half")); err != nil {
					t.Errorf("another session's upload: %v", err)
				}
				if err := f.Close(); err != nil {
					t.Errorf("another session's upload: %v", err)
				}
				if got := readFile(t, filepath.Join(e.share, fmt.Sprintf("other%d.txt", i))); got != "first half, second half" {
					t.Errorf("another session's file: %q", got)
				}
			}
			again, _ := session(t, conn) // of two that conn may have
			f, err := again.OpenFile("/unfinished.txt", os.O_WRONLY|os.O_APPEND)
			if err != nil {
				t.Fatalf("continuing the upload that the panic cut off: %v", err)
			}
			if _, err := f.WriteAt([]byte("half"), 6); err != nil {
				t.Error(err)
			}
			if err := f.Close(); err != nil {
				t.Error(err)
			}
			if got := readFile(t, filepath.Join(e.share, "unfinished.txt")); got != "half, half" {
				t.Errorf("the continued file: %q", got)
			}

			if n := e.panics(); n != 1 {
				t.Errorf("%v panics counted, want 1", n)
			}
			log := e.log.String()
			for _, want := range []string{
				`level=ERROR msg="internal error in an SFTP session, which ends now; the server goes on" conn_id=\S+ remote_addr=\S+ user=alice session_id=\S+ op=fs.* path=/`,
				` panic=test at="server.\(\*trap\).Write \(panic_test.go:\d+\)"`,
			} {
				if n := len(regexp.MustCompile(want).FindAllString(log, -1)); n != 1 {
					t.Errorf("%d matches of %s in the log, want 1:\n%s", n, want, log)
				}
			}
			events := e.trap.String()
			for _, want := range []string{
				`"event":"fs.upload",.*"path":"/unfinished.txt",.*"result":"aborted"}`,
				`"event":"session.end",.*"exit_status":1}`,
			} {
				if !regexp.MustCompile(want).MatchString(events) {
					t.Errorf("no event %s:\n%s", want, events)
				}
			}
			switch event {
			case "fs.mkdir", "fs.rmdir", "fs.remove", "fs.rename", "fs.setstat": // it may have been done
				if want := `"event":"` + event + `",.*"result":"error"}`; !regexp.MustCompile(want).MatchString(events) {
					t.Errorf("no event %s:\n%s", want, events)
				}
			}
		})
	}
}

// A panic outside a session ends its connection, and only that: another
// connection goes on, and the places it had among the connections are free
// again, however often that happens.
func TestPanicEndsOnlyItsConnection(t *testing.T) {
	t.Parallel()

	for _, event := range []string{"conn.accept", "auth.success", "auth.failure", "conn.close", "conn.reject", "session.start", "session.end"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			e := startTrap(t, func(c *Config) {
				c.MaxConnections, c.MaxConnectionsPerIP, c.MaxPreauthConnections, c.MaxSessionsPerConn = 2, 2, 2, 1
			})
			other, _ := session(t, e.connect(t))
			f, err := other.Create("/other.txt")
			if err != nil {
				t.Fatal(err)
			}
			const rounds = 5
			for i := range rounds {
				var held *ssh.Client
				key := e.userKey
				switch event {
				case "conn.reject":
					held = e.connect(t) // the last place
				case "auth.failure":
					key = signer(t)
				}
				e.trap.arm(event)
				conn, err := e.dial(t, key)
				switch {
				case err != nil:
				case event == "auth.failure" || event == "conn.accept" || event == "conn.reject":
					t.Errorf("logged in after a panic at %s", event)
					conn.Close()
				default:
					if c, err := sftp.NewClient(conn); err == nil {
						c.Close()
					}
					conn.Close()
				}
				waitFor(t, func() bool { return e.trap.sprung.Load() == int32(i+1) })
				// No change goes on without an audit log, and one that
				// panicked counts as failing until it is tried again.
				waitFor(t, e.al.Probe)
				if held != nil {
					held.Close()
				}
				if _, err := fmt.Fprintf(f, "%d", i); err != nil {
					t.Fatalf("another connection's upload: %v", err)
				}
				// Its place is free once the server has seen the end of
				// the connection.
				waitFor(t, func() bool {
					e.srv.limits.mu.Lock()
					defer e.srv.limits.mu.Unlock()
					return e.srv.limits.total == 1 && e.srv.limits.preauth == 0 && len(e.srv.limits.sources) == 1
				})
			}
			if err := f.Close(); err != nil {
				t.Errorf("another connection's upload: %v", err)
			}
			if got := readFile(t, filepath.Join(e.share, "other.txt")); got != "01234" {
				t.Errorf("another connection's file: %q", got)
			}
			c, _ := session(t, e.connect(t))
			if _, err := c.ReadDir("/"); err != nil {
				t.Error(err)
			}
			if n := e.panics(); n != rounds {
				t.Errorf("%v panics counted, want %d:\n%s", n, rounds, e.log)
			}
		})
	}
}

// panicHandler is a log that panics at one message.
type panicHandler struct {
	slog.Handler
	msg string
}

func (h panicHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		panic("test")
	}
	return h.Handler.Handle(ctx, r)
}

func (h panicHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return panicHandler{h.Handler.WithAttrs(as), h.msg}
}

// The log may be what panics, also the report of a panic.
func TestPanicInTheLog(t *testing.T) {
	t.Parallel()

	for _, msg := range []string{"sftp request failed", sessionPanicked} {
		t.Run(msg, func(t *testing.T) {
			t.Parallel()
			e := startTrap(t, func(c *Config) { c.Log = slog.New(panicHandler{c.Log.Handler(), msg}) })
			a, status := session(t, e.connect(t))
			b, _ := session(t, e.connect(t))
			do := func() error { return a.Remove("/none") }
			if msg == sessionPanicked {
				e.trap.arm("fs.mkdir")
				do = func() error { return a.Mkdir("/dir") }
			}
			if err := do(); err == nil {
				t.Error("no error")
			}
			if st := <-status; st != 1 {
				t.Errorf("exit status %d, want 1", st)
			}
			if _, err := b.ReadDir("/"); err != nil {
				t.Errorf("another connection: %v", err)
			}
			if n := e.panics(); n != 1 {
				t.Errorf("%v panics counted, want 1", n)
			}
		})
	}
}
