// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// auditPipeEnv makes this test binary the child of TestServeAuditPipeClosed:
// a plain serve of the configuration file it names, on the stdout and stderr
// its parent gave it.
const auditPipeEnv = "GOSFTPD_TEST_AUDIT_PIPE"

// TestServeAuditPipeClosed: an audit log on stdout, the default, whose reader
// has gone fails as docs/audit-log.md says a write error does. serve is not
// killed by SIGPIPE, Go's default for fd 1: the session that is open stays,
// may still read and may not write, new connections are refused, and SIGTERM
// stops serve with exit 0. The child is this test binary without -test.v: the
// testing package then writes nothing to its stdout.
func TestServeAuditPipeClosed(t *testing.T) {
	if path := os.Getenv(auditPipeEnv); path != "" {
		os.Exit(run(context.Background(), []string{"serve", "--allow-root", "--config", path}, os.Stdout, os.Stderr))
	}
	t.Parallel()
	dir := t.TempDir()
	alice := newSigner(t)
	path := detailsConfig(t, dir, `listen = ["127.0.0.1:0"]`, `output = "stdout"`, alice)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestServeAuditPipeClosed$", "-test.count=1", "-test.timeout=5m")
	cmd.Env = append(os.Environ(), auditPipeEnv+"="+path,
		"GOSFTPD_CONFIG=", "GOSFTPD_LISTEN=", "GOSFTPD_LOG_LEVEL=", "GOSFTPD_LOG_FORMAT=")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var logs lockedBuffer
	cmd.Stdout, cmd.Stderr = w, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	defer func() { _ = cmd.Process.Kill() }() // if it still runs

	connect := regexp.MustCompile(`(?m)^listen:\s+(127\.0\.0\.1:\d+)`)
	waitUntil(t, "the address in the log", func() bool { return connect.MatchString(logs.String()) })
	addr := connect.FindStringSubmatch(logs.String())[1]
	c, err := detailsLogin(t, addr, alice, ssh.InsecureIgnoreHostKey())
	if err != nil {
		t.Fatalf("login: %v\n%s", err, logs.String())
	}
	defer c.Close()
	if err := putFile(c, "/before.txt", "before"); err != nil {
		t.Fatal(err)
	}

	r.Close() // the reader of the audit log exits
	// The first upload after it may still start: its event is what fails.
	waitUntil(t, "uploads are refused", func() bool { return putFile(c, "/after.txt", "after") != nil })
	if _, err := c.ReadDir("/"); err != nil {
		t.Errorf("a listing in the open session: %v\n%s", err, logs.String())
	}
	if c2, err := detailsLogin(t, addr, alice, ssh.InsecureIgnoreHostKey()); err == nil {
		c2.Close()
		t.Error("a new connection logs in while the audit log fails")
	}
	c.Close()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		t.Fatalf("killed by %v:\n%s", ws.Signal(), logs.String())
	}
	if code := cmd.ProcessState.ExitCode(); code != exitOK {
		t.Errorf("exit %d (%v), want %d:\n%s", code, err, exitOK, logs.String())
	}
	if !strings.Contains(logs.String(), `audit_err="write /dev/stdout: broken pipe"`) {
		t.Errorf("the log does not say why the audit log fails:\n%s", logs.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "before.txt")); err != nil {
		t.Error(err)
	}
}
