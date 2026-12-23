// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/server"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// problems collects validation errors and warnings, each with its key path.
type problems struct {
	errs  []error
	warns []string
}

func (p *problems) errorf(key, format string, args ...any) {
	p.errs = append(p.errs, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

func (p *problems) warnf(key, format string, args ...any) {
	p.warns = append(p.warns, fmt.Sprintf("%s: %s", key, fmt.Sprintf(format, args...)))
}

func (p *problems) result() ([]string, error) { return p.warns, errors.Join(p.errs...) }

// key formats a TOML key path, quoting parts that need it.
func key(parts ...string) string { return toml.Key(parts).String() }

// Limits for numeric settings.
const (
	maxHandshakeTimeout = 10 * time.Minute
	maxIdleTimeout      = 7 * 24 * time.Hour
	maxKeepalive        = time.Hour
	maxShutdownTimeout  = time.Hour
	maxConnections      = 100000
	maxPreauth          = 10000
	maxSessions         = 64
	maxHandles          = 4096
	maxAuthTries        = 20
	maxBanFailures      = 100
	maxBanWindow        = 24 * time.Hour
	maxBanDuration      = 30 * 24 * time.Hour
)

// Validate checks the configuration without touching the filesystem and
// reports every problem at once. Warnings do not prevent startup.
func (c *Config) Validate() (warnings []string, err error) {
	p := &problems{}
	switch c.ConfigVersion {
	case Version:
	case 0:
		p.errorf("config_version", "missing; add config_version = %d at the top of the file", Version)
	default:
		p.errorf("config_version", "%d is not supported by this version of gosftpd (it supports %d)", c.ConfigVersion, Version)
	}
	c.validateServer(p)
	c.validateTrustedProxies(p)
	c.validateLimits(p)
	c.validateAuth(p)
	c.Defaults.validate(p, nil, "defaults")
	c.validateMounts(p)
	c.validateUsers(p)
	c.validateLogs(p)
	c.validateMetrics(p)
	c.validateHooks(p)
	c.validateLandlock(p)
	return p.result()
}

func (c *Config) validateMetrics(p *problems) {
	m := c.Metrics
	if m.Pprof && !pprofBuilt {
		p.errorf("metrics.pprof", "this gosftpd is built without pprof (build it with -tags pprof)")
	}
	if m.Listen == "" {
		if m.Pprof {
			p.warnf("metrics.pprof", "has no effect without metrics.listen")
		}
		return
	}
	if strings.HasPrefix(m.Listen, "unix:") {
		p.errorf("metrics.listen", "%q: Unix sockets are not supported; want HOST:PORT", m.Listen)
		return
	}
	if err := validListen(m.Listen); err != nil {
		p.errorf("metrics.listen", "%v", err)
		return
	}
	if _, port, _ := net.SplitHostPort(m.Listen); port != "0" && slices.Contains(c.Server.Listen, m.Listen) {
		p.errorf("metrics.listen", "%q is also in server.listen", m.Listen)
		return
	}
	if host, _, _ := net.SplitHostPort(m.Listen); NonLoopback(host) {
		p.warnf("metrics.listen", "%q is not a loopback address: %s", m.Listen, NotLoopbackRisk)
	}
	if m.Pprof {
		p.warnf("metrics.pprof", "/debug/pprof shows process internals and lets a client slow the server down; turn it on only while profiling")
	}
}

// NotLoopbackRisk explains the warning about an admin listener that is not
// on loopback.
const NotLoopbackRisk = "the admin listener has no authentication or TLS, and /metrics shows the exact gosftpd and Go versions and the load; keep it on a private network or behind a proxy"

// NonLoopback reports whether a listen host is known not to be loopback:
// empty (every address), or an IP that is not loopback. A host name other
// than localhost is unknown until it is resolved.
func NonLoopback(host string) bool {
	if host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && !ip.IsLoopback()
}

func (c *Config) validateServer(p *problems) {
	s := c.Server
	if len(s.Listen) == 0 {
		p.errorf("server.listen", "at least one address is required, e.g. [\":2022\"]")
	}
	for _, addr := range s.Listen {
		if err := validListen(addr); err != nil {
			p.errorf("server.listen", "%v", err)
		}
	}
	if len(s.HostKeys) == 0 && c.AnyUser == nil && c.EphemeralDir == "" {
		p.errorf("server.host_keys", "at least one host key file is required (with host_key_auto_generate = true it is created on first start)")
	}
	for _, k := range s.HostKeys {
		if k == "" {
			p.errorf("server.host_keys", "empty path")
		}
	}
	if !slices.Contains(server.CryptoPolicies, s.CryptoPolicy) {
		p.errorf("server.crypto_policy", "unknown policy %q (want %s)", s.CryptoPolicy, strings.Join(server.CryptoPolicies, " or "))
	}
	if d := time.Duration(s.HandshakeTimeout); d < time.Second || d > maxHandshakeTimeout {
		p.errorf("server.handshake_timeout", "must be between 1s and %s", maxHandshakeTimeout)
	}
	if d := time.Duration(s.IdleTimeout); d != 0 && (d < time.Second || d > maxIdleTimeout) {
		p.errorf("server.idle_timeout", "must be 0 (off) or between 1s and %s", maxIdleTimeout)
	}
	if d := time.Duration(s.KeepaliveInterval); d != 0 && (d < time.Second || d > maxKeepalive) {
		p.errorf("server.keepalive_interval", "must be 0 (off) or between 1s and %s", maxKeepalive)
	}
	if d := time.Duration(s.ShutdownTimeout); d < time.Second || d > maxShutdownTimeout {
		p.errorf("server.shutdown_timeout", "must be between 1s and %s", maxShutdownTimeout)
	}
}

// minHeaderTimeout is the time the PROXY protocol specification asks a
// receiver to allow for a header, to cover a TCP retransmit.
const minHeaderTimeout = 3 * time.Second

// validateTrustedProxies checks server.trusted_proxies and warns about
// settings that work against it (ADR 0011).
func (c *Config) validateTrustedProxies(p *problems) {
	const k = "server.trusted_proxies"
	var trusted []netip.Prefix
	for _, s := range c.Server.TrustedProxies {
		pr, err := ParseTrustedProxy(s)
		if err != nil {
			p.errorf(k, "%v", err)
			continue
		}
		trusted = append(trusted, pr)
	}
	if len(trusted) == 0 {
		return
	}
	if d := time.Duration(c.Server.HandshakeTimeout); d < minHeaderTimeout {
		p.warnf("server.handshake_timeout", "%s is below %s: it also bounds the time a load balancer in server.trusted_proxies has for its PROXY protocol header, and the protocol asks for at least %s to cover a TCP retransmit",
			d, minHeaderTimeout, minHeaderTimeout)
	}
	if c.Auth.Ban.AfterFailures == 0 {
		return // no bans: nothing to be exempt from
	}
	for _, t := range trusted {
		for _, e := range c.Auth.Ban.Exempt {
			if pe, err := auth.ParsePrefix(e); err == nil && pe.IsValid() && pe.Overlaps(t) {
				p.warnf(k, "%s overlaps auth.ban.exempt (%s): connections the proxy sends as LOCAL or UNKNOWN (its health checks, clients of a Unix socket front end) are its own and are never banned",
					t, pe)
				break
			}
		}
	}
}

// ParseTrustedProxy parses an entry of server.trusted_proxies: an IP
// address or CIDR block, unmapped and masked as allow_from takes it. A
// block that holds every address is an error, as any client could then
// choose its address.
func ParseTrustedProxy(s string) (netip.Prefix, error) {
	p, err := auth.ParsePrefix(s)
	switch {
	case err != nil:
		return netip.Prefix{}, err
	case !p.IsValid():
		return netip.Prefix{}, fmt.Errorf("%q is not a valid CIDR block", s)
	case p.Bits() == 0:
		return netip.Prefix{}, fmt.Errorf("%q holds every address: list the load balancers' own addresses", s)
	}
	return p, nil
}

func validListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q: want HOST:PORT or :PORT", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%q: invalid port", addr)
	}
	return nil
}

