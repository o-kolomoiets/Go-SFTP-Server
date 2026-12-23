# ADR 0015: Users resume only their own unfinished uploads

- **Status:** accepted, 2026-12-23, by the owner (decision D6 of the
  ROADMAP); amends ADR 0010 (which files are the user's own)
- **Context:** a client resumes an upload by appending to the file that has
  its name, and SFTP says nothing about what that file is. With
  `resume = "append-only"`, the default so far, gosftpd kept the bytes the
  file had, but let everyone with the `write` permission append to every
  file of a mount: in a shared inbox one partner could add to another's
  file, under every `on_conflict` policy. The self-assessment lists it as an
  open finding. It also happened by accident: an interrupted upload to the
  name of an existing file wrote a copy (`rename`) or a temporary file
  (`version`), and once the stat redirect had ended, `reput` added the end
  of the new file to the old one. Turning resume off is no answer: a drop-box
  is for large files over bad connections.

## Decision

`resume` gets a third value, `own`, and it is the default: users may
continue their own unfinished uploads and nothing else. `append-only` keeps
its meaning, and `off` too. In every mode the bytes a file has stay.

A file is a user's own unfinished upload when one of these holds:

1. **It is marked as theirs.** An upload that does not end well (its
   connection broke, the server stopped, a write was refused or failed)
   marks its file. There is no time limit, and the mark outlives a restart.
2. **The user's entry in memory still holds** (ADR 0010): they uploaded the
   file within `OwnTTL` (1 h) and nobody has changed it since. A client that
   cancels an upload closes the file like one that has sent everything, so a
   finished upload may be a piece as well. File systems without extended
   attributes have only this.
3. **An upload of theirs still has it open**, as after a connection broke
   that has not timed out here yet. The resume then fails with "file is
   busy", not with a refusal that sends the user away.

None of them counts once the user has uploaded to the name again and the
bytes went elsewhere (a copy, a temporary file, a rename that found the name
taken): a client that resumes by this name then means the newer file, and
would add its end to the older one. The older file loses its mark at that
moment, so this holds after a restart, too.

Who may replace files (`on_conflict = "overwrite"` with the `overwrite`
permission) may continue every file: they could replace it as well.

Everything else is refused with PERMISSION_DENIED, "only your own unfinished
uploads can be resumed", an `fs.denied` event with that reason. The check
looks at the opened file, not at its name, and once the upload has claimed
the file as its only writer, it looks again whether the file changed in
between. A user who is refused never claims the file, so nobody can hold up
another user's resume, and never opens it for writing either: programs on
the host that wait for a file to be closed after writing (inotify) would
take the refusal for an upload.

### The mark

The extended attribute `user.gosftpd.unfinished` holds how the upload left
the file, and the user's name: `1048576 alice` for one that ended with so
many bytes in the file, `2026-12-23T08:00:00Z alice` for one that was last
marked then and still runs.

- Only a file that is the user's own gets one: a file the upload created, or
  one that was the user's when it was opened. Overwriting somebody else's
  file up to a break does not make it one's own, because that would also
  give the right to rename it.
- It is set when the upload ends, and every 10 seconds while it runs: a
  crash leaves no time for it, and a shorter upload is soon sent again. So
  the many small uploads that end well cost no extra system call. A resume
  marks its file with its first write.
- It counts only while the file is as the upload left it, because a program
  on the host may write to the file in place (`cp whole.bin piece.bin` keeps
  the inode and its attributes): the size has to be the same. After a crash
  nobody knows the last size, so the file's modification time has to be
  within a minute of the mark.
- It is removed when an upload of the user to the file ends well, and at
  the first write by another user.
- It is best effort: an error leaves the file unmarked, and the entry in
  memory decides.
- Clients cannot reach extended attributes: gosftpd has no request that
  reads or sets one. On macOS it uses them on APFS and HFS+ only, as macOS
  keeps those of other volumes in a file `._NAME`, which a client could
  upload. A local user who may write to the file can set one, and could
  change the file as well.

### No gaps

Writes of one upload run in parallel, so some may land above one that did
not. A resume starts at the file's size and would keep the gap, and the
finished file would be reported as `ok`.

- After a write that failed, or that the append-only guard refused in part,
  the upload takes no more writes, and its file is cut where the missing
  bytes begin, as after a refusal for `min_free_space`.
- After a crash nobody could cut the file. The first resume looks for a gap
  (`SEEK_HOLE`) in the last 64 MiB, more than parallel writes can leave. It
  cuts the file a MiB in front of the gap, because file systems find only
  whole blocks, and is refused with "the end of this unfinished upload was
  damaged and is cut off now; resume it again": the client has already asked
  for the size and would write from there.
- A file with more than 64 MiB above the gap was not uploaded from start to
  end (sshfs writes here and there). It stays as it is.

A resumed upload is the user's own again when it is closed, also after an
hour or a restart: it may then be renamed under the `upload` preset, and
hooks hear of it (ADR 0010).

## Alternatives

- **Keep `append-only` and document it**, as before. The owner decided
  against it: a drop-box promises that others cannot touch what one sent.
- **Only the entries in memory.** They end after an hour and with the
  process, and a resume is needed most after a night or a restart.
- **A state file or a hidden file next to the upload** with the owner's
  name. It has to follow renames, moves and removals, also those made on the
  host; an attribute moves with the file and disappears with it. gosftpd has
  kept its state out of the mounts and out of a database so far.
- **The file's owner (uid).** All files belong to the account gosftpd runs
  as.
- **The modification time in every mark**, not the size. Clients set it on
  their files, and some network file systems change it when they write a
  closed file out.
- **A time limit for marked files.** Nothing gets safer by it: the file is
  the user's piece until somebody else changes it.
- **Marking every upload when it opens.** It would cover short uploads after
  a crash too, for two more system calls and two more metadata updates for
  every small file.
- **Answering the client's question for the size with the size up to the
  gap** after a crash, so that no resume is refused. Every STAT would have
  to open the file and read its attributes.

## Consequences

- **Users who append to files they did not just upload are refused**: a log
  that grows by an `sftp` append every day, or a file that a colleague or a
  program on the host put there. `resume = "append-only"` for that mount
  gives them back what they had. The changelog says so under Upgrading.
- A configuration that sets `resume = "append-only"`, as the full example
  did, keeps the old behaviour.
- After a restart, an upload that its client cancelled can no longer be
  resumed, and neither can one that a crash cut off in its first 10 seconds
  or that broke off before the upgrade. Under the `upload` preset the user
  cannot delete the piece either, and the next upload becomes a copy.
- A user who starts over instead of resuming cannot go back to the piece.
- Programs on the host can tell an unfinished upload from a finished one:
  `getfattr -n user.gosftpd.unfinished FILE`. Not a cancelled one.
- Tools that copy extended attributes copy the mark. A copy of a piece is
  still a piece.
- A program on the host that changes a piece without changing its size goes
  unnoticed after an hour or a restart. The resume can only add to it.
- Windows has neither the attribute nor the time of a file's last change:
  there a change by somebody else goes unnoticed within the hour.
- A power cut can lose more than 64 MiB of what was written last. A gap
  further back than that goes unnoticed: compare checksums after one.
