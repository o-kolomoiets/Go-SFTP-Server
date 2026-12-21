package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestServeRefusesRoot: run as uid 0, serve and the atmoz form refuse to
// start without --allow-root, before they create anything, and name the
// flag; with it, or as another uid, serve starts. The uid is injected, so
// this runs as any user, where TestCheckRoot tests checkRoot alone.
func TestServeRefusesRoot(t *testing.T) {
	homes := atmozEnv(t, false) // where the atmoz form creates its users' homes
	tmp := ephemeralTemp(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// What a refused start must leave as it found it: the temporary
	// directory (serve --ephemeral), the homes and, next to them, the
	// image's directories and host keys (atmozEnv), $HOME with gosftpd's
	// configuration directory, and the working directory.
	want := map[string][]string{
		tmp: nil, homes: nil, filepath.Dir(homes): {"home"}, os.Getenv("HOME"): nil, cwd: nil,
	}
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
		for dir, names := range want {
			if got := entries(t, dir); !slices.Equal(got, names) {
				t.Fatalf("%q as uid 0: %s holds %v", args, dir, got)
			}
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
