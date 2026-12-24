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
	"github.com/spf13/pflag"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/hostkey"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/server"
	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// openIn counts what this process has open in dir, where the system tells it
// (Linux). The garbage collector closes what nobody does, but later.
func openIn(dir string) (n int) {
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		if p, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && (p == dir || filepath.Dir(p) == dir) {
			n++
		}
	}
	return n
}

// A panic before the new configuration is put in use fails the reload, as any
// error does: the audit log and the metrics say so, nothing of the new
// configuration stays open, and the next reload works. After one that comes
// while the server takes it over, the mounts from before stay open: the server
// may go on with them.
func TestReloadPanic(t *testing.T) {
	t.Parallel()

	for name, spoil := range map[string]func(r *running){
		"the audit log is opened again": func(r *running) { r.out = nil },
		"the configuration is read":     func(r *running) { r.getenv = func(string) string { panic("test") } },
		"the switch is next":            func(*running) {}, // to a server that is nil
		"the server switches":           func(r *running) { r.srv = &server.Server{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name != "the configuration is read" {
				testutil.NeedMemoryFaults(t)
			}
			mounts, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: t.TempDir(), Options: vfs.DefaultMountOptions()}}, vfs.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer mounts.Close()
			dir, next := t.TempDir(), t.TempDir()
			if _, err := hostkey.Generate(filepath.Join(dir, "host_key")); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "gosftpd.toml"), `config_version = 1
[server]
host_keys = ["host_key"]
[mounts.next]
path = "`+filepath.ToSlash(next)+`"
[audit]
output = "audit.log"
[users.alice]
authorized_keys = ["`+authorizedKey(newSigner(t))+`"]
access = { next = "full" }
`)
			var o serveOptions
			flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
			serveFlags(flags, &o, false)
			o.config = filepath.Join(dir, "gosftpd.toml")
			var events, logs lockedBuffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			m := obs.NewMetrics("test")
			r := &running{
				log: log, al: audit.New(&events, log), out: &auditOutput{stdout: &events}, metrics: m, mounts: mounts, c: &config.Config{},
				flags: flags, opts: o, getenv: func(string) string { return "" }, disks: &config.Disks{Patience: diskPatience},
			}
			spoil(r)
			if ok, restart := r.reload(t.Context(), ""); ok || restart != nil {
				t.Errorf("reload() = %v, %v after a panic", ok, restart)
			}
			if _, err := os.Stat(filepath.Join(dir, "audit.log")); strings.Contains(name, "switch") && err != nil {
				t.Errorf("the reload did not open the new audit log: %v\n%s", err, logs.String())
			}
			failed := reloadFailed
			if name == "the server switches" {
				failed = reloadHalfWay
				if r.mounts == mounts || !mounts.Live() {
					t.Error("the mounts from before are closed, or the next reload would start from them")
				}
				r.release()
			} else if r.mounts != mounts || !mounts.Live() {
				t.Error("the mounts in use are not those from before")
			}
			if n, m := openIn(next), openIn(dir); n+m != 0 {
				t.Errorf("the new mount is open %d times, the new audit log %d times", n, m)
			}
			if want := `"event":"server.reload","result":"error","reason":"internal","duration_ms":`; !strings.Contains(events.String(), want) {
				t.Errorf("no %s in the audit log:\n%s", want, events.String())
			}
			for _, want := range []string{`level=ERROR msg="` + reloadPanicked + `" panic=`, failed} {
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

// One that comes while the new configuration is put in use may leave only a
// part of it in use. The log says so, and the next reload puts all of it in
// use, also after two such panics, and closes what was in use before each.
func TestReloadPanicHalfWay(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gosftpd.toml")
	key := newSigner(t)
	configure := func(name string) { // the user, the mount and the audit log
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
[audit]
output = "`+name+`.log"
[mounts.`+name+`]
path = "`+filepath.ToSlash(filepath.Join(dir, name))+`"
[users.`+name+`]
authorized_keys = ["`+authorizedKey(key)+`"]
access = { `+name+` = "full" }
`)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name+".log"))
		return string(b)
	}
	all := func() string { return read("old") + read("next") + read("new") }
	configure("old")
	ts := startServe(t, "--config", path)
	ts.panics = true
	once := openIn(filepath.Join(dir, "old"))

	for i, name := range []string{"old", "next"} {
		held, err := ts.login(name, key)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		configure([]string{"next", "new"}[i])
		ts.stderr.setTrap("closing connection") // held, which comes after the new users
		if ev := ts.reload(t, all); ev["result"] != "error" || ev["reason"] != "internal" {
			t.Errorf("server.reload = %v", ev)
		}
	}
	if log := ts.stderr.String(); !strings.Contains(log, reloadHalfWay) || strings.Contains(log, reloadFailed) {
		t.Errorf("the log does not say that some of the configuration may be in use:\n%s", log)
	}
	if ev := ts.reload(t, all); ev["result"] != "ok" || ev["disconnected"] == nil {
		t.Errorf("server.reload after the panics = %v\n%s", ev, ts.stderr.String())
	}
	if !strings.Contains(read("new"), `"event":"server.reload","result":"ok"`) {
		t.Errorf("the new audit.output is not in use:\n%s", all())
	}
	waitUntil(t, "the end of both connections", func() bool { return strings.Count(all(), `"event":"conn.close"`) == 2 })
	for _, name := range []string{"old", "next"} {
		if n := openIn(filepath.Join(dir, name)); n != 0 {
			t.Errorf("the mount %s is still open %d times", name, n)
		}
		if c, err := ts.login(name, key); err == nil {
			c.Close()
			t.Errorf("the configuration %s is in use", name)
		}
	}
	if n := openIn(filepath.Join(dir, "new")); n != once {
		t.Errorf("the mount new is open %d times, want %d", n, once)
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

// The way back works too: the reload after the panic starts from what is in
// use, and leaves the connections made in between their mounts.
func TestReloadPanicAndBack(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "gosftpd.toml")
	files(t, dir, map[string]string{"share/f": "", "extra/f": ""})
	alice := newSigner(t)
	configure := func(auditLog string, mounts ...string) {
		tables := make([]string, len(mounts))
		for i, m := range mounts {
			tables[i] = "[mounts." + m + "]\npath = \"" + filepath.ToSlash(filepath.Join(dir, m)) + "\"\n"
		}
		writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["host_key"]
host_key_auto_generate = true
[audit]
output = "`+auditLog+`"
[users.alice]
authorized_keys = ["`+authorizedKey(alice)+`"]
access = { `+strings.Join(mounts, ` = "full", `)+` = "full" }
`+strings.Join(tables, ""))
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return string(b)
	}
	both := func() string { return read("old.log") + read("new.log") }
	configure("old.log", "share")
	disks := newHungDisks()
	ts := startRunWith(t, disks.in, "serve", "--allow-root", "--config", path)
	ts.panics = true

	configure("new.log", "share", "extra")
	disks.hang("share")
	ts.stderr.setTrap("the mount stays as it was") // said once the audit log is the new one
	if ev := ts.reload(t, both); ev["reason"] != "internal" || !strings.Contains(read("new.log"), "server.reload") {
		t.Errorf("server.reload = %v", ev)
	}
	disks.answer("share")
	c := mustLogin(t, ts.addr, "alice", ssh.PublicKeys(alice))
	defer c.Close()

	// alice could change this audit log.
	configure("extra/audit.log", "share")
	if ev := ts.reload(t, both); ev["reason"] != "config" {
		t.Errorf("server.reload with an audit log in a mount in use = %v\n%s", ev, ts.stderr.String())
	}
	configure("old.log", "share")
	for range 2 {
		if ev := ts.reload(t, func() string { return read("old.log") }); ev["result"] != "ok" {
			t.Errorf("server.reload after the panic = %v\n%s", ev, ts.stderr.String())
		}
	}
	if err := c.Mkdir("/extra/dir"); err != nil {
		t.Errorf("a connection made after the panic lost its mount: %v", err)
	}
}

