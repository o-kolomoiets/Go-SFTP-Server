// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/config"
	"github.com/o-kolomoiets/go-sftp-server/internal/hooks"
	"github.com/o-kolomoiets/go-sftp-server/internal/hostkey"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/sandbox"
	"github.com/o-kolomoiets/go-sftp-server/internal/sdnotify"
	"github.com/o-kolomoiets/go-sftp-server/internal/server"
	"github.com/o-kolomoiets/go-sftp-server/internal/version"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

type serveOptions struct {
	config         string
	dirs           []string
	authorizedKeys string
	hostKeys       []string
	stateDir       string
	listen         string
	listenCount    int // how often --listen was given
	readOnly       bool
	onConflict     string
	user           string
	logLevel       string
	logFormat      string
	auditOutput    string
	allowRoot      bool
	ephemeral      bool
	printDetails   bool
	stopOnStdinEOF bool
	usersConf      string
	// specs are the atmoz user specs given to the root command.
	specs []string
}

func newServeCmd() *cobra.Command {
	var o serveOptions
	cmd := &cobra.Command{
		Use:   "serve [--config FILE | --dir [NAME=]PATH... | --ephemeral | --users-conf FILE]",
		Short: "Serve directories over SFTP",
		Long: `Serve directories over SFTP.

With --dir, gosftpd runs without a configuration file: every SSH user name
is accepted with the keys from --authorized-keys and gets full access to the
directories. Otherwise the configuration file is --config, $GOSFTPD_CONFIG,
./gosftpd.toml, /etc/gosftpd/config.toml or <user config dir>/gosftpd/config.toml,
whichever comes first.

When none of these exists, gosftpd serves the users of atmoz/sftp user specs
in --users-conf or $SFTP_USERS, and in its container image in
/etc/sftp/users.conf, as the atmoz/sftp image does (atmoz mode, see
'gosftpd --help' and
` + migratePage + `).
A path that --config or $GOSFTPD_CONFIG names must exist; in the image, so
must config.toml in a mounted /etc/gosftpd.

With --ephemeral, gosftpd serves a new temporary directory, or the one
--dir names, to the user test, who logs in with a random password or a
generated key, and prints the connection details as one JSON line on stdout
once it serves; logs and the audit log go to stderr. It listens on
127.0.0.1:0 unless --listen says otherwise, ignores $GOSFTPD_CONFIG,
$GOSFTPD_LISTEN and SIGHUP, and on SIGINT or SIGTERM deletes the key and
the temporary data.

With --print-details, gosftpd prints the connection details as one JSON
line on stdout once it serves, instead of the banner on stderr; a start
that fails prints one JSON line with the error and its kind (listen,
config, sandbox or other) instead. The audit log must then go to a file.
With --stop-on-stdin-eof, it stops as on SIGTERM when its stdin, which
must be a pipe or a socket, reaches end of file: the program that started
gosftpd holds the other end, and gosftpd stops when that program exits.

Flags override the environment ($GOSFTPD_LISTEN, $GOSFTPD_LOG_LEVEL,
$GOSFTPD_LOG_FORMAT), which overrides the configuration file.`,
		Example: `  gosftpd serve --dir ./share
  gosftpd serve --dir inbox=/srv/inbox --dir docs=/srv/docs --read-only
  gosftpd serve --config /etc/gosftpd/config.toml
  gosftpd serve --ephemeral
  gosftpd serve --users-conf ./users.conf`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), cmd.Flags(), o, os.Getenv, cmd.ErrOrStderr(), cmd.OutOrStdout())
		},
	}
	serveFlags(cmd.Flags(), &o, false)
	return cmd
}

