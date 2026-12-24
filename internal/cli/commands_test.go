// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/o-kolomoiets/go-sftp-server/internal/atmoz"
	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

// golden compares got with testdata/name, or rewrites it with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s mismatch (run go test -update if intended)\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func authorizedKey(s ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
}

// isolate points HOME and the user config directory into a temporary
// directory, so that commands never touch the real ones.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "LocalAppData"))
	t.Setenv(config.EnvConfig, "")
	t.Setenv(config.EnvListen, "")
	t.Setenv(config.EnvLogLevel, "")
	t.Setenv(config.EnvLogFormat, "")
	// Atmoz mode's sources and conventions (ADR 0012).
	t.Setenv(atmoz.EnvUsers, "")
	t.Setenv(envImage, "")
	return home
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUserAddGolden(t *testing.T) {
	t.Parallel()

	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl partner@laptop"
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "partner.pub")
	writeFile(t, keyFile, "# partner's keys\n"+key+"\n\n")
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

	got, err := userBlock("partner-acme", userAddOptions{
		keys:      []string{keyFile, `from="10.0.0.0/8" ` + key},
		access:    []string{"inbox=upload", "My Docs=read", "public=list,read"},
		expires:   "72h",
		allowFrom: []string{"192.0.2.0/24"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "user-add.golden", got)

	// The block is valid TOML and decodes into a user.
	var parsed struct {
		Users map[string]config.User `toml:"users"`
	}
	if _, err := toml.Decode(got, &parsed); err != nil {
		t.Fatalf("output is not TOML: %v", err)
	}
	u := parsed.Users["partner-acme"]
	if len(u.AuthorizedKeys) != 2 || u.Access["My Docs"] != "read" || !u.Expires.Equal(now.Add(72*time.Hour)) {
		t.Errorf("decoded user = %+v", u)
	}
}

func TestUserAddErrors(t *testing.T) {
	t.Parallel()

	key := authorizedKey(newSigner(t))
	for _, args := range [][]string{
		{"user", "add", "Alice", "--key", key, "--access", "a=read"},
		{"user", "add", "alice", "--access", "a=read"},
		{"user", "add", "alice", "--key", key},
		{"user", "add", "alice", "--key", key, "--access", "a=admin"},
		{"user", "add", "alice", "--key", key, "--access", "noequals"},
		{"user", "add", "alice", "--key", key, "--access", "a=read", "--access", "a=full"},
		{"user", "add", "alice", "--key", "/no/such/file", "--access", "a=read"},
		{"user", "add", "alice", "--key", `command="sh" ` + key, "--access", "a=read"},
		{"user", "add", "alice", "--key", key, "--access", "a=read", "--expires", "-1h"},
		{"user", "add", "alice", "--key", key, "--access", "a=read", "--allow-from", "example.org"},
		{"user", "add", "alice", "--password-hash", "plaintext", "--access", "a=read"},
		{"user", "add"},
	} {
		if code, _, errOut := execute(t, args...); code != exitUsage {
			t.Errorf("%q: exit %d, want %d; stderr %s", args, code, exitUsage, errOut)
		}
	}
}

// A private key given as the public one, as text, on one line as a form
// field passes it, or in a file, is refused with what to give instead, and
// the error holds nothing of it.
func TestPrivateKeyRefused(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	const secret = "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW"
	private := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + secret + "\nQyNTUxOQAAACBSzZ\n-----END OPENSSH PRIVATE KEY-----\n"
	file := filepath.Join(dir, "id_ed25519")
	writeFile(t, file, private)
	out := filepath.Join(dir, "gosftpd.toml")
	for _, args := range [][]string{
		{"user", "add", "alice", "--access", "a=read", "--key", private},
		{"user", "add", "alice", "--access", "a=read", "--key", strings.ReplaceAll(private, "\n", " ")},
		{"user", "add", "alice", "--access", "a=read", "--key", file},
		{"init", "--out", out, "--user", "alice", "--authorized-keys", file, "--dir", "a=" + dir},
	} {
		code, stdout, stderr := execute(t, args...)
		if code != exitUsage || !strings.Contains(stderr, "this is a private key") || !strings.Contains(stderr, ".pub") {
			t.Errorf("%q: exit %d; stderr %s", args[:2], code, stderr)
		}
		if strings.Contains(stdout+stderr, secret[:20]) {
			t.Errorf("%q repeats the key: %s", args[:2], stderr)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("init wrote a configuration that cannot start")
	}
	// Text that is no key as a whole may be a piece of one: it is not
	// repeated either.
	const body = "QyNTUxOQAAACBSzZnOrrk2WwG"
	for name, arg := range map[string]string{
		"a line of base64":       body,
		"in quotes":              `"` + private + `"`,
		"in quotes, on one line": `"` + strings.ReplaceAll(private, "\n", " ") + `"`,
		"from its third line on": body + " -----END OPENSSH PRIVATE KEY-----",
		"below PuTTY's header":   "Encryption: none Private-Lines: 1 " + body,
		"too long for a name":    strings.Repeat(body, 60),
	} {
		code, stdout, stderr := execute(t, "user", "add", "alice", "--access", "a=read", "--key", arg)
		if code != exitUsage || !strings.Contains(stderr, "Error: --key: ") || strings.Contains(stdout+stderr, body[:12]) || strings.Contains(stdout+stderr, secret[:20]) {
			t.Errorf("%s: exit %d; stderr %s", name, code, stderr)
		}
	}
	// A file that is there and cannot be read says why, not where.
	if code, _, stderr := execute(t, "user", "add", "alice", "--access", "a=read", "--key", dir); code != exitUsage || !strings.Contains(stderr, "--key: cannot read the file: ") || strings.Contains(stderr, dir) {
		t.Errorf("a directory: exit %d; stderr %s", code, stderr)
	}
}

// The next steps that init prints can be pasted into a shell, whatever the
// names, and give a user of a read-only folder what that folder allows.
func TestInitNextSteps(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "my conf.toml")
	code, stdout, stderr := execute(t, "init", "--out", out, "--no-user", "--dir", "My Docs="+filepath.Join(dir, "docs"))
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{
		"  gosftpd user add NAME --key FILE --access 'My Docs=upload' --write --config '" + out + "'\n",
		"  gosftpd serve --config '" + out + "'\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
	code, stdout, stderr = execute(t, "init", "--out", out, "--force", "--no-user", "--dir", "docs="+filepath.Join(dir, "docs"), "--read-only", "docs")
	if code != exitOK || !strings.Contains(stdout, " --access docs=read --write") {
		t.Errorf("read-only: exit %d: %s%s", code, stdout, stderr)
	}
}

func TestInit(t *testing.T) {
	home := isolate(t)
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	writeFile(t, keys, authorizedKey(newSigner(t))+"\n")
	out := filepath.Join(dir, "gosftpd.toml")

	code, stdout, stderr := execute(t, "init", "--out", out, "--user", "alice",
		"--authorized-keys", keys, "--dir", "inbox="+filepath.Join(dir, "inbox"))
	if code != exitOK {
		t.Fatalf("init: exit %d: %s", code, stderr)
	}
	for _, want := range []string{"Created " + out, "mount inbox -> ", "Host key (generated)", "gosftpd config validate --check-fs"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
	if fi, err := os.Stat(out); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("config file: %v, %v", fi, err)
	}
	// users.d exists before the first start: under Landlock a directory
	// that appears later needs a restart.
	usersDir := filepath.Join(dir, "users.d")
	if fi, err := os.Stat(usersDir); err != nil || !fi.IsDir() || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700) {
		t.Errorf("users.d: %v, %v", fi, err)
	}
	if !strings.Contains(stdout, "Created "+usersDir) {
		t.Errorf("output does not name users.d:\n%s", stdout)
	}
	keyPath := filepath.Join(home, ".config", "gosftpd", "ssh_host_ed25519_key")
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		if _, err := os.Stat(keyPath); err != nil {
			t.Errorf("host key not generated: %v", err)
		}
	}

	// The result is valid, including the filesystem checks.
	if code, stdout, stderr := execute(t, "config", "validate", "--check-fs", "--config", out); code != exitOK || !strings.Contains(stdout, "OK (1 mounts, 1 users)") {
		t.Errorf("validate: exit %d\n%s%s", code, stdout, stderr)
	}
	// Never overwritten without --force.
	if code, _, stderr := execute(t, "init", "--out", out); code != exitUsage || !strings.Contains(stderr, "already exists") {
		t.Errorf("second init: exit %d: %s", code, stderr)
	}
	if code, _, stderr := execute(t, "init", "--out", out, "--force", "--authorized-keys", keys); code != exitOK {
		t.Errorf("init --force: exit %d: %s", code, stderr)
	}
}

