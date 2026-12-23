# Metrics and health checks

gosftpd can serve Prometheus metrics and health checks on a separate HTTP
listener, the admin listener (ADR 0009). It is off by default. Without it,
`gosftpd healthcheck` still checks the SSH listener.

```toml
[metrics]
listen = "127.0.0.1:9090"
```

`metrics.listen` changes only at restart. The banner shows
`metrics: http://127.0.0.1:9090/metrics`, and the `server.start` audit event
has `metrics_listen`.

## Security

The admin listener has no authentication and no TLS. `/metrics` shows the
exact gosftpd and Go versions, which the SSH banner withholds, and the load
of the server; pprof shows process internals. Keep it on loopback or a
private network, or put it behind a proxy that authenticates. `config
validate` and `serve` warn when it is not on loopback.

- When gosftpd binds a loopback address, a request whose `Host` header is
  not a loopback address or `localhost` gets 421, so that a web page cannot
  reach the listener through DNS rebinding. A reverse proxy in front of it
  must therefore send a loopback `Host` upstream: nginx and Apache do by
  default; Caddy needs `header_up Host {upstream_hostport}`, Traefik
  `passHostHeader: false`, HAProxy `http-request set-header Host
  127.0.0.1:9090`.
- In Docker, the listener must bind `0.0.0.0` inside the container; publish
  it on the host's loopback only: `-p 127.0.0.1:9090:9090`. The `Host` check
  is then off, since gosftpd does not bind loopback itself: a web page in a
  browser on the Docker host can read `/metrics` through DNS rebinding.
  Never turn pprof on there.
- Requests are limited: headers 8 KiB and 5 s, at most 64 open connections,
  at most 4 concurrent `/metrics` and pprof requests (503 with
  `Retry-After: 1` beyond that). `/healthz` and `/readyz` are exempt from
  the request limits but share the 64 connections: whoever can reach the
  listener can hold all of them and make HTTP health checks time out. Use
  the SSH check of `gosftpd healthcheck` for liveness.
- Methods other than GET and HEAD get 405; unknown paths 404.

Scrapes and health checks do not appear in the audit log.

## Endpoints

| Path | Answer |
|---|---|
| `/healthz` | 200 `ok` while the process serves HTTP. |
| `/readyz` | 200 `ready`, or 503 with one word: `starting` (before the SSH listeners accept), `stopping` (from SIGTERM on), `audit_unavailable` (with `audit.on_error = "fail-closed"`, while the audit log cannot be written and new connections are refused). |
| `/metrics` | The Prometheus text format 0.0.4, whatever the `Accept` header asks for. |
| `/debug/pprof/` | Go profiles, with `pprof = true` in a binary built with `-tags pprof`. |

`/readyz` stays 200 when `max_connections` is reached, after a failed
reload, while a fail-open audit log fails and while mounts are unavailable:
neither a restart nor taking the server out of rotation fixes those, and
they show in the metrics. Never use `/readyz` for liveness: a full audit disk
would turn into a restart loop.

While the audit log fails, gosftpd retries it every 5 seconds, in either
`on_error` mode, so it recovers, `/readyz` turns ready again and
`gosftpd_audit_log_failing` returns to 0 without waiting for a client.

## Metrics

