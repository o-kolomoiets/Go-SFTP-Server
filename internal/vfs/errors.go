// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
)

// Errors returned by the VFS. Callers match them with errors.Is; the wrapped
// OS error (with paths relative to a mount) is only for server-side logs.
var (
	ErrDenied         = errors.New("permission denied")
	ErrExists         = errors.New("file already exists")
	ErrConflict       = errors.New("file exists and on_conflict=reject")
	ErrResumeDisabled = errors.New("resume is disabled")
	ErrNotOwnUpload   = errors.New("only your own unfinished uploads can be resumed")
	// ErrCutBack: a crash left a gap near the end of the unfinished upload,
	// which has been cut off; the client has to ask for the size again.
	ErrCutBack = errors.New("the end of this unfinished upload was damaged and is cut off now; resume it again")
	// ErrPastEnd: the client goes on behind the end of the file, which would
	// leave a gap; it has to ask for the size again.
	ErrPastEnd     = errors.New("the file ends before the place where this upload goes on; resume it again")
	ErrImmutable   = errors.New("existing data is immutable")
	ErrBusy        = errors.New("file is being written by another upload")
	ErrTooLarge    = errors.New("file too large (max_file_size)")
	ErrNoSpace     = errors.New("not enough free space (min_free_space)")
	ErrUnsupported = errors.New("operation not supported")
	ErrNotRegular  = errors.New("not a regular file")
	ErrIsDir       = errors.New("is a directory")
	ErrNotDir      = errors.New("not a directory")
	ErrNotEmpty    = errors.New("directory not empty")
	ErrInvalidPath = errors.New("invalid path")
	// ErrAnotherFile: the client means a file that it sent and that went to
	// another name, and is gone. It is also an fs.ErrNotExist.
	ErrAnotherFile error = anotherFileError{}

	// ErrHomeNotDir: a user's home is not a real directory (for example a
	// symlink planted in its place); the home mount is unavailable.
	ErrHomeNotDir = errors.New("home is not a directory")
	// ErrHomeMissing: a user's home does not exist and create is off.
	ErrHomeMissing = errors.New("home does not exist")
	// ErrUnavailable: a configured mount could not be opened (see
	// Options.Unavailable and Table.Reload).
	ErrUnavailable = errors.New("mount unavailable")
	// ErrNameClash: a mount's visible name equals that of another mount
	// of the session, ignoring case (MountSpec.Display).
	ErrNameClash = errors.New("the name differs only in case from that of mount")

	// errWriteFailed: an upload takes no more writes after one that failed,
	// and an atomic one is not published.
	errWriteFailed = errors.New("a write of the upload failed")
)

type anotherFileError struct{}

func (anotherFileError) Error() string {
	return "what was sent to this name is gone; the file that has it now is another one"
}

func (anotherFileError) Is(target error) bool { return target == fs.ErrNotExist }

// osError classifies an error from os.Root into one of the VFS errors.
func osError(err error) error {
	if err == nil {
		return nil
	}
	var kind error
	// "Not empty" first: the syscall package also reports it as fs.ErrExist.
	switch {
	case isNotEmpty(err):
		kind = ErrNotEmpty
	case errors.Is(err, fs.ErrNotExist):
		kind = fs.ErrNotExist
	case errors.Is(err, fs.ErrExist):
		kind = ErrExists
	case errors.Is(err, fs.ErrPermission), isEscape(err), errors.Is(err, syscall.ELOOP):
		kind = ErrDenied
	case errors.Is(err, syscall.ENOTDIR):
		kind = ErrNotDir
	case errors.Is(err, syscall.EISDIR):
		kind = ErrIsDir
	default:
		return err
	}
	return fmt.Errorf("%w: %w", kind, err)
}

// isEscape reports whether os.Root refused a path that leaves the root. The
// standard library does not export this error, so match its text; a test
// pins the behaviour.
func isEscape(err error) bool {
	return strings.Contains(err.Error(), "path escapes from parent")
}
