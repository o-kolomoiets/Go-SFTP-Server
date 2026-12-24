// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
)

// NeedMemoryFaults skips a test that makes gosftpd panic by a nil pointer
// where that can end the process although something recovers: on Windows, on
// a processor with AMX (golang/go#81238). A call of panic is safe everywhere.
func NeedMemoryFaults(tb testing.TB) {
	tb.Helper()
	if runtime.GOOS == "windows" {
		tb.Skip("on Windows, Go does not survive a memory fault on every processor: golang/go#81238")
	}
}

// NoPanics returns a log handler that fails the test for every panic in the
// log, which obs.Metrics.Recovered reports. A server goes on after a panic
// (ADR 0016), and a test that nobody tells of it could pass. Records go on to
// next, unless it is nil.
func NoPanics(tb testing.TB, next slog.Handler) slog.Handler {
	tb.Helper()
	if next == nil {
		next = slog.DiscardHandler
	}
	return noPanics{tb, next}
}

type noPanics struct {
	tb   testing.TB
	next slog.Handler
}

func (h noPanics) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.next.Enabled(ctx, l)
}

func (h noPanics) Handle(ctx context.Context, r slog.Record) error {
	found := ""
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "panic":
			found = r.Message + ": " + a.Value.String() + found
		case "at", "stack":
			found += "\n" + a.Key + " " + a.Value.String()
		}
		return true
	})
	if found != "" {
		h.tb.Error(found)
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h noPanics) WithAttrs(as []slog.Attr) slog.Handler {
	return noPanics{h.tb, h.next.WithAttrs(as)}
}

func (h noPanics) WithGroup(name string) slog.Handler {
	return noPanics{h.tb, h.next.WithGroup(name)}
}
