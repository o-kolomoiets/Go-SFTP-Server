// SPDX-License-Identifier: Apache-2.0

// Package vfs exposes a set of host directories ("mounts") as one virtual
// POSIX tree per user. Every file operation goes through an *os.Root per
// mount, so a client path can never resolve outside its mount, whether via
// "..", absolute paths or symlinks.
package vfs

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// ConflictPolicy decides what an upload does when the target file exists.
type ConflictPolicy string

// Conflict policies.
const (
	ConflictRename    ConflictPolicy = "rename"
	ConflictReject    ConflictPolicy = "reject"
	ConflictOverwrite ConflictPolicy = "overwrite"
	// ConflictVersion moves the existing file into the versions directory
	// when an upload or rename replaces it.
	ConflictVersion ConflictPolicy = "version"
)

// ParseConflictPolicy validates a policy name.
func ParseConflictPolicy(s string) (ConflictPolicy, error) {
	switch p := ConflictPolicy(s); p {
	case ConflictRename, ConflictReject, ConflictOverwrite, ConflictVersion:
		return p, nil
	default:
		return "", fmt.Errorf("unknown conflict policy %q (want rename, reject, overwrite or version)", s)
	}
}

// SetstatMode decides what SETSTAT does with file times.
type SetstatMode string

// Setstat modes. Permissions and ownership are never settable; a size change
// on a file this session is uploading is allowed in every mode.
const (
	SetstatTimes  SetstatMode = "times"  // apply atime and mtime
	SetstatIgnore SetstatMode = "ignore" // accept and ignore
	SetstatDeny   SetstatMode = "deny"   // refuse with permission denied
)

// ParseSetstatMode validates a setstat mode.
func ParseSetstatMode(s string) (SetstatMode, error) {
	switch m := SetstatMode(s); m {
	case SetstatTimes, SetstatIgnore, SetstatDeny:
		return m, nil
	default:
		return "", fmt.Errorf("unknown setstat_mode %q (want times, ignore or deny)", s)
	}
}

// ResumeMode decides which existing files an upload may continue. In every
// mode it may only append: never change the bytes that were there when it
// opened the file.
type ResumeMode string

// Resume modes.
const (
	// ResumeOwn lets users continue their own unfinished uploads (see
	// unfinished.go), and those with the overwrite permission any file
	// under on_conflict = "overwrite", which they could replace as well.
	ResumeOwn ResumeMode = "own"
	// ResumeAppendOnly lets users append to every file they may write.
	ResumeAppendOnly ResumeMode = "append-only"
	ResumeOff        ResumeMode = "off"
)

// ParseResumeMode validates a resume mode.
func ParseResumeMode(s string) (ResumeMode, error) {
	switch m := ResumeMode(s); m {
	case ResumeOwn, ResumeAppendOnly, ResumeOff:
		return m, nil
	default:
		return "", fmt.Errorf("unknown resume mode %q (want own, append-only or off)", s)
	}
}

// SymlinkPolicy decides how existing symlinks inside a mount are treated.
// Clients can never create links.
type SymlinkPolicy string

// Symlink policies.
const (
	SymlinksInsideOnly SymlinkPolicy = "inside-only" // follow links that stay inside the mount
	SymlinksDeny       SymlinkPolicy = "deny"        // refuse any path through a symlink
)

// ParseSymlinkPolicy validates a symlink policy.
func ParseSymlinkPolicy(s string) (SymlinkPolicy, error) {
	switch p := SymlinkPolicy(s); p {
	case SymlinksInsideOnly, SymlinksDeny:
		return p, nil
	default:
		return "", fmt.Errorf("unknown symlinks policy %q (want inside-only or deny)", s)
	}
}

const (
	maxPathLen = 4096
	maxDepth   = 64
	maxNameLen = 255
	// maxTemplateLen bounds rename_template, so that a candidate name
	// always fits maxNameLen.
	maxTemplateLen = 64

	// DefaultRenameTemplate names copies made by the rename policy.
	DefaultRenameTemplate = "{stem} ({n}){ext}"
	// DefaultMaxRenameAttempts bounds the numbered names tried before a
	// timestamped one.
	DefaultMaxRenameAttempts = 100
	// MaxRenameAttempts is the largest accepted max_rename_attempts.
	MaxRenameAttempts = 10000
	// DefaultUmask masks the mode of created files (0666) and directories (0777).
	DefaultUmask fs.FileMode = 0o027

	// UserPlaceholder as the last component of a mount path makes a personal
	// home directory per user.
	UserPlaceholder = "{user}"
	homeDirPerm     = 0o750
)

