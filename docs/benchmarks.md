# Benchmarks

`test/bench/run.sh` (`make bench`) measures gosftpd against OpenSSH's
`internal-sftp`, with OpenSSH's `sftp` client on both (ROADMAP §8.6). The
[Bench](../.github/workflows/bench.yml) workflow runs it on a GitHub-hosted
runner on demand. The results below come from two machines and are not a
promise for others.

## What is measured

| Workload | What |
|---|---|
| W1 | Upload and download of one 1 GiB file, with `aes128-gcm@openssh.com` and `chacha20-poly1305@openssh.com`, in three client settings: (a) `sftp`'s defaults, (b) `-B 32768 -R 64`, (c) `-B 261120 -R 64`. With (a), `sftp` asks the server for `limits@openssh.com` and sizes its requests by the answer. gosftpd answers it now, for uploads ([ADR 0004](adr/0004-limits-extension.md)), but did not yet when the first two results below were measured: see [Larger writes](#larger-writes-limitsopensshcom-2026-12-22) |
| W2 | 10 000 files of 4 KiB with `put -r` |
| W3 | `ls -l` of a directory with 100 000 entries |
| W4 | 32 clients at once, each uploading a 50 MiB file, then each downloading it |

W2–W4 use `aes128-gcm@openssh.com` and `sftp`'s defaults.

## How

- **Containers** (`test/bench/compose.yaml`): an OpenSSH server, a gosftpd
  server and a client, from the same Debian 13 image. Each gets 2 CPUs and
  4 GiB of memory. The files the servers write and the client reads are in
  memory (tmpfs), so that a disk does not set the pace.
- **OpenSSH** is Debian's 10.0p1, server and client. The server runs
  `internal-sftp` in a chroot (`test/bench/sshd_config`); apart from that it
  keeps OpenSSH's defaults, except `MaxStartups 100` for W4.
- **gosftpd** is built as a release builds it (no cgo, `-trimpath`,
  `-s -w`) and keeps its defaults, except `max_connections_per_ip = 64` for
  W4 (`test/bench/gosftpd.toml`). Its audit log goes to standard output, as
  by default, and Landlock applies where the kernel has it.
- **Time** is the wall time of the client's `sftp` command, login
  included (about 0.1 s).
- **Server CPU** is the CPU time of the server's container (its cgroup),
  read from Docker's API before and after: for OpenSSH, the listener and
  the processes of every connection.
- **Memory** is the peak of the server's processes, sampled every 0.1 s
  from a container that shares the server's PID namespace, so that the
  sampling is not counted as the server's CPU. The tables show PSS, which
  shares a page among the processes that map it: OpenSSH runs two or three
  processes per connection, gosftpd one process in all. The raw data also
  has RSS.
- **Runs:** 5 of each measurement, alternating between the servers; the
  tables show medians. MiB/s are 2^20 bytes per second.

## Results: 2026-12-22, a cloud VM

Intel Xeon at 2.10 GHz, 4 vCPUs, 15.7 GiB, Linux 6.18, Docker 29.9 with
cgroup v1; gosftpd at `c619630` (v0.5.0 and 166 commits; `environment.txt`
names its parent, as the change was committed during the run) with Go
1.26.9. Raw data: [results.csv](benchmarks/2026-12-22-cloud-vm/results.csv),
[environment.txt](benchmarks/2026-12-22-cloud-vm/environment.txt). The
spread between runs of one measurement was up to 39% of its median for the
time and 26% for the memory (from the lowest to the highest run): a shared
machine, so a difference under about 20% is not a finding.

**W1**, one 1 GiB file (ratios are gosftpd / OpenSSH):

