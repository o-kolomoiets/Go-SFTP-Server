# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Incompatible changes are prefixed with **BREAKING:**.

## [Unreleased]

A desktop app, `gosftpd-gui`, that shares folders from your own computer
without a terminal ([docs/gui.md](docs/gui.md)). Uploads with OpenSSH's
`sftp` about twice as fast, and a third less CPU time for many small files
([docs/benchmarks.md](docs/benchmarks.md)). A server that goes on for
everybody else when one session hits a bug or one disk does not answer. And
fixes for what a check of the code against the security checklist found
([docs/security/self-assessment.md](docs/security/self-assessment.md)):
uploads already open can no longer fill the disk, connections that never log
in can no longer keep others out for good, and people can continue only
their own unfinished uploads. Trying WinSCP, FileZilla, PuTTY and lftp
showed that uploads which these programs continued after a broken connection
could end damaged, without an error: they arrive whole now. An existing
v0.5.0 configuration needs no change, but read Upgrading below if you have
an old RSA host key, a monitor that keeps connections open, users who add to
finished files, a systemd unit of your own, or a script that runs
`gosftpd init --force`.

### Added

- `gosftpd-gui`, a desktop app for Linux and macOS. It runs the gosftpd it
  comes with while its window is open, and changes the configuration only
  through gosftpd's commands ([ADR 0013](docs/adr/0013-desktop-gui.md)). In
  its window you:
  - choose the folders to share, each one open to uploads or read only, the
    port, and what happens to an upload with the name of an existing file;
  - add people with a password, typed or generated and shown once, or with
    their public key, and say what each may do in each folder: read, upload,
    read and write, or full;
  - start sharing and copy the connection details to send to each of them,
    line by line or as one message: host, this computer's addresses, port,
    user, the host key's fingerprint, the `known_hosts` line and the `sftp`
    command;
  - see under Activity who is connected and the latest 2,000 uploads,
    downloads and changes once they are done, also refused and failed ones,
    and failed sign-ins, with the time, the person, the size, the folder and
    the file, a filter, and gosftpd's warnings;
  - change a password, or disable or remove someone, which ends their
    connections at once.

  Every change is saved at once, and while sharing applies to whoever
  connects from then on. The window names what waits: a connected person
  keeps the access they had until they disconnect, and what needs a restart
  of gosftpd (under Landlock, a new folder) gets one by itself once nobody is
  connected, or at once with **Restart now**. The app asks before a change
  that cuts someone off or moves their paths, and before it drops settings
  added to `config.toml` by hand; it never writes over a change made in the
  files meanwhile. A shared folder that is moved, or whose disk is gone, is
  marked, and no longer shared, while the others stay so; **Find…** shares it
  from its new place, with the same people. A folder that cannot be shared,
  such as one that you have no permission to open, is refused when you choose
  it, with the reason; one inside a shared folder, or around it, can take its
  place. Closing the window stops sharing, after asking when someone is
  connected, as **Stop sharing** does. `gosftpd-gui --start-sharing` starts
  sharing at launch. The app refuses to run as root.
- The app's packages, for amd64: a deb for Debian 12 and Ubuntu 24.04 and
  later, an rpm for Fedora 44 and later, an rpm for EL 9 with EPEL, and an
  Arch package, which use the system's Qt 6; and for macOS 14.4 or later on
  Apple silicon a `.dmg` with its own Qt. The macOS app is not notarized, so
  macOS asks once before its first start (System Settings, Privacy &
  Security, Open Anyway). The release lists them with an SBOM of each in the
  signed `checksums.txt`, next to the source of the Qt that the `.dmg`
  carries, after checking that the gosftpd in each is the release's own,
  byte for byte. `make gui-packages` and, on a Mac, `make gui-macos` build
  them; two builds of a commit give the same Linux packages, and
  [docs/install.md](docs/install.md) says how to build a release's again.
- For the app, and for other programs that run gosftpd or change its
  configuration:
  - `gosftpd serve --print-details` prints the connection details as one
    JSON line on stdout once it serves, instead of the banner: `host`,
    `port`, `host_key_fingerprint`, `known_hosts`, `pid` and `version` as
    with `--ephemeral`, plus `listen`, `host_keys` and `addresses`. For a
    server listening on all interfaces, `host` is the machine's name, and
    `known_hosts` names it and every address. A start that fails prints
    `{"error", "kind", "address"}` instead, where `kind` is `listen` (such
    as a port in use), `config`, `sandbox` or `other`. The audit log must
    then go to a file.
  - `gosftpd serve --stop-on-stdin-eof` stops as SIGTERM does when its
    stdin, a pipe or a socket, reaches end of file. When the program that
    started gosftpd exits, even when killed, gosftpd drains and writes
    `server.stop` instead of serving on unseen.
  - `gosftpd init` takes `--state-dir`, `--listen` (repeatable),
    `--on-conflict`, `--audit-output` (it creates the file's directory, mode
    0700), `--read-only MOUNT`, `--password-logins`, `--no-user` (add no
    user), `--no-create` (a folder that is missing or cannot be opened is an
    error, and none is created), `--allow-missing` (with it, only a warning
    when the file is written) and `--disconnect-removed-users` (a reload
    closes the connections of users it removes or disables).
  - `gosftpd user set NAME --access MOUNT=PERMISSIONS… | --no-access`
    replaces a user's access in its included file, keeping comments, after
    checking the configuration. `user add` and `user set` take
    `--password-stdin` (the first line of standard input, hashed as
    `hash-password` does), so neither the password nor its hash is an
    argument.
  - `gosftpd user list --json` and `gosftpd config show --json` print the
    users, and the part of the configuration the app reads, as JSON;
    `set_in_file` names every key that the file sets. No password hash, key
    or webhook URL is printed.
- [docs/gui.md](docs/gui.md), the app's guide: installing it, sharing a
  folder, what the other person does, letting in people from another
  network, people and folders, the activity, and what to do when people
  cannot connect.
- [docs/compatibility.md](docs/compatibility.md) says what the version
  number promises from 1.0: which interfaces are stable (the command line,
  exit codes, JSON output, environment variables, configuration schema 1,
  audit schema 1, metrics, hooks, the SFTP extensions, file names in the
  mounts, the state directory, the container image and the packages), how a
  name is deprecated, and which versions get fixes.
- [docs/security/self-assessment.md](docs/security/self-assessment.md)
  checks every item of the security checklist against the code: where it is
  enforced, which test notices if it stops, and what is still open.
- [docs/benchmarks.md](docs/benchmarks.md) compares gosftpd with OpenSSH's
  `internal-sftp` (large files, many small files, a large listing, 32
  clients at once) and says where gosftpd spends its time; `make bench` runs
  the comparison (`test/bench`).
- [docs/interop.md](docs/interop.md) says how WinSCP, FileZilla, PuTTY,
  Cyberduck and sshfs behave with gosftpd and which of their settings matter,
  as tried by hand, with checklists to repeat it. CI tries PuTTY's `psftp`,
  too.
- `actual_path` in the audit events `fs.rename`, `fs.remove` and
  `fs.setstat`, and `GOSFTPD_ACTUAL_PATH` for hooks: the file that the
  request meant, when that is not the one with the name in `path`
  ([ADR 0017](docs/adr/0017-what-a-client-means.md)).
- [docs/architecture.md](docs/architecture.md) explains how the code is
  organized and how a connection and a request pass through it,
  [docs/development.md](docs/development.md) how to build and test it and
  what CI runs, and [docs/docs-checklist.md](docs/docs-checklist.md) when
  and how the whole documentation is brought up to date.

### Changed

- OpenSSH's `sftp` uploads to gosftpd in requests of 255 KiB instead of 32
  KiB without `-B`: gosftpd answers `limits@openssh.com`
  ([ADR 0004](docs/adr/0004-limits-extension.md)), as OpenSSH's own server
  does, with WRITEs of up to 261 120 bytes, READs of 32 KiB and the
  session's `max_open_handles`. With this and the next change, a 1 GiB upload
  with `aes128-gcm@openssh.com` went from 289 to 617 MiB/s in the benchmarks;
  32 uploads at once took about 2 MiB more memory each. OpenSSH's `sftp`
  without `-R` also keeps at most `max_open_handles` requests in flight, so a
  value under 64 slows its transfers.
