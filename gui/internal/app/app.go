// SPDX-License-Identifier: Apache-2.0

//go:build unix

// Package app is what gosftpd-gui does, apart from its window: it turns
// what the person filled in into gosftpd commands through the supervisor,
// starts and stops sharing, and follows who is connected. It knows no
// toolkit, so that it is tested without a display (ADR 0013).
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// DefaultPort is the port of a first share, as with gosftpd serve --dir.
const DefaultPort = 2022

// maxLogTail is how many warnings and errors of gosftpd's operational log
// the App keeps to show.
const maxLogTail = 50

// App is the GUI's state directory, the gosftpd it runs, and the server
// while it shares. Its methods may be called from any goroutine.
type App struct {
	G supervisor.Gosftpd
	// Lock records the pid of the server, for a GUI started after this
	// one dies; nil records nothing.
	Lock *supervisor.Lock
	// Version is the GUI's own: Start refuses a gosftpd of another
	// version. A development build leaves it empty.
	Version string
	// PrefsPath is the GUI's preferences file (gosftpd-gui.conf), where
	// Clear activity keeps its place in the audit log; "" keeps none.
	PrefsPath string
	// ReloadTimeout is how long gosftpd may take to read a change, 0 for
	// 20 s: a disk that does not answer holds it up for a few at most.
	ReloadTimeout time.Duration

	mu       sync.Mutex
	srv      *supervisor.Server
	stopping bool
	follower *supervisor.Follower
	skipped  bool // the follower began after older entries of the log
	activity supervisor.Activity
	logTail  []logEntry
	logSeq   int // the number of the last line of the log
	warnings []warning
	reloaded bool // the server has read its configuration again since its start
	// itself is set while gosftpd reads its configuration again without
	// having been asked to; itselfFrom is logSeq when that began.
	itself     bool
	itselfFrom int
	// seen is what the last look found where a folder should be, by path,
	// and asked what it was when gosftpd was last asked to look too: nil once
	// a look found something else, for which it has to be asked again. It had
	// read its configuration askedAt times then (Activity.Reloads). It says
	// which folders it does not share (Activity.Unavailable): disputed is what
	// it was asked again for because it said otherwise.
	seen, asked, disputed map[string]*look
	askedAt               int
	// opened is what asked was at first (Opened).
	opened map[string]*look
	// refused is set when gosftpd did not use the configuration then. It
	// does not before that reports another one.
	refused func() bool
	// known is the directory that is shared as the folder there, also while
	// it is gone or closed, and replaced are the folders where the last look
	// found another one (Replaced).
	known    map[string]fs.FileInfo
	replaced []supervisor.Folder

	// changeMu runs one change of the configuration at a time.
	changeMu sync.Mutex
	looks    looks
}

// logEntry is a warning or error of gosftpd's operational log as gosftpd
// wrote it, numbered so that a reload can tell what it logged.
type logEntry struct {
	seq  int
	text string
}

func (a *App) admin() supervisor.Admin { return supervisor.Admin{G: a.G} }

// adminOf changes the configuration that the window showed as cur.
func (a *App) adminOf(cur Current) supervisor.Admin {
	seen := &supervisor.Seen{Settings: cur.Settings, People: cur.People}
	if cur.Drop {
		seen.Drop = cur.ByHand
	}
	return supervisor.Admin{G: a.G, Seen: seen}
}

// Current is the configuration as the window shows it. The methods that
// change it take the one that the person saw: they change nothing, and
// fail with a *supervisor.ChangedError, when that would undo what was
// changed in the files since.
type Current struct {
	Configured bool // a folder was shared before: the configuration exists
	Settings   supervisor.Settings
	// ByHand are the names of the settings that were made by hand: a
	// change that writes config.toml again drops them. Those are the
	// changes of the folders, the port and on_conflict, and the first
	// password (PasswordRewrites).
	ByHand []string
	// Drop is set for a change whose person agreed to lose ByHand with it.
	Drop bool
	Unshared
	Dirs   map[string]fs.FileInfo // the directories of the folders, as Found has them
	People []supervisor.Person
}

// PasswordRewrites reports whether giving someone a password writes
// config.toml again: the first password turns password logins on.
func (c Current) PasswordRewrites() bool { return c.Configured && !c.Settings.PasswordLogins }