// DefaultCompoundExtensions are kept whole when naming copies.
var DefaultCompoundExtensions = []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"}

// Version retention defaults.
const (
	DefaultVersionsDir    = ".versions"
	DefaultVersionsKeep   = 10
	DefaultVersionsMaxAge = 30 * 24 * time.Hour
	// MaxVersionsKeep is the largest accepted versions.keep.
	MaxVersionsKeep = 10000
	// DefaultMinFreeSpace is the free space below which uploads are refused.
	DefaultMinFreeSpace = 1 << 30
)

// VersionsOptions configure on_conflict = "version".
type VersionsOptions struct {
	// Dir is the directory, at the top of the mount, that holds old
	// versions: <Dir>/<path of the file>/<stem>.<UTC time><ext>. Clients
	// can read it but not change it.
	Dir string
	// Keep is how many old versions of a file are kept; 0 keeps all.
	Keep int
	// MaxAge removes versions older than this; 0 keeps them forever.
	MaxAge time.Duration
}

// MountOptions configure how a mount handles uploads and attributes.
type MountOptions struct {
	OnConflict        ConflictPolicy
	RenameTemplate    string
	MaxRenameAttempts int
	CompoundExts      []string
	SetstatMode       SetstatMode
	Umask             fs.FileMode
	Resume            ResumeMode
	// StatRedirect makes STAT, LSTAT and SETSTAT of a path the user just
	// uploaded or moved under another name (rename policy) answer for that
	// name, in all of the user's sessions.
	StatRedirect bool
	Symlinks     SymlinkPolicy

	// MaxFileSize refuses writes past this size; 0 means no limit.
	MaxFileSize int64
	// MinFreeSpace refuses opening a file for writing, and further writes
	// of an upload, while the filesystem it is written to has less free
	// space (see space.go); 0 turns the check off.
	MinFreeSpace int64
	// AtomicUploads writes uploads to a hidden temporary file and gives it
	// its name only when the upload is closed; resume is not possible.
	AtomicUploads bool
	// Fsync flushes an upload to disk before it gets its name (with
	// AtomicUploads or on_conflict = "version").
	Fsync    bool
	Versions VersionsOptions
}

// DefaultMountOptions returns the documented defaults.
func DefaultMountOptions() MountOptions {
	return MountOptions{
		OnConflict:        ConflictRename,
		RenameTemplate:    DefaultRenameTemplate,
		MaxRenameAttempts: DefaultMaxRenameAttempts,
		CompoundExts:      slices.Clone(DefaultCompoundExtensions),
		SetstatMode:       SetstatTimes,
		Umask:             DefaultUmask,
		Resume:            ResumeOwn,
		StatRedirect:      true,
		Symlinks:          SymlinksInsideOnly,
		MinFreeSpace:      DefaultMinFreeSpace,
		Versions:          VersionsOptions{Dir: DefaultVersionsDir, Keep: DefaultVersionsKeep, MaxAge: DefaultVersionsMaxAge},
	}
}

