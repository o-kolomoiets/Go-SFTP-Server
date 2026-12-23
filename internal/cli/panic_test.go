// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// A panic while the configuration is read fails the reload, as any error
// does: the audit log and the metrics say so, and the next reload works.
func TestReloadPanic(t *testing.T) {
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
		getenv: func(string) string { panic("test") },
	}
	if ok, restart := r.reload(t.Context(), ""); ok || restart != nil {
		t.Errorf("reload() = %v, %v after a panic", ok, restart)
	}
	if want := `"event":"server.reload","result":"error","reason":"internal","duration_ms":`; !strings.Contains(events.String(), want) {
		t.Errorf("no %s in the audit log:\n%s", want, events.String())
	}
	for _, want := range []string{`level=ERROR msg="` + reloadPanicked + `" panic=`, "configuration reload failed; the running configuration stays"} {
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
