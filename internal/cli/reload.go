// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/pflag"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/hooks"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/sandbox"
	"github.com/o-kolomoiets/go-sftp-server/internal/sdnotify"
	"github.com/o-kolomoiets/go-sftp-server/internal/server"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// running is a serving gosftpd: what a reload reads again and replaces
// (ADR 0005).
type running struct {
	flags  *pflag.FlagSet
	opts   serveOptions // config is the absolute path of the file in use
	getenv func(string) string
	log    *slog.Logger
	level  *slog.LevelVar
	out    *auditOutput
	al     *audit.Logger
	srv    *server.Server
	// metrics is nil without the admin listener; pprof turns
	// /debug/pprof on and off.
	metrics *obs.Metrics
	pprof   atomic.Bool
	// hooks lives for the process; a reload updates its hooks.
	hooks *hooks.Dispatcher
	// ruleset is the Landlock ruleset applied at start, nil without one;
	// a reload checks the new configuration against it (ADR 0011).
	ruleset *sandbox.Ruleset
	// noReload, if set, says why SIGHUP is only logged: serve --ephemeral
	// (ADR 0012).
	noReload string
	// disks tells a reload which disks not to look at; again gets a value
	// when one of them answers.
	disks *config.Disks
	again chan struct{}
	// inUse is what a stop needs of the configuration, without mu: a
	// reload that hangs holds that. The stop sets hung then.
	inUse atomic.Pointer[inUse]
	hung  bool

	mu     sync.Mutex // serializes reloads; guards the fields below
	c      *config.Config
	mounts *vfs.Table   // a reference to the current table
	tables []*vfs.Table // every table built, until no connection uses it
	// replaced are references to the tables before, while a reload switches
	// from them, and after a panic in it until the next one is through.
	replaced []*vfs.Table
	keys     config.KeyFiles
	// hostKeys are the host keys in use, and loggedKeys those that the log
	// last named; reloaded gets a value after each reload, for
	// watchHostCerts.
	hostKeys, loggedKeys hostKeys
	// hookSpecs are the hooks in use, by name: a reload keeps the running
	// secret of a hook whose secret file cannot be used.
	hookSpecs map[string]hooks.Spec
	reloaded  chan struct{}
	stopAwait context.CancelFunc // ends what the last awaitDisks waits for
}

// inUse is what a stop needs to know of the configuration in use.
type inUse struct {
	shutdownTimeout time.Duration
	tables          []*vfs.Table // every table that connections may still use
}

// Reasons a reload fails, for the server.reload event.
const (
	reloadConfig      = "config"       // the configuration cannot be read or is invalid
	reloadMounts      = "mounts"       // the mount table cannot be built
	reloadAuditOutput = "audit_output" // a new audit.output cannot be opened
	reloadInternal    = "internal"     // a panic, which is a bug
)

// What the log says about a reload that failed: about a panic in it (ADR
// 0016), and about what is in use now.
const (
	reloadPanicked = "internal error in a reload, which fails; the server goes on"
	reloadFailed   = "configuration reload failed; the running configuration stays"
	reloadHalfWay  = "configuration reload failed half way; some of the new settings may be in use: reload again, or restart gosftpd"
)

// What failed reloads return after a panic.
var (
	errReload  = errors.New("internal error")
	errHalfWay = errors.New("internal error while the new configuration was put in use")
)

// hupKey carries a channel that triggers reloads instead of SIGHUP, and
// disksKey the *config.Disks to use (tests).
type (
	hupKey   struct{}
	disksKey struct{}
)

// diskPatience is how long a reload waits for the disks of its mounts to
// answer. It may be what takes access away from somebody.
const diskPatience = 5 * time.Second

// triggerDisk is the trigger of a reload that gosftpd makes by itself, for
// the server.reload event: a disk that did not answer the last time does.
const triggerDisk = "disk"

// reloadLoop reloads on every value from hup, and on one from r.again,
// until ctx is done. A signal that arrives during a reload triggers one
// more (hup has a buffer of one). With noReload it only logs the signal.
func (r *running) reloadLoop(ctx context.Context, hup <-chan os.Signal) {
	defer r.metrics.Contain(r.log, taskPanicked, nil)
	for {
		trigger := ""
		select {
		case <-ctx.Done():
			return
		case <-hup:
		case <-r.again:
			trigger = triggerDisk
		}
		r.reloadNow(ctx, trigger)
	}
}

