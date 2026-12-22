# ADR 0014: A heap ballast for fewer garbage collections

- **Status:** accepted, 2026-12-22
- **Context:** ROADMAP M6 asks to close the gaps the benchmarks found
  (M6-09). After the fixes in gosftpd's own code and `limits@openssh.com`
  (ADR 0004), the CPU profiles of a transfer showed allocation and the
  garbage collector at about 40% of its CPU time
  ([benchmarks.md](../benchmarks.md#where-the-time-goes)). The allocations
  are in `golang.org/x/crypto/ssh` (a buffer for every packet read) and
  `pkg/sftp` (one for every packet and for the data of every READ): a 1 GiB
  transfer allocates more than 1 GiB. Its live heap is 2–3 MiB, and Go's
  default (`GOGC=100`) collects whenever the heap has doubled since the
  last collection, and not before it reaches 4 MiB: a collection for every
  2–3 MiB allocated.

## Decision

At start, gosftpd allocates a ballast of 8 MiB (`internal/gctune`) and
keeps it for the life of the process. The collector counts it as live
heap: the heap goal grows by 16 MiB, and the garbage that may pile up
between two collections by 8 MiB, whatever the size of the heap.

- `main` allocates it right after the Landlock probe. Go clears the memory
  of a new large object only where that memory was used before, and
  nothing else writes to a pointer-free object's pages, so while the
  process has freed no memory at the top of its heap, the ballast's pages
  take address space but no physical memory. `TestBallastNotResident`
  runs gosftpd's `main` package as far as that, with every package's
  initialisation before it, and counts the ballast's resident pages with
  mincore(2).
- With `GOGC` in the environment, other than empty, there is no ballast:
  the operator's setting stays. `GOMEMLIMIT` counts the ballast as heap.
- The heap metrics (`go_memstats_heap_alloc_bytes`,
  `go_memstats_sys_bytes`) include it; `process_resident_memory_bytes`
  does not.

Measured on the cloud VM of the benchmarks, outside containers: three
1 GiB uploads and three downloads with `sftp`'s defaults and
`aes128-gcm@openssh.com`, and W2's 10 000 files of 4 KiB; two runs of
each. gosftpd's CPU time, and its peak RSS:

| Setting | Uploads, CPU s | Downloads, CPU s | Peak RSS, MiB: up / down / W2 |
|---|---|---|---|
| Go's default | 15.2, 15.1 | 11.4, 10.6 | 30–33 / 24–25 / 21–22 |
| Ballast of 6 MiB | 10.6, 9.4 | 8.2, 7.6 | 34–35 / 29–30 / 27–28 |
| **Ballast of 8 MiB** | 9.6, 9.1 | 7.3, 7.1 | 37 / 32–33 / 29–30 |

W2's CPU time stayed within its spread: it spends its time elsewhere. An
idle process that had served nothing took 18.8 MiB without the ballast and
19.1 with it. The benchmarks in containers are in
[benchmarks.md](../benchmarks.md#a-heap-ballast-2026-12-22).

## Alternatives

- **Setting GOGC after every collection** from the live heap it left, for
  a heap goal of at least 16 MiB (`runtime.AddCleanup` on an object
  allocated to be collected, which arms the next). It saved as much for
  one transfer and changed nothing where the live heap is large. But the
  new GOGC comes after the collection, sometimes several collections
  later, and a GOGC set for a small heap then applies to a large one: when
  32 downloads started at once (the benchmarks' W4), the peak was 216 and
  241 MiB in two of 11 runs, against 62–111 MiB in 15 runs without it. A
  ballast's goal never depends on when it was set.
- **A fixed GOGC** (200 in the packages and the image, or `SetGCPercent`
  at start). It saved less for one transfer (a heap goal of at least
  8 MiB) and costs in proportion where the heap is large: in W4, 20% more
  memory for the uploads and twice as much for the downloads (on average
  over four runs of each, 82 and 164 MiB). A ballast adds the same 16 MiB
  to the goal at every size.
- **Fewer allocations.** They are in the libraries; `pkg/sftp`'s
  allocator option keeps 256 KiB per packet until a connection ends
  ([benchmarks.md](../benchmarks.md#where-the-time-goes)). Changes there
  are for upstream (the post-1.0 backlog in ROADMAP §5), and would also
  cut the collections.
- **`GOMEMLIMIT` with a larger GOGC.** A limit is the operator's to set:
  gosftpd does not know the memory of its machine or container.
- **Leaving it to the operator** (documenting `GOGC`). Few would set it,
  and transfers would keep taking more CPU time.

## Consequences

- A transfer takes less CPU time: a third outside containers, as above;
  10–44% in the benchmarks' containers with 2 CPUs, most of them about a
  fifth. Its peak resident memory grows by 4–10 MiB.
- Up to 8 MiB more garbage can wait for a collection, at any heap size;
  an idle process collects within two minutes (the runtime's forced
  collection) and returns the memory to the system after that.
- The ballast takes no physical memory only as long as nothing before it
  has freed memory at the top of the heap, which a new import's
  initialisation could; `TestBallastNotResident` would show it. With
  transparent huge pages set to `always` (the default of RHEL and its
  rebuilds), a huge page at either end of the ballast that also holds
  used memory can become resident: up to 4 MiB. On Windows, the ballast's
  8 MiB are committed memory, which job and container memory limits
  count, though no page of it is written.
- `GOGC` in the environment turns it off
  ([operations.md](../operations.md#memory-and-the-garbage-collector)),
  which [compatibility.md](../compatibility.md) lists.
