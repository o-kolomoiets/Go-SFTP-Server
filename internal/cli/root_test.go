package cli

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestServeRefusesRoot: run as uid 0, serve and the atmoz form refuse to
// start without --allow-root, before they create anything, and name the
// flag; with it, or as another uid, serve starts. The uid is injected, so
// this runs as any user, where TestCheckRoot tests checkRoot alone.
func TestServeRefusesRoot(t *testing.T) {
	atmozEnv(t, false) // the atmoz form would create its users' homes there
	tmp := ephemeralTemp(t)
	asUID := func(uid int) func(context.Context) context.Context {
		return func(ctx context.Context) context.Context {
			return context.WithValue(ctx, euidKey{}, uid)
		}
	}

	for _, args := range [][]string{
		{"serve", "--ephemeral", "--listen", "127.0.0.1:0"},
		{"serve"},
		{"--listen", "127.0.0.1:0", "foo:" + pw + ":::upload"},
	} {
		// Refused, run returns at once; started, it would serve until ctx
		// ends.
		ctx, cancel := context.WithTimeout(asUID(0)(t.Context()), 10*time.Second)
		var out, errOut strings.Builder
		code := run(ctx, args, &out, &errOut)
		cancel()
		if code != exitUsage || !strings.Contains(errOut.String(), "refusing to run as root") ||
			!strings.Contains(errOut.String(), "--allow-root") || out.String() != "" {
			t.Errorf("%q as uid 0: exit %d, stdout %q, stderr:\n%s", args, code, out.String(), errOut.String())
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Fatalf("%q as uid 0: %s holds %v", args, tmp, got)
		}
	}

	for _, tt := range []struct {
		uid  int
		args []string
	}{
		{0, []string{"serve", "--allow-root", "--ephemeral", "--listen", "127.0.0.1:0"}},
		{1000, []string{"serve", "--ephemeral", "--listen", "127.0.0.1:0"}},
	} {
		ts := startRunWith(t, asUID(tt.uid), tt.args...)
		if code := ts.stop(t); code != exitOK {
			t.Errorf("%q as uid %d: exit %d:\n%s", tt.args, tt.uid, code, ts.stderr.String())
		}
	}
}
