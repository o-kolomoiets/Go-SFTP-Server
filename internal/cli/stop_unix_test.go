// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cli

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// A reload that hangs, as one does that reads a file on a disk that does not
// answer, holds up a stop only for a moment. Whoever has not signed in is
// cut at once all the same, and who has goes on.
func TestStopDuringHungReload(t *testing.T) {
	isolate(t)
	next := notifySocket(t)
	dir := t.TempDir()
	alice := newSigner(t)
	path := filepath.Join(dir, "gosftpd.toml")
	files(t, dir, map[string]string{"inbox/f": "inbox"})
	writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["state/host_key"]
host_key_auto_generate = true
[mounts.inbox]
path = "`+filepath.Join(dir, "inbox")+`"
[users.alice]
authorized_keys = ["`+authorizedKey(alice)+`"]
access = { inbox = "full" }
`)
	disks := newHungDisks()
	disks.Patience = time.Second
	ts := startRunWith(t, disks.in, "serve", "--allow-root", "--config", path)
	next("READY=1")
	c := mustLogin(t, ts.addr, "alice", ssh.PublicKeys(alice))
	defer c.Close()
	early, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer early.Close()
	_ = early.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := early.Read(make([]byte, 1)); err != nil { // of the server's version
		t.Fatal(err)
	}

	// Opening a FIFO waits for whoever writes to it, and nothing ends that.
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fifo, path); err != nil {
		t.Fatal(err)
	}
	defer func() { // the reload ends once somebody does
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
		// It must not last into the next test, whose socket would get this.
		next("READY=1\nSTATUS=configuration reload failed, see the log", "EXTEND_TIMEOUT_USEC=")
	}()
	ts.hup <- unix.SIGHUP
	next("RELOADING=1")
	time.Sleep(50 * time.Millisecond)

	const ends = "a reload has not ended, as it waits for a disk; stopping all the same"
	began := time.Now()
	ts.cancel()
	if _, err := io.Copy(io.Discard, early); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("a connection that has not signed in stays open")
	}
	if strings.Contains(ts.stderr.String(), ends) {
		t.Error("it was closed only once the stop had waited for the reload")
	}
	if got := getFile(t, c, "/f"); got != "inbox" {
		t.Errorf("read %q while the stop waits", got)
	}
	c.Close()
	if code := ts.stop(t); code != exitOK {
		t.Errorf("exit %d", code)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("the stop took %v", took)
	}
	if !strings.Contains(ts.stderr.String(), ends) {
		t.Errorf("no %q in the log:\n%s", ends, ts.stderr.String())
	}
	if n := len(events(t, ts.stdout.String(), "server.stop")); n != 1 {
		t.Errorf("%d server.stop events", n)
	}
	next("STOPPING=1")
	next("EXTEND_TIMEOUT_USEC=40000000") // the default shutdown_timeout, 30 s, + 10 s
}