// serveFlags defines the flags of serve on f. With atmoz, only those that
// apply in atmoz mode (atmozFlags), for the root command's form, whose
// uploads overwrite by default.
func serveFlags(f *pflag.FlagSet, o *serveOptions, atmoz bool) {
	root := f
	if atmoz {
		f = pflag.NewFlagSet("serve", pflag.ContinueOnError)
	}
	f.StringVar(&o.config, "config", "", "configuration file")
	f.StringArrayVar(&o.dirs, "dir", nil, "directory to serve without a configuration file, as PATH or NAME=PATH (repeatable; once with --ephemeral)")
	f.StringVar(&o.authorizedKeys, "authorized-keys", "", "with --dir: authorized_keys file (default ~/.ssh/authorized_keys)")
	f.StringVar(&o.user, "user", "", "with --dir: accept only this SSH user name (default: any)")
	f.StringVar(&o.stateDir, "state-dir", "", "with --dir or in atmoz mode: directory for the generated host key (default <user config dir>/gosftpd)")
	f.StringArrayVar(&o.hostKeys, "host-key", nil, "host private key file (repeatable)")
	o.listen = ":2022"
	f.Var(&countedString{&o.listen, &o.listenCount}, "listen", "address to listen on (once with --ephemeral, whose default is 127.0.0.1:0)")
	f.BoolVar(&o.readOnly, "read-only", false, "refuse all modifications on every mount")
	f.StringVar(&o.onConflict, "on-conflict", "rename", "when an upload targets an existing file: rename, reject, overwrite or version (atmoz mode: overwrite)")
	f.StringVar(&o.logLevel, "log-level", "info", "debug, info, warn or error")
	f.StringVar(&o.logFormat, "log-format", "text", "text or json")
	f.StringVar(&o.auditOutput, "audit-output", "stdout", "audit log destination: stdout or a file path (with --ephemeral, stdout is refused and the default goes to stderr)")
	f.BoolVar(&o.allowRoot, "allow-root", false, "run even as root (not recommended: run as a dedicated user)")
	f.BoolVar(&o.ephemeral, "ephemeral", false, "serve a temporary directory to user test, for tests; the connection details go to stdout as one JSON line")
	f.BoolVar(&o.printDetails, "print-details", false, "print the connection details as one JSON line on stdout once serving starts, or the error of a failed start, instead of the banner; the audit log must go to a file")
	f.BoolVar(&o.stopOnStdinEOF, "stop-on-stdin-eof", false, "stop as on SIGTERM when stdin, a pipe or a socket, reaches end of file; what is written to it is discarded")
	f.StringVar(&o.usersConf, "users-conf", "", "atmoz mode: a users file of atmoz/sftp user specs, one per line (in the image /etc/sftp/users.conf by default)")
	if !atmoz {
		return
	}
	o.onConflict = string(vfs.ConflictOverwrite)
	f.Lookup("on-conflict").DefValue = o.onConflict
	f.Lookup("on-conflict").Usage = "when an upload targets an existing file: overwrite, rename, reject or version"
	f.Lookup("state-dir").Usage = "directory for the generated host key (default <user config dir>/gosftpd; in the image /etc/ssh's keys, else /var/lib/gosftpd)"
	f.Lookup("users-conf").Usage = "a users file of atmoz/sftp user specs, one per line (in the image /etc/sftp/users.conf by default)"
	f.Lookup("listen").Usage = "address to listen on"
	f.Lookup("audit-output").Usage = "audit log destination: stdout or a file path"
	for _, name := range atmozFlags {
		root.AddFlag(f.Lookup(name))
	}
}

// countedString is a string flag that counts how often it is given: the
// last value wins, which --ephemeral does not accept for --listen.
type countedString struct {
	value *string
	count *int
}

func (s *countedString) String() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

func (s *countedString) Set(v string) error {
	*s.value = v
	*s.count++
	return nil
}

func (*countedString) Type() string { return "string" }

// buildConfig assembles the configuration: a file, or zero-config with
// --dir; then the environment; then flags that were set explicitly. For a
// reload it also returns where the environment or a flag overrides a value
// of the file, since editing that value then has no effect.
func buildConfig(flags *pflag.FlagSet, o serveOptions, getenv func(string) string, reload bool) (*config.Config, []string, error) {
	var (
		c            *config.Config
		err          error
		fileHostKeys []string // server.host_keys of the file, if --host-key overrides it
	)
	if err := checkFlagValues(flags, o); err != nil {
		return nil, nil, err
	}
	if len(o.dirs) > 0 {
		if o.config != "" {
			return nil, nil, usageError{errors.New("--dir and --config cannot be used together")}
		}
		if c, err = zeroConfig(o, reload); err != nil {
			return nil, nil, err
		}
	} else {
		for _, name := range []string{"authorized-keys", "user", "state-dir"} {
			if flags.Changed(name) {
				return nil, nil, usageError{fmt.Errorf("--%s only applies with --dir; with a configuration file set it there", name)}
			}
		}
		if c, err = loadConfig(o.config, getenv); err != nil {
			// The hint is for a start; a running server logs one line.
			if he, ok := errors.AsType[hintError](err); reload && ok {
				err = configError{he.err}
			}
			return nil, nil, err
		}
		if flags.Changed("read-only") && o.readOnly {
			for _, m := range c.Mounts {
				m.ReadOnly = true
			}
		}
		if flags.Changed("on-conflict") {
			for _, m := range c.Mounts {
				m.OnConflict = o.onConflict
			}
		}
		if flags.Changed("host-key") {
			if c.Defined("server.host_keys") {
				fileHostKeys = c.Server.HostKeys
			}
			c.Server.HostKeys = absPaths(o.hostKeys)
		}
	}
	// What the file says, before the environment and flags override it.
	file := map[string]string{"log.level": c.Log.Level, "audit.output": c.Audit.Output}
	set := applyOverrides(c, flags, o, getenv)
	var masked []string
	if reload {
		// At start runServe checks this, in every mode.
		if err := checkDetailsAudit(o, c); err != nil {
			return nil, nil, err
		}
		final := map[string]string{"log.level": c.Log.Level, "audit.output": c.Audit.Output}
		for _, k := range slices.Sorted(maps.Keys(set)) {
			if c.File != "" && c.Defined(k) && file[k] != final[k] {
				masked = append(masked, fmt.Sprintf("%s = %q in %s has no effect: %s overrides it", k, file[k], c.File, set[k]))
			}
		}
		if fileHostKeys != nil && !slices.Equal(fileHostKeys, c.Server.HostKeys) {
			masked = append(masked, fmt.Sprintf("server.host_keys in %s has no effect: --host-key overrides it", c.File))
		}
	}
	return c, masked, nil
}

