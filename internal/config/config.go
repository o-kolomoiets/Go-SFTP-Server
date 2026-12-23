// SPDX-License-Identifier: Apache-2.0

// Package config loads, validates and checks the gosftpd configuration file
// (TOML, schema version 1; ROADMAP §6.6).
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// Version is the configuration schema version this build understands.
const Version = 1

// maxFileSize bounds a configuration file.
const maxFileSize = 1 << 20

// Config is the whole configuration.
type Config struct {
	ConfigVersion int               `toml:"config_version"`
	Include       []string          `toml:"include,omitempty"`
	Server        Server            `toml:"server"`
	Limits        Limits            `toml:"limits"`
	Auth          Auth              `toml:"auth"`
	Defaults      Defaults          `toml:"defaults"`
	Mounts        map[string]*Mount `toml:"mounts"`
	Users         map[string]*User  `toml:"users"`
	Log           Log               `toml:"log"`
	Audit         Audit             `toml:"audit"`
	Reload        Reload            `toml:"reload"`
	Metrics       Metrics           `toml:"metrics"`
	Hooks         []*Hook           `toml:"hooks"`

	// File is the file the configuration was loaded from, "" when it was
	// built from command-line flags. Files lists File and every included
	// file.
	File  string   `toml:"-"`
	Files []string `toml:"-"`
	// SetInFile are the keys that File itself sets, sorted, without the
	// tables that hold them: limits.max_connections, mounts.inbox.path.
	// The keys below users and hooks appear only as "users" and "hooks".
	SetInFile []string `toml:"-"`
	// AnyUser is set in zero-config mode (serve --dir): every SSH user name
	// is accepted with these keys and gets full access to every mount.
	AnyUser *ZeroConfigUser `toml:"-"`
	// EphemeralDir is set by serve --ephemeral (ADR 0012): the directory
	// it created for the client key and, without --dir, the data, whose
	// entries it removes at exit. The host key is generated in memory,
	// so server.host_keys is empty.
	EphemeralDir string `toml:"-"`
	// Atmoz is set in atmoz mode (ADR 0012): the users and their mounts
	// come from atmoz/sftp user specs (internal/atmoz). No mount at all,
	// and a user without mounts or without a way to log in, are allowed:
	// the atmoz loader warns about them in its own terms.
	Atmoz bool `toml:"-"`
	// Unavailable names mounts that cannot be served now: in atmoz mode a
	// directory that could not be created or opened, and for init
	// --allow-missing one that is missing. CheckFS and the Landlock rules
	// leave them out; serve passes them to vfs as unavailable, so that
	// their users find them unavailable and the other mounts work.
	Unavailable []string `toml:"-"`
	// Inlined are files that were read once, at start, into the
	// configuration: in atmoz mode the users file and the key files of
	// /home/<user>/.ssh/keys/. They are not configuration files (Files),
	// get no Landlock rule and are never read again; CheckFS refuses them
	// inside a mount, as any trusted file.
	Inlined []InlinedFile `toml:"-"`

	defined map[string]bool // keys set in File
}

// InlinedFile is a file of Config.Inlined.
type InlinedFile struct {
	Path string
	What string // for messages, such as "the atmoz users file"
	// Secret marks a file with passwords or hashes, which no mount may
	// cover, a read-only one included, and which CheckFS warns about when
	// all users can read it.
	Secret bool
}

// Defined reports whether the main file sets key, such as "log.level".
func (c *Config) Defined(key string) bool { return c.defined[key] }

// Server is the [server] table.
type Server struct {
	Listen              []string `toml:"listen"`
	HostKeys            []string `toml:"host_keys"`
	HostKeyAutoGenerate bool     `toml:"host_key_auto_generate"`
	// HostCertificates serves "<key>-cert.pub" with each host key, and
	// AnnounceHostKeys announces the host keys, with their next and
	// previous keys, to OpenSSH clients after login (ADR 0008).
	HostCertificates  bool     `toml:"host_certificates"`
	AnnounceHostKeys  bool     `toml:"announce_host_keys"`
	CryptoPolicy      string   `toml:"crypto_policy"`
	HandshakeTimeout  Duration `toml:"handshake_timeout"`
	IdleTimeout       Duration `toml:"idle_timeout"`
	KeepaliveInterval Duration `toml:"keepalive_interval"`
	ShutdownTimeout   Duration `toml:"shutdown_timeout"`
	// TrustedProxies are the load balancers whose connections begin with a
	// PROXY protocol header that names the client (ADR 0011): addresses
	// or CIDR blocks, as allow_from takes them. Reloadable.
	TrustedProxies []string `toml:"trusted_proxies"`
	// Landlock is "auto", "off" or "required" (ADR 0011); it changes
	// only at restart.
	Landlock string `toml:"landlock"`
}