- gosftpd allocates 8 MiB at start that it never uses, a heap ballast, so
  that Go's garbage collector lets 8 MiB more garbage pile up between
  collections ([ADR 0014](docs/adr/0014-gc-ballast.md)): in the benchmarks a
  1 GiB transfer took 10–44% less CPU time, most of them about a fifth. The
  ballast takes no physical memory on Linux and macOS (on Windows it is
  committed memory) but counts in `go_memstats_heap_alloc_bytes` and
  `go_memstats_sys_bytes`; a transfer took 4–11 MiB more memory. With `GOGC`
  set in the environment there is no ballast
  ([operations.md](docs/operations.md#memory-and-the-garbage-collector)).
- Faster with many small files, lighter with large directories. Once a user
  had 4096 recorded uploads of their own, every new file scanned the whole
  record for the oldest entry: 12% of the CPU time of uploading 10 000 files
  of 4 KiB. That record and the one of stat redirects now find it at once;
  with the ballast above, the upload takes 35% less CPU time. A directory
  listing no longer keeps the entries it has sent until the client closes
  it: listing 100 000 entries took 58 MiB, now 29 MiB with the ballast.
- After an upload or a move that `on_conflict` sent to another name, a rename
  of the name that the client had asked for moves the client's own file, as
  long as the client cannot know that there are two
  ([ADR 0017](docs/adr/0017-what-a-client-means.md)). It moved the older file
  before, see Fixed.
- A client that opens an existing file for writing without truncating it, and
  closes it without writing, changes nothing. It made an empty copy before,
  such as `a (1).txt`, with an `fs.upload` event and its hooks.
- **BREAKING:** `gosftpd init --force` checks the new file with the users it
  includes, as `config validate --check-fs` does, and writes it only if it is
  valid; otherwise it prints the problems, exits with 2 and leaves the old
  file as it was. It replaces the old file through a temporary file and a
  rename instead of truncating it. With `--force`, a user without an
  authorized_keys file and a symbolic link at `--out` are refused. See
  Upgrading.
- `gosftpd --help` and gosftpd(1) begin with how to share a folder. The help
  texts link to the migration guide instead of naming a file that the
  packages do not hold.
- A second SIGTERM or SIGINT, given while gosftpd waits for open connections
  to finish, closes them at once and ends the hooks, instead of ending the
  process as it is. The audit log gets an `fs.upload` event for every upload
  it cut, and `server.stop`; temporary upload files are removed. A third
  signal ends the process.
- Once gosftpd begins to stop, nobody logs in any more: it closes the
  connections of clients that have not logged in yet, and refuses a login
  that comes through all the same (`auth.failure` with the reason
  `stopping`). Such a client was let in before, and cut off when
  `shutdown_timeout` was over.
- With `server.landlock = "off"` the operational log says `landlock: not
  applied`, not only `server.start` in the audit log.
- `server.reload` in the audit log says which mounts gosftpd does not serve
  since that reload (`mounts_unavailable`), such as one whose directory is
  gone. Only the operational log did.
- A wrong command line names the help of the command that was run (`Run
  'gosftpd user add --help' for usage.`), not only `gosftpd --help`. The next
  steps that `gosftpd init` prints work as they are when a path needs quotes,
  and for a read-only folder.
- Dependencies: `golang.org/x/crypto` v0.62.0, `golang.org/x/sys` v0.51.0,
  `golang.org/x/term` v0.49.0, `github.com/pkg/sftp` v1.13.13,
  `github.com/spf13/pflag` v1.1.0,
  `github.com/landlock-lsm/go-landlock` v0.11.2, and the current
  `distroless/static-debian13:nonroot` as the image's base. With them:
  - keys that a client offers and the server refuses, as an SSH agent tries
    its keys, count toward `limits.max_auth_tries` only once there have been
    that many of them: with the default of 6, a client is cut off at its
    12th refused key instead of its 6th;
  - `--help` shows a boolean flag as `--name[=true|false]`, for example
    `--password-logins[=true|false]`. The flags are given as before; an
    invalid value such as `--password-logins=yes` now says that it must be
    true or false.

### Fixed

- Uploads that a client continued, or uploaded under a temporary name and then
  renamed, could end cut off in the middle or with zeros in them, while the
  client reported success, in v0.5.0's default configuration, too
  ([ADR 0017](docs/adr/0017-what-a-client-means.md)):
  - WinSCP uploads a large file as `NAME.filepart` and renames it at the end.
    When the connection broke and WinSCP went on by itself, `NAME` became the
    part sent before that. With `on_conflict = "version"` it had the right
    size, but began with zeros. JSch and lftp's `put -c` continue an upload
    the same way: they open the file with WRITE and CREAT, like OpenSSH's
    `scp` for a new upload. Now the first write decides: at the beginning of
    the file it starts an upload, further on it continues the file.
  - When an upload under a temporary name had broken off, and the client sent
    the file again under that name and renamed it, the broken one got the
    final name. The rename now moves the file that the client sent, also when
    it comes on another connection, as rclone's may
    ([Temporary names](docs/configuration.md#temporary-names) says when).
  - A client that finds its file complete after a crash of gosftpd sends
    nothing more: WinSCP opens and closes the file, and JSch only renames it.
    When the crash had left a gap of zeros in the file, nobody noticed. Now
    the CLOSE or the RENAME is refused, the file is cut in front of the gap,
    and the next attempt sends the rest.
  - WinSCP may ask its user whether to go on with an upload that had broken
    off. When it had been told the size of a copy, `NAME (1)`, and the answer
    took more than a minute, it went on with the older file `NAME`. It now goes
    on with the copy.
  - A client that went on with a file which was gone by then, because a hook
    had moved it or somebody had deleted it, got a new file that began with
    zeros. It is told now, and nothing of that file stays. It could also leave
    zeros in a file that had become shorter, with `on_conflict = "overwrite"`.
  - What a client sent right after it had changed the size of the file it was
    uploading could be cut off again.
- A client that read from a file which it had opened for reading and writing,
  as sshfs does for some programs, overwrote what it wanted to read with
  zeros, on a mount with `on_conflict = "overwrite"`. Such a read now fails
  and changes nothing.
- When an upload to the name of an existing file had failed, a client that
  cleaned up by deleting that name, as `rclone --inplace` does, deleted the
  older file if its user may delete files. It now deletes what is left of the
  upload, if gosftpd knows by then that it has failed:
  [docs/interop.md](docs/interop.md#rclone) says when `--inplace` is a risk
  all the same.
- `auth.failure` in the audit log had no `user` for a client that gave up
  because the server does not offer its login method.
- An internal error (a Go panic) in one SFTP session ended the whole server,
  with everybody's transfers. The packaged unit then left it stopped, since
  Go programs that crash exit with 2, as gosftpd does for a wrong
  configuration. Now such an error ends only the session it happens in, or
  the connection, or the background task; everybody else goes on, and the
  user can connect again and resume an upload
  ([ADR 0016](docs/adr/0016-contain-panics.md)). The log says where it
  happened, the new metric `gosftpd_panics_total` counts it, and there is an
  alert rule for it in [docs/metrics.md](docs/metrics.md#queries-and-alerts).
  A reload that fails this way has the reason `internal` in the audit log,
  and the log says to reload again if some of the new settings may be in use.
- systemd restarts gosftpd after a crash that nothing can prevent, such as
  one inside a library's own goroutine: the packaged unit sets
  `GOTRACEBACK=crash`. With `LimitCORE=1` such a crash leaves no core dump,
  which would hold the host's private keys.
- A mount whose disk does not answer, such as an NFS share whose server is
  gone, held up a reload, a start and a stop for as long as the disk was
  silent: a user you had disabled stayed connected, and only SIGKILL ended
  gosftpd. Now a reload gives the disks 5 seconds, leaves such a mount as it
  is, or out if it is new, and applies everything else; when the disk
  answers, gosftpd reads its configuration again by itself (`server.reload`
  with `trigger` `disk` in the audit log). A stop goes on without the
  connections that the disk holds up, but waits for a slow one that still
  stores uploads. A start and `gosftpd config validate --check-fs` fail after
  30 seconds and name the mount
  ([docs/operations.md](docs/operations.md#a-disk-that-does-not-answer)).
- SIGTERM and SIGHUP could be held up, for as long as a disk took to answer
  one of gosftpd's calls: with uploads on a slow disk, about one signal in
  seven.
- `gosftpd config validate --check-fs` said that a configuration is OK when
  the directory of a mount was there, but closed to the user that runs
  gosftpd: the next start then failed (`open /srv/x: permission denied`). It
  now opens each one, as a start does.
- `gosftpd_mounts_unavailable` did not count a mount that a reload had to
  leave out because its directory, though it passed the checks, could not be
  opened.
- With Landlock, a reload that found a file or a mount in a directory that
  gosftpd may no longer search said that it is "outside the Landlock ruleset
  applied at start", and named it in `restart_required`. But the directory's
  permissions keep gosftpd out, not Landlock, and while they do, such a mount
  keeps it from starting too. Now it says `permission denied` only, and a new
  `audit.output` there fails the reload, as without Landlock.
- With the audit log on stdout, the default, the next event killed the
  server once the program reading its stdout had gone, as after `gosftpd
  serve … | head`. Now writing the event fails, and `audit.on_error` says
  what follows.
- With `audit.on_error = "fail-open"` and `log.level = "error"`, an event
  that the audit log could not store was lost without a trace. gosftpd now
  writes it to the operational log whatever `log.level` is, with the reason.

### Security

Most of these were found by the check against the security checklist
([docs/security/self-assessment.md](docs/security/self-assessment.md)).

- **BREAKING:** an RSA host key needs at least 2048 bits, as user and CA
  keys already did; gosftpd refuses to start with a smaller one, also as the
  next or the previous key of a rotation. See Upgrading.
- **BREAKING:** users can resume only their own unfinished uploads. With
  `resume = "append-only"`, the default so far, everyone who may upload to a
  mount could append to every file in it, and an interrupted upload to the
  name of an existing file, resumed a minute later, added the end of the new
  file to the old one. The new default is `resume = "own"`
  ([ADR 0015](docs/adr/0015-resume-own-uploads.md)): a resume of any other
  file is refused ("only your own unfinished uploads can be resumed"). An
  unfinished upload is marked with its user's name in an extended attribute of
  the file, so its user can continue it after days, and after a restart or a
  crash, too, and it then counts as uploaded for hooks and for the rename that
  `upload` allows. One that the client cancelled looks finished: its
  user can continue it for an hour, until a restart. Windows has no such
  attributes, so there the hour is all. See Upgrading.
- The time connections hold a slot before login without logging in counts
  toward a ban, one failure per `handshake_timeout` of it summed over the
  source's connections, at most one per connection, less the time gosftpd
  spends on them itself (checking credentials, writing the audit log): four
  addresses could hold every slot before login, again and again, whether
  their connections waited for the timeout or left just before it. A health
  check takes milliseconds of it.
- An IPv6 /48 is banned too, after 4 × `auth.ban.after_failures` failures
  within `within` from at least four of its /64s, the time held before login
  summed over the /48: a client could move to another /64 and was never
  banned. `source` in `auth.ban` can then be a /48.
- `min_free_space` was checked only when a file was opened for writing, so
  uploads already open could fill the filesystem, and with the audit log on
  it and `on_error = "fail-closed"` stop service for everyone. It is now
  checked again after each MiB the uploads on a filesystem write together,
  at once for a write or truncation that grows a file by a MiB or more
  (against the limit plus the growth), and before every write there once a
  check found too little; the uploads that find too little have their
  further writes refused ("not enough free space on the server", one
  `fs.denied`). An upload through a temporary file is discarded; a file
  written in place is cut where the first byte is missing, so a resume
  leaves no gap. The check at open now looks at the file's directory, and
  then at the opened file, which can be on another filesystem than the
  mount's root.
- A resumed upload could keep a gap of zeros and still be logged as `ok`.
  The writes of an upload ran in parallel, so when one failed (a full disk
  with `min_free_space = "0"`, an I/O error), or gosftpd was killed, a later
  one could be in the file already, and the resume went on from the file's
  size. Writes are now carried out in the order in which the client sent them,
  so a gosftpd that is killed leaves what came first. After a write that
  failed, an upload takes no more writes behind it, and its file is cut where
  the first byte is missing. After a power cut, the next upload that continues
  the file cuts it in front of the gap, where the file system finds it. PuTTY
  and FileZilla then go on from there; a client that has looked at the size
  before, such as OpenSSH's `sftp`, is refused once ("the end of this
  unfinished upload was damaged and is cut off now; resume it again"). What
  the file had before the upload is never cut.
- A FIFO in a mount, where a request named a directory (a listing of it, or
  a rename, removal or upload into it), blocked the session until someone
  wrote to the FIFO; the connection kept its slot and a stop waited for it.
  Such requests now fail at once ("not a directory"). Clients cannot create
  FIFOs; a local user of the host who can write to a served directory can.
- An upload of a new file was refused with "file is busy" now and then
  although nobody else wrote to that file: another upload had just removed
  one, and the file system had given its inode number to the new file.
- With `on_conflict = "overwrite"`, two uploads that created the same file at
  the same moment could both succeed and leave a mix of the two. Now one of
  them fails with "file is busy".
- With `atomic_uploads`, an exclusive create (`O_EXCL`) whose name another
  client took while it was written went through the conflict policy at close:
  it replaced that file under `overwrite`, or landed under another name. It
  now fails with "file already exists" and leaves the other file alone.
- The cleanup of temporary upload files left by a crash removed those of
  uploads still open, if they had written nothing for 24 hours; such an
  upload then failed when it was closed.
- Closing a download or a listing that failed (an I/O error on a network
  filesystem) sent the client the error's text, which names the host path;
  it now gets "operation failed", as for other errors.
- A private key given by mistake to `gosftpd user add --key` was repeated in
  the error, on the terminal and in the logs of whatever ran the command. The
  error no longer repeats what `--key` was given unless it names a file, and
  a private key is refused, there and in an `authorized_keys` file or
  setting, with what to give instead. A public key in the SSH2 format, as
  PuTTYgen saves it, gets the command that converts it.
- When every password hash in the configuration had the same parameters, and
  those were cheaper than gosftpd's own, such as hashes imported from
  another system, an unknown user name took longer to refuse than a wrong
  password: the time told which names exist.
- The release signs `digests.txt`, which names the image's digest, as it
  signs `checksums.txt`: `digests.txt.sigstore.json`. The verification in
  [docs/install.md](docs/install.md#verify-a-release) checks it before it
  uses the digest.
- Six vulnerabilities became known after v0.5.0 in code that it calls:
  GO-2026-7077 in `pkg/sftp`, and GO-2026-6859, GO-2026-7038, GO-2026-7049,
  GO-2026-7051 and GO-2026-7052 in Go's standard library. This release is
  built with the fixed versions. As far as we can tell, none can be used
  against v0.5.0. A client that is logged in can crash other servers built on
  `pkg/sftp` with GO-2026-7077; gosftpd, since v0.3.0, holds a request that
  uses a handle back until the OPEN before it is answered. The others need a
  reverse proxy, a limited request body, JSON from a stranger, a host name
  from a stranger, or unencrypted requests through a proxy, none of which
  gosftpd has. From now on the code of the latest release is scanned each
  week (`vuln.yml`).

### Upgrading

- With a systemd unit of your own, add `Environment=GOTRACEBACK=crash` and
  `LimitCORE=1` to it, so that systemd restarts gosftpd after a crash. The
  packages do so.
- An RSA host key of fewer than 2048 bits stops the new version from
  starting, and its `gosftpd hostkey rotate` cannot load it either. Before
  upgrading, rotate to a new key with the version you run now, all the way,
  with a reload after each step: `gosftpd hostkey rotate`, and once clients
  have learned the new key `--finish`, then `--retire`, which deletes the old
  one ([configuration.md](docs/configuration.md#rotation)). The new version
  refuses the small key also as `KEY.old`. `ssh-keygen` has made 3072-bit RSA
  keys by default since OpenSSH 8.0, so only a key made with `-b` below 2048
  is affected.
- Users who add to files that are not their own unfinished uploads, such as
  a log that grows by an `sftp` append every day, are now refused: set
  `resume = "append-only"` for that mount. A configuration that already sets
  it, as the full example did, keeps the old behaviour; remove the line to
  get the new default. Uploads that broke off before the upgrade are not
  marked, so with the new default they have to be sent again.
- A script that runs `gosftpd init --force` without an authorized_keys file
  now fails: give it `--authorized-keys FILE`, or `--no-user` and add the
  users with `gosftpd user add`. When `--out` is a symbolic link, name the
  file it points to.
- A monitor that connects and waits for `handshake_timeout`, rather than
  closing at once, now counts toward a ban, and so does every connection of
  a client that keeps them open without logging in: list such monitors in
  `auth.ban.exempt`. Clients that share an IPv6 /48 can now ban one another,
  as clients behind one NAT address could.

## [0.5.0] - 2026-11-03

Distribution: a container image, deb, rpm and Arch packages, FreeBSD
archives, man pages and shell completions, and releases that are signed,
carry build provenance and can be rebuilt byte for byte from their tag
([docs/install.md](docs/install.md) shows how to verify and rebuild one).
It also adds `serve --ephemeral`, a throwaway server for tests, and a mode
that takes the user specs of atmoz/sftp
([docs/migrate-from-atmoz.md](docs/migrate-from-atmoz.md)). An existing
v0.4.0 configuration needs no change. To move an archive install to a
package, follow [From the archive install to a package](docs/install.md#from-the-archive-install-to-a-package).
Building from source needs Go 1.26.9 or newer.

### Added

- `gosftpd serve --ephemeral`, a throwaway server for tests (ADR 0012). It
  serves a new temporary directory, or the one `--dir` names, as `/` to the
  user `test`, who logs in with a random password or a generated ed25519
  key, and once it serves prints the connection details as one JSON line on
  stdout: `host`, `port`, `user`, `password`, `private_key_path`, `dir`,
  `host_key_fingerprint`, `known_hosts` (a line for `UserKnownHostsFile`),
  `pid` and `version`. Nothing else goes to stdout: logs and the audit log
  go to stderr. It listens on `127.0.0.1:0` unless `--listen`, given once,
  names another address; `$GOSFTPD_CONFIG` and `$GOSFTPD_LISTEN` are
  ignored with a warning, and SIGHUP is logged and otherwise ignored. The
  host key exists only in memory. On SIGINT or SIGTERM it deletes the
  client key and the temporary data; under Landlock a rule on its
  directory allows that, and the directory itself stays, empty.
- Atmoz mode: the user specs of atmoz/sftp,
  `user:pass[:e][:uid[:gid[:dir1[,dir2]...]]]`, work as in atmoz (ADR 0012,
  docs/migrate-from-atmoz.md), except those gosftpd refuses with exit 2 and
  a fix: MD5-crypt, SHA-crypt and yescrypt hashes (`:e` takes bcrypt or
  argon2id), user names with upper case or a leading `.` or `_`, nested
  directories (`a/b`) and extra fields. The uid and gid are ignored: files
  belong to the user gosftpd runs as. The specs come as arguments to the
  root command (`docker run IMAGE foo:pass:::upload`), in `$SFTP_USERS` or
  in a users file (`--users-conf`, or in the container image
  `/etc/sftp/users.conf`).
  User foo with directory upload sees `/upload`, stored in
  `/home/foo/upload`, one mount per user and directory under a read-only
  root, and logs in with the password, a bcrypt or argon2id hash (`:e`),
  or the keys in `/home/foo/.ssh/keys/`. An upload overwrites an existing
  file. In the image, directories found under `/home/<user>` are served
  too, and `/etc/ssh`'s host keys when they exist. The users, keys and
  directories are read once, at start; SIGHUP is logged and ignored.
  Atmoz mode starts only with specs as arguments or when no configuration
  file is found; `--config` and `$GOSFTPD_CONFIG` stay strict, and in the
  image a mounted `/etc/gosftpd` without `config.toml` exits 2. No message
  shows a password or a spec: usage errors give the position of an
  argument with `:`, or of any argument after a spec other than a command,
  instead of the argument, and the flags of atmoz mode do not show a value
  that looks like a spec (a flag whose own value is missing takes the next
  argument), except `--listen`'s HOST:PORT with a port number. A new fuzz
  target, `FuzzAtmozSpec`, and a test that gives a spec to every flag of
  the root command check that. The audit log names each mount by its
  directory.
- Man pages, one per command, and bash, zsh and fish completions:
  `make generate` writes them into `out/` (not committed) with
  `internal/cli/gendocs`, from the command definitions, dated by the
  commit (`SOURCE_DATE_EPOCH`), so that the same commit gives the same
  files. Every release archive carries them in `man/` and `completions/`;
  the packages install them (ADR 0012).
- `THIRD_PARTY_LICENSES`: `make generate` also writes the name, version,
  license and license text of every Go module in the Linux binary into
  `out/THIRD_PARTY_LICENSES`, with go-licenses v2.0.1 (a tool in
  `tools/go.mod`) and the template `packaging/third_party_licenses.tpl`,
  and last the Go standard library and runtime, which every binary links
  in, with the `LICENSE` of the Go that builds it. The file lists the
  linux/amd64 build on every host, so a release rebuilt elsewhere keeps its
  checksums. libcap/psx appears once, under BSD-3-Clause, the license
  gosftpd uses it under. A license go-licenses cannot classify fails
  `make generate`. Every release archive carries the file.
- Release archives for FreeBSD (amd64, arm64): Tier 2, cross-built and not
  tested (ADR 0012).
- The container image `ghcr.io/o-kolomoiets/gosftpd` for linux/amd64 and
  linux/arm64, built by GoReleaser from `packaging/docker/Dockerfile` and
  tagged with the version (`vX.Y.Z`): distroless
  (`static-debian13:nonroot`, pinned by digest and updated by Dependabot),
  about 5 MB compressed, running gosftpd as uid 65532 with `serve`, which
  finds `/etc/gosftpd/config.toml` in a mounted configuration directory, a
  health check that turns `healthy` within seconds, and ports 2022 and
  9090. `/var/lib/gosftpd` and `/srv/sftp` belong to uid 65532, so named
  volumes need no `chown`; there is no `VOLUME`. docs/install.md gives the
  Docker Quickstart and a compose file with a read-only root file system,
  which a CI job runs against the image on amd64 and arm64, together with
  a reload and the hint for a missing configuration (ADR 0012).
- deb, rpm and Arch packages for amd64 and arm64 (no apk: Alpine has no
  systemd). They install the files of the Linux archive in the layout
  docs/install.md gives (`/etc/gosftpd/config.toml` as a conffile,
  `%config(noreplace)` or Arch `backup` entry), an empty
  `/etc/gosftpd/users.d`, the man pages, the completions, the reference
  configuration and the license files. Their scripts create the user and
  the directories, give `config.toml` and `users.d` to the group gosftpd,
  and install the drop-in for systemd before 253 where systemd lacks
  `Type=notify-reload` (and remove it where it has it, and with the
  package). They never enable, start or restart the service, also not on
  an upgrade, and the deb's `/etc/needrestart/conf.d/gosftpd.conf` keeps
  needrestart (Ubuntu) from restarting it. The deb depends on procps, whose
  `kill` the drop-in reloads with. A CI job installs, reloads, upgrades
  and removes them under systemd on Ubuntu 24.04 (amd64 and arm64, with
  needrestart), Debian 12 and 13, EL9 and Arch, and installs them over the
  archive install (ADR 0012).
- Signed releases with provenance: `checksums.txt`, which lists every
  archive, package and SBOM, is signed with keyless cosign v3
  (`checksums.txt.sigstore.json`), and so is the image, by digest; each
  archive has an SPDX SBOM (`*.sbom.json`, syft); GitHub build provenance
  attestations cover the files and the image, and the release carries the
  provenance bundle (`gosftpd_X.Y.Z.intoto.jsonl`) and `digests.txt`, the
  image's digest. docs/install.md gives the commands that verify a
  release (cosign v3.0 or later, gh 2.68.0 or later); the release workflow
  runs them before the release is published, and a workflow runs them
  against every published release (ADR 0012).
- Documentation of the packages and the image. docs/install.md, now
  "Installation", gives the packages for Debian and Ubuntu, EL9 and Arch,
  the move from the archive install to a package with the one step each
  format needs, what an upgrade and a removal keep of the configuration,
  `users.d`, their owners and modes per format, and the service under
  another account; Docker with a configuration directory, named volumes
  or your own uid, Compose by digest after each of them, a reload with
  `docker kill -s HUP` and an upgrade; the verification of a release, the
  image by its digest, also without the attestations API; and the rebuild
  of a release from its tag. docs/operations.md adds upgrades with a
  package, needrestart on Ubuntu, also for an archive install that
  unattended-upgrades would otherwise restart, merging the `.dpkg-dist`,
  `.dpkg-old`, `.rpmnew`, `.pacnew`, `.rpmsave` and `.pacsave` files, and
  a reload in Docker. docs/configuration.md describes the search for the
  configuration file with the atmoz fallback, ephemeral mode with a GitHub
  Actions step that masks the password and its use in a container, and
  atmoz mode; docs/security.md and the threat model the Landlock rule of
  ephemeral mode, the plain-text passwords of atmoz mode and the signed
  releases; SECURITY.md how to verify a release. The README and
  docs/quickstart.md show the Docker Quickstart, which a test keeps equal
  to the block CI runs, and link docs/migrate-from-atmoz.md. The release
  checklist follows the new release flow, with the smoke tests of the
  packages and the image, the one-time checks of a milestone's first rc,
  an abandoned draft, a tag made by mistake and a stable run whose last
  step met a newer tag.

### Changed

- Dependencies: github.com/pkg/sftp v1.13.12, github.com/pires/go-proxyproto
  v0.16.0, github.com/landlock-lsm/go-landlock v0.11.0, and the container
  image's base at the current `distroless/static-debian13:nonroot`. The
  server code paths gosftpd uses in pkg/sftp and the PROXY header parser are
  unchanged; go-landlock applies Landlock ABI 11 with the kernel's own
  thread synchronization. Building from source needs Go 1.26.9 or newer,
  which go-proxyproto v0.16.0 requires.

- The systemd unit's `Documentation=` names the man page `gosftpd(1)`
  first, then docs/install.md.

- Release archives are reproducible: every entry belongs to root (uid 0)
  with mode 0644, or 0755 for the binary, and the time of the commit, so
  that a rebuild of a tag with the same Go and GoReleaser versions gives
  the same archives whatever the checkout's umask and time. A CI job builds
  each commit twice, from two checkouts with cold caches, one of them made
  under umask 002, and compares the checksums (ADR 0012).
- Releases are built with GoReleaser v2.19.0, as a draft whose notes are
  the version's section of CHANGELOG.md (for a pre-release without one,
  the Unreleased section); `.github/scripts/release-notes.sh` extracts it
  and fails when there are no notes (ADR 0012).
- A release starts with the **Tag release** workflow on `main`: it checks
  that the version is higher than every release tag, that CHANGELOG.md has
  its notes and that `ci-ok` passed on the commit, tags that commit
  (annotated, not signed) and starts the release workflow on the tag. That
  workflow runs only by dispatch, and only for the highest release tag
  whose release is not published yet; it builds the man pages,
  completions and license file in a job without credentials, checks them,
  and builds, signs and attests the release as a draft. The image's
  `latest` tag moves only for a stable version, once the verification has
  passed. The owner publishes the draft; the release is no longer built
  after it is published (ADR 0012).
- A missing configuration file is explained: when `--config` or
  `$GOSFTPD_CONFIG` names a file that does not exist, when the
  configuration file is a directory, or when no file is found, the error
  (still exit code 2) says how to start: `gosftpd init`, whose
  `./gosftpd.toml` the search finds, or `gosftpd serve --dir PATH`, and
  with Docker the commands that create the file with `config example` and
  mount it as a directory; it links the Docker section of
  docs/install.md. A directory that `--config` or `$GOSFTPD_CONFIG` names
  gets "name the file in it"; one found by the search, or in the container
  image, is named as what Docker creates when the host file of a bind
  mount does not exist, and so is, in the image, a mounted `/etc/gosftpd`
  that holds no `config.toml` (ADR 0012). A reload that cannot find its
  file logs that in one line, without the hint.
- A configuration file that is a directory is reported as one, also by
  `healthcheck`, instead of failing when it is read.

### Fixed

- With password hashes of more than one kind or cost, one slow run on a
  loaded host while gosftpd timed them at the first password attempt could
  make a cheaper kind look like the costliest. Unknown users and users
  without a password then got a dummy of that cheaper kind, and their
  failed attempts could be told from real users' by their time. Each kind
  is now timed three times and keeps its shortest run.

- The search for a configuration file no longer stops at a permission
  error on `./gosftpd.toml`: from a working directory the user cannot
  search, such as `sudo -u gosftpd gosftpd config validate` run from
  `/root`, or `healthcheck` in a container started with `--user`, it goes
  on to `/etc/gosftpd/config.toml`; when nothing is found, the error says
  that `./gosftpd.toml` was not checked. A `./gosftpd.toml` the user can
  see but not reach, such as a symlink into a directory they cannot
  search, still fails, as do `--config`, `$GOSFTPD_CONFIG` and the other
  paths of the search on such an error.
- The `connect:` line of serve's banner puts an IPv6 listen address in
  brackets (`sftp -P 2022 alice@[::1]`), which sftp needs to tell the host
  from a path; it printed `alice@::1`.

## [0.4.0] - 2026-10-17

Multi-user operation: reload on SIGHUP, users in `users.d`, SSH
certificates, host key rotation, Prometheus metrics, hooks, PROXY protocol,
a systemd unit and Landlock on Linux. It also fixes a crash that an
authenticated client could cause (see Fixed). Read
[docs/operations.md](docs/operations.md#upgrades) before upgrading; five
changes need attention: headers from load balancers not in
`server.trusted_proxies` are refused; `serve` refuses trusted files inside
mounts and two host keys of one type; on Linux Landlock is on by default,
so some changes need a restart instead of a reload; and `cert-authority`
and `command="internal-sftp"` lines in `authorized_keys`, which v0.3
skipped with a warning, now take effect.

When upgrading a server behind a load balancer that sends PROXY protocol
headers, add the load balancer to `server.trusted_proxies` together with
the new binary (v0.3 refuses the key), or turn PROXY protocol off on the
load balancer before the upgrade: headers from any other address are now
refused (see Changed).

### Upgrading

- A systemd unit with its own `SystemCallFilter=` must allow the three
  system calls of Landlock: `landlock_create_ruleset`, `landlock_add_rule`
  and `landlock_restrict_self` (`@system-service` has none of them, and
  `@sandbox` exists only from systemd 254). Without them gosftpd runs
  without Landlock and logs `landlock: not available` with the reason
  "blocked by a seccomp filter" (with `SystemCallErrorNumber=`) or "killed
  by a seccomp filter" (a filter that kills, such as the one of the
  interim unit of the v0.3 hardening guide); `server.start` records
  `landlock` = `blocked` in both cases. The shipped unit allows them; to
  move to it from the interim unit, see
  [docs/install.md](docs/install.md#upgrade-from-the-quickstart-or-the-interim-unit).
- Check the `authorized_keys` files for `cert-authority` lines and lines
  with `command="internal-sftp"` (or a path to `sftp-server`). v0.3
  skipped them with a warning; v0.4 uses them, so a `cert-authority` line
  lets in the certificates its CA signs for the user (see Changed). Remove
  the lines that should not grant logins before upgrading.

### Added

- Reload on SIGHUP (`systemctl reload`): the audit log file is reopened
  first (for logrotate), then the configuration file is read and checked
  again and applied to new logins: users, keys, passwords, mounts,
  permissions, limits, bans settings and the log level. Open connections
  keep the configuration they logged in under; with the new
  `reload.disconnect_removed_users` they are closed when the new
  configuration would refuse their login. An invalid file keeps the running
  configuration. A key file that is missing or unsafe on reload revokes its
  keys instead of failing the reload, and a mount that is unavailable is
  left out until the next reload. A remounted mount directory is opened
  anew for new logins, with `mount reopened` in the log (under Landlock:
  after a restart, see Changed). See
  [docs/configuration.md](docs/configuration.md#what-a-reload-does)
  and [ADR 0005](docs/adr/0005-reload.md).
- Audit event `server.reload`; `conn.close` result `revoked`.
- `sd_notify`: `READY=1`, `RELOADING=1` with `MONOTONIC_USEC`, `STOPPING=1`
  (`Type=notify-reload`).
- `user add --write` writes `users.d/NAME.toml` after checking the
  configuration with the new user, and prints the connection details for
  the user (host, port, host key fingerprint, `sftp` command). `user
  disable`, `enable` and `remove` change a user's file without touching the
  rest of it; the main configuration file is never rewritten. `gosftpd init`
  includes `users.d/*.toml`.
- `auth.failure` has a `reason` when the login was refused although the key
  offered is one of the user's or the password is right: `disabled`,
  `expired`, `address`, `key_expired` or `removed`. The client is told
  nothing more, and the key of such an account is refused already when
  offered, as before. A key is checked again once the client has proved
  that it holds it (`VerifiedPublicKeyCallback`), against the configuration
  current then.
- `user add --write` prints the warnings about the new user and refuses one
  that could not log in (for example a password while `auth.methods` has
  only `publickey`) unless `--force`.
- OpenSSH user certificates ([ADR 0007](docs/adr/0007-user-certificates.md)):
  CAs trusted for every user (`auth.trusted_user_ca_keys`,
  `trusted_user_ca_keys_file`), with `users.NAME.principals` to map
  certificate principals to users, and `cert-authority` lines with
  `principals=` in `authorized_keys`. Certificates without principals, with
  SHA-1 CA signatures or with critical options other than `source-address`
  and an SFTP-only `force-command` are refused. See
  [docs/configuration.md](docs/configuration.md#certificates).
- Revoked keys and certificates (`auth.revoked_keys`, `revoked_keys_file`):
  a certificate revokes its key, as in sshd. The list fails closed: a line
  that is not a key, or a KRL, is an error at start and fails a reload.
- `auth.success` names a certificate login (`cert_key_id`, `cert_serial` as
  a decimal string, `cert_ca_fp`; `key_fp` is the certified key's);
  `auth.failure` gets `key_fp` and these fields with a reason, and the
  reasons `key_revoked`, `cert_principal`, `cert_expired`,
  `cert_not_yet_valid` and `cert_invalid`.
- `user add` takes `--principal`; with `--write` and trusted CAs a user
  needs no key, and the connection details show the `ssh-keygen` command to
  sign its certificate. `user list` shows the principals.
- `command="internal-sftp"` (or a path to `sftp-server`, without arguments)
  is accepted in `authorized_keys`, since gosftpd serves only SFTP.
- Host key rotation without breaking clients
  ([ADR 0008](docs/adr/0008-host-key-rotation.md)): after login, gosftpd
  announces its host keys to OpenSSH clients, with a next key `KEY.next`
  and a previous key `KEY.old` (`hostkeys-00@openssh.com`), and proves that
  it holds them (`hostkeys-prove-00@openssh.com`), so that OpenSSH 8.5 and
  later add the next key to `known_hosts` before it is used and drop retired
  keys. `gosftpd hostkey rotate` creates the next key; `--finish`,
  `--rollback`, `--retire` and `--abort` take the further steps. New setting
  `server.announce_host_keys` (on by default); new audit event
  `conn.hostkeys_proved`. See
  [docs/configuration.md](docs/configuration.md#host-keys).
- Host certificates: with `server.host_certificates = true`, `KEY-cert.pub`
  is served with each host key while it is valid, after the checks OpenSSH
  applies; warnings before expiry. Go clients that pin the plain host key
  (rclone) then need `host_key_algorithms`, see
  [Host certificates](docs/configuration.md#host-certificates).
- `hostkey show --config` shows every configured host key with its next and
  previous keys and certificates; the start banner and `user add --write`
  show the next key. During a rotation, or with a certificate, `hostkey
  show` prints more lines after those of the current key: a script that
  takes its last line should take the third.
- Admin listener ([ADR 0009](docs/adr/0009-admin-listener-metrics.md)):
  `[metrics] listen` serves `/metrics` (Prometheus text format, written by
  gosftpd itself, without a new dependency), `/healthz` and `/readyz`
  (`starting`, `stopping`, `audit_unavailable`). Metrics count connections
  by result (including health probes and scanners, which the audit log
  leaves out), refusals, logins, authentication attempts, SFTP operations,
  bytes, transfer times, conflicts, bans, reloads and audit write errors,
  with labels from fixed sets only. `metrics.pprof` serves `/debug/pprof` in
  binaries built with `-tags pprof`. See [docs/metrics.md](docs/metrics.md).
- `gosftpd healthcheck` for container health checks: without `--url` it
  waits for the SSH banner of `server.listen` and leaves no trace in the
  audit log; with `--url` it checks the admin listener. It exits with 0 or
  1 only.
- `server.start` has `metrics_listen` with an admin listener.
- Hooks ([ADR 0010](docs/adr/0010-hooks.md), [docs/hooks.md](docs/hooks.md)):
  `[[hooks]]` run a program (`exec`, argv without a shell, `GOSFTPD_*`
  variables, the event on stdin) or call a webhook (the audit line, signed
  with HMAC-SHA256 over the delivery ID, timestamp and body, with retries)
  when a file event succeeds, filtered by `on`, `mounts`, `glob` and
  `exclude`, optionally after a `delay`. Asynchronous, with a bounded queue
  per hook; a reload updates hooks in place, for open connections too. An
  exec hook runs only if its file is still the one of the event, and its
  program still belongs to root or gosftpd's user; its process group is
  killed when it ends or times out. New metrics
  `gosftpd_hook_deliveries_total`, `gosftpd_hook_retries_total`,
  `gosftpd_hook_queue_length` and `gosftpd_hooks_not_updated`.
- Audit: every `fs.*` event on a path in a mount has `mount`; `fs.rename`
  has `"uploaded":true` for the first rename by its uploader, within an
  hour, of a file whose upload closed ok: the rename that completes a
  temp-file upload (WinSCP's `.filepart`, rclone's `.partial`), or a plain
  upload renamed later. `fs.upload` hooks fire for it.
- PROXY protocol v1 and v2 behind a load balancer
  ([ADR 0011](docs/adr/0011-proxy-systemd-landlock.md)): a connection from
  an address in the new `server.trusted_proxies` must begin with a PROXY
  protocol header, which names the client. Bans, `max_connections_per_ip`,
  `allow_from`, `from=`, certificate `source-address` and the audit log's
  `remote_addr` and `local_addr` then see the client, and the new context
  field `proxy_addr` names the load balancer. `LOCAL` and `UNKNOWN` headers
  (health checks, clients of a Unix socket front end) are the load
  balancer's own connections. A trusted peer that sends no valid header is
  refused (`conn.reject` with `reason=proxy_header`,
  `gosftpd_connections_refused_total{reason="proxy_header"}`); one that sends
  nothing at all, as a TCP health check, is not audited. The setting is
  reloadable, and `server.start` and `server.reload` record it.
  `gosftpd healthcheck` sends a `LOCAL` header when its own address is
  trusted. Tested with HAProxy and nginx. New dependency
  `github.com/pires/go-proxyproto` v0.15.0 (Apache-2.0), used only as a
  header parser. See
  [docs/configuration.md](docs/configuration.md#behind-a-load-balancer).
- A systemd unit, `packaging/systemd/gosftpd.service`, with sysusers and
  tmpfiles files and a drop-in for systemd before 253, in the Linux release
  archives ([ADR 0011](docs/adr/0011-proxy-systemd-landlock.md)):
  `Type=notify-reload`, a sandbox that `systemd-analyze security` scores
  1.2 on systemd 255 (CI checks it), and no restart after a configuration
  error (exit status 2). [docs/install.md](docs/install.md) installs it in
  the layout of the coming packages and covers another data path, mounts
  under `/home`, port 22, older systemd and the upgrade from the interim
  unit.
- After a reload, the status line of `systemctl status` names the settings
  that need a restart (`configuration reloaded; restart needed for:
  server.listen`, at most five), besides `configuration reloaded` and
  `configuration reload failed, see the log`.
- At stop, gosftpd asks systemd for `shutdown_timeout` + 10 s
  (`EXTEND_TIMEOUT_USEC`), so that `TimeoutStopSec` does not cut off a
  drain that a reload made longer.
- A warning at start, at reload and in `config validate --check-fs` when a
  writable mount is on a read-only file system (under systemd: outside
  `ReadWritePaths=`). Uploads there failed with a bare "Failure" and
  nothing in the log.
- Landlock on Linux ([ADR 0011](docs/adr/0011-proxy-systemd-landlock.md),
  [docs/security.md](docs/security.md#landlock)): once its listeners are
  bound, `serve` can open only its mounts, its configuration and key files,
  its audit log, `/proc/self` and the files name resolution reads.
  `server.landlock` (restart-only) is `"auto"`, the default: applied where
  it can be, and the log says why not elsewhere (no Landlock in the kernel,
  a seccomp filter that blocks it, ABI 1, exec hooks, a mount at `/`);
  `"required"`, which makes each of these an error at start (exit status
  2); or `"off"`. Any other failure to apply it fails the start (exit
  status 1). The log says `landlock: ABI vN applied`, and `server.start`
  records `landlock` (`v2` to `v5`, `off`, `unavailable`, `blocked`,
  `not_applied`). A directory gets a rule only when every entry in it is a
  file the configuration names; elsewhere the files get rules of their
  own, with a warning at start, which `config validate --check-fs` prints
  too. `config validate` refuses `required` with exec hooks. New
  dependency `github.com/landlock-lsm/go-landlock` v0.10.1 (MIT).
- An operations guide, [docs/operations.md](docs/operations.md): reload
  and its result, stop and restart with interrupted uploads, log rotation,
  backups and restore, upgrades, and a disk mounted on a mount directory.
  Recipes for retention ([docs/recipes/retention.md](docs/recipes/retention.md):
  systemd-tmpfiles, a timer, hooks) and volume encryption
  ([docs/recipes/volume-encryption.md](docs/recipes/volume-encryption.md):
  LUKS2, fscrypt, ZFS, cloud disks). More alert rules in
  [docs/metrics.md](docs/metrics.md): target down, failed reloads,
  connection limits, PROXY protocol on one side only, bursts of bans. CI
  checks offline the units, drop-ins and tmpfiles files that the
  documentation shows in a code block that begins with their path (the
  recipes, the archive drop-in of hooks.md and the port 22 drop-in of
  install.md), tests the alert rules with `promtool`, and fails when the
  documentation names a metric that does not exist.

### Changed

- A failing audit log is retried every 5 seconds also while no client
  connects, in either `on_error` mode, so the server recovers on its own.
- Host keys are read again on reload (they were restart-only): new
  connections use the new keys, open ones keep theirs. A reload never
  generates a key, and a host key that cannot be used keeps the running
  keys instead of failing the reload. A host key, next or previous key or
  host certificate inside a mount fails the reload, as every file gosftpd
  trusts does (also the running keys, when they stay). Configuration
  management that edits `server.host_keys` changes the server's identity at
  the next reload.
- **BREAKING:** two host keys of one type are refused (only one of them was
  used), and `host_key_auto_generate` no longer creates a key next to an
  existing `KEY.next` or `KEY.old`.
- **BREAKING:** `serve` refuses a configuration where the configuration
  file, an included file, an `authorized_keys` file, a host key or the
  audit log lies inside a mount clients can write, or a host key or
  configuration file inside any mount: a client could add itself a key, or
  read the host key. Symlinks and, on Linux, bind mounts are followed. `serve
  --dir ~` is refused for that reason; serve a subdirectory.
- `serve` checks for root before anything else, so running as root without
  `--allow-root` is reported first.
- An uploader without the `setstat` permission may set the times of its own
  uploads only while it still has the `write` permission.
- Every login is checked once more after the SSH handshake against the
  configuration current then: a key removed by a reload while a client was
  logging in is refused.
- `cert-authority` lines in `authorized_keys` files, and lines with
  `command="internal-sftp"` (or a path to `sftp-server`), which were skipped
  with a warning, now take effect: check existing files before upgrading. In
  zero-config mode without `--user`, a `cert-authority` line needs
  `principals=`.
- **BREAKING:** a connection that begins with a PROXY protocol header (v1 or
  v2) from a peer that is not in `server.trusted_proxies` is closed after
  the server's banner, also when no proxy is trusted: `conn.reject` with
  `reason=untrusted_proxy`, `gosftpd_connections_total{result="untrusted_proxy"}`
  and a warning in the log. Before, a v1 header, and a v2 header whose last
  byte is a line feed, were skipped, and every client was logged, banned and
  limited with the load balancer's address; other v2 headers failed the
  handshake.
  If a load balancer sends PROXY protocol to gosftpd, list it in
  `server.trusted_proxies` (reload gosftpd first, then the load balancer),
  or turn PROXY protocol off on the load balancer.
- `conn.reject` means a connection refused before the SSH handshake: for
  `untrusted_proxy` that is after the server's banner, and from a trusted
  load balancer after its header.
- On Linux, with Landlock applied (the default where the kernel offers
  it), a reload cannot reach beyond the rules applied at start
  ([docs/configuration.md](docs/configuration.md#landlock)): a new or moved
  mount, or a mount directory recreated or remounted since the start, is
  unavailable; `read_only = false`, `create = true` and a new
  `audit.output` that the rules do not allow keep their running values; an
  exec hook added by the reload is left out; a key, CA or secret file in a
  shared directory replaced by rename is left out as an unreadable one is.
  Each is named in `restart_required`; such an include file, revocation
  list or the configuration file itself (`sed -i`, most editors) fails the
  reload instead, until a restart. The log adds "outside the Landlock
  ruleset applied at start; restart gosftpd". An audit log that shares its
  directory with other files cannot be rotated by rename without a
  restart: give it a directory of its own or use `copytruncate`. An
  `audit.output` on `/dev/stderr` is no longer reopened at reload. Keep the
  configuration, `users.d` and key files in directories of their own, as
  the packaged layout does, or set `server.landlock = "off"`.
- `gosftpd init` also creates an empty `users.d/` next to the file: under
  Landlock an include directory that is missing at start needs a restart
  for its first file.
- Exec hooks no longer inherit ambient capabilities: once its listeners
  are bound, before any hook can run, `serve` clears the ambient set on
  every thread (with `AmbientCapabilities=CAP_NET_BIND_SERVICE` for port
  22 a hook inherited the capability).
- Dependencies: `golang.org/x/crypto` v0.58.0, `golang.org/x/sys` v0.49.0,
  `golang.org/x/term` v0.47.0 and `github.com/spf13/pflag` v1.0.10.
- `server-sig-algs` lists only the signature algorithms of key types that
  gosftpd accepts. Built with Go 1.27, as the release binaries are, x/crypto
  v0.58.0 supports ML-DSA (`ssh-mldsa-44`, `-65`, `-87`), which gosftpd
  would have announced and then refused, as it refuses ML-DSA keys in
  `authorized_keys`, as CAs and in certificates.

### Fixed

- An authenticated client could crash the server: `pkg/sftp` serves READ
  and WRITE requests with the handle of a directory in parallel, and the
  directory was listed concurrently. A directory is now listed for one
  request at a time. A READ or WRITE sent after the CLOSE of its handle
  was also served during the CLOSE: WRITEs sent after the CLOSE of an
  atomic upload could still reach the published file, and a published
  upload could be audited as `error`, without its hooks. Such a request
  now waits for the CLOSE's answer, and fails. Both were data races; the
  nightly fuzzing found the second.
- After an interrupted upload to a temporary name was resumed (OpenSSH
  `reput`), the client's rename was refused for a user with the `upload`
  preset; likewise after a retry in place under `on_conflict =
  "overwrite"` for a user with `write` and `overwrite` but not `rename`.
  The file was no longer counted as the user's own.
- Under `on_conflict = "rename"` without `atomic_uploads`, the stat
  redirect of an upload that went to another name lasted 60 seconds from
  the start of the upload instead of its end. After an upload longer than
  60 seconds, paramiko `put(confirm=True)` saw the original and reported a
  size mismatch, and OpenSSH `reput` after an interrupted upload appended
  the rest of the new file to the original. The redirect now lasts while
  the upload is open and for 60 seconds after it ended, also for a resume.
- An upload whose write failed in the file system (a full disk, an I/O
  error) was audited with `result` `ok`; it is now `error`, and an atomic
  upload with a failed write is not published. A truncation refused by the
  append-only guard now makes the upload `denied`, as a refused write
  does.
- `known_hosts` lines for IPv6 addresses (`serve` banner, `hostkey show`,
  `user add --write`) are written as `[addr]:port`, which OpenSSH matches.
- An `include` whose directory exists but cannot be read is an error
  instead of silently adding no users; names that start with a dot are
  skipped (editor and temporary files).
- TOML errors no longer print control characters or "line 0" for an escape
  cut off at the end of the file.
- A data race between an upload being opened and another session checking
  whether a file is its own upload.
- A client path of 4096 bytes without a leading `/` was accepted, although
  the path the server returned for it (REALPATH) was one byte too long and
  refused; the limit now applies to the cleaned path (found by fuzzing).

### Security

- Developer tools: `tools/go.mod` requires `golang.org/x/text` v0.41.0
  instead of the v0.17.0 that gotestsum asks for (GO-2026-5970,
  GO-2026-6629). This does not change the gosftpd binary. CI and `make
  vuln` scan the tools module with govulncheck too, and Dependabot now
  updates every requirement of `tools/go.mod`: the `tool` directive marks
  them all `// indirect`, which it skipped before.
- `osv-scanner.toml` ignores GO-2026-5932 (`golang.org/x/crypto/openpgp`,
  which has no fixed version) for osv-scanner and the OpenSSF Scorecard:
  gosftpd never imports openpgp. See
  [docs/DEPENDENCIES.md](docs/DEPENDENCIES.md#go-2026-5932-and-osv-scannertoml).

## [0.3.0] - 2026-10-09

Hardening for servers exposed to the internet. Read
[docs/security/hardening.md](docs/security/hardening.md) before upgrading a
public server; two changes need attention: `serve` refuses to run as root
without `--allow-root`, and uploads stop below 1 GiB of free space unless
`min_free_space` says otherwise.

### Added

- Connection limits checked right after accept, before the SSH handshake:
  `limits.max_connections` (256), `max_connections_per_ip` (16, per IPv4
  address or IPv6 /64) and `max_preauth_connections` (64). Refused
  connections are audited as `conn.reject`, at most 10 per second.
- Bans (`[auth.ban]`): a source with 10 failures within 10 minutes is
  refused at accept for 30 minutes, and its open connections get no further
  password checks. Every wrong password is a failure at once; rejected keys
  count once per connection, not per offered key; loopback is exempt by
  default; the table is bounded. New audit event `auth.ban`.
- `server.idle_timeout` (15m) closes connections without SFTP traffic;
  `server.keepalive_interval` (30s) closes connections that leave 3
  `keepalive@openssh.com` requests unanswered. `conn.close` reports
  `idle_timeout` or `keepalive_timeout`.
- Opt-in password login: `auth.methods = ["publickey", "password"]` and
  `password_hash` (argon2id; bcrypt accepted for imported accounts). Each
  attempt checks one hash; unknown users are checked against a stand-in of
  the costliest configured hash, and failures wait until it would have
  finished, so the response time does not reveal which users exist (fully
  with one kind of hash; `config validate` warns about mixed ones). Checks
  run at most one per available CPU. A method missing from `auth.methods` is
  refused, and its keys or passwords are not loaded. `gosftpd user hash-password [--stdin]` prints a hash, and
  `user add --password-hash` adds it to a user.
- `server.crypto_policy`: `modern` (default, as before) or `compat`, which
  adds NIST curve and SHA-2 Diffie-Hellman key exchange and non-ETM MACs for
  old clients.
- `on_conflict = "version"`: an upload or posix-rename onto an existing file
  replaces it and moves the old file to
  `.versions/<path>/<stem>.<UTC time><ext>`, keeping `versions.keep` (10)
  versions per file for at most `versions.max_age` (30 days); only users who
  may delete or overwrite files make older versions drop out. The versions
  directory is not listed (sync tools would delete it); clients can open it
  by path and read it, but not change it. Replacing a file this way
  needs only the `write` permission. `fs.upload` and `fs.rename` get
  `conflict = "versioned"` and `version_path`.
- `atomic_uploads`: uploads are written to a hidden temporary file
  (`.gosftpd-*.part`) and take their name only when closed, by the conflict
  policy at that moment; an aborted upload leaves nothing. Resume is not
  possible then. `fsync` flushes such uploads before they are published.
  Temporary files left by a crash are removed once 24 hours old (checked at
  start and every 6 hours) and when their directory is removed.
- `max_file_size` (off by default), checked against the end of every write
  and on truncation, and `min_free_space` (1 GiB), checked when a file is
  opened for writing. Sizes accept units such as `"10GiB"`.
- Fuzzing: six targets (path resolution, confinement on a tree with
  symlinks, conflict copy names, the configuration, `authorized_keys`, and
  arbitrary SFTP packets against the real handlers) run 60 seconds each on
  every change and 10 minutes each night.
- CI checks coverage floors of the security packages (unit and interop
  coverage merged), audits `crypto_policy = "modern"` with ssh-audit, and
  runs OpenSSF Scorecard weekly; all actions are pinned by commit SHA.
- Documents: [threat model](docs/security/threat-model.md),
  [hardening guide](docs/security/hardening.md), a manual WinSCP checklist,
  and [ADR 0004](docs/adr/0004-limits-extension.md) on
  `limits@openssh.com`.

### Changed

- **BREAKING:** `gosftpd serve` refuses to run as root unless `--allow-root`
  is given.
- A connection keeps the user name of its first authentication request, as
  sshd does; attempts with another name are refused.
- `auth.success` has `key_fp` only for public-key logins.
- Uploads are refused while the mount's filesystem has less than 1 GiB free
  (`min_free_space`; `"0"` turns the check off).
- `fs.rename` for a posix-rename that replaced its target under
  `on_conflict = "overwrite"` reports `conflict = "overwritten"` instead of
  `"none"`.
- Names starting with `.gosftpd-` (in any case) are reserved: hidden from
  listings and refused in paths.
- **BREAKING:** `rename_template` must contain `{n}` exactly once and be
  valid UTF-8 of at most 64 bytes, so that copy names always fit 255 bytes;
  `config validate` names a template that does not.

### Fixed

- A client that disconnected right after logging in left no `auth.success`
  and `conn.close` events.
- A client that sent requests with a guessed handle while an OPEN was in
  progress raced with the OPEN inside `pkg/sftp`, which could crash the
  server; gosftpd now passes an OPEN on only after the earlier requests are
  answered, and requests with a handle only after the OPEN is (found by
  fuzzing).
- Copy names under `on_conflict = "rename"` could exceed 255 bytes for
  names with a very long extension; a shortened name could equal the
  original.
- A configuration file whose first line ended inside an escape sequence
  (`a = "C:\`) made `serve` and `config validate` panic instead of
  reporting the error (found by fuzzing).

## [0.2.0] - 2026-10-09

### Added

- Configuration file (TOML, `config_version = 1`): found via `--config`,
  `$GOSFTPD_CONFIG`, `./gosftpd.toml`, `/etc/gosftpd/config.toml` or the user
  configuration directory. Unknown keys are an error; every problem is
  reported at once with its key path. `include` merges `[users.NAME]` tables
  from other files.
- Multiple users (`[users.NAME]`): inline `authorized_keys` and
  `authorized_keys_file`, `allow_from`, `expires`, `disabled`.
- Per-mount permissions: presets `read`, `upload`, `readwrite`, `full` or
  flags (`list`, `read`, `write`, `overwrite`, `delete`, `rename`, `mkdir`,
  `rmdir`, `setstat`). Uploaders may rename and set times on files they
  created in the same session (WinSCP `.filepart`, rclone `.partial`).
- Per-user home directories: a mount path ending in `{user}`. A home that is
  a symlink or not a directory makes the mount unavailable (audited as
  `fs.denied` with `reason=home_not_dir`).
- Mount options: `create`, `read_only`, `on_conflict`, `rename_template`,
  `max_rename_attempts`, `compound_extensions`, `setstat_mode`, `umask`,
  `require_mountpoint`; `[defaults]` for all mounts and `flatten`.
- Server options: several `listen` addresses, `host_keys` with
  `host_key_auto_generate`, `handshake_timeout`, `shutdown_timeout`;
  `[limits]` `max_sessions_per_conn`, `max_open_handles`, `max_auth_tries`.
- Commands: `init`, `config validate [--check-fs]`, `config show`,
  `config example [--full]`, `user add`, `user list`, `hostkey generate`,
  `completion`.
- Startup checks like sshd's StrictModes: configuration, `authorized_keys`
  and host key files must not be writable by group or others and must
  belong to root or to the user running gosftpd.
- Resumable uploads (OpenSSH `reput`, paramiko mode `a`, Cyberduck) with an
  append-only guard: the bytes a file had when it was opened cannot be
  changed or truncated (`resume = "append-only"`, the default, or `"off"`).
  With `on_conflict = "overwrite"` and the `overwrite` permission a resume
  without `APPEND` is a plain write; with `APPEND` the old end is always
  kept (offsets are used as sent, so a client that appends at offset 0 gets
  "existing data is immutable"). `fs.upload` records `start_offset`; a
  refused write is audited as `fs.denied` and the upload as `denied`.
  After a renamed `put`, a `reput` of the same name continues the copy.
- A file that an upload has open cannot be opened for writing in place by
  another upload (overwrite or resume) until it is closed: "file is busy".
- `stat_redirect` (default on): after an upload or rename went to a new name
  under the rename policy, STAT, LSTAT and SETSTAT of the requested name by
  the same user answer for the new one for 60 seconds, in all of the user's
  connections, so paramiko `put(confirm=True)` and rclone's size check work
  and never touch the original.
- Uploaders may rename and set times on files they created with only the
  `write` permission in any of their connections (rclone uploads on one
  connection and moves the file on another), for an hour after their last
  change and only while nobody else changed the file.
- `statvfs@openssh.com` (`df` in sftp) on Linux, macOS and FreeBSD; mounts
  the user cannot change are reported read-only.
- Listings show a virtual owner (uid/gid 1000, the user's own name in
  `ls -l`) instead of host accounts.
- `symlinks = "deny"` refuses paths through existing symlinks and hides them
  from listings; the default `"inside-only"` follows links that stay inside
  the mount.
- `[audit]` `events` selects categories (`conn`, `auth`, `session`,
  `transfer`, `modify`, `denied`, opt-in `list` and `stat`; `server` is
  always on) and `on_error = "fail-open"` keeps serving when the audit log
  cannot be written. The format is pinned by a schema test.
- Release binaries for Linux and macOS (amd64, arm64) with `checksums.txt`,
  built by GoReleaser when a release is published.
- Interop tests with OpenSSH 10.6p1, paramiko 5.0.0, rclone v1.75.0 and lftp
  in CI.
- Documentation: `docs/quickstart.md`, `configuration.md` (every key),
  `audit-log.md`, `security.md`, `interop.md`, `release-checklist.md`.

### Changed

- New files are created with mode `0666 &^ umask` and directories with
  `0777 &^ umask`; the default `umask` is `0027` (was a fixed 0644/0755).
- `serve` without `--dir` now reads a configuration file instead of failing.
  `--authorized-keys`, `--user` and `--state-dir` only apply with `--dir`.

## [0.1.0-alpha] - 2026-10-08

### Added

- `gosftpd serve`: serves one or more directories over SFTP with public-key
  authentication from an `authorized_keys` file; every mount is confined with
  `os.Root`; shell, exec, forwarding, symlink and hard-link creation are
  refused.
- Upload conflict policy `--on-conflict rename|reject|overwrite` (default
  `rename`: the upload goes to `name (1).ext` and the original is untouched).
- JSON audit log (`--audit-output`), fail-closed when it cannot be written.
- Host key generation on first start; `gosftpd hostkey show`.
- Graceful shutdown on SIGINT/SIGTERM; SIGHUP is ignored.
- Interop tests with OpenSSH `sftp`, `scp` and `ssh` in CI.
- `gosftpd version [--json]`.
- CI: lint, tests on Linux/macOS/Windows with Go 1.26 and 1.27, minimum Go
  version build, govulncheck; Dependabot.
- Project roadmap (`ROADMAP.md`), task tracker (`TASKS.md`), ADRs in `docs/adr/`.

### Changed

- **BREAKING:** the project was restarted from scratch. Module path is now
  `github.com/o-kolomoiets/go-sftp-server`, the binary is `gosftpd`.
- Relicensed from GPL-3.0 to Apache-2.0 as of this release; earlier commits
  remain available under GPL-3.0.

### Removed

- The non-functional 2023 skeleton (`main.go`, `cmd/server`, `pkg/`).
- The JSON configuration promised by the old README; configuration will use TOML.

[Unreleased]: https://github.com/o-kolomoiets/go-sftp-server/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/o-kolomoiets/go-sftp-server/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/o-kolomoiets/go-sftp-server/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/o-kolomoiets/go-sftp-server/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/o-kolomoiets/go-sftp-server/compare/v0.1.0-alpha...v0.2.0
[0.1.0-alpha]: https://github.com/o-kolomoiets/go-sftp-server/releases/tag/v0.1.0-alpha