// applyOverrides applies the environment and then the flags that were set.
// It returns the keys of reloadable settings they set, with the variable
// or the flag.
func applyOverrides(c *config.Config, flags *pflag.FlagSet, o serveOptions, getenv func(string) string) (set map[string]string) {
	set = applyEnv(c, getenv)
	if flags.Changed("listen") {
		c.Server.Listen = []string{o.listen}
	}
	if flags.Changed("log-level") {
		c.Log.Level = o.logLevel
		set["log.level"] = "--log-level"
	}
	if flags.Changed("log-format") {
		c.Log.Format = o.logFormat
	}
	if flags.Changed("audit-output") {
		c.Audit.Output = o.auditOutput
		if o.auditOutput != "stdout" {
			c.Audit.Output = absPath(o.auditOutput)
		}
		set["audit.output"] = "--audit-output"
	}
	return set
}

// applyEnv applies the environment variables that override the file. It
// returns the keys of reloadable settings it set, with the variable.
func applyEnv(c *config.Config, getenv func(string) string) (set map[string]string) {
	set = map[string]string{}
	if v := getenv(config.EnvListen); v != "" {
		c.Server.Listen = strings.Split(v, ",")
	}
	if v := getenv(config.EnvLogLevel); v != "" {
		c.Log.Level = v
		set["log.level"] = "$" + config.EnvLogLevel
	}
	if v := getenv(config.EnvLogFormat); v != "" {
		c.Log.Format = v
	}
	return set
}

// checkFlagValues reports bad flag values under the flag's name rather than
// as a configuration key. A flag whose own value is missing takes the next
// argument, which may be an atmoz user spec with its password, so a value
// with ':' is not shown (ADR 0012): none of these flags has a valid one,
// and --listen's is shown only when it is HOST:PORT with a port number,
// whose range is what can be wrong.
func checkFlagValues(flags *pflag.FlagSet, o serveOptions) error {
	for _, f := range []struct{ name, value, want string }{
		{"on-conflict", o.onConflict, "rename, reject, overwrite or version"},
		{"log-level", o.logLevel, "debug, info, warn or error"},
		{"log-format", o.logFormat, "text or json"},
	} {
		if strings.Contains(f.value, ":") {
			return usageError{fmt.Errorf("--%s: want %s (the value is not shown: it contains ':', as an atmoz user spec does)", f.name, f.want)}
		}
	}
	if flags.Changed("listen") && strings.Contains(o.listen, ":") {
		_, port, err := net.SplitHostPort(o.listen)
		if _, perr := strconv.Atoi(port); err != nil || perr != nil {
			return usageError{errors.New("--listen: want HOST:PORT or :PORT, with a port number (the value is not shown: it contains ':', as an atmoz user spec does)")}
		}
	}
	if flags.Changed("on-conflict") || len(o.dirs) > 0 {
		if _, err := vfs.ParseConflictPolicy(o.onConflict); err != nil {
			return usageError{fmt.Errorf("--on-conflict: %w", err)}
		}
	}
	if _, _, err := newLogger(io.Discard, o.logLevel, o.logFormat); err != nil {
		return usageError{fmt.Errorf("--%w", err)}
	}
	return nil
}

// loadConfig finds and loads the configuration file. When there is none,
// or the file is a directory, the error says how to create one.
func loadConfig(explicit string, getenv func(string) string) (*config.Config, error) {
	path, err := config.Find(explicit, getenv)
	if err != nil {
		return nil, findError(err, getenv)
	}
	c, err := config.Load(path)
	if err != nil {
		return nil, configError{err}
	}
	return c, nil
}

// findError is the error of config.Find, with a hint when there is no
// file or it is a directory.
func findError(err error, getenv func(string) string) error {
	if h := configHint(err, getenv); h != nil {
		err = h
	}
	return configError{err}
}

// zeroConfig builds the configuration of serve --dir. On reload, a missing
// default authorized_keys file is left to BuildAuthenticator, which then
// refuses every login.
func zeroConfig(o serveOptions, reload bool) (*config.Config, error) {
	c := config.Default()
	c.Defaults.OnConflict = o.onConflict
	specs, err := parseDirs(o.dirs, reload)
	if err != nil {
		return nil, usageError{err}
	}
	for _, s := range specs {
		if _, dup := c.Mounts[s.Name]; dup {
			return nil, usageError{fmt.Errorf("two --dir have the name %q; name them with --dir NAME=PATH", s.Name)}
		}
		m := c.AddMount(s.Name, s.Path)
		m.ReadOnly = o.readOnly
	}

	keys := o.authorizedKeys
	if keys == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, configError{errors.New("no --authorized-keys given and no home directory")}
		}
		keys = filepath.Join(home, ".ssh", "authorized_keys")
		if _, err := os.Stat(keys); err != nil && !reload {
			return nil, configError{fmt.Errorf("no --authorized-keys given and %s does not exist; add your public key there or pass --authorized-keys FILE", keys)}
		}
	}
	c.AnyUser = &config.ZeroConfigUser{Name: o.user, AuthorizedKeysFile: absPath(keys)}

	if len(o.hostKeys) > 0 {
		c.Server.HostKeys = absPaths(o.hostKeys)
	} else {
		dir := o.stateDir
		if dir == "" {
			if dir, err = defaultStateDir(); err != nil {
				return nil, configError{err}
			}
		}
		c.Server.HostKeys = []string{filepath.Join(absPath(dir), hostkey.DefaultFile)}
		c.Server.HostKeyAutoGenerate = true
	}
	return c, nil
}

func defaultStateDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot find a state directory, use --state-dir: %w", err)
	}
	return filepath.Join(dir, "gosftpd"), nil
}

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func absPaths(ps []string) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = absPath(p)
	}
	return out
}

// problemsError lists every validation error, one per line.
type problemsError struct {
	file string
	err  error
}

func (e problemsError) Error() string {
	var lines []string
	if joined, ok := e.err.(interface{ Unwrap() []error }); ok {
		for _, err := range joined.Unwrap() {
			lines = append(lines, err.Error())
		}
	} else {
		lines = []string{e.err.Error()}
	}
	where := "configuration"
	if e.file != "" {
		where = e.file
	}
	noun := "problems"
	if len(lines) == 1 {
		noun = "problem"
	}
	return fmt.Sprintf("%s: %d %s:\n  %s", where, len(lines), noun, strings.Join(lines, "\n  "))
}

func (e problemsError) Unwrap() error { return e.err }

// startPatience is how long a start waits for the disks of its mounts. A
// network disk may have to wake up first.
const startPatience = 30 * time.Second

// checkConfig validates c, with disks also against the file system, and
// returns the warnings.
func checkConfig(c *config.Config, disks *config.Disks) ([]string, error) {
	warns, err := c.Validate()
	if err != nil {
		return warns, configError{problemsError{c.File, err}}
	}
	if disks != nil {
		fsWarns, err := c.CheckFS(disks)
		warns = append(warns, fsWarns...)
		if err != nil {
			return warns, configError{problemsError{c.File, err}}
		}
	}
	return warns, nil
}