// Reload is the [reload] table: what a reload on SIGHUP does besides
// switching new logins to the new configuration.
type Reload struct {
	// DisconnectRemovedUsers closes the connections whose login the new
	// configuration would refuse: the user was removed, disabled or has
	// expired, or the key or password used was removed or changed, or
	// allow_from no longer matches.
	DisconnectRemovedUsers bool `toml:"disconnect_removed_users"`
}

// Limits is the [limits] table.
type Limits struct {
	MaxConnections        int `toml:"max_connections"`
	MaxConnectionsPerIP   int `toml:"max_connections_per_ip"`
	MaxPreauthConnections int `toml:"max_preauth_connections"`
	MaxSessionsPerConn    int `toml:"max_sessions_per_conn"`
	MaxOpenHandles        int `toml:"max_open_handles"`
	MaxAuthTries          int `toml:"max_auth_tries"`
}

// Auth is the [auth] table.
type Auth struct {
	Methods []string `toml:"methods"`
	// CA keys, inline and in a file, whose user certificates log in as
	// every configured user whose principals they sign (ADR 0007).
	TrustedUserCAKeys     []string `toml:"trusted_user_ca_keys,omitempty"`
	TrustedUserCAKeysFile string   `toml:"trusted_user_ca_keys_file,omitempty"`
	// Revoked keys and certificates, inline and in a file.
	RevokedKeys     []string `toml:"revoked_keys,omitempty"`
	RevokedKeysFile string   `toml:"revoked_keys_file,omitempty"`
	Ban             Ban      `toml:"ban"`
}

// HasMethod reports whether login method m is enabled.
func (a Auth) HasMethod(m string) bool { return slices.Contains(a.Methods, m) }

// TrustsCAs reports whether CAs are trusted for every configured user.
func (a Auth) TrustsCAs() bool { return len(a.TrustedUserCAKeys) > 0 || a.TrustedUserCAKeysFile != "" }

// usesCertificates reports whether any certificate setting is set.
func (a Auth) usesCertificates() bool {
	return a.TrustsCAs() || len(a.RevokedKeys) > 0 || a.RevokedKeysFile != ""
}

// Ban is the [auth.ban] table.
type Ban struct {
	AfterFailures int      `toml:"after_failures"` // 0 disables bans
	Within        Duration `toml:"within"`
	Duration      Duration `toml:"duration"`
	Exempt        []string `toml:"exempt"`
}

// MountOptions are the per-mount options; [defaults] provides the values a
// mount does not set.
type MountOptions struct {
	OnConflict         string   `toml:"on_conflict"`
	RenameTemplate     string   `toml:"rename_template"`
	MaxRenameAttempts  int      `toml:"max_rename_attempts"`
	CompoundExtensions []string `toml:"compound_extensions"`
	SetstatMode        string   `toml:"setstat_mode"`
	Umask              FileMode `toml:"umask"`
	RequireMountpoint  bool     `toml:"require_mountpoint"`
	Resume             string   `toml:"resume"`
	StatRedirect       bool     `toml:"stat_redirect"`
	Symlinks           string   `toml:"symlinks"`
	MaxFileSize        ByteSize `toml:"max_file_size"`
	MinFreeSpace       ByteSize `toml:"min_free_space"`
	AtomicUploads      bool     `toml:"atomic_uploads"`
	Fsync              bool     `toml:"fsync"`
	Versions           Versions `toml:"versions"`
}

