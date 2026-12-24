// SPDX-License-Identifier: Apache-2.0

// Package gosftpdtest has helpers for the GUI's tests only: the gosftpd
// of this repository, keys, and OpenSSH sftp to connect with.
package gosftpdtest

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Build builds gosftpd from the repository at root, the parent module of
// the GUI's (the GUI runs the gosftpd of its own release), into a new
// temporary directory. clean removes it.
func Build(root string) (bin string, clean func(), err error) {
	dir, err := os.MkdirTemp("", "gosftpd-gui-test-")
	if err != nil {
		return "", nil, err
	}
	clean = func() { _ = os.RemoveAll(dir) }
	bin = filepath.Join(dir, "gosftpd")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", bin, "./cmd/gosftpd")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		clean()
		return "", nil, fmt.Errorf("building gosftpd: %w\n%s", err, out)
	}
	return bin, clean, nil
}

// SkipRoot skips a test as root: gosftpd refuses to run as root.
func SkipRoot(tb testing.TB) {
	tb.Helper()
	if os.Geteuid() == 0 {
		tb.Skip("gosftpd refuses to run as root")
	}
}

// FreePort returns a TCP port nobody listens on now.
func FreePort(tb testing.TB) int {
	tb.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

var keyMu sync.Mutex

// KeyPair makes an ed25519 key pair with ssh-keygen and returns the
// private key's file and the authorized_keys line.
func KeyPair(tb testing.TB) (file, pub string) {
	tb.Helper()
	keyMu.Lock()
	defer keyMu.Unlock()
	file = filepath.Join(tb.TempDir(), "id_ed25519")
	if out, err := exec.CommandContext(context.Background(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "test", "-f", file).CombinedOutput(); err != nil {
		tb.Skipf("ssh-keygen: %v %s", err, out)
	}
	data, err := os.ReadFile(file + ".pub")
	if err != nil {
		tb.Fatal(err)
	}
	return file, strings.TrimSpace(string(data))
}

// Reachable is a name of the server on all interfaces that its known_hosts
// line lists: host, the machine's name, if it resolves, else one of its
// addresses. Loopback addresses are not listed.
func Reachable(tb testing.TB, host string, addresses []string) string {
	tb.Helper()
	if _, err := net.DefaultResolver.LookupHost(tb.Context(), host); err == nil {
		return host
	}
	if len(addresses) == 0 {
		tb.Skip("the server has no name or address to connect to")
	}
	return addresses[0]
}

// sftp is OpenSSH sftp, reading a batch of commands from its stdin.
func sftp(tb testing.TB, host string, port int, knownHosts, user, key string, args ...string) *exec.Cmd {
	tb.Helper()
	return openSSH(tb, "sftp", host, port, knownHosts, user, key, append(args, "-b", "-")...)
}

// openSSH is a program of OpenSSH, sftp or ssh, as user with key on host and
// port. It checks the host key against the knownHosts line.
func openSSH(tb testing.TB, program, host string, port int, knownHosts, user, key string, args ...string) *exec.Cmd {
	tb.Helper()
	if _, err := exec.LookPath(program); err != nil {
		tb.Skip("no OpenSSH " + program)
	}
	known := filepath.Join(tb.TempDir(), "known_hosts")
	if err := os.WriteFile(known, []byte(knownHosts+"\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	args = append(args, "-i", key, "-o", "Port="+strconv.Itoa(port),
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+known,
		"-o", "BatchMode=yes", "-o", "LogLevel=ERROR", user+"@"+host)
	return exec.CommandContext(context.Background(), program, args...)
}

// Kept opens a connection as user with key that stays open without a
// session, as OpenSSH keeps one with ControlPersist, until end is called.
// run runs a batch of commands in a session on it.
func Kept(tb testing.TB, host string, port int, knownHosts, user, key string) (run func(batch string) (out string, err error), end func()) {
	tb.Helper()
	dir, err := os.MkdirTemp("/tmp", "ssh") //nolint:usetesting // the path of a socket has to be short
	if err != nil {
		tb.Fatal(err)
	}
	socket := filepath.Join(dir, "s")
	cmd := openSSH(tb, "ssh", host, port, knownHosts, user, key, "-M", "-N", "-o", "ControlPath="+socket)
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	end = sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(dir)
	})
	tb.Cleanup(end)
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Since(began) > 30*time.Second {
			tb.Fatal("ssh did not connect")
		}
	}
	return func(batch string) (string, error) {
		tb.Helper()
		cmd := sftp(tb, host, port, knownHosts, user, key, "-o", "ControlPath="+socket)
		cmd.Stdin = strings.NewReader(batch)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}, end
}

// Session opens an OpenSSH sftp session as user with key, which stays
// open until end is called: sftp reads its batch from a pipe that only
// end closes.
func Session(tb testing.TB, host string, port int, knownHosts, user, key string) (end func()) {
	tb.Helper()
	_, end = Commands(tb, host, port, knownHosts, user, key)
	return end
}

// Commands is Session with do, which runs a command in it, and returns once
// that has ended: well or not, which it does not tell.
func Commands(tb testing.TB, host string, port int, knownHosts, user, key string) (do func(command string), end func()) {
	tb.Helper()
	cmd := sftp(tb, host, port, knownHosts, user, key)
	in, err := cmd.StdinPipe()
	if err != nil {
		tb.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	var once sync.Once
	end = func() {
		once.Do(func() {
			_ = in.Close()
			_ = cmd.Wait() // the server may have cut it
		})
	}
	tb.Cleanup(end)
	ran, n := filepath.Join(tb.TempDir(), "ran"), 0
	do = func(command string) {
		tb.Helper()
		n++
		file := fmt.Sprintf("%s%d", ran, n)
		fmt.Fprintf(in, "-%s\n!touch %s\n", command, file)
		for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(file); err == nil {
				return
			}
			if time.Since(began) > 30*time.Second {
				tb.Fatalf("sftp did not run %q", command)
			}
		}
	}
	return do, end
}

// SlowUpload starts an upload to name that no test waits for: sftp sends
// 10 MB at 100 kB a second. The test cuts it off; its end kills sftp.
func SlowUpload(tb testing.TB, host string, port int, knownHosts, user, key, name string) {
	tb.Helper()
	file := filepath.Join(tb.TempDir(), "big")
	if err := os.WriteFile(file, make([]byte, 10_000_000), 0o600); err != nil {
		tb.Fatal(err)
	}
	cmd := sftp(tb, host, port, knownHosts, user, key, "-l", "800")
	cmd.Stdin = strings.NewReader("put " + file + " " + name + "\n")
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
}

// SFTP runs the batch commands with OpenSSH sftp as user with key, on
// host and port, checking the host key against the knownHosts line.
func SFTP(tb testing.TB, host string, port int, knownHosts, user, key, batch string) string {
	tb.Helper()
	out, err := TrySFTP(tb, host, port, knownHosts, user, key, batch)
	if err != nil {
		tb.Fatalf("sftp: %v\n%s", err, out)
	}
	return out
}

// TrySFTP is SFTP that may fail: a login refused, a command.
func TrySFTP(tb testing.TB, host string, port int, knownHosts, user, key, batch string) (out string, err error) {
	tb.Helper()
	cmd := sftp(tb, host, port, knownHosts, user, key)
	cmd.Stdin = strings.NewReader(batch)
	b, err := cmd.CombinedOutput()
	return string(b), err
}