func runServe(ctx context.Context, flags *pflag.FlagSet, o serveOptions, getenv func(string) string, stderr, stdout io.Writer) (err error) {
	catchSIGPIPE()

	// With --print-details, a start that fails says why on stdout too,
	// last, with the final error; once serving has started, an error is
	// no failed start.
	serving := false
	if o.printDetails {
		defer func() {
			if err != nil && !serving {
				reportFailure(stdout, err)
			}
		}()
	}

	// SIGHUP reloads. Its default action would kill the process, so it is
	// caught from the start; a signal during startup waits for the loop.
	hup, injected := ctx.Value(hupKey{}).(<-chan os.Signal)
	if !injected {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGHUP)
		// Ignored, not reset, once serving ends: a reload sent during the
		// drain must not kill the process.
		defer signal.Ignore(syscall.SIGHUP)
		hup = ch
	}

	euid, injected := ctx.Value(euidKey{}).(int)
	if !injected {
		euid = os.Geteuid()
	}
	if err := checkRoot(o.allowRoot, euid); err != nil {
		return err
	}
	if err := checkDetailsFlags(flags, o); err != nil {
		return err
	}
	var stdin *os.File // with --stop-on-stdin-eof
	if o.stopOnStdinEOF {
		if stdin, err = stopStdin(ctx); err != nil {
			return err
		}
	}
	mode, modeWarns, err := selectMode(flags, o, getenv)
	if err != nil {
		return err
	}
	var (
		c   *config.Config
		eph *ephemeral // serve --ephemeral
		atm *atmozMode // atmoz mode
	)
	switch mode {
	case modeEphemeral:
		if c, eph, err = newEphemeral(flags, o, getenv); err != nil {
			return err
		}
		// Last, once the server has stopped, whatever the result.
		defer func() {
			if rerr := eph.remove(ctx); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}()
		modeWarns = append(modeWarns, eph.warnings...)
	case modeAtmoz:
		if c, atm, err = newAtmoz(flags, o, getenv); err != nil {
			return err
		}
		modeWarns = append(modeWarns, atm.warnings...)
	case modeFile, modeDir:
		if c, _, err = buildConfig(flags, o, getenv, false); err != nil {
			return err
		}
	}
	if err := checkDetailsAudit(o, c); err != nil {
		return err
	}
	warns, err := checkConfig(c, &config.Disks{Patience: startPatience})
	if err != nil {
		return err
	}
	log, level, err := newLogger(stderr, c.Log.Level, c.Log.Format)
	if err != nil {
		return configError{err}
	}
	if eph != nil {
		eph.log = log
	}
	if atm != nil {
		atm.logMode(ctx, log)
	}
	for _, w := range slices.Concat(modeWarns, warns) {
		log.WarnContext(ctx, "configuration", "detail", w)
	}

	authn, keyFiles, keyWarns, err := c.BuildAuthenticator(config.AuthOptions{})
	for _, w := range keyWarns { // also when they explain the error
		log.WarnContext(ctx, "configuration", "detail", w)
	}
	if err != nil {
		return configError{err}
	}
	keys, hkWarns, err := loadHostKeys(c.Server.HostKeys, hostKeyOptions{generate: c.Server.HostKeyAutoGenerate, certs: c.Server.HostCertificates})
	for _, w := range hkWarns {
		log.WarnContext(ctx, "configuration", "detail", w)
	}
	if err != nil {
		return configError{err}
	}
	if eph != nil {
		keys = eph.hostKeys() // only in memory: server.host_keys is empty
	}
	specs, err := c.MountSpecs()
	if err != nil {
		return configError{err}
	}
	mounts, err := vfs.Open(specs, vfs.Options{Flatten: c.Defaults.Flatten, Unavailable: c.Unavailable, AllowEmpty: c.Atmoz})
	if err != nil {
		return configError{err}
	}

	auditStdout := stdout
	if eph != nil {
		auditStdout = stderr // stdout carries only the connection details
	}
	out, err := openAuditOutput(c.Audit.Output, auditStdout)
	if err != nil {
		_ = mounts.Close()
		return configError{err}
	}
	defer out.Close()
	al, err := audit.NewWithOptions(out, log, c.AuditOptions())
	if err != nil {
		_ = mounts.Close()
		return configError{err}
	}

	// Without the admin listener nothing is counted.
	var metrics *obs.Metrics
	if c.Metrics.Listen != "" {
		metrics = obs.NewMetrics(version.Get().Version)
	}
	hookSpecs, _, _, err := buildHooks(c, nil, nil)
	if err != nil {
		_ = mounts.Close()
		return configError{err}
	}
	// It always exists, so that a reload can add the first hook; it loads
	// the TLS roots now, before the sandbox hides them. Its hooks, and with
	// them its workers, come after the sandbox step.
	var ruleset atomic.Pointer[sandbox.Ruleset] // set by the sandbox step
	dispatcher := hooks.New(hooks.Options{
		Log: log, Metrics: metrics,
		NameWarnings: func() []string { return ruleset.Load().ResolverWarnings() },
	})
	defer dispatcher.Close(time.Now()) // on early returns; a no-op after the drain
	cfg := serverConfig(c, authn, mounts, keys)
	cfg.Audit, cfg.Log, cfg.Metrics, cfg.CryptoPolicy, cfg.Hooks = al, log, metrics, c.Server.CryptoPolicy, dispatcher
	srv, err := server.New(cfg)
	if err != nil {
		_ = mounts.Close()
		return err
	}
	metrics.SetSources(obs.Sources{
		BansActive: srv.ActiveBans, AuditWriteErrors: al.WriteErrors, AuditFailing: al.Failing,
		HookQueueLength: dispatcher.QueueLength,
	})
	disks, injected := ctx.Value(disksKey{}).(*config.Disks)
	if !injected {
		disks = &config.Disks{Patience: diskPatience}
	}
	disks.Recovered = func(v any) { metrics.Recovered(log, v, taskPanicked) }
	r := &running{
		flags: flags, opts: o, getenv: getenv, log: log, level: level, out: out, al: al, srv: srv,
		metrics: metrics, hooks: dispatcher, c: c, mounts: mounts, tables: []*vfs.Table{mounts}, keys: keyFiles,
		hostKeys: keys, loggedKeys: keys, hookSpecs: specsByName(hookSpecs), reloaded: make(chan struct{}, 1),
		disks: disks, again: make(chan struct{}, 1),
	}
	r.setInUse()
	r.pprof.Store(c.Metrics.Pprof)
	if c.File != "" {
		// A reload reads this file again, not the first one found then.
		r.opts.config = absPath(c.File)
	}
	defer r.release()

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if stdin != nil {
		// End of file on stdin stops serve as the first SIGTERM does: a
		// signal after it is the second one.
		var stopOnEOF context.CancelFunc
		ctx, stopOnEOF = context.WithCancel(ctx)
		defer stopOnEOF()
		go watchStdin(ctx, stdin, log, metrics, stopOnEOF)
	}

	var listeners []net.Listener
	// TCP keepalive finds dead peers before the SSH handshake too; after it,
	// keepalive@openssh.com requests do (keepalive_interval).
	lc := net.ListenConfig{KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: time.Minute, Interval: 15 * time.Second, Count: 4}}
	for _, addr := range c.Server.Listen {
		// Not ctx: a stop asked for while starting (SIGTERM, or end of
		// file on stdin) would fail the lookup of a host name, which
		// --print-details would report as a listen error.
		ln, err := lc.Listen(context.WithoutCancel(ctx), "tcp", addr)
		if err != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
			return listenError{addr, err}
		}
		listeners = append(listeners, ln)
	}
	health := obs.NewHealth(al.Available)
	var admin *adminListener
	if c.Metrics.Listen != "" {
		if admin, err = listenAdmin(ctx, c.Metrics.Listen, metrics, health, &r.pprof, log); err != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
			return listenError{c.Metrics.Listen, err}
		}
	}

	// The sandbox step (ADR 0011): everything gosftpd opens at start is
	// open, and no hook, background goroutine or connection runs yet.
	sb, err := applySandbox(ctx, c, mounts, eph.heldDir(), log)
	if err != nil {
		for _, l := range listeners {
			_ = l.Close()
		}
		if admin != nil {
			admin.stop(ctx)
		}
		return sandboxError{err}
	}
	r.ruleset = sb.Ruleset
	ruleset.Store(sb.Ruleset)
	if eph != nil {
		eph.landlocked = sb.Ruleset != nil
		r.noReload = ephemeralNoReload
	}
	if atm != nil {
		r.noReload = atmozNoReload
	}
	dispatcher.Update(hookSpecs)
	warnOrphans(ctx, log, hookSpecs)

	if !o.printDetails { // whose line replaces it
		printBanner(stderr, bannerInfo{c: c, listeners: listeners, admin: admin, keys: keys, auth: authn, mounts: mounts})
	}
	addrs := make([]string, len(listeners))
	for i, ln := range listeners {
		addrs[i] = ln.Addr().String()
	}
	startAttrs := []slog.Attr{slog.String("version", version.Get().Version), slog.String("listen", strings.Join(addrs, ","))}
	if admin != nil {
		startAttrs = append(startAttrs, slog.String("metrics_listen", admin.addr()))
	}
	startAttrs = append(startAttrs, trustedProxiesAttr(c)...)
	if sb.Status != "" { // only on Linux
		startAttrs = append(startAttrs, slog.String("landlock", sb.Status))
	}
	al.Event("server.start", startAttrs...)

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var background sync.WaitGroup // until the stop has waited for them
	// These open the directories of the mounts, and Windows removes none that
	// is open: serve --ephemeral removes its own at the end. A disk that does
	// not answer can hold them up: the stop goes on without them.
	var looking sync.WaitGroup
	defer func() { waitAtMost(context.WithoutCancel(ctx), &looking, time.Second) }()
	looking.Go(func() { cleanTemp(serveCtx, r.currentMounts, log, metrics) })
	background.Go(func() { watchHostCerts(serveCtx, r.currentHostCerts, r.reloaded, log, metrics, time.Minute) })
	background.Go(func() { r.reloadLoop(serveCtx, hup) })
	probe := auditProbeInterval // which a test sets; a stop may not wait for the goroutine
	background.Go(func() { recoverAudit(serveCtx, al, probe, log, metrics) })
	if admin != nil {
		admin.start() // before the SSH listeners accept; stopped last
		defer admin.stop(ctx)
	}
	served := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func() {
			err := errors.New("internal error in a listener")
			defer func() { served <- err }()
			defer metrics.Contain(log, "internal error in a listener; the server stops", nil)
			err = srv.Serve(serveCtx, ln)
		}()
	}
	var serveErr error
	pending := len(listeners)
	// serve --ephemeral and --print-details print their line now that it
	// serves, just before it reports ready; if they cannot, it stops at
	// once.
	serving = true
	switch {
	case eph != nil:
		serveErr = eph.announce(stdout, listeners[0].Addr())
	case o.printDetails:
		serveErr = announceDetails(ctx, stdout, listeners, keys, log)
	}
	if serveErr == nil {
		health.SetReady()
		if err := sdnotify.Ready(); err != nil {
			log.DebugContext(ctx, "sd_notify", "err", err)
		}
		select {
		case serveErr = <-served:
			pending--
		case <-ctx.Done():
		}
	}
	health.SetStopping()
	if err := sdnotify.Stopping(); err != nil {
		log.DebugContext(ctx, "sd_notify", "err", err)
	}
	srv.Drain() // now, though the stop may wait for a reload first
	cancel()
	// A second signal ends the stop at once, and still in order: it closes
	// the connections, whose cut transfers the audit log gets, and ends the
	// hooks. A third one, should something of that hang, has its default
	// action, which ends gosftpd as it is.
	hurry, stopHurry := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	defer stopHurry()
	stop()
	defer context.AfterFunc(hurry, func() {
		defer metrics.Contain(log, taskPanicked, nil)
		stopHurry()
		dispatcher.Interrupt()
	})()
	// No reload runs during the shutdown, unless one hangs: with a key file
	// on a disk that does not answer, for example, it never ends.
	if !waitAtMost(hurry, &background, r.disks.Patience+time.Second) {
		r.hung = true
		log.WarnContext(ctx, "a reload has not ended, as it waits for a disk; stopping all the same")
	}
	timeout := r.inUse.Load().shutdownTimeout
	// A reload can raise shutdown_timeout, while systemd's TimeoutStopSec
	// is fixed: ask for the time this stop may take, from now, in a
	// datagram of its own once the final value is known (ADR 0011).
	if err := sdnotify.ExtendTimeout(timeout + stopSlack); err != nil {
		log.DebugContext(ctx, "sd_notify", "err", err)
	}
	log.InfoContext(ctx, "shutting down", "timeout", timeout)
	for range pending {
		<-served
	}
	drain := time.Now()
	sctx, cancelShutdown := context.WithTimeout(hurry, timeout)
	defer cancelShutdown()
	waiting, endWait := context.WithCancel(context.WithoutCancel(ctx))
	err = srv.Shutdown(sctx, r.giveUp(waiting, sctx, &looking))
	endWait()
	switch {
	case err == nil:
	case hurry.Err() != nil:
		log.InfoContext(ctx, "second signal: closed the connections that were open")
	default:
		log.WarnContext(ctx, "closed connections that did not finish in time")
	}
	// Hooks delivered during the drain; they get what is left of the
	// timeout, at least 5 s (ADR 0010).
	deadline := drain.Add(timeout)
	if least := time.Now().Add(hookGrace); deadline.Before(least) {
		deadline = least
	}
	dispatcher.Close(deadline)
	r.release()
	al.Event("server.stop")
	return serveErr
}

