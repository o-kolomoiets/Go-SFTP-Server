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
[deprecation](#deprecation). Where another document describes an
interface in full, its subsection links to it.

A minor release may add to these interfaces. A patch release only fixes,
apart from the [security exceptions](#security-exceptions).

### Command line

Stable:
- the commands and their arguments;
- their flags: names, value types, defaults and meaning.

`gosftpd COMMAND --help` and the man pages that releases ship describe
each one.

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
| `gosftpd version` | [Output for programs](#output-for-programs) |
| `gosftpd help` | `--help` of each command |

Also stable:
- `gosftpd` with atmoz/sftp user specs as arguments ([Atmoz mode](configuration.md#atmoz-mode)), and the spec grammar `USER:PASS[:e][:UID[:GID[:DIR[,DIR]...]]]`;
- `gosftpd completion bash|zsh|fish|powershell`.

The test `TestCLISurface` keeps every command, its usage line and its
flags, with their types and defaults, in
[`internal/cli/testdata/cli-surface.golden`](../internal/cli/testdata/cli-surface.golden).
A change to the command line therefore shows in review.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | A runtime error. |
| 2 | Invalid usage or configuration, or a file system error, such as a mount that cannot be opened. |

`gosftpd healthcheck` exits with 0 or 1 only, a usage error included:
Docker reserves 2.

A crash also exits with 2, since the Go runtime exits that way, unless the
environment has `GOTRACEBACK=crash`: then it ends with SIGABRT. The packaged
unit sets that, so that systemd restarts gosftpd after a crash but not after
a wrong configuration.

### Signals

| Signal | Effect |
|---|---|
| SIGHUP | Reloads the configuration and reopens the audit log file ([Reload](operations.md#reload)). The atmoz and ephemeral modes ignore it. |
| SIGTERM, SIGINT | Stop: new connections are refused, those that have not logged in are closed, and the others may finish within `server.shutdown_timeout` ([Stop, restart and interrupted uploads](operations.md#stop-restart-and-interrupted-uploads)). A second one closes the open connections at once, ends the hooks and still writes `server.stop`; a third ends the process as it is. |

### Output for programs

The output below is made for programs. A later version may add fields to
it, but never removes, renames or retypes one, so a reader must ignore
fields it does not know.

- `gosftpd version --json`: an object with these fields:
  - `version`;
  - `go_version` (such as `go1.27.1`);
  - `platform` (such as `linux/amd64`);
  - `commit` and `date`, present when the build records them, as
    release builds do;
  - `modified`, present and `true` for a build from a changed tree.
- [`gosftpd config show --json`](configuration.md#config-show---json).
- `gosftpd user list --json` ([Commands](configuration.md#commands)).
- `gosftpd serve --print-details`: the line once it serves, and the line
  when a start fails ([Commands](configuration.md#commands)).
- `gosftpd serve --ephemeral`: the line of connection details ([Ephemeral mode](configuration.md#ephemeral-mode)).
- The TOML block that `gosftpd user add` prints without `--write`: a
  `[users.NAME]` table that the configuration of the same version accepts.
- `gosftpd user hash-password`: one line, the hash in PHC format.
- `gosftpd hostkey generate`: one line, the fingerprint and the file.
- `gosftpd config example`: a configuration whose key placeholder starts
  with `<paste your public key`, as the [Quickstart](quickstart.md)'s
  `sed` expects.
- The audit log; see [Audit log](#audit-log).

Not covered: text meant for people. That is help, the banner, messages
and warnings, and the operational log on stderr, apart from the `time`,
`level` and `msg` fields of its JSON format.

### Environment variables

gosftpd's own variables:

| Variable | Meaning |
|---|---|
| `GOSFTPD_CONFIG` | The configuration file ([Where the file comes from](configuration.md#where-the-file-comes-from)). |
| `GOSFTPD_LISTEN` | The listen addresses, comma-separated. |
| `GOSFTPD_LOG_LEVEL`, `GOSFTPD_LOG_FORMAT` | The operational log. |
| `SFTP_USERS` | atmoz/sftp user specs ([migrate-from-atmoz.md](migrate-from-atmoz.md)). |
| `NOTIFY_SOCKET` | systemd's notification socket: gosftpd reports readiness, reloads and stopping (`Type=notify-reload`). |

A hook's program gets these variables and no others, as
[hooks.md](hooks.md#exec) describes:
- `PATH`, gosftpd's own without empty or relative entries;
- `GOSFTPD_EVENT`, `GOSFTPD_USER`, `GOSFTPD_MOUNT`, `GOSFTPD_PATH`,
  `GOSFTPD_HOST_PATH` and `GOSFTPD_CONN_ID`;
- for uploads and renames, `GOSFTPD_FINAL_PATH`;
- for renames, `GOSFTPD_TARGET_PATH`;
- for renames and removals, `GOSFTPD_ACTUAL_PATH`.

gosftpd also reads, as their usual meaning says:
- `HOME`, and `XDG_CONFIG_HOME` on Linux and FreeBSD: the user config
  directory, for the configuration and the state directory;
- `USER`: the default user of `gosftpd init`;
- `TMPDIR`: where `serve --ephemeral` makes its directory;
- `GOGC`: when set and not empty, gosftpd allocates no heap ballast and
  leaves the garbage collector to it
  ([operations.md](operations.md#memory-and-the-garbage-collector));
- `GOMEMLIMIT` and `GOTRACEBACK`, which Go itself reads;
- `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`, `SSL_CERT_FILE` and
  `SSL_CERT_DIR`: webhooks ([hooks.md](hooks.md#webhook));
- on Windows, `AppData`, `PATHEXT` and `SystemRoot`.

Not covered:
- `GOSFTPD_ATMOZ_IMAGE`, which the container image sets to mark itself. It
  may change with the image.
- `GOCOVERDIR` and `SOURCE_DATE_EPOCH`, which only builds and tests use.

### Configuration

Configuration schema 1, `config_version = 1`, is stable:
- every key in [configuration.md](configuration.md), its type, its
  default and its meaning;
- the search order for the file, and the precedence of flags,
  environment, file and defaults ([Where the file comes from](configuration.md#where-the-file-comes-from));
- the `include` patterns and the files `user add --write` writes in
  `users.d/`.

Every 1.x version accepts `config_version = 1`.

A minor release may add keys. gosftpd refuses a key it does not know, so
a configuration that uses a new key needs at least the version that added
it. An older version is never promised to accept a newer configuration.

A minor release does not change the default of a key that decides what
happens to files: `on_conflict`, `atomic_uploads`, `umask` and the others
in [`[defaults]`](configuration.md#defaults).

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
- the metric names, types and labels in [metrics.md](metrics.md);
- the endpoints `/healthz`, `/readyz` and `/metrics`, their status codes,
  and the words `/readyz` answers with ([metrics.md](metrics.md)).

A minor release may:
- add metrics;
- add label values;
- add a label, but only to a metric it adds, since a new label on an
  existing metric breaks queries that match on its labels.

Not covered:
- the buckets of histograms;
- `/debug/pprof/`, which exists only in a binary built with the `pprof`
  tag.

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
  - `limits@openssh.com`, whose answer may change between versions: a
    WRITE of up to 261 120 bytes of data, a READ answered with up to
    32 KiB, and the session's limit of open handles;
  - `posix-rename@openssh.com`;
  - `statvfs@openssh.com`, on Linux, macOS and FreeBSD.
- **SSH:** its identification string is `SSH-2.0-gosftpd`, without a
  version number.
- The algorithms of each `crypto_policy` may change; see
  [Security exceptions](#security-exceptions).

### Files in the mounts

- **Reserved names.** A name that starts with `.gosftpd-`, in any case, is
  reserved: clients can neither see nor use one.
- **Temporary uploads.** These are `.gosftpd-*.part` files next to their
  target. gosftpd removes those not changed for a day, in writable mounts,
  at start and then every six hours.
- **Unfinished uploads.** A file whose upload is still running or did not end
  well has the extended attribute `user.gosftpd.unfinished`, where the
  filesystem has such attributes ([Resuming
  uploads](configuration.md#resuming-uploads)). Its value is one word without
  spaces about the file's state, a space, and the name of the user whose
  upload the file is, or nothing if it is nobody's; the first word may change.
- **Versions** (`on_conflict = "version"`). They go under `versions.dir`,
  by default `.versions`, as `<file's path>/<stem>.<UTC time>[-N]<ext>`.
  The time has the format `20060102T150405Z`. `-N` tells apart versions
  made in the same second, and a long stem is shortened.
- **Rename template.** The default `rename_template` is `{stem} ({n}){ext}`.

### State directory

The state directory holds the host keys that gosftpd generates and finds
by default:
- **Packages and the image.** The packaged configuration and the image's
  atmoz mode use `/var/lib/gosftpd`.
- **Elsewhere.** It is `<user config dir>/gosftpd`, unless `--state-dir`
  names another. That directory is also the last place gosftpd looks for
  a configuration file.

Files:
- `ssh_host_ed25519_key` (0600) and `ssh_host_ed25519_key.pub` (0644), and
  `ssh_host_ecdsa_key` or `ssh_host_rsa_key` from `hostkey generate --type`;
- during a rotation, `KEY.next` and `KEY.old`, each with its `.pub`;
- host certificates, `KEY-cert.pub`, `KEY.next-cert.pub` and
  `KEY.old-cert.pub`;
- `.KEY*.tmp-*`, which an interrupted write can leave behind.

Bans, stat redirects, the record of what each user uploaded in the last hour,
and where an upload went whose name was taken live in memory.
[operations.md](operations.md#backups-and-restore) says what a backup
needs. A version that adds a file to this directory or changes its layout
migrates it at start and says so in the CHANGELOG.

### Container image

`ghcr.io/o-kolomoiets/gosftpd`, tagged `vX.Y.Z`. The tag `latest` names
the highest stable version.

| What | Value |
|---|---|
| The binary and entrypoint | `/usr/bin/gosftpd`, command `serve` |
| The user | `65532:65532` |
| The ports | `2022` for SFTP; `9090` for the admin listener, which is off until `metrics.listen` is set |
| The configuration | `/etc/gosftpd/config.toml` |
| The state directory | `/var/lib/gosftpd` |
| The data | `/srv/sftp` |
| atmoz mode | `/etc/sftp/users.conf`, `/home/USER/DIR`, `/home/USER/.ssh/keys/`, the host keys in `/etc/ssh/` |
| The health check | `gosftpd healthcheck` |

The base image may change in any release. See [install.md](install.md#docker)
and [migrate-from-atmoz.md](migrate-from-atmoz.md).

### Linux packages

The deb, rpm and Arch packages named `gosftpd` provide these
([What goes where](install.md#what-goes-where)):
- the binary `/usr/bin/gosftpd`;
- the unit `gosftpd.service`, and the sysusers and tmpfiles files
  `gosftpd.conf` under `/usr/lib`;
- the system user and group `gosftpd`;
- the configuration `/etc/gosftpd/config.toml` and `/etc/gosftpd/users.d/`;
- in the deb, `/etc/needrestart/conf.d/gosftpd.conf`;
- the state directory `/var/lib/gosftpd`, which systemd creates at the
  first start;
- the audit log directory `/var/log/gosftpd`;
- the data directory `/srv/sftp`.

Files of the same name in `/etc` keep overriding them. The drop-ins you
add in `/etc/systemd/system/gosftpd.service.d/` stay yours. The package
manages only `legacy-notify.conf` there, for
[systemd before 253](install.md#systemd-before-253).

The unit's sandboxing options may change in any release.

### Releases

These stay as they are, so that the commands in
[Verify a release](install.md#verify-a-release) keep working:
- the archives `gosftpd_VERSION_OS_ARCH.tar.gz`;
- `checksums.txt`, which lists every archive, package and SBOM and the
  desktop app's files, but not the other files of this list, and its
  signature bundle `checksums.txt.sigstore.json`;
- `digests.txt`, which names the image's digest, and its signature bundle
  `digests.txt.sigstore.json`;
- the build provenance, `gosftpd_VERSION.intoto.jsonl`;
- the signing identity.

The names of the packages follow their formats' conventions and are
listed in `checksums.txt`.

## Not covered

- **The Go packages.** All of them are under `internal/`.
- **The desktop app,** `gosftpd-gui`: its window, its own settings file, and
  where it keeps the configuration and the activity log of what it shares.
- **Text meant for people** (see [Output for programs](#output-for-programs)),
  performance and resource use.
- **Platforms and the Go version.** A release may change the supported
  platforms or raise the Go version needed to build from source. The
  CHANGELOG says so.
- **Bugs.** Behaviour that contradicts the documentation is a bug, and a
  fix may change it in a patch release.

## Security exceptions

To fix a vulnerability, or to drop what is no longer safe, a minor or
patch release may break compatibility. It may also add what the fix
needs, such as a value of an audit field or a metric's label. Its
CHANGELOG entry is in the **Security** section, and a change that breaks
compatibility is marked **BREAKING:**.

Such a release may:
- remove algorithms from a `crypto_policy`, or add some;
- refuse input that was accepted by mistake;
- lower a default limit.

## Deprecation

- **Names.** A command, flag, configuration key, environment variable,
  JSON field, endpoint or path that this document lists keeps working
  after it is renamed or removed:
  - with a warning that names its replacement, where gosftpd can give one;
  - for at least two minor releases and at least six months.

  It goes away only in a major release.
- **Configuration schema.** A new `config_version` comes with
  `gosftpd config migrate`. It prints the configuration in the new
  version; with `--write` it replaces the file and keeps a `.bak`.
- **Audit schema.** Renaming, removing or retyping a field takes schema 2.
  During the transition, the configuration chooses the schema.
- **Metrics.** A metric or label that is renamed is exported under both
  names for at least two minor releases.
- **State directory.** Its changes are migrated automatically at start.

The CHANGELOG lists what is deprecated in its **Deprecated** section, and
what is gone in **Removed**. A major release also changes the Go module
path, so `go install` of version 2 needs `/v2`.

## Support

- **Before 1.0:** only the latest minor release gets fixes.
- **From 1.0:**
  - the latest minor release gets every security fix;
  - the minor before it gets critical fixes only, for three months after
    the new one is released.

Patches ship from `main` while it holds only fixes since the last
release. Otherwise a patch, like one for an older minor, comes from a
`release/1.N` branch. The release tooling can tag only from `main` so
far. Tagging from a branch is planned in the ROADMAP's backlog, item 14,
before the first such patch.

A patch release with the fix ships within seven days when `govulncheck`
finds a reachable vulnerability in the latest release, in `x/crypto`,
`pkg/sftp` or the Go standard library. A release with updated
dependencies and toolchain ships at least once a month. Report
vulnerabilities as [SECURITY.md](../SECURITY.md) says.

## Keeping this document true

These tests fail when the code and the documents part:

| Test | Checks |
|---|---|
| `TestCLISurface` | Every command and flag, with its type and default, against the golden file. |
| `TestCompatibilityDocCoversCommands` | This document names every command, and its table names no command that does not exist. |
| `TestCompatibilityVersionJSON` | This document names every field of `version --json`. |
| `TestCompatibilityEnv` | This document names every environment variable that the code reads by name or sets for a hook, and every one it names as gosftpd's own is in the code. |
| `TestCompatibilityExtensions` | The SFTP extensions gosftpd advertises are the ones above. |
| `TestCompatibilityImage` | The image table: user, ports, entrypoint, command, health check and directories. |
| `TestConfigurationDocCoversEveryKey` | [configuration.md](configuration.md) describes every configuration key. |
| `TestAuditDocCoversSchema` | [audit-log.md](audit-log.md) describes every event and field of the audit schema. |
| `TestMetricsDocumented` | [metrics.md](metrics.md) describes every metric. |
| `TestPackagingAgrees` | The unit, the packaged configuration, sysusers and tmpfiles agree on paths and the user. |