// Versions configures on_conflict = "version".
type Versions struct {
	Dir    string   `toml:"dir"`
	Keep   int      `toml:"keep"`
	MaxAge Duration `toml:"max_age"`
}

func (o MountOptions) clone() MountOptions {
	o.CompoundExtensions = slices.Clone(o.CompoundExtensions)
	return o
}

// Defaults is the [defaults] table.
type Defaults struct {
	MountOptions

	// Flatten serves a user's only mount as "/".
	Flatten bool `toml:"flatten"`
}

// Mount is a [mounts.NAME] table.
type Mount struct {
	Path     string `toml:"path"`
	Create   bool   `toml:"create"`
	ReadOnly bool   `toml:"read_only"`
	MountOptions

	// Display, if set, is the name clients, the audit log and hooks see
	// instead of the mount's name (vfs.MountSpec.Display): atmoz mode
	// names its mounts atmoz1, atmoz2, ... and shows each under its
	// directory's name (ADR 0012). Not a configuration key.
	Display string `toml:"-"`
}

// User is a [users.NAME] table.
type User struct {
	AuthorizedKeys     []string   `toml:"authorized_keys,omitempty"`
	AuthorizedKeysFile string     `toml:"authorized_keys_file,omitempty"`
	PasswordHash       string     `toml:"password_hash,omitempty"`
	AllowFrom          []string   `toml:"allow_from,omitempty"`
	Expires            *time.Time `toml:"expires,omitempty"`
	Disabled           bool       `toml:"disabled,omitempty"`
	// Principals a certificate from a trusted CA needs one of to log in
	// as the user; unset means the user's name, empty none.
	Principals *[]string         `toml:"principals,omitempty"`
	Access     map[string]string `toml:"access"`

	// From is the file that defined the user (an include or the main file).
	From string `toml:"-"`
}

// ZeroConfigUser describes the implicit user of zero-config mode.
type ZeroConfigUser struct {
	Name               string // "" accepts any name
	AuthorizedKeysFile string
}

// Log is the [log] table.
type Log struct {
	Level  string `toml:"level"`
	Format string `toml:"format"`
}

// Audit is the [audit] table.
type Audit struct {
	Output string `toml:"output"`
	// Events lists the recorded categories; server events are always on.
	Events  []string `toml:"events"`
	OnError string   `toml:"on_error"`
}

// Metrics is the [metrics] table: the admin listener (ADR 0009).
type Metrics struct {
	// Listen is the address of the HTTP listener with /metrics, /healthz
	// and /readyz; empty means none. It changes only at restart.
	Listen string `toml:"listen"`
	// Pprof serves /debug/pprof there, in binaries built with -tags pprof.
	Pprof bool `toml:"pprof"`
}

// Hook is a [[hooks]] table: a program or a webhook run for file events
// (ADR 0010). Exactly one of Exec and Webhook is set.
type Hook struct {
	Name        string       `toml:"name"`
	On          []string     `toml:"on"`
	Mounts      []string     `toml:"mounts"`
	Glob        []string     `toml:"glob"`
	Exclude     []string     `toml:"exclude"`
	Delay       Duration     `toml:"delay"`
	Concurrency int          `toml:"concurrency"`
	Queue       int          `toml:"queue"`
	Exec        *HookExec    `toml:"exec"`
	Webhook     *HookWebhook `toml:"webhook"`
}

// HookExec runs a program, never through a shell.
type HookExec struct {
	Argv    []string `toml:"argv"`
	Timeout Duration `toml:"timeout"`
}

// HookWebhook posts the event to a URL, signed with the secret.
type HookWebhook struct {
	URL        string   `toml:"url"`
	SecretFile string   `toml:"secret_file"`
	Timeout    Duration `toml:"timeout"`
}

// Audit error modes (decision D20).
const (
	AuditFailClosed = "fail-closed"
	AuditFailOpen   = "fail-open"
)