// serverConfig returns the reloadable part of the server configuration.
func serverConfig(c *config.Config, authn *auth.Authenticator, mounts *vfs.Table, keys hostKeys) server.Config {
	cfg := server.Config{
		AnnounceHostKeys:      c.Server.AnnounceHostKeys,
		Auth:                  authn,
		Mounts:                mounts,
		Grants:                c.Grants,
		Methods:               c.Auth.Methods,
		Bans:                  c.Bans(),
		HandshakeTimeout:      time.Duration(c.Server.HandshakeTimeout),
		IdleTimeout:           offIfZero(c.Server.IdleTimeout),
		KeepaliveInterval:     offIfZero(c.Server.KeepaliveInterval),
		MaxConnections:        c.Limits.MaxConnections,
		MaxConnectionsPerIP:   c.Limits.MaxConnectionsPerIP,
		MaxPreauthConnections: c.Limits.MaxPreauthConnections,
		MaxSessionsPerConn:    c.Limits.MaxSessionsPerConn,
		MaxOpenHandles:        c.Limits.MaxOpenHandles,
		MaxAuthTries:          c.Limits.MaxAuthTries,
		DisconnectRevoked:     c.Reload.DisconnectRemovedUsers,
		TrustedProxies:        c.TrustedProxyPrefixes(),
	}
	keys.apply(&cfg)
	return cfg
}

