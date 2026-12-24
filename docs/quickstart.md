# Quickstart

From nothing to a first upload in a few minutes, then a partner who may only
drop files into the folder. You need an SSH key pair (`ssh-keygen -t ed25519`
makes one) and an SFTP client; OpenSSH `sftp` is used below. "From v0.6.0"
marks what v0.5.0 does not have.

With Docker, skip to [With Docker](#with-docker); coming from atmoz/sftp, see
[Migrate from atmoz/sftp](migrate-from-atmoz.md). To share a folder from a
desktop without a terminal, use [the desktop app](gui.md) instead (from
v0.6.0).

## Install

Download the archive for your system and `checksums.txt`, check the one
against the other and put `gosftpd` in your `PATH`:

```sh
V=0.5.0
curl -fsSLO "https://github.com/o-kolomoiets/go-sftp-server/releases/download/v$V/gosftpd_${V}_linux_amd64.tar.gz"
curl -fsSLO "https://github.com/o-kolomoiets/go-sftp-server/releases/download/v$V/checksums.txt"
sha256sum --check --ignore-missing checksums.txt
tar xzf "gosftpd_${V}_linux_amd64.tar.gz" gosftpd
sudo install gosftpd /usr/local/bin/
gosftpd version
```

The [releases](https://github.com/o-kolomoiets/go-sftp-server/releases) have
archives for Linux, macOS and FreeBSD, each for amd64 and arm64: write
`linux_arm64` or `darwin_arm64`, for example, in the place of `linux_amd64`.
On macOS, check the archive with
`grep 'darwin_arm64\.tar\.gz$' checksums.txt | shasum -a 256 -c -`
(`darwin_amd64` on an Intel Mac). If your Mac has no `/usr/local/bin`, create
it first: `sudo mkdir -p /usr/local/bin`. `checksums.txt` is signed:
[one more command](install.md#the-archives-with-cosign-alone) shows that it
comes from this project's release.

Or build it with Go 1.26.9 or newer:

```sh
go install github.com/o-kolomoiets/go-sftp-server/cmd/gosftpd@latest
export PATH="$PATH:$(go env GOPATH)/bin"   # where go install puts it
```

## One directory, no configuration

```sh
mkdir -p share
gosftpd serve --dir ./share --authorized-keys ~/.ssh/id_ed25519.pub   # as yourself, not root
```

Every SSH user name is accepted with the key in that file (`--user NAME`
accepts one name only). Without `--authorized-keys`, gosftpd takes the keys of
`~/.ssh/authorized_keys`, and stops when there is no such file. On first
start it creates a host key and prints its fingerprint and a `known_hosts`
line, among other lines:

```text
host key: /home/me/.config/gosftpd/ssh_host_ed25519_key (generated, 0600)
  ED25519 SHA256:...
  known_hosts: [myhost]:2022 ssh-ed25519 AAAA...
connect: sftp -P 2022 <user>@myhost
```

Lines about [Landlock](security.md#landlock) may come first on Linux. The
warning among them says that once an editor has replaced the keys file,
gosftpd needs a restart to read it.

Then, in a second terminal, upload any file from the directory you are in:

```console
$ sftp -P 2022 "$USER@localhost"
sftp> put notes.txt
sftp> ls -l
```

On the first connection `sftp` shows the host key's fingerprint: compare it
with the server's. Or add the `known_hosts` line to `~/.ssh/known_hosts`
beforehand, with `[localhost]:2022` in place of `[myhost]:2022`.

Uploading over an existing file does not replace it: the upload goes to
`notes (1).txt`. Use `--on-conflict overwrite`, `reject` or `version` (keeps
the old file in `.versions`) to change that.

Leave `sftp` with `bye`, then stop the server with Ctrl-C before you go on:
the next one needs its port. While a client is connected, the server waits for
it for up to 30 seconds; a second Ctrl-C does not wait.

## Several users with a configuration file

```sh
mkdir -p share conf && cd conf
gosftpd init --dir share=../share --user alice --authorized-keys ~/.ssh/id_ed25519.pub
```

This writes `gosftpd.toml` (mode 0600), which `gosftpd serve` finds in the
directory it starts in, and the host key, unless you have one from the first
part. It serves `share` with full access for `alice`.

Add a partner who may only drop files into the folder. `--key` takes the
public key they sent you. (One that begins with `---- BEGIN SSH2 PUBLIC KEY
----` was saved by PuTTYgen: `ssh-keygen -i -f FILE` converts it.) To play the
partner yourself, make a second pair:

```sh
ssh-keygen -t ed25519 -f ../partner
gosftpd user add partner --key ../partner.pub --access share=upload --write
gosftpd serve
```

`user add --write` checks the configuration with the new user, writes
`users.d/partner.toml` (`gosftpd init` includes that directory) and prints the
connection details to send to the partner: host, port, user name, host key
fingerprint and the `sftp` command. Two things to look at before you send
them:

- **The host** is the name this machine has for itself. When the partner
  reaches it under another one, add `--host files.example.com`.
- **From outside your network** the partner gets through only when your
  firewall lets TCP port 2022 in and your router forwards it to this machine.

`--expires 720h` ends the account after 30 days. A date works too, and means
the start of that day: for access through 31 January, write
`--expires 2027-02-01`.

In the second terminal, from the directory that holds `partner`, try both:

```sh
sftp -P 2022 alice@localhost
sftp -i partner -P 2022 partner@localhost
```

`partner` can list, upload and create folders, but not download, delete or
overwrite; an upload over an existing name becomes a copy.

### Change something while it runs

`gosftpd user disable partner`, `enable` and `remove` change
`users.d/partner.toml`, and so does `gosftpd user set partner --access
share=readwrite` (from v0.6.0), which changes what `partner` may do. For the
rest, edit `gosftpd.toml`. Run the commands in `conf`, then check and reload:

```sh
gosftpd user disable partner
gosftpd config validate --check-fs
pkill -HUP -x gosftpd
```

Nothing changes before the reload, and it does not stop running transfers.
Look at what the server prints then: `configuration reloaded`, or
`configuration reload failed; the running configuration stays` with the
reason. After a failed reload the old users and rights still hold, so someone
you disabled can still log in. Open connections of a disabled user stay until
they end, unless
[`reload.disconnect_removed_users`](configuration.md#reload) is set.

`conf` holds nothing but gosftpd's own files for a reason. On Linux `serve`
confines itself with [Landlock](security.md#landlock), and `gosftpd.toml` next
to other files, such as `share` itself, could not be read again once an editor
had replaced it: every reload would fail until a restart.

See [configuration.md](configuration.md) for mounts, per-user home
directories, permissions and every other key, and
[audit-log.md](audit-log.md) for the JSON audit log on stdout.

## With Docker

The image `ghcr.io/o-kolomoiets/gosftpd` needs no Go and no archive. In an
empty directory, with your public key in `~/.ssh/id_ed25519.pub`:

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

Then `sftp -P 2022 alice@localhost`; `docker logs gosftpd` shows the host
key's fingerprint and the audit log. If `sftp` warns that the host
identification has changed, another gosftpd, such as the one above, had this
port before: `ssh-keygen -R '[localhost]:2022'` forgets its key.

Add a partner with the image itself, which prints the lines for the
configuration, and reload. `partner.pub` is the public key they sent you:

```sh
docker run --rm "ghcr.io/o-kolomoiets/gosftpd:v$V" user add partner --key "$(cat partner.pub)" --access data=upload |
  sudo tee -a gosftpd/config.toml
docker exec gosftpd gosftpd config validate --check-fs
docker kill -s HUP gosftpd
sleep 1; docker logs --tail 5 gosftpd 2>&1 | grep 'configuration reload'
```

The uploads land in `data/` and the host key in `state/`, so a new container
keeps both. The container runs as uid 65532, which owns the uploads and may
read `gosftpd/config.toml`: you need `sudo` to change either.
[install.md](install.md#docker) explains each line, a variant with your own
uid that needs no `sudo`, how the container comes back after a reboot, Compose,
reloads and upgrades.

## Running it as a service

Run gosftpd as an unprivileged user that owns the served directories, never as
root. On Linux with systemd, the deb, rpm and Arch packages install it as a
service with its user and directories ([install.md](install.md#packages)),
and so does the release archive by hand: the binary then goes to `/usr/bin`
instead, and a copy left in `/usr/local/bin` should be removed. The service
has a configuration and a host key of its own;
[install.md](install.md#take-the-quickstarts-key-users-and-files-along) says
how to take along what you set up here. Any other supervisor works too:
gosftpd stops cleanly on SIGTERM (connected clients get `shutdown_timeout`,
30 s by default, to finish) and applies its configuration again on SIGHUP
without dropping connections
([What a reload does](configuration.md#what-a-reload-does)).