// Default returns the built-in defaults.
func Default() *Config {
	o := vfs.DefaultMountOptions()
	return &Config{
		ConfigVersion: Version,
		Server: Server{
			Listen:            []string{":2022"},
			AnnounceHostKeys:  true,
			CryptoPolicy:      "modern",
			HandshakeTimeout:  Duration(30 * time.Second),
			IdleTimeout:       Duration(15 * time.Minute),
			KeepaliveInterval: Duration(30 * time.Second),
			ShutdownTimeout:   Duration(30 * time.Second),
			Landlock:          LandlockAuto,
		},
		Limits: Limits{
			MaxConnections:        256,
			MaxConnectionsPerIP:   16,
			MaxPreauthConnections: 64,
			MaxSessionsPerConn:    4,
			MaxOpenHandles:        64,
			MaxAuthTries:          6,
		},
		Auth: Auth{
			Methods: []string{auth.MethodPublicKey},
			Ban: Ban{
				AfterFailures: auth.DefaultBanAfterFailures,
				Within:        Duration(auth.DefaultBanWithin),
				Duration:      Duration(auth.DefaultBanDuration),
				Exempt:        []string{"127.0.0.0/8", "::1/128"},
			},
		},
		Defaults: Defaults{
			MountOptions: MountOptions{
				OnConflict:         string(o.OnConflict),
				RenameTemplate:     o.RenameTemplate,
				MaxRenameAttempts:  o.MaxRenameAttempts,
				CompoundExtensions: o.CompoundExts,
				SetstatMode:        string(o.SetstatMode),
				Umask:              FileMode(o.Umask),
				Resume:             string(o.Resume),
				StatRedirect:       o.StatRedirect,
				Symlinks:           string(o.Symlinks),
				MaxFileSize:        ByteSize(o.MaxFileSize),
				MinFreeSpace:       ByteSize(o.MinFreeSpace),
				Versions:           Versions{Dir: o.Versions.Dir, Keep: o.Versions.Keep, MaxAge: Duration(o.Versions.MaxAge)},
			},
			Flatten: true,
		},
		Mounts: map[string]*Mount{},
		Users:  map[string]*User{},
		Log:    Log{Level: "info", Format: "text"},
		Audit:  Audit{Output: "stdout", Events: slices.Clone(audit.DefaultCategories), OnError: AuditFailClosed},
	}
}

// AddMount adds a mount that inherits [defaults] and returns it.
func (c *Config) AddMount(name, path string) *Mount {
	m := &Mount{Path: path, MountOptions: c.Defaults.clone()}
	c.Mounts[name] = m
	return m
}

// fileConfig is the decoding shape of a main configuration file: mounts are
// decoded after [defaults], so that they inherit it.
type fileConfig struct {
	ConfigVersion int                       `toml:"config_version"`
	Include       []string                  `toml:"include"`
	Server        Server                    `toml:"server"`
	Limits        Limits                    `toml:"limits"`
	Auth          Auth                      `toml:"auth"`
	Defaults      Defaults                  `toml:"defaults"`
	Mounts        map[string]toml.Primitive `toml:"mounts"`
	Users         map[string]*User          `toml:"users"`
	Log           Log                       `toml:"log"`
	Audit         Audit                     `toml:"audit"`
	Reload        Reload                    `toml:"reload"`
	Metrics       Metrics                   `toml:"metrics"`
	Hooks         []*Hook                   `toml:"hooks"`
}

// includeFile is what an included file may contain.
type includeFile struct {
	Users map[string]*User `toml:"users"`
}

