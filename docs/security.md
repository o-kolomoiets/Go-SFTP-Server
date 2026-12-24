# Security model

What gosftpd protects, how, and where its protection ends. The
[threat model](security/threat-model.md) maps threats to these controls; the
[hardening guide](security/hardening.md) says how to deploy them; the
[self-assessment](security/self-assessment.md) checks them against the code
and the tests. Report
vulnerabilities as described in [SECURITY.md](../SECURITY.md).

## What a client can do

- **Authenticate** with a public key, an OpenSSH certificate from a trusted
  CA, or a password where `auth.methods` allows it. Unknown users, wrong
  keys or passwords, disabled or expired accounts, revoked keys and
  disallowed addresses all fail the same way (the key of a disabled account
  is not accepted even as a query, so holding a public key or certificate
  reveals nothing), and an unknown user takes as long to refuse as a wrong
  password or a certificate of a known user (its CA signature is verified
  either way). Only the audit log says more
  ([`auth.failure`](audit-log.md#refused-logins)): the name tried, and a `reason`
  when the key or the password was right but the login was refused, as for a
  disabled account.
  Identity flows only through the SSH library's permissions, never through
  state captured during authentication (CVE-2024-45337). They are built
  afresh for a certificate: of its options only `source-address` is
  carried over, so that the SSH library enforces it.
- **Open SFTP sessions**, nothing else: shell, exec, PTY, environment, agent
  and port forwarding requests are refused.
- **Work inside its mounts** with the permissions of its user, see
  [configuration.md](configuration.md#permissions).

## Brute force and floods

- Connections are counted right after accept, before the SSH handshake: at
  most `max_connections` in total, `max_connections_per_ip` per IPv4 address
  or IPv6 /64, and `max_preauth_connections` that have not logged in yet.
  With the defaults (16 per address, 64 before login, 256 in total) one
  source cannot take all pre-authentication slots; `config validate` warns
  when the per-address limit is not below the other two.
- A source with 10 failures within 10 minutes is refused at accept for 30
  minutes (`[auth.ban]`). Every wrong password counts at once, and
  connections the source still has open start no further password checks;
  rejected keys count once per connection, so an SSH agent offering many
  keys does not ban its owner. Holding slots before login without logging
  in counts too, a failure per `handshake_timeout` of it, so a source that
  keeps the slots busy is banned whether its connections wait for the
  timeout or leave before it. An IPv6 /48 is banned after four times as
  many failures from at least four of its /64s. A connection cannot
  switch to another user name after a failed attempt.
  Loopback is exempt by default. The ban list lives in memory and is bounded
  (65 536 sources); a restart clears it.
- The handshake must finish within `handshake_timeout`; a connection without
  SFTP traffic for `idle_timeout` is closed, and so is one that leaves 3
  keepalive requests unanswered.
- A password attempt checks one hash, at most one per available CPU at a
  time, so pre-authentication memory and CPU stay bounded (19 MiB per
  check with the default parameters). Passwords over 1024 bytes are refused
  without hashing. Unknown users are checked against a stand-in of the
  costliest configured hash, and failures wait until that check would have
  finished. With one kind and cost of hash (the default) the response time
  does not show which users exist; with several, parallel attempts can
  still show it (see [configuration.md](configuration.md#usersname)).
- Bans are a soft limit: a burst over many parallel connections can get
  up to about `max_connections_per_ip` more password checks than
  `after_failures` before the ban stops it.
- Behind a load balancer listed in `server.trusted_proxies`, limits, bans
  and `allow_from` apply to the client its PROXY protocol header names, and
  a load balancer is never banned for its clients. A header from any other
  peer ends the connection, so a client cannot choose its own address; but
  whoever can connect from a trusted address can (see
  [What trust means](configuration.md#what-trust-means)).
- Refused connections are logged at most 10 per second.

## Protocol robustness

The SFTP protocol is served by `pkg/sftp`'s request server; gosftpd's
handlers see only parsed requests. The parsers that face clients and
administrators are fuzzed in CI on every change and nightly: path
resolution inside and outside a tree with symlinks, names of conflict
copies, the configuration, `authorized_keys`, atmoz user specs, the desktop
app's folder names, PROXY protocol headers, certificates offered at login,
requests to prove a host key, and a stream of arbitrary SFTP packets against
the real handlers, with the race detector. Fuzzing
found data races in `pkg/sftp` v1.13: a request with a guessed handle that
is processed while an OPEN is in progress races with it, which could crash
the server, and a READ or WRITE sent after the CLOSE of its handle is
served during the CLOSE. gosftpd keeps them apart: an OPEN is passed on
once every earlier request is answered, and a request with a handle once
the latest OPEN or CLOSE is answered. Clients learn handles from the answer
to their OPEN and do not use them after their CLOSE; only a request on
another handle sent right after an OPEN or CLOSE waits for its answer.
`pkg/sftp` also serves READ and WRITE requests with the handle of a
directory in parallel, by listing it, which could crash the server too:
gosftpd lists a directory for one request at a time.

From v0.6.0, a bug that makes gosftpd panic while it serves a client ends
that client's session or connection, not the server
([Internal errors](operations.md#internal-errors)).

## Confinement

Each mount is opened as an `os.Root` at start. Every operation resolves the
client path once (cleaned, at most 4096 bytes and 64 levels, valid UTF-8, no
NUL) and passes only a relative name to the `os.Root`, which refuses `..`,
absolute paths and symlinks leading out of the mount. Clients cannot create
symlinks or hard links. FIFOs, sockets and devices are hidden from listings
and refused for transfers; their type is checked before a file is opened.
No response, listing or error message contains a host path, and listings
show a virtual owner instead of host accounts.

Home mounts (`{user}`) open the user's directory only if it is a real
directory, and check that the opened directory is the one inspected; a
symlink planted in its place, even to another user's home, makes the mount
unavailable.

## Upload integrity

- Uploads never replace an existing file unless the mount's policy is
  `overwrite` and the user has the `overwrite` permission. With `version`
  the replaced file is kept in the versions directory, which clients can
  read but not change, for `versions.max_age` (30 days). Only a user with
  the `overwrite` or `delete` permission can push it out earlier, by saving
  more than `versions.keep` (10) newer versions.
- A resumed upload can only append: the bytes the file had stay as they
  were, except under the policy `overwrite` for a user with the `overwrite`
  permission, who may write anywhere in it.
- Other users can resume only their own unfinished uploads
  ([`resume = "own"`](configuration.md#resuming-uploads)), not append to
  somebody else's file. With `resume = "append-only"`, whoever may upload
  to a mount can append to every file in it, under every policy.
- While an upload has a file open, nobody else can write it in place.
- An aborted upload removes only the empty file it created itself, after
  checking that it is still that file. With `atomic_uploads` (and for
  conflicts under `version`) an upload is written to a hidden temporary
  file and takes its name only when the client closes it; an aborted one
  leaves nothing.
- `max_file_size` (no limit unless you set it) bounds every write by its end
  offset, so sparse writes far past the end are refused.
- `min_free_space` (1 GiB by default) refuses to open files for writing on a
  nearly full filesystem, and refuses further writes of the uploads open
  there once it is (checked after each MiB the uploads on a filesystem write,
  at once for a write that grows a file by a MiB or more, then before every
  write while it is low).

## Limits of the protection

`os.Root` does not protect against everything on the host:

- **Bind mounts and other mounts inside a served directory** are followed.
- **Hard links created on the host** to files outside the mount give access
  to those files. On Linux, `fs.protected_hardlinks = 1` (the default where
  systemd sets it, see `sysctl fs.protected_hardlinks`) stops a local user
  from linking files they do not own, such as gosftpd's configuration or
  host keys; keep it on.
- **Symlinks created by local users**: with `symlinks = "deny"`, paths through
  existing symlinks are refused, but a local user who can create symlinks in
  a served directory may race the check.
- **A directory replaced after start**: a mount keeps the directory it opened.
  If a disk is mounted over the path later, gosftpd keeps writing to the old
  directory until the next reload, which opens the new one for new logins;
  under Landlock the reload leaves the mount unavailable until a restart
  instead ([operations.md](operations.md#a-disk-mounted-on-a-mount-directory)).
  `require_mountpoint = true` refuses to start without the mount.
- **Times** set through SETSTAT act on a path and can, like `chmod` in other
  servers, race with a local user who swaps a file for a symlink. A size
  changes only through the open handle of an upload.

So: run gosftpd as a dedicated unprivileged user, serve directories that only
that user and gosftpd's clients write to, and do not serve trees that contain
mounts or hard links you do not control. Landlock (below) does not change
this: it checks paths, and a hard link or a bind mount inside a mount is a
path inside the mount.

## Landlock

On Linux, once its listeners are bound and the files it needs are open,
gosftpd confines itself with Landlock
([ADR 0011](adr/0011-proxy-systemd-landlock.md)). The process can then open
only its mounts, its configuration and key files, its audit log,
`/proc/self` and the files name resolution reads (`/etc/hosts`,
`/etc/nsswitch.conf`, `/etc/resolv.conf`). A compromised gosftpd cannot read
`/etc/shadow`, the private keys in a user's `~/.ssh` or anything else of
the host, and cannot write outside its mounts and its audit log. The
ruleset cannot be lifted, also not by root.

`server.landlock` chooses ([configuration.md](configuration.md#server)):

- `auto` (the default) applies Landlock where it can be used and logs why
  not elsewhere: no Landlock in the kernel or disabled at boot, a seccomp
  filter that blocks or kills the Landlock calls, a kernel with ABI 1 only
  (it cannot allow renames between directories), exec hooks configured (a
  hook needs the loader, its libraries and whatever it touches), or a mount
  at `/`.
- `required` makes each of these reasons an error at start (exit status 2).
- `off` never applies it, and the log says `landlock: not applied` with
  the reason `server.landlock is "off"`.

Once Landlock can be used, every other failure (a rule that cannot be
added, a ruleset the kernel refuses, a self-check that can still open `/`)
fails the start with exit status 1, in `auto` too: the default never runs
unconfined because of an error. Under systemd, `SystemCallFilter=` must
allow `landlock_create_ruleset`, `landlock_add_rule` and
`landlock_restrict_self`, which are not in `@system-service`; without them
the log says `landlock: not available` with the reason "blocked by a
seccomp filter" (with `SystemCallErrorNumber=`) or "killed by a seccomp
filter" (a filter that kills, such as the interim unit of v0.3), and
`server.start` records `blocked` in both cases. gosftpd tries these calls
in a child process first when a seccomp filter is installed, so a filter
that kills the process instead of refusing the call does not stop the
server.

The log says what happened: `landlock: ABI v5 applied` (with `kernel_abi`),
`landlock: not applied` or `landlock: not available` with a `reason`.
`server.start` in the audit log has `landlock`: `v2` to `v5`, `off`,
`unavailable`, `blocked` (a seccomp filter) or `not_applied`. Alert on
values other than `vN` and `off`. On ABI 2 (Debian 12) Landlock does not
restrict truncating a file by path, and below ABI 5 it does not restrict
`ioctl` on devices. A denied access is an ordinary `permission denied` in
gosftpd's log; on kernels with ABI 7 and the audit subsystem on, the kernel
also writes an `AUDIT_LANDLOCK_ACCESS` record to its audit log, as Landlock
does by default.

### Which files are covered

A Landlock rule on a directory covers its whole tree, while a rule on a
file is lost when the file is replaced by rename (editors, `user add
--write`, logrotate). So a directory gets a rule only when it is dedicated
to gosftpd: it can be listed, and every entry in it is a file the
configuration names (the configuration and included files, key and
certificate files, the audit log), a name derived from one (`config.toml~`,
an editor's swap file, a temporary file of `user add --write` or of
`hostkey rotate`, a host key's `.pub`), an entry of a Kubernetes ConfigMap or
Secret volume, `lost+found` at the root of a file system, or a subdirectory
that is dedicated itself and that an include pattern goes through or that
holds a named file. A `.ssh` directory, `/` and the home directory of the
user running gosftpd are never dedicated. The audit log's directory gets
its write rule only when it holds nothing but the audit log and its rotated
copies, so that no configuration or key file is ever writable.

Elsewhere each file gets a rule of its own, and a warning at start names
it and why its directory is shared. Such a file replaced by rename, or a
symlink to a file outside its directory re-pointed, cannot be read until a
restart. An include directory that does not exist at start and that no
rule covers gets a warning too: the first file added there needs a
restart (`gosftpd init` therefore creates `users.d/`). Keep the
configuration, `users.d` and key files in directories of their own, as the
packaged layout does (`/etc/gosftpd`, `/var/lib/gosftpd`,
`/var/log/gosftpd`; see [configuration.md](configuration.md#landlock)).
`gosftpd config validate --check-fs` prints the same warnings before the
first start (run it as the user that runs gosftpd). Dedication is decided
at start: a file created later in a dedicated directory is readable to
gosftpd, so keep nothing else there.

A mount's rule is added through the directory the mount holds open, so a
mount directory swapped for a symlink before the rules are added cannot
redirect it: the start fails instead.

### Reload

A reload checks what the new configuration uses against the rules applied
at start; it does not compute them again, since a directory may have
become shared or dedicated since. What the rules do not cover needs a
restart, and `server.reload` names its key in `restart_required`
([configuration.md](configuration.md#what-a-reload-does)):

- a new or moved mount outside the rules is unavailable, and so is a mount
  directory recreated, or with a file system mounted on it, since the start
  (gosftpd does not write to the directory below);
- a mount whose new `read_only = false` or `create = true` the rules do not
  allow keeps its running value;
- a new `audit.output` outside the rules keeps the running one; an audit
  log next to other files, rotated by rename, cannot be created again
  ([audit-log.md](audit-log.md#rotation));
- an exec hook added by the reload is left out (with `server.landlock =
  "required"` such a configuration is invalid, and the reload fails);
- a key or CA file the rules do not cover is left out as an unreadable file
  is, a host key keeps the running host keys, and a webhook's
  `secret_file` keeps the running secret (a new hook is left out); an
  include file, the revocation list or the configuration file itself that
  the rules do not cover (in a shared directory, replaced by rename:
  `sed -i`, most editors) fails the reload, without `restart_required`,
  until a restart.

Every permission error on a path the rules do not cover adds "outside the
Landlock ruleset applied at start; restart gosftpd" in the operational log,
also when the configuration file itself is read. Only one in a directory that
gosftpd may not search does not: that is for the directory's permissions to
allow, not for Landlock. An audit log on `stderr`
(`/dev/stderr`) has no rule and is not opened again at reload: the
descriptor opened at start stays. When `/etc/resolv.conf` or `/etc/hosts`
was replaced by rename after the start, webhooks resolve names again only
after a restart; each reload, and each webhook that fails on name
resolution, warns about it ([hooks.md](hooks.md#sandboxes-and-containers)).

### Ephemeral mode

`serve --ephemeral` deletes its client key and its data at exit
([configuration.md](configuration.md#ephemeral-mode)), and removing an
entry is a right of the directory that holds it. So DIR, the directory
that gosftpd created in `$TMPDIR` for the two, gets one rule more than a
`serve`: `remove_file` and `remove_dir` on DIR, and nothing else, so that
the process can neither read DIR nor create or rename anything in it. The
rule is added through DIR as gosftpd holds it open, checked by its device
and inode, so that a DIR swapped for a link cannot redirect it, and the
removal, too, goes through DIR as gosftpd opened it. DIR holds only the
key and `data`, which gets the rule of a mount. DIR itself stays, empty:
removing it would need `remove_dir` on `$TMPDIR`, which would let gosftpd
remove the other empty directories there. `$TMPDIR` must not lie under
`/dev` or `/proc`, which never get a rule.

### What Landlock does not stop

- hard links and bind mounts inside a mount, which reach what they point
  to;
- `stat`, `chmod`, `chown`, `utimes` and `readlink`, which it does not
  check (the race of SETSTAT with a swapped symlink stays);
- a file system mounted on a mount directory after the start: the rule
  stays with the directory below it;
- connecting to Unix sockets, by path (an `ssh-agent`, a session bus in
  zero-configuration mode) or abstract;
- descriptors opened before the ruleset; gosftpd gives up its controlling
  terminal, so that `TIOCSTI` on an inherited terminal cannot type commands
  into the shell that started it. That holds only without `CAP_SYS_ADMIN`:
  as root (`--allow-root`) `TIOCSTI` works on any terminal, so start a
  root `serve` detached from your shell (systemd, or `setsid` with stdin,
  stdout and stderr redirected);
- the network, and signals to processes of the same user;
- files created later in a dedicated directory;
- on ABI 2 (Debian 12) truncating files, and below ABI 5 `ioctl` on
  devices;
- anything while exec hooks are configured: Landlock is not applied then.

## Running as root

`gosftpd serve` refuses to start as root without `--allow-root`. A
confinement bug would then expose the whole host; run it as a dedicated
user that owns only the served directories.

## Files gosftpd trusts

The configuration, included files, host keys (with their next and previous
keys and certificates), `authorized_keys` files, the trusted CA keys and
the revocation list must not be writable by group or others and must belong
to root or to the user running gosftpd, as sshd's `StrictModes` asks (unlike
sshd, gosftpd does not check the directories that hold them: let only root
or gosftpd's user write to those); host keys must be private (`chmod 600`).
None of them may lie inside a mount
clients can write, and the configuration files and host keys inside no mount
at all.

Hook files follow the same rules, stricter: a webhook's `secret_file` and
every file an exec hook runs may lie inside no mount at all; a secret file
must also have no permissions for others and no write for group, and an
exec hook's files are checked again just before each run. Hooks never get
a client's name as an argument or through a shell
([hooks.md](hooks.md)).

In atmoz mode the users file and the key files in
`/home/<user>/.ssh/keys/` are trusted files as well, checked the same way;
the users file, which holds passwords, may lie inside no mount at all.
gosftpd reads them once, at start, before Landlock is applied, and never
again: they get no rule, so that the process cannot read them later, and a
change takes a restart.

## Atmoz mode

atmoz/sftp takes plain-text passwords as arguments and in `SFTP_USERS`,
where whoever can run `docker inspect`, or read the process's command line
or environment, sees them. gosftpd accepts them in
[atmoz mode](configuration.md#atmoz-mode), for a migration, and keeps them
out of everything it writes:

- each plain password from an argument or `SFTP_USERS` gives a warning at
  start that names its source and position (`argument 2`, `SFTP_USERS
  entry 3`) and points to `:e` with a hash of `gosftpd user
  hash-password`, or to keys;
- it is hashed with argon2id at start, and only the hash stays, in memory;
- the errors and warnings about specs never show a password, a hash or a
  spec: they name the source, the position, the user once its name is
  valid, and the field that is wrong (atmoz itself logs every spec). A spec
  given where gosftpd expects a command, such as after `serve`, is reported
  by its position. The fuzz target `FuzzAtmozSpec`, on every change and
  nightly, checks that no error or warning of the parser holds the
  password.

Atmoz mode starts only with specs as arguments or without any
configuration file; `--config` and `$GOSFTPD_CONFIG` stay strict, and in
the image an `/etc/gosftpd` without `config.toml` exits 2, so that a
mistyped path never starts the old users. The default users file, the
directories under `/home/<user>` and the host keys in `/etc/ssh` apply
only in the container image, never on a host, where they would be a
leftover file with plain passwords, real home directories and sshd's own
identity. Hashes of different kinds or costs let the response time tell
which users exist under parallel attempts, as they do with a
configuration file: plain passwords get argon2id with its defaults, so a
bcrypt hash next to them makes two kinds, and gosftpd warns.

## Certificates

gosftpd checks OpenSSH user certificates itself rather than with the SSH
library's checker, which accepts a certificate without principals for every
user and SHA-1 CA signatures ([ADR 0007](adr/0007-user-certificates.md)).
A certificate needs at least one principal that the user allows, a CA
signature with SHA-2 that verifies, a validity period that includes now, and
no critical option but `source-address` (enforced) and an SFTP-only
`force-command`. The revocation list fails closed: a list that cannot be
read or parsed is an error at start and fails a reload. A revoked
certificate revokes its key, as in sshd.

## Host keys

A host key can be replaced without teaching every user to ignore "REMOTE
HOST IDENTIFICATION HAS CHANGED" ([ADR 0008](adr/0008-host-key-rotation.md)):
gosftpd announces a next key to OpenSSH clients after login and proves that
it holds it, and they add it to `known_hosts` before it is used. The
announcement is sent once per connection, only to OpenSSH, and only after
the login is accepted; proofs sign a string bound to the connection, so
they cannot be replayed or used as a signing oracle. This does not help
after a key is compromised: whoever holds the old key can announce a key of
their own. Then retire the old key at once, restart gosftpd, and distribute
the new fingerprint by another channel, with a `@revoked` line for the old key (see
[Rotation](configuration.md#rotation)). Host certificates are checked as
OpenSSH checks them (host type, principals, no critical options, SHA-2 CA
signature) and offered only while valid.

## Cryptography

The default `crypto_policy = "modern"` offers key exchange
`mlkem768x25519-sha256` and `curve25519-sha256`; ciphers ChaCha20-Poly1305,
AES-GCM and AES-CTR; MACs HMAC-SHA2 with encrypt-then-MAC. `compat` adds NIST
curve and SHA-2 Diffie-Hellman key exchange and MACs without
encrypt-then-MAC, for old clients; scanners such as ssh-audit flag those (see
[hardening.md](security/hardening.md#cryptography) for the expected findings;
CI checks that `modern` has none that fail).
SHA-1, CBC and DSA are never offered. Host and user RSA keys sign with SHA-2
only and need at least 2048 bits; CA keys and certified keys
follow the same rules, and CA signatures with SHA-1 (`ssh-rsa`) are refused.
`verify-required` in `authorized_keys` or in a certificate is refused,
because the SSH library does not check the user-verification flag of
security keys.

## Audit

Every login, transfer and change is logged ([audit-log.md](audit-log.md)).
By default the log is fail-closed: while it cannot be written, gosftpd
refuses new connections, uploads and every other change. Sessions already
open can still list and download; the events of that go to the operational
log only.

## The desktop app

`gosftpd-gui` ([gui.md](gui.md)) runs the gosftpd that comes with it, never
another one it finds, and changes the configuration only through its
commands, so everything above applies to what it shares. What the app adds
([ADR 0013](adr/0013-desktop-gui.md#security-model)):

- It runs as the person who opens it, not as a user of its own, and refuses
  to run as root. If a bug in gosftpd let a client out of a shared folder,
  [Landlock](#landlock) would still keep it from that person's other files on
  Linux; on macOS, which has nothing like it here, they would be open to it.
- While it shares, gosftpd listens on every network the computer is on, on
  port 2022 unless the person chose another. The app opens no port of its own
  and links no network library of Qt.
- Passwords go to gosftpd through a pipe, never as an argument, and only
  their argon2id hash is stored. A generated one has 100 random bits; one that
  is typed can be as weak as the person makes it.
- Its directory, with the configuration, the host key and the activity log,
  is readable only by that person.
- The macOS app carries its own copy of Qt, so a fix for Qt needs a new
  release of the app. It is signed ad hoc and not notarized: macOS cannot say
  who made it, the [checks of a release](install.md#verify-a-release) can.

## Releases

From v0.5.0 every release is built by its workflow from the tag, as a
draft that the workflow verifies before it is published: `checksums.txt`,
which lists every archive, package and SBOM, and the image are signed with
keyless cosign, and their build provenance is attested, all under an
identity that names `release.yml` and the tag
([ADR 0012](adr/0012-distribution.md)). From v0.6.0 `digests.txt`, which
names the image's digest, is signed too, and `checksums.txt` also lists the
desktop app's packages, its macOS app and the source of the Qt in it.

The job that signs runs no code generator, unpacks no package of the app and
restores no Actions cache. Two builds of a tag give the same archives and
packages, the app's Linux packages included; its macOS app differs from build
to build, and only the gosftpd in it can be compared.
[install.md](install.md#verify-a-release) gives the commands to verify a
release and to rebuild it; verify the image by its digest, and run that
digest.