// Port is the port the configuration listens on: that of its first
// address, DefaultPort when it has none.
func (c Current) Port() int {
	if len(c.Settings.Listen) == 0 {
		return DefaultPort
	}
	_, port, err := net.SplitHostPort(c.Settings.Listen[0])
	if err != nil {
		return DefaultPort
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return DefaultPort
	}
	return n
}

// Load reads the configuration and the people, if a folder was shared
// before. It refuses a state directory whose users.d/ holds people
// without a configuration: a first share would keep their files, and
// their grants would go to new folders that happen to have the names of
// their old ones. When it cannot be read while sharing, gosftpd is to read
// it once it is another one (Look), and so are the callers.
func (a *App) Load(ctx context.Context) (Current, error) {
	another := a.G.Layout.Changed()
	cur, err := a.load(ctx)
	if err != nil {
		a.mu.Lock()
		if a.srv != nil && a.refused == nil {
			a.refused = another
		}
		a.mu.Unlock()
	}
	return cur, err
}

func (a *App) load(ctx context.Context) (Current, error) {
	if !a.G.Layout.Exists() {
		files, err := filepath.Glob(filepath.Join(a.G.Layout.UsersDir(), "*.toml"))
		if err != nil {
			return Current{}, err
		}
		if len(files) > 0 {
			return Current{}, fmt.Errorf("%s holds people, but %s is missing: put the configuration back, or remove %s to start afresh",
				a.G.Layout.UsersDir(), a.G.Layout.Config(), a.G.Layout.UsersDir())
		}
		return Current{}, nil
	}
	s, byHand, err := a.admin().Read(ctx)
	if err != nil {
		return Current{}, err
	}
	ps, err := a.admin().People(ctx)
	if err != nil {
		return Current{}, err
	}
	a.mu.Lock()
	a.activity.Known = map[string]bool{}
	for _, p := range ps {
		a.activity.Known[p.Name] = true
	}
	a.mu.Unlock()
	// The first read of the audit log may take a moment: here, off the
	// window's thread, and not at its first Poll.
	_, _ = a.Poll()
	a.forgetOthers(s.Folders)
	found := a.Look(s.Folders)
	return Current{Configured: true, Settings: s, ByHand: byHand, Unshared: found.Unshared, Dirs: found.Dirs, People: ps}, nil
}

// Form is what the person filled in to share.
type Form struct {
	// Folders are those of a first share; later SetFolders changes them.
	Folders []supervisor.Folder
	Port    int
	// OnConflict is what an upload to an existing file does, written by
	// a first share ("rename" when empty); later, SetOnConflict changes it.
	OnConflict string
	Person     NewPerson
}

// NewPerson is a person to add, who has either a password or a public
// key, an authorized_keys line, never a private key. It is empty when
// nobody is added.
type NewPerson struct {
	Name     string
	Password string
	Key      string
	// Access is what they may do: folder name to permissions (read,
	// upload, readwrite, full).
	Access map[string]string
}

// Empty reports whether nobody was filled in.
func (p NewPerson) Empty() bool { return p.Name == "" && p.Password == "" && p.Key == "" }

// Field is a field of the form.
type Field int

// The fields that a FieldError names.
const (
	FieldFolders Field = iota
	FieldPort
	FieldOnConflict
	FieldName
	FieldPassword
	FieldKey
)