// reloadNow reloads, and tells systemd.
func (r *running) reloadNow(ctx context.Context, trigger string) {
	defer r.metrics.Contain(r.log, reloadPanicked, nil)
	if r.noReload != "" {
		r.log.WarnContext(ctx, "SIGHUP ignored", "reason", r.noReload)
		return
	}
	if trigger == triggerDisk {
		r.log.InfoContext(ctx, "a disk that did not answer does now; reading the configuration again")
	}
	// The timestamp is taken after the signal, as systemd requires.
	if err := sdnotify.Reloading(); err != nil {
		r.log.DebugContext(ctx, "sd_notify", "err", err)
	}
	// systemctl reload cannot fail under Type=notify-reload: the result is
	// in the status line of systemctl status (ADR 0011). It waits for this
	// notice, so that has to come after a panic too.
	var (
		ok      bool
		restart []string
	)
	defer func() {
		if err := sdnotify.Reloaded(ok, restart); err != nil {
			r.log.DebugContext(ctx, "sd_notify", "err", err)
		}
	}()
	ok, restart = r.reload(ctx, trigger)
}

// reload reopens the audit log, then applies the configuration file again.
// Any error keeps the running configuration. It reports success, and the
// settings that changed but need a restart (restart_required). trigger is ""
// for SIGHUP.
func (r *running) reload(ctx context.Context, trigger string) (ok bool, restartRequired []string) {
	start := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mounts == nil {
		return false, nil // shutting down
	}
	restart, disconnected, reason, err := r.apply(ctx)
	defer func() { r.metrics.Reloaded(err == nil, time.Now()) }()
	attrs := []slog.Attr{slog.String("result", "ok")}
	if err != nil {
		if errors.Is(err, errHalfWay) {
			r.log.ErrorContext(ctx, reloadHalfWay, "err", err)
		} else {
			r.log.ErrorContext(ctx, reloadFailed, "err", err)
		}
		// The error text can name host paths; the audit log never does.
		attrs = []slog.Attr{slog.String("result", "error"), slog.String("reason", reason)}
	} else {
		r.log.InfoContext(ctx, "configuration reloaded", "disconnected", disconnected)
		if len(restart) > 0 {
			attrs = append(attrs, slog.String("restart_required", strings.Join(restart, ",")))
		}
		if names := r.mounts.Unavailable(); len(names) > 0 { // which hold no comma
			attrs = append(attrs, slog.String("mounts_unavailable", strings.Join(names, ",")))
		}
		if disconnected > 0 {
			attrs = append(attrs, slog.Int("disconnected", disconnected))
		}
		attrs = append(attrs, trustedProxiesAttr(r.c)...)
	}
	if trigger != "" {
		attrs = append(attrs, slog.String("trigger", trigger))
	}
	r.al.Event("server.reload", append(attrs, slog.Int64("duration_ms", time.Since(start).Milliseconds()))...)
	if err != nil {
		return false, nil
	}
	return true, restart
}

// reopenAudit opens the audit log again, whatever the reload comes to:
// logrotate moved the file. A file under /dev or /proc (stderr) keeps the
// descriptor opened at start: under Landlock it could not be opened again.
func (r *running) reopenAudit(ctx context.Context) {
	if !r.ruleset.KeepsOpen(r.out.destination()) {
		if err := r.out.reopen(); err != nil {
			r.log.ErrorContext(ctx, "cannot reopen the audit log; writing it fails until it can be opened", "err", r.ruleset.Explain(err, sandbox.WriteFile))
		}
	}
	r.al.Probe()
}

