// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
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

// trapListener panics, once armed, at the next connection or the next time a
// connection is read.
type trapListener struct {
	net.Listener
	accept, read atomic.Bool
}

func (l *trapListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.accept.CompareAndSwap(true, false) {
		c.Close()
		panic("test")
	}
	return &trapConn{c, l}, nil
}

type trapConn struct {
	net.Conn
	l *trapListener
}

func (c *trapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.l.read.CompareAndSwap(true, false) {
		panic("test")
	}
	return n, err
}

type trapEnv struct {
	*env
	trap *trap
	ln   *trapListener
	al   *audit.Logger
	log  *syncBuffer
	m    *obs.Metrics
}

func startTrap(t *testing.T, tweak func(*Config)) *trapEnv {
	t.Helper()
	e := &trapEnv{trap: &trap{}, ln: &trapListener{}, log: &syncBuffer{}, m: obs.NewMetrics("test")}
	around := func(ln net.Listener) net.Listener { e.ln.Listener = ln; return e.ln }
	e.env = startWith(t, startOpts{policy: vfs.ConflictRename, panics: true, listener: around, tweak: func(c *Config) {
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
	for event, do := range map[string]func(c *sftp.Client) error{
		"fs.mkdir":   func(c *sftp.Client) error { return c.Mkdir("/dir") },
		"fs.rmdir":   func(c *sftp.Client) error { return c.RemoveDirectory("/empty") },
		"fs.remove":  func(c *sftp.Client) error { return c.Remove("/a.txt") },
		"fs.rename":  func(c *sftp.Client) error { return c.Rename("/a.txt", "/b.txt") },
		"fs.setstat": func(c *sftp.Client) error { return c.Chtimes("/a.txt", now, now) },
		"fs.stat":    func(c *sftp.Client) error { _, err := c.Stat("/a.txt"); return err },
		"fs.list":    func(c *sftp.Client) error { _, err := c.ReadDir("/"); return err },
		"fs.denied":  func(c *sftp.Client) error { return c.RemoveDirectory("/") },
		"fs.download": func(c *sftp.Client) error {
			f, err := c.Open("/a.txt")
			if err != nil {
				return nil //nolint:nilerr // too early: the event comes at the end
			}
			_, _ = io.ReadAll(f)
			return f.Close()
		},
		"fs.upload": func(c *sftp.Client) error {
			f, err := c.Create("/new.txt")
			if err != nil {
				return nil //nolint:nilerr // too early: the event comes at the end
			}
			_, _ = f.Write([]byte("new"))
			return f.Close()
		},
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
			if err := do(a); err == nil {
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

	for event, user := range map[string]string{ // whom the log names: nobody before a login
		"conn.accept": "", "auth.success": "alice", "auth.failure": "", "conn.close": "alice", "conn.reject": "", "session.start": "alice", "session.end": "alice",
	} {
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
			// Each connection that was accepted has one end, unless writing that
			// is what panicked.
			ends, result := rounds, "error"
			switch event {
			case "conn.close":
				ends = 0
			case "session.start", "session.end", "conn.reject":
				result = "ok" // that of the connection, or of the one in the last place
			}
			events := e.trap.String()
			all := regexp.MustCompile(`"event":"conn.close".*`).FindAllString(events, -1)
			as := regexp.MustCompile(`"event":"conn.close".*"result":"`+result+`"`).FindAllString(events, -1)
			if len(all) != ends || len(as) != ends {
				t.Errorf("%d events conn.close, %d with the result %s, want %d:\n%s", len(all), len(as), result, ends, events)
			}
			for _, line := range regexp.MustCompile(`msg="internal error.*`).FindAllString(e.log.String(), -1) {
				if named := strings.Contains(line, " user=alice "); named != (user != "") {
					t.Errorf("the log names the user %q: %s", user, line)
				}
			}
		})
	}
}

// A panic when a connection is accepted ends nothing, and one in x/crypto's
// goroutine that reads a connection ends only that connection.
func TestPanicInTheNetwork(t *testing.T) {
	t.Parallel()

	e := startTrap(t, func(c *Config) { c.MaxConnections = 2 })
	other, _ := session(t, e.connect(t))
	f, err := other.Create("/other.txt")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		e.ln.accept.Store(true)
		if conn, err := e.dial(t, e.userKey); err == nil {
			conn.Close()
			t.Error("logged in although the listener panicked")
		}
		conn := e.connect(t)
		c, _ := session(t, conn)
		e.ln.read.Store(true)
		if _, err := c.Getwd(); err == nil {
			t.Error("the connection goes on after a panic")
		}
		_ = conn.Wait()
		if _, err := fmt.Fprintf(f, "%d", i); err != nil {
			t.Fatalf("another connection's upload: %v", err)
		}
		waitFor(t, func() bool { return e.srv.openConns() == 1 })
	}
	if err := f.Close(); err != nil {
		t.Errorf("another connection's upload: %v", err)
	}
	if got := readFile(t, filepath.Join(e.share, "other.txt")); got != "012" {
		t.Errorf("another connection's file: %q", got)
	}
	if n := e.panics(); n != 6 {
		t.Errorf("%v panics counted, want 6:\n%s", n, e.log)
	}
}

// spoiltConn is a connection that panics in its method at.
type spoiltConn struct {
	net.Conn
	at string
}

func (c *spoiltConn) RemoteAddr() net.Addr {
	if c.at == "RemoteAddr" {
		panic("test")
	}
	return c.Conn.RemoteAddr()
}

func (c *spoiltConn) SetDeadline(t time.Time) error {
	if c.at == "SetDeadline" {
		panic("test")
	}
	return c.Conn.SetDeadline(t)
}

// Nor does a panic before the handshake keep anything of the connection. The
// log names it as soon as the server knows it.
func TestPanicBeforeTheHandshake(t *testing.T) {
	t.Parallel()

	for at, named := range map[string]bool{"RemoteAddr": false, "SetDeadline": true} {
		e := startTrap(t, func(*Config) {})
		c, client := net.Pipe()
		adm, _ := e.srv.limits.admit(netip.Prefix{})
		e.srv.serveConn(&spoiltConn{c, at}, adm)
		if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("%s: the connection is still open: %v", at, err)
		}
		if n := e.srv.limits.total; n != 0 || e.srv.openConns() != 0 {
			t.Errorf("%s: %d places taken, %d connections", at, n, e.srv.openConns())
		}
		if log := e.log.String(); e.panics() != 1 || strings.Contains(log, " conn_id=") != named {
			t.Errorf("%s: %v panics; the log names the connection: %v, want %v\n%s", at, e.panics(), !named, named, log)
		}
	}
}

// Each connection has goroutines of its own beside those of its sessions. A
// panic in one ends the connection.
func TestPanicBesideTheSessions(t *testing.T) {
	t.Parallel()

	t.Run("the watch", func(t *testing.T) {
		t.Parallel()
		e := startTrap(t, func(c *Config) {
			c.Log = slog.New(panicHandler{c.Log.Handler(), "closing connection"})
			c.IdleTimeout = 50 * time.Millisecond
		})
		for range 2 {
			_ = e.connect(t).Wait()
		}
		waitFor(t, func() bool { return e.srv.openConns() == 0 })
		if n := e.panics(); n != 2 {
			t.Errorf("%v panics counted, want 2:\n%s", n, e.log)
		}
	})
	t.Run("a keepalive", func(t *testing.T) {
		t.Parallel()
		e := startTrap(t, func(*Config) {})
		synctest.Test(t, func(t *testing.T) {
			lc := &liveConn{sconn: &ssh.ServerConn{Conn: &fakeConn{}}, log: e.cfg.Log}
			done := make(chan struct{})
			defer close(done)
			go e.srv.watch(lc, &activity{}, 0, time.Second, done)
			time.Sleep(1500 * time.Millisecond) // the next would come after 2 seconds
			if r := lc.reason.Load(); r == nil || *r != "error" {
				t.Errorf("the connection goes on, or ended for another reason: %v", r)
			}
		})
	})
	t.Run("the proofs of host keys", func(t *testing.T) {
		t.Parallel()
		next := signer(t)
		e := startTrap(t, func(c *Config) {
			c.AnnouncedKeys = []ssh.Signer{panicSigner{next}}
			c.AnnounceHostKeys = true
		})
		b, _ := session(t, e.connect(t))
		c := e.dialHostKeys(t, openSSHVersion, nil)
		c.announced(t)
		if ok, _, err := c.conn.SendRequest(proveRequest, true, appendString(nil, next.PublicKey().Marshal())); err == nil {
			t.Errorf("the request was answered with %v", ok)
		}
		if _, err := b.ReadDir("/"); err != nil {
			t.Errorf("another connection: %v", err)
		}
		waitFor(t, func() bool { return e.srv.openConns() == 1 })
		if n := e.panics(); n != 1 {
			t.Errorf("%v panics counted, want 1:\n%s", n, e.log)
		}
	})
}

// panicSigner is a host key that panics when it is to sign.
type panicSigner struct{ ssh.Signer }

func (panicSigner) Sign(io.Reader, []byte) (*ssh.Signature, error) { panic("test") }

// fakeConn is a connection that can only be closed, and panics when it is to
// send a request.
type fakeConn struct {
	ssh.Conn
	closed atomic.Bool
}

func (c *fakeConn) Close() error { c.closed.Store(true); return nil }

func (c *fakeConn) SendRequest(string, bool, []byte) (bool, []byte, error) { panic("test") }

// panicChannel is a channel to be opened that panics when it is asked for its
// type.
type panicChannel struct{ ssh.NewChannel }

func (panicChannel) ChannelType() string { panic("test") }

// fakeChannel is the channel of a client that sends nothing, and closes it
// when the server does.
type fakeChannel struct {
	ssh.Channel
	in     *io.PipeReader
	client *io.PipeWriter
	status chan string
}

func (c *fakeChannel) Read(p []byte) (int, error) { return c.in.Read(p) }
func (c *fakeChannel) Close() error               { return c.client.Close() }
func (c *fakeChannel) SendRequest(name string, _ bool, payload []byte) (bool, error) {
	c.status <- fmt.Sprintf("%s % x", name, payload)
	return false, nil
}

// Where the server takes a connection's channels and requests, a panic ends
// the connection or the session. What x/crypto still sends there is taken: it
// would wait for that before it reads on.
func TestPanicInTheChannels(t *testing.T) {
	t.Parallel()

	once := func(t *testing.T, e *trapEnv) {
		t.Helper()
		if n := e.panics(); n != 1 {
			t.Errorf("%v panics counted, want 1:\n%s", n, e.log)
		}
	}
	t.Run("a channel", func(t *testing.T) {
		t.Parallel()
		e := startTrap(t, func(*Config) {})
		chans := make(chan ssh.NewChannel, 2)
		chans <- panicChannel{}
		chans <- panicChannel{}
		close(chans)
		conn := &fakeConn{}
		lc := &liveConn{sconn: &ssh.ServerConn{Conn: conn}, log: e.cfg.Log}
		e.srv.serveChannels(e.srv.snap.Load(), lc, chans, "alice", "conn", &activity{}, &hostKeyProofs{}, e.al)
		if !conn.closed.Load() || len(chans) > 0 {
			t.Errorf("the connection: closed %v, and %d channels not taken", conn.closed.Load(), len(chans))
		}
		once(t, e)
	})
	t.Run("a request of the connection", func(t *testing.T) {
		t.Parallel()
		e := startTrap(t, func(*Config) {})
		reqs := make(chan *ssh.Request, 2)
		reqs <- &ssh.Request{Type: proveRequest, WantReply: true, Payload: []byte("malformed")}
		reqs <- &ssh.Request{Type: "keepalive@openssh.com"}
		close(reqs)
		conn := &fakeConn{}
		lc := &liveConn{sconn: &ssh.ServerConn{Conn: conn}, log: e.cfg.Log}
		e.srv.serveRequests(lc, reqs, &hostKeyProofs{
			log:  slog.New(panicHandler{e.cfg.Log.Handler(), "host key proof refused"}),
			keys: []ssh.Signer{e.userKey}, done: make(chan struct{}),
		})
		if !conn.closed.Load() || len(reqs) > 0 {
			t.Errorf("the connection: closed %v, and %d of its requests not taken", conn.closed.Load(), len(reqs))
		}
		once(t, e)
	})
	t.Run("a request of a session", func(t *testing.T) {
		t.Parallel()
		testutil.NeedMemoryFaults(t) // nothing else in that loop can panic
		e := startTrap(t, func(*Config) {})
		in, client := io.Pipe()
		ch := &fakeChannel{in: in, client: client, status: make(chan string, 2)}
		reqs := make(chan *ssh.Request, 3)
		reqs <- &ssh.Request{Type: "subsystem", Payload: ssh.Marshal(struct{ Name string }{"sftp"})}
		reqs <- nil
		reqs <- &ssh.Request{Type: "env"}
		close(reqs)
		e.srv.serveSession(e.srv.snap.Load(), ch, reqs, "alice", "conn", &hostKeyProofs{}, e.al, e.cfg.Log)
		for range 2 { // from both that end the session
			if st := <-ch.status; st != "exit-status 00 00 00 01" {
				t.Errorf("the client was sent %s", st)
			}
		}
		if len(reqs) > 0 {
			t.Errorf("%d requests not taken", len(reqs))
		}
		if log := e.trap.String(); !regexp.MustCompile(`"event":"session.end",.*"exit_status":1`).MatchString(log) {
			t.Errorf("the session's end is not in the audit log:\n%s", log)
		}
		once(t, e)
	})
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