// FieldError is a form that cannot be used, because of one of its fields.
type FieldError struct {
	Field Field
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

func fieldErrorf(f Field, format string, args ...any) error {
	return &FieldError{Field: f, Err: fmt.Errorf(format, args...)}
}

// Check refuses, before any command runs, a person who cannot be added to
// the configuration cur. It does not look at Access.
func (p NewPerson) Check(cur Current) error {
	if err := supervisor.CheckName(p.Name); err != nil {
		return &FieldError{Field: FieldName, Err: err}
	}
	if slices.ContainsFunc(cur.People, func(o supervisor.Person) bool { return o.Name == p.Name }) {
		return fieldErrorf(FieldName, "there is a person named %s already: use the buttons next to their name, or give the new person another name", p.Name)
	}
	switch {
	case p.Password == "" && p.Key == "":
		return fieldErrorf(FieldPassword, "give %s a password or their public key", p.Name)
	case p.Password != "" && p.Key != "":
		return fieldErrorf(FieldPassword, "give %s a password or a public key, not both", p.Name)
	case p.Password != "":
		if err := supervisor.CheckPassword(p.Password); err != nil {
			return &FieldError{Field: FieldPassword, Err: err}
		}
	default:
		if err := supervisor.CheckKey(p.Key); err != nil {
			return &FieldError{Field: FieldKey, Err: err}
		}
	}
	return nil
}

// Check refuses, before any command runs, a form that cannot be shared.
func (f Form) Check(cur Current) error {
	if !cur.Configured && len(f.Folders) == 0 {
		return fieldErrorf(FieldFolders, "choose a folder to share")
	}
	if f.Port < 1 || f.Port > 65535 {
		return fieldErrorf(FieldPort, "the port must be a number from 1 to 65535")
	}
	if f.OnConflict != "" && !slices.Contains(OnConflict, f.OnConflict) {
		return fieldErrorf(FieldOnConflict, "on_conflict %q: want one of %s", f.OnConflict, strings.Join(OnConflict, ", "))
	}
	switch {
	case !f.Person.Empty():
		return f.Person.Check(cur)
	case len(cur.People) == 0:
		return fieldErrorf(FieldName, "add a person who may connect: a name, and a password or their public key")
	}
	return nil
}

// FullAccess is what a person may do who gets all of folders: upload to
// those people may upload to, read the read-only ones.
func FullAccess(folders []supervisor.Folder) map[string]string {
	m := make(map[string]string, len(folders))
	for _, f := range folders {
		if f.ReadOnly {
			m[f.Name] = "read"
		} else {
			m[f.Name] = "upload"
		}
	}
	return m
}

// Apply writes the form to the configuration through gosftpd commands. A
// first share writes the configuration with init; later only the port is
// written, if it changed, and the rest stays as the file has it. Then it
// adds the person. It returns the warnings gosftpd wrote. A failure leaves
// what was done so far: the configuration may be written while the person
// is not added, and the next Apply adds them.
func (a *App) Apply(ctx context.Context, cur Current, f Form) (warnings string, err error) {
	if err := f.Check(cur); err != nil {
		return "", err
	}
	a.changeMu.Lock()
	defer a.changeMu.Unlock()
	var b strings.Builder
	switch {
	case !cur.Configured:
		// Never over a configuration that was not read: init --force
		// would replace it, and keep the people of its users.d/.
		if _, err := a.Load(ctx); err != nil {
			return "", err
		}
		if a.G.Layout.Exists() {
			return "", fmt.Errorf("%s exists but was not read: start gosftpd-gui again", a.G.Layout.Config())
		}
		w, err := a.admin().Write(ctx, supervisor.Settings{
			Folders:        f.Folders,
			Listen:         []string{":" + strconv.Itoa(f.Port)},
			OnConflict:     f.OnConflict,
			PasswordLogins: f.Person.Password != "",
		})
		b.WriteString(w)
		if err != nil {
			return b.String(), err
		}
	case f.Port != cur.Port():
		listen := withPort(cur.Settings.Listen, cur.Port(), f.Port)
		w, err := a.adminOf(cur).Change(ctx, func(s *supervisor.Settings) { s.Listen = listen })
		b.WriteString(w)
		if err != nil {
			return b.String(), err
		}
		cur.Settings.Listen, cur.ByHand = listen, nil
	}
	if !f.Person.Empty() {
		admin := a.adminOf(cur)
		if !cur.Configured {
			admin.Seen = nil // this Apply wrote the files
		}
		w, err := add(ctx, admin, f.Person)
		b.WriteString(w)
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), nil
}

// add adds the person with their password or their key.
func add(ctx context.Context, admin supervisor.Admin, p NewPerson) (warnings string, err error) {
	if p.Password != "" {
		return admin.AddWithPassword(ctx, p.Name, p.Password, p.Access)
	}
	return admin.AddWithKey(ctx, p.Name, p.Key, p.Access)
}

// withPort returns listen with port instead of old in every address that
// has it, and [":port"] for an empty list.
func withPort(listen []string, old, port int) []string {
	if len(listen) == 0 {
		return []string{":" + strconv.Itoa(port)}
	}
	out := slices.Clone(listen)
	for i, addr := range out {
		host, p, err := net.SplitHostPort(addr)
		if err == nil && p == strconv.Itoa(old) {
			out[i] = net.JoinHostPort(host, strconv.Itoa(port))
		}
	}
	return out
}

// ErrSharing is a Start while the App shares already.
var ErrSharing = errors.New("already sharing")

// Start starts sharing: gosftpd serve, once its version is the GUI's and
// a server that a GUI before this one started has exited. waiting, if not
// nil, gets that server's pid before Start waits for it. Done then tells
// when gosftpd exits. It fails with a *MissingError when a folder is not
// there, or closed.
func (a *App) Start(ctx context.Context, waiting func(pid int)) (supervisor.Details, error) {
	a.mu.Lock()
	running := a.srv != nil
	a.mu.Unlock()
	if running {
		return supervisor.Details{}, ErrSharing
	}
	if err := a.startable(ctx); err != nil {
		return supervisor.Details{}, err
	}
	if err := a.waitPrevious(ctx, waiting); err != nil {
		return supervisor.Details{}, err
	}
	// Nobody is connected to a server that has not started: the log is
	// read to its end, and its sessions, of a server that died without
	// server.stop, do not count. The new server's server.start and
	// sessions follow, and may come before Start returns.
	a.mu.Lock()
	a.logTail, a.warnings, a.reloaded, a.itself = nil, nil, false, false
	_ = a.pollLocked()
	a.activity.Exited()
	a.asksLocked()
	a.mu.Unlock()
	srv, err := a.G.Start(ctx, a.log)
	if err != nil {
		return supervisor.Details{}, err
	}
	if a.Lock != nil {
		if err := a.Lock.SetServer(srv.Details.PID); err != nil {
			srv.StopNow()
			return supervisor.Details{}, fmt.Errorf("recording the server's pid: %w", err)
		}
	}
	a.mu.Lock()
	a.srv, a.stopping = srv, false
	a.mu.Unlock()
	return srv.Details, nil
}

// startable refuses a start that cannot succeed: with a gosftpd of another
// version than the GUI's, or with a folder that is not there, or closed (a
// *MissingError).
func (a *App) startable(ctx context.Context) error {
	if a.Version != "" {
		if err := a.G.CheckVersion(ctx, a.Version); err != nil {
			return err
		}
	}
	s, _, err := a.admin().Read(ctx)
	if err != nil {
		return err
	}
	if found := a.Look(s.Folders); len(found.Missing) > 0 {
		return &MissingError{found.Unshared}
	}
	return nil
}

// waitPrevious waits until a gosftpd that a GUI before this one started
// on the state directory has exited: one draining after its GUI was
// killed. A new server would mix its audit events with that one's.
func (a *App) waitPrevious(ctx context.Context, waiting func(pid int)) error {
	if a.Lock == nil {
		return nil
	}
	told := false
	for {
		pid, err := a.Lock.PreviousServer(a.G.Layout)
		if err != nil || pid == 0 {
			return err
		}
		if !told && waiting != nil {
			waiting(pid)
			told = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// log keeps the last warnings and errors of gosftpd's operational log, and
// what they say in plain words.
func (a *App) log(r supervisor.LogRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Text == "" && r.Level != "WARN" && r.Level != "ERROR" {
		a.reloadsItselfLocked(r.Msg)
		return
	}
	a.logSeq++
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	a.logTail = append(a.logTail, logEntry{seq: a.logSeq, text: FormatRecord(r)})
	if len(a.logTail) > maxLogTail {
		a.logTail = a.logTail[len(a.logTail)-maxLogTail:]
	}
	a.warnLocked(at, r)
}

// FormatRecord is a record of the operational log as a line to show:
// "WARN message key=value ..." with the attributes sorted, or the line as
// gosftpd wrote it when it was not JSON.
func FormatRecord(r supervisor.LogRecord) string {
	if r.Text != "" {
		return r.Text
	}
	var b strings.Builder
	b.WriteString(r.Level)
	b.WriteByte(' ')
	b.WriteString(r.Msg)
	keys := make([]string, 0, len(r.Attrs))
	for k := range r.Attrs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%v", k, r.Attrs[k])
	}
	return b.String()
}

// LogTail returns the last warnings and errors gosftpd wrote since the
// last Start, oldest first.
func (a *App) LogTail() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.logTexts()
}

func (a *App) logTexts() []string {
	out := make([]string, len(a.logTail))
	for i, e := range a.logTail {
		out[i] = e.text
	}
	return out
}

// Done is closed when the gosftpd of the last Start exits; nil when the
// App never started one.
func (a *App) Done() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.srv == nil {
		return nil
	}
	return a.srv.Done()
}

// Sharing reports whether gosftpd runs.
func (a *App) Sharing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.srv != nil
}