// What cannot be used keeps its running value: after the panic, that of the
// configuration that was being put in use. A stop closes what the reload has
// replaced.
func TestReloadPanicKeepsRunning(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, share := filepath.Join(dir, "gosftpd.toml"), filepath.Join(dir, "share")
	files(t, dir, map[string]string{"share/f": "", "hook.secret": strings.Repeat("secret", 6)})
	user := newSigner(t)
	configure := func(name, hook string) { // the user and the host key
		writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["`+name+`_key"]
host_key_auto_generate = true
[reload]
disconnect_removed_users = true
[mounts.share]
path = "`+filepath.ToSlash(share)+`"
[users.`+name+`]
authorized_keys = ["`+authorizedKey(user)+`"]
access = { share = "full" }
`+hook)
	}
	configure("old", "")
	ts := startServe(t, "--config", path)
	ts.panics = true
	halfWay := func(from string) {
		t.Helper()
		held, err := ts.login(from, user)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		ts.stderr.setTrap("closing connection") // held
		if ev := ts.reload(t, ts.stdout.String); ev["reason"] != "internal" {
			t.Errorf("server.reload = %v\n%s", ev, ts.stderr.String())
		}
	}

	const hook = "[[hooks]]\nname = \"notify\"\non = [\"fs.upload\"]\nwebhook = { url = \"http://127.0.0.1:9/\", secret_file = \"hook.secret\" }\n"
	next, err := hostkey.Generate(filepath.Join(dir, "next_key"))
	if err != nil {
		t.Fatal(err)
	}
	configure("next", hook)
	halfWay("old")
	files(t, dir, map[string]string{"next_key": "not a key", "hook.secret": "short"})
	for range 2 {
		if ev := ts.reload(t, ts.stdout.String); ev["result"] != "ok" {
			t.Errorf("server.reload after the panic = %v", ev)
		}
	}
	log := ts.stderr.String()
	for _, want := range []string{"the running host keys stay", `hook \"notify\" keeps its running secret`, `msg="host key" role=current fingerprint=` + ssh.FingerprintSHA256(next.PublicKey())} {
		if !strings.Contains(log, want) {
			t.Errorf("no %s in the log:\n%s", want, log)
		}
	}
	if n := strings.Count(log, `msg="host key"`); n != 1 {
		t.Errorf("the log names the new host key %d times, want once:\n%s", n, log)
	}
	if used, _ := ts.hostKeyOf(t, "next", user); !sameKeys(used, next.PublicKey()) {
		t.Errorf("the server has the host key %s", ssh.FingerprintSHA256(used))
	}

	configure("last", "")
	halfWay("next")
	if code := ts.stop(t); code != exitOK {
		t.Errorf("exit code %d", code)
	}
	if n := openIn(share); n != 0 {
		t.Errorf("the mount is still open %d times", n)
	}
}

// Looking at a disk may panic too: that counts as an answer, and the reload
// goes on.
func TestReloadDiskPanic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "share"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "gosftpd.toml"), `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["host_key"]
host_key_auto_generate = true
[mounts.share]
path = "`+filepath.ToSlash(filepath.Join(dir, "share"))+`"
[users.alice]
authorized_keys = ["`+authorizedKey(newSigner(t))+`"]
access = { share = "full" }
`)
	disks := &config.Disks{Patience: diskPatience, Look: func(string) { panic("test") }}
	ts := startRunWith(t, func(ctx context.Context) context.Context { return context.WithValue(ctx, disksKey{}, disks) },
		"serve", "--allow-root", "--config", filepath.Join(dir, "gosftpd.toml"))
	ts.panics = true
	if ev := ts.reload(t, ts.stdout.String); ev["result"] != "ok" {
		t.Errorf("server.reload = %v", ev)
	}
	if log := ts.stderr.String(); strings.Count(log, taskPanicked+`" panic=test`) != 1 || strings.Contains(log, "does not answer") {
		t.Errorf("want one report of the panic, and no silent disk:\n%s", log)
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
