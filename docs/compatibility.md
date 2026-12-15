# Compatibility

gosftpd follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
This document says what a version number promises:
- which interfaces are stable;
- what a minor or patch release may change in them;
- how a name is retired;
- how long a version gets fixes.

The promises hold from v1.0.0. Until then, the rules of
[Before 1.0](#before-10) apply.

## Before 1.0

Versions 0.y.z keep the interfaces below as far as they can, but a minor
release may break one. When it does:
- the [CHANGELOG](../CHANGELOG.md) marks the entry **BREAKING:**;
- the release's Upgrading notes say what to change.

A configuration key that is renamed or removed is still accepted for at
least one minor release, with a warning that names its replacement.
Only the latest minor release gets fixes.

## What is stable

From 1.0, a minor or patch release does not remove, rename or change the
meaning of anything this section lists. A **major** release may, after a
[deprecation](#deprecation). Each subsection names the document that
describes the interface in full.

### Command line

The commands, their arguments and their flags: names, value types and
meaning. `gosftpd COMMAND --help` and the man pages that releases ship
describe each one.

| Command | Reference |
|---|---|
| `gosftpd serve` | [configuration.md](configuration.md#zero-config), [Ephemeral mode](configuration.md#ephemeral-mode) |
| `gosftpd init` | [configuration.md](configuration.md#commands) |
| `gosftpd config validate` | [configuration.md](configuration.md#commands) |
| `gosftpd config show` | [configuration.md](configuration.md#commands) |
| `gosftpd config example` | [configuration.md](configuration.md#commands) |
| `gosftpd user add` | [configuration.md](configuration.md#commands) |
| `gosftpd user set` | [configuration.md](configuration.md#commands) |
| `gosftpd user list` | [configuration.md](configuration.md#commands) |
| `gosftpd user disable` | [configuration.md](configuration.md#commands) |
| `gosftpd user enable` | [configuration.md](configuration.md#commands) |
| `gosftpd user remove` | [configuration.md](configuration.md#commands) |
| `gosftpd user hash-password` | [configuration.md](configuration.md#commands) |
| `gosftpd hostkey generate` | [configuration.md](configuration.md#host-keys) |
| `gosftpd hostkey show` | [configuration.md](configuration.md#host-keys) |
| `gosftpd hostkey rotate` | [configuration.md](configuration.md#rotation) |
| `gosftpd healthcheck` | [metrics.md](metrics.md#gosftpd-healthcheck) |
| `gosftpd version` | this document, [below](#output-for-programs) |

Also stable:
- `gosftpd` with atmoz/sftp user specs as arguments ([Atmoz mode](configuration.md#atmoz-mode)) and the spec grammar `USER:PASS[:e][:UID[:GID[:DIR[,DIR]...]]]`;
- `gosftpd completion bash|zsh|fish|powershell`;
- `gosftpd help`.

The test `TestCLISurface` keeps every command, its usage line and its
flags in [`internal/cli/testdata/cli-surface.golden`](../internal/cli/testdata/cli-surface.golden),
so that no change to the command line goes unnoticed in a review.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | A runtime error. |
| 2 | Invalid usage or configuration. systemd does not restart a service that exits with it (`RestartPreventExitStatus=2`). |

`gosftpd healthcheck` exits with 0 or 1 only, a usage error included:
Docker reserves 2.

### Output for programs

The output below is made for programs. A later version may add fields to
it, but never removes, renames or retypes one, so a reader must ignore
fields it does not know.

- `gosftpd version --json`: an object with these fields:
  - `version`;
  - `go_version` (such as `go1.27.1`);
  - `platform` (such as `linux/amd64`);
  - `commit` and `date`, present in release builds;
  - `modified`, present and `true` for a build from a changed tree.
- [`gosftpd config show --json`](configuration.md#config-show---json).
- `gosftpd user list --json` ([Commands](configuration.md#commands)).
- `gosftpd serve --print-details`: the line once it serves, and the line
  when a start fails ([Commands](configuration.md#commands)).
- `gosftpd serve --ephemeral`: the line of connection details ([Ephemeral mode](configuration.md#ephemeral-mode)).
- The TOML block that `gosftpd user add` prints without `--write`: a
  `[users.NAME]` table that the configuration of the same version accepts.
- The audit log; see [Audit log](#audit-log).

Not covered: text meant for people. That is help, the banner, messages
and warnings, and the operational log on stderr, apart from the `time`,
`level` and `msg` fields of its JSON format.

### Environment variables

gosftpd reads:

| Variable | Meaning |
|---|---|
| `GOSFTPD_CONFIG` | The configuration file ([Where the file comes from](configuration.md#where-the-file-comes-from)). |
| `GOSFTPD_LISTEN` | The listen addresses, comma-separated. |
| `GOSFTPD_LOG_LEVEL`, `GOSFTPD_LOG_FORMAT` | The operational log. |
| `SFTP_USERS` | atmoz/sftp user specs ([migrate-from-atmoz.md](migrate-from-atmoz.md)). |
| `GOSFTPD_ATMOZ_IMAGE` | Set to `1` in the container image: where atmoz mode looks for its files. |
| `NOTIFY_SOCKET` | systemd's notification socket: gosftpd reports readiness, reloads and stopping (`Type=notify-reload`). |

A hook's program gets `GOSFTPD_EVENT`, `GOSFTPD_USER`, `GOSFTPD_MOUNT`,
`GOSFTPD_PATH`, `GOSFTPD_HOST_PATH`, `GOSFTPD_CONN_ID`,
`GOSFTPD_FINAL_PATH` and `GOSFTPD_TARGET_PATH`, as
[hooks.md](hooks.md#exec) describes.

### Configuration

Configuration schema 1, `config_version = 1`, is stable:
- every key in [configuration.md](configuration.md), its type, its
  default and its meaning;
- the search order for the file and the precedence of flags, environment,
  file and defaults ([Where the file comes from](configuration.md#where-the-file-comes-from));
- the `include` patterns and the files `user add --write` writes in
  `users.d/`.

A minor release may add keys. gosftpd refuses a key it does not know, so
a configuration that uses a new key needs at least the version that added
it. An older version is never promised to accept a newer configuration.

### Audit log

Audit schema 1, the `schema` field of every line, is stable:
- the event names;
- the fields and their types, in [audit-log.md](audit-log.md).

A minor release may:
- add events;
- add fields;
- add values to a field that lists its values, such as `reason`.

A reader must ignore what it does not know. Renaming, removing or
retyping a field takes schema 2; see [Deprecation](#deprecation).

### Metrics and the admin listener

Stable:
- the metric names, types and label names in [metrics.md](metrics.md);
- the endpoints `/healthz`, `/readyz` and `/metrics`, and the status
  codes [metrics.md](metrics.md) gives for them.

A minor release may add metrics, labels and label values. `/debug/pprof/`
exists only in a binary built with the `pprof` tag and is not covered.

### Hooks

Everything in [hooks.md](hooks.md) that a hook's program or a webhook's
receiver sees:
- the events;
- the payload, which is the event's audit line;
- the environment of an `exec` hook, its working directory and what its
  exit status means;
- the HTTP method of a webhook, its headers, its signature and which
  answers are retried.

### SFTP and SSH

- **SFTP:** gosftpd speaks SFTP version 3 on the `sftp` subsystem. It
  advertises these extensions:
  - `posix-rename@openssh.com`;
  - `statvfs@openssh.com`, on Linux, macOS and FreeBSD.
- **SSH:** its identification string is `SSH-2.0-gosftpd`, without a
  version number.
- The algorithms of each `crypto_policy` may change; see
  [Security exceptions](#security-exceptions).

### Files in the mounts

- Temporary upload files are named `.gosftpd-*.part`. Clients can
  neither see nor use such names, and gosftpd removes those older than a
  day.
- Versions (`on_conflict = "version"`) go under `versions.dir`, by default
  `.versions`, as `<file's path>/<stem>.<UTC time>[-N]<ext>`. The time
  format is `20060102T150405Z`, so names sort by time.
- The default `rename_template` is `{stem} ({n}){ext}`.
- A minor release does not change the default of a key that decides what
  happens to files: `on_conflict`, `atomic_uploads`, `umask` and the
  others in [`[defaults]`](configuration.md#defaults).

### State directory

The state directory holds only host keys. Bans, stat redirects and uploads
in progress live in memory; [operations.md](operations.md#backups-and-restore)
says what a backup needs.
- The packages and the image keep it at `/var/lib/gosftpd`.
- Elsewhere it is `<user config dir>/gosftpd`.

Files:
- `ssh_host_ed25519_key` (0600) and `ssh_host_ed25519_key.pub` (0644);
- during a rotation, `KEY.next` and `KEY.old`, each with its `.pub`;
- a host certificate, `KEY-cert.pub`.

A version that changes this layout migrates it at start and says so in
the CHANGELOG.

### Container image

`ghcr.io/o-kolomoiets/gosftpd`, tagged `vX.Y.Z`, with `latest` on the
highest stable release.

| What | Value |
|---|---|
| The binary and entrypoint | `/usr/bin/gosftpd`, command `serve` |
| The user | `65532:65532` |
| The ports | `2022` (SFTP), `9090` (the admin listener, when configured) |
| The configuration | `/etc/gosftpd/config.toml` |
| The state directory | `/var/lib/gosftpd` |
| The data | `/srv/sftp` |
| atmoz mode | `/etc/sftp/users.conf`, `/home/USER/DIR`, `/home/USER/.ssh/keys/`, the host keys in `/etc/ssh/` |
| The health check | `gosftpd healthcheck` |

The base image may change in any release. See [install.md](install.md#docker)
and [migrate-from-atmoz.md](migrate-from-atmoz.md).

### Linux packages

The deb, rpm and Arch packages named `gosftpd` install these
([What goes where](install.md#what-goes-where)):
- the binary `/usr/bin/gosftpd`;
- the unit `gosftpd.service`;
- the system user and group `gosftpd`;
- the configuration `/etc/gosftpd/config.toml` and `/etc/gosftpd/users.d/`;
- the state directory `/var/lib/gosftpd`;
- the audit log directory `/var/log/gosftpd`;
- the data directory `/srv/sftp`.

Your drop-ins in `/etc/systemd/system/gosftpd.service.d/` stay yours.

### Releases

These stay as they are, so that the commands in
[Verify a release](install.md#verify-a-release) keep working:
- the names of the release files;
- `checksums.txt` and its signature bundle;
- the build provenance;
- the signing identity.

## Not covered

- The Go packages: all of them are under `internal/`.
- The desktop GUI, `gosftpd-gui`: its window and its own settings file. It
  ships with its own gosftpd, so it depends on none of the above across
  versions.
- Text meant for people (see [Output for programs](#output-for-programs)),
  performance and resource use.
- The supported platforms, and the Go version needed to build from source.
  A minor release may raise the Go version; the CHANGELOG says so.
- Behaviour that contradicts the documentation: that is a bug, and a fix
  may change it in a patch release.

## Security exceptions

A minor or patch release may break compatibility to fix a vulnerability
or to drop what is no longer safe. Its CHANGELOG entry is in the
**Security** section and marked **BREAKING:**. Such a release may:
- remove algorithms from a `crypto_policy`;
- refuse input that was accepted by mistake;
- lower a default limit.

## Deprecation

- **Configuration keys and command-line flags.** A key or flag that is
  renamed or removed still works, with a warning naming its replacement,
  for at least two minor releases and at least six months. It goes away
  only in a major release.
- **Configuration schema.** A new `config_version` comes with
  `gosftpd config migrate`. It prints the configuration in the new
  version; with `--write` it replaces the file and keeps a `.bak`.
- **Audit schema.** Renaming, removing or retyping a field takes schema 2.
  During the transition, the configuration chooses the schema.
- **Metrics.** A metric or label that is renamed is exported under both
  names for at least two minor releases.
- **State directory.** Its changes are migrated automatically at start.

The CHANGELOG lists what is deprecated in its **Deprecated** section, and
what is gone in **Removed**.

## Support

- **Before 1.0:** only the latest minor release gets fixes.
- **From 1.0:**
  - the latest minor release gets every security fix;
  - the minor before it gets critical fixes only, for three months after
    the new one is released.

  Patches ship from `main`. A `release/1.N` branch is made only when an
  older minor needs one.

A vulnerability in `x/crypto`, `pkg/sftp` or the Go standard library that
`govulncheck` finds reachable in the latest release gets a patch release
within seven days. A release with
updated dependencies and toolchain ships at least once a month. Report
vulnerabilities as [SECURITY.md](../SECURITY.md) says.

## Keeping this document true

These tests fail when the code and the documents part:

| Test | Checks |
|---|---|
| `TestCLISurface` | Every command and flag, against the golden file. |
| `TestCompatibilityDocCoversCommands` | This document names every command, and no command that does not exist. |
| `TestCompatibilityEnv` | This document names every environment variable gosftpd reads or sets, and no other. |
| `TestCompatibilityExtensions` | The SFTP extensions gosftpd advertises are the ones above. |
| `TestCompatibilityImage` | The image's user, ports and entrypoint are the ones above. |
| `TestConfigurationDocCoversEveryKey` | [configuration.md](configuration.md) describes every configuration key. |
| `TestAuditDocCoversSchema` | [audit-log.md](audit-log.md) describes every event and field of the audit schema. |
| `TestMetricsDocumented` | [metrics.md](metrics.md) describes every metric. |
| `TestPackagingAgrees` | The unit, the packaged configuration, sysusers and tmpfiles agree on paths and the user. |
