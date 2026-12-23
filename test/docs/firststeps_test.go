// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/cli"
	"github.com/o-kolomoiets/go-sftp-server/internal/sandbox"
)

// childEnv makes the test binary gosftpd itself, for TestFirstSteps:
// building the program again would take minutes on the slower runners.
const childEnv = "GOSFTPD_DOCS_TEST_CHILD"

func TestMain(m *testing.M) {
	sandbox.ProbeMain()
	if os.Getenv(childEnv) == "1" {
		os.Exit(cli.Run(context.Background(), os.Args))
	}
	os.Exit(m.Run())
}

// TestFirstSteps follows the first steps of README.md and docs/quickstart.md
// like a reader who has gosftpd and an SSH key pair and nothing else: the
// pages' own commands, in their order, in an empty home directory. Installing
// is left out, and the Docker part, which test/docker/run.sh runs.
func TestFirstSteps(t *testing.T) {
	t.Parallel()
	readme := readFile(t, "README.md")
	quickstart := readFile(t, "docs", "quickstart.md")

	t.Run("README, one minute", func(t *testing.T) {
		t.Parallel()
		r := newReader(t)
		b := blocks(t, readme, "## Try it in one minute", "sh", "console")
		server := b[0]
		for _, install := range []string{"go install " + module + "/cmd/gosftpd@latest", `export PATH="$PATH:$(go env GOPATH)/bin"`} {
			line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(install) + `.*\n`)
			if !line.MatchString(server) {
				t.Fatalf("the block has no line %q: update this test\n%s", install, server)
			}
			server = line.ReplaceAllString(server, "")
		}
		r.serve(r.home, server)
		r.write("report.pdf", "a report\n")
		r.console(r.home, b[1])
		r.wantFiles("inbox", "report.pdf")
	})

	t.Run("README, nine lines", func(t *testing.T) {
		t.Parallel()
		r := newReader(t)
		b := blocks(t, readme, "## A partner inbox in nine lines", "toml", "console", "console")
		if n := strings.Count(b[0], "\n"); n != 9 {
			t.Errorf("the partner inbox has %d lines, not nine", n)
		}
		// The directories of the page need root; the key is the reader's.
		here := strings.NewReplacer(
			"/srv/sftp", r.home+"/srv/sftp",
			"/var/lib/gosftpd", r.home+"/var/lib/gosftpd",
			"ssh-ed25519 AAAA... partner@laptop", strings.TrimSpace(r.read(".ssh/id_ed25519.pub")))
		r.write("gosftpd.toml", here.Replace(b[0]))
		r.console(r.home, here.Replace(b[1]))

		const login = "sftp -P 2022 partner@HOST"
		if !strings.Contains(readme, "`"+login+"`") {
			t.Fatalf("README.md does not say that the partner connects with %q: update this test", login)
		}
		r.write("report.pdf", "a report\n")
		out := r.console(r.home, "$ "+strings.Replace(login, "HOST", "localhost", 1)+"\n"+b[2])
		denied := 0
		for line := range strings.Lines(b[2]) {
			if line = strings.TrimSpace(line); strings.HasSuffix(line, "Permission denied") {
				denied++
				if !strings.Contains(out, line) {
					t.Errorf("the partner does not see the page's %q but\n%s", line, out)
				}
			}
		}
		if denied != 2 {
			t.Errorf("the page shows %d refusals, not the download's and the deletion's", denied)
		}
		r.wantFiles("srv/sftp/inbox", "report (1).pdf", "report.pdf")
	})

	t.Run("quickstart", func(t *testing.T) {
		t.Parallel()
		r := newReader(t)
		b := blocks(t, quickstart, "## One directory, no configuration", "sh", "text", "console")
		r.serve(r.home, b[0])
		r.write("notes.txt", "notes\n")
		r.console(r.home, b[2])
		r.wantFiles("share", "notes.txt")
		r.stop()

		b = blocks(t, quickstart, "## Several users with a configuration file", "sh", "sh", "sh")
		_, conf := r.run(r.home, b[0], "")
		r.serve(conf, b[1])
		r.run(r.home, b[2], "") // fails unless both can log in
		logins := strings.Split(strings.TrimSpace(b[2]), "\n")
		partner := logins[len(logins)-1]
		out, _ := r.run(r.home, partner, "put notes.txt\nget notes.txt copy.txt\n")
		if !strings.Contains(out, `remote open "/notes.txt": Permission denied`) {
			t.Errorf("partner may download:\n%s", out)
		}
		r.wantFiles("share", "notes (1).txt", "notes.txt")

		b = blocks(t, quickstart, "### Change something while it runs", "sh")
		const reloaded = `msg="configuration reloaded"`
		r.run(conf, b[0], "")
		r.waitFor(reloaded, 1)
		if out, _, err := r.try(r.home, partner, ""); err == nil {
			t.Errorf("partner, disabled, logs in:\n%s", out)
		}
		// What the page keeps conf for: a reload after an editor replaced
		// the configuration file.
		r.write("conf/new", "# edited\n"+r.read("conf/gosftpd.toml"))
		r.run(conf, "chmod 600 new && mv new gosftpd.toml && pkill -HUP -x gosftpd", "")
		r.waitFor(reloaded, 2)
	})
}