// trustedProxiesAttr returns the trusted_proxies field of server.start and
// server.reload, comma-separated as listen is, or none when no proxy is
// trusted.
func trustedProxiesAttr(c *config.Config) []slog.Attr {
	prefixes := c.TrustedProxyPrefixes()
	if len(prefixes) == 0 {
		return nil
	}
	s := make([]string, len(prefixes))
	for i, p := range prefixes {
		s[i] = p.String()
	}
	return []slog.Attr{slog.String("trusted_proxies", strings.Join(s, ","))}
}

// euidKey carries the effective user id that serve checks instead of the
// process's (tests: the refusal of root is tested as any user).
type euidKey struct{}

// checkRoot refuses to serve as root unless allowed: a confinement bug
// would then expose the whole host.
func checkRoot(allow bool, euid int) error {
	if euid != 0 || allow {
		return nil
	}
	return usageError{errors.New("refusing to run as root: run gosftpd as a dedicated unprivileged user (for example 'gosftpd'), or pass --allow-root if you really mean it")}
}

// offIfZero maps a configured 0 ("off") to the server's negative "off".
func offIfZero(d config.Duration) time.Duration {
	if d == 0 {
		return -1
	}
	return time.Duration(d)
}

// newLogger returns the operational logger and its level, which a reload
// can change.
func newLogger(w io.Writer, level, format string) (*slog.Logger, *slog.LevelVar, error) {
	lv, err := parseLevel(level)
	if err != nil {
		return nil, nil, err
	}
	v := new(slog.LevelVar)
	v.Set(lv)
	opts := &slog.HandlerOptions{Level: v}
	switch format {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), v, nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), v, nil
	default:
		return nil, nil, fmt.Errorf("log-format: unknown format %q (want text or json)", format)
	}
}

func parseLevel(level string) (slog.Level, error) {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		return 0, fmt.Errorf("log-level: %w", err)
	}
	return lv, nil
}

// parseDirs turns --dir values into mounts. "NAME=PATH" names a mount;
// otherwise the name is the last path component. On reload a directory is
// not checked here: CheckFSReload makes a missing one unavailable instead
// of failing the reload.
func parseDirs(dirs []string, reload bool) ([]vfs.MountSpec, error) {
	specs := make([]vfs.MountSpec, 0, len(dirs))
	for _, d := range dirs {
		name, p, ok := strings.Cut(d, "=")
		if !ok || !vfs.ValidMountName(name) {
			name, p = "", d
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("--dir %q: %w", d, err)
		}
		if !reload {
			fi, err := os.Stat(abs)
			if err != nil {
				return nil, fmt.Errorf("--dir %q: %w", d, err)
			}
			if !fi.IsDir() {
				return nil, fmt.Errorf("--dir %q: not a directory", d)
			}
		}
		if name == "" {
			name = filepath.Base(abs)
		}
		if filepath.Base(abs) == vfs.UserPlaceholder {
			return nil, fmt.Errorf("--dir %q: per-user directories ({user}) need a configuration file", d)
		}
		specs = append(specs, vfs.MountSpec{Name: name, Path: abs})
	}
	return specs, nil
}

