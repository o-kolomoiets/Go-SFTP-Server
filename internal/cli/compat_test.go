// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/o-kolomoiets/go-sftp-server/internal/version"
)

// cliSurface lists every command with its usage line and flags, with their
// types and defaults: the command line that docs/compatibility.md makes part
// of the contract. It adds the help and completion commands first, which
// cobra otherwise adds only when it executes a command.
func cliSurface(root *cobra.Command) (string, []string) {
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	var b strings.Builder
	var paths []string
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		paths = append(paths, c.CommandPath())
		fmt.Fprintf(&b, "%s\n  usage: %s\n", c.CommandPath(), c.UseLine())
		var flags []string
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if f.Name == "help" {
				return
			}
			s := "--" + f.Name
			if f.Shorthand != "" {
				s += ", -" + f.Shorthand
			}
			s += " " + f.Value.Type()
			if f.DefValue != "" && f.DefValue != "[]" && f.DefValue != "false" {
				s += " (default " + f.DefValue + ")"
			}
			flags = append(flags, s)
		})
		slices.Sort(flags)
		for _, f := range flags {
			fmt.Fprintf(&b, "  %s\n", f)
		}
		subs := c.Commands()
		slices.SortFunc(subs, func(a, b *cobra.Command) int { return strings.Compare(a.Name(), b.Name()) })
		for _, s := range subs {
			walk(s)
		}
	}
	walk(root)
	return b.String(), paths
}

// TestCLISurface pins the commands, their arguments and their flags. The
// command line is part of the contract (docs/compatibility.md): a change
// here is either an addition or a deprecation, and goes into the
// CHANGELOG. Run go test -update to accept an intended change.
func TestCLISurface(t *testing.T) {
	t.Parallel()

	got, _ := cliSurface(NewRootCommand())
	golden(t, "cli-surface.golden", got)
}

// TestCompatibilityDocCoversCommands checks that docs/compatibility.md names
// every command, and that its table of commands names no command that does
// not exist. "gosftpd completion bash|zsh" names both shells.
func TestCompatibilityDocCoversCommands(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	var named []string
	for _, m := range regexp.MustCompile("`(gosftpd [a-z][^`]*)`").FindAllStringSubmatch(doc, -1) {
		words := strings.Fields(m[1])
		last := len(words) - 1
		for alt := range strings.SplitSeq(words[last], "|") {
			named = append(named, strings.Join(append(slices.Clone(words[:last]), alt), " "))
		}
	}
	_, paths := cliSurface(NewRootCommand())
	for _, p := range paths[1:] {
		if !slices.ContainsFunc(named, func(n string) bool { return n == p || strings.HasPrefix(n, p+" ") }) {
			t.Errorf("docs/compatibility.md does not name %q", p)
		}
	}
	for line := range strings.SplitSeq(doc, "\n") {
		rest, ok := strings.CutPrefix(line, "| `gosftpd ")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, "`")
		if cell := "gosftpd " + name; !slices.Contains(paths, cell) {
			t.Errorf("docs/compatibility.md's table names %q, which is not a command", cell)
		}
	}
}

// TestDocsNameEveryFlag checks that README.md or a page of docs/ (without the
// design records) names every flag, so that a new flag comes with its
// documentation. Cobra's own --no-descriptions, of the completion scripts,
// is left out.
func TestDocsNameEveryFlag(t *testing.T) {
	t.Parallel()

	var docs strings.Builder
	add := func(path string) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		docs.Write(b)
	}
	add("../../README.md")
	err := filepath.WalkDir("../../docs", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() == "adr":
			return filepath.SkipDir
		case strings.HasSuffix(path, ".md"):
			add(path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	surface, _ := cliSurface(NewRootCommand())
	flags := map[string]string{} // flag → a command that has it
	command := ""
	for line := range strings.SplitSeq(surface, "\n") {
		if name, ok := strings.CutPrefix(line, "  --"); ok {
			name, _, _ = strings.Cut(name, " ")
			flags[name] = command
		} else if !strings.HasPrefix(line, " ") {
			command = line
		}
	}
	if len(flags) < 30 {
		t.Fatalf("only %d flags found: %v", len(flags), flags)
	}
	for name, cmd := range flags {
		if name == "no-descriptions" {
			continue
		}
		if !regexp.MustCompile("--" + regexp.QuoteMeta(name) + "(?:[^a-z-]|$)").MatchString(docs.String()) {
			t.Errorf("no page names --%s (%s)", name, cmd)
		}
	}
}

// TestCompatibilityVersionJSON checks that docs/compatibility.md names every
// field of `gosftpd version --json`.
func TestCompatibilityVersionJSON(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "- `gosftpd version --json`")
	section, _, _ = strings.Cut(section, "\n- ") // up to the next item
	if !ok {
		t.Fatal("docs/compatibility.md has no item for gosftpd version --json")
	}
	typ := reflect.TypeFor[version.Info]()
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !strings.Contains(section, "`"+name+"`") {
			t.Errorf("docs/compatibility.md does not name the version --json field %q", name)
		}
	}
}