// apply builds the new configuration and switches to it. Everything that
// can fail comes first; the switch cannot fail. A panic is a failure too: one
// that comes during the switch may leave only some of the new settings in use
// (errHalfWay), and the next reload makes the whole switch again.
func (r *running) apply(ctx context.Context) (restart []string, disconnected int, reason string, err error) {
	switching := false
	defer r.metrics.Contain(r.log, reloadPanicked, func() {
		restart, disconnected, reason, err = nil, 0, reloadInternal, errReload
		if switching {
			err = errHalfWay
		}
	})
	r.reopenAudit(ctx)
	for _, w := range r.ruleset.ResolverWarnings() {
		r.log.WarnContext(ctx, "landlock", "detail", w)
	}
	c, masked, err := buildConfig(r.flags, r.opts, r.getenv, true)
	if err != nil {
		return nil, 0, reloadConfig, r.ruleset.Explain(err, sandbox.ReadFile)
	}
	readable := r.explain(sandbox.ReadFile)
	warn := func(details []string) {
		for _, d := range details {
			r.log.WarnContext(ctx, "configuration", "detail", d)
		}
	}
	warn(masked)
	warns, err := c.Validate()
	warn(warns)
	if err != nil {
		return nil, 0, reloadConfig, problemsError{c.File, err}
	}
	// Before the file checks, so that they check the files in use.
	restart = keepRestartOnly(r.c, c)
	for _, k := range restart {
		r.log.WarnContext(ctx, "this setting changes only at restart; the running value stays", "key", k)
	}
	// From here on nothing looks at a disk that does not answer: the
	// reload would hang with it.
	live := r.liveMounts()
	paths := c.MountPaths()
	for _, m := range live {
		paths = append(paths, m.Path)
	}
	silent := r.disks.Silent(paths)
	// Under Landlock, before the file checks too: what the rules applied
	// at start do not cover keeps its running value or is left out.
	ll := r.checkLandlock(ctx, c, silent)
	restart = append(restart, ll.restart...)
	// Revocation does not wait for host key files (ADR 0008): with a host
	// key that cannot be used, the running host keys stay, and the file
	// checks below cover those.
	hostKeys, warns, err := loadHostKeys(c.Server.HostKeys, hostKeyOptions{certs: c.Server.HostCertificates, lenient: true, explain: readable})
	warn(warns)
	if err != nil {
		r.log.WarnContext(ctx, "host keys cannot be used; the running host keys stay", "err", readable(err))
		hostKeys = r.hostKeys
		c.Server.HostKeys = hostKeys.paths()
		c.Server.HostCertificates = r.c.Server.HostCertificates
	}
	// Before the file checks too; hooks that cannot be used are left out
	// or keep their running secret, so the checks cover what will run.
	hookSpecs, warns, staleHooks, err := buildHooks(c, r.hookSpecs, readable)
	warn(warns)
	if err != nil {
		return nil, 0, reloadConfig, err
	}
	staleHooks += ll.staleHooks
	warns, unavailable, err := c.CheckFSReload(live, silent)
	warn(warns)
	if err != nil {
		return nil, 0, reloadConfig, problemsError{c.File, err}
	}
	for _, name := range ll.unavailable {
		if !slices.Contains(unavailable, name) {
			unavailable = append(unavailable, name)
		}
	}
	authn, keys, warns, err := c.BuildAuthenticator(config.AuthOptions{Reload: true, Previous: r.keys, Explain: readable})
	warn(warns)
	if err != nil {
		return nil, 0, reloadConfig, readable(err)
	}
	level, err := parseLevel(c.Log.Level)
	if err != nil {
		return nil, 0, reloadConfig, err
	}
	specs, err := c.MountSpecs()
	if err != nil {
		return nil, 0, reloadConfig, err
	}
	specs = slices.DeleteFunc(specs, func(s vfs.MountSpec) bool { return slices.Contains(unavailable, s.Name) })
	mounts, mountWarns, err := r.mounts.Reload(specs, vfs.Options{Flatten: c.Defaults.Flatten, Unavailable: unavailable, Silent: silent})
	if err != nil {
		return nil, 0, reloadMounts, err
	}
	var auditFile *os.File
	defer func() { // what does not come into use, also after a panic
		if r.mounts != mounts {
			_ = mounts.Close()
		}
		if auditFile != nil {
			_ = auditFile.Close()
		}
	}()
	for _, w := range mountWarns {
		r.log.WarnContext(ctx, "mount unavailable", "err", r.ruleset.Explain(w, sandbox.ReadDir))
	}
	newAudit := c.Audit.Output != r.out.destination()
	if newAudit {
		if auditFile, err = openAuditFile(c.Audit.Output); err != nil {
			return nil, 0, reloadAuditOutput, r.ruleset.Explain(err, sandbox.WriteFile)
		}
	}
	use, err := r.srv.PrepareReload(serverConfig(c, authn, mounts, hostKeys))
	if err != nil {
		return nil, 0, reloadConfig, err
	}

	hooksByName, replaced := specsByName(hookSpecs), append(slices.Clone(r.replaced), r.mounts)

	// The switch. The new values count from here on: after a panic the next
	// reload starts from them, and the tables before stay open until then,
	// as the server may still use one.
	switching = true
	r.c, r.mounts, r.keys, r.hostKeys, r.hookSpecs, r.replaced = c, mounts, keys, hostKeys, hooksByName, replaced
	r.tables = append(r.tables, mounts)
	r.setInUse()
	disconnected = use()
	if newAudit {
		f := auditFile
		auditFile = nil
		r.out.use(c.Audit.Output, f)
		r.al.Probe() // a new file may end a failure at once
	}
	r.level.Set(level)
	r.metrics.SetMountsUnavailable(len(mounts.Unavailable()))
	r.awaitDisks(ctx, mounts, specs, silent)
	// Mounts whose directory changed; under Landlock such a mount is left
	// out as unavailable instead (checkLandlock).
	for _, name := range mounts.Reopened() {
		r.log.InfoContext(ctx, "mount reopened", "mount", name, "reason", "its path names another directory now, such as a disk mounted on it")
	}
	r.hooks.Update(hookSpecs)
	r.metrics.SetHooksNotUpdated(staleHooks)
	warnOrphans(ctx, r.log, hookSpecs)
	if was := r.pprof.Swap(c.Metrics.Pprof); r.metrics != nil && was != c.Metrics.Pprof {
		r.log.InfoContext(ctx, "pprof changed", "enabled", c.Metrics.Pprof)
	}
	r.closeReplaced()
	hostKeys.logChanges(ctx, r.log, r.loggedKeys)
	r.loggedKeys = hostKeys
	select {
	case r.reloaded <- struct{}{}:
	default:
	}
	return restart, disconnected, "", nil
}

