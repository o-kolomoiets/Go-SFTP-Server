<h1 align="center">gosftpd</h1>

<p align="center">
  <strong>Turn a folder into an SFTP drop-box.</strong><br>
  A single Go binary for taking files from partners, devices and backup jobs.<br>
  No root, no system accounts, no database. Clients can't leave the folder,
  uploads don't overwrite by default, and every login, transfer and change lands
  in a JSON audit log.
</p>

<p align="center">
  <a href="https://github.com/o-kolomoiets/go-sftp-server/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/o-kolomoiets/go-sftp-server/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/o-kolomoiets/go-sftp-server/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/o-kolomoiets/go-sftp-server"></a>
  <a href="go.mod"><img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/o-kolomoiets/go-sftp-server"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/o-kolomoiets/Go-SFTP-Server"><img alt="OpenSSF Scorecard" src="https://api.securityscorecards.dev/projects/github.com/o-kolomoiets/Go-SFTP-Server/badge"></a>
</p>

<p align="center">
  <a href="#try-it-in-one-minute">Quick start</a> ·
  <a href="#a-partner-inbox-in-nine-lines">Partner inbox in 9 lines</a> ·
  <a href="#from-your-desktop-without-a-terminal">Desktop app</a> ·
  <a href="https://github.com/o-kolomoiets/go-sftp-server/releases">Releases</a> ·
  <a href="#files-from-strangers-safely">Security</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="#roadmap">Roadmap</a>
</p>

## Try it in one minute