// Validate checks the options.
func (o MountOptions) Validate() error {
	var errs []error
	if _, err := ParseConflictPolicy(string(o.OnConflict)); err != nil {
		errs = append(errs, err)
	}
	if err := ValidateRenameTemplate(o.RenameTemplate); err != nil {
		errs = append(errs, err)
	}
	if o.MaxRenameAttempts < 1 || o.MaxRenameAttempts > MaxRenameAttempts {
		errs = append(errs, fmt.Errorf("max_rename_attempts must be between 1 and %d", MaxRenameAttempts))
	}
	for _, e := range o.CompoundExts {
		if len(e) < 2 || e[0] != '.' || strings.ContainsAny(e, `/\`+"\x00") {
			errs = append(errs, fmt.Errorf("compound extension %q must start with '.' and contain no slashes", e))
		}
	}
	if _, err := ParseSetstatMode(string(o.SetstatMode)); err != nil {
		errs = append(errs, err)
	}
	if _, err := ParseResumeMode(string(o.Resume)); err != nil {
		errs = append(errs, err)
	}
	if _, err := ParseSymlinkPolicy(string(o.Symlinks)); err != nil {
		errs = append(errs, err)
	}
	if o.Umask&^fs.ModePerm != 0 {
		errs = append(errs, fmt.Errorf("umask %#o has bits outside 0777", uint32(o.Umask)))
	}
	if o.MaxFileSize < 0 || o.MinFreeSpace < 0 {
		errs = append(errs, errors.New("max_file_size and min_free_space must not be negative"))
	}
	if d := o.Versions.Dir; d == "" || d == "." || d == ".." || strings.ContainsAny(d, `/\`+"\x00") || strings.HasPrefix(d, tempPrefix) {
		errs = append(errs, fmt.Errorf("versions.dir %q must be one directory name", d))
	}
	if o.Versions.Keep < 0 || o.Versions.Keep > MaxVersionsKeep {
		errs = append(errs, fmt.Errorf("versions.keep must be between 0 (all) and %d", MaxVersionsKeep))
	}
	if o.Versions.MaxAge < 0 {
		errs = append(errs, errors.New("versions.max_age must not be negative"))
	}
	return errors.Join(errs...)
}

// ValidateRenameTemplate checks a rename_template: it must contain {n}, may
// contain {stem} and {ext}, and no other braces or path separators.
func ValidateRenameTemplate(t string) error {
	if strings.Count(t, "{n}") != 1 {
		return fmt.Errorf("rename_template %q must contain {n} once", t)
	}
	if len(t) > maxTemplateLen || !utf8.ValidString(t) {
		return fmt.Errorf("rename_template must be valid UTF-8 of at most %d bytes", maxTemplateLen)
	}
	if strings.ContainsAny(t, `/\`+"\x00") {
		return fmt.Errorf("rename_template %q must not contain slashes", t)
	}
	rest := strings.NewReplacer("{stem}", "", "{n}", "", "{ext}", "").Replace(t)
	if strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("rename_template %q: only {stem}, {n} and {ext} are supported", t)
	}
	return nil
}

func (o MountOptions) filePerm() fs.FileMode { return 0o666 &^ o.Umask }
func (o MountOptions) dirPerm() fs.FileMode  { return 0o777 &^ o.Umask }

var mountNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,63}$`)

// windowsDeviceNames are refused as mount names on every platform.
var windowsDeviceNames = []string{
	"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
	"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
	"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
}

// ValidMountName reports whether name can be used as a mount name.
func ValidMountName(name string) bool {
	if !mountNameRE.MatchString(name) {
		return false
	}
	base, _, _ := strings.Cut(name, ".")
	for _, d := range windowsDeviceNames {
		if strings.EqualFold(strings.TrimRight(base, " "), d) {
			return false
		}
	}
	return true
}

// MountSpec describes one directory to expose.
type MountSpec struct {
	Name string // the top-level directory clients see, unless Display is set
	// Display, if set, is the name clients see instead of Name, which then
	// stays internal: in atmoz mode (ADR 0012) the mounts of
	// /home/alice/upload and /home/bob/upload are both shown as "upload",
	// and their names (atmoz1, atmoz2, ...) tell them apart. A session
	// looks mounts up and lists them by it, and its file infos, audit
	// events and hook events report it.
	Display string
	// Path is the absolute host path. If its last component is {user}, every
	// user gets their own subdirectory of the parent (a "home" mount).
	Path     string
	ReadOnly bool
	Create   bool // create Path (or the parent of a home mount) if missing
	Options  MountOptions
}

// Options configure a Table.
type Options struct {
	// Flatten exposes a user's only mount as "/" instead of "/<name>".
	Flatten bool
	// Unavailable names configured mounts that cannot be served now. A
	// spec of such a name is not opened and only gives the mount's visible
	// name (Display); otherwise its spec is left out. A session granted one
	// finds it unavailable, as a missing home, and the other mounts keep
	// their paths.
	Unavailable []string
	// Silent are the paths of mounts whose disk does not answer: a call
	// that looks at it would hang. Reload keeps the directory that the
	// table has open at such a path, and leaves the mount out as
	// unavailable when it has none. Open does not know them.
	Silent []string
	// AllowEmpty allows a table without mounts: in atmoz mode a user
	// without directories logs in to an empty read-only root (ADR 0012).
	AllowEmpty bool
}

// Mount is an opened MountSpec.
type Mount struct {
	name     string
	display  string // MountSpec.Display
	hostPath string
	readOnly bool
	create   bool
	home     bool
	opts     MountOptions
	dir      *dir
	root     *os.Root // dir.root; for a home mount: the parent directory
}

// dir is an opened mount directory. Generations of a table whose mount has
// the same host directory share it; the last one closes it. A home mount's
// directory (the parent of {user}) is not shared with a plain mount of the
// same directory: registry entries are relative to a session's root, which
// differs between the two.
type dir struct {
	path string
	home bool
	root *os.Root
	info fs.FileInfo // its identity, from when it was opened
	// held is the directory as Landlock gets it (ADR 0011): on Linux an
	// O_PATH descriptor opened through root, nil elsewhere. dev and ino
	// are its identity.
	held     *os.File
	dev, ino uint64
	refs     int // guarded by registry.dmu
}

// current reports whether d.path still names the directory d opened, and
// not, for example, a disk mounted over it since. It does not look at the
// directory through d.root: that may be on a disk that was detached because
// it no longer answers.
func (d *dir) current() bool {
	fi, err := os.Stat(d.path)
	return err == nil && os.SameFile(fi, d.info)
}

// Name returns the mount name.
func (m *Mount) Name() string { return m.name }

// Display returns the name clients see: MountSpec.Display, else the name.
func (m *Mount) Display() string { return visibleName(m.name, m.display) }

// visibleName returns display, or name when display is empty.
func visibleName(name, display string) string {
	if display != "" {
		return display
	}
	return name
}

// HostPath returns the host directory (for server-side messages only).
func (m *Mount) HostPath() string { return m.hostPath }

// ReadOnly reports whether the mount rejects modifications.
func (m *Mount) ReadOnly() bool { return m.readOnly }

// Home reports whether the mount is a per-user home ({user}).
func (m *Mount) Home() bool { return m.home }

// Options returns the mount options.
func (m *Mount) Options() MountOptions { return m.opts }

// Table is the set of mounts served to clients. A configuration reload
// makes a new generation of it (Reload); the generations share the
// registries of uploads and of users' files, and the directories of
// unchanged mounts.
type Table struct {
	mounts  []*Mount // sorted by name
	byName  map[string]*Mount
	flatten bool
	started time.Time
	refs    atomic.Int64            // see Acquire
	missing map[string]missingMount // configured mounts that are unavailable, by name
	// reopened names the mounts whose directory changed at Reload.
	reopened []string
	*registry
}

// missingMount is a configured mount that is unavailable.
type missingMount struct {
	err     error
	display string // MountSpec.Display, if its spec was given
}

// registry is the state every generation of a table shares. Its entries
// name directories by their *dir, so a mount that now points elsewhere does
// not see the entries made for its old directory.
type registry struct {
	// Open uploads of all sessions, to refuse a second writer on a file
	// (ROADMAP §6.2: existing data must not change behind an upload).
	wmu     sync.Mutex
	writing []*WriteHandle
	storing map[string]int // uploads being closed, by host path of their mount (see Storing)

	umu   sync.Mutex
	users map[string]*userState // see users.go
	order uint64                // see tick
	now   func() time.Time

	dmu  sync.Mutex      // guards dir.refs and dirs
	dirs map[string]*dir // open directories by path, for sharing

	smu    sync.Mutex
	spaces map[spaceKey]*space // see space.go
}

// Open validates specs and opens an os.Root for every mount. The caller
// holds the one reference to the table; Close drops it.
func Open(specs []MountSpec, opts Options) (*Table, error) {
	reg := &registry{users: map[string]*userState{}, now: time.Now, dirs: map[string]*dir{}}
	t, _, err := open(specs, opts, reg, nil)
	return t, err
}

// Reload returns the next generation of t for a new configuration. A mount
// whose host directory is open in any generation still in use, at the same
// path, shares it; the others are opened anew (see Reopened). A mount that
// cannot be opened is unavailable in the new table, as with
// Options.Unavailable; the returned warnings say why. t is not changed:
// sessions started on it keep their mounts until they end. The caller must
// hold a reference to t.
func (t *Table) Reload(specs []MountSpec, opts Options) (*Table, []error, error) {
	return open(specs, opts, t.registry, t)
}

// open opens a table; prev is the one before it at a reload, else nil.
func open(specs []MountSpec, opts Options, reg *registry, prev *Table) (_ *Table, warns []error, err error) {
	if len(specs)+len(opts.Unavailable) == 0 && !opts.AllowEmpty {
		return nil, nil, errors.New("no directories to serve")
	}
	if err := ValidateSpecs(specs); err != nil {
		return nil, nil, err
	}

	t := &Table{
		byName:   make(map[string]*Mount, len(specs)),
		flatten:  opts.Flatten,
		started:  time.Now(),
		missing:  map[string]missingMount{},
		registry: reg,
	}
	for _, name := range opts.Unavailable {
		t.missing[name] = missingMount{err: ErrUnavailable}
	}
	t.refs.Store(1)
	done := false
	defer func() {
		if !done { // also after a panic
			_ = t.Close()
		}
	}()
	for _, s := range specs {
		if slices.Contains(opts.Unavailable, s.Name) {
			t.missing[s.Name] = missingMount{err: ErrUnavailable, display: s.Display}
			continue
		}
		var kept *Table
		if slices.Contains(opts.Silent, s.Path) {
			kept = prev
		}
		m, err := t.openMount(s, kept)
		switch {
		case err != nil && prev == nil:
			return nil, nil, fmt.Errorf("mount %q: %w", s.Name, err)
		case err != nil:
			t.missing[s.Name] = missingMount{err: fmt.Errorf("%w: %w", ErrUnavailable, err), display: s.Display}
			warns = append(warns, fmt.Errorf("mount %q is unavailable: %w", s.Name, err))
			continue
		}
		t.mounts = append(t.mounts, m)
		t.byName[s.Name] = m
	}
	slices.SortFunc(t.mounts, func(a, b *Mount) int { return strings.Compare(a.name, b.name) })
	if prev != nil {
		t.reopened = reopened(prev, t)
	}
	done = true
	return t, warns, nil
}

// reopened names the mounts of next whose path is that of a mount of prev
// with the same name, but another directory.
func reopened(prev, next *Table) (names []string) {
	for _, m := range next.mounts {
		old := prev.byName[m.name]
		if old != nil && old.dir != m.dir && old.dir.path == m.dir.path && old.home == m.home && !os.SameFile(old.dir.info, m.dir.info) {
			names = append(names, m.name)
		}
	}
	return names
}

// NoAnswer says that the disk of the directory dir does not answer. macOS
// holds up a program in the same way that opens a folder which it protects,
// such as Documents, until somebody has said whether it may.
func NoAnswer(dir string) string {
	text := dir + " does not answer: its disk hangs, or the server that has it is gone"
	if runtime.GOOS == "darwin" {
		text += ", or macOS asks on the screen whether gosftpd may open it"
	}
	return text
}

// openMount opens the directory of s. When its disk does not answer, kept is
// the table that has it open: m gets that directory, which is not looked at.
func (t *Table) openMount(s MountSpec, kept *Table) (*Mount, error) {
	m := &Mount{
		name:     s.Name,
		display:  s.Display,
		hostPath: s.Path,
		readOnly: s.ReadOnly,
		create:   s.Create,
		home:     isHomePath(s.Path),
		opts:     s.Options,
	}
	path := filepath.Clean(s.Path)
	if m.home {
		path = filepath.Dir(path)
	}
	if kept != nil {
		i := slices.IndexFunc(kept.mounts, func(o *Mount) bool { return o.dir.path == path && o.home == m.home })
		if i < 0 {
			return nil, errors.New(NoAnswer(path))
		}
		m.dir, m.root = kept.mounts[i].dir, kept.mounts[i].root
		t.hold(m.dir)
		return m, nil
	}
	if d := t.share(path, m.home); d != nil {
		m.dir, m.root = d, d.root
		return m, nil
	}
	if s.Create {
		if err := os.MkdirAll(path, s.Options.dirPerm()); err != nil {
			return nil, err
		}
	}
	root, info, err := openServed(path)
	if err != nil {
		return nil, err
	}
	held, dev, ino, err := holdDir(root)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	d := &dir{path: path, home: m.home, root: root, info: info, held: held, dev: dev, ino: ino, refs: 1}
	t.opened(d)
	m.dir, m.root = d, root
	return m, nil
}

// openServed opens the directory at path for a mount.
func openServed(path string) (*os.Root, fs.FileInfo, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := root.Stat(".")
	if err != nil { // it opens, but nothing in it does
		_ = root.Close()
		if pe, ok := errors.AsType[*fs.PathError](err); ok { // which names "."
			err = &fs.PathError{Op: "open", Path: path, Err: pe.Err}
		}
		return nil, nil, err
	}
	return root, info, nil
}

// CheckDir returns the error that keeps gosftpd from serving the directory
// at path, such as a missing permission to open it.
func CheckDir(path string) error {
	root, _, err := openServed(path)
	if err != nil {
		return err
	}
	return root.Close()
}

// opened makes d the directory that openings of its path share.
func (t *Table) opened(d *dir) {
	t.dmu.Lock()
	defer t.dmu.Unlock()
	t.dirs[d.path] = d
}

// hold takes a reference to d.
func (t *Table) hold(d *dir) {
	t.dmu.Lock()
	defer t.dmu.Unlock()
	d.refs++
}

// share takes a reference to the open directory at path, if some
// generation still uses it and path still names it.
func (t *Table) share(path string, home bool) *dir {
	d := t.shared(path, home)
	if d == nil || d.current() {
		return d
	}
	t.dmu.Lock()
	defer t.dmu.Unlock()
	_ = t.releaseDir(d)
	return nil
}

func (t *Table) shared(path string, home bool) *dir {
	t.dmu.Lock()
	defer t.dmu.Unlock()
	d := t.dirs[path]
	if d == nil || d.home != home {
		return nil
	}
	d.refs++
	return d
}

// releaseDir drops a reference to d and closes it with the last one; t.dmu
// must be held.
func (t *Table) releaseDir(d *dir) error {
	if d.refs--; d.refs > 0 {
		return nil
	}
	if t.dirs[d.path] == d {
		delete(t.dirs, d.path)
	}
	if d.held != nil {
		_ = d.held.Close()
	}
	return d.root.Close()
}

func isHomePath(p string) bool { return filepath.Base(p) == UserPlaceholder }

// HeldDir is the directory a mount holds open, for its Landlock rule (ADR
// 0011): for a {user} mount, the parent of {user}.
type HeldDir struct {
	Mount string
	// FD is an O_PATH|O_DIRECTORY descriptor of the directory on Linux,
	// opened through the mount's os.Root and checked to be the directory
	// it holds; -1 elsewhere. It stays open while the table does.
	FD int
	// Dev and Ino are the descriptor's device and inode (0 elsewhere).
	Dev, Ino uint64
}

// HeldDirs returns the directory each mount holds open, sorted by mount
// name. The caller holds a reference to t while it uses the descriptors.
func (t *Table) HeldDirs() []HeldDir {
	held := make([]HeldDir, 0, len(t.mounts))
	for _, m := range t.mounts {
		h := HeldDir{Mount: m.name, FD: -1, Dev: m.dir.dev, Ino: m.dir.ino}
		if m.dir.held != nil {
			h.FD = int(m.dir.held.Fd())
		}
		held = append(held, h)
	}
	return held
}

// ValidateSpecs checks names, paths and options without touching the
// filesystem.
func ValidateSpecs(specs []MountSpec) error {
	var errs []error
	seen := make(map[string]bool, len(specs))
	for i, s := range specs {
		if !ValidMountName(s.Name) {
			errs = append(errs, fmt.Errorf("mount name %q: use letters, digits, '.', '_', '-' and spaces (max 64), not a device name", s.Name))
		}
		if s.Display != "" && !ValidMountName(s.Display) {
			errs = append(errs, fmt.Errorf("mount %q: visible name %q: use letters, digits, '.', '_', '-' and spaces (max 64), not a device name", s.Name, s.Display))
		}
		key := strings.ToLower(s.Name)
		if seen[key] {
			errs = append(errs, fmt.Errorf("duplicate mount name %q (names are case-insensitive)", s.Name))
		}
		seen[key] = true
		if err := validateMountPath(s.Path); err != nil {
			errs = append(errs, fmt.Errorf("mount %q: %w", s.Name, err))
			continue
		}
		if err := s.Options.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("mount %q: %w", s.Name, err))
		}
		for _, o := range specs[:i] {
			if validateMountPath(o.Path) != nil {
				continue
			}
			if PathsOverlap(s.Path, o.Path) {
				errs = append(errs, fmt.Errorf("mounts %q and %q overlap", o.Name, s.Name))
			}
		}
	}
	return errors.Join(errs...)
}

