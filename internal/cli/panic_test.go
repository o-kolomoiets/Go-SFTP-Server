// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// A panic before the new configuration is put in use fails the reload, as any
// error does: the audit log and the metrics say so, and the next reload works.
func TestReloadPanic(t *testing.T) {
	t.Parallel()

	for name, spoil := range map[string]func(r *running){
		"the audit log is opened again": func(r *running) { r.out = nil },
		"the configuration is read":     func(r *running) { r.getenv = func(string) string { panic("test") } },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mounts, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: t.TempDir(), Options: vfs.DefaultMountOptions()}}, vfs.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer mounts.Close()
			var events, logs lockedBuffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			m := obs.NewMetrics("test")
			r := &running{
				log: log, al: audit.New(&events, log), out: &auditOutput{stdout: &events}, metrics: m, mounts: mounts, c: &config.Config{},
				getenv: func(string) string { return "" },
			}
			spoil(r)
			if ok, restart := r.reload(t.Context(), ""); ok || restart != nil {
				t.Errorf("reload() = %v, %v after a panic", ok, restart)
			}
			if want := `"event":"server.reload","result":"error","reason":"internal","duration_ms":`; !strings.Contains(events.String(), want) {
				t.Errorf("no %s in the audit log:\n%s", want, events.String())
			}
			for _, want := range []string{`level=ERROR msg="` + reloadPanicked + `" panic=`, reloadFailed} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("no %q in the log:\n%s", want, logs.String())
				}
			}
			for series, want := range map[string]float64{"gosftpd_panics_total": 1, `gosftpd_config_reloads_total{result="error"}`: 1} {
				if v, _ := m.Value(series); v != want {
					t.Errorf("%s = %v, want %v", series, v, want)
				}
			}
			if !r.mu.TryLock() {
				t.Error("the next reload would wait for this one")
			}
		})
	}
}

// One that comes while the new configuration is put in use may leave a part of
// it in use. The log says so, and the next reload puts all of it in use.
func TestReloadPanicHalfWay(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "gosftpd.toml")
	key := newSigner(t)
	configure := func(name string) { // the user and the mount
		if err := os.MkdirAll(filepath.Join(dir, name), 0o750); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["host_key"]
host_key_auto_generate = true
[reload]
disconnect_removed_users = true
[mounts.`+name+`]
path = "`+filepath.ToSlash(filepath.Join(dir, name))+`"
[users.`+name+`]
authorized_keys = ["`+authorizedKey(key)+`"]
access = { `+name+` = "full" }
`)
	}
	configure("old")
	ts := startServe(t, "--config", path)
	ts.panics = true
	held, err := ts.login("old", key)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	configure("new")
	ts.stderr.setTrap("closing connection")
	if ev := ts.reload(t, ts.stdout.String); ev["result"] != "error" || ev["reason"] != "internal" {
		t.Errorf("server.reload = %v", ev)
	}
	if log := ts.stderr.String(); !strings.Contains(log, reloadHalfWay) || strings.Contains(log, reloadFailed) {
		t.Errorf("the log does not say that some of the configuration may be in use:\n%s", log)
	}
	if ev := ts.reload(t, ts.stdout.String); ev["result"] != "ok" || ev["disconnected"] != 1.0 {
		t.Errorf("server.reload after the panic = %v\n%s", ev, ts.stderr.String())
	}
	_ = held.Wait() // it is closed now
	if c, err := ts.login("old", key); err == nil {
		c.Close()
		t.Error("the old configuration is in use")
	}
	conn, err := ts.login("new", key)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, err := sftp.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Mkdir("/dir"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new", "dir")); err != nil {
		t.Error(err)
	}
}

// panicWriter fails at the first write, panics at the second and works then.
type panicWriter struct {
	lockedBuffer
	n atomic.Int32
}

func (w *panicWriter) Write(p []byte) (int, error) {
	switch w.n.Add(1) {
	case 1:
		return 0, errors.New("test")
	case 2:
		panic("test")
	}
	return w.lockedBuffer.Write(p)
}

// A background task goes on after a panic: here the one that tries an audit
// log that fails again.
func TestRecoverAuditPanic(t *testing.T) {
	t.Parallel()

	var logs lockedBuffer
	log, m, out := slog.New(slog.NewTextHandler(&logs, nil)), obs.NewMetrics("test"), &panicWriter{}
	al := audit.New(out, slog.New(slog.DiscardHandler))
	al.Event("server.start")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); recoverAudit(ctx, al, time.Millisecond, log, m) }()
	waitUntil(t, "the audit log recovers", func() bool { return !al.Failing() })
	cancel()
	<-done
	if n := strings.Count(logs.String(), taskPanicked); n != 1 {
		t.Errorf("%d reports of a panic, want 1:\n%s", n, logs.String())
	}
	if n := al.WriteErrors(); n != 2 {
		t.Errorf("%d failed writes, want 2: the one that panicked counts", n)
	}
}

// So does the one that watches the host certificates.
func TestWatchHostCertsPanic(t *testing.T) {
	t.Parallel()

	ca, key := newSigner(t), newSigner(t)
	c := &ssh.Certificate{
		Key: key.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"h"},
		ValidBefore: uint64(time.Now().Add(10 * 24 * time.Hour).Unix()),
	}
	if err := c.SignCert(bytes.NewReader(make([]byte, 1024)), ca); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	calls := 0
	certs := func() []hostCert {
		if calls++; calls == 1 {
			panic("test")
		}
		return []hostCert{{"k-cert.pub", c}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchHostCerts(ctx, certs, nil, log, nil, time.Millisecond)
	}()
	waitUntil(t, "the notice of the next round", func() bool { return strings.Contains(logs.String(), "expires soon") })
	cancel()
	<-done
	if n := strings.Count(logs.String(), taskPanicked); n != 1 {
		t.Errorf("%d reports of a panic, want 1:\n%s", n, logs.String())
	}
}