// blocks returns the text of the first fenced blocks below a heading of a
// page, which must have the languages langs.
func blocks(t *testing.T, page, heading string, langs ...string) []string {
	t.Helper()
	var got, text []string
	below, fenced := false, false
	for line := range strings.Lines(page) {
		switch {
		case strings.HasPrefix(line, "```"):
			if below && !fenced {
				got = append(got, strings.TrimSpace(line[len("```"):]))
				text = append(text, "")
			}
			fenced = !fenced
		case fenced:
			if below {
				text[len(text)-1] += line
			}
		case strings.HasPrefix(line, "#"):
			below = strings.TrimSpace(line) == heading
		}
	}
	if len(got) < len(langs) || !slices.Equal(got[:len(langs)], langs) {
		t.Fatalf("the blocks below %q are %q, want %q first: update this test", heading, got, langs)
	}
	return text[:len(langs)]
}

// A reader types commands in two terminals, the server's and the client's.
// So that they touch neither the account the test runs as nor the servers of
// other tests, some of them are stand-ins:
//   - gosftpd is this tree's, on a free port of 127.0.0.1;
//   - sftp is OpenSSH's with that port in the place of 2022 and the reader's
//     key and known_hosts: it takes the account's, whatever $HOME says;
//   - ssh-keygen does not ask for a passphrase;
//   - pkill sends its signal to the reader's server only;
//   - sudo runs the command as the reader.
type reader struct {
	t      *testing.T
	home   string
	stage  string // the stand-ins' directory: the server's process and port
	env    []string
	server chan error // the end of the server's commands
	kill   func()     // ends them at once
	log    *output    // what they printed
}