type bannerInfo struct {
	c         *config.Config
	listeners []net.Listener
	admin     *adminListener // nil without [metrics] listen
	keys      hostKeys
	auth      *auth.Authenticator
	mounts    *vfs.Table
}

func printBanner(w io.Writer, b bannerInfo) {
	host, port := connectHost(b.listeners[0].Addr())
	fmt.Fprintln(w, version.Get())
	if b.c.File != "" {
		fmt.Fprintf(w, "config:  %s\n", b.c.File)
	}
	for _, k := range b.keys {
		info := k.cur.path
		switch {
		case info == "":
			info = "in memory (generated, never written)"
		case k.cur.generated:
			info += " (generated, 0600)"
		}
		fmt.Fprintf(w, "host key: %s\n", info)
		fmt.Fprintf(w, "  %s\n", keyLabel(k.cur.pub))
		fmt.Fprintf(w, "  known_hosts: %s\n", hostkey.KnownHostsLine(host, port, k.cur.pub))
		if k.cur.cert != nil {
			fmt.Fprintf(w, "  certificate: %s\n", describeCert(k.cur.cert))
		}
		if k.next != nil {
			fmt.Fprintf(w, "  next key: %s (announced; used for key exchange after rotate --finish)\n", k.next.path)
			fmt.Fprintf(w, "    %s\n", keyLabel(k.next.pub))
			fmt.Fprintf(w, "    known_hosts: %s\n", hostkey.KnownHostsLine(host, port, k.next.pub))
			if k.next.cert != nil {
				fmt.Fprintf(w, "    certificate: %s\n", describeCert(k.next.cert))
			}
		}
		if k.old != nil {
			fmt.Fprintf(w, "  previous key: %s (announced until rotate --retire)\n", k.old.path)
			fmt.Fprintf(w, "    %s\n", keyLabel(k.old.pub))
		}
	}
	user := "<user>"
	if z := b.c.AnyUser; z != nil {
		fmt.Fprintf(w, "auth:    publickey, %d keys from %s\n", b.auth.Len(), z.AuthorizedKeysFile)
		if z.Name != "" {
			user = z.Name
		}
	} else {
		fmt.Fprintf(w, "auth:    %s, %d users, %d keys\n", strings.Join(b.c.Auth.Methods, ", "), len(b.c.Users), b.auth.Len())
	}
	if b.c.EphemeralDir != "" {
		user = ephemeralUser
	}
	if b.c.Atmoz && len(b.c.Users) == 1 {
		user = slices.Collect(maps.Keys(b.c.Users))[0]
	}
	for _, m := range b.mounts.Mounts() {
		mode := "rw"
		if m.ReadOnly() {
			mode = "ro"
		}
		vpath := "/" + m.Display()
		if b.mounts.Flattened() {
			vpath = "/"
		}
		o := m.Options()
		extra := ""
		if o.AtomicUploads {
			extra = ", atomic_uploads"
		}
		if user := atmozUser(b.c, m.Name()); user != "" {
			extra += ", user " + user
		}
		fmt.Fprintf(w, "mounts:  %s -> %s (%s, on_conflict=%s%s)\n", vpath, m.HostPath(), mode, o.OnConflict, extra)
	}
	addrs := make([]string, len(b.listeners))
	for i, ln := range b.listeners {
		addrs[i] = ln.Addr().String()
	}
	fmt.Fprintf(w, "listen:  %s\n", strings.Join(addrs, ", "))
	if b.admin != nil {
		fmt.Fprintf(w, "metrics: http://%s/metrics\n", b.admin.addr())
	}
	fmt.Fprintf(w, "connect: sftp -P %d %s@%s\n", port, user, sftpHost(host))
}

// sftpHost returns host as an sftp command line names it: an IPv6
// address in brackets, which sftp needs to tell it from a path.
func sftpHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// connectHost picks a host name for the connect hints.
func connectHost(addr net.Addr) (string, int) {
	host, portStr, _ := net.SplitHostPort(addr.String())
	port, _ := strconv.Atoi(portStr)
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		if h, err := os.Hostname(); err == nil && h != "" {
			return h, port
		}
		return "localhost", port
	}
	return host, port
}

// taskPanicked is what the log says about a panic in a background task of
// serve. It ends one round of the task at most: the next one comes in its time
// (ADR 0016).
const taskPanicked = "internal error in a background task; the server goes on"

// cleanTemp removes temporary files of interrupted uploads at start and
// then every TempMaxAge/4 until ctx is done, in the mount table current at
// each pass.
func cleanTemp(ctx context.Context, current func() *vfs.Table, log *slog.Logger, m *obs.Metrics) {
	defer m.Contain(log, taskPanicked, nil)
	pass := func() {
		defer m.Contain(log, taskPanicked, nil)
		mounts := current()
		if mounts == nil {
			return
		}
		defer mounts.Close()
		if n := mounts.CleanTemp(ctx); n > 0 {
			log.InfoContext(ctx, "removed temporary files of interrupted uploads", "count", n, "older_than", vfs.TempMaxAge)
		}
	}
	tick := time.NewTicker(vfs.TempMaxAge / 4)
	defer tick.Stop()
	for {
		pass()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
