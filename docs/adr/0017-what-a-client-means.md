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
  with data has already decides nothing. A client that sets another size than
  0 and sends nothing wanted the old file changed: its CLOSE is refused
  ("existing data is immutable"), and no file of zeros stays;
- a client that closes the handle without either has changed nothing. No copy
  appears, no hook fires, and the audit log has no `fs.upload`. Times that it
  sets on the handle are accepted and ignored, and a write without data says
  nothing.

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
time inside the server. An FSETSTAT that sets the size of an upload passes
alone as well: carried out next to the writes that the client sends after it,
it cut off what they had written.

### Nobody goes on with a file that is gone

A client asks for the size of the file that it goes on with, and the file can
be gone when it opens it: a hook has moved it, or somebody deleted it while
WinSCP waited for an answer. The OPEN then creates a new file, and the client
begins to write far behind its end. In v0.5.0 that made a file that began with
zeros, and every answer was OK.

An upload that creates its file is therefore refused with "the file ends
before the place where this upload goes on; resume it again" when its first
write begins further on, and nothing of it stays:

- with APPEND, wherever that is;
- without APPEND and TRUNC, at exactly the size that gosftpd last told this
  session, if that was the size of this name and the client has not removed or
  moved the file itself. Anywhere else is allowed: programs on sshfs create a
  file and write where they like.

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
been free. So gosftpd remembers what a user sent to a name, on all of their
connections, in the order in which it ended, and which session sent it. (A
session is an SFTP session; two of them over one SSH connection are two.)

**The session's own last upload to the name counts first**, or its last move
to it, whatever file has the name now, for as long as the session lasts:
WinSCP may wait for minutes for the answer to a question. After an upload that
failed that is 60 seconds. A RENAME of the name moves that file and not the
older one,

- unless the client may know both files, because it has listed the directory
  or read the older one since: then the file that it names is meant. A listing
  by another connection of the user counts once 60 seconds have passed since
  the upload ended, because a program that transfers files in the background
  shows the directory meanwhile;
- unless its upload failed, and the user has sent the whole file again since
  on another connection: then that one is moved.

If the file is gone, the rename fails: "what was sent to this name is gone;
the file that has it now is another one" ("no such file" for the client). The
older file is not touched. It succeeds if the very file that was sent has the
name by now, or if the user has sent it again since and it got the name.

**Otherwise the name means the file that has it**, with one exception: a file
that is known not to be whole. Its upload is still running, broke off or was
refused. If the user has sent a whole file to that name since the piece began,
within the last hour, that one is moved, whichever session sent it and whoever
has listed the directory. rclone uploads on one connection and moves on
another, some programs list the directory between the upload and the rename,
and nobody wants a piece under the final name. For the same reason a rename by
its user ends the mark of an unfinished upload (ADR 0015): a client that
renames a file says that it is whole, also when its connection broke right
before the CLOSE.

Once a file has been moved, by any of its names and on any connection of the
user, the names that it was sent to do not stand for it any more. The session
that moved it means nothing else by the name either; what another session sent
to it stays noted. When a directory is moved, all names in it are forgotten.

### A removal removes the file of that name, except to clean up

A person who types `put` and then `rm` names the file that they see. A client
that replaces a file with REMOVE and RENAME, as WinSCP does, would delete what
it has just sent if the name stood for that. So a REMOVE removes the file that
has the name.

One case is different: the client cleans up after an upload that went
elsewhere. It means what is left of that upload, and if nothing is left, the
REMOVE fails like the rename above, also when it comes twice. A client cleans
up when

- the session's last upload to the name, or the last one of the user, has
  failed within the last 60 seconds: broke off, or had a request refused.
  rclone sends such a REMOVE after every upload that fails, on any of its
  connections. With `--inplace`, when it uploads under the final name, it used
  to delete the older file by it, which the conflict policy is there to
  protect;
- or the session's own upload is still open. Up to version 1.75 rclone does
  not close the file of a failed upload before it removes it.

It does not when the client may know both files, as above, but at once for any
connection of the user, if the listing came after the failure; nor when the
user has sent the file again since, whole, and it got the name. An upload that
the first write began, as with `scp`, counts only for its own session: such
programs do not clean up on another connection, and a person whose `scp` was
refused may delete the older file to make room. A resume that breaks off before
it has sent anything is no failed upload: the file is what it was.

### What the log says

`path` in the audit log stays the name that the client used. When the file
was another one, `fs.rename`, `fs.remove` and `fs.setstat` name it in
**`actual_path`**, and hooks get it as `GOSFTPD_ACTUAL_PATH`. The permission
check looks at the file that is moved: with the `upload` preset it is the
user's own upload.

All this is in memory, for the last 4096 names of each user and the last 16
uploads to each. A name to which everything got takes no place. The stat
redirect (`stat_redirect`, 60 seconds) stays what it was: it answers questions
about the name, and moves nothing. So on a connection that lasts, a STAT of the
name can tell of the older file while a RENAME moves the one that was sent.

## Consequences

- After either case above, the final name has the whole file, and the audit
  log marks the rename as `"uploaded":true`, so hooks fire. The exception is a
  connection that broke right before the CLOSE: WinSCP connects again, has
  nothing left to send, and renames the file. gosftpd cannot tell that it is
  whole, and marks nothing
  ([hooks.md](../hooks.md#a-file-arrived)).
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
- A person who sees a piece and the whole file next to it, and moves the piece
  away, moves the whole file. They have to delete the piece instead.
- After a restart, or once a directory has been moved, nothing is known of
  the names: a rename moves the file that has the name, also a piece.
- Of two uploads of one session to one name at the same time, the one that
  ended last is meant.
- A program that renames all its files at the end, a minute or more after they
  arrived, moves the older ones if another connection of the same user has
  listed the directory meanwhile.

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
- **One note for each session and name**, of the last upload that went
  elsewhere, was the first version of this. A review found that an upload
  which got the name did not end the notes of other sessions: for a minute
  `rm` of a file that was sent again said "no such file", and a rename could
  give the final name to a piece, or to last week's file. Notes of all that a
  user sent, in order, say which one is the latest.
- **Follow the name after a listing, too.** A person who deletes or renames
  the old file that they see would hit the new one.
- **Let a removal mean the file that was sent, always**, like a rename. That
  was the first version of this decision, and a review found what it breaks:
  see "A removal removes the file of that name".

## Code and tests

`internal/vfs/undecided.go` (the first write), `internal/vfs/sent.go` (what a
name stands for), `openNew` in `internal/vfs/write.go` (a file that is gone),
`internal/sftpd/gate.go` (the order, and reading).
`TestFirstWriteDecides` compares an upload with these flags, under every
policy, with and without `atomic_uploads`, in every resume mode, with two sets
of permissions, for a piece and for another user's file, with the same upload
opened with TRUNC or APPEND: the same files, the same names and the same
answers. `TestMeantFile`, `TestMeantLatestOfAll`, `TestMeantAcrossConnections`
and `TestTwoProgramsOneName` cover what a rename means, `TestPiecesStayPieces`
that no piece gets the final name, `TestCleanUpAfterFailure` and
`TestCleanUpWhileOpen` what a removal means, and `TestResumeWhatIsGone` a file
that is gone. `TestTemporaryNames` and `TestReadFromUpload` go through a real
client.