func TestInitPlaceholderWithoutKeys(t *testing.T) {
	isolate(t)
	out := filepath.Join(t.TempDir(), "gosftpd.toml")
	code, stdout, stderr := execute(t, "init", "--out", out, "--user", "bob")
	if code != exitOK {
		t.Fatalf("init: exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "paste your public key") {
		t.Errorf("no hint about the missing key:\n%s", stdout)
	}
	code, _, stderr = execute(t, "config", "validate", "--config", out)
	if code != exitUsage || !strings.Contains(stderr, "users.bob.authorized_keys: entry 1 is a placeholder") {
		t.Errorf("validate: exit %d: %s", code, stderr)
	}
}

func TestConfigValidateErrors(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "gosftpd.toml")

	// DoD M2: a typo in a key gives exit 2 and names the key.
	writeFile(t, path, "config_version = 1\n[server]\nhost_keys = [\"/k\"]\n[mounts.m]\npath = \"/srv\"\nreadonly = true\n")
	code, _, stderr := execute(t, "config", "validate", "--config", path)
	if code != exitUsage || !strings.Contains(stderr, "unknown key mounts.m.readonly") {
		t.Errorf("typo: exit %d: %s", code, stderr)
	}

	writeFile(t, path, "config_version = 1\n[server]\nlisten = [\"nope\"]\n[mounts.m]\npath = \"rel\"\n[users.a]\naccess = { x = \"read\" }\n")
	code, _, stderr = execute(t, "config", "validate", "--config", path)
	if code != exitUsage {
		t.Errorf("exit %d", code)
	}
	for _, want := range []string{"4 problems:", "server.listen", "server.host_keys", "mounts.m.path", `users.a.access: unknown mount "x"`, "warning: users.a: no usable authorized_keys"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
}

// noSystemConfig skips tests that need the search order to find nothing.
func noSystemConfig(t *testing.T) {
	t.Helper()
	for _, p := range config.SearchPaths() {
		if filepath.IsAbs(p) && fileExists(p) {
			t.Skipf("%s exists on this machine", p)
		}
	}
}

func TestNoConfigFound(t *testing.T) {
	isolate(t)
	noSystemConfig(t)
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"serve", "--allow-root"}, {"config", "validate"}, {"config", "show"}, {"user", "list"}} {
		if code, _, stderr := execute(t, args...); code != exitUsage || !strings.HasPrefix(stderr, "Error: no configuration file found") || !strings.HasSuffix(stderr, wantHint) {
			t.Errorf("%q: exit %d: %s", args, code, stderr)
		}
	}
}