func validateMountPath(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("path %q is not absolute", p)
	}
	dir := p
	if isHomePath(p) {
		dir = filepath.Dir(p)
	}
	if strings.Contains(dir, UserPlaceholder) {
		return fmt.Errorf("path %q: %s is only allowed as the whole last component", p, UserPlaceholder)
	}
	return nil
}

// PathsOverlap reports whether two mount paths overlap: one equals or lies
// inside the other. A home mount occupies the parent of {user}.
func PathsOverlap(a, b string) bool {
	a, b = overlapPath(a), overlapPath(b)
	return within(a, b) || within(b, a)
}

// ValidateMountPath checks that a mount path is absolute and uses {user}
// only as its whole last component.
func ValidateMountPath(p string) error { return validateMountPath(p) }

// overlapPath is the host directory a mount occupies: for a home mount, the
// parent of {user}.
func overlapPath(p string) string {
	if isHomePath(p) {
		return filepath.Dir(p)
	}
	return p
}

// within reports whether p equals dir or lies below it.
func within(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// Mounts returns the mounts sorted by name.
func (t *Table) Mounts() []*Mount { return slices.Clone(t.mounts) }

// Mount returns the mount called name, or nil.
func (t *Table) Mount(name string) *Mount { return t.byName[name] }

// Unavailable returns the names of the configured mounts that t does not
// serve, sorted.
func (t *Table) Unavailable() []string { return slices.Sorted(maps.Keys(t.missing)) }

// Reopened returns the mounts of a table from Reload whose path names
// another directory than in the table Reload was called on, such as a disk
// mounted on it since. Sessions of that table keep the old directory.
func (t *Table) Reopened() []string { return slices.Clone(t.reopened) }

// Flattened reports whether a user who can access every mount sees it as
// "/": flattening is on and there is exactly one mount.
func (t *Table) Flattened() bool { return t.flatten && len(t.mounts)+len(t.missing) == 1 }

// Acquire takes another reference to t, so that its directories stay open
// while it is used: a server pins the table of a connection's configuration
// for the connection's life, and sessions must only be started on a table
// the caller holds a reference to. Acquire fails once the last reference
// is gone.
func (t *Table) Acquire() bool {
	for {
		n := t.refs.Load()
		if n <= 0 {
			return false
		}
		if t.refs.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// Close drops a reference to t. The last one closes the mount directories
// that no other generation uses.
func (t *Table) Close() error {
	if t.refs.Add(-1) != 0 {
		return nil
	}
	t.dmu.Lock()
	defer t.dmu.Unlock()
	errs := make([]error, 0, len(t.mounts))
	for _, m := range t.mounts {
		errs = append(errs, t.releaseDir(m.dir))
	}
	return errors.Join(errs...)
}

// Live reports whether a reference to t is still held, so that sessions
// may use its mounts.
func (t *Table) Live() bool { return t.refs.Load() > 0 }

// openHome opens user's directory below a home mount's parent (ROADMAP §6.1
// item 4). The directory must be a real directory: a symlink, even one that
// points inside the parent ("alice -> bob"), makes the mount unavailable.
func (m *Mount) openHome(user string) (*os.Root, error) {
	if !validHomeName(user) {
		return nil, ErrHomeNotDir
	}
	if m.create {
		if err := m.root.Mkdir(user, homeDirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	fi, err := m.root.Lstat(user)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrHomeMissing
		}
		return nil, err
	}
	if !fi.IsDir() {
		return nil, ErrHomeNotDir
	}
	r, err := m.root.OpenRoot(user)
	if err != nil {
		return nil, ErrHomeNotDir
	}
	// Close the window between Lstat and OpenRoot: the opened directory must
	// be the one just checked.
	rfi, err := r.Stat(".")
	if err != nil || !os.SameFile(fi, rfi) {
		_ = r.Close()
		return nil, ErrHomeNotDir
	}
	return r, nil
}

// validHomeName reports whether user can be used as a single directory name.
func validHomeName(user string) bool {
	if user == "" || user == "." || user == ".." || len(user) > maxNameLen || strings.ContainsAny(user, `/\`+"\x00") {
		return false
	}
	local, err := filepath.Localize(user)
	return err == nil && local == user
}