// Stop asks gosftpd to stop: it stops accepting, waits up to
// shutdown_timeout (30 s by default) for the connections to end, then
// closes the rest. It returns at once; Done tells when gosftpd exits.
func (a *App) Stop() {
	a.mu.Lock()
	srv := a.srv
	a.stopping = srv != nil
	a.mu.Unlock()
	if srv != nil {
		srv.Stop()
	}
}

// StopNow ends gosftpd at once, cutting the connections still open
// ("Stop now"). It blocks for up to a few seconds.
func (a *App) StopNow() {
	a.mu.Lock()
	srv := a.srv
	a.stopping = srv != nil
	a.mu.Unlock()
	if srv != nil {
		srv.StopNow()
	}
}

// Exited forgets gosftpd once Done is closed, and says how it ended: nil
// when it was asked to stop and did, or an error that names its exit and
// the last error it logged.
func (a *App) Exited() error {
	a.mu.Lock()
	srv, stopping := a.srv, a.stopping
	if srv == nil {
		a.mu.Unlock()
		return nil
	}
	select {
	case <-srv.Done():
	default:
		// A Restart's new server: the exit was of the one it replaced,
		// which Restart has dealt with.
		a.mu.Unlock()
		return nil
	}
	a.srv, a.stopping = nil, false
	a.activity.Exited()
	tail := a.logTexts()
	a.mu.Unlock()
	if a.Lock != nil {
		_ = a.Lock.ClearServer()
	}
	err := srv.Err()
	if stopping && (err == nil || stoppedBySignal(err)) {
		return nil
	}
	if err == nil {
		err = errors.New("it exited")
	}
	msg := "gosftpd stopped unexpectedly: " + err.Error()
	if len(tail) > 0 {
		msg += "\n" + strings.Join(tail, "\n")
	}
	return errors.New(msg)
}

