# Client compatibility

`test/interop/run.sh` runs real clients against a fresh build in CI on every
change. Tested:

| Client | Version | What is checked |
|---|---|---|
| OpenSSH `sftp`, `scp` | 9.6p1 (Ubuntu 24.04), 10.6p1 (built from source) | put, get, `put -p`, mkdir, rename, rm, rmdir, `reput` (also after a restart and after a `kill -9` of the server), `df -h`, `ls -l`; scp both ways; password login; `on_conflict = "version"`; `kill -9` of the client during an atomic upload; user certificates from `ssh-keygen -s` (trusted CA, `force-command=internal-sftp`, another principal refused, revoked after a reload, a KRL refused); host key rotation with `UpdateHostKeys` (the next key learned before `--finish`, the previous key forgotten after `--retire`; RSA with `HostKeyAlgorithms=rsa-sha2-256` and a one-command session); a host certificate with `@cert-authority`; `serve --ephemeral`: key and password logins with the details of its JSON line, the host key checked against its `known_hosts` line, SIGHUP ignored, the key and the data removed on SIGTERM; `limits@openssh.com`, by which `sftp` uploads in requests of 255 KiB; refused: symlink escape, `ln`, `ln -s` and exec (the Go tests check that a shell is) |
| paramiko | 5.0.0 | `put(confirm=True)` over an existing file, append mode, refused overwrite of existing bytes, owners in listings, read-only and upload-only users, password login, user name change within a connection refused; the plain host key while a host certificate is served |
| rclone | v1.75.0 | `copy` into an upload-only mount, `copy` of a changed file with full access, `about`, `sync` five times into a `version` mount; with a host certificate served, `known_hosts_file` with the plain key fails and `host_key_algorithms` fixes it |
| lftp | 4.9.2 | put, get, listing, `put -c` after an upload that broke off |
| PuTTY `psftp` | 0.81 | put, get, mv, ls, `reput` after an upload that broke off |
| promtool | 3.5.0 | `promtool check metrics` on the `/metrics` output of a server that served the clients above |
| HAProxy | 2.8.30 (Ubuntu 24.04) | As a load balancer that sends PROXY protocol headers ([below](#load-balancers)): OpenSSH `sftp`, paramiko and rclone through `send-proxy` (v1), `send-proxy-v2`, `send-proxy-v2` with TLVs (`unique-id`, `ssl`, `crc32c`) and Unix socket front ends (`UNKNOWN`, `LOCAL`), with `remote_addr`, `local_addr` and `proxy_addr` checked in the audit log; health checks (with a v1 or `LOCAL` header, one that waits for the banner, a bare connect) pass and leave no audit event; a proxy that is not trusted, and a trusted one without `send-proxy`, are refused |
| nginx | 1.24.0 (Ubuntu 24.04) | The stream module with `proxy_protocol on` (v1): OpenSSH `sftp`, paramiko and rclone, with the audit fields checked |

The same run sends v1 and v2 headers straight to gosftpd from an address it
does not trust (refused after the banner, `untrusted_proxy`), and runs
`gosftpd healthcheck` from a trusted loopback address (it sends a `LOCAL`
header) and from one that is not trusted.

OpenSSH `sftp` also logs in to atmoz mode, with the user specs of the
atmoz/sftp README: in a Go test against the server in process, and in the
`docker` CI job against the image on amd64 and arm64
(`test/docker/atmoz.sh`, see [migrate-from-atmoz.md](migrate-from-atmoz.md)).

Tried by hand, last on 2026-12-24 with a build of that day:

| Client | Version | What was tried |
|---|---|---|
| WinSCP | 6.7.2, under Wine 10 on Linux | [Its checklist](#winscp), by script and in the window; a 300 MB upload whose connection was cut goes on by itself and arrives whole |
| FileZilla | 3.66.5 on Linux | [Its checklist](#filezilla); names with spaces, umlauts, Cyrillic and emoji; keys and agent; 10 transfers at once; a server that is killed during eight uploads and started again at once: all go on by themselves and arrive whole |
| Cyberduck | `duck` 9.7.0 on Linux, its command line | [Its checklist](#cyberduck), as far as `duck` has the step |
| PuTTY | `psftp` and `pscp` 0.81 on Linux | `mput`, `rm`, password login, `pscp -sftp`; a server that is killed during uploads: `reput` completes them |
| sshfs | 3.7.3 | Create, append, replace, copy, rename, delete, change in place |

WinSCP, FileZilla and Cyberduck have a manual checklist below. Nobody has
tried them on Windows or macOS yet. Where a step says "record", the result
depends on the client's version and settings: write down what happened, so
that the next run can compare.

## Notes per client

### OpenSSH

- Key exchange is `mlkem768x25519-sha256` with OpenSSH 9.9 and newer, and
  `curve25519-sha256` otherwise. There is no SHA-1, CBC or DSA.
- `scp` uses the SFTP protocol (OpenSSH 9.0 and newer, or `scp -s`); legacy
  SCP (`scp -O`) is not supported.
- `reput` continues an interrupted upload; the part already on the server is
  never rewritten.
- `ls -l` shows the logged-in user as owner and group of every file.

### rclone

Use `--sftp-shell-type none` (or `shell_type = none` in the remote): gosftpd
runs no commands, so rclone cannot compute remote hashes and checks sizes and
times instead.

```sh
rclone copy ./reports :sftp,host=sftp.example.org,port=2022,user=partner,key_file=~/.ssh/id_ed25519,shell_type=none:
```

rclone uploads to a temporary `NAME.XXXX.partial` and then moves it into
place, over several connections; the `upload` permission covers this. Each
transfer and checker is a connection: keep `limits.max_connections_per_ip`
above `--transfers` plus `--checkers` (4 + 8 by default). With
`on_conflict = "rename"` a changed file becomes a copy (`a (1).txt`) and the
original stays; `rclone sync` and repeated `copy` runs therefore add a copy
each time the content differs. For folders that are synced, use
`on_conflict = "version"`: the file keeps its name and the previous content
goes to `.versions`, which `rclone sync` does not see and so does not try to
delete.

`--inplace` uploads directly to the final name. Do not use it with an account
that may delete files: when the source of an upload fails, rclone closes what
it has sent so far like a whole file and then deletes the name. If the upload
became a copy, that deletes the older file, since gosftpd cannot know that
rclone means the new one.

With `server.host_certificates = true`, rclone (like other Go programs)
prefers the certificate and fails with "ssh: no authorities for hostname"
when `known_hosts_file` holds only the plain host key. Add
`host_key_algorithms = ssh-ed25519` (the type of the key it knows), or a
`@cert-authority` line for the CA.

### paramiko

`SFTPClient.put(..., confirm=True)` checks the size of the uploaded file by
name; with the rename policy the check is answered for the copy
(`stat_redirect`), so it passes. `open(name, "a")` resumes a file.

paramiko keeps one host key per type and host, and does not learn new keys
from the server. During a host key rotation, it sees the new key at
`rotate --finish`; replace its `known_hosts` line then, or rotate to another
key type ([Rotation](configuration.md#rotation)).

### WinSCP

WinSCP uploads a file larger than 100 KiB as `NAME.filepart` and gives it its
name at the end. When the connection breaks, it connects again and goes on by
itself; the `upload` permission covers all of that. Three things follow from
how it does this:

- **It deletes the old file itself.** To replace a file with a large one,
  WinSCP removes `NAME` and then renames `NAME.filepart`. For gosftpd no
  conflict is left by then. A user who may delete files loses the old one,
  also under `on_conflict = "version"`, and under `rename` there is no copy. A
  user with the `upload` preset sees "Error deleting file … Permission
  denied", and the whole new file stays as `NAME.filepart`.
- **After a cancelled upload** WinSCP asks "Do you want to resume file
  transfer?". "Yes" goes on. "No" deletes the piece first, which the `upload`
  preset does not allow: the transfer fails with "Permission denied". Choose
  "Yes", or upload the file under another name.
- **Cancel closes the file normally**, so gosftpd takes the part that was sent
  for a finished upload: `NAME.filepart` stays, with `result = "ok"` in the
  audit log.

If gosftpd or its host crashed during an upload, WinSCP may say "Cannot close
remote file" when it goes on, and shows gosftpd's reason: "the end of this
unfinished upload was damaged and is cut off now; resume it again". Start the
upload once more: it sends what is missing.

To have gosftpd's conflict policy decide about large files, too, turn the
temporary name off: Preferences → Transfer → Endurance → "Enable transfer
resume/transfer to temporary filename for:" → **Disable**, in scripts `put
-resumesupport=off`. Then an upload over an existing file becomes `NAME (1)`,
or the old file is kept as a version. The price: after a broken connection
WinSCP starts over, and the whole file becomes `NAME (1)` beside the piece.

Before a release, check WinSCP by hand: gosftpd on Linux, WinSCP 6.x on Windows
with default settings, SFTP protocol, a user with the `upload` preset on
mount `inbox` and one with `full` on mount `files`.

| # | Step | Expected |
|---|---|---|
| 1 | First connection | The host key fingerprint WinSCP shows matches the one gosftpd printed at start. |
| 2 | Upload a 50 KiB file as `upload` | It appears under its name, without a `.filepart` (direct upload). |
| 3 | Upload a 5 MiB file as `upload` | WinSCP uses `.filepart` and renames it; no error, the file is complete, its time is the local one. |
| 4 | Upload the same files again as `upload` (`rename`) | WinSCP asks to overwrite. On "Yes" the 50 KiB file lands as `file (1).ext`. The 5 MiB file ends with "Error deleting file … Permission denied" and stays whole as `file.ext.filepart`. Both originals are unchanged. |
| 5 | As `upload`, delete and download a file, and rename one that somebody else uploaded | Refused with "Permission denied"; the session stays usable. |
| 6 | Upload a 50 KiB file into `files` with `on_conflict = "version"` as `full`, twice; then the same with a 5 MiB file and the temporary name turned off | The name keeps the new content; the old one is under `.versions/`, readable by typing the path. With the temporary name on, the old 5 MiB file is gone: `fs.remove` in the audit log. |
| 7 | Cancel a 1 GiB upload halfway, with `atomic_uploads = true` | No file under the final name; a `.filepart` with the part sent may remain, with `result = "ok"`. A `fs.upload` hook that excludes `*.filepart` does not fire. |
| 8 | Cut the connection during a large upload (pull the cable, or stop a relay in between) | WinSCP reconnects and goes on; the result is identical to the source, and no `.filepart` is left. |
| 9 | Synchronize a local folder to `files` (Commands → Synchronize) | Runs without errors; a second run finds nothing to do. |
| 10 | Check the audit log | Every step is there with `user`, `path` and `final_path`. |

### FileZilla

FileZilla speaks SFTP through `fzsftp`, its version of PuTTY's `psftp`. It
uploads straight to the final name, renames with the classic SFTP RENAME
(which in gosftpd never replaces a file) and resumes an upload by writing
from the size of the remote file. Transfers run in connections of their own,
two by default and at most ten, beside the one that shows the directory: well
under the default per-address limit of 16.

- In the Quickconnect bar, write `sftp://` in front of the host: without it,
  FileZilla tries FTP on every port but 22. In the Site Manager, choose the
  protocol SFTP.
- After a broken connection it tries again at once, three times in all, and
  goes on where the file ends. While the server is away, these are over within
  about a second, and the file is under "Failed transfers": "Reset and requeue
  files", start the queue, and choose "Resume".
- Choose "Resume" only after a transfer that broke off, not to add to a file
  or to replace it. gosftpd refuses it for every file but the user's own
  unfinished one, and FileZilla shows only "permission denied".
- "Overwrite" follows `on_conflict`: under `rename` each one makes a copy. For
  folders in which people replace files, use `version`.
- A saved password that is no longer right fails once per connection and
  attempt, so a long queue soon has the address banned. FileZilla then shows
  "Remote side unexpectedly closed network connection". A key that the server
  refuses counts twice where passwords are allowed, because FileZilla sends an
  empty password after it.
- "File permissions…" reports success and changes nothing: gosftpd ignores
  chmod.

Before a release, check it by hand: gosftpd on Linux, FileZilla 3.x (any
system) with default settings, protocol SFTP, a user with the `upload`
preset on mount `inbox` and one with `full` on mount `files`.

| # | Step | Expected |
|---|---|---|
| 1 | First connection | The fingerprint FileZilla shows for the unknown host key matches the one gosftpd printed at start. |
| 2 | Upload a 5 MiB file as `upload` | The file is complete under its name. |
| 3 | Upload the same file again as `upload`, choosing "Overwrite" when FileZilla asks | The upload succeeds and lands as `file (1).ext` (`on_conflict = "rename"`, the default); the original is unchanged; after a refresh both are listed. |
| 4 | As `upload`, delete and download a file, and rename one that somebody else uploaded | Refused with "Permission denied" in the message log; the session stays usable. |
| 5 | As `full`, stop a 1 GiB upload with the toolbar's "Process Queue" button ("Disconnect" ends only the connection that shows the directory), then start the queue again and choose "Resume" | It goes on where it stopped; the result is identical to the source (compare checksums). |
| 6 | As `full`, rename a file onto the name of another | Refused; both files are unchanged. |
| 7 | As `full`, create a directory, upload a few files into it, delete the directory | All three work; FileZilla removes the files first, then the directory. |
| 8 | As `full`, upload a folder of 1000 small files | All arrive; no "file is busy" and no refused connection. |
| 9 | Upload into `files` with `on_conflict = "version"` as `full`, twice, choosing "Overwrite" | The name keeps the new content; the old one is under `.versions/`. |
| 10 | Kill gosftpd during a large upload and start it again | FileZilla goes on by itself when gosftpd is back at once, and otherwise as described above for "Failed transfers"; the result is identical to the source. |
| 11 | Check the audit log | Every step is there with `user`, `path` and `final_path`. |

### PuTTY

`psftp` and `pscp -sftp` need no settings. `reput` goes on with an upload that
broke off, also after gosftpd was killed.

### Cyberduck

Cyberduck (also its command-line version `duck`) resumes an upload by
writing from an offset into the file opened without CREAT or TRUNC, which
gosftpd takes for a resume. It can set the modification time of uploaded
files and upload through a temporary name; both work with the `upload`
preset, because `write` allows setting times on and renaming files the user
has just created.

**It shows an unknown host key by its MD5 fingerprint**, such as
`5d:41:40:2a:bc:4b:2a:76:b9:71:9d:91:10:17:c5:92`, and gosftpd prints SHA256
only. This prints the MD5 fingerprint of a running server:

```sh
ssh-keyscan -p 2022 sftp.example.org 2>/dev/null | ssh-keygen -l -E md5 -f -
```

Run it on the server's own machine with `127.0.0.1` for the name: over the
network, an attacker in between could answer it, too.

Before a release, check it by hand: gosftpd on Linux, Cyberduck 9.x on macOS
or Windows with default settings, protocol SFTP, the same two users as for
FileZilla.

| # | Step | Expected |
|---|---|---|
| 1 | First connection | The MD5 fingerprint that Cyberduck shows for the unknown host key matches the one that the command above prints. |
| 2 | Upload a 5 MiB file as `upload` | The file is complete under its name. |
| 3 | Upload the same file again as `upload`, choosing "Overwrite" when Cyberduck asks | The upload succeeds and lands as `file (1).ext`; the original is unchanged; no error, also if Cyberduck checks the size or sets the time afterwards (STAT and SETSTAT of the name answer for the copy for 60 seconds). |
| 4 | Turn on "Upload with temporary filename" and "Preserve modification date" for uploads (Preferences → Transfers), upload a new file as `upload` | The file is complete under its name with the local modification time; no temporary file is left. |
| 5 | As `upload`, delete and download a file, and rename one that somebody else uploaded | Refused with "Permission denied"; the browser stays usable. |
| 6 | As `full`, interrupt a 1 GiB upload, start the transfer again and choose "Resume" | The result is identical to the source (compare checksums). |
| 7 | As `full`, interrupt a 1 GiB download and resume it | The result is identical to the file on the server. |
| 8 | As `full`, move a file onto the name of another in `files` with `on_conflict = "version"`, confirming the overwrite | The moved content has the name and no error is shown. Record where the old content went: to `.versions/` (a move with `posix-rename@openssh.com`), or removed first (`fs.remove` before `fs.rename` in the audit log). |
| 9 | Synchronize a local folder to `files` (File → Synchronize, direction Upload) with `on_conflict = "version"`, twice | Runs without errors; the second run finds nothing to do. |
| 10 | Check the audit log | Every step is there with `user`, `path` and `final_path`. |

### sshfs

sshfs lets programs work with the files as with local ones, which SFTP was
not made for. On a mount with the default `on_conflict = "rename"` a program
that saves over a file makes a copy, and one that changes a finished file in
place gets an I/O error. For files that programs edit, use a mount with
`on_conflict = "overwrite"` and a user with the `overwrite` permission. A
program that opens a file for reading and writing at once can write to it, but
not read from it: sshfs then shows it as empty. Do not keep databases on such
a mount, nor files that programs change in place.

### Load balancers

gosftpd reads the PROXY protocol header of the load balancers listed in
`server.trusted_proxies` and refuses headers from anyone else; see
[Behind a load balancer](configuration.md#behind-a-load-balancer).

- **HAProxy**: add `send-proxy-v2` (or `send-proxy` for v1) to the `server`
  line. Its default health check (`check`) sends a header too, `LOCAL` for
  v2 and a v1 line with HAProxy's own addresses for v1, and passes. A check
  that waits for the banner (`option tcp-check` with `tcp-check expect
  rstring ^SSH-2\.0-`) passes as long as HAProxy opens its connection
  itself; with `check port N` add `check-send-proxy`. An explicit
  `tcp-check connect` sends no header, so such a check times out: write
  `tcp-check connect send-proxy`. A check that only connects passes without
  a header, and gosftpd counts it as `no_version`.
- **HAProxy with a Unix socket front end**: its clients have no TCP address,
  so HAProxy sends `UNKNOWN` (v1) or `LOCAL` (v2), and gosftpd sees them as
  the proxy's own connections, with the proxy's address. If the hop before
  the socket knows the client, pass it on with PROXY protocol as well
  (`accept-proxy` on the `bind` line).
- **nginx**: the stream module (on Debian and Ubuntu the package
  `libnginx-mod-stream`) with `proxy_protocol on;` in the `server` block. It
  sends v1 only; gosftpd accepts both versions.

### Clients that append at offset 0

A client that opens a file with APPEND but writes at offset 0 (the Go
`pkg/sftp` client with `os.O_APPEND`) gets "existing data is immutable":
gosftpd serves writes in parallel and uses the offsets the client sends, so it
cannot move such writes to the end of the file.