func (c *Config) validateLimits(p *problems) {
	for _, l := range []struct {
		key      string
		val, max int
	}{
		{"limits.max_connections", c.Limits.MaxConnections, maxConnections},
		{"limits.max_connections_per_ip", c.Limits.MaxConnectionsPerIP, maxConnections},
		{"limits.max_preauth_connections", c.Limits.MaxPreauthConnections, maxPreauth},
		{"limits.max_sessions_per_conn", c.Limits.MaxSessionsPerConn, maxSessions},
		{"limits.max_open_handles", c.Limits.MaxOpenHandles, maxHandles},
		{"limits.max_auth_tries", c.Limits.MaxAuthTries, maxAuthTries},
	} {
		if l.val < 1 || l.val > l.max {
			p.errorf(l.key, "must be between 1 and %d", l.max)
		}
	}
	if l := c.Limits; l.MaxConnectionsPerIP > 0 {
		name, limit := "max_preauth_connections", l.MaxPreauthConnections
		if l.MaxConnections < limit {
			name, limit = "max_connections", l.MaxConnections
		}
		if l.MaxConnectionsPerIP >= limit {
			p.warnf("limits.max_connections_per_ip", "%d is not below %s (%d): one address can hold every slot for clients that have not logged in yet",
				l.MaxConnectionsPerIP, name, limit)
		}
	}
}

