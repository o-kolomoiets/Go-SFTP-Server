# The desktop app

`gosftpd-gui` shares folders on your computer with people you choose, over
SFTP, without the command line. It runs the same gosftpd as the server
packages, in the background while its window is open, and changes it only
through gosftpd's own commands, so everything it does can also be done and
scripted in a terminal ([ADR 0013](adr/0013-desktop-gui.md)).

It is for a person at a desktop: a photographer taking files from a client,
a team taking a partner's upload. For a server that runs all the time, use
the [server packages](install.md) instead.

- [Install](#install): Linux, macOS
- [Share a folder](#share-a-folder)
- [What the other person does](#what-the-other-person-does)
- [People on another network](#people-on-another-network)
- [People and folders](#people-and-folders)
- [Activity](#activity)
- [Stop sharing](#stop-sharing)
- [Where it keeps its files](#where-it-keeps-its-files), and the commands
  behind each action
- [Troubleshooting](#troubleshooting)

## Install

Releases from v0.6.0 carry the app next to the server: the
[releases page](https://github.com/o-kolomoiets/go-sftp-server/releases) lists
`gosftpd-gui…` files for Linux (amd64) and macOS (Apple silicon). Each comes
with the gosftpd it runs, so it does not need the server package, and does
not use one that is installed. The release's `checksums.txt` lists them:
[verify it](install.md#verify-a-release) as for the server.

### Linux

Take the package of your system:

| System | File |
|---|---|
| Debian 12 and later, Ubuntu 24.04 and later | `gosftpd-gui_VERSION-1_amd64.deb` |
| Fedora 44 and later | `gosftpd-gui-VERSION-1.fc44.x86_64.rpm` |
| Rocky Linux, AlmaLinux or RHEL 9, with EPEL | `gosftpd-gui-VERSION-1.el9.x86_64.rpm` |
| Arch Linux | `gosftpd-gui-VERSION-1-x86_64.pkg.tar.zst` |

It uses the system's Qt 6, which the package manager installs with it.
Where the desktop's software center installs downloaded packages, opening
the file there installs it. In a terminal:

```sh
sudo apt install ./gosftpd-gui_*_amd64.deb          # Debian, Ubuntu
sudo dnf install ./gosftpd-gui-*.fc44.x86_64.rpm   # Fedora
sudo pacman -U ./gosftpd-gui-*-x86_64.pkg.tar.zst  # Arch
```

EL 9 has no Qt 6 of its own: it comes from EPEL, which needs the CRB
repository. On Rocky Linux and AlmaLinux 9:

```sh
sudo dnf install dnf-plugins-core epel-release
sudo dnf config-manager --set-enabled crb
sudo dnf install ./gosftpd-gui-*.el9.x86_64.rpm
```

On RHEL 9, enable CodeReady Builder and install EPEL as
[EPEL's guide](https://docs.fedoraproject.org/en-US/epel/getting-started/)
says, then install the package the same way.

Then start **gosftpd** from the applications menu, or `gosftpd-gui` in a
terminal. Run it as yourself: it refuses to run as root.

### macOS

The app needs macOS 14.4 or later on a Mac with Apple silicon (M1 or
newer); there is no build for Intel Macs.

1. Open `gosftpd-gui_VERSION_macos_arm64.dmg` and drag **gosftpd-gui** onto
   **Applications**.
2. Open it from Applications. The project has no Apple Developer ID, so
   the app is not notarized, and macOS refuses the first start: it says
   that it cannot verify the app (the wording differs between macOS
   versions). Close the message with **Done** or **OK**, not **Move to
   Trash**.
3. Open **System Settings**, **Privacy & Security**. Under **Security**,
   next to the message that gosftpd-gui was blocked, click **Open
   Anyway**.
4. Confirm with **Open Anyway** and your password or Touch ID: the app
   starts. macOS remembers this, so later starts need nothing until you
   install a new version.

The app is signed by its build without an identity (ad-hoc), so macOS can
still tell when its files were changed. Before you allow it, check the
`.dmg` against the release's verified `checksums.txt`, in Terminal:

```sh
grep 'macos_arm64\.dmg$' checksums.txt | shasum -a 256 -c -
```

When sharing starts, macOS may ask whether **gosftpd** may accept incoming
network connections: allow it, or people cannot connect. When you share a
folder in Desktop, Documents or Downloads, in iCloud Drive or on an
external disk, macOS asks once whether the app may access it.

## Share a folder

![The window before sharing: the folder Inbox, a person named partner with a public key, port 2022.](assets/gui-share.png)

1. **Add folder…** and choose the folder to share. Each folder is shared
   under its name, **Inbox** here. **People may upload** lets people add
   files; **Read only** lets them only download.
2. Under **People**, give the person a **Name**, and how they sign in:
   - a **Password**: type one, or **Generate…** a strong one. Send it to
     them by another way than the connection details, such as by phone.
   - their **Public key**, one line such as `ssh-ed25519 AAAA… partner`,
     which they [make and send you](#a-key-instead-of-a-password). Never
     accept a private key.
3. Under **Server**, the **Port** is 2022 unless you change it, and **When
   an upload has the name of an existing file** says what happens then:
   keep both (the new file gets another name, the default), refuse the
   upload, replace the old file, or replace it and keep the old one as a
   version.
4. **Start sharing**.

![The window while sharing: the connection details, with the host, port, user, host key fingerprint, known_hosts line and sftp command, each with a Copy button.](assets/gui-sharing.png)

The **Connection details** are what the person needs: the host, the port,
their user name and the command for OpenSSH's `sftp`. **Copy** puts one on
the clipboard. Send the **Host key fingerprint** with them: it lets them
check that they reached your computer and nobody in between. The
**known_hosts line** does the same for OpenSSH clients without asking.

At the bottom, the window shows this computer's addresses. People on the
same network use one of them as the host, or the host name. For everyone
else, see [People on another network](#people-on-another-network).

Sharing goes on while the window is open and the computer is awake: for a
long upload, turn automatic sleep off.

## What the other person does

They need a program that speaks SFTP, such as
[WinSCP](https://winscp.net) on Windows, [Cyberduck](https://cyberduck.io)
on macOS or [FileZilla](https://filezilla-project.org) on Windows, macOS
and Linux. In it they make a new connection and fill in what you sent:

| In their program | What goes there |
|---|---|
| Protocol | **SFTP**. Not FTP or FTPS: those are something else |
| Host or server | The **Host**, or the address of this computer that they can reach |
| Port | The **Port**, 2022: SFTP programs start with 22 |
| User name | The **User** |
| Password or key file | The password, or their own private key |

The first time, the program says that it does not know this server and
shows the fingerprint of its key, which begins with `SHA256:`. They compare
it with the **Host key fingerprint** you sent, and go on only when the two
are the same. Later the program checks it by itself, and warns when the key
is another one.

Then the shared folder is open, and they drag files into it. A person with
one folder sees its files at the top; a person with several sees each
folder as a directory of that name. Someone who may only upload sees the
names of the files but cannot open them, and a second upload of the same
name arrives next to the first, as `report (1).pdf`, unless you chose
something else in step 3.

In a terminal the **Command** does the same:
`sftp -P 2022 partner@HOST`, then `put report.pdf`. OpenSSH's `sftp` comes
with macOS, Windows 10 and later, and most Linux systems.

### A key instead of a password

With a key there is no password to send, guess or leak. The person makes a
pair of files once, in a terminal (**Terminal** on macOS, **PowerShell** on
Windows):

```sh
ssh-keygen -t ed25519
```

They keep `id_ed25519`, the private key, to themselves and give its place to
their SFTP program. They send you `id_ed25519.pub`: its one line is what
goes into **Public key**.

## People on another network

Someone who is not on your network comes in through your router:

1. **Forward the port.** In the router's settings, look for *Port
   forwarding*, *NAT* or *Virtual servers*, and send TCP port 2022 to this
   computer's address, port 2022. Have the router always give this computer
   the same address (often called a *DHCP reservation*), or the rule points
   nowhere one day.
2. **Let the port through this computer's firewall**, as on
   [your own network](#people-cannot-connect).
3. **Send your public address as the host.** The router's status page
   shows it, as the WAN or internet address. It may change from time to
   time; a dynamic DNS name, which many routers can set up, follows it.
4. **They compare the fingerprint,** which is the same for every address.
   The known_hosts line and the command name the host as your own network
   knows it.
5. **Try it from outside,** for example with a laptop on a phone's hotspot.

If the router's WAN address is not the address that a "what is my IP" site
shows, your provider puts several customers behind one address, and
forwarding a port cannot work. Ask the provider for a public address of your
own, or join both computers in a VPN, such as WireGuard or Tailscale, and
use this computer's address there as the host.

A port open to the internet is tried by strangers. Without a name and its
password or key they do not get in, and 10 failed logins within 10 minutes
block their address for 30 minutes. Still, use keys or generated passwords,
give each person only the access they need, and stop sharing when the files
have arrived.

## People and folders

While sharing, the window lists each person with what they may do:

- **Access…** sets, folder by folder: no access, read (download), upload
  (add new files), read and write (download, upload, replace), or full
  (also delete).
- **Password…** sets a new password.
- **Disable** stops the person signing in, and ends their open
  connections; **Enable** lets them in again. **Remove** deletes the
  person.
- **Add person** adds someone else, with access to every folder.

Folders can be added and switched to read only while sharing, and
removed while another one is left. Changes apply at once, without
disconnecting anyone else. A change that gosftpd applies only when it
starts again, such as a new folder where Landlock confines it, restarts it
at once when nobody is connected; while someone is, the window names who
and offers **Restart now**. When a change moves a
person's files, for example their only folder becomes one of two, the
window says how their paths change, so you can tell them.

## Activity

![The activity after an upload: partner uploaded /report.pdf, 49.2 kB.](assets/gui-activity.png)

**Activity** shows whether sharing runs, who is connected, and the latest
finished uploads, downloads and changes, newest first, with the time, the
person, what happened, the size and the file. Type in the filter to find a
person or a file. **Clear activity** hides what is listed now; the audit
log keeps every entry. Warnings from gosftpd are shown in plain words,
such as a shared folder that was moved or whose disk is not connected.

## Stop sharing

**Stop sharing** waits up to 30 seconds for connected people to finish,
then stops; **Stop now** ends their connections at once. Closing the
window stops sharing too: it asks first when someone is connected. The
app keeps the folders, the people and the host key: the next time you
open it, **Start sharing** shares them again, and people's programs
connect as before.

The app never leaves gosftpd running behind it: even when the app is
killed or crashes, gosftpd stops, as on `kill -TERM`. One copy runs per
user: starting it again shows a message instead.

## Where it keeps its files

The app keeps gosftpd's files in its state directory, with mode 0700:

| | Linux | macOS |
|---|---|---|
| State directory | `~/.config/gosftpd-gui` (`$XDG_CONFIG_HOME/gosftpd-gui` when that is set) | `~/Library/Application Support/gosftpd-gui` |

- `config.toml`, the configuration, and `users.d/`, a file per person;
- the host key, `ssh_host_ed25519_key`, and its `.pub`;
- `audit/audit.jsonl`, the [audit log](audit-log.md) of every sign-in,
  transfer and change.

The app's own settings, such as what **Clear activity** hid, are in
`gosftpd-gui.conf` next to the state directory.

Every action is a gosftpd command, with `--config` set to the state
directory's `config.toml`. You can run them yourself, with the app's
gosftpd (`/usr/libexec/gosftpd-gui/gosftpd`, on Arch
`/usr/lib/gosftpd-gui/gosftpd`, on macOS
`gosftpd-gui.app/Contents/MacOS/gosftpd`). Quit the app first: it reads
the configuration when it opens, and **Start sharing** writes the folders
its window shows, which would undo a change made meanwhile.

| In the app | gosftpd command |
|---|---|
| Start sharing, with folders and a port | `gosftpd init --force …`, then `gosftpd serve --config …` |
| Add a person with a password | `gosftpd user add NAME --password-stdin --write --access FOLDER=PERM` |
| Add a person with a public key | `gosftpd user add NAME --key 'ssh-ed25519 …' --write --access FOLDER=PERM` |
| Access… | `gosftpd user set NAME --access FOLDER=PERM` |
| Password… | `gosftpd user set NAME --password-stdin` |
| Disable, Enable, Remove | `gosftpd user disable NAME`, `user enable NAME`, `user remove NAME` |
| The lists in the window | `gosftpd config show --json`, `gosftpd user list --json` |

To start from scratch, quit the app and delete the state directory: the
next start creates a new host key, which people's programs will warn
about.

## Troubleshooting

- **"Error: Could not listen on …. Another program may use port 2022:
  choose another port."**: another program, perhaps another SFTP server,
  listens on that port.
  Choose another **Port** and **Start sharing** again.
- **macOS says the app is damaged or cannot be opened**: download the
  `.dmg` again and check it against `checksums.txt`, then follow the steps
  under [macOS](#macos).
- **A shared folder on macOS shows no files to people**: macOS has not
  given the app access to it. Allow it in System Settings, Privacy &
  Security, Files and Folders, then stop and start sharing.
- **An error from gosftpd**: the window shows it as gosftpd wrote it, with
  gosftpd's full output below the message; the
  [operations guide](operations.md) and the
  [configuration reference](configuration.md) explain them.

### People cannot connect

What their program says tells you where to look. **"Connection refused"** or
**"timed out"** means that they did not reach gosftpd:

1. The bottom of the window says **Sharing on port …**. If not, press
   **Start sharing**.
2. They use the right port: 2022, not 22.
3. They use an address that leads to this computer. On your own network,
   take one of the addresses from the bottom of the window: the host name
   does not work from every device. From elsewhere, see
   [People on another network](#people-on-another-network).
4. This computer's firewall lets the port in:
   - **macOS:** in System Settings, Network, Firewall, the firewall is off or
     its options allow gosftpd.
   - **Ubuntu:** when `sudo ufw status` says active, run
     `sudo ufw allow 2022/tcp`.
   - **Fedora Workstation** lets ports above 1024 in. **Fedora Server, Rocky
     Linux, AlmaLinux and RHEL** do not: run
     `sudo firewall-cmd --permanent --add-port=2022/tcp`, then
     `sudo firewall-cmd --reload`.
   - **Debian and Arch Linux** have no firewall unless you set one up.

**"Permission denied"**, **"authentication failed"** or a connection that
closes at once means that they did reach it: the user name, the password or
the key is not the one in the window, you disabled the person, or their
address is blocked for 30 minutes after 10 failed logins. The app then lists
a warning under **Activity**.

The app is new in v0.6.0. Report what does not work as you expected in
[an issue](https://github.com/o-kolomoiets/go-sftp-server/issues).
