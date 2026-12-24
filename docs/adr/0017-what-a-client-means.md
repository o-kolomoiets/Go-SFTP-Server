# ADR 0017: The first write says what an upload is, and a rename moves what was sent

- **Status:** accepted, 2026-12-24; amends ADR 0010 (WinSCP's resume) and
  ROADMAP §6.2 (row 3 of the OPEN table, the stat redirect)
- **Context:** WinSCP and many scripts upload under a temporary name
  (`big.bin.filepart`) and rename the file once it is whole. With the default
  `on_conflict = "rename"` that went wrong when an earlier upload under the
  temporary name had broken off, and nobody saw an error (tried with WinSCP
  6.7.2, whose connection was cut):
  1. **WinSCP goes on with the piece** after it has connected again. It opens
     the file with WRITE and CREAT, without APPEND, and writes from the
     piece's end. gosftpd took that OPEN for a new upload (ROADMAP §6.2, row
     3), because OpenSSH `scp` sends the same flags before it sends a whole
     file. The rest went to `big.bin (1).filepart`, behind a gap of zeros,
     and the rename gave the old piece the final name: a file cut off in the
     middle, which WinSCP reported as transferred. Under `version`, and with
     `atomic_uploads`, the final name got a file of the right size that began
     with zeros.
  2. **The client sends the file again** from its beginning under the same
     temporary name. The conflict policy keeps the piece and writes the file
     to `big.bin (1).filepart`. The client cannot know that. Its rename of
     `big.bin.filepart` moved the old piece, too.

  Hooks did not fire for such a rename (ADR 0010), but the wrong file had the
  right name.

## Decision

### The first write decides

An OPEN of an existing regular file with WRITE and CREAT, without TRUNC,
APPEND and EXCL, decides nothing. gosftpd answers it with a handle, and has
opened, created and changed nothing yet. Then:

- the **first write at offset 0** begins an upload by the conflict policy, as
  if the client had opened the file with TRUNC;
- the **first write further on** continues the file, as if the client had
  opened it with APPEND: `resume` says whose files that may be, and the bytes
  that are there cannot be changed. It must not begin behind the end of the
  file: "the file ends before the place where this upload goes on; resume it
  again";
- a **truncation before any write** begins an upload like a write at offset
  0: `scp` of an empty file sends nothing else. One to the size that a file
  with data has already decides nothing;
- a client that closes the handle without either has changed nothing. No copy
  appears, no hook fires, and the audit log has no `fs.upload`. Times that it
  sets on the handle are accepted and ignored.

If the first write is refused, every later request on the handle and the
CLOSE get the same answer. The audit log has one `fs.denied` event, and the
upload's result is `denied`. The OPEN itself is refused when neither way is
open to the user, such as another user's file under `reject`.

Where the user may replace files and the file is written in place
(`on_conflict = "overwrite"` with the `overwrite` permission, without
`atomic_uploads`), the OPEN decides as before: such a client may write
anywhere.

Requests of one session are carried out in parallel, so a later write could
overtake the first. The gate in front of pkg/sftp (`internal/sftpd/gate.go`)
therefore lets the first WRITE with data to an upload pass alone, as it does
an OPEN: after every earlier request has been answered, and before any later
one. It knows the handles of uploads from the answers to their OPENs. A
client waits for the answer to its OPEN anyway, so this costs one request's
time inside the server.

### Reading from an upload fails

A client may open a file for reading and writing, as sshfs does for a program
that updates it. pkg/sftp hands a READ from such a handle to the server as a
WRITE of as many zeros. Where the file is written in place (`overwrite`), the
client destroyed what it wanted to read, and was told that all went well; so
in v0.5.0. The gate now replaces the handle in such a READ by one that does
not exist, so pkg/sftp answers FAILURE ("bad file descriptor") and the file
stays as it is. sshfs 3.7.3 takes any refused READ for the end of the file, so
its programs see an empty file, as before. Serving the READ is an idea for
later (ROADMAP §5, backlog).

### A rename moves what the client sent

When an upload or a move goes to another name because the one it asked for
was taken, SFTP cannot tell the client. The client goes on as if the name had
been free, so gosftpd notes where its file went. A RENAME of the name that it
asked for then moves that file, and not the older one:

- **on the same connection as long as it lasts**: WinSCP may wait for minutes
  for the answer to a question. If the file is gone, the rename fails with
  "no such file", and the older one is not touched;
- **until the client may know both files**, because it has listed the
  directory or read the older one: then the file that it names is meant. A
  listing by another connection of the user counts once 60 seconds have
  passed since the upload ended, because a program that transfers files in
  the background shows the directory meanwhile;
- until an upload to the name gets it, or continues the file that has it, or
  until the client has moved or removed the file.

