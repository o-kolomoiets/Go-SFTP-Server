// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"regexp"
	"strings"
	"testing"
)

// tableDelimiter matches the second line of a Markdown table.
var tableDelimiter = regexp.MustCompile(`^\|(\s*:?-+:?\s*\|)+$`)

// brokenTables returns the lines of a page that begin with a pipe and that
// GitHub does not show as the author meant: rows without a header above
// them, as after a blank line inside a table, which become plain text, and
// rows with another number of cells than the header, whose last cells are
// empty or not shown at all.
func brokenTables(page string) []string {
	// Keep the lines of code blocks, but none that begins with a pipe.
	page = codeBlock.ReplaceAllStringFunc(page, func(block string) string {
		return strings.ReplaceAll(block, "|", " ")
	})
	cells := func(row string) int {
		return strings.Count(strings.ReplaceAll(row, `\|`, ""), "|") - 1
	}
	var broken []string
	lines := strings.Split(page, "\n")
	row := func(i int) string {
		if i < len(lines) {
			if line := strings.TrimSpace(lines[i]); strings.HasPrefix(line, "|") {
				return line
			}
		}
		return ""
	}
	for i := 0; i < len(lines); i++ {
		header := row(i)
		if header == "" {
			continue
		}
		table := tableDelimiter.MatchString(row(i + 1))
		for ; row(i) != ""; i++ {
			if !table || cells(row(i)) != cells(header) {
				broken = append(broken, row(i))
			}
		}
	}
	return broken
}

func TestBrokenTables(t *testing.T) {
	t.Parallel()
	const good = "| a | b |\n|---|:-:|\n| `x\\|y` | 2 |\n"
	for _, tt := range []struct {
		name, page string
		want       int
	}{
		{"a table", "Text\n\n" + good + "\nmore text\n", 0},
		{"in a list", "- item\n\n  | a |\n  |---|\n  | 1 |\n", 0},
		{"two tables", good + "\n" + good, 0},
		{"a pipe in a code block", "```sh\nls\n| wc\n```\n", 0},
		{"rows after a blank line", good + "\n| 3 | 4 |\n| 5 | 6 |\n", 2},
		{"a pipe that is not escaped", good + "| `x|y` | 2 |\n", 1},
		{"a missing cell", good + "| 3 |\n", 1},
	} {
		if got := brokenTables(tt.page); len(got) != tt.want {
			t.Errorf("%s: %d broken rows %q, want %d", tt.name, len(got), got, tt.want)
		}
	}
}

// TestTables checks the tables of every page with brokenTables.
func TestTables(t *testing.T) {
	t.Parallel()
	for path, page := range markdownPages(t) {
		for _, line := range brokenTables(page) {
			t.Errorf("%s: GitHub does not show this row as part of its table: %.100s", path, line)
		}
	}
}
