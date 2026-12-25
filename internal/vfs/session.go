// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// errNoAtomicRename means the platform cannot rename without replacing.
var errNoAtomicRename = errors.New("atomic no-replace rename unavailable")

// Grant gives a user permissions on a mount.
type Grant struct {
	Mount string
	Perm  Perm
}

// view is one mount as a session sees it.
type view struct {
	m    *Mount
	root *os.Root // m.root, or the user's directory for a home mount
	perm Perm
}

func (v *view) opts() *MountOptions { return &v.m.opts }

// name is the mount's name as the session shows it (Mount.Display).
func (v *view) name() string { return v.m.Display() }

// fileID identifies a file across paths. The inode number alone is not
// enough: once a file is deleted, a new file may get the same number. The
// change time tells them apart; it moves with every change, so the session
// refreshes it after its own changes.
type fileID struct {
	fi    fs.FileInfo // for os.SameFile: device and inode, or NTFS file ID
	ctime int64
}

func identify(fi fs.FileInfo) fileID { return fileID{fi: fi, ctime: ctime(fi)} }

func (id fileID) matches(fi fs.FileInfo) bool {
	return os.SameFile(id.fi, fi) && id.ctime == ctime(fi)
}

// Session is one client's view of the table. It is safe for concurrent use.
type Session struct {
	t       *Table
	id      uint64 // see sessions
	user    string
	views   []*view          // sorted by visible name
	byName  map[string]*view // by visible name
	flatten bool
	owned   []*os.Root // home roots, closed with the session

	mu      sync.Mutex
	writers map[string][]*WriteHandle // open uploads by final virtual path

	sizes toldSizes // see openNew and nothingSent
}

// Session starts a session for user with the given grants; the caller must
// hold a reference to t (Acquire) until the session is closed. Mounts that
// cannot be opened for this user (a home directory that is missing or not a
// real directory) are left out; the returned errors say why, for the audit
// log. Grants for unknown mounts are reported the same way, and so is a
// mount whose visible name equals that of an earlier one ignoring case
// (ErrNameClash): clients on case-insensitive file systems could not tell
// them apart.
func (t *Table) Session(user string, grants []Grant) (*Session, []error) {
	s := &Session{
		t:       t,
		id:      sessions.Add(1),
		user:    user,
		byName:  make(map[string]*view, len(grants)),
		writers: make(map[string][]*WriteHandle),
	}
	var errs []error
	granted := map[string]bool{}
	names := map[string]string{} // visible names by their lower case
	clash := func(name string) error {
		if prev, ok := names[strings.ToLower(name)]; ok {
			return &MountError{Mount: name, Err: fmt.Errorf("%w %q", ErrNameClash, prev)}
		}
		names[strings.ToLower(name)] = name
		return nil
	}
	for _, g := range grants {
		m := t.byName[g.Mount]
		if mm, ok := t.missing[g.Mount]; ok {
			// Granted, so that the user's other mounts keep their paths.
			if !granted[g.Mount] {
				granted[g.Mount] = true
				name := visibleName(g.Mount, mm.display)
				if err := clash(name); err != nil {
					errs = append(errs, err)
					continue
				}
				errs = append(errs, &MountError{Mount: name, Err: mm.err})
			}
			continue
		}
		if m == nil {
			errs = append(errs, &MountError{Mount: g.Mount, Err: fs.ErrNotExist})
			continue
		}
		if granted[m.name] {
			continue
		}
		granted[m.name] = true
		if err := clash(m.Display()); err != nil {
			errs = append(errs, err)
			continue
		}
		perm := g.Perm
		if m.readOnly {
			perm &= PermReadOnly
		}
		root := m.root
		if m.home {
			r, err := m.openHome(user)
			if err != nil {
				errs = append(errs, &MountError{Mount: m.Display(), Err: err})
				continue
			}
			root = r
			s.owned = append(s.owned, r)
		}
		v := &view{m: m, root: root, perm: perm}
		s.views = append(s.views, v)
		s.byName[v.name()] = v
	}
	slices.SortFunc(s.views, func(a, b *view) int { return strings.Compare(a.name(), b.name()) })
	// Flatten by what was granted, not by what opened: if a granted home is
	// unavailable, /home/x must not resolve into the other mount.
	s.flatten = t.flatten && len(granted) == 1 && len(s.views) == 1
	return s, errs
}