| Cipher | Client | Direction | MiB/s OpenSSH | MiB/s gosftpd | Ratio | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| aes128-gcm | (a) | up | 580.9 | 289.0 | 0.50 | 2.26 | 5.12 | 2.26 | 15.5 | 19.6 |
| aes128-gcm | (a) | down | 613.3 | 388.4 | 0.63 | 1.94 | 3.38 | 1.74 | 11.1 | 18.9 |
| aes128-gcm | (b) | up | 697.8 | 294.8 | 0.42 | 2.13 | 4.99 | 2.35 | 14.2 | 20.2 |
| aes128-gcm | (b) | down | 794.3 | 397.0 | 0.50 | 1.76 | 3.36 | 1.91 | 10.0 | 19.8 |
| aes128-gcm | (c) | up | 656.2 | 475.8 | 0.73 | 2.03 | 3.42 | 1.69 | 14.6 | 22.6 |
| aes128-gcm | (c) | down | 703.9 | 426.8 | 0.61 | 1.75 | 3.23 | 1.84 | 10.7 | 20.4 |
| chacha20-poly1305 | (a) | up | 476.5 | 231.3 | 0.49 | 2.67 | 7.01 | 2.63 | 14.1 | 19.2 |
| chacha20-poly1305 | (a) | down | 486.5 | 241.0 | 0.50 | 2.45 | 5.48 | 2.24 | 10.9 | 20.3 |
| chacha20-poly1305 | (b) | up | 446.5 | 228.2 | 0.51 | 2.86 | 7.07 | 2.48 | 12.9 | 19.3 |
| chacha20-poly1305 | (b) | down | 459.7 | 237.8 | 0.52 | 2.70 | 5.65 | 2.09 | 10.8 | 19.7 |
| chacha20-poly1305 | (c) | up | 434.4 | 228.1 | 0.53 | 2.85 | 6.77 | 2.37 | 15.0 | 19.2 |
| chacha20-poly1305 | (c) | down | 482.0 | 233.6 | 0.48 | 2.44 | 5.76 | 2.36 | 11.1 | 18.7 |

**W2–W4:**

| Workload | MiB/s OpenSSH | MiB/s gosftpd | Ratio | Seconds OpenSSH | Seconds gosftpd | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| W2, 10 000 files | 7.8 | 4.6 | 0.59 | 5.02 | 8.46 | 2.10 | 6.30 | 3.01 | 10.9 | 18.1 |
| W3, `ls -l` of 100 000 | | | | 1.22 | 1.11 | 0.47 | 0.89 | 1.90 | 10.6 | 18.8 |
| W4, 32 uploads | 305.9 | 531.6 | 1.74 | 5.23 | 3.01 | 10.39 | 4.75 | 0.46 | 255.4 | 170.6 |
| W4, 32 downloads | 637.6 | 550.2 | 0.86 | 2.51 | 2.91 | 4.41 | 4.12 | 0.94 | 105.7 | 68.4 |

**Memory with no connection** (RSS): OpenSSH 7.3 MiB, gosftpd 11.7 MiB
after its start and 24.9 MiB a few seconds after the last workload (W4);
the Go runtime returns freed memory to the system over the following
minutes.

