// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// reloadFixture opens a table with the mounts "keep" and "move" and returns
// it with its base directory.
func reloadFixture(t *testing.T) (*Table, string) {
	t.Helper()
	base := t.TempDir()
	for _, d := range []string{"keep", "move", "moved"} {
		mustWrite(t, filepath.Join(base, d, "f.txt"), d)
	}
	tbl, err := Open([]MountSpec{
		spec("keep", filepath.Join(base, "keep"), ConflictRename),
		spec("move", filepath.Join(base, "move"), ConflictRename),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return tbl, base
}

func readVirtual(t *testing.T, s *Session, vp string) string {
	t.Helper()
	r, err := s.OpenRead(vp)
	if err != nil {
		t.Fatalf("OpenRead(%s): %v", vp, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A reload keeps the directories of unchanged mounts, opens changed and new
// ones, and closes a directory with the last generation that uses it.
func TestReloadGenerations(t *testing.T) {
	t.Parallel()

	t1, base := reloadFixture(t)
	old := session(t, t1, "alice", t1.FullAccess())
	o := DefaultMountOptions()
	o.OnConflict = ConflictOverwrite // options may change, the directory stays
	t2, warns, err := t1.Reload([]MountSpec{
		{Name: "keep", Path: filepath.Join(base, "keep") + "/", Options: o},
		spec("move", filepath.Join(base, "moved"), ConflictRename),
	}, Options{})
	if err != nil || len(warns) > 0 {
		t.Fatal(err, warns)
	}
	if t2.Mount("keep").dir != t1.Mount("keep").dir {
		t.Error("an unchanged mount got a new directory")
	}
	if t2.Mount("move").dir == t1.Mount("move").dir {
		t.Error("a repointed mount kept its directory")
	}
	if r := t2.Reopened(); len(r) != 0 {
		t.Errorf("Reopened = %v; a repointed mount was not reopened", r)
	}
	if t2.Mount("keep").Options().OnConflict != ConflictOverwrite {
		t.Error("the new options do not apply")
	}
	if t2.registry != t1.registry {
		t.Error("the generations do not share the registry")
	}
	cur := session(t, t2, "alice", t2.FullAccess())
	if got := readVirtual(t, cur, "/move/f.txt"); got != "moved" {
		t.Errorf("new generation reads %q", got)
	}
	if got := readVirtual(t, old, "/move/f.txt"); got != "move" {
		t.Errorf("a session of the old generation reads %q", got)
	}

	if err := t1.Close(); err != nil {
		t.Fatal(err)
	}
	if t1.Acquire() {
		t.Error("Acquire succeeded after the last reference was dropped")
	}
	if _, err := t1.Mount("move").root.Stat("."); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the old directory of a repointed mount is open: %v", err)
	}
	if got := readVirtual(t, cur, "/keep/f.txt"); got != "keep" {
		t.Errorf("a shared directory closed with the old generation: %q", got)
	}
	if !t2.Acquire() {
		t.Fatal("Acquire failed on an open table")
	}
	_ = t2.Close()
	if got := readVirtual(t, cur, "/keep/f.txt"); got != "keep" {
		t.Errorf("a table closed with references left: %q", got)
	}
	if err := t2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := t2.Mount("keep").root.Stat("."); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the last generation left a directory open: %v", err)
	}
}

// A directory replaced at the same path, as by a disk mounted over it, is
// opened anew and named by Reopened, also after a reload that was dropped;
// the old generation keeps the old one.
func TestReloadReplacedDirectory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a directory that is open")
	}

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	old := session(t, t1, "alice", t1.FullAccess())
	keep := filepath.Join(base, "keep")
	if err := os.Rename(keep, filepath.Join(base, "keep.old")); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(keep, "f.txt"), "replaced")
	// A reload that fails after building its table closes the table.
	dropped, _, err := t1.Reload([]MountSpec{spec("keep", keep, ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_ = dropped.Close()
	t2, _, err := t1.Reload([]MountSpec{spec("keep", keep, ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	if t2.Mount("keep").dir == t1.Mount("keep").dir {
		t.Error("a replaced directory was reused")
	}
	if r := t2.Reopened(); len(r) != 1 || r[0] != "keep" {
		t.Errorf("Reopened = %v, want [keep]", r)
	}
	if got := readVirtual(t, session(t, t2, "alice", t2.FullAccess()), "/keep/f.txt"); got != "replaced" {
		t.Errorf("new generation reads %q", got)
	}
	if got := readVirtual(t, old, "/keep/f.txt"); got != "keep" {
		t.Errorf("old generation reads %q", got)
	}
	t3, _, err := t2.Reload([]MountSpec{spec("keep", keep, ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t3.Close() })
	if r := t3.Reopened(); len(r) != 0 || t3.Mount("keep").dir != t2.Mount("keep").dir {
		t.Errorf("the next reload reopened %v", r)
	}

	// The first directory back at the path: it is t1's.
	if err := os.Rename(keep, filepath.Join(base, "keep.replaced")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(base, "keep.old"), keep); err != nil {
		t.Fatal(err)
	}
	t4, _, err := t1.Reload([]MountSpec{spec("keep", keep, ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t4.Close() })
	if r := t4.Reopened(); len(r) != 0 {
		t.Errorf("Reopened = %v for the directory of t1", r)
	}
}

// Whether a mount's path still names its directory is found out without a look
// through the open one: the disk may have been detached because it does not
// answer, and nothing would end the wait for it.
func TestCurrentAfterDetach(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a directory that is open")
	}

	t1, base := reloadFixture(t)
	keep := filepath.Join(base, "keep")
	d := t1.Mount("keep").dir
	_ = t1.Close() // every look through d fails now
	if !d.current() {
		t.Error("the path does not name the directory it was opened at")
	}
	if err := os.Rename(keep, keep+".old"); err != nil {
		t.Fatal(err)
	}
	if d.current() {
		t.Error("a path that names nothing names the directory")
	}
	mustWrite(t, filepath.Join(keep, "f.txt"), "another")
	if d.current() {
		t.Error("the path of another directory names the first one")
	}
}

// An upload is being stored from when it is closed until that has ended. Every
// generation of the table knows of it.
func TestStoring(t *testing.T) {
	t.Parallel()
	for _, temp := range []bool{false, true} { // whether it gets its name at the end
		t1, base := reloadFixture(t)
		t.Cleanup(func() { t1.Close() })
		keep := filepath.Join(base, "keep")
		sp := spec("keep", keep, ConflictRename)
		sp.Options.AtomicUploads = temp
		t2, _, err := t1.Reload([]MountSpec{sp}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { t2.Close() })
		h, err := session(t, t2, "alice", t2.FullAccess()).OpenWrite("/keep/new.txt", OpenFlags{Write: true, Creat: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("data"), 0); err != nil {
			t.Fatal(err)
		}
		if got := t1.Storing(); len(got) != 0 {
			t.Errorf("an open upload is being stored on %q", got)
		}
		t1.umu.Lock() // holds up the close, as a slow disk does
		closed := make(chan error, 1)
		go func() { closed <- h.Close(false) }()
		deadline := time.Now().Add(10 * time.Second)
		for got := t1.Storing(); !slices.Equal(got, []string{keep}); got = t1.Storing() {
			if time.Now().After(deadline) {
				t.Errorf("being stored on %q, want %s", got, keep)
				break
			}
			time.Sleep(time.Millisecond)
		}
		t1.umu.Unlock()
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		if got := t1.Storing(); len(got) != 0 {
			t.Errorf("a stored upload is being stored on %q", got)
		}
	}
}

// A mount that cannot be opened is unavailable in the new generation; the
// other mounts keep their directories and their paths.
func TestReloadUnavailableMount(t *testing.T) {
	t.Parallel()

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	mustWrite(t, filepath.Join(base, "file"), "not a directory")
	t2, warns, err := t1.Reload([]MountSpec{
		spec("keep", filepath.Join(base, "keep"), ConflictRename),
		spec("zfile", filepath.Join(base, "file"), ConflictRename),
	}, Options{Flatten: true, Unavailable: []string{"disk"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	if len(warns) != 1 || !strings.Contains(warns[0].Error(), "zfile") {
		t.Errorf("warnings = %v", warns)
	}
	if was, is := t1.Unavailable(), t2.Unavailable(); len(was) != 0 || !slices.Equal(is, []string{"disk", "zfile"}) {
		t.Errorf("Unavailable = %q before, %q after the reload", was, is)
	}
	if t1.Mount("keep").dir.refs != 2 {
		t.Errorf("shared directory has %d references, want 2", t1.Mount("keep").dir.refs)
	}
	if t2.Flattened() {
		t.Error("a table with unavailable mounts is flattened")
	}
	if g := t2.FullAccess(); len(g) != 3 {
		t.Errorf("FullAccess = %v, want every configured mount", g)
	}
	// Granted keep and disk: keep stays at /keep, not "/", so that uploads
	// meant for /disk/x cannot land in keep.
	s, errs := t2.Session("alice", []Grant{{"keep", PermAll}, {"disk", PermAll}, {"disk", PermAll}})
	defer s.Close()
	if len(errs) != 1 || !errors.Is(errs[0], ErrUnavailable) {
		t.Errorf("session errors = %v", errs)
	}
	if got := readVirtual(t, s, "/keep/f.txt"); got != "keep" {
		t.Errorf("read %q", got)
	}

	t3, _, err := t1.Reload(nil, Options{Unavailable: []string{"keep"}})
	if err != nil {
		t.Fatalf("reload with every mount unavailable: %v", err)
	}
	_ = t3.Close()
	if got := readVirtual(t, session(t, t1, "alice", t1.FullAccess()), "/keep/f.txt"); got != "keep" {
		t.Errorf("after releasing a generation: %q", got)
	}
}

// Generations share the registries: one writer per file, and a redirect
// made for a directory does not apply to a mount repointed elsewhere.
func TestReloadSharesRegistry(t *testing.T) {
	t.Parallel()

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	t2, _, err := t1.Reload([]MountSpec{
		spec("keep", filepath.Join(base, "keep"), ConflictRename),
		spec("move", filepath.Join(base, "moved"), ConflictRename),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	old := session(t, t1, "alice", t1.FullAccess())
	cur := session(t, t2, "alice", t2.FullAccess())

	h, err := old.OpenWrite("/keep/new.txt", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cur.OpenWrite("/keep/new.txt", OpenFlags{Write: true}); !errors.Is(err, ErrBusy) {
		t.Errorf("second writer across generations: %v", err)
	}
	if !cur.isCreated(cur.byName["keep"], "new.txt") {
		t.Error("an upload open in the old generation is not the user's in the new one")
	}
	_ = h.Close(false)

	// The rename policy on the old directory redirects f.txt to "f (1).txt".
	if h, err := upload(t, old, "/move/f.txt", put, "x"); err != nil || h.Path() != "/move/f (1).txt" {
		t.Fatalf("upload: %v, %v", h, err)
	}
	if fi, err := cur.Stat("/move/f.txt"); err != nil || fi.Size() != int64(len("moved")) {
		t.Errorf("a redirect of the old directory applied to the new one: %v, %v", fi, err)
	}
	if fi, err := old.Stat("/move/f.txt"); err != nil || fi.Size() != 1 {
		t.Errorf("the redirect is lost in its own generation: %v, %v", fi, err)
	}
}

func TestReloadValidates(t *testing.T) {
	t.Parallel()

	t1, _ := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	if _, _, err := t1.Reload(nil, Options{}); err == nil {
		t.Error("reload without mounts succeeded")
	}
	if _, _, err := t1.Reload([]MountSpec{spec("x", "relative", ConflictRename)}, Options{}); err == nil {
		t.Error("reload with a relative path succeeded")
	}
}

// A directory still used by an old generation is shared with a later one
// even when a generation in between left the mount out.
func TestReloadSharesSkippedDirectory(t *testing.T) {
	t.Parallel()

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	keep := spec("keep", filepath.Join(base, "keep"), ConflictRename)
	t2, _, err := t1.Reload([]MountSpec{spec("move", filepath.Join(base, "move"), ConflictRename)}, Options{Unavailable: []string{"keep"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	t3, _, err := t2.Reload([]MountSpec{keep}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t3.Close() })
	if t3.Mount("keep").dir != t1.Mount("keep").dir {
		t.Error("a directory still in use was opened a second time")
	}
}

// A home mount does not share its directory with a plain mount of the same
// directory: registry entries are relative to different roots.
func TestReloadHomeDoesNotSharePlain(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	mustWrite(t, filepath.Join(base, "h", "alice", "f.txt"), "home")
	t1, err := Open([]MountSpec{spec("data", filepath.Join(base, "h"), ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t1.Close() })
	t2, _, err := t1.Reload([]MountSpec{spec("homes", filepath.Join(base, "h", UserPlaceholder), ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	if t2.Mount("homes").dir == t1.Mount("data").dir {
		t.Error("a home mount shares the directory of a plain mount")
	}
}

// A reload that takes the write permission away also ends the uploader's
// right to set the times of its own uploads.
func TestReloadRevokedWriteEndsOwnSetstat(t *testing.T) {
	t.Parallel()

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	up := session(t, t1, "alice", []Grant{{"keep", PermList | PermWrite}})
	if _, err := upload(t, up, "/keep/x.txt", put, "x"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	times := Attrs{Atime: now, Mtime: now, HasTimes: true}
	if err := up.Setstat("/keep/x.txt", times); err != nil {
		t.Fatalf("an uploader cannot set the times of its upload: %v", err)
	}
	t2, _, err := t1.Reload([]MountSpec{spec("keep", filepath.Join(base, "keep"), ConflictRename)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { t2.Close() })
	read := session(t, t2, "alice", []Grant{{"keep", PermList | PermRead}})
	if err := read.Setstat("/keep/x.txt", times); !errors.Is(err, ErrDenied) {
		t.Errorf("Setstat without write after a reload: %v", err)
	}
}

// A mount whose disk does not answer keeps the directory that is open, and
// nothing looks at it; one that is not open is unavailable, though an older
// generation still has it.
func TestReloadSilentMount(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a directory that is open")
	}

	t1, base := reloadFixture(t)
	t.Cleanup(func() { t1.Close() })
	keep := filepath.Join(base, "keep")
	// A look at it would find another directory, and open that.
	if err := os.Rename(keep, keep+".old"); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(keep, "f.txt"), "another")
	specs := []MountSpec{spec("keep", keep, ConflictReject), spec("move", filepath.Join(base, "move"), ConflictRename)}
	t2, warns, err := t1.Reload(specs, Options{Silent: []string{keep}})
	if err != nil || len(warns) != 0 {
		t.Fatal(err, warns)
	}
	if t2.Mount("keep").dir != t1.Mount("keep").dir || t2.Mount("keep").Options().OnConflict != ConflictReject || len(t2.Reopened()) != 0 {
		t.Errorf("the mount got another directory (reopened %v) or not its new options", t2.Reopened())
	}
	if got := t2.Unavailable(); len(got) != 0 {
		t.Errorf("Unavailable = %q, with the directory open", got)
	}
	if got := readVirtual(t, session(t, t2, "alice", t2.FullAccess()), "/keep/f.txt"); got != "keep" {
		t.Errorf("read %q", got)
	}

	// The table before has it no more, or with another kind of mount.
	t3, _, err := t2.Reload(specs[1:], Options{Silent: []string{keep}})
	if err != nil {
		t.Fatal(err)
	}
	_ = t2.Close()
	home := spec("home", filepath.Join(keep, UserPlaceholder), ConflictRename)
	for _, tc := range []struct {
		prev *Table
		spec MountSpec
	}{{t3, specs[0]}, {t1, home}} {
		next, warns, err := tc.prev.Reload([]MountSpec{tc.spec, specs[1]}, Options{Silent: []string{keep, home.Path}})
		if err != nil {
			t.Fatal(err)
		}
		if want := `mount "` + tc.spec.Name + `" is unavailable: ` + NoAnswer(keep); len(warns) != 1 || warns[0].Error() != want {
			t.Errorf("warnings %v, want %s", warns, want)
		}
		if next.Mount(tc.spec.Name) != nil || next.Mount("move") == nil || !slices.Equal(next.Unavailable(), []string{tc.spec.Name}) {
			t.Errorf("%s was opened, or the other mount left out: %q", tc.spec.Name, next.Unavailable())
		}
		_ = next.Close()
	}
	_ = t3.Close()
	if got := t1.Mount("keep").dir.refs; got != 1 {
		t.Errorf("the directory has %d references, want 1", got)
	}
}
