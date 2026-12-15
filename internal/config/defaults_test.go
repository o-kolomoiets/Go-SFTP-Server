// SPDX-License-Identifier: Apache-2.0

package config

import (
	"slices"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/auth"
	"github.com/o-kolomoiets/go-sftp-server/internal/server"
)

// TestSecurityDefaults pins the defaults of ROADMAP §7.5 and the other
// security-relevant ones: changing one is a decision, to be made here and
// in docs/configuration.md together, not a side effect.
func TestSecurityDefaults(t *testing.T) {
	t.Parallel()

	c := Default()
	for _, d := range []struct {
		name      string
		got, want any
	}{
		{"server.crypto_policy", c.Server.CryptoPolicy, "modern"},
		{"server.handshake_timeout", time.Duration(c.Server.HandshakeTimeout), 30 * time.Second},
		{"server.idle_timeout", time.Duration(c.Server.IdleTimeout), 15 * time.Minute},
		{"server.keepalive_interval", time.Duration(c.Server.KeepaliveInterval), 30 * time.Second},
		{"server.landlock", c.Server.Landlock, LandlockAuto},
		{"limits.max_connections", c.Limits.MaxConnections, 256},
		{"limits.max_connections_per_ip", c.Limits.MaxConnectionsPerIP, 16},
		{"limits.max_preauth_connections", c.Limits.MaxPreauthConnections, 64},
		{"limits.max_sessions_per_conn", c.Limits.MaxSessionsPerConn, 4},
		{"limits.max_open_handles", c.Limits.MaxOpenHandles, 64},
		{"limits.max_auth_tries", c.Limits.MaxAuthTries, 6},
		{"auth.methods", c.Auth.Methods, []string{auth.MethodPublicKey}},
		{"auth.ban.after_failures", c.Auth.Ban.AfterFailures, 10},
		{"auth.ban.within", time.Duration(c.Auth.Ban.Within), 10 * time.Minute},
		{"auth.ban.duration", time.Duration(c.Auth.Ban.Duration), 30 * time.Minute},
		{"defaults.max_rename_attempts", c.Defaults.MaxRenameAttempts, 100},
		{"defaults.max_file_size", int64(c.Defaults.MaxFileSize), int64(0)},
		{"defaults.min_free_space", int64(c.Defaults.MinFreeSpace), int64(1 << 30)},
		{"defaults.symlinks", c.Defaults.Symlinks, "inside-only"},
		{"audit.on_error", c.Audit.OnError, AuditFailClosed},
		{"audit.events", c.Audit.Events, audit.DefaultCategories},
	} {
		if !equal(d.got, d.want) {
			t.Errorf("default %s = %v, want %v", d.name, d.got, d.want)
		}
	}
}

// The defaults a server.Server applies to a zero server.Config are those
// of the configuration file.
func TestServerDefaultsMatch(t *testing.T) {
	t.Parallel()

	c := Default()
	for _, d := range []struct {
		name      string
		got, want any
	}{
		{"handshake_timeout", server.DefaultHandshakeTimeout, time.Duration(c.Server.HandshakeTimeout)},
		{"idle_timeout", server.DefaultIdleTimeout, time.Duration(c.Server.IdleTimeout)},
		{"keepalive_interval", server.DefaultKeepaliveInterval, time.Duration(c.Server.KeepaliveInterval)},
		{"max_connections", server.DefaultMaxConnections, c.Limits.MaxConnections},
		{"max_connections_per_ip", server.DefaultMaxPerSource, c.Limits.MaxConnectionsPerIP},
		{"max_preauth_connections", server.DefaultMaxPreauth, c.Limits.MaxPreauthConnections},
		{"max_sessions_per_conn", server.DefaultMaxSessions, c.Limits.MaxSessionsPerConn},
		{"max_auth_tries", server.DefaultMaxAuthTries, c.Limits.MaxAuthTries},
	} {
		if d.got != d.want {
			t.Errorf("server default %s = %v, configuration default %v", d.name, d.got, d.want)
		}
	}
}

func equal(a, b any) bool {
	if as, ok := a.([]string); ok {
		bs, ok := b.([]string)
		return ok && slices.Equal(as, bs)
	}
	return a == b
}