// stoppedBySignal reports whether gosftpd was ended by a signal of
// StopNow: the SIGKILL it falls back on when gosftpd hangs, or a SIGTERM
// that found gosftpd not serving yet.
func stoppedBySignal(err error) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && (ws.Signal() == syscall.SIGTERM || ws.Signal() == syscall.SIGKILL)
}

// Poll reads the audit events gosftpd wrote since the last Poll, from
// where Clear activity left the view, and returns who is connected, the
// oldest first: nobody when the App does not share.
func (a *App) Poll() (connected []supervisor.Session, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	err = a.pollLocked()
	if a.srv == nil {
		return nil, err
	}
	return a.activity.Connected(), err
}

// pollLocked takes in the events that gosftpd wrote since the last poll.
func (a *App) pollLocked() error {
	events, reset, err := a.followerLocked().Poll()
	if reset {
		a.activity.Reset()
		a.skipped = false
		a.forgetClearedLocked()
	}
	for _, e := range events {
		a.activity.Apply(e)
		if e.Name == "server.reload" && e.Result != "ok" && a.srv != nil && a.refused == nil {
			// Nobody waits for the answer: gosftpd reads by itself, or was
			// slow. It is asked again, which says what is wrong.
			a.refused = func() bool { return true }
		}
	}
	return err
}

// Landlock is the sandbox state of the running server, from its
// server.start event: v2 to v5, off, unavailable; empty before the event
// or on a system without Landlock.
func (a *App) Landlock() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activity.Landlock
}

// Names returns the user names of sessions, each once, in order.
func Names(sessions []supervisor.Session) []string {
	var names []string
	for _, s := range sessions {
		if !slices.Contains(names, s.User) {
			names = append(names, s.User)
		}
	}
	return names
}
