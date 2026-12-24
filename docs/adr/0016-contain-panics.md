# ADR 0016: A panic ends one session, not the server

- **Status:** accepted, 2026-12-23, by the owner (item 16 of the ROADMAP's
  backlog); amends ADR 0011 (the systemd unit)
- **Context:** Go ends the whole process when a goroutine panics, by a nil
  pointer or an index out of range for example, and nothing in that same
  goroutine recovers. gosftpd recovered only in the goroutine that serves a
  connection. The operations of an SFTP session run in goroutines of
  `pkg/sftp`, so one bug that one user's file name could trigger ended
  everybody's connections, with uploads cut in the middle and no
  `session.end` in the audit log. The packaged unit then left the server
  stopped: Go exits with status 2 after a panic, and the unit does not
  restart on 2, which means a configuration error. The owner decided that
  only the session may end, and that the server has to go on.

## Decision

A panic ends the smallest thing whose state it leaves unknown. Everything
else goes on, and the panic is reported.

| Where it panics | What ends |
|---|---|
| An operation of an SFTP session, or what serves the session | The session. Other sessions, also those of the same connection, go on. |
| The login, the checks of a connection (idle, keepalive), its channels and requests | The connection |
| A delivery to a hook | The delivery: it counts as failed. The hook goes on with the next event. |
| A reload | The reload: it fails with the reason `internal`, and the running configuration stays. Only while the server switches to the new one may parts of both be in use afterwards; the log says so, and to reload again. |
| A background task: removing old temporary files, checking a failed audit log, watching host certificates | This run of the task |
| A request to the admin listener | The request, with status 500 |
| Accepting a connection | Nothing: the server tries again, as after any error of the listener. |
| The loop of a hook's worker, of the admin listener or of the reloads, between two events, requests or signals: a few lines that do nothing else | The worker, the admin listener or the reloads, until a restart |

### How a session ends

1. No further operation begins in the session. Requests run side by side,
   so this can meet some that the client sent before the one that panicked:
   the answer is `internal server error`. What arrives later gets none.
2. The answers that are still owed are sent, for at most a second.
3. What the session has open is closed. An upload counts as interrupted: a
   file under its own name stays, and its user can resume it (ADR 0015); a
   temporary file is removed. The event of an open upload or download has the
   result `aborted`, or `error` if one of its writes or reads was lost to the
   panic.
4. The client gets exit status 1 and the end of the channel. OpenSSH's
   `sftp` says "Connection closed".

If it is the end of an upload that panics, the file is free for others all
the same. But its user may not be able to resume it, and a temporary file may
stay until the next cleanup (ADR 0010). Nor may an upload be resumed when its
client leaves at the moment of the panic: a write that is refused because of
it can then be noted too late to say where the file ends. Its user sends the
file from the start.

The client can open a new session at once, on the same connection if it has
others there.

An operation that changes files may have done its work before it panicked.
So it is audited with the result `error`, even if nothing says how far it
came, and no hook hears of it. This is the one case in which `fs.rename`,
`fs.mkdir`, `fs.rmdir`, `fs.remove` and `fs.setstat` have that result.

### Locks

A lock that stays held after a panic would stop everyone who needs it, which
is worse than a crash: the server would look alive and not answer. So every
lock is released by a `defer`, which directly follows it but for the two that
the test below names, and code that calls something else under a lock leaves
its data in order first.

### What is reported

- The log has an error that begins with "internal error", with what panicked
  (`panic`), the function and line (`at`) and the user, the operation and the
  path if they are known. The stack comes at most once a minute, so that a client
  that found a way to cause the panic cannot fill the disk with stacks.