func TestUnknownSubcommands(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"config", "validat"}, {"user", "bogus"}, {"hostkey", "bogus"}} {
		if code, _, stderr := execute(t, args...); code != exitUsage || !strings.Contains(stderr, "unknown command") {
			t.Errorf("%q: exit %d: %s", args, code, stderr)
		}
	}
	for _, args := range [][]string{{"config"}, {"user"}, {"hostkey"}} {
		if code, stdout, _ := execute(t, args...); code != exitOK || !strings.Contains(stdout, "Available Commands") {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

func TestDottedUserNames(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	key := authorizedKey(newSigner(t))
	writeFile(t, keys, key+"\n")
	out := filepath.Join(dir, "gosftpd.toml")
	if code, _, stderr := execute(t, "init", "--out", out, "--user", "john.doe", "--authorized-keys", keys, "--dir", "data="+filepath.Join(dir, "data")); code != exitOK {
		t.Fatalf("init: exit %d: %s", code, stderr)
	}
	code, stdout, _ := execute(t, "user", "add", "mary.jane", "--key", key, "--access", "data=upload")
	if code != exitOK {
		t.Fatalf("user add: exit %d", code)
	}
	f, err := os.OpenFile(out, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(stdout); err != nil {
		t.Fatal(err)
	}
	f.Close()
	c, err := config.Load(out)
	if err != nil {
		t.Fatal(err)
	}
	if c.Users["john.doe"] == nil || c.Users["mary.jane"] == nil {
		t.Errorf("users = %v", c.Users)
	}
	if code, _, stderr := execute(t, "config", "validate", "--config", out); code != exitOK {
		t.Errorf("validate: exit %d: %s", code, stderr)
	}
}

func TestInitRejectsBadMountNames(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	for _, dirs := range [][]string{
		{"--dir", filepath.Join(dir, "a", "share"), "--dir", filepath.Join(dir, "b", "share")},
		{"--dir", "x=" + filepath.Join(dir, "x"), "--dir", "X=" + filepath.Join(dir, "y")},
		{"--dir", filepath.Join(dir, ".hidden")},
	} {
		out := filepath.Join(dir, "gosftpd.toml")
		args := append([]string{"init", "--out", out, "--user", "u"}, dirs...)
		if code, _, stderr := execute(t, args...); code != exitUsage {
			t.Errorf("%q: exit %d: %s", dirs, code, stderr)
		}
		if fileExists(out) {
			t.Errorf("%q: config written", dirs)
		}
	}
}

func TestServeFlagErrorsNameTheFlag(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for flag, args := range map[string][]string{
		"--on-conflict": {"serve", "--dir", dir, "--on-conflict", "merge", "--allow-root"},
		"--log-level":   {"serve", "--dir", dir, "--log-level", "loud", "--allow-root"},
		"--log-format":  {"serve", "--dir", dir, "--log-format", "xml", "--allow-root"},
	} {
		if code, _, stderr := execute(t, args...); code != exitUsage || !strings.Contains(stderr, flag) {
			t.Errorf("%s: exit %d: %s", flag, code, stderr)
		}
	}
	home := filepath.Join(dir, "{user}")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := execute(t, "serve", "--dir", home, "--allow-root"); code != exitUsage || !strings.Contains(stderr, "need a configuration file") {
		t.Errorf("--dir {user}: exit %d: %s", code, stderr)
	}
}

func TestConfigShowAndExample(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "gosftpd.toml")
	writeFile(t, path, "config_version = 1\n[server]\nhost_keys = [\"k\"]\n[mounts.m]\npath = \""+filepath.ToSlash(filepath.Join(dir, "m"))+"\"\n")
	t.Setenv(config.EnvListen, "127.0.0.1:2222")

	code, stdout, stderr := execute(t, "config", "show", "--config", path)
	if code != exitOK {
		t.Fatalf("show: exit %d: %s", code, stderr)
	}
	for _, want := range []string{`listen = ["127.0.0.1:2222"]`, `on_conflict = "rename"`, `umask = "0027"`, "[mounts.m]"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("show lacks %q:\n%s", want, stdout)
		}
	}

	for _, args := range [][]string{{"config", "example"}, {"config", "example", "--full"}} {
		code, stdout, _ := execute(t, args...)
		full := len(args) == 3
		if code != exitOK || stdout != string(config.Example(full)) {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

func TestUserList(t *testing.T) {
	isolate(t)
	hash, err := auth.HashPassword([]byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keys := filepath.Join(dir, "bob.pub")
	writeFile(t, keys, authorizedKey(newSigner(t))+"\n"+authorizedKey(newSigner(t))+"\n")
	path := filepath.Join(dir, "gosftpd.toml")
	writeFile(t, path, `config_version = 1
[server]
host_keys = ["/k"]
[mounts.m]
path = "/srv/m"
[users.alice]
authorized_keys = ["`+authorizedKey(newSigner(t))+`"]
access = { m = "full" }
[users.bob]
authorized_keys_file = "bob.pub"
expires = 2001-01-01T00:00:00Z
access = { m = "upload" }
[users.carol]
disabled = true
access = { m = "read" }
[users.dave]
password_hash = "`+hash+`"
access = { m = "upload" }
`)
	code, stdout, stderr := execute(t, "user", "list", "--config", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	space := regexp.MustCompile(`\s+`)
	got := make([]string, len(lines))
	for i, l := range lines {
		got[i] = space.ReplaceAllString(strings.TrimSpace(l), " ")
	}
	want := []string{
		"USER ACCESS KEYS CERT PASSWORD EXPIRES STATUS",
		"alice m=full 1 - - - active",
		"bob m=upload 2 - - 2001-01-01T00:00:00Z expired",
		"carol m=read 0 - - - disabled",
		"dave m=upload 0 - off - active",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("user list:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// With passwords only, keys are off.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(data)+"[auth]\nmethods = [\"password\"]\n")
	_, stdout, _ = execute(t, "user", "list", "--config", path)
	for _, want := range []string{"alice m=full off - - - active", "dave m=upload off - yes - active"} {
		if !strings.Contains(space.ReplaceAllString(stdout, " "), want) {
			t.Errorf("password-only user list lacks %q:\n%s", want, stdout)
		}
	}
}

func TestHostkeyGenerate(t *testing.T) {
	t.Parallel()

	out := filepath.Join(t.TempDir(), "key")
	code, stdout, stderr := execute(t, "hostkey", "generate", "--type", "ecdsa", "--out", out)
	if code != exitOK || !strings.HasPrefix(stdout, "SHA256:") {
		t.Fatalf("exit %d: %s%s", code, stdout, stderr)
	}
	if code, _, stderr := execute(t, "hostkey", "generate", "--out", out); code != exitUsage || !strings.Contains(stderr, "already exists") {
		t.Errorf("overwrite: exit %d: %s", code, stderr)
	}
	if code, _, _ := execute(t, "hostkey", "generate", "--type", "dsa", "--out", out+"2"); code != exitUsage {
		t.Errorf("dsa: exit %d", code)
	}
}

func TestCompletion(t *testing.T) {
	t.Parallel()

	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		code, stdout, _ := execute(t, "completion", shell)
		if code != exitOK || !strings.Contains(stdout, "gosftpd") {
			t.Errorf("completion %s: exit %d", shell, code)
		}
	}
}

func TestServeFlagsNeedDir(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "gosftpd.toml")
	writeFile(t, path, "config_version = 1\n")
	for _, args := range [][]string{
		{"serve", "--config", path, "--user", "alice"},
		{"serve", "--config", path, "--authorized-keys", path},
		{"serve", "--config", path, "--dir", dir},
	} {
		if code, _, stderr := execute(t, args...); code != exitUsage {
			t.Errorf("%q: exit %d: %s", args, code, stderr)
		}
	}
}

// sftpConn is an SFTP client with its connection.
type sftpConn struct {
	*sftp.Client
	conn *ssh.Client
}

// Close closes the client and the connection; serve's shutdown would wait
// for an open one.
func (c *sftpConn) Close() {
	_ = c.Client.Close()
	_ = c.conn.Close()
}

// putFile uploads data to path.
func putFile(c *sftpConn, path, data string) error {
	f, err := c.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// logged returns msg as the text log writes it in a quoted value, such as
// the detail of a configuration warning: a Windows path's backslashes are
// doubled there.
func logged(msg string) string {
	q := strconv.Quote(msg)
	return q[1 : len(q)-1]
}

// mentions reports whether the log names path: in the banner as it is,
// in a quoted value as logged writes it.
func mentions(logs, path string) bool {
	return strings.Contains(logs, path) || strings.Contains(logs, logged(path))
}

// waitLog waits until the log holds s.
func waitLog(t *testing.T, logs func() string, s string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(logs(), s) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in:\n%s", s, logs())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockedBuffer is a bytes.Buffer safe for concurrent use; writes can be
// made to fail, and one to panic.
type lockedBuffer struct {
	mu   sync.Mutex
	b    bytes.Buffer
	fail bool
	trap string // the text at which the next write with it panics
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail {
		return 0, syscall.ENOSPC
	}
	if b.trap != "" && bytes.Contains(p, []byte(b.trap)) {
		b.trap = ""
		panic("test")
	}
	return b.b.Write(p)
}

func (b *lockedBuffer) setTrap(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trap = text
}

func (b *lockedBuffer) setFail(v bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = v
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestServeMinimalExample runs the minimal example configuration end to end,
// with the key placeholder and paths filled in as a user would.
func TestServeMinimalExample(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	user := newSigner(t)
	data := string(config.Example(false))
	data = strings.Replace(data, "<paste your public key, e.g. ~/.ssh/id_ed25519.pub>", authorizedKey(user), 1)
	data = strings.Replace(data, "/var/lib/gosftpd/ssh_host_ed25519_key", filepath.ToSlash(filepath.Join(dir, "state", "host_key")), 1)
	data = strings.Replace(data, `path = "/srv/sftp"`, `path = "`+filepath.ToSlash(filepath.Join(dir, "data"))+`"`, 1)
	data = strings.Replace(data, `[":2022"]`, `["127.0.0.1:0"]`, 1)
	path := filepath.Join(dir, "gosftpd.toml")
	writeFile(t, path, data)

	ctx, cancel := context.WithCancel(t.Context())
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve", "--config", path, "--allow-root"}, &stdout, &stderr) }()

	addrRE := regexp.MustCompile(`listen:\s+(127\.0\.0\.1:\d+)`)
	var addr string
	// A minute: under -race, beside the package's parallel tests, a loaded
	// macOS runner has taken more than 10 seconds to print it.
	deadline := time.Now().Add(time.Minute)
	for addr == "" {
		if m := addrRE.FindStringSubmatch(stderr.String()); m != nil {
			addr = m[1]
		}
		select {
		case code := <-done:
			t.Fatalf("serve exited with %d:\n%s", code, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("no listen address in:\n%s", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	conn, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(user)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := sftp.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.Create("/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	conn.Close()

	if got, err := os.ReadFile(filepath.Join(dir, "data", "hello.txt")); err != nil || string(got) != "hello" {
		t.Errorf("uploaded file = %q, %v", got, err)
	}
	cancel()
	if code := <-done; code != exitOK {
		t.Errorf("serve exit code %d:\n%s", code, stderr.String())
	}
	for _, event := range []string{`"event":"server.start"`, `"event":"fs.upload"`, `"user":"alice"`, `"event":"server.stop"`} {
		if !strings.Contains(stdout.String(), event) {
			t.Errorf("audit log lacks %s:\n%s", event, stdout.String())
		}
	}
}
