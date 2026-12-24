// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/config"
)

// hungDisks are disks of which some do not answer: those of the directories
// with a name given to hang, until it is given to answer.
type hungDisks struct {
	config.Disks
	mu   sync.Mutex
	hung map[string]chan struct{}
}

func newHungDisks() *hungDisks {
	d := &hungDisks{hung: map[string]chan struct{}{}}
	d.Patience = 50 * time.Millisecond
	d.Look = func(dir string) {
		d.mu.Lock()
		answer := d.hung[filepath.Base(dir)]
		d.mu.Unlock()
		if answer != nil {
			<-answer
		}
	}
	return d
}

func (d *hungDisks) hang(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hung[name] = make(chan struct{})
}

func (d *hungDisks) answer(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	close(d.hung[name])
	delete(d.hung, name)
}

func (d *hungDisks) in(ctx context.Context) context.Context {
	return context.WithValue(ctx, disksKey{}, &d.Disks)
}

// A disk that does not answer holds up no reload: its mount keeps the
// directory that is open, and everything else applies. A mount that is not
// open yet is left out, and served once its disk answers.
func TestServeReloadSilentDisk(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a directory that is open")
	}
	isolate(t)
	dir := t.TempDir()
	files(t, dir, map[string]string{"data/f": "data", "nas/f": "nas", "new/f": "new"})
	alice, bob := newSigner(t), newSigner(t)
	path := filepath.Join(dir, "gosftpd.toml")
	write := func(bobDisabled bool, mounts ...string) {
		tables := make([]string, len(mounts))
		for i, m := range mounts {
			tables[i] = "[mounts." + m + "]\npath = \"" + filepath.Join(dir, m) + "\"\n"
		}
		writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["state/host_key"]
host_key_auto_generate = true
[metrics]
listen = "127.0.0.1:0"
[reload]
disconnect_removed_users = true
[users.bob]
authorized_keys = ["`+authorizedKey(bob)+`"]
access = { data = "full" }
disabled = `+map[bool]string{true: "true", false: "false"}[bobDisabled]+`
[users.alice]
authorized_keys = ["`+authorizedKey(alice)+`"]
access = { `+strings.Join(mounts, ` = "full", `)+` = "full" }
`+strings.Join(tables, ""))
	}
	write(false, "data", "nas")
	disks := newHungDisks()
	ts := startRunWith(t, disks.in, "serve", "--allow-root", "--config", path)
	admin := "http://" + regexp.MustCompile(`metrics: http://(127\.0\.0\.1:\d+)/metrics`).FindStringSubmatch(ts.stderr.String())[1]
	// reload has the configuration read again; want is what the log says
	// about it, and unavailable names the mounts that are not served.
	reload := func(want string, unavailable ...string) map[string]any {
		t.Helper()
		before := len(ts.stderr.String())
		ev := ts.reload(t, ts.stdout.String)
		if names, _ := ev["mounts_unavailable"].(string); ev["result"] != "ok" || ev["restart_required"] != nil || names != strings.Join(unavailable, ",") {
			t.Errorf("server.reload = %v, want mounts_unavailable %q", ev, unavailable)
		}
		if log := ts.stderr.String()[before:]; !strings.Contains(log, want) {
			t.Errorf("no %q in the log:\n%s", want, log)
		}
		if v, ok := metric(t, admin, "gosftpd_mounts_unavailable"); !ok || int(v) != len(unavailable) {
			t.Errorf("gosftpd_mounts_unavailable = %v, want %q", v, unavailable)
		}
		return ev
	}
	reads := func(mount string) {
		t.Helper()
		c := mustLogin(t, ts.addr, "alice", ssh.PublicKeys(alice))
		defer c.Close()
		if got := getFile(t, c, "/"+mount+"/f"); got != mount {
			t.Errorf("%s: read %q", mount, got)
		}
	}

	held, err := ts.login("bob", bob)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	stays, err := ts.login("alice", alice)
	if err != nil {
		t.Fatal(err)
	}
	defer stays.Close()
	disks.hang("nas")
	// Whoever looked at it would find that it covers the configuration.
	if err := os.Rename(filepath.Join(dir, "nas"), filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(dir, "nas")); err != nil {
		t.Fatal(err)
	}
	write(true, "data", "nas")
	if ev := reload("mounts.nas.path: " + filepath.Join(dir, "nas") + " does not answer; the mount stays as it was"); ev["disconnected"] != 1.0 {
		t.Errorf("bob is still connected: %v", ev)
	}
	reads("nas")

	disks.hang("new")
	write(true, "data", "nas", "new")
	noAnswer := func(name string) string {
		return `mount \"` + name + `\" is unavailable: ` + filepath.Join(dir, name) + " does not answer: "
	}
	reload(noAnswer("new"), "new")
	reads("data")
	n := len(events(t, ts.stdout.String(), "server.reload"))
	disks.answer("new")
	waitUntil(t, "the new mount is served", func() bool {
		v, _ := metric(t, admin, "gosftpd_mounts_unavailable")
		return len(events(t, ts.stdout.String(), "server.reload")) == n+1 && v == 0
	})
	if ev := events(t, ts.stdout.String(), "server.reload")[n]; ev["trigger"] != "disk" || ev["mounts_unavailable"] != nil {
		t.Errorf("server.reload = %v, though every mount is served", ev)
	}
	reads("new")

	// Taken out of the configuration, it is open for alice's connection
	// only: put back, it is left out.
	write(true, "data")
	reload("configuration reloaded")
	write(true, "data", "nas")
	reload(noAnswer("nas"), "nas")
	stays.Close()
	// Taken out again, nothing waits for its disk.
	write(true, "data")
	reload("configuration reloaded")
	n = len(events(t, ts.stdout.String(), "server.reload"))
	disks.answer("nas")
	time.Sleep(100 * time.Millisecond)
	if got := len(events(t, ts.stdout.String(), "server.reload")); got != n {
		t.Errorf("%d reloads for a disk that no mount is on", got-n)
	}
	if code := ts.stop(t); code != exitOK {
		t.Errorf("exit %d", code)
	}
}

