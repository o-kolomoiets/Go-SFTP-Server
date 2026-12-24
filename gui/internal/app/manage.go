// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// Change is what a change of the configuration did. While the App
// shares, gosftpd reads the change at once (a reload, ADR 0005); when it
// does not share, the next start reads it.
type Change struct {
	Warnings string // what the gosftpd commands warned about
	Reloaded bool   // gosftpd read the change while sharing
	// ReloadFailed is the reason gosftpd gave for refusing the change
	// (config, mounts or audit_output): it keeps serving with what it
	// had, and the configuration file has the change for the next start.
	// After ReloadInternal, an error of its own, parts of the change may be
	// in use. ReloadDetail is what it logged about it.
	ReloadFailed string
	ReloadDetail string
	// NoAnswer is set when gosftpd did not say within ReloadTimeout whether
	// it reads the change: it may yet, and until then serves what it had.
	NoAnswer bool
	// RestartRequired are the settings that apply only once gosftpd
	// starts again (Restart): under Landlock also a new folder, or
	// uploads to a folder that was read-only (ADR 0011).
	RestartRequired []string
	// Disconnected is how many connections the reload closed: those of
	// the people disabled or removed, or given another password.
	Disconnected int
}

// ReloadInternal is the reason of a reload that failed because of an error in
// gosftpd (ADR 0016).
const ReloadInternal = "internal"

// ErrNotSharing is a Restart while the App does not share, or was asked to
// stop.
var ErrNotSharing = errors.New("not sharing")

// AddPerson adds the person p.
func (a *App) AddPerson(ctx context.Context, cur Current, p NewPerson) (Change, error) {
	if err := p.Check(cur); err != nil {
		return Change{}, err
	}
	return a.change(ctx, func(ctx context.Context) (string, error) { return add(ctx, a.adminOf(cur), p) })
}

// SetAccess replaces what the person may do: folder name to permissions,
// none when access is empty. A person connected keeps the access they had
// until they disconnect (ADR 0005).
func (a *App) SetAccess(ctx context.Context, cur Current, name string, access map[string]string) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.adminOf(cur).SetAccess(ctx, name, access) })
}

// SetPassword gives the person a new password; a person who logged in
// with a key may then use either. Another password than the one they had
// ends their connections.
func (a *App) SetPassword(ctx context.Context, cur Current, name, password string) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.adminOf(cur).SetPassword(ctx, name, password) })
}

// Disable refuses the person's logins and ends their connections. Like
// Remove it only takes access away, so it does not compare the files with
// what the window shows.
func (a *App) Disable(ctx context.Context, name string) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.admin().Disable(ctx, name) })
}

// Enable lets a disabled person log in again.
func (a *App) Enable(ctx context.Context, cur Current, name string) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.adminOf(cur).Enable(ctx, name) })
}

// Remove removes the person and ends their connections.
func (a *App) Remove(ctx context.Context, name string) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.admin().Remove(ctx, name) })
}

// SetFolders replaces the shared folders; the people lose the folders
// that go away. The last folder cannot go.
func (a *App) SetFolders(ctx context.Context, cur Current, folders []supervisor.Folder) (Change, error) {
	return a.change(ctx, func(ctx context.Context) (string, error) { return a.adminOf(cur).SetFolders(ctx, folders) })
}

// Recheck changes nothing: while sharing, gosftpd reads its configuration
// again, and with it looks for its folders. It shares one that is back,
// and no longer one that is gone.
func (a *App) Recheck(ctx context.Context) (Change, error) {
	return a.change(ctx, func(context.Context) (string, error) { return "", nil })
}

// OnConflict values: what an upload to an existing file does.
var OnConflict = []string{"rename", "reject", "overwrite", "version"}

// SetOnConflict sets what an upload to an existing file does, for every
// folder.
func (a *App) SetOnConflict(ctx context.Context, cur Current, v string) (Change, error) {
	if !slices.Contains(OnConflict, v) {
		return Change{}, fmt.Errorf("on_conflict %q: want one of %s", v, strings.Join(OnConflict, ", "))
	}
	return a.change(ctx, func(ctx context.Context) (string, error) {
		return a.adminOf(cur).Change(ctx, func(s *supervisor.Settings) { s.OnConflict = v })
	})
}