**Since 2026-12-15** ([raw data](benchmarks/2026-12-15-cloud-vm/results.csv),
the same kind of machine; the changes are in [Where the time
goes](#where-the-time-goes)):

| Measurement | 2026-12-15 | 2026-12-22 |
|---|---|---|
| W2, seconds (lowest–highest run) | 10.60 (9.80–11.06) | 8.46 (7.90–8.52) |
| W2, CPU s | 8.43 (7.67–8.70) | 6.30 (5.94–6.36) |
| W2, CPU against OpenSSH | 3.85 times | 3.01 times |
| W3, memory, MiB | 58.5 (57.3–60.0) | 18.8 (18.4–18.8) |
| W3, CPU s | 0.78 (0.77–0.87) | 0.89 (0.84–0.94) |

W1 and W4 are within the spread of the earlier run: the changes do not
touch them. Nor is W3's CPU time a finding: outside containers, three
listings of the 100 000 entries took 2.3 s of the server's CPU time
against 2.6 s before, with three times as many, smaller, garbage
collections.

## Results: 2026-12-22, a GitHub-hosted runner

The [Bench](../.github/workflows/bench.yml) workflow on `ubuntu-24.04`:
Intel Xeon 6975P-C, 4 vCPUs, 15.3 GiB, Linux 7.0, Docker 28.0 with cgroup
v2; gosftpd at `d7881bd` (the server of the run above, and the fix that let
the workflow run) with Go 1.27.5, the workflow's `stable`. Raw data:
[results.csv](benchmarks/2026-12-22-github-runner/results.csv),
[environment.txt](benchmarks/2026-12-22-github-runner/environment.txt),
taken from the run's log. The spread was up to 59% for the time, in
measurements of about a second, and 29% for the memory.

**W1**, one 1 GiB file:

| Cipher | Client | Direction | MiB/s OpenSSH | MiB/s gosftpd | Ratio | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| aes128-gcm | (a) | up | 942.6 | 676.6 | 0.72 | 1.60 | 2.53 | 1.58 | 14.5 | 19.5 |
| aes128-gcm | (a) | down | 1080.5 | 805.7 | 0.75 | 1.27 | 1.83 | 1.44 | 11.1 | 19.1 |
| aes128-gcm | (b) | up | 1039.5 | 675.8 | 0.65 | 1.58 | 2.51 | 1.59 | 13.6 | 19.8 |
| aes128-gcm | (b) | down | 1175.7 | 807.1 | 0.69 | 1.30 | 1.83 | 1.40 | 10.6 | 18.9 |
| aes128-gcm | (c) | up | 923.5 | 908.2 | 0.98 | 1.65 | 1.95 | 1.18 | 14.5 | 22.8 |
| aes128-gcm | (c) | down | 1091.2 | 799.1 | 0.73 | 1.29 | 1.86 | 1.44 | 11.6 | 20.4 |
| chacha20-poly1305 | (a) | up | 582.3 | 367.9 | 0.63 | 2.27 | 4.27 | 1.88 | 14.1 | 17.4 |
| chacha20-poly1305 | (a) | down | 661.2 | 348.6 | 0.53 | 1.93 | 3.90 | 2.02 | 10.9 | 17.5 |
| chacha20-poly1305 | (b) | up | 549.9 | 364.4 | 0.66 | 2.46 | 4.30 | 1.75 | 13.5 | 17.2 |
| chacha20-poly1305 | (b) | down | 607.2 | 348.2 | 0.57 | 2.13 | 3.92 | 1.84 | 10.4 | 17.3 |
| chacha20-poly1305 | (c) | up | 588.5 | 375.1 | 0.64 | 2.23 | 3.94 | 1.77 | 14.7 | 17.6 |
| chacha20-poly1305 | (c) | down | 640.8 | 346.5 | 0.54 | 2.00 | 3.94 | 1.96 | 11.0 | 17.6 |

**W2–W4:**

| Workload | MiB/s OpenSSH | MiB/s gosftpd | Ratio | Seconds OpenSSH | Seconds gosftpd | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| W2, 10 000 files | 14.7 | 11.3 | 0.77 | 2.65 | 3.44 | 1.16 | 2.72 | 2.34 | 9.8 | 18.5 |
| W3, `ls -l` of 100 000 |  |  |  | 0.80 | 0.65 | 0.30 | 0.51 | 1.67 | 9.8 | 18.7 |
| W4, 32 uploads | 329.3 | 731.5 | 2.22 | 4.86 | 2.19 | 9.70 | 3.49 | 0.36 | 256.1 | 164.3 |
| W4, 32 downloads | 564.7 | 700.1 | 1.24 | 2.83 | 2.29 | 3.48 | 2.81 | 0.81 | 110.6 | 68.7 |

**Memory with no connection** (RSS): OpenSSH 7.7 MiB, gosftpd 12.1 MiB
after its start and 21.8 MiB a few seconds after the last workload.

The ratios are closer to 1 than on the cloud VM, with a newer processor
and a newer Go; which of the two counts for more was not measured.

## Against the targets

As measured in the two results above. Two later changes moved some of these
figures: see the end of [A heap ballast](#a-heap-ballast-2026-12-22).

| Target (ROADMAP §8.6, §11.1) | The cloud VM | The GitHub-hosted runner |
|---|---|---|
| W1: at least 80% of OpenSSH's throughput in (b) and (c) | Not met: 42–61%, except uploads with `aes128-gcm` in (c), 73% | Not met: 54–73%, except uploads with `aes128-gcm` in (c), 98% |
| W2: at most twice OpenSSH's CPU time | Not met: 3.01 times (3.85 before) | Not met: 2.34 times |
| Idle RSS at most 20 MB | Met after the start (11.7 MiB, 12.3 MB); not right after the workloads (24.9 MiB, 26.1 MB) | Met after the start (12.1 MiB, 12.7 MB); not right after the workloads (21.8 MiB, 22.9 MB) |

Where gosftpd is ahead: with 32 clients at once (W4) it uploaded 1.74
(VM) and 2.22 (runner) times as fast as OpenSSH with less than half its CPU
time and less memory, as one process serves every connection.

## Where the time goes

CPU profiles of gosftpd (`pprof`, ROADMAP §8.6), on the same machine
outside containers: 1 GiB uploads and downloads with `-B 32768 -R 64`
and `-B 261120 -R 64`, and W2.

**Changed since 2026-12-15:**

- **A user's own uploads.** Once a user had 4096 recorded uploads of their
  own (which let an uploader set the times of the files it created and
  rename them, for an hour), every new file scanned the whole record for
  the oldest entry, 0.13 ms each: 12% of W2's CPU. The record, and the one
  of stat redirects, now also keeps its entries in the order they expire,
  so the oldest is at the front: 0.4 µs.
- **Directory listings.** A listing kept every entry it had sent until the
  client closed it, because `pkg/sftp` asks for entries by their offset
  from the start: W3's 58 MiB, which the idle process also kept. `pkg/sftp`
  asks for them in order, one request at a time, so the entries before the
  offset asked for are dropped.

**Tried and not kept:**

- **Fewer system calls when sending.** `golang.org/x/crypto/ssh` writes
  each packet to the connection with a `write` of its own (18% of the CPU
  time of the uploads, 25% of the downloads); OpenSSH buffers what it sends
  and writes several packets at once. A connection that gathered the
  packets written while a `write` was under way, and sent them in one,
  measured against the unchanged server (3 runs of each, alternating):
  uploads used as much CPU time as before, W2 5% more and downloads 6–9%
  more, as copying the packets and handing them to another goroutine cost
  what the saved system calls had. Writing packets of 8 KiB and more
  directly did not change that.
- **Reusing `pkg/sftp`'s packet buffers.** Its `WithRSAllocator` option,
  marked experimental, takes a 256 KiB page for every packet it reads and
  keeps the pages until the connection ends: several MiB per connection,
  and hundreds with W4's 32 clients.

**Left:**

- **Allocation and copying per packet**, in `golang.org/x/crypto/ssh` (a
  new buffer for every packet read) and `pkg/sftp` (one for every packet
  and for the data of every READ), and the garbage collector that follows:
  about 40% of an upload's CPU time (copying 17%, allocating 11%, the
  collector's marking 11% and returning memory to the system 6%). Both are
  in the libraries; a heap ballast now cuts the collections
  ([below](#a-heap-ballast-2026-12-22)).
- **Handing requests between goroutines.** `pkg/sftp` passes every request
  to a worker goroutine and its answer back; waking goroutines took about a
  quarter of W2's CPU.
- **Larger reads.** `pkg/sftp` answers a READ with at most 32 KiB,
  whatever the client asks for, and so does gosftpd's answer to
  `limits@openssh.com`: in the measurements above, downloads in (c) were
  at most 8% faster than in (b), and larger READs would hold up to 255 KiB
  each while in flight.

## Larger writes: `limits@openssh.com`, 2026-12-22

With `aes128-gcm`, uploads in (c) were 61% faster than in (b) on the cloud
VM, as on 2026-12-15, and 34% on the GitHub-hosted runner; with
`chacha20-poly1305` they were not. `sftp` with its defaults (a) asks the
server for `limits@openssh.com` and sizes its requests by the answer,
which gosftpd now gives ([ADR 0004](adr/0004-limits-extension.md)):
WRITEs of up to 261 120 bytes, as OpenSSH's own server, and READs of 32
KiB. Measured on the cloud VM with W1 and W4, 5 runs, against the run of
2026-12-22 above (raw data:
[results.csv](benchmarks/2026-12-22-cloud-vm-limits/results.csv)):

| Measurement, gosftpd | Before | With the answer |
|---|---|---|
| W1 upload, `aes128-gcm`, (a): MiB/s (against OpenSSH) | 289.0 (0.50) | 465.5 (0.73) |
| W1 upload, `aes128-gcm`, (a): CPU s | 5.12 | 3.22 |
| W1 upload, `chacha20-poly1305`, (a): MiB/s | 231.3 | 207.9 |
| W1 downloads, (a): MiB/s | 388.4, 241.0 | 400.6, 223.3 |
| W4, 32 uploads: MiB/s (against OpenSSH) | 531.6 (1.74) | 676.5 (2.35) |
| W4, 32 uploads: CPU s | 4.75 | 3.60 |
| W4, 32 uploads: memory, MiB (lowest–highest run) | 170.6 (157.5–181.0) | 236.7 (188.0–301.7) |

The `chacha20-poly1305` uploads and the downloads are within the spread
(up to 33% for the time here). A WRITE now holds up to 255 KiB while it
waits in `pkg/sftp`'s queues, so the 32 uploads at once took about 2 MiB
more each, still less than OpenSSH's 245 MiB; the downloads of W4, right
after them, start with that memory too.

## A heap ballast, 2026-12-22

gosftpd's live heap during a transfer is 2–3 MiB, and Go's default
garbage collector collects whenever the heap has doubled, and not before
4 MiB: a collection for every 2–3 MiB allocated, while `x/crypto/ssh` and
`pkg/sftp` allocate a buffer for every packet. gosftpd now allocates 8 MiB
at start that it never uses, which the collector counts as live heap, so
that it collects less often ([ADR 0014](adr/0014-gc-ballast.md)). Measured
on the cloud VM with W1–W4, 5 runs, against the runs of 2026-12-22 above:
W1 and W4 with `limits@openssh.com`, W2 and W3 from the first results
section (raw data:
[results.csv](benchmarks/2026-12-22-cloud-vm-ballast/results.csv)).
gosftpd's throughput, with its ratio to OpenSSH's in the same run:

| Measurement, gosftpd | Before | With the ballast |
|---|---|---|
| W1 upload, `aes128-gcm`, (a) / (b) / (c): MiB/s (against OpenSSH) | 465.5 (0.73) / 285.8 (0.41) / 384.0 (0.61) | 617.2 (1.08) / 347.6 (0.50) / 664.6 (1.10) |
| W1 download, `aes128-gcm`, (a) / (b) / (c) | 400.6 (0.59) / 384.0 (0.49) / 397.8 (0.62) | 432.9 (0.71) / 461.1 (0.61) / 466.9 (0.70) |
| W1 upload, `chacha20-poly1305`, (a) / (b) / (c) | 207.9 / 211.2 / 213.9 (0.51 each) | 258.7 (0.62) / 253.1 (0.59) / 256.0 (0.62) |
| W1 download, `chacha20-poly1305`, (a) / (b) / (c) | 223.3 (0.53) / 226.0 (0.52) / 223.7 (0.52) | 250.1 (0.55) / 243.4 (0.52) / 245.0 (0.54) |
| W1, `aes128-gcm`, (a): CPU s, upload / download | 3.22 / 3.28 | 2.57 / 2.96 |
| W1: memory, MiB | 19.6–23.9 | 25.8–34.5 |
| W2: CPU s (against OpenSSH) | 6.30 (3.01) | 5.44 (2.62) |
| W2: memory, MiB | 18.1 | 27.4 |
| W3: CPU s; memory, MiB | 0.89; 18.8 | 0.77; 28.6 |
| W4, 32 uploads: MiB/s; CPU s; memory, MiB | 676.5; 3.60; 236.7 | 723.0; 3.40; 223.6 |
| W4, 32 downloads: MiB/s; CPU s; memory, MiB | 511.0; 4.30; 103.2 | 532.8; 3.87; 100.6 |
| Idle, after the start / right after the workloads, MiB | 11.6 / 25.2 | 12.1 / 38.1 |

The spread was up to 56% for the time and 44% for the memory (W4) in this
run. The memory of one transfer, and of W2 and W3, grew by 7–10 MiB: up to
8 MiB more garbage waits for a collection. With 32 clients (W4) it stayed
within the spread. Right after the workloads, the idle process kept 13 MiB
more; outside containers, after downloads, it took 31 MiB instead of 20
right after them, and 21 instead of 18 two and a half minutes later, once
the runtime's forced collection had run and returned the memory.

Against the targets, now: W1 reaches 80% of OpenSSH in (c) only for
uploads with `aes128-gcm` (110%), and stays at 50–70% otherwise; W2 takes
2.62 times OpenSSH's CPU time, against at most 2; idle RSS is under 20 MB
after the start (12.1 MiB) and not right after the workloads.

## Running them

```sh
make bench                  # or test/bench/run.sh OUT
RUNS=1 W1_MIB=64 WORKLOADS="w1 w3" test/bench/run.sh   # a quick look
```

They need Docker with Compose, Go, curl, jq, python3 and `ssh-keygen`, 4
CPUs and about 12 GiB of free memory, and take about half an hour. OUT
(default `out/bench`) gets `results.csv` (one row per run), `summary.md`
(the medians) and `environment.txt` (the machine and the versions).
`KEEP=1` leaves the containers running.
