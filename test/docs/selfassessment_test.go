// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSelfAssessmentReferences keeps docs/security/self-assessment.md tied
// to the code: every test or fuzz target it names exists, every file or
// directory it names exists, and every link reaches a file and heading.
func TestSelfAssessmentReferences(t *testing.T) {
	t.Parallel()

	const name = "security/self-assessment.md"
	doc := readDoc(t, name)

	tests := testFuncs(t)
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	testName := regexp.MustCompile(`^(Test|Fuzz)[A-Z][A-Za-z0-9_]*$`)
	rootFile := regexp.MustCompile(`^[.A-Za-z0-9_-]+\.(mod|md|yml|yaml)$`)
	named := 0
	for _, b := range backticked(doc) {
		switch {
		case testName.MatchString(b):
			named++
			if !tests[b] {
				t.Errorf("%s names %s, which is no test or fuzz target", name, b)
			}
		case strings.Contains(string(goMod), b):
			// a module, such as pkg/sftp
		case strings.Contains(b, "/") && !strings.ContainsAny(b, " @=") && !strings.HasPrefix(b, "/"):
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(b))); err != nil {
				t.Errorf("%s names %s, which does not exist", name, b)
			}
		case rootFile.MatchString(b):
			_, err1 := os.Stat(filepath.Join(root, b))
			_, err2 := os.Stat(filepath.Join(root, ".github", "workflows", b))
			if err1 != nil && err2 != nil {
				t.Errorf("%s names %s, which is neither at the top nor a workflow", name, b)
			}
		}
	}
	if named < 50 {
		t.Errorf("%s names %d tests; the parser misses them", name, named)
	}

	dir := filepath.Join(root, "docs", filepath.Dir(name))
	for _, m := range regexp.MustCompile(`\]\(([^)#]*)(?:#([^)]+))?\)`).FindAllStringSubmatch(doc, -1) {
		target, frag := m[1], m[2]
		if strings.Contains(target, "://") {
			continue
		}
		file := filepath.Join(dir, filepath.FromSlash(target))
		if target == "" {
			file = filepath.Join(root, "docs", name)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("%s links %s, which cannot be read: %v", name, m[0], err)
			continue
		}
		if frag != "" && !headings(string(data))[frag] {
			t.Errorf("%s links %s: no heading has that anchor", name, m[0])
		}
	}
}

// testFuncs returns the names of the test and fuzz functions of the
// repository.
func testFuncs(t *testing.T) map[string]bool {
	t.Helper()
	decl := regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)[A-Za-z0-9_]*)\(`)
	names := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata"):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(p, "_test.go"):
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range decl.FindAllStringSubmatch(string(src), -1) {
			names[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// headings returns the anchors GitHub gives the headings of a Markdown
// text, outside code blocks.
func headings(text string) map[string]bool {
	anchors := map[string]bool{}
	heading := regexp.MustCompile(`^#{1,6} (.+)$`)
	fenced := false
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if m := heading.FindStringSubmatch(line); m != nil && !fenced {
			anchors[anchor(m[1])] = true
		}
	}
	return anchors
}
