// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func compatibilityDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "docs", "compatibility.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// codeSources returns the Go files of cmd/ and internal/, tests aside.
func codeSources(t *testing.T) map[string]string {
	t.Helper()
	src := map[string]string{}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			src[path] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return src
}

// TestCompatibilityEnv checks that docs/compatibility.md names every
// environment variable that gosftpd's code (tests aside) names: those it
// reads by name and those it sets for a hook. The other direction: every
// GOSFTPD_ variable it names, and its few others, are in the code.
func TestCompatibilityEnv(t *testing.T) {
	t.Parallel()

	patterns := []*regexp.Regexp{
		regexp.MustCompile(`"(GOSFTPD_[A-Z_]+)[="]`), // "NAME", or "NAME="+value for a hook
		regexp.MustCompile(`"(SFTP_USERS|NOTIFY_SOCKET)"`),
		regexp.MustCompile(`(?:Getenv|LookupEnv)\("([A-Za-z_][A-Za-z0-9_]*)"\)`),
	}
	inCode := map[string]bool{}
	for _, src := range codeSources(t) {
		for _, re := range patterns {
			for _, m := range re.FindAllStringSubmatch(src, -1) {
				inCode[m[1]] = true
			}
		}
	}
	if len(inCode) < 15 {
		t.Fatalf("found only %d variables in the code: %v", len(inCode), inCode)
	}

	doc := compatibilityDoc(t)
	for v := range inCode {
		if !strings.Contains(doc, "`"+v+"`") {
			t.Errorf("docs/compatibility.md does not name %s", v)
		}
	}
	for _, m := range regexp.MustCompile("`(GOSFTPD_[A-Z_]+|SFTP_USERS|NOTIFY_SOCKET)`").FindAllStringSubmatch(doc, -1) {
		if !inCode[m[1]] {
			t.Errorf("docs/compatibility.md names %s, which the code neither reads nor sets", m[1])
		}
	}
}

// execForm parses the JSON array of a Dockerfile instruction in exec form.
func execForm(t *testing.T, line string) []string {
	t.Helper()
	_, rest, _ := strings.Cut(line, "[")
	var args []string
	if err := json.Unmarshal([]byte("["+rest), &args); err != nil {
		t.Fatalf("%q is not in exec form: %v", line, err)
	}
	return args
}

// docRow returns the second cell of the row of docs/compatibility.md's
// image table whose first cell is name.
func docRow(t *testing.T, doc, name string) string {
	t.Helper()
	_, row, ok := strings.Cut(doc, "\n| "+name+" | ")
	if !ok {
		t.Fatalf("docs/compatibility.md has no row %q", name)
	}
	row, _, _ = strings.Cut(row, "\n")
	return strings.TrimSuffix(row, " |")
}

// TestCompatibilityImage checks the image's user, ports, entrypoint,
// command, health check and directories in packaging/docker/Dockerfile
// against the table in docs/compatibility.md.
func TestCompatibilityImage(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join(root, "packaging", "docker", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	doc := compatibilityDoc(t)
	ticked := regexp.MustCompile("`([^`]+)`")
	cells := func(row string) []string {
		var out []string
		for _, m := range ticked.FindAllStringSubmatch(row, -1) {
			out = append(out, m[1])
		}
		return out
	}
	var entrypoint, cmd, health []string
	var dirs []string
	found := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		instr, args, _ := strings.Cut(line, " ")
		switch instr {
		case "USER":
			if got, want := docRow(t, doc, "The user"), "`"+args+"`"; got != want {
				t.Errorf("Dockerfile has USER %s; docs/compatibility.md says %s", args, got)
			}
		case "EXPOSE":
			ports := strings.Fields(args)
			var documented []string // the row's numbers, not the key it names
			for _, c := range cells(docRow(t, doc, "The ports")) {
				if regexp.MustCompile(`^[0-9]+$`).MatchString(c) {
					documented = append(documented, c)
				}
			}
			if !slices.Equal(ports, documented) {
				t.Errorf("Dockerfile exposes %v; docs/compatibility.md lists %v", ports, documented)
			}
		case "ENTRYPOINT":
			entrypoint = execForm(t, line)
		case "CMD":
			cmd = execForm(t, line)
		case "HEALTHCHECK":
			_, c, _ := strings.Cut(args, "CMD ")
			health = execForm(t, "CMD "+c)
		case "COPY":
			if f := strings.Fields(args); strings.HasSuffix(f[len(f)-1], "/") && f[len(f)-1] != "/" {
				dirs = append(dirs, strings.TrimSuffix(f[len(f)-1], "/"))
			}
		default:
			continue
		}
		found[instr] = true
	}
	for _, i := range []string{"USER", "EXPOSE", "ENTRYPOINT", "CMD", "HEALTHCHECK"} {
		if !found[i] {
			t.Errorf("no %s in the Dockerfile", i)
		}
	}

	want := "`" + strings.Join(entrypoint, " ") + "`, command `" + strings.Join(cmd, " ") + "`"
	if got := docRow(t, doc, "The binary and entrypoint"); got != want {
		t.Errorf("docs/compatibility.md says %s; the Dockerfile has %s", got, want)
	}
	if len(health) == 0 || len(entrypoint) == 0 || health[0] != entrypoint[0] {
		t.Errorf("the health check %v does not run the entrypoint %v", health, entrypoint)
	} else if got, want := docRow(t, doc, "The health check"), "`gosftpd "+strings.Join(health[1:], " ")+"`"; got != want {
		t.Errorf("docs/compatibility.md says %s; the Dockerfile runs %s", got, want)
	}
	for _, row := range []string{"The state directory", "The data"} {
		for _, d := range cells(docRow(t, doc, row)) {
			if !slices.Contains(dirs, d) {
				t.Errorf("docs/compatibility.md's %q is %s, which the Dockerfile does not create (it creates %v)", row, d, dirs)
			}
		}
	}
}
