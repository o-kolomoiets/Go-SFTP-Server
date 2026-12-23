// SPDX-License-Identifier: Apache-2.0

package obs

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// panicLog panics itself instead of logging.
type panicLog struct{ slog.Handler }

func (panicLog) Handle(context.Context, slog.Record) error { panic("the log") }

func TestContain(t *testing.T) {
	t.Parallel()

	var (
		m    *Metrics
		none map[string]int
		few  = make([]int, 3)
		past = len(few)
	)
	for _, tc := range []struct {
		name string
		f    func()
		want string // of the panic
	}{
		{"panic", func() { panic("test") }, "panic=test"},
		{"nil pointer", func() { m.panics.Inc() }, "nil pointer dereference"},
		{"index", func() { few[past] = 1 }, "index out of range"},
		{"nil map", func() { none["a"] = 1 }, "assignment to entry in nil map"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewMetrics("test")
			var b bytes.Buffer
			ended := 0
			func() {
				defer m.Contain(slog.New(slog.NewTextHandler(&b, nil)), "it ends", func() { ended++ })
				tc.f()
			}()
			got := b.String()
			for _, want := range []string{"level=ERROR", `msg="it ends"`, tc.want, `at="obs.TestContain.func`, "(panic_test.go:"} {
				if !strings.Contains(got, want) {
					t.Errorf("the log has no %q:\n%s", want, got)
				}
			}
			if v, _ := m.Value("gosftpd_panics_total"); v != 1 || ended != 1 {
				t.Errorf("counted %v panics and ended it %d times, want 1 and 1", v, ended)
			}
		})
	}
}

// Without a panic nothing is ended, and nothing logged.
func TestContainNothing(t *testing.T) {
	t.Parallel()
	m := NewMetrics("test")
	func() {
		defer m.Contain(slog.New(panicLog{slog.DiscardHandler}), "it ends", func() { t.Error("ended without a panic") })
	}()
	if v, _ := m.Value("gosftpd_panics_total"); v != 0 {
		t.Errorf("counted %v panics", v)
	}
}

// Neither a log nor an end that panics too gets any further, and without the
// admin listener there are no metrics.
func TestContainPanicsAgain(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]*Metrics{"metrics": NewMetrics("test"), "no metrics": nil} {
		ended := false
		func() {
			defer m.Contain(slog.New(panicLog{slog.NewTextHandler(&bytes.Buffer{}, nil)}), "it ends", func() {
				ended = true
				panic("again")
			})
			panic("test")
		}()
		if !ended {
			t.Errorf("%s: a panic of the log kept what panicked from ending", name)
		}
	}
}

// A client that has found a way to repeat a panic does not fill the log with
// stacks.
func TestStackLimit(t *testing.T) {
	t.Parallel()
	var l stackLimit
	now := time.Now()
	var got []time.Duration
	for _, after := range []time.Duration{0, time.Second, 59 * time.Second, time.Minute, 61 * time.Second, 2 * time.Minute} {
		if l.allow(now.Add(after)) {
			got = append(got, after)
		}
	}
	if want := []time.Duration{0, time.Minute, 2 * time.Minute}; !slices.Equal(got, want) {
		t.Errorf("stacks logged after %s, want %s", got, want)
	}
}
