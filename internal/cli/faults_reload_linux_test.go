// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/hostkey"
	"github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"
)

// faultyReload reloads a configuration that replaces nearly everything.
// Whatever a panic does to it, users can work, the next reload puts all of
// that configuration in use, and one more all of the first one again.
func faultyReload(t *testing.T, with faultClients, during func(func()) bool, res *fault.Result) {
	t.Helper()
	reloadWithFault(t, with, during, res, false)
}

// faultyReloadSilentDisk is faultyReload while the disk of a mount that both
// configurations have does not answer.
func faultyReloadSilentDisk(t *testing.T, with faultClients, during func(func()) bool, res *fault.Result) {
	t.Helper()
	reloadWithFault(t, with, during, res, true)
}

// A side is one of the two configurations: its audit log, its user, and its
// mount beside the one that both have.
type side struct {
	name, user, mount string
	key               ssh.Signer
	more              string
}

// twoSided is a server that is reloaded with one side after the other.
type twoSided struct {
	*testServer
	dir    string
	hook   string
	disks  *hungDisks
	perDir int // how many descriptors the server has of a mount's directory
}

func reloadWithFault(t *testing.T, with faultClients, during func(func()) bool, res *fault.Result, silent bool) {
	t.Helper()
	a := side{name: "a", user: "alice", mount: "old", key: with.alice}
	b := side{name: "b", user: "bob", mount: "new", key: with.bob, more: `[log]
level = "debug"
[[hooks]]
name = "more"
on = ["fs.mkdir"]
exec = { argv = ["/bin/true"] }
`}
	s := &twoSided{dir: t.TempDir(), hook: with.hook, disks: newHungDisks()}
	s.disks.Patience = 15 * time.Millisecond
	files(t, s.dir, map[string]string{
		"both/": "", "old/": "", "new/": "",
		"a.secret": strings.Repeat("a", 40), "b.secret": strings.Repeat("b", 40),
	})
	for _, k := range []string{"host_key", "next"} {
		if _, err := hostkey.Generate(filepath.Join(s.dir, k)); err != nil {
			t.Fatal(err)
		}
	}
	s.configure(t, a)
	s.testServer = startRunWith(t, s.disks.in, "serve", "--allow-root", "--config", filepath.Join(s.dir, "gosftpd.toml"))
	s.panics = true
	s.perDir = s.open("both")
	base := runtime.NumGoroutine()

	// A session that a reload to b ends, and one that fails does not.
	held, err := s.login(a.user, a.key)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	c, err := sftp.NewClient(held)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	s.configure(t, b)
	if silent {
		s.disks.hang("both")
	}
	event := ""
	panicked := during(func() {
		_, event = s.reloadOnce()
		time.Sleep(3 * time.Millisecond) // for what a reload does afterwards
	})
	if event == "" {
		res.Add(fault.Unreported, "no server.reload event")
	}
	log := s.stderr.String()
	switch {
	case strings.Contains(log, reloadHalfWay):
		if s.works(a, a.mount) != nil && s.works(b, b.mount) != nil {
			res.Add(fault.Breaks, "half way: nobody can work")
		}
	case strings.Contains(log, reloadFailed):
		s.openAtMost(map[string]int{b.mount: 0, "b.log": 0}, "after the failed reload", res)
		if err := s.works(a, a.mount); err != nil {
			res.Add(fault.Breaks, "after the failed reload: "+err.Error())
		}
		if err := c.Mkdir("/old/held"); err != nil {
			res.Add(fault.Breaks, "the failed reload ended a session: "+err.Error())
		}
		if s.works(b, b.mount) == nil {
			res.Add(fault.Breaks, "the failed reload let in a new user")
		}
	case event != "" && !strings.Contains(event, `"result":"ok"`):
		res.Add(fault.Unreported, "the log does not say that the reload failed: "+event)
	}
	if silent {
		s.disks.answer("both")
	}

	for _, now := range []side{b, a, b, a} {
		s.configure(t, now)
		in, event := s.reloadOnce()
		if silent && !strings.Contains(event, `"result":"ok"`) { // may be the one that gosftpd makes when the disk answers
			in, event = s.reloadOnce()
		}
		if !strings.Contains(event, `"result":"ok"`) || in != now.name+".log" {
			res.Add(fault.Breaks, fmt.Sprintf("the next reload, to %s: %q in %q", now.name, event, in))
		}
		other := a
		if now.name == a.name {
			other = b
		}
		s.uses(now, other, res)
	}
	c.Close()
	held.Close()
	goroutinesLeft(base, res)
	s.reported(panicked, res)
}