// change runs one change of the configuration, then, while sharing, the
// reload that applies it. Changes run one at a time. A change that fails
// half-way may have written part of itself (SetFolders takes a folder
// from the people, then init refuses the rest): gosftpd reads the file
// all the same, so that it serves what the file says, and the error is
// returned with what the reload did. One that failed before it wrote
// anything needs no reload, but when somebody else had written something:
// the window shows that from now on.
func (a *App) change(ctx context.Context, run func(context.Context) (string, error)) (Change, error) {
	a.changeMu.Lock()
	defer a.changeMu.Unlock()
	a.mu.Lock()
	mark := a.logSeq
	a.mu.Unlock()
	changed := a.G.Layout.Changed()
	w, runErr := run(ctx)
	c := Change{Warnings: w}
	if _, others := errors.AsType[*supervisor.ChangedError](runErr); runErr != nil && !others && !changed() {
		return c, runErr
	}
	read := a.G.Layout.Changed()
	a.mu.Lock()
	srv, stopping := a.srv, a.stopping
	if srv != nil {
		a.reloaded = true
		a.asksLocked()
	}
	a.mu.Unlock()
	if srv == nil || stopping {
		return c, runErr // the next start reads it
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(a.ReloadTimeout, 20*time.Second))
	defer cancel()
	r, err := srv.Reload(ctx, a.G.Layout.AuditLog())
	if !errors.Is(err, context.DeadlineExceeded) { // else it may still come
		a.mu.Lock()
		if a.refused = nil; !r.OK {
			a.refused = read
		}
		a.mu.Unlock()
	}
	switch {
	case errors.Is(err, supervisor.ErrNotRunning):
		return c, runErr // gosftpd exited meanwhile: Done tells
	case errors.Is(err, context.DeadlineExceeded):
		c.NoAnswer = true
		return c, runErr
	case err != nil:
		return c, firstErr(runErr, fmt.Errorf("applying the change: %w", err))
	}
	c.Reloaded = r.OK
	c.RestartRequired = r.RestartRequired
	c.Disconnected = r.Disconnected
	if r.OK {
		a.mu.Lock()
		a.saidAgainLocked(mark)
		a.mu.Unlock()
	} else {
		c.ReloadFailed = r.Reason
		c.ReloadDetail = a.logSince(ctx, mark)
	}
	return c, runErr
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// logSince returns the warnings and errors gosftpd logged after mark,
// waiting a moment for them: the operational log can come after the
// audit event.
func (a *App) logSince(ctx context.Context, mark int) string {
	deadline := time.Now().Add(time.Second)
	for {
		a.mu.Lock()
		var lines []string
		for _, e := range a.logTail {
			if e.seq > mark {
				lines = append(lines, e.text)
			}
		}
		a.mu.Unlock()
		if len(lines) > 0 || time.Now().After(deadline) {
			return strings.Join(lines, "\n")
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// KeptError is a Restart that was not made, because gosftpd would not
// start again: it was not stopped, and shares as before.
type KeptError struct{ Err error }

func (e *KeptError) Error() string { return e.Err.Error() }
func (e *KeptError) Unwrap() error { return e.Err }

// Restart stops gosftpd, as Stop does, and starts it again once it has
// exited: for the settings a reload says apply only at a restart. Stop
// waits up to shutdown_timeout for the connections to end and cuts the
// rest, so the window restarts at once only with nobody connected, or
// when the person says so (ADR 0013, "Restarts"). Closing now ends the
// wait: it cuts the connections at once. Restart fails with a *KeptError
// when gosftpd would not start again.
func (a *App) Restart(ctx context.Context, now <-chan struct{}) (supervisor.Details, error) {
	a.changeMu.Lock()
	defer a.changeMu.Unlock()
	a.mu.Lock()
	old := a.srv
	if a.stopping {
		old = nil
	}
	a.mu.Unlock()
	if old == nil {
		return supervisor.Details{}, ErrNotSharing
	}
	if err := a.startable(ctx); err != nil {
		return supervisor.Details{}, &KeptError{err}
	}
	if err := a.admin().Validate(ctx); err != nil {
		return supervisor.Details{}, &KeptError{err}
	}
	a.mu.Lock()
	if a.srv != old || a.stopping { // it exited, or Stop came first
		a.mu.Unlock()
		return supervisor.Details{}, ErrNotSharing
	}
	a.stopping = true
	a.mu.Unlock()
	old.Stop()
	select {
	case <-old.Done():
	case <-now:
		old.StopNow()
	case <-ctx.Done():
	}
	select {
	case <-old.Done():
	case <-ctx.Done():
		return supervisor.Details{}, ctx.Err()
	}
	a.mu.Lock()
	if a.srv == old {
		a.srv, a.stopping = nil, false
		a.activity.Exited()
	}
	a.mu.Unlock()
	if a.Lock != nil {
		_ = a.Lock.ClearServer()
	}
	return a.Start(ctx, nil)
}
