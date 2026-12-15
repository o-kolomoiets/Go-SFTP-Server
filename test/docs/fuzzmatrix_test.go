// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestFuzzMatrices checks that the nightly fuzz workflow and the CI fuzz
// smoke test both list every fuzz target in the repository, and nothing
// else: a target missing from them would never be fuzzed.
func TestFuzzMatrices(t *testing.T) {
	// Each target as "<module dir>|<package>|<name>", the way the matrices
	// write it: { dir: gui, pkg: ./internal/app, fn: FuzzFolderName }.
	var targets []string
	fuzzFunc := regexp.MustCompile(`(?m)^func (Fuzz\w+)\(`)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "testdata" || n == "node_modules" || (strings.HasPrefix(n, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dir := "."
		if rel == "gui" || strings.HasPrefix(rel, "gui/") {
			dir, rel = "gui", strings.TrimPrefix(strings.TrimPrefix(rel, "gui"), "/")
		}
		for _, m := range fuzzFunc.FindAllStringSubmatch(string(b), -1) {
			targets = append(targets, dir+"|./"+rel+"|"+m[1])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(targets)
	if len(targets) < 10 {
		t.Fatalf("found only %d fuzz targets: %q", len(targets), targets)
	}

	entry := regexp.MustCompile(`(?m)^\s*- \{ (?:dir: (\S+), )?pkg: (\S+), fn: (\w+) \}$`)
	for _, wf := range []string{"fuzz.yml", "ci.yml"} {
		b, err := os.ReadFile(filepath.Join(root, ".github", "workflows", wf))
		if err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, m := range entry.FindAllStringSubmatch(string(b), -1) {
			dir := m[1]
			if dir == "" {
				dir = "."
			}
			listed = append(listed, dir+"|"+m[2]+"|"+m[3])
		}
		slices.Sort(listed)
		for _, tg := range targets {
			if !slices.Contains(listed, tg) {
				t.Errorf("%s does not fuzz %s", wf, tg)
			}
		}
		for _, l := range listed {
			if !slices.Contains(targets, l) {
				t.Errorf("%s lists %s, which is not a fuzz target", wf, l)
			}
		}
	}
}
