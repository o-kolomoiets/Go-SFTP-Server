# Audit log

gosftpd writes one JSON line per action that succeeds or is refused, not per
packet. Transfers are logged when they end. The operational log (stderr) is
separate.

```json
{"time":"2026-10-08T11:20:42.518204731Z","level":"INFO","msg":"audit","conn_id":"4b1d0c9e2f7a8b36","remote_addr":"203.0.113.7:53122","local_addr":"192.0.2.10:2022","user":"partner","session_id":"9f3c2a17d0b4e6a1","schema":1,"event":"fs.upload","mount":"inbox","path":"/inbox/report.pdf","final_path":"/inbox/report (1).pdf","conflict":"renamed","open_flags":"WRITE+CREAT+TRUNC","bytes":300000,"duration_ms":412,"result":"ok"}
```

Configure it in `[audit]` ([configuration.md](configuration.md#audit)):
`output` (stdout or a file), `events` (categories) and `on_error`.

## Read it

The packages and the archive install write it to
`/var/log/gosftpd/audit.jsonl`. With `output = "stdout"` it is in the journal,
in `docker logs` or on the terminal instead. [jq](https://jqlang.org) answers
most questions, such as who uploaded what yesterday:

```sh
sudo jq -r --arg day "$(date -u -d yesterday +%F)" \
  'select(.event == "fs.upload" and .result == "ok" and (.time | startswith($day)))
   | [.time, .user, .mount, .final_path, .bytes] | @tsv' \
  /var/log/gosftpd/audit.jsonl.1 /var/log/gosftpd/audit.jsonl
```

- `time` is in UTC, and so is the day.
- `audit.jsonl.1` is the log before the last [rotation](#rotation); leave it
  out if you have none.
- `ok` means that the client closed the file. A client that somebody stops with
  Ctrl-C does that too, so compare the size when it matters.

Why somebody cannot log in is in
[operations.md](operations.md#somebody-cannot-log-in).

## Fields

Every line has `time`, `level`, `msg` (`"audit"`), `schema` and `event`, and,
once known, the context fields:

| Field | Meaning |
|---|---|
| `conn_id` | Random ID of the SSH connection (16 hex digits). |
| `remote_addr`, `local_addr` | Client and server address. Behind a trusted proxy (`server.trusted_proxies`), the client and the address it connected to as the PROXY protocol header names them; for the proxy's own connections (`LOCAL`, `UNKNOWN`) and before the header is read, the proxy's and the socket's. |
| `proxy_addr` | The trusted proxy the connection came from (the TCP peer), on every event of such a connection, refusals included. With `LOCAL` or `UNKNOWN` it equals `remote_addr`. |
| `user` | Authenticated user. |
| `session_id` | Random ID of the SFTP session within the connection. |

Paths are always virtual paths as the client sees them (`/inbox/report.pdf`),
never host paths. Strings from clients are JSON-escaped.

## Events

| Event | Category | Fields |
|---|---|---|
| `server.start` | server | `version`, `listen`; `metrics_listen` with an admin listener ([metrics.md](metrics.md)); on Linux `landlock`: `v2` to `v5` (the Landlock ABI applied), `off`, `unavailable` (no Landlock in the kernel, or disabled at boot), `blocked` (a seccomp filter) or `not_applied` (ABI 1, exec hooks, a rule on `/`); see [Landlock](security.md#landlock); `trusted_proxies` (comma-separated, as gosftpd reads them: `10.0.0.5/32,10.0.1.0/28`) when proxies are trusted |
| `server.reload` | server | `result` (`ok` or `error`), `duration_ms`; on error `reason`: `config` (the configuration cannot be read or is invalid), `mounts` or `audit_output` (the new `audit.output` cannot be opened), or `internal` (an error in gosftpd itself, which the operational log describes); on success `restart_required` (comma-separated keys that changed but apply only at restart, and under Landlock the keys whose files or directories the ruleset applied at start does not cover, see [Landlock](security.md#landlock)), `mounts_unavailable` (comma-separated names of the mounts that gosftpd does not serve since this reload, because it cannot open their directories or may do so only after a restart; the operational log says why), `disconnected` (connections closed by `reload.disconnect_removed_users`) and `trusted_proxies` as in `server.start`, when proxies are trusted after the reload; `trigger`: `disk` when gosftpd reloads by itself, because a [disk that did not answer](operations.md#a-disk-that-does-not-answer) does, none after SIGHUP. The error itself goes to the operational log, since it can name host paths |
| `server.stop` | server | |
| `server.audit_recovered` | server | written when the log works again after a failure; with `on_error = "fail-open"` not when another event could be written first, so watch the metric `gosftpd_audit_log_failing` |
| `conn.reject` | conn | `reason` and `suppressed`; a connection refused before the SSH handshake ([below](#refused-connections)) |
| `conn.accept` | conn | `client_version`; written after the key exchange, when the client starts to authenticate |
| `conn.close` | conn | `duration_ms`, `result` (`ok`, `error`, `idle_timeout`, `keepalive_timeout`, `revoked`: a reload refused the login, or closed the connection with `reload.disconnect_removed_users`) |
| `conn.hostkeys_proved` | conn | `key_fps` (comma-separated SHA256 fingerprints): the client asked the server to prove that it holds these host keys, which it did not know, and it now adds them to `known_hosts` (OpenSSH `UpdateHostKeys`; see [Host keys](configuration.md#host-keys)). During a rotation, it shows which users' clients learned the next key |
| `auth.success` | auth | `auth_method` (`publickey` or `password`), `key_fp` (SHA256 fingerprint, public keys only; for a certificate, of the certified key, as `ssh-keygen -lf` prints it for the user's key), `failed_attempts`; for a certificate also `cert_key_id` (its key ID, `ssh-keygen -I`, at most 256 bytes), `cert_serial` (a decimal string: serials are 64-bit, more than many JSON parsers keep exactly, above 2^53) and `cert_ca_fp` (the SHA256 fingerprint of its CA) |
| `auth.failure` | auth | `attempts`, `user` (the last name tried), sometimes a `reason` ([below](#refused-logins)); with a reason also `key_fp` for a key or certificate login, and the `cert_*` fields for a certificate. Written when a connection ends without login |
| `auth.ban` | auth | `source` (a CIDR block: an IPv4 address as `203.0.113.7/32`, or an IPv6 /64 or /48), `duration_ms` |
| `session.start` | session | |
| `session.end` | session | `duration_ms`, `exit_status` |
| `fs.upload` | transfer | `path` (requested), `final_path`, `conflict` (`none`, `renamed`, `overwritten`, `versioned`), `version_path` (where the replaced file was kept, with `versioned`), `open_flags`, `bytes`, `start_offset` (resumed uploads), `duration_ms`, `result` |
| `fs.download` | transfer | `path`, `bytes`, `duration_ms`, `result` |
| `fs.rename` | modify | `path`, `target_path`, `final_path`, `actual_path` (see below), `conflict` (posix-rename: `none`, `renamed`, `overwritten`, `versioned`), `version_path` (with `versioned`), `uploaded` (`true` for the first rename by its uploader, within an hour, of a file whose upload closed ok: the rename that completes a temp-file upload, or a plain upload renamed later; see [hooks.md](hooks.md#a-file-arrived)), `result` |
| `fs.mkdir`, `fs.rmdir`, `fs.remove`, `fs.setstat` | modify | `path`, `result`; for `fs.remove` and `fs.setstat` also `actual_path` (see below). `fs.setstat` is `ok` also for a chmod or chown, which gosftpd accepts and ignores |
| `fs.denied` | denied | `reason`, `result`, `op` (the refused operation as an event name, such as `fs.upload`; also `fs.symlink`, `fs.link`, `fs.readlink` and `fs.statvfs`) and `path`. For a mount missing from a session, `mount` instead, once at the start of the session, with `reason` `home_missing` (no directory, and `create` is off), `home_not_dir` (a file, a symlink, or a directory that gosftpd may not open) or `mount_unavailable` (the last reload left it out, or the user's directory cannot be created) |
| `fs.list` | list (opt-in) | `path`, `result` |
| `fs.stat` | stat (opt-in) | `path`, `result` |

Every `fs.*` event on a path in a mount also has `mount`, the mount's name:
with `flatten` a user with one mount sees `/report.pdf`, and the mount tells
inboxes apart. Events on the virtual root of a session with several mounts
(`fs.list /`) and on paths that name no mount have none.

`actual_path` is there when the file that was renamed, removed or changed is
not the one that has the name `path`. The client had uploaded to `path`, the
name was taken, the upload went to `actual_path`, and the client meant what it
had sent ([Temporary names](configuration.md#temporary-names); for
`fs.setstat` the [stat redirect](configuration.md#upload-conflicts)). The file
at `path` was not touched. An `fs.setstat` for an upload that is being written
to a temporary file has no `actual_path`, since that file has no name yet: it
does not touch a file at `path` either.

`result` is `ok`, `denied`, `error` or `aborted` (the connection ended during
the transfer; an empty file the upload created is removed). An upload with a
refused write (the append-only guard, `max_file_size`, `min_free_space`, or
[the first write](configuration.md#resuming-uploads) of an upload that may
not go on) ends with `denied`, after one `fs.denied` with the reason, and so
does an upload through a temporary file that the
conflict policy refuses when it is closed (see [Atomic
uploads](configuration.md#atomic-uploads)); its temporary file is removed. So
does an upload on which the client sent nothing, because it took the file for
complete, when that is damaged or gone ([Resuming
uploads](configuration.md#resuming-uploads)).

The `modify`, `list` and `stat` events are written only on success, so their
`result` is `ok`: a refused operation is `fs.denied` instead. An operation
that fails for another reason leaves no event: no such file, a name that
exists, a directory that is not empty, a file system error, or an upload or
download whose file cannot be opened. `gosftpd_sftp_operations_total` counts
those as `not_found` or `error` ([metrics.md](metrics.md)).

There is one exception, a bug in gosftpd: an "internal error in an SFTP
session" in the operational log, which ends that session
([operations.md](operations.md#internal-errors)). If it happens during a
rename, a removal or another `modify` operation, or while the file of an
upload is opened, nobody knows whether the change was made, so the event is
written with the result `error`. An upload or download that is under way when
its session ends this way is `aborted`, or `error` if one of its writes or
reads was lost to the bug.

Connections that end before they start to authenticate (health checks,
port scanners, `ssh-keyscan`, clients without a common algorithm) are not
audited, although the time they held a slot counts toward a ban (see
[`[auth.ban]`](configuration.md#authban)), so an `auth.ban` can follow
without an `auth.failure` of its source; the metric `gosftpd_connections_total` counts them as `no_version`
or `handshake_failed` ([metrics.md](metrics.md)). The health checks of a
trusted proxy are among them: they send nothing, or a PROXY protocol
`LOCAL` header and nothing more.

### Refused logins

`auth.failure` has a `reason` when the key offered is one of the user's, or a
certificate that a trusted CA signed for the user, or the password is right,
and gosftpd refused the login all the same. Without one, the name, the key or
the password is wrong. The client is told neither.

| `reason` | Why |
|---|---|
| `disabled`, `expired` | The user is disabled, or their `expires` has passed. |
| `address` | The client's address is not one of those in the user's `allow_from`, in the `from=` of a `cert-authority` line or in the certificate's `source-address`. |
| `key_expired` | The `expiry-time=` of the key or of the `cert-authority` line has passed. |
| `key_revoked` | The key, the certified key or the CA is in the revocation list. |
| `cert_principal` | No principal of the certificate may log in as the user. |
| `cert_not_yet_valid`, `cert_expired` | The certificate is not valid yet, or no longer. |
| `cert_invalid` | The certificate has a SHA-1 CA signature, an unsupported critical option, a `force-command` or an empty principal; the operational log says which. |
| `removed` | A reload removed or changed the user, the key, the CA or the password during the login. |
| `stopping` | The server began to stop during the login. |

A key with a reason does not prove who connected: the client may only have
offered it, and public keys and certificates are often public.

### Refused connections

| `reason` | Why |
|---|---|
| `banned` | The address failed to log in too often ([`[auth.ban]`](configuration.md#authban)). |
| `max_connections`, `max_connections_per_ip`, `max_preauth_connections` | The limit of that name is reached ([`[limits]`](configuration.md#limits)). |
| `proxy_header` | A peer in `server.trusted_proxies` sent no valid PROXY protocol header: none, an incomplete or invalid one, one for a client that is not on TCP, or a loopback client from a proxy on another host. |
| `untrusted_proxy` | The connection began with a PROXY protocol header, after the server's banner, from a peer that is not trusted or behind a trusted proxy's own header. |

Behind a trusted proxy, the ban and `max_connections_per_ip` apply to the
client the header names, which is then `remote_addr`. `conn.reject` is written
at most 10 times per second; the next one says in `suppressed` how many were
left out.

## When the log cannot be written

With `on_error = "fail-closed"` (default), a write error (disk full, closed
pipe) makes gosftpd refuse new connections and every changing operation until
a probe write succeeds; it tries every 5 seconds, also while no client
connects, and then writes `server.audit_recovered`. Meanwhile `/readyz` on
the admin listener answers 503 `audit_unavailable`, and the metric
`gosftpd_audit_log_failing` is 1. Transfers already running finish, and their events
go to stderr. With `on_error = "fail-open"` gosftpd keeps serving and writes
every event that could not be stored to stderr; it retries every 5 seconds
too, so that `gosftpd_audit_log_failing` returns to 0 on a quiet server. On
stderr such an event is a warning of the operational log ("audit event not
persisted", with the reason in `audit_err` and the event's fields), written
whatever `log.level` is.

## Rotation

There is no built-in rotation. Use journald or Docker logging with
`output = "stdout"`, or logrotate for a file. SIGHUP reopens the file before
anything else in a reload, whether the reload succeeds or not, and then
writes `server.reload` into the new file. The packages bring no logrotate
file: save this one as `/etc/logrotate.d/gosftpd`:

```
/var/log/gosftpd/audit.jsonl {
    daily
    rotate 30
    compress
    delaycompress
    create 0600 gosftpd gosftpd
    postrotate
        systemctl reload gosftpd
    endscript
}
```

If the file cannot be opened again (for example because logrotate created it
with the wrong owner), gosftpd closes the rotated file and every write fails
until the file can be opened: with `on_error = "fail-closed"` it refuses
connections and changes, and the events go to stderr, as above. It retries every 5
seconds and recovers on its own, with one exception under Landlock (below).
`copytruncate` works too: the file is opened with `O_APPEND`, so truncating
it leaves no hole. Atmoz mode and `serve --ephemeral` need it for a file that
`--audit-output` names, since they ignore SIGHUP.

Under Landlock (Linux, [configuration.md](configuration.md#landlock)) gosftpd
may create files only in an audit directory that holds nothing but the
audit log and its rotated copies, as `/var/log/gosftpd` in the packaged
layout does. Elsewhere, for example next to the configuration file, only
the file itself has a rule, and it does not recover on its own: once
logrotate has renamed it, gosftpd can neither create the new file nor open
the one logrotate created until a restart. The reload names
`audit.output` in `restart_required`, the operational log adds "outside the
Landlock ruleset applied at start; restart gosftpd", and with `on_error =
"fail-closed"` every new connection is refused meanwhile. Give the audit log
a directory of its own, or use `copytruncate`. `gosftpd config validate
--check-fs` and the start warn about this layout.

## Stability

The `schema` field is the format version. Within schema 1, events, fields
and the values of a field that lists them are only added; renaming,
removing or retyping a field means schema 2. A reader must ignore what it
does not know ([compatibility.md](compatibility.md#audit-log)). The test
`TestAuditSchema` checks every line of a session that uses every operation
against [`internal/server/testdata/audit.schema.json`](../internal/server/testdata/audit.schema.json).
