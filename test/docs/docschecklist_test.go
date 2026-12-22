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

// TestDocsChecklist checks that docs/docs-checklist.md has a table row for
// every page, example and picture under docs/, so that a full update of the
// documentation cannot miss a new one, and that every file a row names
// exists. The design decisions (docs/adr) and the raw benchmark data
// (docs/benchmarks) record a moment and are not updated.
func TestDocsChecklist(t *testing.T) {
	t.Parallel()
	const name = "docs-checklist.md"
	rows := map[string]bool{}
	for line := range strings.Lines(readDoc(t, name)) {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		first, _, _ := strings.Cut(strings.TrimPrefix(line, "| "), " |")
		for _, file := range backticked(first) {
			if strings.Contains(file, " ") { // a command
				continue
			}
			rows[file] = true
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
				t.Errorf("%s has a row for %s, which does not exist", name, file)
			}
		}
	}

	skipped := []string{"docs/adr", "docs/benchmarks"}
	kinds := []string{".md", ".yaml", ".gif", ".png", ".svg"}
	found := 0
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if slices.Contains(skipped, rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !slices.Contains(kinds, filepath.Ext(rel)) {
			return nil
		}
		found++
		if !rows[rel] {
			t.Errorf("%s has no row for %s", name, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 20 {
		t.Errorf("found only %d pages and pictures under docs", found)
	}
}

// TestDocsChecklistBase checks that docs/docs-checklist.md names the same
// commit as the last full update and in the commands that list what changed
// since.
func TestDocsChecklistBase(t *testing.T) {
	t.Parallel()
	doc := readDoc(t, "docs-checklist.md")
	last := regexp.MustCompile("(?m)^Last full update: `([0-9a-f]{7,40})`, [0-9]{4}-[0-9]{2}-[0-9]{2}, for v[0-9.]+\\.$").FindStringSubmatch(doc)
	base := regexp.MustCompile(`(?m)^BASE=([0-9a-f]{7,40})\b`).FindStringSubmatch(doc)
	if last == nil || base == nil {
		t.Fatalf("docs-checklist.md: last full update %q, BASE= %q; want both", last, base)
	}
	if last[1] != base[1] {
		t.Errorf("docs-checklist.md: the last full update is %s, but BASE=%s", last[1], base[1])
	}
}
