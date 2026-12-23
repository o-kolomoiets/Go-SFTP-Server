// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// drain begins e's shutdown, which waits up to a minute, and returns the
// channel that gets its result.
func (e *env) drain(t *testing.T) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- e.srv.Shutdown(ctx, nil) }()
	return done
}

// within waits for what to come over ch, at most 10 seconds.
func within[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("still waiting for %s", what)
	}
	return v
}

// signIn signs alice in over conn, with a key that signs only once
// released; done gets why the connection ended.
func (e *env) signIn(conn net.Conn) (slow *slowSigner, done <-chan error) {
	slow = &slowSigner{Signer: e.userKey, signing: make(chan struct{}), release: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		c, chans, reqs, err := ssh.NewClientConn(conn, "test", &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.PublicKeys(slow)}, HostKeyCallback: ssh.FixedHostKey(e.hostKey),
		})
		if err == nil {
			go ssh.DiscardRequests(reqs)
			go func() {
				for range chans { // the server opens none
				}
			}()
			err = c.Wait()
		}
		result <- err
	}()
	return slow, result
}

// A stop waits for those who have signed in. Who is still signing in, or
// has said nothing yet, is disconnected at once: let in, they would be cut
// when the time is up, whatever they had begun, and hold up the stop until
// then.
func TestShutdownWhileSigningIn(t *testing.T) {
	t.Parallel()

	e := start(t, vfs.ConflictRename, false)
	alice, err := e.dial(t, e.userKey)
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	in, err := sftp.NewClient(alice)
	if err != nil {
		t.Fatal(err)
	}
	dial := func() net.Conn {
		t.Helper()
		var d net.Dialer
		conn, err := d.DialContext(t.Context(), "tcp", e.addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		return conn
	}
	silent := dial()
	banner := bufio.NewReader(silent)
	if _, err := banner.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	slow, signedIn := e.signIn(dial())
	<-slow.signing

	stopped := e.drain(t)
	if _, err := io.Copy(io.Discard, banner); err != nil && !strings.Contains(err.Error(), "reset") {
		t.Errorf("the client that said nothing: %v", err)
	}
	close(slow.release)
	if err := within(t, signedIn, "the end of the client that was signing in"); err == nil {
		t.Error("the client that was signing in was let in")
	}
	writeRemote(t, in, "after.txt", "still here")
	select {
	case err := <-stopped:
		t.Errorf("Shutdown() = %v while a client is signed in", err)
	default:
	}
	alice.Close()
	if err := within(t, stopped, "Shutdown, though nobody is signed in"); err != nil {
		t.Errorf("Shutdown() = %v", err)
	}
	if n := strings.Count(e.auditLog.String(), `"event":"auth.success"`); n != 1 {
		t.Errorf("%d logins, want 1:\n%s", n, e.auditLog.String())
	}
	checkSchema(t, auditLines(t, e.auditLog.String()))
}

// stubbornConn does not close the first time: as if its client had signed
// in just as Shutdown closed it.
type stubbornConn struct {
	net.Conn
	closes atomic.Int32
	closed chan struct{} // closed by the first Close
}

func (c *stubbornConn) Close() error {
	if c.closes.Add(1) == 1 {
		close(c.closed)
		return nil
	}
	return c.Conn.Close()
}

// A login that comes through all the same once a stop has begun is refused,
// with its reason, and a connection that comes then is not served.
func TestLoginAfterShutdownBegan(t *testing.T) {
	t.Parallel()

	e := start(t, vfs.ConflictRename, false)
	serve := func() (client net.Conn, server *stubbornConn, served chan struct{}) {
		sc, cc := net.Pipe()
		client = testutil.NewAsyncConn(cc)
		t.Cleanup(func() { client.Close(); sc.Close() })
		server = &stubbornConn{Conn: sc, closed: make(chan struct{})}
		served = make(chan struct{})
		go func() { e.srv.ServeConn(server); close(served) }()
		return client, server, served
	}
	conn, server, served := serve()
	slow, signedIn := e.signIn(conn)
	<-slow.signing
	stopped := e.drain(t)
	within(t, server.closed, "the stop to close the connection")
	close(slow.release) // but the client goes on
	if err := within(t, signedIn, "the end of the refused login"); err == nil {
		t.Error("the connection of a refused login ended without an error")
	}
	within(t, served, "ServeConn")
	if err := within(t, stopped, "Shutdown"); err != nil {
		t.Errorf("Shutdown() = %v", err)
	}
	log := e.auditLog.String()
	if !strings.Contains(log, `"reason":"stopping"`) || !strings.Contains(log, `"result":"error"`) || strings.Contains(log, `"event":"auth.success"`) {
		t.Errorf("want auth.failure with reason stopping, and no login:\n%s", log)
	}
	checkSchema(t, auditLines(t, log))

	conn, server, served = serve()
	within(t, server.closed, "ServeConn to close a connection that came after the stop began")
	server.Close()
	within(t, served, "ServeConn")
	if b, err := io.ReadAll(conn); err != nil || len(b) > 0 {
		t.Errorf("a connection after the stop began got %q, %v", b, err)
	}
}

// A connection that a disk holds up is waited for, as the disk may only be
// slow, until the stop gives it up.
func TestShutdownHeldUp(t *testing.T) {
	t.Parallel()

	var log syncBuffer
	e := startWith(t, startOpts{policy: vfs.ConflictRename, tweak: func(c *Config) { c.Log = slog.New(testutil.NoPanics(t, slog.NewTextHandler(&log, nil))) }})
	e.srv.wg.Add(1) // a handler in a call that does not return
	defer e.srv.wg.Done()
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	giveUp := make(chan struct{})
	stopped := make(chan error, 1)
	go func() { stopped <- e.srv.Shutdown(ctx, giveUp) }()
	select {
	case err := <-stopped:
		t.Fatalf("Shutdown() = %v while a disk still works", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(giveUp)
	if err := within(t, stopped, "Shutdown"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown() = %v", err)
	}
	if want := "closed connections wait for a disk that does not answer; stopping without them"; !strings.Contains(log.String(), want) {
		t.Errorf("no %q in the log:\n%s", want, log.String())
	}
}

// Drain already refuses who has not signed in: a stop may have something else
// to wait for before Shutdown.
func TestDrain(t *testing.T) {
	t.Parallel()

	e := start(t, vfs.ConflictRename, false)
	alice, err := e.dial(t, e.userKey)
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	in, err := sftp.NewClient(alice)
	if err != nil {
		t.Fatal(err)
	}
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	slow, signedIn := e.signIn(conn)
	<-slow.signing
	e.srv.Drain()
	close(slow.release)
	if err := within(t, signedIn, "the end of the client that was signing in"); err == nil {
		t.Error("the client that was signing in was let in")
	}
	if c, err := e.dial(t, e.userKey); err == nil {
		c.Close()
		t.Error("a new client was let in")
	}
	writeRemote(t, in, "after.txt", "still here")
}
