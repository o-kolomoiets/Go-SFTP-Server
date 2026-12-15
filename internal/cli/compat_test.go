// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// cliSurface lists every command with its usage line and flags: the command
// line that docs/compatibility.md makes part of the contract.
func cliSurface(root *cobra.Command) (string, []string) {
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
			flags = append(flags, s+" "+f.Value.Type())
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
// every command, and no command that does not exist.
func TestCompatibilityDocCoversCommands(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	_, paths := cliSurface(NewRootCommand())
	for _, p := range paths[1:] {
		if !strings.Contains(doc, "`"+p+"`") && !strings.Contains(doc, "`"+p+" ") {
			t.Errorf("docs/compatibility.md does not name %q", p)
		}
	}
	// Each "gosftpd ..." in the commands table must be a command.
	for line := range strings.SplitSeq(doc, "\n") {
		rest, ok := strings.CutPrefix(line, "| `gosftpd ")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, "`")
		cell := "gosftpd " + name
		if !slices.Contains(paths, cell) {
			t.Errorf("docs/compatibility.md names %q, which is not a command", cell)
		}
	}
}