On another connection of the same user, and after a listing, the name means
the file that has it, with one exception: **a file that is known not to be
whole**. Its upload is still running, broke off or was refused. If the user
has sent a whole file to that name since, within the last hour, that one is
moved. rclone uploads on one connection and moves on another, some programs
list the directory between the upload and the rename, and nobody wants a
piece under the final name. For the same reason a rename by its user ends the
mark of an unfinished upload (ADR 0015): a client that renames a file says
that it is whole, also when its connection broke right before the CLOSE.

### A removal removes the file of that name, except to clean up

A person who types `put` and then `rm` names the file that they see. A client
that replaces a file with REMOVE and RENAME, as WinSCP does, would delete what
it has just sent if the name stood for that. So a REMOVE removes the file that
has the name.

One case is different: the client cleans up after a failure. When an upload
to the name went elsewhere or was refused, and then failed, a REMOVE of the
name within 60 seconds removes what is left of the upload. If nothing is left,
it fails with "no such file". rclone sends such a REMOVE after every upload
that fails. With `--inplace`, when it uploads under the final name, it used to
delete the older file by it, which the conflict policy is there to protect.
This ends, too, once any connection of the user has listed the directory, or
the client has read the older file.

### What the log says

`path` in the audit log stays the name that the client used. When the file
was another one, `fs.rename`, `fs.remove` and `fs.setstat` name it in
**`actual_path`**, and hooks get it as `GOSFTPD_ACTUAL_PATH`. The permission
check looks at the file that is moved: with the `upload` preset it is the
user's own upload.

The notes are in memory, the last 1024 of each user. The stat redirect
(`stat_redirect`, 60 seconds) stays what it was: it answers questions about
the name, and moves nothing.

## Consequences

- After either case above, the final name has the whole file, and the audit
  log marks the rename as `"uploaded":true`, so hooks fire.
- After the second case the old piece stays, as `big.bin.filepart`, or under
  `version` in the versions directory. gosftpd deletes nothing that a client
  did not ask it to delete. The `upload` preset cannot remove it either.
- **WinSCP removes the old file itself** before it renames `NAME.filepart` to
  `NAME`. Where the user may delete files, no conflict is left when the rename
  comes: the old file is gone, also under `version`, without a version of it.
  Where they may not, WinSCP reports the refused removal and leaves the whole
  file as `NAME.filepart`. That is a setting of WinSCP
  ([interop.md](../interop.md#winscp) says which), and `version` has never
  kept what a client deletes. Keeping it is an idea for later (ROADMAP §5,
  backlog).
- An upload that its client cancelled ends with a CLOSE, like a whole one
  (ADR 0015). gosftpd cannot know it as a piece: after a listing, or on
  another connection, a rename of the name moves it. And when the client
  removes the name after it cancelled a second upload, the older file goes,
  as before.
- A file that somebody changed in place after the upload, such as a hook, is
  not taken for the one that was sent any more. The rename by the old name
  then fails, with nothing moved. Hooks should leave files under a temporary
  name alone ([hooks.md](../hooks.md#a-file-arrived)).
- When a program removes a temporary name by one connection, sends the file
  again by a second and renames it by the first, the first one still means
  what it sent itself.

## Alternatives

- **Take WRITE and CREAT for a resume** in every case. OpenSSH `scp` would
  then be refused with "existing data is immutable" whenever a file exists.
- **Guess from what the client asked before**: a client that asks for the
  size of the file means to go on. `scp` does so as well.
- **Know the clients by their version string.** WinSCP is not the only one
  (JSch opens files the same way), and a library's name says nothing about the
  program that uses it.
- **Replace the user's own piece** when it is sent again from its beginning,
  so that nothing is left over. It would delete a file for a user who may not
  delete, and if the second upload breaks off as well, both pieces are gone.
  Possible later, on top of this.
- **Refuse to rename the older piece.** Nothing wrong would get the final
  name, but the upload would fail each time, and the message that explains it
  is one that few clients show.
- **Follow the stat redirect** (60 seconds, all sessions of the user). Too
  short for a client that waits for an answer, and wrong for two programs that
  use one account and the same temporary names: each has to move its own file.
- **Follow the name after a listing, too.** A person who deletes or renames
  the old file that they see would hit the new one.
- **Let a removal mean the file that was sent, always**, like a rename. That
  was the first version of this decision, and a review found what it breaks:
  see "A removal removes the file of that name".

## Code and tests

`internal/vfs/undecided.go` (the first write), `internal/vfs/elsewhere.go`
(what a name stands for), `internal/sftpd/gate.go` (the order, and reading).
`TestFirstWriteDecides` compares an upload with these flags, under every
policy, with and without `atomic_uploads`, in every resume mode, with two sets
of permissions, for a piece and for another user's file, with the same upload
opened with TRUNC or APPEND: the same files, the same names and the same
answers. `TestMeantFile`, `TestMeantAcrossConnections` and
`TestTwoProgramsOneName` cover what a rename means, `TestPiecesStayPieces`
that no piece gets the final name, `TestCleanUpAfterFailure` what a removal
means. `TestTemporaryNames` and `TestReadFromUpload` go through a real client.
