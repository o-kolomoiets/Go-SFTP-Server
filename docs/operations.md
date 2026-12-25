# Operations

Everyday tasks for a gosftpd service: reload, stop and restart, find out why
somebody cannot log in, change the host key, rotate the logs, back up and
restore, upgrade; what to do about a disk mounted on a mount directory, a disk
that does not answer and an internal error; and how to set the memory the
garbage collector may use. Two more are on other pages: [adding and changing
users](install.md#add-users), and [who uploaded what](audit-log.md#read-it).

The commands assume the layout of the packages and of the archive install
([install.md](install.md)): the unit `gosftpd.service`, the configuration in
`/etc/gosftpd`, the host keys in `/var/lib/gosftpd`, the audit log in
`/var/log/gosftpd` and the data in `/srv/sftp`. Under another supervisor, `kill
-HUP` and `kill -TERM` to the gosftpd process do what `systemctl reload` and
`systemctl stop` do; in Docker, `docker kill -s HUP` and `docker stop`.

## Reload

Check the file as the service user, reload, and read the result:

```sh
sudo runuser -u gosftpd -- gosftpd config validate --check-fs --config /etc/gosftpd/config.toml
sudo systemctl reload gosftpd
systemctl status gosftpd
```

`systemctl reload` sends SIGHUP and, with the shipped unit
(`Type=notify-reload`), waits until gosftpd has finished; with the drop-in
for [systemd before 253](install.md#systemd-before-253) it can return
earlier. gosftpd reopens the audit log first, then reads and checks the
same configuration file again, and switches only if it is valid. New logins
get the new configuration; open connections keep the one they logged in
under. What a reload changes, and what it does not, is in
[configuration.md](configuration.md#what-a-reload-does). A reload never runs a new
binary: that takes a restart ([Upgrades](#upgrades)).

Check first: a reload that fails changes nothing (but see [Internal
errors](#internal-errors)), and says so only in the places below.
`config validate --check-fs`, run as the user that runs gosftpd, is stricter
about mounts than a reload: a mount that fails its checks (a directory that
is missing or that this user may not open, a disk that is not mounted under
`require_mountpoint`, one [that does not
answer](#a-disk-that-does-not-answer)) is an error there, while a reload
serves without that mount until a later reload finds it usable. A directory
that is served already and that gosftpd may no longer open stays, and users
are refused in it until its permissions allow it again.

Add gosftpd's user to a group, for example to let it into a directory, and
the check says OK, but a reload still says `permission denied`: a running
process keeps the groups that it started with. That takes a restart.

`systemctl reload` succeeds even when the reload failed
([install.md](install.md#the-result-of-a-reload)). The `Status:` line of
`systemctl status gosftpd` says what happened:

| Status | What to do |
|---|---|
| `configuration reloaded` | The new configuration is in use. Look for warnings all the same (`journalctl -u gosftpd -n 20`): a mount whose directory cannot be used, a missing or unsafe key or CA file, a host key or hook that cannot be used and an audit log that cannot be reopened do not fail a reload, and are not named here. |
| `configuration reloaded; restart needed for: KEYS` | The reload worked, but the settings named did not take effect. A restart-only setting keeps its running value: restart when it suits you ([Stop and restart](#stop-restart-and-interrupted-uploads)). Under Landlock a mount, a hook, the audit log, or the keys or CAs of a file named there can instead be left out until the restart, so that a mount is unavailable or users cannot log in (the list below): then restart soon. |
| `configuration reload failed, see the log` | Nothing changed. `journalctl -u gosftpd -n 20` has the reason in the line "configuration reload failed; the running configuration stays". Fix the file, check it and reload again. If the line says "failed half way", see [Internal errors](#internal-errors). |

The status line names at most five settings, then "and N more; see the
log". The journal has a warning for each one, and the audit event
`server.reload` lists them all in `restart_required`:

```sh
sudo grep '"event":"server.reload"' /var/log/gosftpd/audit.jsonl | tail -n 1
```

**No metric says that a restart is needed.**
`gosftpd_config_last_reload_successful` is 1 after such a reload. Watch the
status line, the journal or `restart_required` in the audit log. Under
Landlock two cases also show in the metrics: a mount left out
(`gosftpd_mounts_unavailable`) and an exec hook left out
(`gosftpd_hooks_not_updated`); see [metrics.md](metrics.md#queries-and-alerts).

These keys can appear in `restart_required`:

- the restart-only settings: `server.listen`,
  `server.host_key_auto_generate`, `server.crypto_policy`,
  `server.landlock`, `metrics.listen`, `log.format`, `audit.events` and
  `audit.on_error`;
- under Landlock (the default on Linux), what the ruleset applied at start
  does not cover ([configuration.md](configuration.md#landlock)):
  - `mounts.NAME.path`: a new or moved mount, or a mount directory that was
    recreated or had a disk mounted on it since the start. The mount is
    unavailable until the restart
    ([A disk mounted on a mount directory](#a-disk-mounted-on-a-mount-directory));
  - `mounts.NAME.read_only` and `mounts.NAME.create`: the mount keeps its
    running value;
  - `audit.output`: a new audit output is not used and the running one
    stays; or the audit log was rotated by rename next to other files
    ([Log rotation](#log-rotation)), and writing it fails until the
    restart;
  - `hooks`: an exec hook that the reload added is left out;
  - `server.host_keys`, `users.NAME.authorized_keys_file`,
    `auth.trusted_user_ca_keys_file`, `hooks[N].webhook.secret_file` or
    `--authorized-keys`: a file in a shared directory was replaced by
    rename, and the reload treats it as an unreadable file. For a current
    host key, all the running host keys stay. A `.next` or `.old` key or
    a `-cert.pub` file is left out instead, and the reload uses the rest
    of the new host keys: a key left out is not announced, and a current
    key whose certificate is left out is served without it. The keys of
    an authorized_keys file are not used: its users cannot log in with
    them, and with `--authorized-keys` nobody can. The CAs of
    `auth.trusted_user_ca_keys_file` are not trusted, so the certificates
    they signed are refused. A webhook keeps its running secret, and one
    that the reload added is left out.

**In Docker**, check the file in the container, signal the container and
read the result in its log; the configuration must be in a mounted
directory, not a mounted file ([install.md](install.md#docker)):

```sh
docker exec gosftpd gosftpd config validate --check-fs
docker kill -s HUP gosftpd
docker logs --tail 5 gosftpd 2>&1 | grep 'configuration reload'
```

The log says `configuration reloaded` or `configuration reload failed; the
running configuration stays`, next to the audit event `server.reload`
(with `audit.output = "stdout"`, as in the Quickstart). In atmoz mode and
with `serve --ephemeral` a SIGHUP is logged ("SIGHUP ignored") and changes
nothing. Atmoz mode reads its users, keys and directories once, at start,
so a change takes a restart (`docker restart`).

Docker takes the signal of a reload for a stop by hand, and may then leave the
container down after a crash or a reboot, even with a restart policy.
`--restart always --stop-signal SIGTERM` prevents that
([install.md](install.md#restart-policy)).

## Stop, restart and interrupted uploads

```sh
sudo systemctl stop gosftpd      # or: sudo systemctl restart gosftpd
```

On SIGTERM gosftpd:

1. closes its listeners: new connections are refused, in a restart until
   the new process listens. `/readyz` answers `stopping`;
2. stops reloading: a SIGHUP from now on does nothing;
3. closes the connections whose client has not logged in yet: it connects
   again, to the new process;
4. lets the others finish for up to `server.shutdown_timeout` (30 s). They
   stay open, also idle ones, and may start new transfers. When the time is
   up it closes the rest, and the journal says "closed connections that did
   not finish in time";
5. gives hooks what is left of that time, at least 5 s
   ([hooks.md](hooks.md#shutdown)), and writes `server.stop`.

So a stop with clients that stay connected takes the whole
`shutdown_timeout`. The unit allows 45 s (`TimeoutStopSec=`); gosftpd asks
systemd for `shutdown_timeout` + 10 s when it stops (`EXTEND_TIMEOUT_USEC`),
so a larger `shutdown_timeout` needs no change to the unit.
`KillMode=mixed` sends SIGTERM to gosftpd only; running exec hooks are
killed once it has exited.

A disk that does not answer can add 11 seconds to that, and one that is
slow to store the uploads that have arrived up to a minute ([A disk that
does not answer](#a-disk-that-does-not-answer)). gosftpd asks systemd for
that time too.

A second SIGTERM ends the wait: gosftpd closes the connections at once, as
at the end of `shutdown_timeout`, ends running hooks and writes
`server.stop`. A third one, or systemd's SIGKILL when the stop takes too
long, ends it as it is: then there is no `server.stop` event, and no
`fs.upload` event for the transfers that were running.

What an interrupted upload leaves:

| Upload | Closed at the end of the drain, or by a second SIGTERM | Ended by a third SIGTERM or a SIGKILL |
|---|---|---|
| Written in place (the default) | The data received so far, under the name the upload got; `fs.upload` with `result` `aborted` and `bytes`. | The same data, without an `fs.upload` event. |
| Through a temporary file (`atomic_uploads`, a conflict under `on_conflict = "version"`) | Nothing: the temporary file is removed, and the name keeps what it had. | A hidden `.gosftpd-*.part` file. gosftpd removes it once it is 24 hours old; it looks at start and every 6 hours. |

gosftpd looks only in the mounts that are writable now: it leaves
`read_only` mounts alone (under Landlock, one that was read-only at start
has no right to remove files there anyway), and a mount taken out of the
configuration is not known any more. After either change, remove the
mount's leftovers yourself, those not written for a day (an upload that
was open at the change may still be writing). `DIR` is the mount's
directory; for a `{user}` mount, the directory that holds the users'
directories; under Docker, the volume's directory on the host:

```sh
sudo find DIR -type f -name '.gosftpd-*.part' -mmin +1440 -delete
```

The audit log records a connection closed at the end of the drain as
`conn.close` with `result` `ok`. The aborted uploads, with the file each
one wrote (`final_path`; nothing is left under it when the upload went
through a temporary file), are:

```sh
sudo grep '"event":"fs.upload"' /var/log/gosftpd/audit.jsonl | grep '"result":"aborted"'
```

**Resuming.** A client continues an upload with OpenSSH `reput`, paramiko's
append mode, or by itself, as WinSCP does when it has connected again. That
only adds the rest: the bytes the file has cannot change. With `resume = "own"`, the default, users can continue their
own unfinished uploads and no other file, at any time and also after a
restart ([configuration.md](configuration.md#resuming-uploads)). An upload
that the client cancelled (Ctrl-C in `sftp`) looks finished to a server: its
user can continue it for an hour, but not after a restart.

After a SIGKILL or a crash of gosftpd, a file has what the client sent first,
and an upload goes on from there. One that the client sent in a single write
(OpenSSH: up to 255 KiB) has to be sent again.

After a power cut or a crash of the system, more can be missing:

- a part of the file may be missing near its end. gosftpd cuts the file in
  front of that when the upload goes on. PuTTY and FileZilla notice and go on
  from there. With OpenSSH the first `reput` fails (`Failure`; the audit log
  has the reason, "the end of this unfinished upload was damaged and is cut
  off now; resume it again"), and the second goes on from where the file is
  whole. WinSCP needs a second attempt, too;
- a file may have its full size and still miss such a part. gosftpd finds
  that out when a client opens the file to go on with it, as WinSCP does, or
  renames it, as programs do that upload under a temporary name: it cuts the
  file and refuses the request with the same reason. OpenSSH does neither
  ("destination file same size or larger"): send the file again with `put`.

So compare the checksum of the finished file with the original's then: the
disk may have lost more than gosftpd can find.

To list the unfinished uploads of a mount (`getfattr` is in the package
`attr`):

```sh
sudo getfattr -R --absolute-names -n user.gosftpd.unfinished DIR 2>/dev/null
```

The value ends with the user, or with the space in front of it when somebody
was writing over a file that is not their own. It begins with the size at which
the upload broke off or, for one that still runs or that a crash ended, with the
time when it was last marked. After a crash those are the files to look at. With
`;no-resume` in it, the file is not whole and nobody may continue it: its user
has sent it again since, or bytes are missing in the middle.

A resume continues the file that has the requested name now. When there was
a file of that name before, also an earlier piece of the same user, the
interrupted upload wrote another one, and the resume is refused ("only your
own unfinished uploads can be resumed"):

- under `on_conflict = "rename"` the upload went to a copy such as
  `report (1).pdf`. For 60 seconds after it ended, a resume by the same
  user goes to the copy (the stat redirect,
  [configuration.md](configuration.md#upload-conflicts)); if the upload
  wrote nothing, its empty copy is removed and `reput` fails ("No such
  file") for those 60 seconds. After that, or after a restart, the user
  names the copy: `reput report.pdf "report (1).pdf"`;
- under `on_conflict = "version"` the upload was written to a temporary
  file, which is gone: the user uploads the file again (`put`, not
  `reput`).

With `resume = "append-only"` nothing stops such a resume: the old file
keeps its bytes, but grows by the end of the new one. Where a partial file
must never appear under a name, set `atomic_uploads = true`: an interrupted
upload leaves nothing, and a resume is refused ("resume is disabled"), so
the client uploads the whole file again.

After a crash or a failure, systemd restarts gosftpd, but not after exit
status 2, a configuration or file system error
([install.md](install.md#stop-and-restart)).

## Somebody cannot log in

The audit log says who tried, from where, and often why not:

```sh
sudo grep -E '"event":"(auth.failure|auth.ban|conn.reject)"' /var/log/gosftpd/audit.jsonl | tail
```

- **`auth.failure` with a `reason`:** the key or the password is right, but
  the user is `disabled` or `expired`, for example, or may not log in from
  that `address`. [audit-log.md](audit-log.md#refused-logins) has the others.
- **`auth.failure` without one:** the name, the key or the password is wrong.
- **`auth.ban`, then `conn.reject` with the reason `banned`:** the address is
  locked out. After 10 failed logins within 10 minutes gosftpd refuses it for
  30 minutes ([`[auth.ban]`](configuration.md#authban)); the client says only
  `Connection closed` or `Connection reset`.
- **Nothing:** the connection did not get as far as a login. Usually the
  address, the port or a firewall is wrong; an old client may have no
  algorithm in common with gosftpd, which the operational log shows with
  `log.level = "debug"`.

A ban ends by itself. To let the address in sooner, add it to those that are
never banned, and [reload](#reload):

```toml
[auth.ban]
exempt = ["127.0.0.0/8", "::1/128", "192.0.2.2"]   # the first two are the default
```

Take it out again when the 30 minutes are over: before that, the ban would be
back. A restart lifts every ban.

## Change the host key

`gosftpd hostkey rotate` does it in steps, so that OpenSSH clients learn the
new key before the old one goes and nobody sees a warning.
[Rotation](configuration.md#rotation) has the steps, what other clients do,
and what is different when somebody else may have the old key.

## Log rotation

**The operational log** goes to stderr, under systemd to the journal:
`journalctl -u gosftpd`. journald rotates it by its own limits
(`SystemMaxUse=`, `MaxRetentionSec=` in `journald.conf`). `log.level`
changes with a reload; `log.format` needs a restart.

**The audit log** with `audit.output = "stdout"` goes to the journal as
well, one JSON line per event:

```sh
journalctl -u gosftpd -o cat | grep '"msg":"audit"'
```

In a file, as in the packaged layout, rotate it with logrotate and reload
gosftpd in `postrotate`; the configuration is in
[audit-log.md](audit-log.md#rotation). Three details matter:

- `create 0600 gosftpd gosftpd`: gosftpd must be able to open the new
  file. With another owner every write fails until the file is fixed, and
  with `on_error = "fail-closed"` gosftpd refuses new connections and
  changes meanwhile.
- `delaycompress`: the newest rotated file is compressed only at the next
  rotation. Keep it with the drop-in for systemd before 253, where
  `systemctl reload` can return before gosftpd has reopened the file: lines
  written in between go to `audit.jsonl.1`.
- Under Landlock, rotation by rename needs a directory that holds nothing
  but the audit log and its rotated copies, as `/var/log/gosftpd` does.
  Elsewhere use `copytruncate`, or every rotation needs a restart.

## Backups and restore

Back up, with owners and modes:

| Path | What it holds |
|---|---|
| `/etc/gosftpd` | `config.toml` (root:gosftpd, 0640) and `users.d/`, and the CA file, revocation list and webhook secret files if you keep them there. |
| `/var/lib/gosftpd` | The host keys (0600, owned by gosftpd) with their `.pub`, `.next`, `.old` and `-cert.pub` files. Without them gosftpd generates a new key at start (`host_key_auto_generate`), and every client warns "REMOTE HOST IDENTIFICATION HAS CHANGED". |
| `/var/log/gosftpd` | The audit log and its rotated copies. |
| `/srv/sftp` | The data, with each mount's `.versions` directory. Leave out `.gosftpd-*.part` files: they are uploads in progress. |
| `/etc/systemd/system/gosftpd.service.d/`, `/etc/tmpfiles.d/gosftpd*.conf`, `/etc/logrotate.d/` | Your drop-ins, tmpfiles overrides and logrotate file. |
| Exec hook programs | The scripts your `[[hooks]]` run, such as `/usr/local/bin/archive-upload`. |

Bans, the stat redirects of `on_conflict = "rename"`, the record of what
each user uploaded in the last hour, and what a [temporary
name](configuration.md#temporary-names) stands for live in memory; a restart
clears them, and no backup holds them.

To restore, stop gosftpd, restore the files, then check them as the
service user before you start it:

```sh
sudo systemctl stop gosftpd
# restore the paths above, as root, with owners and modes
sudo runuser -u gosftpd -- gosftpd config validate --check-fs --config /etc/gosftpd/config.toml
sudo runuser -u gosftpd -- gosftpd hostkey show --config /etc/gosftpd/config.toml
sudo systemctl start gosftpd
```

Compare the fingerprints that `hostkey show` prints with those your
clients know. gosftpd refuses files that are unsafe, as sshd's
`StrictModes` does ([configuration.md](configuration.md#file-permissions)),
with errors such as:

- `writable by group or others (mode 0664); fix with: chmod go-w PATH`;
- `owned by uid 998; it must belong to root or to the user running gosftpd
  (uid 997)`;
- for a host key, `permissions 0640 are too open; fix with: chmod 600 PATH`.

On a new host, `systemd-sysusers` may give the user gosftpd another uid.
tar and rsync, run as root, restore owners by name unless told to keep the
numbers (`--numeric-owner`, `--numeric-ids`). When the numbers were kept,
give the files back to gosftpd. OLD_UID and OLD_GID are the uid and gid
gosftpd had on the old host. Read them in `/etc/gosftpd`, which keeps
the owners of the restore: OLD_GID is the group of `config.toml`, and
OLD_UID the owner of a file there that is not root's (if there is none,
leave out the `-uid` line). Not in `/var/lib/gosftpd` or
`/var/log/gosftpd`: their owners may have changed already, because
systemd gives these directories to the new uid and gid whenever the unit
starts, also when gosftpd then fails (`StateDirectory=`,
`LogsDirectory=`), and the tmpfiles line of `/var/log/gosftpd` does so at
boot.

```sh
sudo find /etc/gosftpd \( ! -uid 0 -o ! -gid 0 \) -printf '%U %G %p\n'
sudo chown -R gosftpd:gosftpd /var/lib/gosftpd /var/log/gosftpd /srv/sftp
sudo chgrp -R gosftpd /etc/gosftpd/config.toml /etc/gosftpd/users.d
sudo find /etc/gosftpd -uid OLD_UID -exec chown gosftpd {} +
sudo find /etc/gosftpd -gid OLD_GID -exec chgrp gosftpd {} +
```

The `find` lines give gosftpd back its other files in `/etc/gosftpd`,
such as a webhook `secret_file` ([hooks.md](hooks.md#webhook)). Do the
same for files the configuration names elsewhere, such as an
`authorized_keys_file`.

Under Landlock, leave nothing else in `/etc/gosftpd` and `/var/lib/gosftpd`,
such as an archive or a copy of the old configuration under another name:
a file the configuration does not name makes the directory shared, and a
reload then cannot read files that were replaced by rename, such as a
`users.d` file that `user add --write` wrote
([configuration.md](configuration.md#landlock)). The start warns about it.

A restore sets the change time (ctime) of every file to the time of the
restore. Retention by ctime ([recipes/retention.md](recipes/retention.md))
then counts restored files as new.

## Upgrades

Read the [CHANGELOG](../CHANGELOG.md) of every version since yours first:
the introduction of each version, which names the changes that need
attention, its Upgrading section and the entries marked **BREAKING:**.
What a version may change is in [compatibility.md](compatibility.md).
Coming from the Quickstart or the interim unit of v0.3, take the steps in
[install.md](install.md#upgrade-from-the-quickstart-or-the-interim-unit)
too.

Installing a new binary, from a package or an archive, does not change
the running process, and neither does a reload: the new version runs once
you restart gosftpd, at a time you choose. The restart
waits for open connections as a [stop](#stop-restart-and-interrupted-uploads)
does. Check the configuration with the new binary first: a version that
refuses it exits 2 at the restart, which systemd does not retry. Then
check the version that runs: `gosftpd_build_info{version}` with the admin
listener, or the `version` of the newest `server.start` event:

```sh
sudo grep '"event":"server.start"' /var/log/gosftpd/audit.jsonl | tail -n 1
```

Your drop-ins in `/etc/systemd/system/gosftpd.service.d/` stay. After an
upgrade of the operating system, the drop-in for
[systemd before 253](install.md#systemd-before-253) may no longer fit: run
the probe again, or reinstall the package, which runs it.

### With a package

Download and [verify](install.md#verify-a-release) the new package and
install it as the first one ([install.md](install.md#packages)): `sudo apt
install ./gosftpd_X.Y.Z_linux_amd64.deb`, `sudo dnf install
./gosftpd_X.Y.Z_linux_amd64.rpm` or `sudo pacman -U
./gosftpd_X.Y.Z_linux_amd64.pkg.tar.zst`. Then check the configuration
with the new binary, and restart:

```sh
sudo runuser -u gosftpd -- gosftpd config validate --check-fs
sudo systemctl restart gosftpd
```

Until the restart the old process keeps serving, with the old binary. The
package scripts never restart gosftpd, and on Ubuntu the deb keeps
needrestart from doing it ([below](#needrestart-on-ubuntu)). Whether a
restart is due shows in the process's binary: this prints
`/usr/bin/gosftpd (deleted)` until the restart.

```sh
sudo readlink /proc/"$(systemctl show -p MainPID --value gosftpd)"/exe
```

An upgrade keeps an edited `config.toml`. When the package's own
`config.toml` changed too, dpkg asks which to keep, and without a terminal
it fails: pass `-o Dpkg::Options::=--force-confold` to keep yours (the
package's goes to `config.toml.dpkg-dist`) or `--force-confnew` to take the
package's (yours goes to `config.toml.dpkg-old`); rpm and pacman keep yours
and write `.rpmnew` or `.pacnew`. Merge them as in
[Leftover configuration files](#leftover-configuration-files). rpm and
pacman also put back some owners and modes; see
[install.md](install.md#upgrades-and-removal).

### From the archive

Download and check the archive as for an
[install](install.md#install-from-the-archive). Then put the new binary next
to the old one, check the configuration with it, and replace the old one:

```sh
sudo install -m 0755 gosftpd /usr/bin/gosftpd.new
sudo runuser -u gosftpd -- /usr/bin/gosftpd.new config validate --check-fs --config /etc/gosftpd/config.toml
sudo mv /usr/bin/gosftpd.new /usr/bin/gosftpd
```

Use `install` or `mv`, not `cp`: `cp` onto the binary of the running
process fails with "Text file busy". The running process keeps the old
binary until it is restarted; a reload does not change it.

Install the unit, sysusers and tmpfiles files from the archive again, as
in [Install from the archive](install.md#install-from-the-archive), but not
`config.toml`. Then restart:

```sh
sudo systemctl daemon-reload
sudo systemctl restart gosftpd
```

### needrestart on Ubuntu

An Ubuntu server has needrestart (`ubuntu-server` recommends it). After
every apt run that installed or upgraded a package, the daily runs of
unattended-upgrades included, it restarts the services whose process runs
a replaced binary. The deb ships `/etc/needrestart/conf.d/gosftpd.conf`,
which keeps it from restarting gosftpd: after an upgrade gosftpd waits for
your restart, as it does with rpm and Arch. To let needrestart restart it,
delete or edit that file; it is a configuration file of the package, so an
upgrade keeps your choice.

An archive install has no such file. Once you replaced `/usr/bin/gosftpd`,
the next apt run, which unattended-upgrades may start at any time,
restarts gosftpd unless you have. Restart right after the upgrade, as
above, or install the file yourself:

```sh
echo '$nrconf{override_rc}{qr(^gosftpd\.service$)} = 0;' | sudo tee /etc/needrestart/conf.d/gosftpd.conf
```

### Leftover configuration files

When a package manager keeps your `config.toml`, it leaves the other
version next to it in `/etc/gosftpd`:

| File | Left by | Holds |
|---|---|---|
| `config.toml.dpkg-dist` | dpkg, when you keep your edited file (`N`, `--force-confold`) | the package's new configuration |
| `config.toml.dpkg-old` | dpkg, when you take the package's (`Y`, `--force-confnew`) | your previous configuration |
| `config.toml.rpmnew` | rpm, on an upgrade, or an install over an edited file | the package's new configuration |
| `config.toml.pacnew` | pacman, likewise | the package's new configuration |
| `config.toml.rpmsave`, `config.toml.pacsave` | rpm and pacman, when they remove the package and your edited file | your configuration |

gosftpd never reads them, and under Landlock they do no harm: their names
begin with `config.toml`, so `/etc/gosftpd` stays a directory of
gosftpd's own ([configuration.md](configuration.md#landlock)). Merge what
you need into `config.toml`, check it, reload, and delete the leftover:

```sh
sudo diff -u /etc/gosftpd/config.toml /etc/gosftpd/config.toml.dpkg-dist
sudoedit /etc/gosftpd/config.toml
sudo runuser -u gosftpd -- gosftpd config validate --check-fs --config /etc/gosftpd/config.toml
sudo systemctl reload gosftpd
sudo rm /etc/gosftpd/config.toml.dpkg-dist
```

A `.rpmsave` or `.pacsave` is your configuration from before a removal:
after a new install, move it over the packaged `config.toml` before the
service starts ([install.md](install.md#upgrades-and-removal)).

### Downgrades

Downgrades are not tested. An older version refuses settings it does not
know ("unknown key"), with exit status 2, so keep a copy of the
configuration it accepts. v0.3 does not notify systemd and ignores SIGHUP:
the packaged unit (`Type=notify-reload`) waits for its start until the
start times out.

## A disk mounted on a mount directory

gosftpd opens each mount's directory once, at start, and keeps it open. If
a disk (or NFS) is mounted on that directory later, gosftpd still serves
the directory below the mount point: uploads land there, hidden on the
host behind the new disk. The same holds for a disk mounted above it, on
`/srv/sftp`: the mount's path then names a directory on the new disk. Mount
data disks before gosftpd starts (see Prevention below). When it has
happened:

- **Without Landlock** (`server.landlock = "off"`, exec hooks configured,
  or a kernel without it), a reload opens the new directory for new
  logins: `sudo systemctl reload gosftpd`. Connections that logged in
  before the reload keep the old directory until they end. The reload
  reports `configuration reloaded`, and the log has `mount reopened` with
  the mount's name.
- **Under Landlock**, the kernel ties the mount's rule to the directory
  opened at start, and the new disk is outside it. A reload leaves the
  mount out instead: the status line has `restart needed for:
  mounts.NAME.path`, the journal warns "mounts.NAME.path: PATH: outside the
  Landlock ruleset applied at start; restart gosftpd; the mount is
  unavailable until then", `gosftpd_mounts_unavailable` is 1, and clients
  get errors for that mount. Restart gosftpd: `sudo systemctl restart
  gosftpd`.

A disk mounted on a directory *inside* a mount (`/srv/sftp/inbox/archive`)
is served at once, also under Landlock, without a reload.

Under the packaged unit gosftpd runs in a mount namespace of its own. A
disk mounted on the host while gosftpd runs reaches it (the systemd CI job
checks this on Ubuntu 24.04 with systemd 255), and after a restart gosftpd
always sees it.

**Files written below the mount point** stay on the old file system. A
bind mount of that file system shows them; here it is the root file
system:

```sh
sudo mkdir -p /mnt/rootfs
sudo mount --bind / /mnt/rootfs
sudo ls -lA /mnt/rootfs/srv/sftp/inbox
```

Copy what you need to the new disk with its owner (`sudo cp -a`), remove
it below the mount point, then `sudo umount /mnt/rootfs`.

**Unmounting.** While gosftpd runs, `umount` of a disk it serves fails with
"target is busy", also after a reload: gosftpd holds the directory open.
Stop gosftpd first. Under the packaged unit a manual `umount`
behaves differently; see
[install.md](install.md#a-data-disk-mounted-later).

**Prevention:**

- Order gosftpd after the disk: the unit has `RequiresMountsFor=/srv/sftp`.
  A disk mounted on a mount's own directory, such as `/srv/sftp/inbox`,
  needs a drop-in with `RequiresMountsFor=/srv/sftp/inbox`
  ([recipes/volume-encryption.md](recipes/volume-encryption.md)).
- Set `require_mountpoint = true` on such a mount. Without the disk,
  gosftpd then exits at start with status 2 and "mounts.NAME.require_mountpoint:
  PATH is not a mount point (it is on the same filesystem as its parent);
  is the disk mounted?", and systemd does not restart it
  (`RestartPreventExitStatus=2`). Mount the disk, then `sudo systemctl
  start gosftpd`. The mount's path itself must be the mount point: a disk
  on `/srv/sftp` does not count for `/srv/sftp/inbox`.
- A new disk's root directory belongs to root: give it to gosftpd before
  the start ([install.md](install.md#a-data-disk-mounted-later)).
- On a small disk, mind `min_free_space` (1 GiB by default): with less
  free space, every upload is refused.

## A disk that does not answer

A network disk whose server is gone (NFS with its default `hard` option),
or a disk that fails, does not give an error: every call that looks at it
waits, for minutes or for ever, and nothing can end it. gosftpd does not
let such a disk hold up the rest:

- **Transfers and listings** on it hang until it answers again; other
  sessions go on. A connection that waits for the disk keeps its place in
  `max_connections` and `max_connections_per_ip`, also once its client has
  gone, so a client that tries again and again is refused in the end, for
  every mount. What a client has asked for is carried out when the disk
  answers, also if you have disabled the user meanwhile.
- **A reload** waits 5 seconds for the disks of all mounts together. A
  mount whose disk is silent then keeps the directory it has open and takes
  its new settings, and the log says "mounts.NAME.path: PATH does not answer;
  the mount stays as it was". Under Landlock it gets more rights
  (`read_only = false`, `create = true`) only once the disk answers. One that
  the reload adds or moves to such a disk is left out
  ("mount unavailable"; it counts in `gosftpd_mounts_unavailable`).
  Everything else applies: a user you disable is out, also while the disk
  hangs. Until the disk answers, the checks that need to look at it (that no
  key or configuration file lies in the mount) go by its path alone.
- **When the disk answers**, gosftpd reads its configuration again by
  itself, as after SIGHUP, and looks at the mount: "a disk that did not
  answer does now; reading the configuration again". The `server.reload`
  event of such a reload has `trigger` `disk`. A disk that works but needs
  longer than 5 seconds gets up to 15 from then on.
- **A stop** waits `shutdown_timeout` as always, closes the connections, and
  waits until what they were doing has ended: a slow disk may still be
  storing an upload that has arrived. It does so for a minute at most, and
  not that long when a disk does not answer, unless another one is still
  storing uploads. The connections that are left then have no `session.end`
  or `fs.upload` event, and the log says "closed connections wait for a disk
  that does not answer; stopping without them". The process ends all the
  same, unless the kernel does not let it: a call in an uninterruptible wait
  (state `D` in `ps`) keeps it, also after SIGKILL, until the disk answers.
- **A start** and `config validate --check-fs` wait 30 seconds, then fail
  with "mounts.NAME.path: PATH does not answer: its disk hangs, or the
  server that has it is gone" and exit status 2. To start without the
  disk, take its mount out of the configuration.

This holds for the directories of mounts. gosftpd cannot do without its own
files: keep the configuration, the host keys, the files with keys, CAs and
secrets, and the audit log on a local disk. When one of them is on a disk
that does not answer, a reload waits for it, and so does every later one.
A stop goes on without that reload after 6 seconds ("a reload has not ended,
as it waits for a disk; stopping all the same").

Get the disk back, or give it up:

```sh
sudo umount -f -l PATH
sudo systemctl reload gosftpd
```

`-f` ends what waits for the disk, with an error, on NFS, SMB and FUSE; on
other file systems it goes on waiting until you restart gosftpd. `-l`
detaches the disk although gosftpd has it open. The path then names the
directory below the disk. gosftpd serves that one, unless the mount has
`require_mountpoint = true`; under Landlock it leaves the mount out until a
restart. When the disk is mounted again, restart gosftpd.

## Internal errors

A line that begins with "internal error" in the operational log is a bug in
gosftpd or in a library it uses. It ends as little as possible: usually one
SFTP session, whose client sees "Connection closed" and can connect again, or
one connection. Everybody else goes on, and the message says what ended:

```
level=ERROR msg="internal error in an SFTP session, which ends now; the server goes on" conn_id=... remote_addr=... user=alice session_id=... op=fs.mkdir path=/inbox/new panic="assignment to entry in nil map" at="vfs.(*Session).Mkdir (session.go:430)" stack="..."
```

`stack` comes at most once a minute, so look for the first such line. An
upload that was under way counts as interrupted, and its user can resume it.
A rename, a removal or another change that failed this way may have been
made all the same; the audit log has it with the result `error`.

A reload can fail this way too, with the reason `internal` in the audit log.
Nothing changed then if the log says "configuration reload failed; the
running configuration stays". After "configuration reload failed half way"
some of the new settings may be in use, others not: reload again, and restart
gosftpd if that fails as well.

`gosftpd_panics_total` counts these errors, and there is an alert for them
([metrics.md](metrics.md#queries-and-alerts)). Please report them with the
stack, which has no file contents, passwords or keys:
[SECURITY.md](../SECURITY.md) if a client can cause it at will, an issue
otherwise.

An error that no program can recover from, such as running out of memory,
ends gosftpd. The packaged unit starts it again after two seconds, and Docker
does with the right [restart policy](install.md#restart-policy). A unit of
your own needs
`Environment=GOTRACEBACK=crash` and `LimitCORE=1` for that: without the first
a crash exits with 2, like a wrong configuration, after which
`RestartPreventExitStatus=2` keeps gosftpd stopped; the second prevents a core
dump, which would hold the host keys.

## Memory and the garbage collector

gosftpd is a Go program: the memory it allocates is freed by a garbage
collector. Go's default (`GOGC=100`) collects whenever the heap has doubled
since the last collection, and not before it reaches 4 MiB; a transfer,
with its live heap of 2–3 MiB, allocates that much in a few milliseconds.
At start, gosftpd allocates 8 MiB it never uses, a ballast, which the
collector counts as live heap: it then lets 8 MiB more garbage pile up
between collections ([ADR 0014](adr/0014-gc-ballast.md)). On Linux and
macOS the ballast takes no physical memory (with transparent huge pages
set to `always`, up to 4 MiB of it can); on Windows it is committed
memory, which job and container limits count. The heap metrics
(`go_memstats_heap_alloc_bytes`, `go_memstats_sys_bytes`) include it. On
the benchmarks' machine a 1 GiB upload or download took 10–44% less CPU
time, for 4–11 MiB more memory
([benchmarks.md](benchmarks.md#a-heap-ballast-2026-12-22)).

To change it, set in gosftpd's environment:

- `GOGC`: gosftpd then allocates no ballast and leaves the collector to
  it. `GOGC=100` is Go's default: less memory, more CPU time. A larger
  value collects less often for every size of heap. An empty `GOGC=`
  counts as not set.
- `GOMEMLIMIT`, such as `GOMEMLIMIT=200MiB`: as the heap nears it, the
  collector runs more often, with or without `GOGC`; it counts the
  ballast. It is a soft limit: gosftpd can exceed it, and then spends more
  and more time collecting. In a container, set it below the container's
  memory limit.

With the packaged unit, add a drop-in (`sudo systemctl edit gosftpd`):

```ini
[Service]
Environment=GOGC=100
```

then restart gosftpd (`sudo systemctl restart gosftpd`). With Docker,
`docker run -e GOGC=100 …`.
