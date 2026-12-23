// SPDX-License-Identifier: Apache-2.0

package obs

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Recovered reports a panic that its caller recovered (ADR 0016): v is what
// recover returned, and msg says what ends because of it. Every panic is a
// bug in gosftpd or in a library, so it is logged as an error with the place
// that panicked, and counts in gosftpd_panics_total. The stack is logged at
// most once a minute: a client that has found a way to repeat a panic must
// not be able to fill the log with stacks.
//
// Recovered does not panic itself, as its caller still has to clean up, and
// what panicked may be the log.
func (m *Metrics) Recovered(log *slog.Logger, v any, msg string, args ...any) {
	defer func() { _ = recover() }()
	if m != nil {
		m.panics.Inc()
	}
	args = append(args, "panic", fmt.Sprint(v), "at", panicPlace())
	if stacks.allow(time.Now()) {
		args = append(args, "stack", string(debug.Stack()))
	}
	log.Error(msg, args...) //nolint:sloglint // msg is a constant of the caller, and args are its pairs
}

// Contain is to be deferred: it keeps a panic from ending the process, and
// with it every session. It reports the panic as msg, see Recovered, and calls
// then, unless nil, to end what the panic happened in. Go lets a panic be
// recovered only in the goroutine it happens in, so every goroutine has to
// defer Contain or the like.
func (m *Metrics) Contain(log *slog.Logger, msg string, then func()) {
	v := recover()
	if v == nil {
		return
	}
	m.Recovered(log, v, msg)
	if then != nil {
		defer m.Contain(log, msg, nil) // then may meet what panicked
		then()
	}
}

// panicPlace names the function, file and line that panicked, for a function
// that runs deferred because of the panic.
func panicPlace() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	panicked := false
	for {
		f, more := frames.Next()
		switch {
		case f.Function == "runtime.gopanic":
			panicked = true
		case panicked && !strings.HasPrefix(f.Function, "runtime."): // which raises the panics of a nil pointer and the like
			_, name := filepath.Split(f.Function)
			_, file := filepath.Split(f.File)
			return name + " (" + file + ":" + strconv.Itoa(f.Line) + ")"
		}
		if !more {
			return "unknown"
		}
	}
}

// stacks limits the stacks in the log: there is one log in a process.
var stacks stackLimit

type stackLimit struct {
	mu   sync.Mutex
	next time.Time
}

func (l *stackLimit) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Before(l.next) {
		return false
	}
	l.next = now.Add(time.Minute)
	return true
}