With an SSH key (`ssh-keygen -t ed25519` makes one), as yourself, not root. The
first two lines need Go; without it, put `gosftpd` from a
[release archive](#install) in your `PATH` instead, one binary of 10 to 12 MB
for Linux, macOS or FreeBSD:

```sh
go install github.com/o-kolomoiets/go-sftp-server/cmd/gosftpd@latest   # v0.5.0, needs Go 1.26.9+
export PATH="$PATH:$(go env GOPATH)/bin"                               # where go install puts it
mkdir -p inbox
gosftpd serve --dir ./inbox --authorized-keys ~/.ssh/id_ed25519.pub
```

In a second terminal, upload any file from the directory you are in:

```console
$ sftp -P 2022 "$USER@localhost"
sftp> put report.pdf
```

No config file: your key gets full access to `./inbox`, under any user name,
on port 2022 of every interface (add `--listen 127.0.0.1:2022` to keep it on
this machine). On first start gosftpd creates an ed25519 host key and prints
its fingerprint, which `sftp` shows too when it first connects: if the two
match, you have reached your own server. The
[Quickstart](docs/quickstart.md) goes on from here to a partner who may only
upload. There are [deb, rpm and Arch packages and a Docker image](#install)
too.

No terminal at all? The
[desktop app](#from-your-desktop-without-a-terminal), `gosftpd-gui`, shares
a folder from a window on Linux and macOS. It is new in v0.6.0, and the
release candidate already has it.

<p align="center">
  <img src="docs/assets/demo.gif" width="760" alt="Terminal recording in two panes. Server pane: gosftpd serve --dir ./inbox --audit-output audit.jsonl prints two Landlock warnings that it covers authorized_keys and audit.jsonl only as single files, landlock: ABI v5 applied, its version, a newly generated ed25519 host key saved with mode 0600, its SHA256 fingerprint, a known_hosts line, publickey authentication with 1 key from authorized_keys, the mount / -> /home/alex/inbox with on_conflict=rename, listen 0.0.0.0:2022 and a connect hint. Client pane: sftp -P 2022 alex@localhost connects and uploads report.pdf twice; ls -l lists report (1).pdf next to report.pdf, both owned by alex; cd .. and pwd still show /; ls /etc says not found. Finally jq prints the audit event from audit.jsonl: fs.upload by alex, path /report.pdf, final_path /report (1).pdf, conflict renamed, 48000 bytes.">
</p>
<p align="center"><sub>
  A real session with the v0.5.0 release binary, typed by <a href="docs/assets/record-demo.py">a script</a> you can run to record it again.
  The second upload becomes <code>report (1).pdf</code>, <code>cd ..</code> goes nowhere, and the audit log says exactly what happened.
</sub></p>

With one command on the server, you got:

- **A host key you can verify.** The fingerprint is printed, so the first
  "yes" to your client is not a blind one.
- **A client that stays in the folder.** `/` is `./inbox`: `..` stops
  there, `/etc` means `./inbox/etc`, and symlinks that lead outside are
  refused.
- **No silent overwrites.** A second `report.pdf` arrives as
  `report (1).pdf`. Want something else? `--on-conflict reject`, `overwrite`
  or `version`.
- **A paper trail.** Each login, transfer and change is one JSON
  line on stdout, or in a file with `--audit-output audit.jsonl`, as in the
  recording.
- **SFTP and nothing more.** No shell, no exec, no port forwarding, even for
  keys that could log in to your real sshd.

Serve several folders with `--dir docs=/srv/docs --dir inbox=/srv/inbox`,
make them `--read-only`, or accept only one login name with `--user NAME`.
For anything narrower, such as a partner who may only upload, write a
[config file](#a-partner-inbox-in-nine-lines).

<details>
<summary>What the server prints, and what to do if it stops right away</summary>

The recording's command, `gosftpd serve --dir ./inbox --audit-output
audit.jsonl`, printed this at its first start, with the v0.5.0 release binary
on a host named `vm`:

```text
time=2026-11-03T01:49:28.839Z level=WARN msg=landlock detail="--authorized-keys: Landlock covers only the file authorized_keys in /home/alex/.ssh, which is a .ssh directory; replaced by rename, it cannot be read until a restart"
time=2026-11-03T01:49:28.839Z level=WARN msg=landlock detail="audit.output: Landlock covers only the file audit.jsonl in /home/alex, which is the home directory of the user running gosftpd: rotation by rename (logrotate's create, as in docs/audit-log.md) makes the audit log unwritable until a restart; with on_error = fail-closed every new connection is refused; use copytruncate or a directory of its own"
time=2026-11-03T01:49:28.840Z level=INFO msg="landlock: ABI v5 applied" kernel_abi=7
gosftpd v0.5.0 (commit 96a289ef9bd5, 2026-11-03T01:29:28Z, go1.27.3 linux/amd64)
host key: /home/alex/.config/gosftpd/ssh_host_ed25519_key (generated, 0600)
  ED25519 SHA256:LChJYEaQVBTOWaEqLOWUZ6UVF8RS7nmxQZbtjzogZ1A
  known_hosts: [vm]:2022 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICHWytGjtvlhg6SORcMcGBLCRBqC6eET6x9TbB4iHBN6
auth:    publickey, 1 keys from /home/alex/.ssh/authorized_keys
mounts:  / -> /home/alex/inbox (rw, on_conflict=rename)
listen:  0.0.0.0:2022
connect: sftp -P 2022 <user>@vm
```

Compare the fingerprint with the one `sftp` shows on first connect. The
banner and other messages go to stderr; the audit log goes to
`audit.jsonl` here. Without `--audit-output`, as in the command at the top
of this page, it goes to stdout: its JSON lines then appear in the same
terminal.

The first three lines come from [Landlock](docs/security.md#landlock): on
Linux, once started, gosftpd can open only its folders, its configuration,
its keys and its audit log. `~/.ssh` and your home directory hold other
files too, so Landlock covers `authorized_keys` and `audit.jsonl` there as
single files: if an editor or logrotate replaces one of them by rename,
gosftpd can't read or write it until a restart. A service keeps these files
in directories of their own, as the [install guide](docs/install.md) does.

If it does not start, or does not let you in:

- `gosftpd: command not found`: the `export` line holds for one terminal
  only. Put it in your shell's startup file, such as `~/.profile`.
- `--authorized-keys: stat /home/alex/.ssh/id_ed25519.pub: no such file or
  directory`: you have no key of that name. Make one with `ssh-keygen -t
  ed25519`, or name the one you have, such as `~/.ssh/id_rsa.pub`.
- `no --authorized-keys given and /home/alex/.ssh/authorized_keys does not
  exist`: without the flag, as in the recording, gosftpd lets in the keys of
  that file.
- `writable by group or others`: like sshd, gosftpd refuses such a keys
  file. The message names the `chmod` that fixes it.
- `listen tcp :2022: bind: address already in use`: another program has the
  port, perhaps a gosftpd you started before. Stop it, or add
  `--listen :2222` and connect with `sftp -P 2222`.
- `Permission denied (publickey)` from `sftp`: it did not offer the key you
  gave gosftpd. Name the private key: `sftp -i ~/.ssh/my_key -P 2022 ...`.

</details>

> [!NOTE]
> **Alpha.** Every change is fuzzed and run in CI against OpenSSH `sftp` and
> `scp`, paramiko, rclone and lftp ([the evidence](#proof-not-promises)), but
> configuration and behavior may still change until the v1.0 compatibility
> freeze. Read the [hardening guide](https://github.com/o-kolomoiets/go-sftp-server/blob/v0.5.0/docs/security/hardening.md)
> before you expose v0.5.0 to the internet.

## Why gosftpd

Sooner or later someone needs to send you files over SFTP: an accounting firm
with payroll sheets, a bank with statements, a device on the office network,
a nightly backup. Receiving them should not mean picking one of these:

- **OpenSSH `internal-sftp` with `ChrootDirectory`:** root, a system account
  per partner, root-owned chroot directories, `Match` blocks in
  `sshd_config`, and a second `report.pdf` that quietly replaces the first.
- **SFTPGo:** a capable platform (web admin, database, FTP, WebDAV, cloud
  backends) when all you wanted was one folder.
- **A managed endpoint** such as AWS Transfer Family: billed for every hour it
  is switched on, whether anyone uploads or not.

gosftpd does one job: **a folder that other people can put files into,
safely.** One binary that you run as an ordinary user, one TOML file, one JSON
log. Your accountant doesn't need a Unix account on your server.

What it is for:

- **Partner inbox.** Payroll sheets, statements, invoices, EDI files. The
  `upload` preset lets a partner list, upload and create folders, but not
  read, delete or overwrite anything, and `allow_from` and `expires` tie
  them to a network and an end date. If someone sends `payroll-october.xlsx`
  twice, the second one lands as `payroll-october (1).xlsx`.
- **Devices and scripts that push files.** Give each one a folder of its own:
  `{user}` in a folder's path stands for the login name.
  [Password login](docs/configuration.md#password-logins) (argon2id) is there,
  off by default, for senders that can't use keys. With
  `atomic_uploads = true` a file takes its name only when the client closes it;
  until then it is a hidden `.gosftpd-*.part` file in the same folder, so have
  the watching job skip dot-files.
- **Backup targets.** Use `on_conflict = "version"`: rclone and friends keep
  their file names, and the old content moves to a hidden `.versions/`
  folder that clients can read but not change. With the default `rename`,
  every sync run would add a copy.
- **CI artifacts.** A deploy key, `scp` or `sftp -b`, and
  `on_conflict = "reject"`, so an upload never replaces a published file.
- **Your own machines.** `gosftpd serve --dir ./share` moves files between
  your laptop and a VM in one command. It gives every key full access, so
  keep partners in a config file.
- **A folder on your own computer.** A photographer taking files from a
  client, or an office that needs one partner's upload, shares a folder with
  [the desktop app](#from-your-desktop-without-a-terminal) and never opens a
  terminal.
- **Tests.** `gosftpd serve --ephemeral` gives a test
  [its own SFTP server](#a-throwaway-server-for-your-tests), without Docker.

## Files from strangers, safely

A drop-box takes files from clients you don't control. Everything in gosftpd
starts from what such a client must **not** be able to do. All of this is in
the v0.5.0 release, except where it says v0.6.0. A client can't:

- **Leave the folder.** Each folder you share, a *mount* in gosftpd's words, is
  opened as a Go [`os.Root`](https://pkg.go.dev/os#Root). `..` stops at its
  `/`, absolute paths start there, and symlinks that lead outside are refused.
  Clients can't create symlinks or hard links, FIFOs and devices are hidden, no
  host path appears in any reply, and listings show the user's own name as
  owner instead of your uids.
- **Overwrite what is already there.** A second `report.pdf` arrives as `report
  (1).pdf` (and `a.tar.gz` as `a (1).tar.gz`). Clients that check the size of
  what they just uploaded, as paramiko and rclone do, are content: for a
  minute, a stat of the name they asked for describes their own copy. Per
  folder you can choose `reject`, `overwrite` (needs that permission) or
  `version`, which moves the old file into a hidden `.versions` folder that
  clients can read but not change. Each new version of a file removes that
  file's versions older than 30 days and, if the uploader may delete or
  overwrite, all but the newest 10.
- **Rewrite bytes that already arrived.**
  [Resuming](docs/configuration.md#resuming-uploads) works (OpenSSH `reput`,
  paramiko append mode), but only by appending: existing data is immutable.
  From v0.6.0, people can resume only their own unfinished uploads, not
  append to someone else's file. (That needs a configuration file: with
  `serve --dir`, every key works under any name.)
- **Read or delete the inbox,** if you give it the `upload` preset: list,
  write and mkdir, nothing else. Uploaders may still rename and set times on
  files they created in the last hour, so tools that upload under a temporary
  name, such as rclone, keep working.
- **Get a shell.** Only the `sftp` subsystem is served. Shell, exec, pty,
  env, agent and port forwarding are refused, even for keys that could log in
  to your real sshd.
- **Start uploads on a nearly full disk.** Opening a file for writing is
  refused when less than 1 GiB is free (configurable; not on Windows). From
  v0.6.0, uploads that are already running stop at the same limit. Set
  `max_file_size` (off by default) to cap each file: it is checked against
  the end of every write, so sparse writes can't slip past it. There are no
  per-user quotas.
- **Leave half a file behind.** With `atomic_uploads = true`, uploads go to
  a hidden temp file and take their name only when the client closes it. A
  killed client or a dropped connection leaves nothing. Off by default,
  since resume is not possible in this mode.
- **Transfer or change anything unrecorded.** One JSON line per login,
  transfer and change, with a versioned schema. If the log can't be written
  (disk full, closed pipe), gosftpd refuses new connections and every change
  until it can: **fail-closed** by default.
- **Probe for users or hammer the door.** An unknown user, a wrong key or
  password, a disabled or expired account and a disallowed address all fail
  the same way, and each failed login is in your audit log. Connections are
  counted before the SSH handshake (256 in total, 16 per IP or IPv6 /64, 64
  not yet logged in), and 10 failures in 10 minutes earn a 30-minute ban.
  From v0.6.0, holding connections open without logging in counts as
  failures too, and a client that moves through the /64s of an IPv6 /48 gets
  the whole /48 banned.
  With password login on, response times hide which users exist only while
  all password hashes share one kind and cost (`config validate` warns
  otherwise).

And for you, the person running it:

- **No root, no accounts, no database.** `gosftpd serve` refuses to run as root
  unless you pass `--allow-root`. Users and permissions live in one TOML file.
- **One bug doesn't take everyone down.** From v0.6.0, an internal error ends
  the one session it happens in. The others keep their transfers, a metric
  counts it, and systemd restarts a server that crashed all the same.
- **Permissions per folder, per user.** Presets `read`, `upload`, `readwrite`
  and `full`, or any of 9 flags. A mount path ending in `{user}` gives each
  user a home directory of their own.
- **Typos are errors.** Unknown keys fail, and `gosftpd config validate` lists
  the problems, each with its key path.
- **No loose key files.** Like sshd's `StrictModes`, gosftpd won't start if
  its config, host keys or `authorized_keys` files are writable by group or
  others, or owned by anyone but root or the user it runs as.
- **Modern crypto by default.** Post-quantum hybrid `mlkem768x25519-sha256`
  (used automatically by OpenSSH 9.9+) and `curve25519-sha256`;
  ChaCha20-Poly1305, AES-GCM and AES-CTR. Never SHA-1, CBC or DSA; strict KEX
  against Terrapin. A `compat` policy exists for old clients.
- **The keys you already have.** ed25519, ECDSA, RSA of 2048 bits or more, and
  FIDO security keys (`sk-ssh-ed25519@openssh.com`); `from=` and
  `expiry-time=` options; per-user `allow_from` and `expires`. Passwords only
  if you turn them on, hashed with argon2id (19 MiB, t=2, p=1); passwords
  over 1024 bytes are refused before hashing.

Know the limits, too. `os.Root` keeps clients in the folder, but it does not
cover bind mounts inside a served folder, hard links made on the host, or
races with symlinks that local users create.
[Here is exactly what is and isn't covered.](https://github.com/o-kolomoiets/go-sftp-server/blob/v0.5.0/docs/security.md#limits-of-the-protection)
Bans are kept in memory and reset on restart, and the limits count
connections, not their rate: rate-limit new connections in your firewall.

## A partner inbox in nine lines

Save this as `gosftpd.toml` in the directory you start gosftpd from, with
the public key your partner sent you in the place of the example's (to try
it alone, take your own from `~/.ssh/id_ed25519.pub`). `gosftpd serve` finds
the file on its own.

```toml
config_version = 1
[server]
host_keys = ["/var/lib/gosftpd/ssh_host_ed25519_key"]
host_key_auto_generate = true      # create the key on first start
[mounts.inbox]
path = "/srv/sftp/inbox"
[users.partner]
authorized_keys = ["ssh-ed25519 AAAA... partner@laptop"]
access = { inbox = "upload" }      # list and upload; no reading, deleting or overwriting
```

`[mounts.inbox]` is a folder you share, named `inbox`; `access` says what a
user may do in it. Create the folder, and a place for the host key, then
check the file and start:

```console
$ sudo install -d -o "$USER" -m 0750 /srv/sftp/inbox /var/lib/gosftpd
$ chmod 600 gosftpd.toml     # gosftpd refuses a config that group or others can write
$ gosftpd config validate --check-fs
warning: landlock: configuration: Landlock covers only the file gosftpd.toml in /home/alex, which is the home directory of the user running gosftpd; replaced by rename, it cannot be read until a restart
/home/alex/gosftpd.toml: OK (1 mounts, 1 users)
$ gosftpd serve
```

The warning comes from [Landlock](docs/security.md#which-files-are-covered):
if an editor saves `gosftpd.toml` by rename, the next reload fails and the
running configuration stays until a restart. In a directory of its own the
file is covered with its directory, and the warning goes away.

This runs gosftpd as you, for as long as the terminal is open. To keep it
running, install a [package](docs/install.md#packages): it brings a systemd
service with a user of its own and reads `/etc/gosftpd/config.toml`. If you
already have a host key, drop `host_key_auto_generate` and it's eight lines.

Your partner connects with `sftp -P 2022 partner@HOST` and sees the folder as
`/`. Their client says both uploads went to `/report.pdf`, yet nothing was
replaced, and reading and deleting are refused:

```console
sftp> put report.pdf
Uploading report.pdf to /report.pdf
report.pdf                                    100%   47KB  29.7MB/s   00:00
sftp> put report.pdf
Uploading report.pdf to /report.pdf
report.pdf                                    100%   47KB  41.5MB/s   00:00
sftp> ls -l
-rw-r-----    1 partner  partner     48000 Nov 3 01:49 report (1).pdf
-rw-r-----    1 partner  partner     48000 Nov 3 01:49 report.pdf
sftp> get report.pdf
Fetching /report.pdf to report.pdf
remote open "/report.pdf": Permission denied
sftp> rm report.pdf
Removing /report.pdf
remote delete /report.pdf: Permission denied
```

And you see what they did. This is the second upload, as gosftpd v0.5.0 wrote
it to the audit log (pretty-printed here):

```json
{
  "time": "2026-11-03T01:49:59.335750503Z",
  "level": "INFO",
  "msg": "audit",
  "conn_id": "e8a64152475f9186",
  "remote_addr": "127.0.0.1:42698",
  "local_addr": "127.0.0.1:2022",
  "user": "partner",
  "session_id": "0ad86e388f9d1a18",
  "schema": 1,
  "event": "fs.upload",
  "mount": "inbox",
  "path": "/report.pdf",
  "final_path": "/report (1).pdf",
  "conflict": "renamed",
  "open_flags": "WRITE+CREAT+TRUNC",
  "bytes": 48000,
  "duration_ms": 1,
  "result": "ok"
}
```

The refused download and delete are there too, as `fs.denied` events, and the
`auth.success` event for the same `conn_id` names the key that logged in
(`key_fp`). Every key is in the
[configuration reference](https://github.com/o-kolomoiets/go-sftp-server/blob/v0.5.0/docs/configuration.md).

Several partners on one shared upload folder can see each other's file
names. When that matters, as with payroll, give each partner a folder of
their own:

<details>
<summary>A bigger example: a folder per partner, a shared read-only folder, a network and an end date</summary>

```toml
config_version = 1

[server]
host_keys = ["/var/lib/gosftpd/ssh_host_ed25519_key"]
host_key_auto_generate = true

[mounts.inbox]
path = "/srv/sftp/inbox/{user}"    # a folder of their own for every user
create = true
on_conflict = "version"            # a new upload replaces, the old copy goes to .versions/

[mounts.docs]
path = "/srv/sftp/docs"            # one folder that everyone may read

[users.partner]
authorized_keys = ["ssh-ed25519 AAAA... partner@laptop"]
allow_from = ["203.0.113.0/24"]    # only from their network
expires = 2027-12-31T23:59:59Z     # and only until this date
access = { inbox = "upload", docs = "read" }

[users.scanner]
authorized_keys_file = "/etc/gosftpd/keys/scanner.pub"
access = { inbox = "upload" }
```

Create `/srv/sftp/inbox` and `/srv/sftp/docs` as above and put `scanner.pub`
in its place first; the folder of each user gosftpd creates itself. A user
with one folder, like `scanner`, sees it as `/`. `partner` has two and sees
them by name, so an upload is `put report.pdf inbox/`.

You collect the files on the server, in `/srv/sftp/inbox/partner/` and
`/srv/sftp/inbox/scanner/`. `gosftpd config example --full` prints every key
with its default, and `gosftpd user add` prints a ready `[users.NAME]` block
for a new partner.

</details>

## From your desktop, without a terminal

`gosftpd-gui` is gosftpd for people who don't run servers. In its window you

- **choose folders** to share, each one open to uploads or read only;
- **add people**, each with a password (your own or a generated one) or a
  public key, and say what they may do in each folder: read, upload, read
  and write, or everything;
- **start sharing**, press **Copy all** and send them the connection details:
  the host, the port, their user name, the host key's fingerprint and a ready
  `sftp` command. Programs with a window, such as FileZilla, WinSCP and
  Cyberduck, ask for the same details;
- **see what happens:** who is connected, who uploaded, downloaded or
  changed which file and when, and what was refused or failed;
- **stop someone:** disabling a person ends their connections at once, and
  closing the window stops sharing.

<p align="center">
  <img src="docs/assets/gui-demo.gif" width="760" alt="Recording of gosftpd-gui on Linux, with the partner's terminal on the right. In the window, Add folder… opens the folder dialog and /home/alex/Inbox is chosen; it is listed as Inbox, People may upload. A person named partner is added with a public key, and Start sharing shows the connection details: host vm, port 2022, user partner, the SHA256 host key fingerprint, the known_hosts line and the command sftp -P 2022 partner@vm. In the terminal, the partner runs that command, with the known_hosts line checking the host key, uploads report.pdf twice and lists two files, report.pdf and report (1).pdf. The window's Activity says that it is sharing with Landlock (v5) and that partner is connected, and lists both uploads, 48.0 kB each, the second as uploaded under another name because /report.pdf existed. Finally Disable partner is pressed: the window asks first, since partner is connected, and after Yes it lists partner as disabled and the terminal says Connection closed.">
</p>

The app is new in v0.6.0. The release candidate
[v0.6.0-rc.2](https://github.com/o-kolomoiets/go-sftp-server/releases/tag/v0.6.0-rc.2)
has it for Debian 12 and Ubuntu 24.04 or later, Fedora 44, EL 9 and Arch
Linux on amd64, and as a `.dmg` for macOS 14.4 or later on Apple silicon.
[The guide](docs/gui.md) shows how to install it, share a folder and let
people in from outside your network, and what to do when macOS blocks the
first start, since the app is not notarized.

Behind the window runs the same `gosftpd`, with the same protections and the
same audit log. The app opens no port of its own and is not a web UI: it
starts `gosftpd` as a child process and changes the configuration only
through gosftpd's commands, which you can also run yourself. The
[design record](docs/adr/0013-desktop-gui.md) says why, and why it uses Qt 6.

## A throwaway server for your tests

`gosftpd serve --ephemeral` gives a test its own SFTP server in one line. It
serves a new temporary directory on `127.0.0.1` to the user `test`, with a
random password and a generated key, and prints where to connect:

```console
$ gosftpd serve --ephemeral 2>/dev/null
{"host":"127.0.0.1","port":36263,"user":"test","password":"EAh487iQutEowqzWmD-ZjZkRkiOxVZak","private_key_path":"/tmp/gosftpd-ephemeral-2835406294/id_ed25519","dir":"/tmp/gosftpd-ephemeral-2835406294/data","host_key_fingerprint":"SHA256:8W+26l1vzDBw0c1DKhR3BvQQ7et8InSwZ1bgA6YHdkw","known_hosts":"[127.0.0.1]:36263 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIH6zl3vuLof0qG0YAR0MmWAVtjFKFnLkUgSwdjI/TiOz","pid":2745,"version":"v0.5.0"}
```

The test connects with what the line says, here:

```sh
sftp -i /tmp/gosftpd-ephemeral-2835406294/id_ed25519 -P 36263 test@127.0.0.1
```

Here `sftp` asks whether you trust the host key. A script saves the line's
`known_hosts` to a file and adds `-o UserKnownHostsFile=FILE`.

The server runs until you stop it with Ctrl-C or `kill` (the line names its
`pid`), then deletes the key and the data. Its log and audit log go to
stderr, dropped here. A GitHub Actions job that uses it is in the
[configuration reference](docs/configuration.md#in-github-actions).

## Proof, not promises

A security tool should show its work. This is what runs in CI today; the
numbers are the release candidate v0.6.0-rc.2's:

- **Fuzzed on every change.** 11 fuzz targets: path resolution,
  confinement on a tree full of symlinks, conflict names, the config parser,
  atmoz user specs (no message may show a password), `authorized_keys`,
  certificates, PROXY protocol headers, host key proofs, arbitrary SFTP
  packets against the real handlers, and the names the desktop app gives
  shared folders. Each runs 60 s with `-race` on every pull request and 10
  minutes every night. Fuzzing has already found real bugs, among them a
  data race in pkg/sftp v1.13 that could crash a server (gosftpd works
  around it), a config parser panic and an off-by-one in the path length
  limit.
- **Broken on purpose, every night.** A nightly run makes the server panic
  at about 5200 places in its code, one at a time, while three users work
  with it. Only the session, connection or reload that hits the panic may
  end; everything else must go on, with nothing left behind. The about 190
  statements where more can go wrong are
  [listed, with the reasons](test/faults/accepted_test.go).
- **Tested against real clients.** Every change runs OpenSSH `sftp` and `scp`
  (9.6p1 and 10.6p1), paramiko 5.0.0, rclone v1.75.0 and lftp 4.9.2 against a
  fresh build: escapes, overwrites, resume, permissions, `kill -9` in the
  middle of an upload; more than 180 checks.
  [Details per client.](docs/interop.md)
- **The desktop app, used like a person would.** On every change a test
  shares a folder through the app's accessibility tree, uploads a file with
  OpenSSH's `sftp`, finds it in the app's activity, then kills the app and
  checks that its server stops too. Each Linux package is installed and
  started on a fresh system of its kind, and the macOS app is started on
  Apple silicon every week.
- **Checked against its own checklist.** [A self-assessment](docs/security/self-assessment.md)
  traces every item of the security checklist to the code that enforces it
  and the test that would notice if it stopped; what it found is fixed or
  listed there.
- **Crypto checked by ssh-audit.** ssh-audit 3.9.0 reports 0 failures on the
  default policy. Its 2 warnings are for the classic curve25519 key exchange
  (no post-quantum protection), which stays on for clients without ML-KEM.
- **Measured against OpenSSH, where it loses too.** On a cloud VM with 4
  CPUs, one 1 GiB upload with `sftp`'s defaults and AES-GCM is as fast as to
  OpenSSH's own server; the download reaches 71% of its speed, and with
  ChaCha20-Poly1305 both stay at 55 to 62%. 10 000 small files take 2.6
  times OpenSSH's CPU time. 32 clients uploading at once finish in less than
  half the time, with a third of the CPU time.
  [All the numbers, and where the time goes.](docs/benchmarks.md)
- **Coverage with floors.** 91.8% of the server's code is covered (unit and
  interop tests merged). CI fails if the atmoz, auth, config, hooks, sandbox,
  sftpd or vfs packages drop below their floors of 85 or 90%; auth is at
  97.4%.
- **All the usual gates.** Unit tests with `-race -shuffle=on` on Linux
  (amd64 and arm64) and macOS, plus Windows (without `-race`), each on two Go
  versions; goroutine leak checks, govulncheck, golangci-lint, CodeQL,
  Dependabot, and every GitHub Action pinned by commit SHA.
- **Few dependencies.** 11 third-party Go modules in the Linux binary
  (x/crypto, pkg/sftp, BurntSushi/toml, cobra, go-proxyproto, go-landlock
  and their helpers; 9 on macOS), no cgo, no database.
  CI fails any release binary over 12 MiB.
- **More tests than code.** Over 43k lines of tests for about 27k lines of
  Go in the server. Tests also fail if a config key, a command, a flag, an
  audit event or a metric is missing from the docs.
- **Releases you can check.** `checksums.txt`, which covers every archive,
  package and SBOM, and the image are signed with keyless cosign and have
  build provenance; from v0.6.0 `digests.txt`, which names the image's
  digest, is signed too. CI builds the archives and packages of every change
  twice, from cold caches, and fails if any checksum differs; you can
  [rebuild a release](docs/install.md#rebuild-a-release) from its tag and
  get the same files, byte for byte: the server's 12 archives and packages
  and, from v0.6.0, the app's four Linux packages.
- **Decisions written down.** A [threat model](docs/security/threat-model.md),
  a [hardening guide](docs/security/hardening.md) and 16
  [design records](docs/adr/).

Found a vulnerability? Please report it privately, as described in
[SECURITY.md](SECURITY.md).

## How it compares

|  | Runs as | Users live in | Same file uploaded twice | Audit trail | Choose it when |
|---|---|---|---|---|---|
| **gosftpd** | an ordinary user (refuses root) | one TOML file | **kept**: the second one is `report (1).pdf`; or reject, version, overwrite | a JSON line per login, transfer and change; fail-closed | you want a safe drop folder with a paper trail |
| OpenSSH `internal-sftp` + `ChrootDirectory` | root (sshd, root-owned chroot) | system accounts | replaced | syslog (`internal-sftp -l`) | you already run sshd and manage a few system accounts |
| SFTPGo | an ordinary user | its database, via web UI or REST API | replaced, if the user has the `overwrite` permission | JSON logs, event actions | you need a web UI, FTP/WebDAV/HTTP or S3/GCS/Azure storage |
| AWS Transfer Family | managed by AWS | service-managed users or your identity provider | replaced (S3 versioning optional) | CloudWatch | you want AWS to run it; billed per endpoint-hour plus per GB |
| `rclone serve sftp` | an ordinary user | one login, or an `--auth-proxy` program | replaced | rclone's log | you want to expose an rclone remote quickly |
| `atmoz/sftp` | root inside a container | container arguments or `users.conf` | replaced | sshd's log | you want the OpenSSH approach in Docker |

This compares defaults and design as of December 2026 (SFTPGo 2.8, rclone
1.76), not speed: only OpenSSH has been
[measured next to gosftpd](docs/benchmarks.md). If you need a web UI, other
protocols or cloud storage, SFTPGo is the better tool. If a cell is wrong,
[open an issue](https://github.com/o-kolomoiets/go-sftp-server/issues).

## Client compatibility

CI tests every change with OpenSSH `sftp` and `scp`, PuTTY's `psftp`,
paramiko, rclone and lftp, directly and through HAProxy and nginx. FileZilla,
WinSCP, Cyberduck's command line and sshfs were tried by hand on Linux before
v0.6.0 (WinSCP under Wine). Things to know:

- `scp` works over the SFTP protocol, the default since OpenSSH 9.0; legacy
  `scp -O` does not.
- rclone needs `shell_type = none` (or `--sftp-shell-type none`).
- WinSCP uploads files over 100 KB under a temporary name and deletes the old
  file itself before it replaces it, so `on_conflict` does not see a conflict;
  [one setting](docs/interop.md#winscp) changes that.
- FileZilla's Quickconnect bar needs `sftp://` in front of the host.
- **Not tried yet:** any client on Windows or macOS, and device firmware. If
  you use one, please try it and
  [open an issue](https://github.com/o-kolomoiets/go-sftp-server/issues) with
  the result; there are step-by-step checklists for
  [WinSCP](docs/interop.md#winscp), [FileZilla](docs/interop.md#filezilla)
  and [Cyberduck](docs/interop.md#cyberduck). Right now that is one of the
  most useful contributions there is.

Quirks and settings per client are in [docs/interop.md](docs/interop.md).

## Install

**Release archive.** Linux, macOS and FreeBSD (cross-built, not tested),
amd64 and arm64; one binary of 10 to 12 MB, nothing else to install (static
on Linux).

```sh
curl -fsSLO https://github.com/o-kolomoiets/go-sftp-server/releases/download/v0.5.0/gosftpd_0.5.0_linux_amd64.tar.gz
curl -fsSLO https://github.com/o-kolomoiets/go-sftp-server/releases/download/v0.5.0/checksums.txt
sha256sum --check --ignore-missing checksums.txt
tar xzf gosftpd_0.5.0_linux_amd64.tar.gz gosftpd
sudo install gosftpd /usr/local/bin/ && gosftpd version
```

Replace `linux_amd64` with `linux_arm64`, `darwin_amd64`, `darwin_arm64`,
`freebsd_amd64` or `freebsd_arm64` as needed.
On macOS, check the archive with
`grep 'darwin_arm64\.tar\.gz$' checksums.txt | shasum -a 256 -c -`
(`darwin_amd64` on an Intel Mac).

**With Go 1.26.9 or newer:**

```sh
go install github.com/o-kolomoiets/go-sftp-server/cmd/gosftpd@latest
```

**Packages:** deb for Debian and Ubuntu, rpm for EL9, and
one for Arch Linux, each for amd64 and arm64. They install gosftpd as a
systemd service with its user and directories, the man pages and the
completions, and never start or restart it on their own
([docs/install.md](docs/install.md#packages)).

**Docker:** `ghcr.io/o-kolomoiets/gosftpd` for linux/amd64
and linux/arm64, under 6 MB compressed. In an empty directory, with your
public key in `~/.ssh/id_ed25519.pub`:

```sh
V=0.5.0
mkdir -p gosftpd data state
docker run --rm "ghcr.io/o-kolomoiets/gosftpd:v$V" config example > gosftpd/config.toml
sed -i.orig "s|<paste your public key[^>]*>|$(cat ~/.ssh/id_ed25519.pub)|" gosftpd/config.toml && rm gosftpd/config.toml.orig
sudo chown root:65532 gosftpd/config.toml && sudo chmod 0640 gosftpd/config.toml
sudo chown 65532:65532 data state
docker run -d --name gosftpd --stop-timeout 40 -p 2022:2022 \
  -v ./gosftpd:/etc/gosftpd:ro -v ./data:/srv/sftp -v ./state:/var/lib/gosftpd \
  "ghcr.io/o-kolomoiets/gosftpd:v$V"
```

Then `sftp -P 2022 alice@localhost`. If it warns that the host
identification has changed, another gosftpd had this port before:
`ssh-keygen -R '[localhost]:2022'` forgets its key. Adding users, Compose,
named volumes and reloads are in
[docs/install.md](docs/install.md#docker). Coming from atmoz/sftp?
The image runs its user specs, on port 2022 instead of 22, as in `docker
run -p 22:2022 -d ghcr.io/o-kolomoiets/gosftpd:v0.5.0 foo:pass:::upload`;
the [migration guide](docs/migrate-from-atmoz.md) says what differs.

**Desktop app:** `gosftpd-gui`, new in v0.6.0, comes as a deb, an rpm for
Fedora and one for EL 9, an Arch package (all amd64) and a `.dmg` for Macs
with Apple silicon, each with the gosftpd it runs. Until v0.6.0 is out, take
it from the release candidate
[v0.6.0-rc.2](https://github.com/o-kolomoiets/go-sftp-server/releases/tag/v0.6.0-rc.2);
[docs/gui.md](docs/gui.md#install) has the steps for each system.

**Signed releases:** `checksums.txt`, which covers every archive, package
and SBOM, and the image are signed with keyless cosign and have build
provenance attestations;
[verify them](docs/install.md#verify-a-release) before you install.
Releases v0.2.0 to v0.4.0 have only an unsigned `checksums.txt`.

Not there yet: Windows binaries, Alpine (apk) packages and a package
repository. The Linux archives carry a systemd unit with its user and
directories;
[docs/install.md](https://github.com/o-kolomoiets/go-sftp-server/blob/v0.5.0/docs/install.md)
installs it as a service, with the binary in `/usr/bin`. Any other process
supervisor works too: on SIGTERM gosftpd gives connected clients 30 seconds
to finish, a second signal does not wait for them, and SIGHUP applies a
changed configuration without dropping connections.

## Released and on its way

`go install …@latest`, the release archives, the packages and the image tag
`latest` give you **v0.5.0**, released on 2026-11-10: everything on this page
that does not say v0.6.0.

**v0.6.0** is next. Its release candidate,
[v0.6.0-rc.2](https://github.com/o-kolomoiets/go-sftp-server/releases/tag/v0.6.0-rc.2),
came out on 2026-12-22. What v0.6.0 adds:

| | |
|---|---|
| **A desktop app** | `gosftpd-gui` shares folders, manages people and shows the activity [without a terminal](#from-your-desktop-without-a-terminal), on Linux and macOS |
| **Faster uploads** | With `sftp`'s defaults and AES-GCM, a 1 GiB upload went from 289 to 617 MiB/s in [the benchmarks](docs/benchmarks.md), and 10 000 small files take a third less CPU time |
| **Steadier** | [An internal error](docs/operations.md#internal-errors) ends the one session it happens in, not the server; systemd starts gosftpd again after a crash; a disk that does not answer holds up only its own mounts |
| **Full disks** | [`min_free_space`](docs/configuration.md) also stops uploads that are already running, not only new ones |
| **Safer resuming** | People can continue only [their own unfinished uploads](docs/configuration.md#resuming-uploads), and a resumed upload no longer keeps a gap |
| **Stricter bans** | Holding connections open without logging in counts as failures, and a whole IPv6 /48 can be banned |
| **Easier to script** | `init` takes its choices as flags, `user set` changes what a user may do, `--password-stdin` keeps passwords off the command line, `user list --json` and `config show --json` print what is configured, and `serve --print-details` tells the program that started it where to connect |
| **More to check** | `digests.txt`, which names the image's digest, is signed. New pages say [what a version number promises](docs/compatibility.md), check the server against [its own security checklist](docs/security/self-assessment.md) and explain [the code](docs/architecture.md) |

To try the server too, use
`go install github.com/o-kolomoiets/go-sftp-server/cmd/gosftpd@v0.6.0-rc.2`,
the files of its release page or the image tag `v0.6.0-rc.2`. A v0.5.0
configuration works unchanged, with three things to check first: an RSA host
key of fewer than 2048 bits must be replaced before the upgrade; a monitor
that holds connections open without logging in belongs in `auth.ban.exempt`;
and a mount where someone adds to finished files, such as a log that grows
by an `sftp` append, needs `resume = "append-only"`. The
[changelog](CHANGELOG.md#unreleased) has the details and everything else.

To move an archive install to a package, follow
[From the archive install to a package](docs/install.md#from-the-archive-install-to-a-package).

## What gosftpd is not

SFTP only, [by design](docs/adr/0002-non-goals.md): no shell, exec, port
forwarding, legacy `scp -O`, rsync or git; no FTP/FTPS, WebDAV or HTTP; no
web UI, share links or REST admin API; no S3, GCS or Azure backends; no LDAP,
OIDC or MFA; no encryption at rest; no database, HA or clustering. Not there
yet either: per-user quotas and bandwidth limits (post-1.0 backlog). It runs
next to OpenSSH (on port 2022 by default), not instead of it.

## Documentation

These pages describe `main`. For the v0.5.0 release, read them
[at the v0.5.0 tag](https://github.com/o-kolomoiets/go-sftp-server/tree/v0.5.0/docs).

- [Quickstart](docs/quickstart.md): from nothing to a first upload, and running it as a service
- [Desktop app](docs/gui.md): `gosftpd-gui` on Linux and macOS, sharing a folder without a terminal
- [Installation](docs/install.md): packages, the archive as a systemd service, Docker and Compose, verifying and rebuilding a release
- [Migrate from atmoz/sftp](docs/migrate-from-atmoz.md): its user specs, volumes and keys with gosftpd's image
- [Configuration](docs/configuration.md): every key, with its default
- [Security model](docs/security.md), [threat model](docs/security/threat-model.md), [hardening guide](docs/security/hardening.md) and [self-assessment](docs/security/self-assessment.md)
- [Audit log](docs/audit-log.md): who uploaded what, events, fields and the schema promise
- [Client compatibility](docs/interop.md): what is tested, per client, and known quirks
- [Metrics and health checks](docs/metrics.md) and [hooks](docs/hooks.md)
- [Operations](docs/operations.md): reload, stop, failed logins, host keys, log rotation, backups, upgrades, disks
- [Compatibility](docs/compatibility.md): what a version number promises, deprecation and support
- [Benchmarks](docs/benchmarks.md): against OpenSSH's `internal-sftp`, and where the time goes
- [Architecture](docs/architecture.md) and [development](docs/development.md): how the code is organized, built and tested
- [Recipes](docs/recipes/): [retention](docs/recipes/retention.md) and [volume encryption](docs/recipes/volume-encryption.md)
- [Design decisions](docs/adr/), the [changelog](CHANGELOG.md), and the checklists for [a release](docs/release-checklist.md) and for [these pages](docs/docs-checklist.md)

## Roadmap

| Version | Status | What's in it |
|---|---|---|
| v0.3.0 | **released** 2026-10-09 | Connection limits and bans, password login, versions, atomic uploads, size limits, fuzzing, ssh-audit in CI |
| v0.4.0 | **released** 2026-10-17 | Reload, user commands, certificates, host key rotation, metrics, hooks (exec, signed webhooks), PROXY protocol, a systemd unit, Landlock |
| v0.5.0 | **released** 2026-11-10 | Docker image, deb, rpm and Arch packages, signed and reproducible releases with provenance and SBOMs, man pages, FreeBSD archives, `serve --ephemeral`, atmoz/sftp user specs |
| v0.6.0 | release candidate [v0.6.0-rc.2](https://github.com/o-kolomoiets/go-sftp-server/releases/tag/v0.6.0-rc.2), 2026-12-22 | A desktop app, `gosftpd-gui`; faster uploads; stricter bans; full disks stop running uploads; signed `digests.txt` |
| v1.0 | planned | The [compatibility promise](docs/compatibility.md) becomes binding; an external security review, the OpenSSF Best Practices badge, and at least four weeks as a release candidate |

The full plan is in [ROADMAP.md](ROADMAP.md), and progress in [TASKS.md](TASKS.md).

## Contributing

Bug reports, client test results and focused pull requests are all welcome.
Start with [CONTRIBUTING.md](CONTRIBUTING.md): `make test` and `make lint`
run the core checks locally, and every bug fix comes with a regression test.
Please read the [non-goals](docs/adr/0002-non-goals.md) before proposing a
big feature, and report security issues privately ([SECURITY.md](SECURITY.md)).

## Help gosftpd find its people

gosftpd is young and has no marketing, only this page. If it saved you an
afternoon with `sshd_config`, or one more system account:

- ⭐ **Star the repo.** It is how other admins find it.
- 🧪 **Try your client** on Windows or macOS, where nobody has yet, and
  [tell us](https://github.com/o-kolomoiets/go-sftp-server/issues) what
  happened.
- 🖥️ **Try the desktop app** on your distribution or your Mac, while v0.6.0
  is a release candidate and what you find can still change it.
- 💬 **Share your use case.** Partner inbox, device uploads, backup target:
  it shapes the roadmap.

To hear when v0.6.0 ships, use **Watch → Custom → Releases** at the top of
this page.

## License

[Apache License 2.0](LICENSE). Versions of this repository before the 2026
restart were published under GPL-3.0.