// FullAccess grants every mount of t with all permissions (zero-config mode;
// read-only mounts still allow only list and read).
func (t *Table) FullAccess() []Grant {
	gs := make([]Grant, 0, len(t.mounts)+len(t.missing))
	for _, m := range t.mounts {
		gs = append(gs, Grant{Mount: m.name, Perm: PermAll})
	}
	for _, name := range slices.Sorted(maps.Keys(t.missing)) {
		gs = append(gs, Grant{Mount: name, Perm: PermAll})
	}
	return gs
}

// MountError explains why a mount is not available in a session.
type MountError struct {
	Mount string // the visible name (Mount.Display)
	Err   error
}

func (e *MountError) Error() string { return fmt.Sprintf("mount %q: %v", e.Mount, e.Err) }
func (e *MountError) Unwrap() error { return e.Err }

// Close releases the session's home directories. Open handles must be
// closed first.
func (s *Session) Close() error {
	// A panic can have left an upload half open (ADR 0016): it must not keep
	// its file busy for everybody.
	for _, h := range s.t.claimedBy(s) {
		_ = h.Close(true)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	errs := make([]error, 0, len(s.owned))
	for _, r := range s.owned {
		errs = append(errs, r.Close())
	}
	s.owned = nil
	return errors.Join(errs...)
}

// User returns the session's user name.
func (s *Session) User() string { return s.user }

// Mounts returns the visible names of the mounts this session can see.
func (s *Session) Mounts() []string {
	names := make([]string, len(s.views))
	for i, v := range s.views {
		names[i] = v.name()
	}
	return names
}

// RealPath canonicalizes a client path without touching the filesystem.
func (s *Session) RealPath(vp string) string { return path.Clean("/" + vp) }

// resolve maps a client path to a view and a path relative to its root.
// v == nil means the synthetic root "/" (only when not flattened); rel == "."
// means the mount root itself.
func (s *Session) resolve(vp string) (v *view, rel string, err error) {
	if len(vp) > maxPathLen || strings.IndexByte(vp, 0) >= 0 || !utf8.ValidString(vp) {
		return nil, "", ErrInvalidPath
	}
	p := path.Clean("/" + vp)
	if len(p) > maxPathLen {
		// The canonical path, which REALPATH returns, must resolve too.
		return nil, "", ErrInvalidPath
	}

	var rest string
	switch {
	case s.flatten:
		v, rest = s.views[0], p[1:]
	case p == "/":
		return nil, "", nil
	default:
		var name string
		name, rest, _ = strings.Cut(p[1:], "/")
		if v = s.byName[name]; v == nil {
			return nil, "", fs.ErrNotExist
		}
	}
	if rest == "" {
		return v, ".", nil
	}
	if strings.Count(rest, "/") >= maxDepth || !fs.ValidPath(rest) {
		return nil, "", ErrInvalidPath
	}
	if runtime.GOOS == "windows" {
		for c := range strings.SplitSeq(rest, "/") {
			if strings.HasSuffix(c, ".") || strings.HasSuffix(c, " ") {
				return nil, "", ErrInvalidPath
			}
		}
	}
	local, err := filepath.Localize(rest)
	if err != nil {
		return nil, "", ErrInvalidPath
	}
	if reservedPath(local) {
		return nil, "", ErrDenied // temporary upload files
	}
	if v.opts().Symlinks == SymlinksDeny {
		if err := noSymlinks(v.root, local); err != nil {
			return nil, "", err
		}
	}
	return v, local, nil
}

// noSymlinks refuses a path if any existing component is a symlink
// (symlinks = "deny"). Clients cannot create links, so only links made on
// the host are affected.
func noSymlinks(root *os.Root, rel string) error {
	p := ""
	for c := range strings.SplitSeq(rel, string(filepath.Separator)) {
		p = filepath.Join(p, c)
		fi, err := root.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil // the rest does not exist yet
		case err != nil:
			return osError(err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return ErrDenied
		}
	}
	return nil
}

// topLevel reports whether vp names an entry directly in the synthetic root.
func (s *Session) topLevel(vp string) bool {
	return !s.flatten && path.Dir(path.Clean("/"+vp)) == "/"
}

// virtual returns the canonical client path of rel inside v.
func (s *Session) virtual(v *view, rel string) string {
	rel = filepath.ToSlash(rel)
	if s.flatten {
		return path.Clean("/" + rel)
	}
	return path.Clean("/" + v.name() + "/" + rel)
}

// Stat follows symlinks that stay inside the mount. It honours stat
// redirects.
func (s *Session) Stat(vp string) (fs.FileInfo, error) { return s.stat(vp, false) }

// Lstat does not follow a final symlink. It honours stat redirects.
func (s *Session) Lstat(vp string) (fs.FileInfo, error) { return s.stat(vp, true) }

func (s *Session) stat(vp string, lstat bool) (fs.FileInfo, error) {
	v, rel, err := s.resolve(vp)
	switch {
	case err != nil:
		return nil, err
	case v == nil:
		return s.t.rootInfo(), nil
	case rel == ".":
		return s.mountInfo(v)
	case !v.perm.Has(PermList):
		return nil, ErrDenied
	}
	asked := rel
	rel, h := s.told(v, asked)
	if h != nil && h.target != "" {
		// This session's upload through a temporary file (FSTAT on its
		// handle arrives as a STAT of the name): report the upload.
		if fi, err := v.root.Lstat(h.rel); err == nil {
			s.sizes.tell(v, fi.Size(), asked)
			return namedInfo{fi, filepath.Base(rel)}, nil
		}
	}
	var fi fs.FileInfo
	if lstat {
		fi, err = v.root.Lstat(rel)
	} else {
		fi, err = v.root.Stat(rel)
	}
	switch {
	case err == nil && fi.Mode().IsRegular():
		s.sizes.tell(v, fi.Size(), asked, rel)
		s.answered(v, asked, rel, fi)
	case errors.Is(err, fs.ErrNotExist):
		s.sizes.forget(v, asked, rel)
		s.answered(v, asked, "", nil)
	}
	return fi, osError(err)
}

// ReadDir lists a directory. The caller must Close the Lister.
func (s *Session) ReadDir(vp string) (Lister, error) {
	v, rel, err := s.resolve(vp)
	if err != nil {
		return nil, err
	}
	if v == nil {
		infos := make([]fs.FileInfo, 0, len(s.views))
		for _, v := range s.views {
			fi, err := s.mountInfo(v)
			if err != nil {
				continue
			}
			infos = append(infos, fi)
		}
		return sliceLister(infos), nil
	}
	if !v.perm.Has(PermList) {
		return nil, ErrDenied
	}
	f, err := openDir(v.root, rel)
	if err != nil {
		return nil, osError(err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, osError(err)
	}
	if !fi.IsDir() {
		_ = f.Close()
		return nil, ErrNotDir
	}
	l := &dirLister{f: f, hideLinks: v.opts().Symlinks == SymlinksDeny} // also hides temporary upload files
	if rel == "." && v.opts().OnConflict == ConflictVersion {
		// Sync tools would try to delete what they do not have locally.
		l.hide = v.opts().Versions.Dir
	}
	s.listed(v, rel)
	s.sizes.forgetIn(v, rel)
	return l, nil
}

// OpenRead opens a regular file for reading.
func (s *Session) OpenRead(vp string) (*os.File, error) {
	v, rel, err := s.resolve(vp)
	switch {
	case err != nil:
		return nil, err
	case v == nil, rel == ".":
		return nil, ErrIsDir
	case !v.perm.Has(PermRead):
		return nil, ErrDenied
	}
	// Check the type first, so that a FIFO or device is not even opened;
	// O_NONBLOCK and the check after opening cover a swap in between.
	if fi, err := v.root.Stat(rel); err != nil {
		return nil, osError(err)
	} else if !fi.Mode().IsRegular() {
		if fi.IsDir() {
			return nil, ErrIsDir
		}
		return nil, ErrNotRegular
	}
	f, err := v.root.OpenFile(rel, os.O_RDONLY|oNonblock, 0)
	if err != nil {
		return nil, osError(err)
	}
	if err := requireRegular(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	s.hasRead(v, rel)
	return f, nil
}

func requireRegular(f *os.File) error {
	fi, err := f.Stat()
	switch {
	case err != nil:
		return osError(err)
	case fi.IsDir():
		return ErrIsDir
	case !fi.Mode().IsRegular():
		return ErrNotRegular
	}
	return nil
}

// writable resolves vp for a modification of an entry inside a mount.
func (s *Session) writable(vp string) (*view, string, error) {
	v, rel, err := s.resolve(vp)
	switch {
	case errors.Is(err, fs.ErrNotExist) && s.topLevel(vp):
		return nil, "", ErrDenied // creating entries in the virtual root
	case err != nil:
		return nil, "", err
	case v == nil, rel == ".", v.m.readOnly, inVersions(v.opts(), rel):
		return nil, "", ErrDenied
	}
	return v, rel, nil
}

// Mkdir creates a directory.
func (s *Session) Mkdir(vp string) error {
	v, rel, err := s.writable(vp)
	if err != nil {
		return err
	}
	if !v.perm.Has(PermMkdir) {
		return ErrDenied
	}
	if err := v.root.Mkdir(rel, v.opts().dirPerm()); err != nil {
		return osError(err)
	}
	s.wentThere(v, rel, sending{final: rel})
	return nil
}

// Remove deletes a file (not a directory), see RemoveAt.
func (s *Session) Remove(vp string) error {
	_, err := s.RemoveAt(vp)
	return err
}

// RemoveAt is Remove that also returns the client path of the file, if that is
// not vp: what is left of an upload to vp that failed, see removes.
func (s *Session) RemoveAt(vp string) (actual string, err error) {
	v, asked, err := s.writable(vp)
	if err != nil {
		return "", err
	}
	s.givesUp(v, asked)
	if !v.perm.Has(PermDelete) {
		return "", ErrDenied
	}
	rel, err := s.removes(v, asked)
	if err != nil {
		return "", err
	}
	fi, err := v.root.Lstat(rel)
	if err != nil {
		return "", osError(err)
	}
	if fi.IsDir() {
		return "", ErrIsDir
	}
	if err := removeEntry(v.root, rel, false); err != nil {
		return "", osError(err)
	}
	s.forget(v, rel)
	s.sizes.forget(v, rel)
	s.hasRemoved(v, asked, rel)
	if rel != asked {
		actual = s.virtual(v, rel)
	}
	return actual, nil
}

// Rmdir deletes an empty directory.
func (s *Session) Rmdir(vp string) error {
	v, rel, err := s.writable(vp)
	if err != nil {
		return err
	}
	if !v.perm.Has(PermRmdir) {
		return ErrDenied
	}
	fi, err := v.root.Lstat(rel)
	if err != nil {
		return osError(err)
	}
	if !fi.IsDir() {
		return ErrNotDir
	}
	err = removeEntry(v.root, rel, true)
	if err != nil && isNotEmpty(err) && s.t.removeOrphanTemp(v.root, rel) {
		err = removeEntry(v.root, rel, true)
	}
	return osError(err)
}

// Attrs are the attributes a client may set.
type Attrs struct {
	Size         int64
	HasSize      bool
	Atime, Mtime time.Time
	HasTimes     bool
}

// Setstat applies attributes (ROADMAP §6.3). Permissions and ownership are
// not settable and are ignored. It honours stat redirects.
//
// A size change is allowed only on a file this session has open for writing
// (OpenSSH scp truncates that way; the right to change it was checked when
// the file was opened), never on arbitrary files. Times follow the mount's
// setstat_mode and need the setstat permission, except on files this
// session created: uploaders set the mtime of what they just wrote.
func (s *Session) Setstat(vp string, a Attrs) error {
	_, err := s.SetstatAt(vp, a)
	return err
}

// Changed describes a completed SETSTAT.
type Changed struct {
	// Actual is the client path of the file, if it is not the one asked for:
	// an upload to that went to another name.
	Actual string
	// Where is the file whose times were set, for hooks: only when that is the
	// one the client named itself, not through a stat redirect or on an
	// upload's temporary file (ADR 0010).
	Where Where
}

// SetstatAt is Setstat that also returns what it changed.
func (s *Session) SetstatAt(vp string, a Attrs) (c Changed, err error) {
	v, named, err := s.writable(vp)
	if err != nil {
		return c, err
	}
	rel, h := s.told(v, named)
	if a.HasSize {
		if h == nil || a.Size < 0 {
			return c, ErrDenied
		}
		if err := h.truncate(a.Size); err != nil {
			return c, err
		}
	}
	if h != nil {
		if h, err = h.settled(); h == nil {
			// Refused, or not begun: what the client sends sets new times.
			return c, err
		}
		rel = h.rel // an upload through a temporary file: set its attributes
		if h.virtual != s.virtual(v, named) {
			c.Actual = h.virtual
		}
	} else if rel != named {
		c.Actual = s.virtual(v, rel)
	}
	if !a.HasTimes {
		return c, nil
	}
	switch v.opts().SetstatMode {
	case SetstatIgnore:
		return c, nil
	case SetstatDeny:
		return Changed{}, ErrDenied
	case SetstatTimes:
	}
	// An uploader may set the times of its own uploads, while it may
	// still upload: a reload may have taken the write permission away.
	own := v.perm.Has(PermWrite) && s.isCreated(v, rel)
	if !v.perm.Has(PermSetstat) && !own {
		return Changed{}, ErrDenied
	}
	before, err := v.root.Lstat(rel)
	if err != nil {
		return Changed{}, osError(err)
	}
	if err := v.root.Chtimes(rel, a.Atime, a.Mtime); err != nil {
		return Changed{}, osError(err)
	}
	if own {
		s.refreshCreated(v, rel)
	}
	if rel != named {
		s.answered(v, named, rel, nil)
	}
	fi, err := v.root.Lstat(rel)
	if err == nil {
		s.changed(v, before, fi, false)
	}
	if h == nil && rel == named {
		c.Where = Where{Mount: v.name(), HostPath: v.hostPath(rel), Info: fi}
	}
	return c, nil
}

// Rename moves src to dst and returns the final client path; see Move.
func (s *Session) Rename(src, dst string, posix bool) (string, error) {
	m, err := s.Move(src, dst, posix)
	return m.Final, err
}

// Moved describes a completed rename.
type Moved struct {
	Final    string // client path the source now has
	Actual   string // client path of the source, if it is not the one asked for: an upload to that went to another name, see moves
	Conflict string // ConflictNone, ConflictRenamed, ConflictOverwritten or ConflictVersioned
	Version  string // client path the replaced target was moved to (versioned)
	// Uploaded marks the rename that completes an upload: the first
	// rename of a file whose upload by this user was closed with result
	// ok (ADR 0010).
	Uploaded bool
	// Where is the file under its final name, with its identity.
	Where Where
}

// Move renames src to dst. With posix set (posix-rename@openssh.com) an
// existing target is handled by the mount's conflict policy; otherwise (SFTP
// v3 RENAME) an existing target is an error.
//
// Renaming needs the rename permission, or only write for a regular file
// this session created (temporary upload names such as WinSCP's .filepart).
// Replacing an existing target needs overwrite, except under
// on_conflict = "version", which keeps the target as a version.
func (s *Session) Move(src, dst string, posix bool) (Moved, error) {
	sv, srel, err := s.writable(src)
	if err != nil {
		return Moved{}, err
	}
	dv, drel, err := s.writable(dst)
	if err != nil {
		return Moved{}, err
	}
	if sv != dv {
		return Moved{}, ErrUnsupported // across mounts
	}
	asked := srel
	if srel, err = s.moves(sv, asked); err != nil {
		return Moved{}, err
	}
	fi, err := sv.root.Lstat(srel)
	if err != nil {
		return Moved{}, osError(err)
	}
	own := fi.Mode().IsRegular() && s.isCreated(sv, srel)
	if !sv.perm.Has(PermRename) && (!own || !sv.perm.Has(PermWrite)) {
		return Moved{}, ErrDenied
	}
	uploaded := own && s.arrived(sv, srel, fi)
	if !uploaded {
		if err := s.renamesPiece(sv, asked, srel, fi); err != nil {
			return Moved{}, err
		}
	}
	done := func(rel, conflict string) (Moved, error) {
		if !uploaded {
			s.endMark(sv, rel, fi)
		}
		s.moveCreated(sv, srel, rel, own, false)
		s.sizes.forget(sv, srel, drel, rel)
		s.movedAway(sv, asked, srel)
		if fi.IsDir() {
			s.movedDir(sv, srel)
			s.movedDir(sv, rel)
		}
		if rel == drel {
			s.wentThere(sv, drel, sending{final: drel, file: fi})
		} else {
			// rclone checks the size of the target after a move and deletes
			// "a failed copy" at the requested name: that would be the original.
			s.wentElsewhere(sv, drel, rel, sending{final: rel, file: fi})
		}
		where := Where{Mount: sv.name(), HostPath: sv.hostPath(rel), Info: fi} // a rename keeps the inode
		m := Moved{Final: s.virtual(sv, rel), Conflict: conflict, Uploaded: uploaded, Where: where}
		if srel != asked {
			m.Actual = s.virtual(sv, srel)
		}
		return m, nil
	}

	err = noClobberRename(sv.root, srel, drel)
	switch {
	case err == nil:
		return done(drel, ConflictNone)
	case !errors.Is(err, fs.ErrExist):
		return Moved{}, osError(err)
	case !posix:
		return Moved{}, ErrExists
	}

	switch sv.opts().OnConflict {
	case ConflictOverwrite:
		if !sv.perm.Has(PermOverwrite) {
			return Moved{}, ErrDenied
		}
		if err := sv.root.Rename(srel, drel); err != nil {
			return Moved{}, osError(err)
		}
		return done(drel, ConflictOverwritten)
	case ConflictReject:
		return Moved{}, ErrConflict
	case ConflictVersion:
		if !fi.Mode().IsRegular() {
			return Moved{}, ErrNotRegular // only files replace files
		}
		version, err := s.replaceVersioned(sv, srel, drel)
		if err != nil {
			return Moved{}, err
		}
		m, _ := done(drel, ConflictVersioned)
		m.Version = s.virtual(sv, version)
		return m, nil
	case ConflictRename: // move the source next to the target under a free name
		final, err := sv.opts().freeName(drel, func(cand string) error { return noClobberRename(sv.root, srel, cand) })
		if err != nil {
			return Moved{}, err
		}
		s.passOver(sv, drel)
		return done(final, ConflictRenamed)
	}
	return Moved{}, fmt.Errorf("unknown conflict policy %q", sv.opts().OnConflict)
}

// noClobberRename renames src to dst and fails with fs.ErrExist if dst exists.
func noClobberRename(root *os.Root, src, dst string) error {
	err := renameNoReplace(root, src, dst)
	if !errors.Is(err, errNoAtomicRename) {
		return err
	}
	return fallbackRename(root, src, dst)
}

// fallbackRename is noClobberRename where the platform has no atomic
// no-replace rename.
func fallbackRename(root *os.Root, src, dst string) error {
	fi, err := root.Lstat(src)
	if err != nil {
		return err
	}
	if fi.Mode().IsRegular() {
		// A hard link fails if dst exists, without a check-then-act race.
		err := root.Link(src, dst)
		if err == nil {
			return root.Remove(src)
		}
		if errors.Is(err, fs.ErrExist) {
			return fs.ErrExist
		}
		// Hard links unsupported here: fall back below.
	}
	// Last resort with a small race window between the check and the rename.
	if _, err := root.Lstat(dst); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return root.Rename(src, dst)
}

// Symlink and Link are refused: client-created links could break confinement.
func (s *Session) Symlink(string, string) error { return ErrUnsupported }

// Link is refused, see Symlink.
func (s *Session) Link(string, string) error { return ErrUnsupported }

func (s *Session) register(h *WriteHandle) {
	s.addWriter(h)
	if h.reserved && h.id != nil {
		s.own(h.v, h.rel, h.id, false)
	}
}

func (s *Session) unregister(h *WriteHandle, removed bool) {
	s.removeWriter(h)
	if removed {
		s.forget(h.v, h.rel)
	}
}

func (s *Session) addWriter(h *WriteHandle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writers[h.key] = append(s.writers[h.key], h)
}

func (s *Session) removeWriter(h *WriteHandle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hs := slices.DeleteFunc(s.writers[h.key], func(x *WriteHandle) bool { return x == h })
	if len(hs) == 0 {
		delete(s.writers, h.key)
	} else {
		s.writers[h.key] = hs
	}
}

func (s *Session) openWriter(vp string) *WriteHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hs := s.writers[vp]; len(hs) > 0 {
		return hs[len(hs)-1]
	}
	return nil
}
