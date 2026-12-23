// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var (
	codeBlock = regexp.MustCompile("(?s)```.*?```")
	codeSpan  = regexp.MustCompile("`[^`\n]*`")
	heading   = regexp.MustCompile(`(?m)^#{1,6} (.+)$`)
	mdLink    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// linkTarget matches the target of a Markdown link or image and of an
	// href or src attribute.
	linkTarget = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:href|src)="([^"]+)"`)
)

// anchors returns the anchors that GitHub gives the headings of a page: in
// lower case, without punctuation, with a hyphen for each space, and with
// -1, -2 and so on after the first heading of the same name. The value is
// the number of headings that give the anchor: a link to one that two share
// reaches the first, whichever it means.
func anchors(page string) map[string]int {
	out := map[string]int{}
	for _, m := range heading.FindAllStringSubmatch(codeBlock.ReplaceAllString(page, ""), -1) {
		text := mdLink.ReplaceAllString(m[1], "$1")
		slug := strings.Map(func(r rune) rune {
			switch {
			case r == ' ':
				return '-'
			case r == '-', r == '_', unicode.IsLetter(r), unicode.IsDigit(r):
				return unicode.ToLower(r)
			}
			return -1
		}, strings.TrimSpace(text))
		if n := out[slug]; n > 0 {
			out[slug+"-"+strconv.Itoa(n)] = 1
		}
		out[slug]++
	}
	return out
}

func TestAnchors(t *testing.T) {
	t.Parallel()
	got := anchors("# A `serve` flag: --dir\n```sh\n# not a heading\n```\n## [0.5.0] - 2026-11-03\n## See [x](y.md), too\n## See x, too\n")
	want := map[string]int{"a-serve-flag---dir": 1, "050---2026-11-03": 1, "see-x-too": 2, "see-x-too-1": 1}
	if !maps.Equal(got, want) {
		t.Errorf("anchors = %v, want %v", got, want)
	}
}

// markdownPages returns the text of the Markdown files of the repository's
// root and of docs/, by path.
func markdownPages(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(filepath.Join(root, "docs"), func(path string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".md") {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	pages := make(map[string]string, len(paths))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		pages[path] = string(b)
	}
	return pages
}

// TestDocLinks checks that every link within the repository, in the
// Markdown files of its root and of docs/, leads to a file that exists and,
// with a fragment, to a heading of that page. Links to other sites are not
// checked: the documentation checklist has them read by a person.
func TestDocLinks(t *testing.T) {
	t.Parallel()
	known := map[string]map[string]int{}
	checked := 0
	for page, b := range markdownPages(t) {
		text := codeSpan.ReplaceAllString(codeBlock.ReplaceAllString(b, ""), "")
		for _, m := range linkTarget.FindAllStringSubmatch(text, -1) {
			link := m[1] + m[2]
			if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
				continue
			}
			checked++
			path, fragment, _ := strings.Cut(link, "#")
			target := page
			if path != "" {
				target = filepath.Join(filepath.Dir(page), filepath.FromSlash(path))
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s links to %s: %v", page, link, err)
				continue
			}
			if fragment == "" || !strings.HasSuffix(target, ".md") {
				continue
			}
			if known[target] == nil {
				b, err := os.ReadFile(target)
				if err != nil {
					t.Fatal(err)
				}
				known[target] = anchors(string(b))
			}
			switch n := known[target][fragment]; {
			case n == 0:
				t.Errorf("%s links to %s, but that page has no such heading", page, link)
			case n > 1:
				t.Errorf("%s links to %s, but %d headings of that page share the anchor: rename one", page, link, n)
			}
		}
	}
	if checked < 200 {
		t.Errorf("only %d links checked: the pattern no longer matches them", checked)
	}
}