- `gosftpd_panics_total` counts. A panic is always a bug, so an alert on any
  increase is right ([metrics.md](../metrics.md#queries-and-alerts)).
- The audit log gets the events that the end of a session or connection
  always has. An audit log that panics counts as failing (`audit.on_error`
  decides what then happens) until a later check succeeds.

### What still ends the server

A panic can be recovered only in its own goroutine. Some goroutines of
`pkg/sftp` and `golang.org/x/crypto/ssh` run only their own code, and
gosftpd cannot reach into them. And the Go runtime ends the process without
a panic when memory runs out, when a stack overflows or when it finds a map
used by two goroutines at once.

On Windows, for which there are no builds of gosftpd yet, a nil pointer is
such a case too, on processors with AMX (newer Intel Xeons). Windows reports
the fault on the goroutine's own stack, and where that has too little room
left, Go ends the process
([golang/go#81238](https://github.com/golang/go/issues/81238), open in
December 2026). Other panics are recovered there as everywhere.

For these cases the server has to come back by itself. The packaged unit
sets `GOTRACEBACK=crash`: Go then ends a crashed process with SIGABRT
instead of exit status 2, `Restart=on-failure` starts it again after two
seconds, and `RestartPreventExitStatus=2` still holds for configuration
errors, which a restart does not fix. The log gets the stacks of all
goroutines, a few hundred lines on an idle server.

SIGABRT also dumps core, and that would contain the host's private keys. So
the unit has `LimitCORE=1`. One byte is less than any core file has, so the
kernel writes none, and a limit of exactly 1 also keeps it from starting a
program that collects core dumps (`core_pattern` with a pipe: apport,
systemd-coredump). With 0 it starts that program all the same: on Linux 6.18
the program got 89 MB of an idle gosftpd's memory, and nothing with 1.
Since Linux 6.16 `core_pattern` can also name a socket (`@…`). No limit holds
that back, so what listens there decides. systemd listens there from version
262 on, with Linux 6.17, and by its sources stores no core of a process whose
limit is below one page.
`CoredumpFilter=0`, which would leave all memory out of a dump, is no help:
systemd 249 and 252 as Ubuntu 22.04 and EL 9 ship them do not apply it.

In a container there is no such unit. The process ends with status 2, which
restart policies restart, and dumps no core.

## Alternatives

- **One process per connection**, as OpenSSH has. It would also contain what
  a `recover` cannot. But bans, limits, metrics, hooks, the audit log and
  the record of a user's own uploads are shared by all connections, and
  every process would need them through a protocol of its own. It stays
  possible, for a reason that weighs more than bugs we know nothing of.
- **An SFTP server of our own in place of `pkg/sftp`'s**, so that no
  goroutine is out of reach. ADR 0003 chose the library, and what it does by
  itself is small: it splits packets and sorts answers.
- **A copy of the libraries with a `recover` added**. Every update of them,
  and those of `x/crypto` are mostly security fixes, would wait for us.
- **Crash and restart quickly.** Everybody loses their transfers for the
  bug that one client meets, and a client that can repeat it keeps the
  server down: systemd gives up after five starts in a minute.
- **End the connection, not only the session.** What sessions share and an
  operation changes, such as the claims on files that are being written and
  the record of a user's own uploads, they share with the sessions of all
  connections. Ending one connection would protect none of it.
- **Another exit status for configuration errors**, or no
  `RestartPreventExitStatus=2`. The first breaks scripts and the desktop
  app, which know 2; the second repeats a wrong configuration five times.

## Consequences

- Code that starts a goroutine has to decide what a panic in it ends. A test
  fails for a goroutine that does not contain panics, and for a lock that is
  not released by a `defer` (`internal/obs/rules_test.go`); another one
  calls every method that `pkg/sftp` may call and makes it panic.
- The tests of the other packages fail on every "internal error" in the log,
  since a contained panic would otherwise pass unnoticed.
- A test makes the server panic with a call of `panic` where it can. One that
  needs a nil pointer calls `testutil.NeedMemoryFaults`, which skips it on
  Windows.
- Before this was merged, a copy of the server got a possible panic in
  front of every statement of its packages. A test ran all kinds of
  requests of three users at once, let one of the 3710 places they reach
  panic, and checked that the server lived, that at most one connection
  noticed, and that a second round of all requests went well. That found three
  flaws: a file that stayed busy, an audit log that stayed closed and a
  hook's queue over which the server crashed when it stopped.
  Another test did so with the 1472 places of a reload, and then reloaded
  twice more. That found four: a look at a disk that ended the server,
  directories of new mounts that stayed open, and hooks and old mounts that
  the next reload could not finish with. What still ends the server is a
  panic before a function's first `defer`, or inside one, where the
  statements are few and cannot fail by themselves.
- `make faults` makes that run again, and `faults.yml` does so each night
  ([development.md](../development.md#panics)). It fails for a new place
  where a panic ends the server, breaks something for others or leaves
  something behind. `test/faults/accepted_test.go` names those that stay, with
  the reason.