func (c *Config) validateAuth(p *problems) {
	a := c.Auth
	if len(a.Methods) == 0 {
		p.errorf("auth.methods", "at least one method is required: publickey, password")
	}
	for _, m := range a.Methods {
		if m != auth.MethodPublicKey && m != auth.MethodPassword {
			p.errorf("auth.methods", "unknown method %q (want publickey or password)", m)
		}
	}
	if c.AnyUser != nil && a.HasMethod(auth.MethodPassword) {
		p.errorf("auth.methods", "password logins need users with password_hash in a configuration file")
	}
	if c.AnyUser == nil && a.HasMethod(auth.MethodPassword) {
		classes := map[string]bool{}
		for _, u := range c.Users {
			if !c.canUsePassword(u) {
				continue
			}
			if h, err := auth.ParsePasswordHash(u.PasswordHash); err == nil {
				classes[auth.PasswordClass(h)] = true
			}
		}
		switch {
		case len(classes) == 0:
			p.warnf("auth.methods", "\"password\" is enabled but no user has a password_hash: every client may make the server check passwords for nothing")
		case len(classes) > 1:
			p.warnf("users", "password hashes of %d different kinds or costs: under parallel attempts the response time can show which users exist; re-hash them with 'gosftpd user hash-password'", len(classes))
		}
	}
	if a.usesCertificates() && !a.HasMethod(auth.MethodPublicKey) {
		p.warnf("auth", "trusted_user_ca_keys and revoked_keys are not used: auth.methods does not include \"publickey\"")
	}
	for i, line := range a.TrustedUserCAKeys {
		keys, warns := auth.ParseCAKeys([]byte(line), "entry "+strconv.Itoa(i+1))
		for _, w := range warns {
			p.errorf("auth.trusted_user_ca_keys", "%s", w)
		}
		if len(keys) == 0 && len(warns) == 0 {
			p.errorf("auth.trusted_user_ca_keys", "entry %d is empty", i+1)
		}
	}
	for i, line := range a.RevokedKeys {
		r := &auth.RevokedKeys{}
		if err := r.Add([]byte(line), "entry "+strconv.Itoa(i+1)); err != nil {
			p.errorf("auth.revoked_keys", "%v", err)
		} else if r.Len() == 0 {
			p.errorf("auth.revoked_keys", "entry %d is empty", i+1)
		}
	}
	b := a.Ban
	if b.AfterFailures < 0 || b.AfterFailures > maxBanFailures {
		p.errorf("auth.ban.after_failures", "must be between 0 (no bans) and %d", maxBanFailures)
	}
	if d := time.Duration(b.Within); d < time.Second || d > maxBanWindow {
		p.errorf("auth.ban.within", "must be between 1s and %s", maxBanWindow)
	}
	if d := time.Duration(b.Duration); d < time.Second || d > maxBanDuration {
		p.errorf("auth.ban.duration", "must be between 1s and %s", maxBanDuration)
	}
	for _, e := range b.Exempt {
		if _, err := auth.ParsePrefix(e); err != nil {
			p.errorf("auth.ban.exempt", "%v", err)
		}
	}
}

