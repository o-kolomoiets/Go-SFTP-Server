# ADR 0004: `limits@openssh.com`

- **Status:** accepted, 2026-10-09; revisited 2026-12-15 and 2026-12-22 (the gate answers the extension)
- **Context:** OpenSSH `sftp` (8.6 and newer) asks the server for
  `limits@openssh.com` and, when the server answers, sizes its reads and
  writes by the answer: up to 261 120 bytes against OpenSSH's own
  `sftp-server`. A server that does not offer the extension gets the
  client's default of 32 KiB per request. gosftpd uses `pkg/sftp` v1
  `RequestServer` (ADR 0003), which neither offers nor answers the
  extension, and `sftp.SetSFTPExtensions` refuses names outside its own
  list (`hardlink`, `posix-rename`, `statvfs`).

## Measurement

One run each, OpenSSH 10.6p1 `sftp` against gosftpd on loopback,
`aes128-gcm@openssh.com`, a 256 MiB file:

| Client options | Upload | Download |
|---|---|---|
| default (32 KiB, 64 requests) | 101 MiB/s | 78 MiB/s |
| `-B 261120 -R 64` | 81 MiB/s | 182 MiB/s |
| `-B 32768 -R 64` | 73 MiB/s | 89 MiB/s |

These numbers are indicative only (a shared machine, no repetitions); the
benchmarks of ROADMAP §8.6 (W1) will measure against OpenSSH's
`internal-sftp` properly. They suggest that larger requests matter for
downloads, which are the case the extension would change by default.

## Options

| Option | Notes |
|---|---|
| Upstream: a `pkg/sftp` v1 pull request that adds the extension to `RequestServer`, answering from its `maxTxPacket` and the packet limit | Fixes it for every user of the library; needs a review cycle and a release. |
| `pkg/sftp/v2` | Still alpha (ADR 0003). |
| Answer in gosftpd's connection wrapper (`internal/sftpd.Gate`): add the name to the server's VERSION packet, answer the request, and raise `WithRSMaxTxPacket` | Possible today, since the gate already parses the packet framing; but it is protocol code of our own on the pre-handler path, and it rewrites a packet that `pkg/sftp` produced. |
| Do nothing; document `sftp -B 261120 -R 64` | No code; only users who read the documentation benefit. |

## Decision

- v0.3 changes nothing in the protocol. Clients that need throughput can
  pass `-B 261120 -R 64` (OpenSSH) today: the server accepts write packets up
  to 256 KiB.
- Propose the extension upstream to `pkg/sftp` v1, together with a raised
  default for `WithRSMaxTxPacket`.
- Revisit with the benchmarks (M4/M5). If upstream has not shipped it by
  then and the numbers show a real gap to OpenSSH, implement the gate option
  with its own fuzz seeds, behind the same per-session handle and memory
  limits.

## Consequences

- OpenSSH `sftp` without options downloads in 32 KiB requests from gosftpd.
- Advertising the extension later is compatible: clients that do not ask
  for it are unaffected.
- A larger `maxTxPacket` raises the memory a session can hold in flight
  (one buffer per outstanding read); that bound has to be part of the
  decision.

## Revisited with the benchmarks (2026-12-15)

The benchmarks of ROADMAP §8.6 ([benchmarks.md](../benchmarks.md)) measured
both servers in containers with 2 CPUs each. OpenSSH with `sftp`'s defaults,
where it answers the extension, was not faster than with `-B 32768 -R 64`.
gosftpd's downloads were not faster with `-B 261120 -R 64` than with
`-B 32768 -R 64`; its uploads with `aes128-gcm@openssh.com` were, by 65% (to
83% of OpenSSH), and with `chacha20-poly1305@openssh.com` not. So the
extension might help some uploads with `sftp`'s defaults, while most of the
gap to OpenSSH is in the cost per SSH packet and per request. The decision
stands for now; whether that gain for uploads is worth protocol code of our
own is weighed in M6-09 (TASKS.md), after the cheaper fixes.

## Revisited: the gate answers it (2026-12-22)

After the cheaper fixes of M6-09, the benchmarks of 2026-12-22
([benchmarks.md](../benchmarks.md)) still showed the gain for uploads:
with `aes128-gcm@openssh.com`, 61% more throughput in (c) than in (b) on
the cloud VM and 34% on a GitHub-hosted runner, where (c) reached 98% of
OpenSSH. Downloads gained 7% at most, as `pkg/sftp` answers a READ with at
most its `maxTxPacket`, 32 KiB, whatever the client asks for.
`pkg/sftp` v1.13.13 still neither offers nor answers the extension.

**Decision:** the gate option, for writes only.

- `internal/sftpd.Gate` adds `limits@openssh.com` (version `1`) to the
  extensions of VERSION. It passes the request on to `pkg/sftp`, which
  refuses it (`SSH_FX_OP_UNSUPPORTED`), and writes its own answer in place
  of the refusal: `pkg/sftp` answers in request order, which the gate
  already counts, so the answer comes in the request's turn.
- The answer: packets of up to 256 KiB, READs of 32 KiB (`pkg/sftp`'s
  answer, unchanged), WRITEs of 261 120 bytes (as OpenSSH's own server),
  and the session's `max_open_handles`, which OpenSSH's `sftp` without
  `-R` also takes as its limit of requests in flight.
- Responses the gate does not change pass in the writes `pkg/sftp` made,
  without a copy.

**Measured** (the cloud VM, 5 runs, raw data in
`docs/benchmarks/2026-12-22-cloud-vm-limits/`): uploads with `sftp`'s
defaults went from 289 to 466 MiB/s with `aes128-gcm@openssh.com` (from
50% to 73% of OpenSSH), with 37% less CPU time; with
`chacha20-poly1305@openssh.com` and for downloads, within the spread. W4's
32 uploads at once went from 532 to 677 MiB/s with 24% less CPU time.

**Memory.** A WRITE now holds up to 255 KiB instead of 32 KiB while it
waits in `pkg/sftp`'s queues: about 25 requests per session (two queues
of 8 and 8 workers), so up to about 6.4 MiB instead of 0.8 MiB; the SSH
channel's window (2 MiB) bounds what the client sends beyond them. W4's
peak went from 171 to 237 MiB, about 2 MiB per upload, still under
OpenSSH's 245 MiB.

**Consequences.**

- Protocol code of our own on the pre-handler path, as the options above
  feared. Tests: the answer among requests sent without waiting and next
  to an extension `pkg/sftp` refuses, every split of the responses into
  writes, the session's handle limit, no copy of unchanged responses, a
  fuzz seed, and `test/interop/run.sh`, which checks that OpenSSH 9.6 and
  10.6 size their requests by the answer.
- If `pkg/sftp` comes to offer the extension, `TestGateLimits` fails (the
  name would be listed twice), and the gate's part goes.
- Larger READs stay open: they would cost up to 255 KiB per READ in
  flight for downloads that did not gain in the measurements.