// closeReplaced drops the references to the tables before the current one;
// r.mu must be held.
func (r *running) closeReplaced() {
	for len(r.replaced) > 0 {
		t := r.replaced[0]
		r.replaced = r.replaced[1:]
		_ = t.Close()
	}
}

// awaitDisks reloads once more when a disk that did not answer does: the
// reload could not look at its mount, which stays as it was or is left out.
// What the reload before waited for no longer counts then.
func (r *running) awaitDisks(ctx context.Context, mounts *vfs.Table, specs []vfs.MountSpec, silent []string) {
	stopBefore := r.stopAwait
	ctx, r.stopAwait = context.WithCancel(ctx)
	for _, s := range specs {
		if !slices.Contains(silent, s.Path) {
			continue
		}
		if mounts.Mount(s.Name) != nil {
			r.log.WarnContext(ctx, "configuration", "detail", toml.Key{"mounts", s.Name, "path"}.String()+": "+s.Path+" does not answer; the mount stays as it was")
		}
		answer := r.disks.Answer(s.Path)
		go func() {
			defer r.metrics.Contain(r.log, taskPanicked, nil)
			select {
			case <-ctx.Done():
				return
			case <-answer:
			}
			select {
			case r.again <- struct{}{}:
			default: // a reload is due anyway
			}
		}()
	}
	if stopBefore != nil {
		stopBefore()
	}
}

// liveMounts returns the mounts of the tables that connections still use;
// r.mu must be held.
func (r *running) liveMounts() []config.LiveMount {
	r.tables = slices.DeleteFunc(r.tables, func(t *vfs.Table) bool { return !t.Live() })
	var live []config.LiveMount
	for _, t := range r.tables {
		for _, m := range t.Mounts() {
			live = append(live, config.LiveMount{Name: m.Name(), Path: m.HostPath(), ReadOnly: m.ReadOnly()})
		}
	}
	return live
}

// keepRestartOnly copies the settings that change only at restart from the
// running configuration cur into next, and returns the keys that differ.
func keepRestartOnly(cur, next *config.Config) []string {
	var changed []string
	keep := func(key string, differ bool, copyOld func()) {
		if differ {
			changed = append(changed, key)
			copyOld()
		}
	}
	keep("server.listen", !slices.Equal(cur.Server.Listen, next.Server.Listen),
		func() { next.Server.Listen = cur.Server.Listen })
	keep("server.host_key_auto_generate", cur.Server.HostKeyAutoGenerate != next.Server.HostKeyAutoGenerate,
		func() { next.Server.HostKeyAutoGenerate = cur.Server.HostKeyAutoGenerate })
	keep("server.crypto_policy", cur.Server.CryptoPolicy != next.Server.CryptoPolicy,
		func() { next.Server.CryptoPolicy = cur.Server.CryptoPolicy })
	// The ruleset applied at start cannot be lifted or replaced (ADR 0011).
	keep("server.landlock", cur.Server.Landlock != next.Server.Landlock,
		func() { next.Server.Landlock = cur.Server.Landlock })
	keep("metrics.listen", cur.Metrics.Listen != next.Metrics.Listen,
		func() { next.Metrics.Listen = cur.Metrics.Listen })
	keep("log.format", cur.Log.Format != next.Log.Format,
		func() { next.Log.Format = cur.Log.Format })
	keep("audit.events", !slices.Equal(cur.Audit.Events, next.Audit.Events),
		func() { next.Audit.Events = cur.Audit.Events })
	keep("audit.on_error", cur.Audit.OnError != next.Audit.OnError,
		func() { next.Audit.OnError = cur.Audit.OnError })
	return changed
}

// currentHostCerts returns the certificates of the host keys in use.
func (r *running) currentHostCerts() []hostCert {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hostKeys.certs()
}

// currentMounts returns the current mount table with a reference the
// caller closes, or nil once the server shuts down.
func (r *running) currentMounts() *vfs.Table {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mounts == nil || !r.mounts.Acquire() {
		return nil
	}
	return r.mounts
}

// setInUse notes what a stop needs of the configuration in use. r.mu is held.
func (r *running) setInUse() {
	r.inUse.Store(&inUse{time.Duration(r.c.Server.ShutdownTimeout), slices.Clone(r.tables)})
}

// release closes the reference to the current mount table; reloads after
// it do nothing. One that hangs keeps it until gosftpd exits.
func (r *running) release() {
	if r.hung {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mounts != nil {
		r.closeReplaced()
		_ = r.mounts.Close()
		r.mounts = nil
	}
}