// output is what a running command has printed so far.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func newReader(t *testing.T) *reader {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the pages' commands need a POSIX shell")
	}
	if os.Getuid() == 0 {
		t.Skip("gosftpd serve refuses to run as root")
	}
	tool := map[string]string{}
	for _, name := range []string{"bash", "sftp", "ssh-keygen"} {
		path, err := exec.LookPath(name)
		if err != nil && os.Getenv("CI") != "" {
			t.Fatalf("%s is not installed: in CI this test must run", name)
		} else if err != nil {
			t.Skipf("%s is not installed", name)
		}
		tool[name] = path
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	r := &reader{t: t, home: filepath.Join(t.TempDir(), "home"), stage: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(r.home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.env = []string{
		"HOME=" + r.home, "USER=" + me.Username, "STAGE=" + r.stage, "LC_ALL=C",
		"PATH=" + r.stage + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	for name, script := range map[string]string{
		"gosftpd": `if [ "$1" = serve ]; then echo $$ >"$STAGE/pid"; fi
exec env ` + childEnv + `=1 GOSFTPD_LISTEN=127.0.0.1:0 '` + exe + `' "$@"`,
		"sftp": `args=()
for a in "$@"; do
	if [ "$a" = 2022 ]; then a=$(<"$STAGE/port"); fi
	args+=("$a")
done
exec '` + tool["sftp"] + `' -F /dev/null -o BatchMode=yes -o IdentityAgent=none \
	-o StrictHostKeyChecking=accept-new -o GlobalKnownHostsFile=/dev/null \
	-o UserKnownHostsFile="$HOME/.ssh/known_hosts" -o IdentityFile="$HOME/.ssh/id_ed25519" "${args[@]}"`,
		"ssh-keygen": `exec '` + tool["ssh-keygen"] + `' -q -N '' "$@"`,
		"pkill": `if [ "$*" != "-HUP -x gosftpd" ]; then echo "pkill $*: not the page's" >&2; exit 2; fi
kill -HUP "$(<"$STAGE/pid")"`,
		"sudo": `exec "$@"`,
	} {
		writeCommand(t, filepath.Join(r.stage, name), "#!"+tool["bash"]+"\n"+script+"\n")
	}
	r.run(r.home, "ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519", "")
	t.Cleanup(r.stop)
	return r
}

// command is a shell in dir that runs commands and stops at the first that
// fails.
func (r *reader) command(ctx context.Context, dir, commands string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "bash", "-euo", "pipefail", "-c", commands)
	cmd.Dir, cmd.Env = dir, r.env
	cmd.WaitDelay = time.Minute
	return cmd
}

// try runs commands in dir, with typed as the input of the programs they
// start, and returns what they printed and the directory they end in.
func (r *reader) try(dir, commands, typed string) (out, cwd string, err error) {
	r.t.Helper()
	cmd := r.command(r.t.Context(), dir, commands+"\npwd >\"$STAGE/cwd\"\n")
	cmd.Stdin = strings.NewReader(typed)
	b, err := cmd.CombinedOutput()
	if err != nil {
		return string(b), "", err
	}
	end, err := os.ReadFile(filepath.Join(r.stage, "cwd"))
	return string(b), strings.TrimSpace(string(end)), err
}

// run is try with commands that must succeed.
func (r *reader) run(dir, commands, typed string) (out, cwd string) {
	r.t.Helper()
	out, cwd, err := r.try(dir, commands, typed)
	if err != nil {
		r.t.Fatalf("%s\n%v\n%s\nthe server:\n%s", commands, err, out, r.printed())
	}
	return out, cwd
}

// console follows a console block in dir: it runs the commands after "$ ",
// each with the lines after "sftp> " below it as its input. The other lines
// show what the commands print.
func (r *reader) console(dir, block string) string {
	r.t.Helper()
	var commands, typed []string
	for line := range strings.Lines(block) {
		if command, ok := strings.CutPrefix(line, "$ "); ok {
			commands, typed = append(commands, command), append(typed, "")
		} else if input, ok := strings.CutPrefix(line, "sftp> "); ok {
			typed[len(typed)-1] += input
		}
	}
	if len(commands) == 0 {
		r.t.Fatalf("no command in\n%s", block)
	}
	var printed strings.Builder
	for i, command := range commands {
		if strings.HasPrefix(command, "gosftpd serve") {
			r.serve(dir, command)
			continue
		}
		out, _ := r.run(dir, command, typed[i])
		printed.WriteString(out)
	}
	return printed.String()
}

// listening matches the banner's lines with the server's address.
var listening = regexp.MustCompile(`(?m)^listen:  127\.0\.0\.1:(\d+)\nconnect: sftp -P `)

// serve runs commands that end with gosftpd serve, in dir, and returns once
// the server listens.
func (r *reader) serve(dir, commands string) {
	r.t.Helper()
	log, ended := &output{}, make(chan error, 1)
	// The test's context ends before stop, a cleanup, runs.
	ctx, kill := context.WithCancel(context.WithoutCancel(r.t.Context()))
	cmd := r.command(ctx, dir, commands)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		kill()
		r.t.Fatal(err)
	}
	go func() { ended <- cmd.Wait() }()
	r.server, r.kill, r.log = ended, kill, log
	r.waitUntil("its address", listening.MatchString)
	port := listening.FindStringSubmatch(log.String())[1]
	if err := os.WriteFile(filepath.Join(r.stage, "port"), []byte(port), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// printed is what the last server has printed.
func (r *reader) printed() string {
	if r.log == nil {
		return "(none)"
	}
	return r.log.String()
}

// waitFor waits until the server has printed text n times.
func (r *reader) waitFor(text string, n int) {
	r.t.Helper()
	r.waitUntil(strconv.Quote(text)+" "+strconv.Itoa(n)+" times", func(printed string) bool {
		return strings.Count(printed, text) >= n
	})
}

// waitUntil waits until what the server has printed is as done says.
func (r *reader) waitUntil(what string, done func(printed string) bool) {
	r.t.Helper()
	for end := time.Now().Add(time.Minute); !done(r.printed()); time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-r.server:
			r.kill()
			r.server = nil
			r.t.Fatalf("the server ended (%v):\n%s", err, r.printed())
		default:
		}
		if time.Now().After(end) {
			r.t.Fatalf("the server did not print %s in a minute:\n%s", what, r.printed())
		}
	}
}

// stop ends the server like Ctrl-C, which must end it without an error.
func (r *reader) stop() {
	r.t.Helper()
	if r.server == nil {
		return
	}
	defer func() {
		r.kill()
		r.server = nil
	}()
	pid, err := strconv.Atoi(strings.TrimSpace(r.readStage("pid")))
	if err != nil {
		r.t.Fatal(err)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := p.Signal(os.Interrupt); err != nil {
		r.t.Errorf("stop the server: %v", err)
	}
	select {
	case err := <-r.server:
		if err != nil {
			r.t.Errorf("the server ended with %v:\n%s", err, r.printed())
		}
	case <-time.After(time.Minute):
		r.t.Errorf("the server runs a minute after Ctrl-C:\n%s", r.printed())
		if err := p.Kill(); err != nil {
			r.t.Error(err)
		}
	}
}

// write creates a file of the reader's, by its path below the home directory.
func (r *reader) write(name, data string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.home, name), []byte(data), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// read returns a file of the reader's.
func (r *reader) read(name string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.home, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

// readStage returns a file that a stand-in wrote.
func (r *reader) readStage(name string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.stage, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

// wantFiles checks the names in a directory below the home directory.
func (r *reader) wantFiles(dir string, want ...string) {
	r.t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.home, dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s holds %q, want %q\nthe server:\n%s", dir, got, want, r.printed())
	}
}