// A mount that stayed as it was while its disk did not answer is looked at
// once it does: gosftpd reads its configuration again by itself, and says so.
func TestServeReloadKeptMount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a directory that is open")
	}
	isolate(t)
	dir := t.TempDir()
	files(t, dir, map[string]string{"nas/f": "before", "again/f": "after"})
	alice := newSigner(t)
	path := filepath.Join(dir, "gosftpd.toml")
	writeFile(t, path, `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["state/host_key"]
host_key_auto_generate = true
[mounts.nas]
path = "`+filepath.Join(dir, "nas")+`"
[users.alice]
authorized_keys = ["`+authorizedKey(alice)+`"]
access = { nas = "full" }
`)
	disks := newHungDisks()
	ts := startRunWith(t, disks.in, "serve", "--allow-root", "--config", path)
	reads := func(want string) {
		t.Helper()
		c := mustLogin(t, ts.addr, "alice", ssh.PublicKeys(alice))
		defer c.Close()
		if got := getFile(t, c, "/f"); got != want {
			t.Errorf("read %q, want %q", got, want)
		}
	}
	disks.hang("nas")
	if err := os.Rename(filepath.Join(dir, "nas"), filepath.Join(dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "again"), filepath.Join(dir, "nas")); err != nil {
		t.Fatal(err)
	}
	if ev := ts.reload(t, ts.stdout.String); ev["result"] != "ok" || ev["trigger"] != nil {
		t.Errorf("server.reload = %v", ev)
	}
	reads("before")
	const again = "a disk that did not answer does now; reading the configuration again"
	if strings.Contains(ts.stderr.String(), again) {
		t.Errorf("%q in the log before the disk answers", again)
	}
	disks.answer("nas")
	waitUntil(t, "a reload", func() bool { return len(events(t, ts.stdout.String(), "server.reload")) > 1 })
	if ev := events(t, ts.stdout.String(), "server.reload")[1]; ev["result"] != "ok" || ev["trigger"] != "disk" {
		t.Errorf("server.reload = %v", ev)
	}
	if !strings.Contains(ts.stderr.String(), again) {
		t.Errorf("no %q in the log:\n%s", again, ts.stderr.String())
	}
	reads("after")
	if code := ts.stop(t); code != exitOK {
		t.Errorf("exit %d", code)
	}
}

// init takes a --dir directory whose disk does not answer for a missing one.
func TestInitSilentDisk(t *testing.T) {
	dir, _ := initSetup(t)
	files(t, dir, map[string]string{"state/": ""})
	disks := newHungDisks()
	disks.hang("docs")
	defer disks.answer("docs")
	docs := filepath.Join(dir, "docs")
	// Whoever looked at it would find that it covers the configuration.
	if err := os.Remove(docs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "state"), docs); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	o := initOptions{
		out: filepath.Join(dir, "state", "config.toml"), stateDir: filepath.Join(dir, "state"), noUser: true, noCreate: true,
		dirs: []string{"inbox=" + filepath.Join(dir, "inbox"), "docs=" + docs}, onConflict: "rename", auditOutput: "stdout", disks: &disks.Disks,
	}
	for _, force := range []bool{false, true} {
		o.force = force
		var stdout, stderr bytes.Buffer
		o.allowMissing = false
		if err := runInit(&stdout, &stderr, o); err == nil || !strings.Contains(err.Error(), docs+" does not answer: ") {
			t.Errorf("force %v: %v", force, err)
		}
		o.allowMissing = true
		if err := runInit(&stdout, &stderr, o); err != nil || !strings.Contains(stderr.String(), "warning: mount docs: "+docs+" does not answer: ") || strings.Contains(stderr.String(), "mount inbox") {
			t.Errorf("force %v, with --allow-missing: %v\n%s", force, err, stderr.String())
		}
		if m := initLoad(t, o.out).Mounts["docs"]; m == nil || m.Path != docs {
			t.Errorf("force %v: written as %+v", force, m)
		}
	}
}