// Load reads the configuration file at path and the files it includes.
// Relative paths inside are resolved against the directory of path. The
// result still needs Validate.
func Load(path string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := readFile(abs)
	if err != nil {
		return nil, err
	}

	d := Default()
	raw := fileConfig{
		Server:   d.Server,
		Limits:   d.Limits,
		Auth:     d.Auth,
		Defaults: d.Defaults,
		Log:      d.Log,
		Audit:    d.Audit,
	}
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, decodeError(abs, err)
	}

	c := &Config{
		ConfigVersion: raw.ConfigVersion,
		Include:       raw.Include,
		Server:        raw.Server,
		Limits:        raw.Limits,
		Auth:          raw.Auth,
		Defaults:      raw.Defaults,
		Mounts:        make(map[string]*Mount, len(raw.Mounts)),
		Users:         raw.Users,
		Log:           raw.Log,
		Audit:         raw.Audit,
		Reload:        raw.Reload,
		Metrics:       raw.Metrics,
		Hooks:         raw.Hooks,
		File:          abs,
		Files:         []string{abs},
		defined:       map[string]bool{},
	}
	for _, k := range md.Keys() {
		c.defined[k.String()] = true
	}
	c.SetInFile = setKeys(md)
	if c.Users == nil {
		c.Users = map[string]*User{}
	}
	for name, u := range c.Users {
		if u == nil {
			c.Users[name] = &User{}
		}
		c.Users[name].From = abs
	}
	for _, name := range sortedKeys(raw.Mounts) {
		m := &Mount{MountOptions: c.Defaults.clone()}
		if err := md.PrimitiveDecode(raw.Mounts[name], m); err != nil {
			return nil, decodeError(abs, err)
		}
		c.Mounts[name] = m
	}
	if err := errors.Join(unknownKeys(abs, md), exactKeys(abs, md, reflect.TypeFor[Config]())); err != nil {
		return nil, err
	}

	dir := filepath.Dir(abs)
	c.resolvePaths(dir)
	if err := c.loadIncludes(dir); err != nil {
		return nil, err
	}
	return c, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxFileSize)
	}
	return data, nil
}

// decodeError shows TOML syntax and type errors with their position.
func decodeError(file string, err error) error {
	if pe, ok := errors.AsType[toml.ParseError](err); ok {
		return fmt.Errorf("%s: %s", file, withPosition(pe))
	}
	return fmt.Errorf("%s: %w", file, err)
}

// withPosition returns pe.ErrorWithPosition, or a plain message where that
// panics: BurntSushi/toml v1.6.0 reports line 0 for an escape that the end
// of the file cuts off on the first line (found by FuzzParseConfig). Its
// messages can hold the NUL it reads at the end of the file, so control
// characters are escaped.
func withPosition(pe toml.ParseError) (msg string) {
	defer func() {
		if recover() != nil {
			where := "at the end of the file"
			if pe.Position.Line > 0 {
				where = "at line " + strconv.Itoa(pe.Position.Line)
			}
			msg = "toml: error: " + printable(pe.Message) + " " + where
		}
	}()
	return printable(pe.ErrorWithPosition())
}

