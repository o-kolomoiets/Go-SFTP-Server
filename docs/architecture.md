# Architecture

gosftpd is one Go binary. `cmd/gosftpd` calls `internal/cli`, and all code
is under `internal/`: there is no public Go API (ADR 0001). The desktop app
is a separate Go module, `gui/`, that runs gosftpd as a child process
([below](#the-desktop-app)). This document describes the code as it is; why
it is so is in the [design decisions](adr/), named here by number.

## Packages

| Package | What it does | Imports of gosftpd's own |
|---|---|---|
| `cmd/gosftpd` | `main`: runs the Landlock probe when started as one, allocates the heap ballast, then `cli.Run` | `cli`, `gctune`, `sandbox` |
| `internal/cli` | The commands (cobra): `serve` and its modes, `init`, `config`, `user`, `hostkey`, `healthcheck`, `version`; start-up, reload and shutdown of `serve` | `atmoz`, `audit`, `auth`, `config`, `hooks`, `hostkey`, `obs`, `sandbox`, `sdnotify`, `server`, `version`, `vfs` |
| `internal/cli/gendocs` | Man pages and shell completions from the command tree, for `make generate` | `cli` |
| `internal/config` | The configuration file (TOML, schema 1): loading, defaults, validation, the file-system check, and building what the other packages take (users, mounts, hooks, audit options) | `audit`, `auth`, `hooks`, `server`, `vfs` |
| `internal/atmoz` | atmoz/sftp's user specs, turned into a configuration (ADR 0012) | `auth`, `config`, `vfs` |
| `internal/auth` | Users, keys, passwords, certificates, the ban table; the SSH authentication callbacks | none |
| `internal/hostkey` | Creating, loading and rotating host keys (ADR 0008) | none |
| `internal/server` | Accepting connections: limits, the PROXY protocol, the SSH handshake, channels, the `sftp` subsystem; the reloadable snapshot | `audit`, `auth`, `hooks`, `obs`, `sftpd`, `vfs` |
| `internal/sftpd` | The adapter between `pkg/sftp`'s request server and `vfs`: the gate, the handlers, error mapping, audit events and counters | `audit`, `hooks`, `obs`, `vfs` |
| `internal/vfs` | The mounts as one virtual tree per user, through an `os.Root` per mount: permissions, conflict policies, atomic uploads, versions | none |
| `internal/audit` | The audit log: one JSON line per event, fail-closed by default | none |
| `internal/obs` | Metrics and health checks on the admin listener (ADR 0009) | none |
| `internal/hooks` | Exec hooks and webhooks for file events (ADR 0010) | `obs` |
| `internal/sandbox` | Landlock on Linux (ADR 0011): the rules from the configuration, applied after start, and the check of a reloaded configuration against them | `auth`, `config`, `hostkey`, `vfs` |
| `internal/gctune` | The heap ballast: 8 MiB allocated once and never used, for fewer garbage collections, unless `GOGC` is set (ADR 0014) | none |
| `internal/sdnotify` | `sd_notify(3)` to systemd: ready, reloading and reloaded, stopping, more time to stop | none |
| `internal/version` | The version, commit and date the binary was built with | none |
| `internal/testutil` | Helpers for tests only | none |
| `internal/testutil/fault` | Lets a chosen statement panic, for `test/faults` ([development.md](development.md#panics)) | none |

`config` imports the packages whose input it builds; none of them imports
`config` back, except `atmoz` and `sandbox`, which read a whole
configuration. `TestArchitecturePackages` (`test/docs`) checks that the
table lists every package and the imports each one has; the descriptions
are not checked.

The main dependencies outside the standard library are
`golang.org/x/crypto/ssh` (the SSH protocol), `github.com/pkg/sftp` v1 (the
SFTP protocol, ADR 0003), `github.com/BurntSushi/toml`, `github.com/spf13/cobra`,
`github.com/pires/go-proxyproto` and `github.com/landlock-lsm/go-landlock`;
[DEPENDENCIES.md](DEPENDENCIES.md) lists them all with their purpose.

## Start and stop

`gosftpd serve` (`internal/cli/serve.go`) starts in this order:

1. It picks the mode (a configuration file, `--dir`, `--ephemeral` or
   atmoz), builds the configuration, validates it and checks the files it
   names.
2. It builds the authenticator and loads or creates the host keys.
3. `vfs.Open` opens every mount as an `os.Root`.
4. It opens the audit log, the metrics registry (only with an admin
   listener) and the hook dispatcher, still without hooks, and creates the
   `server.Server`.
5. It binds the SSH listeners and the admin listener.
6. The sandbox step (ADR 0011), now that everything it opens at start is
   open and nothing runs yet: it clears ambient capabilities and applies
   Landlock. Landlock is not applied while exec hooks are configured, on a
   kernel with only Landlock ABI 1, or when a rule would be on `/`; then
   `server.start` records `not_applied`, and the operational log says why.
   Then the hooks start.
7. It writes `server.start` and starts the background work: the clean-up of
   old temporary uploads, the watch on host certificates, the reload loop
   and the probe that brings a failing audit log back. Then each listener
   gets an accept loop.
8. It reports ready: `/readyz` answers 200 and systemd gets `READY=1`.

SIGTERM, SIGINT or, with `--stop-on-stdin-eof`, the end of standard input
stop it: `/readyz` answers 503, systemd gets `STOPPING=1` and the time the
stop may take, the listeners close, connections that have not logged in are
closed, and the others get `shutdown_timeout` to finish their transfers.
The hooks then get what is left of it, at least 5 seconds, and
`server.stop` is the last event. A second signal ends both waits at once;
a third one ends the process.

## A connection

`internal/server/server.go`, per connection:

1. **Accept.** The accept loop admits or refuses without I/O: every
   connection while the audit log is failing (fail-closed), then bans,
   `max_connections`, `max_connections_per_ip` and
   `max_preauth_connections`. For a trusted proxy, the ban and the per-IP
   limit apply to the client its PROXY header names, once the header is
   read. A refused connection is closed before the handshake. An admitted
   one gets a goroutine.
2. **Handshake.** Under `handshake_timeout`: the PROXY protocol header from
   a trusted proxy, then `ssh.NewServerConn` with the algorithms of
   `crypto_policy` and `auth`'s callbacks. The callbacks only look up; the
   user's name reaches the rest of the server only through the
   `ssh.Permissions` they return (`auth.UserFrom`).
3. **Login.** The login is checked once more against the configuration
   current now (a reload may have revoked it), and the connection keeps that
   configuration and its mount table for its life. It writes `auth.success`,
   announces its host keys (`hostkeys-00@openssh.com`) and starts the
   idle and keepalive watch.
4. **Channels.** Only `session` channels, at most `max_sessions_per_conn`.
   A session accepts one request, `subsystem sftp`; `shell`, `exec`,
   `pty-req`, `env` and the rest are refused.
5. **SFTP.** The session gets the user's view of the mounts
   (`vfs.Table.Session`), an `sftpd.Handler` and a `pkg/sftp` request server
   that reads through `sftpd.Gate`. When the client ends the session, the
   server sends `exit-status` and writes `session.end`.

A panic ends one session or one connection, not the server ([ADR
0016](adr/0016-contain-panics.md)); only one in a goroutine that runs nothing
but library code still ends the process, as running out of memory does, and
the packaged unit then starts it again. Go lets only the goroutine that panics
recover, so every goroutine defers `obs.Metrics.Contain`, and every method
that `pkg/sftp` calls in its own goroutines recovers by itself
(`sftpd/serve.go`). `obs/rules_test.go` checks the first, and that every
lock is released by a `defer`; `TestMethodsRecover` checks the second.

## A request

1. `sftpd.Gate` reads each packet from the channel before `pkg/sftp` does.
   It holds an OPEN or OPENDIR until every earlier request is answered, and
   a request that uses a handle until the latest OPEN, OPENDIR or CLOSE is
   answered: `pkg/sftp` v1 would race on them otherwise. The first WRITE of an
   upload passes alone like an OPEN, because it can decide which file the
   upload goes to, and a READ from an upload is made to fail, because
   `pkg/sftp` would write zeros for it
   ([ADR 0017](adr/0017-what-a-client-means.md)). Each WRITE of an upload gets
   a turn, so that they reach the file in the order in which the client sent
   them, and a server that is killed leaves no gap in it
   ([ADR 0015](adr/0015-resume-own-uploads.md)). The gate also announces and
   answers `limits@openssh.com`, which `pkg/sftp` does not know
   ([ADR 0004](adr/0004-limits-extension.md)).
2. `pkg/sftp` decodes the packet and calls `sftpd.Handler`, which refuses
   open handles beyond `max_open_handles`, and uploads and file commands
   while the audit log is failing, and passes the request to `vfs.Session`.
3. `vfs` resolves the virtual path to a mount and the user's permission on
   it: `/mount/path`, or `/path` for a user with one mount (`flatten`, on by
   default). It does the operation through the mount's `os.Root`, so that
   no path leaves the mount, symlinks included. Uploads follow the mount's
   conflict policy, and go through a temporary file with `atomic_uploads`,
   and under `on_conflict = "version"` when they replace a file.
4. `vfs` returns errors of its own; `sftpd` maps them to SFTP status codes
   with fixed messages, which never name a host path.
5. The operation writes an audit event when its category is in
   `audit.events` (listings and stats are not, by default; statvfs and
   realpath never are), counts in the metrics and hands file events to the
   hooks, which run them in workers of their own.

## Reload

SIGHUP runs the reload loop (`internal/cli/reload.go`, ADR 0005); under
`--ephemeral` and in atmoz mode it is only logged. So does a disk that did not
answer at the last reload, once it does ([A disk that does not
answer](operations.md#a-disk-that-does-not-answer)). The loop tells systemd it
is reloading, reopens the audit log, then reads and checks the
configuration again. An invalid configuration keeps the running one; parts
that cannot be used are handled one by one: host keys that cannot be loaded
keep the running keys, a mount that cannot be opened becomes unavailable,
and a broken hook is left out. Settings that change only at restart keep
their running values and are named in the `server.reload` event. The new
configuration becomes a new snapshot in `server.Server`: new connections
and every authentication attempt use it, logged-in connections keep theirs,
and with `reload.disconnect_removed_users` those whose login it would refuse
are closed.

Under Landlock, the rules applied at start are not computed again
(`sandbox.Ruleset`); the new configuration is checked against them and
changed to what can be served: a mount the rules do not cover is left out
as unavailable, a new `audit.output` keeps the running one, exec hooks are
left out, and other uncovered keys are named as needing a restart. Only the
configuration file itself, an `include` or `auth.revoked_keys_file` outside
the rules fails the reload.

## Security boundaries

- **Identity** comes only from `auth`'s callbacks, through
  `ssh.Permissions`.
- **Paths** go only through an `os.Root` per mount; names starting with
  `.gosftpd-` are reserved for gosftpd's own files.
- **The protocol** offers nothing but the `sftp` subsystem.
- **The process** refuses to run as root unless told, and on Linux
  confines itself with Landlock where it can (see step 6 above); the
  packaged systemd unit adds its own sandboxing.

The threat model and what each measure covers are in
[security.md](security.md) and [threat-model.md](security/threat-model.md).

## Files

The state directory, the names gosftpd gives files in the mounts and the
layout of the image and the packages are listed in
[compatibility.md](compatibility.md), which also says which of them may
change.

## The desktop app

`gui/` is a module of its own (`go.mod` there), so that the server does not
depend on Qt (ADR 0013). `gosftpd-gui` runs gosftpd: it changes the
configuration only through gosftpd's commands (`init`, `config show --json`,
`user add`, `user set`, …) and serves with `serve --print-details
--stop-on-stdin-eof`, reading the details line and the audit log.

| Package | What it does |
|---|---|
| `gui/cmd/gosftpd-gui` | `main` |
| `gui/internal/qtui` | The window, in Qt 6 Widgets through miqt: the only package that knows the toolkit |
| `gui/internal/app` | What the window does: sharing, users, who is connected |
| `gui/internal/supervisor` | Runs gosftpd and reads what it prints |
| `gui/internal/gosftpdtest` | Helpers for the app's tests |

## See also

- [development.md](development.md): building, testing and the CI jobs.
- [ROADMAP.md](../ROADMAP.md): §4 has the architecture as planned, §7 the
  security design.
