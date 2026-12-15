# Benchmarks

`test/bench/run.sh` (`make bench`) measures gosftpd against OpenSSH's
`internal-sftp`, with OpenSSH's `sftp` client on both (ROADMAP §8.6). The
[Bench](../.github/workflows/bench.yml) workflow runs it on a GitHub-hosted
runner on demand. The results below come from one machine and are not a
promise for others.

## What is measured

| Workload | What |
|---|---|
| W1 | Upload and download of one 1 GiB file, with `aes128-gcm@openssh.com` and `chacha20-poly1305@openssh.com`, in three client settings: (a) `sftp`'s defaults, (b) `-B 32768 -R 64`, (c) `-B 261120 -R 64`. With (a), `sftp` asks the server for `limits@openssh.com`: `internal-sftp` answers, gosftpd does not ([ADR 0004](adr/0004-limits-extension.md)) |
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

## Results: 2026-12-15, a cloud VM

Intel Xeon at 2.10 GHz, 4 vCPUs, 15.7 GiB, Linux 6.18, Docker 29.9 with
cgroup v1; gosftpd at `206dd67` (v0.5.0 and 122 commits) with Go 1.26.9.
Raw data: [results.csv](benchmarks/2026-12-15-cloud-vm/results.csv),
[environment.txt](benchmarks/2026-12-15-cloud-vm/environment.txt). The
spread between runs of one measurement was up to 31% of its median for
the time and 35% for the memory (from the lowest to the highest run): a
shared machine, so a difference under about 20% is not a finding.

**W1**, one 1 GiB file (ratios are gosftpd / OpenSSH):

| Cipher | Client | Direction | MiB/s OpenSSH | MiB/s gosftpd | Ratio | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| aes128-gcm | (a) | up | 563.7 | 282.5 | 0.50 | 2.21 | 5.18 | 2.34 | 14.5 | 19.3 |
| aes128-gcm | (a) | down | 611.0 | 396.3 | 0.65 | 1.96 | 3.27 | 1.67 | 11.2 | 18.7 |
| aes128-gcm | (b) | up | 753.1 | 316.9 | 0.42 | 1.94 | 4.58 | 2.36 | 13.7 | 20.1 |
| aes128-gcm | (b) | down | 800.5 | 428.0 | 0.53 | 1.67 | 3.05 | 1.82 | 11.6 | 18.7 |
| aes128-gcm | (c) | up | 627.5 | 523.1 | 0.83 | 2.06 | 3.12 | 1.51 | 14.5 | 25.5 |
| aes128-gcm | (c) | down | 700.0 | 408.7 | 0.58 | 1.73 | 3.20 | 1.85 | 11.5 | 20.5 |
| chacha20-poly1305 | (a) | up | 383.0 | 204.0 | 0.53 | 3.20 | 7.94 | 2.48 | 14.4 | 21.0 |
| chacha20-poly1305 | (a) | down | 420.4 | 215.5 | 0.51 | 2.82 | 6.19 | 2.19 | 11.2 | 21.6 |
| chacha20-poly1305 | (b) | up | 395.7 | 210.4 | 0.53 | 3.04 | 7.68 | 2.53 | 13.6 | 21.7 |
| chacha20-poly1305 | (b) | down | 425.7 | 212.7 | 0.50 | 2.90 | 6.30 | 2.18 | 11.1 | 21.4 |
| chacha20-poly1305 | (c) | up | 384.3 | 200.9 | 0.52 | 3.13 | 7.73 | 2.47 | 14.3 | 21.3 |
| chacha20-poly1305 | (c) | down | 404.8 | 203.4 | 0.50 | 2.98 | 6.58 | 2.21 | 11.4 | 21.6 |

**W2–W4:**

| Workload | MiB/s OpenSSH | MiB/s gosftpd | Ratio | Seconds OpenSSH | Seconds gosftpd | CPU s OpenSSH | CPU s gosftpd | Ratio | Memory OpenSSH, MiB | Memory gosftpd, MiB |
|---|---|---|---|---|---|---|---|---|---|---|
| W2, 10 000 files | 7.7 | 3.7 | 0.48 | 5.07 | 10.60 | 2.19 | 8.43 | 3.85 | 9.7 | 20.8 |
| W3, `ls -l` of 100 000 | | | | 1.29 | 1.14 | 0.51 | 0.78 | 1.55 | 11.2 | 58.5 |
| W4, 32 uploads | 300.5 | 527.2 | 1.75 | 5.33 | 3.04 | 10.60 | 4.81 | 0.45 | 250.3 | 175.5 |
| W4, 32 downloads | 700.6 | 551.4 | 0.79 | 2.28 | 2.90 | 4.25 | 4.40 | 1.04 | 106.3 | 72.6 |

**Memory with no connection** (RSS): OpenSSH 7.6 MiB, gosftpd 11.5 MiB
after its start and 20.2 MiB a few seconds after the last workload; the Go
runtime returns freed memory to the system over the following minutes.

## Against the targets

| Target (ROADMAP §8.6, §11.1) | On this machine |
|---|---|
| W1: at least 80% of OpenSSH's throughput in (b) and (c) | Not met: 42–58%, except uploads with `aes128-gcm` in (c), 83% |
| W2: at most twice OpenSSH's CPU time | Not met: 3.85 times |
| Idle RSS at most 20 MB | Met after the start (11.5 MiB, 12.1 MB); not right after the workloads (20.2 MiB, 21.2 MB) |

Where gosftpd is ahead: with 32 clients at once (W4) it uploaded 1.75 times
as fast as OpenSSH with less than half its CPU time and less memory, as one
process serves every connection.

## Where the time goes

CPU profiles of gosftpd (`pprof`, ROADMAP §8.6), on the same machine
outside containers: 1 GiB uploads and downloads with `-B 32768 -R 64`,
and W2.

- **A system call per SSH packet.** `golang.org/x/crypto/ssh` writes each
  packet to the connection with a `write` of its own: 18% of the CPU time of
  the uploads (one status answer per 32 KiB written) and 25% of the
  downloads. OpenSSH buffers what it sends and writes several packets at
  once.
- **Allocation.** `pkg/sftp` allocates a new buffer for every packet it
  reads and for the data of every READ (9% of the downloads' CPU), and the
  garbage collector follows; its `WithRSAllocator` option, which reuses the
  buffers, is marked experimental and not used.
- **Handing requests between goroutines.** `pkg/sftp` passes every request
  to a worker goroutine and its answer back; waking goroutines took about
  20% of W2's CPU.
- **gosftpd's own.** Once a user has 4096 recorded uploads of their own
  (which let an uploader set the times of the files it created and rename
  them, for an hour), every new file scans the whole record for the oldest
  entry: 12% of W2's CPU. And a directory listing keeps every entry it has
  sent until the client closes it, because `pkg/sftp` asks for entries by
  their offset from the start: W3's 58 MiB.
- **Larger requests** (`limits@openssh.com`, ADR 0004) helped only uploads
  with `aes128-gcm`: 65% faster in (c) than in (b), the measurement with the
  widest spread. With `chacha20-poly1305` they did not, nor did they help
  downloads; OpenSSH with its defaults (a) was not faster than (b) here.

The work these findings ask for is M6-09 in [TASKS.md](../TASKS.md): it
changes the server, so it comes after v0.6.0, and the benchmarks run again
after it.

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