// printable shows control characters in s, except line breaks, as \xNN
// escapes.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// setKeys are the keys that a file sets, for Config.SetInFile.
func setKeys(md toml.MetaData) []string {
	var keys []string
	for _, k := range md.Keys() {
		switch {
		case k[0] == "users" || k[0] == "hooks":
			keys = append(keys, k[0])
		case md.Type(k...) != "Hash": // not a table, whose keys follow
			keys = append(keys, k.String())
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func unknownKeys(file string, md toml.MetaData) error {
	undecoded := md.Undecoded()
	errs := make([]error, 0, len(undecoded))
	for _, k := range undecoded {
		errs = append(errs, fmt.Errorf("%s: unknown key %s", file, k))
	}
	return errors.Join(errs...)
}

// exactKeys reports keys that match a field only when case is ignored:
// BurntSushi/toml accepts PATH for path, but TOML keys are case-sensitive
// and a second spelling would silently compete with the first. Keys with no
// match at all are reported by unknownKeys.
func exactKeys(file string, md toml.MetaData, root reflect.Type) error {
	var errs []error
	var reported []toml.Key
	for _, k := range md.Keys() {
		if slices.ContainsFunc(reported, func(r toml.Key) bool { return len(r) <= len(k) && slices.Equal(r, k[:len(r)]) }) {
			continue // a parent table was already reported
		}
		t := root
	walk:
		for _, part := range k {
			for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
				t = t.Elem() // a slice of tables: [[hooks]]
			}
			switch {
			case t.Kind() == reflect.Map:
				t = t.Elem() // part is a name: a mount, a user, an access entry
			case t.Kind() == reflect.Struct && t != reflect.TypeFor[time.Time]():
				f, exact, found := fieldByTag(t, part)
				if !found {
					break walk
				}
				if !exact {
					errs = append(errs, fmt.Errorf("%s: unknown key %s (keys are case-sensitive)", file, k))
					reported = append(reported, k)
					break walk
				}
				t = f.Type
			default:
				break walk
			}
		}
	}
	return errors.Join(errs...)
}

// fieldByTag finds the field whose toml tag is name, looking into embedded
// structs; exact is false when only a case-insensitive match exists.
func fieldByTag(t reflect.Type, name string) (f reflect.StructField, exact, found bool) {
	for sf := range t.Fields() {
		if sf.Anonymous && sf.Type.Kind() == reflect.Struct {
			ff, ex, ok := fieldByTag(sf.Type, name)
			if ok && ex {
				return ff, true, true
			}
			if ok && !found {
				f, found = ff, true
			}
			continue
		}
		tag, _, _ := strings.Cut(sf.Tag.Get("toml"), ",")
		switch {
		case tag == name:
			return sf, true, true
		case strings.EqualFold(tag, name) && !found:
			f, found = sf, true
		}
	}
	return f, false, found
}

// resolvePaths makes relative file paths relative to the config directory.
// Mount paths are not touched: they must be absolute (Validate).
func (c *Config) resolvePaths(dir string) {
	abs := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	for i, p := range c.Server.HostKeys {
		c.Server.HostKeys[i] = abs(p)
	}
	if c.Audit.Output != "stdout" {
		c.Audit.Output = abs(c.Audit.Output)
	}
	for _, u := range c.Users {
		u.AuthorizedKeysFile = abs(u.AuthorizedKeysFile)
	}
	c.Auth.TrustedUserCAKeysFile = abs(c.Auth.TrustedUserCAKeysFile)
	c.Auth.RevokedKeysFile = abs(c.Auth.RevokedKeysFile)
	for _, h := range c.Hooks {
		if h != nil && h.Webhook != nil {
			h.Webhook.SecretFile = abs(h.Webhook.SecretFile)
		}
	}
}

// loadIncludes merges the users of every included file. An include may only
// define users, and a user may be defined once.
func (c *Config) loadIncludes(dir string) error {
	var errs []error
	for _, pattern := range c.Include {
		files, err := globInclude(dir, pattern)
		if err != nil {
			errs = append(errs, fmt.Errorf("include %q: %w", pattern, err))
			continue
		}
		sort.Strings(files)
		for _, f := range files {
			if slices.Contains(c.Files, f) {
				continue
			}
			if err := c.loadInclude(f); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// globInclude expands an include pattern. A relative pattern is matched
// inside dir without treating dir itself as a pattern (it may contain [ or
// *), and must stay below it.
//
// Glob skips directories it cannot read; an include whose fixed leading
// directory (teams for teams/*/users.toml) exists but cannot be read is an
// error instead, or its users would be left out without a word. Names
// that start with a dot are skipped, as shells do: editor swap files and
// the temporary files of user add.
func globInclude(dir, pattern string) ([]string, error) {
	var files []string
	if filepath.IsAbs(pattern) {
		if err := readableDir(leadingDir(pattern)); err != nil {
			return nil, err
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		files = matches
	} else {
		rel := filepath.ToSlash(filepath.Clean(pattern))
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, errors.New("a relative pattern must stay inside the configuration directory; use an absolute path")
		}
		if err := readableDir(filepath.Join(dir, leadingDir(rel))); err != nil {
			return nil, err
		}
		matches, err := fs.Glob(os.DirFS(dir), rel)
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			files = append(files, filepath.Join(dir, filepath.FromSlash(m)))
		}
	}
	return slices.DeleteFunc(files, func(f string) bool { return strings.HasPrefix(filepath.Base(f), ".") }), nil
}

// leadingDir returns the directory of pattern up to its first component
// with a wildcard: teams for teams/*/users.toml and teams/*.toml.
func leadingDir(pattern string) string {
	d := filepath.Dir(pattern)
	for strings.ContainsAny(d[len(filepath.VolumeName(d)):], "*?[") {
		d = filepath.Dir(d)
	}
	return d
}

// readableDir fails if d is a directory without wildcards that exists but
// cannot be read.
func readableDir(d string) error {
	if strings.ContainsAny(d, "*?[") {
		return nil
	}
	f, err := os.Open(d)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		_, err = f.ReadDir(1)
		_ = f.Close()
		if err == nil || errors.Is(err, io.EOF) {
			return nil
		}
	}
	return err
}

func (c *Config) loadInclude(file string) error {
	data, err := readFile(file)
	if err != nil {
		return err
	}
	var inc includeFile
	md, err := toml.Decode(string(data), &inc)
	if err != nil {
		return decodeError(file, err)
	}
	if err := errors.Join(unknownKeys(file, md), exactKeys(file, md, reflect.TypeFor[includeFile]())); err != nil {
		return fmt.Errorf("%w (an included file may only define [users.NAME] tables)", err)
	}
	c.Files = append(c.Files, file)
	var errs []error
	for _, name := range sortedKeys(inc.Users) {
		u := inc.Users[name]
		if u == nil {
			u = &User{}
		}
		if prev, ok := c.Users[name]; ok {
			errs = append(errs, fmt.Errorf("%s: user %q is already defined in %s", file, name, prev.From))
			continue
		}
		u.From = file
		if u.AuthorizedKeysFile != "" && !filepath.IsAbs(u.AuthorizedKeysFile) {
			u.AuthorizedKeysFile = filepath.Join(filepath.Dir(file), u.AuthorizedKeysFile)
		}
		c.Users[name] = u
	}
	return errors.Join(errs...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Duration is a time.Duration written as a string such as "30s".
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q (examples: 30s, 15m, 1h)", b)
	}
	*d = Duration(v)
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// ByteSize is a size in bytes, written as an integer or as a string with a
// unit: "500MB", "10GiB" (B, kB, MB, GB, TB; KiB, MiB, GiB, TiB).
type ByteSize int64

var byteUnits = []struct {
	name string
	mult int64
}{
	{"TiB", 1 << 40},
	{"GiB", 1 << 30},
	{"MiB", 1 << 20},
	{"KiB", 1 << 10},
	{"TB", 1e12},
	{"GB", 1e9},
	{"MB", 1e6},
	{"kB", 1e3},
	{"KB", 1e3},
	{"B", 1},
}

// UnmarshalTOML implements toml.Unmarshaler.
func (b *ByteSize) UnmarshalTOML(v any) error {
	switch v := v.(type) {
	case int64:
		if v < 0 {
			return fmt.Errorf("size %d must not be negative", v)
		}
		*b = ByteSize(v)
		return nil
	case string:
		n, err := ParseByteSize(v)
		if err != nil {
			return err
		}
		*b = n
		return nil
	}
	return fmt.Errorf("want a size such as \"10GiB\" or a number of bytes, got %v", v)
}

// ParseByteSize parses a size with an optional unit.
func ParseByteSize(s string) (ByteSize, error) {
	t := strings.TrimSpace(s)
	mult := int64(1)
	for _, u := range byteUnits {
		if num, ok := strings.CutSuffix(t, u.name); ok {
			t, mult = strings.TrimSpace(num), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/mult {
		return 0, fmt.Errorf("invalid size %q (examples: \"0\", \"500MB\", \"10GiB\")", s)
	}
	return ByteSize(n * mult), nil
}

// MarshalText implements encoding.TextMarshaler, with the largest binary
// unit that divides the size.
func (b ByteSize) MarshalText() ([]byte, error) {
	for _, u := range byteUnits[:4] {
		if b != 0 && int64(b)%u.mult == 0 {
			return []byte(strconv.FormatInt(int64(b)/u.mult, 10) + u.name), nil
		}
	}
	return []byte(strconv.FormatInt(int64(b), 10)), nil
}

// FileMode is a permission mask written as an octal string such as "0027".
type FileMode fs.FileMode

// UnmarshalTOML accepts only strings, so that umask = 27 (decimal) cannot
// be mistaken for 0o027.
func (m *FileMode) UnmarshalTOML(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("want a quoted octal string such as \"0027\", got %v", v)
	}
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o777 {
		return fmt.Errorf("invalid mode %q: want an octal string from \"0000\" to \"0777\"", s)
	}
	*m = FileMode(n)
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (m FileMode) MarshalText() ([]byte, error) {
	return []byte(fmt.Sprintf("%04o", uint32(m))), nil
}