// configure writes the configuration of a side, with the next host key only
// in b.
func (s *twoSided) configure(t *testing.T, c side) {
	t.Helper()
	next, key := filepath.Join(s.dir, "next"), filepath.Join(s.dir, "host_key.next")
	if c.name == "b" {
		b, err := os.ReadFile(next)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, key, string(b))
	} else {
		_ = os.Remove(key)
	}
	writeFile(t, filepath.Join(s.dir, "gosftpd.toml"), `config_version = 1
[server]
listen = ["127.0.0.1:0"]
host_keys = ["host_key"]
landlock = "off"
[reload]
disconnect_removed_users = true
[metrics]
listen = "127.0.0.1:0"
[audit]
output = "`+c.name+`.log"
[mounts.both]
path = "`+filepath.Join(s.dir, "both")+`"
[mounts.`+c.mount+`]
path = "`+filepath.Join(s.dir, c.mount)+`"
[users.`+c.user+`]
authorized_keys = ["`+authorizedKey(c.key)+`"]
access = { both = "full", `+c.mount+` = "full" }
[[hooks]]
name = "notify"
on = ["fs.rename"]
webhook = { url = "`+s.hook+`", secret_file = "`+c.name+`.secret" }
`+c.more)
}

// audited returns the lines of an audit log that have the event name.
func (s *twoSided) audited(log, name string) (lines []string) {
	b, _ := os.ReadFile(filepath.Join(s.dir, log))
	for l := range strings.Lines(string(b)) {
		if strings.Contains(l, `"event":"`+name+`"`) {
			lines = append(lines, l)
		}
	}
	return lines
}

// reloadOnce reloads, and returns the event of it and the log that has it.
// Without an event in two seconds both are empty.
func (s *twoSided) reloadOnce() (log, event string) {
	logs := []string{"a.log", "b.log"}
	before := map[string]int{}
	for _, l := range logs {
		before[l] = len(s.audited(l, "server.reload"))
	}
	end := time.Now().Add(2 * time.Second)
	select {
	case s.hup <- syscall.SIGHUP:
	case <-time.After(time.Until(end)):
		return "", "" // nobody takes the signal
	}
	for ; time.Now().Before(end); time.Sleep(time.Millisecond) {
		for _, l := range logs {
			if evs := s.audited(l, "server.reload"); len(evs) > before[l] {
				return l, evs[len(evs)-1]
			}
		}
	}
	return "", ""
}

// works logs in the user of a side and changes something in a mount.
func (s *twoSided) works(c side, mount string) error {
	conn, err := s.login(c.user, c.key)
	if err != nil {
		return err
	}
	defer conn.Close()
	sc, err := sftp.NewClient(conn)
	if err != nil {
		return err
	}
	defer sc.Close()
	if err := sc.Mkdir("/" + mount + "/d"); err != nil {
		return err
	}
	return sc.RemoveDirectory("/" + mount + "/d")
}

// open returns how many descriptors this process has of a file or directory.
func (s *twoSided) open(name string) (n int) {
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		if path, err := os.Readlink("/proc/self/fd/" + fd.Name()); err == nil && path == filepath.Join(s.dir, name) {
			n++
		}
	}
	return n
}

// uses notes what of the side now is not in use, and what of the other is.
func (s *twoSided) uses(now, other side, res *fault.Result) {
	for _, mount := range []string{now.mount, "both"} {
		if err := s.works(now, mount); err != nil {
			res.Add(fault.Breaks, fmt.Sprintf("with %s, %s in %s: %v", now.name, now.user, mount, err))
		}
	}
	if s.works(other, other.mount) == nil {
		res.Add(fault.Breaks, fmt.Sprintf("with %s, %s still can log in", now.name, other.user))
	}
	accepted, closed := 0, 0
	for range 600 { // the last connections may still be ending
		accepted = len(s.audited("a.log", "conn.accept")) + len(s.audited("b.log", "conn.accept"))
		if closed = len(s.audited("a.log", "conn.close")) + len(s.audited("b.log", "conn.close")); closed == accepted {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if closed != accepted {
		res.Add(fault.Unreported, fmt.Sprintf("with %s: %d conn.accept, %d conn.close", now.name, accepted, closed))
	}
	s.openAtMost(map[string]int{
		"both": s.perDir, now.mount: s.perDir, other.mount: 0, now.name + ".log": 1, other.name + ".log": 0,
	}, "with "+now.name, res)
}

// openAtMost notes the files and directories that are open more often than
// wanted. The garbage collector closes those that nobody has any more.
func (s *twoSided) openAtMost(want map[string]int, when string, res *fault.Result) {
	for name, most := range want {
		n := s.open(name)
		for range 100 {
			if n <= most {
				break
			}
			runtime.GC()
			time.Sleep(5 * time.Millisecond)
			n = s.open(name)
		}
		if n > most {
			res.Add(fault.Leaves, fmt.Sprintf("%s, %s is open %d times, not %d", when, name, n, most))
		}
	}
}