Every label has a fixed set of values; none holds a user name, a path, an
address or a key fingerprint (those are in the audit log). Every combination
exists from the start with the value 0, so `increase()` sees the first
event.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `gosftpd_build_info` | gauge | `version`, `goversion` | Always 1. |
| `gosftpd_connections_active` | gauge | | Admitted connections being served, before and after login. |
| `gosftpd_connections_total` | counter | `result` | Admitted connections when they end, one result each: `ok`, `error`, `idle_timeout`, `keepalive_timeout`, `revoked` (the `result` of `conn.close`); `no_version` (the client sent nothing: health checks, port scanners; from a trusted proxy also nothing but a `LOCAL` header); `handshake_failed` (it sent something but never reached authentication: no common algorithm, `ssh-keyscan`, a bad version line); `untrusted_proxy` (it began with a PROXY protocol header, after the server's banner, from a peer not in `server.trusted_proxies` or behind a trusted proxy's own header; audited as `conn.reject`). |
| `gosftpd_connections_refused_total` | counter | `reason` | Connections refused before the handshake: `banned`, `max_connections`, `max_connections_per_ip`, `max_preauth_connections`, `audit_unavailable`, `proxy_header` (a peer in `server.trusted_proxies` sent no valid PROXY protocol header). Exact, unlike the `conn.reject` events, which are limited to 10 per second; `conn.reject` with `reason=untrusted_proxy` is counted in `gosftpd_connections_total` instead, since that connection was refused only after the server's banner. A connection from a trusted proxy is admitted, and counted in `gosftpd_connections_active`, before its header names the client: when the ban or `max_connections_per_ip` of the client, or `proxy_header`, refuses it then, it counts here and not in `gosftpd_connections_total`. A refused connection counts in one of the two, never in both. |
| `gosftpd_logins_total` | counter | `result` | Connections that reached authentication: `success` or `failure` (as `auth.success` and `auth.failure`). |
| `gosftpd_auth_attempts_total` | counter | `method` (`publickey`, `password`, `other`), `result` (`success`, `failure`) | Authentication requests other than `none`. A key the server does not accept counts as a failure: an SSH agent that offers several keys makes several. |
| `gosftpd_sftp_operations_total` | counter | `op`, `result` | One per SFTP operation when it ends; a transfer when it is closed, or when its open fails. `op`: `upload`, `download`, `rename`, `mkdir`, `rmdir`, `remove`, `setstat`, `list`, `stat`, `other` (symlink, link, readlink, statvfs). `result`: `ok`, `denied`, `not_found`, `error`, `aborted` (a transfer cut off by the end of the session). Counted whatever `audit.events` records. |
| `gosftpd_transfer_bytes_total` | counter | `direction` (`upload`, `download`) | Bytes as they are transferred, so the rate shows long transfers. |
| `gosftpd_transfer_duration_seconds` | histogram | `direction` | Open to close of a transfer, any result. Buckets 0.01, 0.1, 0.5, 1, 5, 15, 60, 300, 1800, 7200 s. |
| `gosftpd_conflicts_total` | counter | `op` (`upload`, `rename`), `conflict` (`renamed`, `overwritten`, `versioned`, `rejected`) | Uploads and posix-renames onto an existing name, by the outcome of `on_conflict`. `rejected` is `on_conflict = "reject"`; an exclusive create or an SFTP v3 RENAME onto an existing name is an error, not a conflict. |
| `gosftpd_bans_active` | gauge | | Sources banned now. |
| `gosftpd_bans_total` | counter | | Bans imposed (`auth.ban`), also those shorter than the scrape interval. |
| `gosftpd_mounts_unavailable` | gauge | | Mounts the last reload left out because their directory cannot be used. |
| `gosftpd_config_reloads_total` | counter | `result` (`ok`, `error`) | Configuration reloads. |
| `gosftpd_config_last_reload_successful` | gauge | | 1 at start and after a successful reload, 0 after a failed one. |
| `gosftpd_config_last_reload_success_timestamp_seconds` | gauge | | The start, then each successful reload. |
| `gosftpd_audit_write_errors_total` | counter | | Failed writes to the audit output, recovery probes included. |
| `gosftpd_audit_log_failing` | gauge | | 1 while writes to the audit output fail (either `on_error`), else 0. |
| `gosftpd_panics_total` | counter | | Internal errors (Go panics) that ended a session, a connection, a reload, a hook delivery, a request to the admin listener or a background task instead of the server ([operations.md](operations.md#internal-errors)). Each is a bug. |
| `gosftpd_hook_deliveries_total` | counter | `type` (`exec`, `webhook`), `result` (`ok`, `failed`, `skipped`, `dropped`) | Once per event and hook, at its final outcome ([hooks.md](hooks.md)). `skipped`: an exec hook whose file changed before it ran; `dropped`: a full queue, a hook removed by a reload or no longer matching, shutdown. |
| `gosftpd_hook_retries_total` | counter | | Webhook attempts after the first. |
| `gosftpd_hook_queue_length` | gauge | | Hook events queued or being delivered, of all hooks; with a `delay`, normally the rate times the delay. |
| `gosftpd_hooks_not_updated` | gauge | | Hooks the last reload left out (a program that fails its checks, a new webhook whose `secret_file` cannot be used, or, under Landlock, an exec hook the reload added: it runs after a restart, without Landlock) or kept at their running secret. |

Go runtime and process metrics have the names of the Prometheus Go client,
so existing dashboards work. None of them stops the world to be read.

| Metric | Meaning |
|---|---|
| `go_info{version}`, `go_goroutines`, `go_threads` | Go version, goroutines, OS threads created. |
| `go_memstats_heap_alloc_bytes`, `go_memstats_sys_bytes` | Heap in use; memory obtained from the OS. Unless `GOGC` is set, both include the 8 MiB heap ballast, which takes no physical memory on Linux and macOS ([ADR 0014](adr/0014-gc-ballast.md)). |
| `go_gc_duration_seconds` | Summary of recent GC pauses (quantiles 0, 0.25, 0.5, 0.75, 1). |
| `process_start_time_seconds` | When the process started. |
| `process_cpu_seconds_total`, `process_max_fds` | CPU time and the open file limit (Unix). |
| `process_resident_memory_bytes`, `process_virtual_memory_bytes`, `process_open_fds` | From `/proc/self` (Linux). |

A value that cannot be read on a platform is left out, never reported as 0.

### Scrape configuration

```yaml
scrape_configs:
  - job_name: gosftpd
    static_configs:
      - targets: ["127.0.0.1:9090"]
```

### Queries and alerts

```promql
# Failed logins per second, and the share of failures
rate(gosftpd_logins_total{result="failure"}[5m])
sum(rate(gosftpd_logins_total{result="failure"}[5m])) / sum(rate(gosftpd_logins_total[5m]))

# Upload throughput
rate(gosftpd_transfer_bytes_total{direction="upload"}[5m])

# Connections refused because a limit was reached
sum by (reason) (rate(gosftpd_connections_refused_total{reason=~"max_.*"}[5m]))

# PROXY protocol set up on one side only: a trusted load balancer that sends
# no header, or a header from a peer that is not trusted
rate(gosftpd_connections_refused_total{reason="proxy_header"}[5m])
rate(gosftpd_connections_total{result="untrusted_proxy"}[5m])

# 95th percentile transfer time
histogram_quantile(0.95, sum by (le, direction) (rate(gosftpd_transfer_duration_seconds_bucket[1h])))
```

```yaml
groups:
  - name: gosftpd
    rules:
      - alert: GosftpdDown
        expr: up{job="gosftpd"} == 0
        for: 2m
      - alert: GosftpdAuditLogFailing
        expr: gosftpd_audit_log_failing == 1
        for: 1m
      - alert: GosftpdInternalError
        expr: increase(gosftpd_panics_total[1h]) > 0
      - alert: GosftpdReloadFailed
        expr: gosftpd_config_last_reload_successful == 0
        for: 5m
      - alert: GosftpdReloadErrors
        expr: increase(gosftpd_config_reloads_total{result="error"}[15m]) > 0
      - alert: GosftpdMountsUnavailable
        expr: gosftpd_mounts_unavailable > 0
        for: 5m
      - alert: GosftpdConnectionLimit
        expr: increase(gosftpd_connections_refused_total{reason=~"max_.*"}[10m]) > 0
      - alert: GosftpdProxyMisconfigured
        expr: |
          sum by (job, instance) (increase(gosftpd_connections_refused_total{reason="proxy_header"}[10m]))
            + sum by (job, instance) (increase(gosftpd_connections_total{result="untrusted_proxy"}[10m])) > 0
      - alert: GosftpdBanBurst
        expr: increase(gosftpd_bans_total[1h]) > 20
      - alert: GosftpdHooksFailing
        expr: increase(gosftpd_hook_deliveries_total{result=~"failed|dropped"}[15m]) > 0
      - alert: GosftpdHooksNotUpdated
        expr: gosftpd_hooks_not_updated > 0
        for: 5m
```

- `GosftpdDown`: Prometheus cannot scrape the admin listener; the job name
  is the one of the scrape configuration above.
- `GosftpdInternalError`: a bug ended a session or a connection. The
  journal has the place and the stack
  ([operations.md](operations.md#internal-errors)).
- `GosftpdReloadFailed` fires while the last reload has failed: the server
  runs an older configuration than the file on disk. A restart would
  refuse the file too, unless the reload failed only because of the
  Landlock ruleset applied at start, such as for an `include` or
  `auth.revoked_keys_file` outside it. Then the error in the journal ends
  with "(outside the Landlock ruleset applied at start; restart gosftpd)",
  and a restart is the fix. `GosftpdReloadErrors` also catches a failed
  reload that a later one fixed.
- `GosftpdMountsUnavailable`: the last reload left a mount out. The gauge
  changes only at a reload. Under Landlock the first reload after a disk
  was mounted on a mount's directory leaves that mount out, and the alert
  fires until a restart; before that reload nothing shows it
  ([operations.md](operations.md#a-disk-mounted-on-a-mount-directory)).
- `GosftpdConnectionLimit`: connections were refused because
  `max_connections`, `max_connections_per_ip` or `max_preauth_connections`
  was reached ([`[limits]`](configuration.md#limits)).
- `GosftpdProxyMisconfigured`: PROXY protocol is set up on one side only
  ([Behind a load balancer](configuration.md#behind-a-load-balancer)). The
  two counters have different labels, so the rule sums each of them first.
- `GosftpdBanBurst`: more sources banned than usual, such as a password
  guessing campaign from many addresses; set the threshold to what is
  normal for the server.
- `GosftpdHooksNotUpdated` clears once a reload fixes the hook's program or
  secret file. An exec hook that a reload added under Landlock is counted
  at every reload until a restart, which is the remedy then (the reload's
  warning names the hook, and `restart_required` has `hooks`).

A setting that needs a restart has no metric: after a reload, the status
line of `systemctl status gosftpd`, the journal and `restart_required` in
the `server.reload` audit event name it
([operations.md](operations.md#reload)).

## Kubernetes

```yaml
containers:
  - name: gosftpd
    ports:
      - containerPort: 2022
      - containerPort: 9090
    livenessProbe:
      exec: { command: ["/usr/bin/gosftpd", "healthcheck"] }
    readinessProbe:
      httpGet: { path: /readyz, port: 9090 }
    lifecycle:
      preStop:
        sleep: { seconds: 10 }
terminationGracePeriodSeconds: 50 # at least preStop + shutdown_timeout + 10 s
```

The liveness probe checks the SSH listener, which the admin listener's
connection limit cannot block; a failed readiness probe takes the pod out
of the Service without restarting it. The kubelet connects to the pod's
address, so the admin listener must listen on it (`listen =
"0.0.0.0:9090"`); keep port 9090 out of the Service and restrict it with a
NetworkPolicy.

At SIGTERM gosftpd closes its SSH listeners and lets transfers finish for up
to `server.shutdown_timeout`; `/readyz` says `stopping`, but a load balancer
that still sends new connections gets them refused. The `preStop` sleep
keeps the server accepting until the endpoint is removed.

## `gosftpd healthcheck`

For `HEALTHCHECK` in Docker and similar checks. It exits with 0 when the
server answers and with 1 otherwise, also for a usage error (Docker reserves
2), and prints one line.

```dockerfile
HEALTHCHECK CMD ["/usr/bin/gosftpd", "healthcheck"]
```

Without `--url` it connects to the SSH listener, waits for the server's
`SSH-2.0-` line and closes the connection without sending its own version.
The server writes nothing to the audit log for such a probe; it counts as
`gosftpd_connections_total{result="no_version"}`. The address is, in this
order: `--address`, `$GOSFTPD_LISTEN`, the first `server.listen` of the
configuration file that `serve` would read (`--config`, `$GOSFTPD_CONFIG`,
the search path), `:2022`. Of the file only `server.listen` is read strictly,
so an invalid value elsewhere that a reload refused does not fail the check;
a file that is not valid TOML does, as the address cannot be known: pass
`--address` or set `GOSFTPD_LISTEN` to be independent of the file. A
wildcard address (`:2022`, `0.0.0.0`, `[::]`) is checked on `127.0.0.1`,
then on `::1`. When `serve` runs with `--listen` or `--dir`, pass
`--address`.

The check also reads `server.trusted_proxies` from that file, also with
`--address` or `$GOSFTPD_LISTEN`. When the probe's own address is a trusted
proxy (a load balancer on loopback, a sidecar), it sends a PROXY protocol
v2 `LOCAL` header first, as the proxy's own health checks do, and the line
it prints says so. The key never fails the check: a value of the wrong type
or an entry that does not parse is named at the end of the line, as
`(server.trusted_proxies: ...)`, and the entries that parse are used. With
`--address` or `$GOSFTPD_LISTEN`, a file that is missing, unreadable or not
TOML only means no trusted proxies, with the same note.

| Server | Result |
|---|---|
| Sends its SSH banner | healthy |
| Not listening, or no banner within `--timeout` (5 s) | unhealthy |
| Accepts and closes the connection at once | healthy, with a note: the server runs but refuses new connections (connection limits, a ban, or an unavailable audit log); unhealthy with `--ready` |

A probe from a trusted proxy's address that sends no header (its
configuration file is not the server's) gets no banner: the server waits
for the header for `min(handshake_timeout, 10 s)`. When the probe's
`--timeout` ends first, it is unhealthy; when the server's wait ends first,
the server closes the connection and the probe reports it as a refused
connection: healthy, unhealthy with `--ready`.

With `--url URL` it sends `GET URL` instead, without a proxy and without
following redirects; any 2xx status is healthy. It cannot be combined with
`--address`, `--config` or `--ready`; `--timeout` is at most 5 minutes:

```dockerfile
HEALTHCHECK CMD ["/usr/bin/gosftpd", "healthcheck", "--url", "http://127.0.0.1:9090/healthz"]
```

## pprof

Release binaries do not contain pprof (it costs 0.6 MB). Build with
`go build -tags pprof ./cmd/gosftpd`, set `pprof = true` and reload; turn it
off again when done.

```sh
go tool pprof http://127.0.0.1:9090/debug/pprof/heap
go tool pprof 'http://127.0.0.1:9090/debug/pprof/profile?seconds=30'
```

At most two profiles run at a time, and `seconds` is at most 60.
`/debug/pprof/cmdline` is not served (it holds host paths). Every pprof
request is logged.
