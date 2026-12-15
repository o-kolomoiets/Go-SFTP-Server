// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/o-kolomoiets/go-sftp-server"

func readDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "docs", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// backticked returns the `quoted` names in s.
func backticked(s string) []string {
	var names []string
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(s, -1) {
		names = append(names, m[1])
	}
	return names
}

// TestArchitecturePackages checks the package table of docs/architecture.md
// against the code: every package of cmd/ and internal/ has a row, and the
// row names exactly the packages of gosftpd it imports.
func TestArchitecturePackages(t *testing.T) {
	t.Parallel()
	doc := readDoc(t, "architecture.md")
	rows := map[string][]string{}
	row := regexp.MustCompile("(?m)^\\| `((?:cmd|internal)/[a-z0-9/]+)` \\|.*\\| ([^|]*) \\|$")
	for _, m := range row.FindAllStringSubmatch(doc, -1) {
		names := backticked(m[2])
		if strings.TrimSpace(m[2]) != "none" && len(names) == 0 {
			t.Errorf("%s: the imports cell %q is neither none nor a list", m[1], m[2])
		}
		rows[m[1]] = names
	}

	cmd := exec.CommandContext(t.Context(), "go", "list", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "./cmd/...", "./internal/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	code := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		pkg := strings.TrimPrefix(f[0], module+"/")
		imports := []string{}
		for _, imp := range f[1:] {
			if short, ok := strings.CutPrefix(imp, module+"/internal/"); ok {
				imports = append(imports, short)
			}
		}
		slices.Sort(imports)
		code[pkg] = imports
	}
	if len(code) < 15 {
		t.Fatalf("go list found only %d packages", len(code))
	}
	for pkg, imports := range code {
		named, ok := rows[pkg]
		if !ok {
			t.Errorf("docs/architecture.md has no row for %s", pkg)
			continue
		}
		slices.Sort(named)
		if !slices.Equal(named, imports) {
			t.Errorf("docs/architecture.md: %s imports %v, the table says %v", pkg, imports, named)
		}
	}
	for pkg := range rows {
		if _, ok := code[pkg]; !ok {
			t.Errorf("docs/architecture.md has a row for %s, which is not a package", pkg)
		}
	}
}

// TestDevelopmentMake checks that docs/development.md names every make
// target that has a description (## in the Makefile).
func TestDevelopmentMake(t *testing.T) {
	t.Parallel()
	doc := readDoc(t, "development.md")
	b, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	targets := regexp.MustCompile(`(?m)^([a-z][a-z0-9-]*):[^#\n]*##`).FindAllStringSubmatch(string(b), -1)
	if len(targets) < 10 {
		t.Fatalf("found only %d make targets", len(targets))
	}
	for _, m := range targets {
		if !strings.Contains(doc, "`make "+m[1]+"`") {
			t.Errorf("docs/development.md does not name `make %s`", m[1])
		}
	}
}

// TestDevelopmentCI checks that the table of CI jobs in
// docs/development.md has a row for every job of ci.yml, and no other.
func TestDevelopmentCI(t *testing.T) {
	t.Parallel()
	doc := readDoc(t, "development.md")
	b, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, jobs, ok := strings.Cut(string(b), "\njobs:\n")
	if !ok {
		t.Fatal("ci.yml has no jobs")
	}
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z0-9-]+):$`).FindAllStringSubmatch(jobs, -1) {
		want = append(want, m[1])
	}
	var got []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z0-9-]+)` \\|").FindAllStringSubmatch(doc, -1) {
		got = append(got, m[1])
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) < 15 || !slices.Equal(got, want) {
		t.Errorf("docs/development.md lists the CI jobs\n%v\nci.yml has\n%v", got, want)
	}
}