// validate checks mount options under prefix. Values equal to the inherited
// ones in base were already reported for [defaults] and are skipped.
func (o MountOptions) validate(p *problems, base *MountOptions, prefix ...string) {
	inherited := func(field string) bool {
		if base == nil {
			return false
		}
		return reflect.DeepEqual(reflect.ValueOf(o).FieldByName(field).Interface(),
			reflect.ValueOf(*base).FieldByName(field).Interface())
	}
	k := func(name string) string { return key(append(prefix, name)...) }

	if !inherited("OnConflict") {
		if _, err := vfs.ParseConflictPolicy(o.OnConflict); err != nil {
			p.errorf(k("on_conflict"), "%v", err)
		}
	}
	if !inherited("RenameTemplate") {
		if err := vfs.ValidateRenameTemplate(o.RenameTemplate); err != nil {
			p.errorf(k("rename_template"), "%v", err)
		}
	}
	if !inherited("MaxRenameAttempts") && (o.MaxRenameAttempts < 1 || o.MaxRenameAttempts > vfs.MaxRenameAttempts) {
		p.errorf(k("max_rename_attempts"), "must be between 1 and %d", vfs.MaxRenameAttempts)
	}
	if !inherited("CompoundExtensions") {
		for _, e := range o.CompoundExtensions {
			if len(e) < 2 || e[0] != '.' || strings.ContainsAny(e, `/\`+"\x00") {
				p.errorf(k("compound_extensions"), "%q must start with '.' and contain no slashes", e)
			}
		}
	}
	if !inherited("SetstatMode") {
		if _, err := vfs.ParseSetstatMode(o.SetstatMode); err != nil {
			p.errorf(k("setstat_mode"), "%v", err)
		}
	}
	if !inherited("Resume") {
		if _, err := vfs.ParseResumeMode(o.Resume); err != nil {
			p.errorf(k("resume"), "%v", err)
		}
	}
	if !inherited("Symlinks") {
		if _, err := vfs.ParseSymlinkPolicy(o.Symlinks); err != nil {
			p.errorf(k("symlinks"), "%v", err)
		}
	}
	if !inherited("Versions") {
		vo := vfs.DefaultMountOptions()
		vo.Versions = vfs.VersionsOptions{Dir: o.Versions.Dir, Keep: o.Versions.Keep, MaxAge: time.Duration(o.Versions.MaxAge)}
		if err := vo.Validate(); err != nil {
			p.errorf(k("versions"), "%v", err)
		}
	}
}

func (c *Config) validateMounts(p *problems) {
	if len(c.Mounts) == 0 && !c.Atmoz {
		p.errorf("mounts", "no mounts configured; add a [mounts.NAME] table with a path")
	}
	names := sortedKeys(c.Mounts)
	lower := map[string]string{}
	for i, name := range names {
		m := c.Mounts[name]
		k := func(parts ...string) string { return key(append([]string{"mounts", name}, parts...)...) }
		if !vfs.ValidMountName(name) {
			p.errorf(k(), "invalid mount name: start with a letter or digit, then use letters, digits, '.', '_', '-' and spaces (max 64, not a device name like NUL)")
		}
		if prev, ok := lower[strings.ToLower(name)]; ok {
			p.errorf(k(), "clashes with mount %q (names are case-insensitive)", prev)
		}
		if m.Display != "" && !vfs.ValidMountName(m.Display) {
			p.errorf(k(), "invalid visible name %q", m.Display)
		}
		lower[strings.ToLower(name)] = name
		m.validate(p, &c.Defaults.MountOptions, "mounts", name)

		if m.Path == "" {
			p.errorf(k("path"), "required")
			continue
		}
		if err := vfs.ValidateMountPath(m.Path); err != nil {
			p.errorf(k("path"), "%v", err)
			continue
		}
		for _, other := range names[:i] {
			if o := c.Mounts[other]; vfs.ValidateMountPath(o.Path) == nil && vfs.PathsOverlap(m.Path, o.Path) {
				p.errorf(k("path"), "overlaps with mount %q (one directory inside the other)", other)
			}
		}
	}
}

func (c *Config) validateUsers(p *problems) {
	if len(c.Users) == 0 && c.AnyUser == nil {
		p.warnf("users", "no users configured: nobody can log in")
	}
	for _, name := range sortedKeys(c.Users) {
		u := c.Users[name]
		where := key("users", name)
		if u.From != "" && u.From != c.File {
			where += " (" + u.From + ")"
		}
		k := func(field string) string {
			if u.From != "" && u.From != c.File {
				return key("users", name, field) + " (" + u.From + ")"
			}
			return key("users", name, field)
		}
		if !auth.ValidUserName(name) {
			p.errorf(where, "invalid user name: use lowercase letters, digits, '.', '_' and '-' (max 32, starting with a letter or digit)")
		}
		if len(u.Access) == 0 && !c.Atmoz {
			p.warnf(k("access"), "no mounts: the user can log in but sees nothing")
		}
		for _, mount := range sortedKeys(u.Access) {
			if _, ok := c.Mounts[mount]; !ok {
				p.errorf(k("access"), "unknown mount %q", mount)
			}
			if _, err := vfs.ParsePerm(u.Access[mount]); err != nil {
				p.errorf(k("access"), "%s: %v", mount, err)
			}
		}
		for i, line := range u.AuthorizedKeys {
			if strings.HasPrefix(strings.TrimSpace(line), "<") {
				p.errorf(k("authorized_keys"), "entry %d is a placeholder: replace it with a public key (the contents of ~/.ssh/id_ed25519.pub)", i+1)
				continue
			}
			keys, warns := auth.ParseAuthorizedKeys([]byte(line), "entry "+strconv.Itoa(i+1))
			for _, w := range warns {
				p.errorf(k("authorized_keys"), "%s", w)
			}
			if len(keys) == 0 && len(warns) == 0 {
				p.errorf(k("authorized_keys"), "entry %d is empty", i+1)
			}
		}
		for _, a := range u.AllowFrom {
			if _, err := auth.ParsePrefix(a); err != nil {
				p.errorf(k("allow_from"), "%v", err)
			}
		}
		if u.Expires != nil && u.Expires.Before(time.Now()) {
			p.warnf(k("expires"), "already expired (%s)", u.Expires.Format(time.RFC3339))
		}
		if u.PasswordHash != "" {
			if _, err := auth.ParsePasswordHash(u.PasswordHash); err != nil {
				p.errorf(k("password_hash"), "%v", err)
			} else if !c.Auth.HasMethod(auth.MethodPassword) {
				p.warnf(k("password_hash"), "ignored: auth.methods does not include \"password\"")
			}
		}
		if u.Principals != nil {
			if slices.Contains(*u.Principals, "") {
				p.errorf(k("principals"), "empty principal")
			}
			for _, pr := range *u.Principals {
				if strings.ContainsAny(pr, ", \t") {
					p.warnf(k("principals"), "%q contains a comma or a space, which ssh-keygen -n cannot sign", pr)
				}
			}
			if !c.Auth.TrustsCAs() {
				p.warnf(k("principals"), "not used: no auth.trusted_user_ca_keys")
			}
		}
		hasKeys := len(u.AuthorizedKeys) > 0 || u.AuthorizedKeysFile != ""
		if hasKeys && !c.Auth.HasMethod(auth.MethodPublicKey) {
			p.warnf(where, "keys not used: auth.methods does not include \"publickey\"")
		}
		if !c.usesKeys(u) && !c.canUsePassword(u) && !c.Atmoz {
			p.warnf(where, "no usable authorized_keys, password_hash or principals for trusted CAs: the user cannot log in")
		}
	}
}

func (c *Config) validateLogs(p *problems) {
	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		p.errorf("log.level", "unknown level %q (want debug, info, warn or error)", c.Log.Level)
	}
	switch c.Log.Format {
	case "text", "json":
	default:
		p.errorf("log.format", "unknown format %q (want text or json)", c.Log.Format)
	}
	if c.Audit.Output == "" {
		p.errorf("audit.output", `required: "stdout" or a file path`)
	}
	for _, e := range c.Audit.Events {
		if _, err := audit.ParseCategory(e); err != nil {
			p.errorf("audit.events", "%v", err)
		}
	}
	switch c.Audit.OnError {
	case AuditFailClosed, AuditFailOpen:
	default:
		p.errorf("audit.on_error", "unknown mode %q (want %s or %s)", c.Audit.OnError, AuditFailClosed, AuditFailOpen)
	}
}
