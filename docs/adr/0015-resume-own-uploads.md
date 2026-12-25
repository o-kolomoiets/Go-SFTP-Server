# ADR 0015: Users resume only their own unfinished uploads

- **Status:** accepted, 2026-12-23, by the owner (decision D6 of the
  ROADMAP); amends ADR 0010 (which files are the user's own). Changed on
  2026-12-24, after PuTTY and FileZilla had gone on with uploads that a
  killed server had cut off, and on 2026-12-25, after macOS had filled such a
  gap with zeros (see "After a crash")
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
   marks its file, unless bytes are missing in the middle of it (see "No
   gaps"). There is no time limit, and the mark outlives a restart.
2. **The user's entry in memory still holds** (ADR 0010): they uploaded the
   file within `OwnTTL` (1 h) and nobody has changed it since. A client that
   cancels an upload closes the file like one that has sent everything, so a
   finished upload may be a piece as well, until its user renames it and says
   by that that it is not. File systems without extended attributes have only
   this.
3. **An upload of theirs still has it open**, as after a connection broke
   that has not timed out here yet. The resume then fails with "file is
   busy", not with a refusal that sends the user away.

None of them counts once the user has uploaded to the name again and the
bytes went elsewhere (a copy, a temporary file, a rename that found the name
taken): a client that resumes by this name then means the newer file, and
would add its end to the older one. The older file's mark says so from that
moment on, so this holds after a restart, too.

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
many bytes in the file, `2026-12-23T08:00:00Z+1048576 alice` for one that
was last marked then, still runs, and found so many bytes in the file when
it began.

- It names the user only on a file that is the user's own: one that the
  upload created, or that was the user's when it was opened. Overwriting
  somebody else's file up to a break does not make it one's own, because that
  would also give the right to rename it. Such an upload marks the file as
  nobody's, with no name after the space: the file is not whole, and the next
  upload has to know that a crash may have left a gap.
- It is set when the upload ends, and while it runs before its second write
  and then every 10 seconds, because a crash leaves no time for it. An upload
  of a single write has no mark after a crash: it is soon sent again, and the
  many small uploads that end well cost no extra system call.
  Files of 100 KB, sent in four writes, take 4 % longer one after the other,
  and 9 % longer 16 at a time.
- `;no-resume` in front of the space (`1048576;no-resume alice`) says that
  the file is not whole, but that nobody may continue it by this mark: its
  user has sent the file again since, or bytes are missing in the middle of
  it. gosftpd still has to know such a file, see [ADR
  0017](0017-what-a-client-means.md).
- It counts only while the file is as the upload left it, because a program
  on the host may write to the file in place (`cp whole.bin piece.bin` keeps
  the inode and its attributes): the size has to be the same. After a crash
  nobody knows the last size, so the file must not be smaller than when the
  upload began, and its modification time has to be within a minute of the
  mark.
- It is removed when an upload of the user to the file ends well, at the first
  write by another user, and when the user renames the file: a client that
  uploads under a temporary name says by that that the file is whole (ADR
  0017). The entry in memory lets the user continue a piece that had broken
  off before they renamed it, for an hour.
- The connection of the upload may have broken without gosftpd knowing it yet,
  when its user renames the file on a new one. The mark goes then as well, and
  comes back only if more writes arrive on the old one. So nobody may go on
  with a piece that is renamed that early. The mark stays when gosftpd knows
  that the file lacks bytes: a write was lost or refused, or there is a gap in
  front of its end.
- It is best effort: an error leaves the file unmarked, and the entry in
  memory decides.
- Clients cannot reach extended attributes: gosftpd has no request that
  reads or sets one. On macOS it uses them on APFS and HFS+ only, as macOS
  keeps those of other volumes in a file `._NAME`, which a client could
  upload. A local user who may write to the file can set one, and could
  change the file as well.

A resumed upload is the user's own again when it is closed, also after an
hour or a restart: it may then be renamed under the `upload` preset, and
hooks hear of it (ADR 0010).

### No gaps

A resume starts at the file's size. Were bytes missing in front of that, it
would keep the gap, and the finished file would be reported as `ok`.

- The writes of an upload are carried out one after another, in the order in
  which the client sent them. pkg/sftp hands them to eight goroutines, where
  one overtakes another now and then, so the gate in front of it gives each a
  turn, and the upload waits for that (`internal/sftpd/turns.go`). A file that
  the client sends from its beginning to its end then never has a gap,
  whatever stops gosftpd. It costs no speed, measured on ext4: most file
  systems take the writes to one file one at a time themselves.
- An upload keeps a record of the bytes that are there: those the file had,
  and those of its writes that succeeded.
- After a write that failed or was refused, writes that reach beyond its
  beginning are refused. Those in front of it go ahead: they may have been
  sent before, and a program that writes a file's header last can still do so
  on a full disk.
- When such an upload ends, its file is cut where its first gap begins, so
  that a resume goes on there. What lies in front of the gap is never cut.
- A file keeps its gap when what lies above may be more than the writes that
  were on their way at the same time. That is so when the gap is not where a
  write was lost: the client writes here and there, such as a program on
  sshfs, and may fill it later. It is also so when the file goes on more than
  20 MiB above the gap, which is more than clients have on the way that send a
  file in order: OpenSSH up to 65 writes of 255 KiB, PuTTY some 600 of
  4 KiB. Nobody may continue such a file under `own`, nor one whose
  size somebody else changed meanwhile, or in which bytes that the client sent
  again, such as a header, were lost.
- The mark of an upload says `;no-resume` when its file goes on more than 20
  MiB above the first gap, or when the gap begins at the same place at two
  marks in a row: it comes from a client that writes here and there, or that
  sets the size of a file before it sends it. After a crash nobody cuts such a
  file or, under `own`, appends to it. The next mark is an ordinary one again
  if neither is so. It is the same when bytes were lost that the client sent
  again: the file looks whole then, and is not.

### After a crash

When gosftpd is killed, the file has what the client sent first, and an upload
goes on at its end. Bytes can still be missing in front of that after a power
cut or a crash of the system, which had not written to the disk all that it
had taken, and when the client writes here and there. Nobody could cut the
file then, and gosftpd does not know what happened. A mark with a time in it
tells the next upload that continues the file, or writes to it in place. When
that upload opens the file, gosftpd looks for a gap (`SEEK_HOLE`) in the last
64 MiB, and not below the size that the file had when the upload began: gaps
there are the file's own, as in a sparse file that was appended to. It cuts
the file a MiB in front of the gap, because file systems find only whole
blocks. What follows depends on when the client asks for the size, from which
it goes on:

- **before it opens the file**, as OpenSSH does, which opens it with APPEND,
  and WinSCP, whose first write says what it is about to do ([ADR
  0017](0017-what-a-client-means.md)). It would go on behind the end. So the
  upload is refused with "the end of this unfinished upload was damaged and is
  cut off now; resume it again", and the next attempt goes on in the right
  place;
- **after it has opened the file**, as PuTTY and FileZilla do, with WRITE
  alone. They learn the new size and go on without an error. The first write
  is refused all the same if it begins behind the end.

A client that finds the file at its full size has nothing left to send, and no
upload goes on. gosftpd then looks for the gap when the client closes the file
that it has opened, or renames it ([ADR
0017](0017-what-a-client-means.md#nothing-left-to-send)).

This holds for every user who may continue the file by its mark, and for those
who may replace it, whoever began it. Before 2026-12-24 it held only for an
OPEN with APPEND. PuTTY and FileZilla were refused for good under the default
policy, and under `overwrite` they filled up a file that kept its gap: 16 of 28
files that `psftp` had resumed "successfully" after a SIGKILL differed from
what was sent. Since then, `psftp` has resumed 109 files under three policies,
34 of them with gaps, and all were right at the first attempt.

Until 2026-12-25 the writes ran side by side, so a kill could leave a gap in
any upload, and gosftpd relied on the file system to find it. A test in CI
then went on behind a gap that macOS had not reported. In an experiment on two
Macs (macOS 15.8, APFS) that happened in 54 of 13,322 searches, also after an
`fsync`: when a write lands behind the end of a file, APFS can fill what lies
between with zeros on the disk, and nobody can tell them from data. Linux 6.18
missed none with ext4, XFS and Btrfs; going by its source, XFS in older
kernels (5.14 to 6.9) can do the same as APFS. A test now kills gosftpd during
48 uploads: with writes side by side, 7 to 14 of the files had a gap, and in
their order none had, in 5,760 uploads.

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
- **Writing down where the gaps are** in the mark, so that a resume cuts a
  file exactly there after a crash. A mark is up to 10 seconds old, and the
  gap is in what was written last.
- **Leaving the gap in the file and cutting at the resume**, because only then
  the client shows what it is: it goes on at the end, or it fills the gap. The
  first `reput` after every full disk would be refused.
- **Counting the writes above the gap**, to spare programs that write small
  files here and there. PuTTY has more writes on the way than those.
- **Cutting a file where the first lost write began**, whatever it was. It
  needs no record of what is there, but one lost header would have emptied a
  file that had arrived whole.
- **Cutting 20 MiB off after every crash on macOS**, where the file system
  does not always tell. The first `reput` would be refused each time, and
  other file systems do not tell everything either: ZFS finds only gaps of
  whole records, 128 KiB or more.
- **Marking every upload when it opens.** After a crash it would also cover
  uploads of a single write, for two more system calls and two more metadata
  updates for every small file.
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
  resumed, and neither can one that a crash cut off before its second write or
  that broke off before the upgrade. Under the `upload` preset the user cannot
  delete the piece either, and the next upload becomes a copy.
- A user who starts over instead of resuming cannot go back to the piece.
- Programs on the host can tell an unfinished upload from a finished one:
  `getfattr -n user.gosftpd.unfinished FILE`. Not a cancelled one.
- Tools that copy extended attributes copy the mark. A copy of a piece is
  still a piece.
- A program on the host that changes a piece without changing its size goes
  unnoticed where files have marks. The resume can only add to it. For a
  minute after a crash, so does one that makes the piece larger: the resume
  then looks for a gap in its file.
- Windows has neither the attribute nor the time of a file's last change:
  there a change by somebody else goes unnoticed within the hour.
- **A power cut near the end of an upload can leave a file of the full size
  with a gap.** OpenSSH then takes it for complete ("destination file same size or
  larger"), and neither opens nor renames it, so nothing is refused. Its mark,
  which still has a time, tells: send the file again, or compare checksums.
- A gap goes unnoticed when a power cut lost more than 64 MiB of what was
  written last, when the missing write covered no whole block of the file
  system (usually 4 KiB, on ZFS 128 KiB or more), and on a file system that
  cannot tell where gaps are. Compare checksums after a power cut. When
  gosftpd is killed, that concerns only clients that write here and there; on
  macOS their gaps can be filled with zeros, too.
- Users who may replace files can continue a file that is not looked at: one
  whose mark says `;no-resume`, or, on a file system without extended
  attributes, any. So can everyone under `append-only` with the pieces of
  others. A gap there stays, as before.
- When an upload that writes over somebody else's file in place breaks off,
  the file has nobody's mark. It goes when the next upload to the file ends
  well, or when the file is renamed. After a crash only a rename by a user who
  may replace the file ends it, because gosftpd looks for the gap for them.
- **A client that writes here and there can lose a little of what the server
  took**, because it cannot be told from one that sends the file in order:
  what lies above a gap, up to 20 MiB. That happens when the very write that
  begins at the gap fails and the upload ends. It also happens after a crash,
  when the user resumes the file and the client had made the gap, or gone on
  filling it, in the last 20 seconds in which it wrote. A program that sends
  the parts of a file side by side to a disk that gets full should start over.
- An upload that writes over an old file in place and breaks off leaves the
  new bytes in front of the old file's end. A resume appends to that end.
  OpenSSH's `sftp` empties the file first, and `scp` once it has sent
  everything.
- A network file system may report a failed write only when the file is
  closed. The file has its mark by then, so it can be continued once the
  entry in memory, which knows better, has ended.
