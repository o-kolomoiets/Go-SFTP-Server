# The desktop app

Share folders on your computer with people you choose, without the command
line. They put files into a folder, or take files out, with a program such
as FileZilla or WinSCP, straight from their computer to yours.

It is for a person at a desktop: a photographer taking files from a client,
a team taking a partner's upload. It shares while its window is open. For a
server that runs all the time, use the [server packages](install.md)
instead.

This page describes the app as it is from the release candidate v0.6.0-rc.4
on; the window of v0.6.0-rc.2 looks different. To build it from the source,
run `make gui`, then `bin/gosftpd-gui --gosftpd bin/gosftpd`
([development.md](development.md) says what that needs).

- [Install](#install): Linux, macOS, updates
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

Releases from v0.6.0 carry the app next to the server; until v0.6.0 is out,
its release candidates do. The
[releases page](https://github.com/o-kolomoiets/go-sftp-server/releases)
lists `gosftpd-gui…` files for Linux (amd64: a PC with an Intel or AMD
processor) and for Macs with Apple silicon. There is none for Windows yet,
but people on Windows can connect to you all the same: only the computer
that shares needs the app.

Each file brings the gosftpd it runs, so you need no server package. In the
names below, VERSION is the release's version, such as 0.6.0.

### Linux

Download the package of your system:

| System | File |
|---|---|
| Debian 12 and later, Ubuntu 24.04 and later | `gosftpd-gui_VERSION-1_amd64.deb` |
| Fedora 44 and later | `gosftpd-gui-VERSION-1.fc44.x86_64.rpm` |
| Rocky Linux, AlmaLinux or RHEL 9, with EPEL | `gosftpd-gui-VERSION-1.el9.x86_64.rpm` |
| Arch Linux | `gosftpd-gui-VERSION-1-x86_64.pkg.tar.zst` |

To check it before you install it, download `checksums.txt` from the same
release into the same folder and run
`sha256sum --check --ignore-missing checksums.txt` there: it prints the
package's name and `OK`. [Verify a release](install.md#verify-a-release) says
how to check also that `checksums.txt` is the project's.

Then open a terminal, go to the folder with the file, such as with
`cd ~/Downloads`, and run the command for your system. It also installs the
Qt 6 libraries that the app uses.

**Debian and Ubuntu:**

```sh
sudo apt install ./gosftpd-gui_*_amd64.deb
```

On Debian, `sudo` may tell you that you are not allowed to use it. This asks
for root's password instead of yours:

```sh
su - -c "apt install $PWD/gosftpd-gui_*_amd64.deb"
```

**Fedora:**

```sh
sudo dnf install ./gosftpd-gui-*.fc44.x86_64.rpm
```

**Rocky Linux and AlmaLinux 9** take Qt 6 from EPEL, which needs the CRB
repository:

```sh
sudo dnf install dnf-plugins-core epel-release
sudo dnf config-manager --set-enabled crb
sudo dnf install ./gosftpd-gui-*.el9.x86_64.rpm
```

On RHEL 9, enable CodeReady Builder and install EPEL as
[EPEL's guide](https://docs.fedoraproject.org/en-US/epel/getting-started/)
says, then run the last of these commands.

**Arch Linux:**

```sh
sudo pacman -U ./gosftpd-gui-*-x86_64.pkg.tar.zst
```

Now start **gosftpd** from the applications menu, or `gosftpd-gui` in a
terminal. Run it as yourself: it refuses to run as root.

### macOS

The app needs macOS 14.4 or later on a Mac with Apple silicon (M1 or
newer); there is no build for Intel Macs. The project has no Apple Developer
ID, so macOS cannot tell you who made the app. That is why you check the
download yourself, and why macOS refuses the first start.

1. Download `gosftpd-gui_VERSION_macos_arm64.dmg` and `checksums.txt` from
   the release.
2. Check the `.dmg` before you open it, in **Terminal**:

   ```sh
   cd ~/Downloads
   grep 'macos_arm64\.dmg$' checksums.txt | shasum -a 256 -c -
   ```

   It prints the name of the `.dmg` and `OK`. If it says anything else, do
   not open the file: download both again. [Verify a
   release](install.md#verify-a-release) says how to check also that
   `checksums.txt` is the project's.
3. Open the `.dmg` and drag **gosftpd-gui** onto **Applications**.
4. Open **gosftpd-gui** from Applications. macOS says that it cannot verify
   the app (the wording differs between macOS versions). Close the message
   with **Done** or **OK**, not **Move to Trash**.
5. Open **System Settings**, **Privacy & Security**. Under **Security**,
   next to the message that gosftpd-gui was blocked, click **Open
   Anyway**.
6. Confirm with **Open Anyway** and your password or Touch ID: the app
   starts. macOS remembers this until you install a new version.

When sharing starts, macOS may ask whether **gosftpd** may accept incoming
network connections: allow it, or people cannot connect. When you share a
folder in Desktop, Documents or Downloads, in iCloud Drive or on an
external disk, macOS asks once whether the app may access it.

### Update or remove the app

To update, quit the app and install the new version the same way. On a Mac,
let the new app replace the old one in Applications, then allow it again as
in steps 4 to 6. Your folders, the people and the host key stay.

To remove it: `sudo apt remove gosftpd-gui` on Debian and Ubuntu,
`sudo dnf remove gosftpd-gui` on Fedora and EL 9, `sudo pacman -R gosftpd-gui`
on Arch Linux; on a Mac, move **gosftpd-gui** from Applications to the
Trash. The folders you shared stay as they are. The app's own files stay
too, with the people and the activity: [Where it keeps its
files](#where-it-keeps-its-files) says which to delete.

## Share a folder

![The window before sharing: the folder Inbox, a person named partner with a public key, port 2022.](assets/gui-share.png)

1. **Add folder…** and choose the folder to share.
   - With **People may upload**, a new person puts files into it. They see
     the names of what is there, but cannot open or delete it.
   - With **Read only**, they only download.

   With several folders, people see each as a directory with the name that
   the window shows. It holds only letters from a to z, digits, spaces, dots,
   hyphens and underscores. When the folder's own name has others, or
   another folder has the same, the window asks for a name and suggests one:
   `Ubergabe` for Übergabe. The window refuses a folder that cannot be
   shared, and says why: one that you have no permission to open, and your
   whole home folder, which holds the app's own keys. A folder and one inside
   it cannot both be shared: the window asks whether to share the new one
   instead. A folder that you may not write to yourself becomes **Read
   only**.
2. Under **People**, give the person a **Name** and say how they sign in.
   They type the name as their user name. The window says below it which
   names can be used, and suggests one when yours cannot: `ben.miller` for
   Ben Miller.
   - A **Password**: type one, or **Generate…** a strong one. The app shows a
     generated password only once, in a window of its own: **Copy password**,
     and send it before you copy anything else. Do not put it into the message
     with the connection details: send it in one of its own or, better, another
     way, such as by phone. The app does not refuse a weak password.
   - Their **Public key**, one line such as `ssh-ed25519 AAAA… partner`,
     which they [make and send you](#a-key-instead-of-a-password). It is not
     a secret. Never accept a private key.
3. Under **Server**, the **Port** is 2022 unless you change it, which you can
   while you do not share. **When an upload has the name of an existing file**
   says what happens then:
   - keep both, the default: the new file gets another name;
   - refuse the upload;
   - replace the old file. The old file is gone as soon as the upload begins,
     also when it breaks off. This works only for people with read and write
     or full access; anyone else's upload is then refused;
   - replace it and keep the old one as a version, in the hidden folder
     `.versions` inside the shared one. The old file stays in its place until
     the new one has arrived.
4. **Start sharing**. With several folders, the window first asks what the
   person may do in each. For someone who both uploads and downloads,
   choose **Read and write**, there or later under **Access…**
   ([People and folders](#people-and-folders)).

![The window while sharing: the connection details of partner, with the host, this computer's address, the port, the host key fingerprint, the known_hosts line and the sftp command, each with a Copy button, and Copy all next to the user.](assets/gui-sharing.png)

The window goes on to the **Connection details**: what the person needs to
connect. Choose them under **User**, press **Copy all** and paste what it
copied into a message to them. A password is not in it: send that another
way, such as by phone. **Copy** next to a line copies only that one.

- **Host** is the name of this computer. When a program on your network does
  not find it, the first of **This computer's addresses** goes in its place,
  then the next. For everyone else, see [People on another
  network](#people-on-another-network).
- **Host key fingerprint** lets the person check that they reached your
  computer and nobody in between.
- **known_hosts line** does the same for OpenSSH's `sftp`, without a
  question: the person adds it, as one line, to the file `known_hosts` in the
  folder `.ssh` of their home folder.
- **Command** is what they type in a terminal instead of using a program with
  a window.

Sharing goes on while the window is open and the computer is awake: for a
long upload, turn automatic sleep off. `gosftpd-gui --start-sharing` starts
sharing as soon as the app opens, once a folder has been shared before: use
it as the command among your desktop's startup programs.

## What the other person does

They need a program that speaks SFTP, such as
[WinSCP](https://winscp.net) on Windows, [Cyberduck](https://cyberduck.io)
on macOS or [FileZilla](https://filezilla-project.org) on Windows, macOS
and Linux. In it they make a new connection and fill in what you sent:

| In their program | What goes there |
|---|---|
| Protocol | **SFTP**. Not FTP or FTPS: those are something else. (FileZilla's Quickconnect bar has no such field: there they write `sftp://` in front of the host) |
| Host or server | The **Host**, or one of the addresses |
| Port | The **Port**, 2022: SFTP programs start with 22 |
| User name | The **User** |
| Password or key file | The password, or their own private key |

The first time, the program says that it does not know this server and
shows the fingerprint of its key, which begins with `SHA256:`. They compare
it with the **Host key fingerprint** you sent, and go on only when the two
are the same. Later the program checks it by itself, and warns when the key
is another one. Cyberduck shows a fingerprint of the older kind, 16 pairs of
letters and digits with colons between them: [this
command](interop.md#cyberduck), typed on your computer, prints yours.

Then the shared folder is open, and they drag files into it. A person with
one folder sees its files at the top; a person with several sees each
folder as a directory of that name. Someone who may only upload sees the
names of the files but cannot open them, and a second upload of the same
name arrives next to the first, as `report (1).pdf`, unless you chose
something else in step 3.

**WinSCP does that in its own way** for files over 100 KB. It uploads them as
`report.pdf.filepart`, deletes the file they are to replace, and renames them.
A person with full access thus replaces your file, whatever you chose in step
3. One who may only upload gets "Error deleting file", and the new file stays
in your folder, whole, as `report.pdf.filepart`: rename it by hand. They avoid
both by giving the file another name, or by [turning the temporary name
off](interop.md#winscp).

**When an upload breaks off**, what has arrived stays in your folder under
the name of the file, and **Activity** says *Upload cut off: the file may be
incomplete*. (WinSCP adds `.filepart` to the name of a larger file until all
of it is there.) The person can go on in two ways:

- **Resume** it, which many programs offer: that adds the rest to the piece,
  also when you stopped sharing in between. Only the person who sent the
  piece can do that. (When they cancelled the upload themselves, it looks
  finished to gosftpd: they can resume it for an hour, and only while you
  keep sharing.) When you had a file of that name before, they should
  start over instead: the piece is not under that name then, unless you
  chose to replace the old file, and gosftpd refuses to add the rest of the
  new `film.mov` to your old one.
- **Start over.** What becomes of the piece is your choice for existing
  files:
  - keep both: the whole file arrives next to the piece, as `film (1).mov`.
    Delete the piece;
  - refuse the upload: delete the piece first, or the new upload is refused;
  - replace the old file: the whole file takes the place of the piece. Not
    for people who may only upload, who cannot replace a file: they are
    refused until you delete the piece;
  - replace it and keep a version: the whole file takes the place of the
    piece, also for people who may only upload, and the piece goes to
    `.versions`. When you had a file of that name, it is still there and
    there is no piece.

In a terminal the **Command** does the same:
`sftp -P 2022 partner@HOST`, then `put report.pdf`, or `reput report.pdf` to
resume an upload that broke off. OpenSSH's `sftp` comes with macOS, Windows 10
and later, and most Linux systems.

### A key instead of a password

With a key there is no password to send, guess or leak. The person makes a
pair of files once, in a terminal (**Terminal** on macOS, **PowerShell** on
Windows), and prints the public one:

```sh
ssh-keygen -t ed25519
cat ~/.ssh/id_ed25519.pub
```

The first command asks where to keep the key: Enter takes the usual place,
the folder `.ssh` in their home folder. It also asks for a passphrase that
protects the key, which may stay empty. They send you the line that the
second one prints: that is what goes into **Public key**. The other file,
`id_ed25519`, is the private key. They keep it to themselves and choose it as
the key file in their SFTP program (WinSCP offers to convert it to its own
format).

## People on another network

Someone who is not on your network comes in through your router:

1. **Forward the port.** In the router's settings, look for *Port
   forwarding*, *NAT* or *Virtual servers*, and send TCP port 2022 to this
   computer's address, port 2022. Have the router always give this computer
   the same address (often called a *DHCP reservation*), or the rule points
   nowhere one day.
2. **Let the port through this computer's firewall**, as on
   [your own network](#people-cannot-connect).
3. **Send your public address as the host,** in place of the one that **Copy
   all** copied. The router's status page shows it, as the WAN or internet
   address. It may change from time to time; a dynamic DNS name, which many
   routers can set up, follows it.
4. **They compare the fingerprint,** which is the same for every address.
   The known_hosts line is of no use to them: it names only the host and
   the addresses of your own network.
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

Once you have shared a folder, the window lists each person with what they
may do. Every change is saved at once, also while not sharing:

- **Access…** sets, folder by folder: no access, read (download), upload
  (add new files and folders), read and write (download, upload and rename),
  or full (also delete). What an upload over an existing file does is the choice
  under **Server**.

  Someone who may only upload can neither read, change nor delete what is
  there. They can finish an upload of theirs that broke off, and rename a
  file for an hour after they uploaded it.
- **Password…** sets a new password, typed or generated.
- **Disable** stops the person signing in; **Enable** lets them in again.
  **Remove** deletes the person.
- **Add person** adds someone else. With one folder, they may upload to it,
  or download from it when it is read-only; with several, the window asks
  what they may do in each.

**Disable** and **Remove** end the person's connections at once, and cut
what they are uploading. So does a new password when they signed in with the
old one. When they are connected, the window says so before it does any of
the three.

**Folders** can be added and switched between **People may upload** and
**Read only**, also while sharing, and removed while another one is left.

- Nobody may use a folder that you add until you give them access to it,
  under **Access…**.
- Someone who may only upload to a folder can do nothing with it once you
  make it read-only: the window names them. Choose **Read** for them under
  **Access…**.
- Removing a folder only stops sharing it: its files stay where they are.

**When you move or rename a shared folder**, or its disk is not connected,
the window says *not found* next to it within about ten seconds, and stops
sharing it. The other folders stay shared. **Find…** shares it from its new
place, and the people who may use it keep their access. When it comes back
to its old place, the window shares it again by itself. When another folder
takes its name and place, that one is shared instead, and the window says so:
look whether it holds only what those people may have.

Someone who was connected before keeps the folder that you moved until they
disconnect: the window names them.

**When a change applies.** At once for everyone who connects from then on.
Two things can wait, and the window says below its buttons which, and for
whom:

- Someone who is connected keeps the access they had until they disconnect.
  Some programs stay connected when they are done: gosftpd ends a connection
  after 15 minutes without use.
- Some changes need gosftpd to start again, such as a new folder on Linux,
  where Landlock, a protection in the kernel, keeps gosftpd inside the
  folders it shared when it started. The app does that by itself as soon as
  nobody is connected.

**Restart now** does not wait until nobody is connected. When someone is, it
asks first, then gives them up to 30 seconds to finish; pressed again, it
cuts them off.

When a change moves a person's files, for example when their only folder
becomes one of two, the window asks first and says how their paths change, so
that you can tell them.

## Activity

![The activity after an upload: the time, partner, Uploaded, 49.2 kB, the folder Inbox, the file /report.pdf.](assets/gui-activity.png)

**Activity** shows whether sharing runs, who is connected, and the latest
uploads, downloads and changes, also refused and failed ones, newest first,
with the time, the person, what happened, the size, the folder and the file.
It lists the failed sign-ins of the people in your list too, with the
address they came from.

- **An upload or download is listed once it ends,** not while it runs. The
  size of a resumed one is that of the rest.
- **"Uploaded" and "Downloaded" do not always mean complete.** When the person
  stops a transfer themselves, with Cancel or Ctrl+C, their program ends it as
  if it were finished: compare the size.
- It holds the latest 2,000 entries. When there are older ones, the window
  says so and names the file that has them all, the activity log.
- **The filter** finds a person, a folder, a file or what happened, or
  several of them: `anna report` finds what anna did with files that have
  "report" in their name.
- **Clear activity** hides everything so far, also the warnings and what the
  filter leaves out. The activity log keeps every entry.

gosftpd's latest ten **Warnings** stand below, with the time and how often
each came: the common ones in plain words, such as an address that is blocked
after failed logins, others as gosftpd wrote them.

## Stop sharing

**Stop sharing** asks first when someone is connected, then waits up to 30
seconds for them to finish. **Stop now** does not wait: it asks, then ends their
connections at once, which cuts what they are uploading. Closing the window
stops sharing too: it asks as **Stop sharing** does, and stays open while they
finish. The app keeps the folders, the people and the host key: the next time
you open it, **Start sharing** shares them again, and people's programs connect
as before.

The app never leaves gosftpd running behind it: even when the app is
killed or crashes, gosftpd stops by itself. One copy runs per user:
starting it again shows a message instead.

## Where it keeps its files

The app keeps gosftpd's files in its state directory, with mode 0700:

| | Linux | macOS |
|---|---|---|
| State directory | `~/.config/gosftpd-gui` (`$XDG_CONFIG_HOME/gosftpd-gui` when that is set) | `~/Library/Application Support/gosftpd-gui` |

- `config.toml`, the configuration, and `users.d/`, a file per person;
- the host key, `ssh_host_ed25519_key`, and its `.pub`;
- `audit/audit.jsonl`, the activity log, with every sign-in, transfer and
  change: gosftpd's [audit log](audit-log.md). It grows with every transfer:
  to start a new one, stop sharing and delete it, or have logrotate cut it
  with `copytruncate` ([Rotation](audit-log.md#rotation)).

The app's own settings, such as what **Clear activity** hid, are in
`gosftpd-gui.conf` next to the state directory.

It runs the same gosftpd as the server packages, in the background while its
window is open, and changes it only through gosftpd's own commands
([ADR 0013](adr/0013-desktop-gui.md)). So everything it does can also be done
and scripted in a terminal: every action is a gosftpd command on the state
directory's `config.toml`, which `--config` names (`--out` for `init`), with
the app's gosftpd (`/usr/libexec/gosftpd-gui/gosftpd`, on Arch
`/usr/lib/gosftpd-gui/gosftpd`, on macOS
`gosftpd-gui.app/Contents/MacOS/gosftpd`).

You can change the files yourself, with these commands or an editor. Quit the
app first: it reads them when it opens. If you change them while it is open,
it does not undo that. Before each change of its own it compares the files
with what its window shows; when they differ, it changes nothing, says so and
shows them as they are now. Only **Disable** and **Remove** go through all
the same: they take access away.

| In the app | gosftpd command |
|---|---|
| Start sharing | `gosftpd init --force --out CONFIG --state-dir DIR --dir FOLDER=PATH --listen :2022 …` the first time and when the port changed, then `gosftpd serve --config CONFIG …` |
| Add, remove or switch a folder; the choice for existing files | `gosftpd init --force …` again. Before a folder goes, `gosftpd user set NAME --access …`, or `--no-access`, for each person who had it |
| Add a person with a password | `gosftpd user add NAME --password-stdin --write --access FOLDER=PERM`; before the first one, `gosftpd init --force … --password-logins` |
| Add a person with a public key | `gosftpd user add NAME --key 'ssh-ed25519 …' --write --access FOLDER=PERM` |
| Access… | `gosftpd user set NAME --access FOLDER=PERM`, or `--no-access` |
| Password… | `gosftpd user set NAME --password-stdin` |
| Disable, Enable, Remove | `gosftpd user disable NAME`, `user enable NAME`, `user remove NAME`; after the last person with a password, `gosftpd init --force …` without `--password-logins` |
| Any change while sharing | then a reload, `kill -HUP` |
| Restart now | `gosftpd config validate --check-fs`, then `kill -TERM` and `gosftpd serve` again |
| Stop sharing, Stop now | `kill -TERM` once, or twice |
| The lists in the window | `gosftpd config show --json`, `gosftpd user list --json` |

PERM is `read`, `upload`, `readwrite` or `full`.

**Settings you add to `config.toml` by hand, such as limits, last only until
the app writes the file again.** It does when you change a folder, the port
or the choice for existing files, and when the first person with a password
comes. The app names them when it opens, and before it writes the file it
asks whether to drop them; after **No**, nothing has changed. Comments in
the file go without a question, also when the last person with a password is
removed. For a server with settings of its own, use [gosftpd without the
app](install.md).

To start from scratch, quit the app and delete the state directory (on
Linux, `rm -r ~/.config/gosftpd-gui`): the next start creates a new host
key, which people's programs will warn about.

## Troubleshooting

- **"Could not listen on …. Another program may use this port: choose
  another one."**: another program, perhaps another SFTP server, listens on
  that port. Choose another **Port**, **Start sharing** again, and tell the
  people the new one. Some programs then ask about the host key again: the
  fingerprint is the same.
- **"This system keeps ports below 1024 for itself"**: choose a **Port** of
  1024 or more, such as 2022.
- **"The folder … was not found"**: a shared folder was moved, renamed or
  deleted, or its disk is not connected. When you moved it, press **Find…**
  next to it and choose where it is now. When its disk was not connected,
  connect it; if you were not sharing, press **Start sharing** then. Remove a
  folder that is gone for good. When it was the only one, first add another
  folder and give each person access to it under **Access…**.
- **"You have no permission to open the folder …"**: the folder belongs to
  another user of this computer, or its permissions keep you out. Its owner
  can change that; else choose another folder. While such a folder is in the
  list, sharing does not start: press **Remove** next to it to share the
  others. When it is the only one, first add another folder and give each
  person access to it under **Access…**. A folder that you lose the
  permission for while you share it is named too, and the others stay shared.
  Whoever is connected may keep that folder until they disconnect: the window
  names them, and **Stop sharing** ends their connections.
- **"The disk of the folder … does not answer"**, a warning under
  **Activity**: the folder is on a network drive whose server is gone, or on
  a disk that fails. The other folders stay shared, and what you change
  applies as always. People can use the folder again once its disk answers:
  gosftpd then looks at it by itself, and the warning goes away. **Stop
  sharing** can take longer meanwhile. On macOS the reason may also be a
  question on the screen, whether the app may use the folder: answer it.
- **"gosftpd does not answer"** after a change: it is saved, but gosftpd did
  not say within 20 seconds that it uses it. **Stop now**, then **Start
  sharing**, applies it.
- **macOS says the app is damaged or cannot be opened**: download the
  `.dmg` again and check it against `checksums.txt`, then follow the steps
  under [macOS](#macos).
- **On macOS, sharing does not start and says "operation not permitted"**,
  or a shared folder shows no files to people: macOS has not given the app
  access to that folder, as it asks before a program may use Documents,
  Desktop, Downloads or another disk. Allow it in System Settings, Privacy &
  Security, Files and Folders, then start sharing again.
- **"… because of an error in gosftpd"**, a warning under **Activity**: a
  bug ended somebody's connection, or something that gosftpd does in the
  background. Sharing goes on, and they can connect again. Copy the warning
  into [an issue](https://github.com/o-kolomoiets/go-sftp-server/issues).
- **"… an error in gosftpd kept it from reading its configuration to the
  end"** after a change: it is saved, but nobody knows how much of it applies
  already. **Stop sharing**, then **Start sharing**, applies all of it.
  Please report this one too.
- **"Refused to upload: they can add to the end of their own unfinished
  uploads only"** under **Activity**, although the piece is theirs: they had
  stopped that upload themselves, so it counts as finished once an hour has
  passed or you stopped sharing in between. Delete the piece, and let them
  send the whole file again.
- **An error from gosftpd**: the window shows it as gosftpd wrote it, with
  gosftpd's full output below the message; the
  [operations guide](operations.md) and the
  [configuration reference](configuration.md) explain them.

### People cannot connect

What their program says tells you where to look.

**"Connection refused"** or **"timed out"** means that they did not reach
gosftpd:

1. The first line under **Activity** says **Sharing**. If not, press **Start
   sharing**.
2. They use the right port: 2022, not 22.
3. They use an address that leads to this computer. On your own network,
   take one of **This computer's addresses** under **Connection details**:
   the host name does not work from every device. From elsewhere, see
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

**"Permission denied"** or **"authentication failed"** means that they
reached it, but could not sign in. **Activity** says why, such as *Could not
sign in: wrong password or key*. When it lists nothing, the user name is not
one in your list, or their program sent neither a password nor a key.

**"Connection reset"**, or a connection that closes at once, means that their
address is blocked: after 10 failed logins within 10 minutes it is, for 30
minutes. A warning under **Activity** says so. **Stop sharing**, then **Start
sharing**, lifts it at once.

The app is new in v0.6.0. Report what does not work as you expected in
[an issue](https://github.com/o-kolomoiets/go-sftp-server/issues).
