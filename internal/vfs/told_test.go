// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Sizes are those of names in one mount, and few enough are remembered.
func TestToldSizes(t *testing.T) {
	t.Parallel()
	var s toldSizes
	v, other := new(view), new(view)
	check := func(v *view, name string, want int64) {
		t.Helper()
		if size, ok := s.of(v, name); size != want || ok != (want > 0) {
			t.Errorf("of(%s) = %d, %v, want %d", name, size, ok, want)
		}
	}
	for _, forget := range []func(*view){
		func(v *view) { s.forget(v, "d/x", "d/y") },
		func(v *view) { s.forgetIn(v, "d") },
	} {
		s.shorter(v, "d/x", 4)
		s.tell(v, 5, "d/y")
		check(v, "d/x", 4)
		check(v, "d/y", 5)
		check(other, "d/x", 0)
		check(other, "d/y", 0)
		forget(other)
		check(v, "d/x", 4)
		check(v, "d/y", 5)
		forget(v)
		check(v, "d/x", 0)
		check(v, "d/y", 0)
	}
	for i := range maxLast {
		s.tell(v, int64(i+1), strconv.Itoa(i), "copy of "+strconv.Itoa(i))
	}
	check(v, "0", 1)
	s.tell(v, 9, "copy of 1", "1") // now it is the last one, and nothing had to go
	for i, want := range map[int]int64{0: 1, 1: 9, 2: 3, maxLast - 1: maxLast} {
		check(v, strconv.Itoa(i), want)
		check(v, "copy of "+strconv.Itoa(i), want)
	}
	if size, _ := s.of(v, "1", "2"); size != 9 {
		t.Errorf("of 1 and 2 the client was told %d last, want 9", size)
	}
	s.tell(v, 7, "one more")
	for name, want := range map[string]int64{"0": 0, "1": 9, "2": 3, "one more": 7} {
		check(v, name, want)
	}
	s.forget(v, "copy of 2")
	check(v, "2", 0)
	check(v, "3", 4)
	if len(s.last) != maxLast-1 {
		t.Errorf("%d sizes are remembered", len(s.last))
	}
	for i := range maxOutdated + 5 {
		s.shorter(v, strconv.Itoa(i), 6)
		check(v, strconv.Itoa(i), 6)
	}
	if n := len(s.outdated); n > maxOutdated {
		t.Errorf("%d sizes are remembered", n)
	}
}

// What a client does with /x, which it finds at the size that it wants to
// have: it has nothing left to send, closes the file, and renames it to /y.

// asks asks for the size of the file.
func asks(want int64) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if fi, err := s.Lstat("/x"); err != nil || fi.Size() != want {
			t.Errorf("Lstat = %v, %v, want %d bytes", fi, err, want)
		}
	}
}

// findsNone asks for the file, which is not there.
func findsNone(t *testing.T, s *Session) {
	t.Helper()
	if fi, err := s.Lstat("/x"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat = %v, %v", fi, err)
	}
}

// opens opens the file and closes it, and does something in between.
func opens(fl OpenFlags, want error, between ...step) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		h, err := s.OpenWrite("/x", fl)
		if err == nil {
			for _, do := range between {
				do(t, s)
			}
			err = h.Close(false)
		}
		if !errors.Is(err, want) {
			t.Errorf("%+v, and nothing sent: %v, want %v", fl, err, want)
		}
	}
}

func renames(want error) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := s.Move("/x", "/y", false); !errors.Is(err, want) {
			t.Errorf("renaming it: %v, want %v", err, want)
		}
	}
}

// sizes sets the size of the file, which is open.
func sizes(size int64) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if err := s.Setstat("/x", Attrs{Size: size, HasSize: true}); err != nil {
			t.Errorf("setting the size: %v", err)
		}
	}
}

// onHost changes the files as a program on the host does.
func onHost(do func(*os.Root) error) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if err := do(s.views[0].root); err != nil {
			t.Fatal(err)
		}
	}
}

// makes writes a file on the host.
func makes(name string, size int) step {
	return onHost(func(r *os.Root) error { return r.WriteFile(name, make([]byte, size), 0o644) })
}

func deletes(name string) step { return onHost(func(r *os.Root) error { return r.Remove(name) }) }

// asksAnother asks for the size of another file, which there is.
func asksAnother(t *testing.T, s *Session) {
	t.Helper()
	if _, err := s.Stat("/other"); err != nil {
		t.Error(err)
	}
}

// asksMany asks for the sizes of so many other files that those told before are
// forgotten, but for the outdated ones.
func asksMany(t *testing.T, s *Session) {
	t.Helper()
	for i := range maxLast {
		name := fmt.Sprintf("one of many %d", i)
		makes(name, 1)(t, s)
		if _, err := s.Stat("/" + name); err != nil {
			t.Error(err)
		}
		deletes(name)(t, s)
	}
}

// checkSizes compares the names and sizes of the files in dir with want; the
// size of what is no regular file is -1.
func checkSizes(t *testing.T, dir string, want map[string]int64) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if got[e.Name()] = fi.Size(); !fi.Mode().IsRegular() {
			got[e.Name()] = -1
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the files are %v, want %v", got, want)
	}
}

const (
	damagedSize = 1<<20 + 3<<18 // of the piece that damaged leaves
	soundSize   = 1 << 18       // of what is left of it: up to gapMargin in front of its gap
)

// damaged leaves an upload to /x as it is when gosftpd is killed: the last
// write has landed, and one before it has not.
func damaged(t *testing.T, dir string) {
	t.Helper()
	h, err := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "upload").OpenWrite("/x", put)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.f.Close() })
	writeParts(t, h, []part{{0, soundSize}})
	afterPowerCut(t, filepath.Join(dir, "x"), 0, []part{{0, soundSize + gapMargin}, {soundSize + gapMargin + 1<<18, damagedSize}})
}

// Nobody is told that a damaged piece is whole, by a CLOSE or by a RENAME, as
// often as the client tries, until it has learned what is left of it.
func TestNothingLeftOfDamaged(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	const renaming, replacing = "list,write,rename", "full"
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion, ConflictOverwrite, ConflictReject} {
		for _, resume := range []ResumeMode{ResumeOwn, ResumeAppendOnly, ResumeOff} {
			for _, atomic := range []bool{false, true} {
				for _, perm := range []string{renaming, replacing} {
					t.Run(fmt.Sprintf("%s, resume = %s, atomic %v, %s", policy, resume, atomic, perm), func(t *testing.T) {
						t.Parallel()
						dir := t.TempDir()
						damaged(t, dir)
						opts := DefaultMountOptions()
						opts.OnConflict, opts.Resume, opts.AtomicUploads = policy, resume, atomic
						closes := ErrCutBack
						if resume == ResumeOff || atomic {
							switch { // it cannot be sent again either: the OPEN is refused
							case policy == ConflictReject:
								closes = ErrConflict
							case policy == ConflictOverwrite && perm == renaming:
								closes = ErrDenied
							}
						}
						s := as(t, inbox(t, dir, opts), "alice", perm)
						for _, do := range []step{
							asks(damagedSize), opens(winscpResume, closes),
							renames(ErrCutBack), renames(ErrCutBack), asks(soundSize),
						} {
							do(t, s)
						}
						if got, want := markOf(t, filepath.Join(dir, "x")), (mark{user: "alice", size: soundSize}); got != want {
							t.Errorf("marked as %q, want %q", got, want)
						}
						renames(nil)(t, s) // as it is
						checkSizes(t, dir, map[string]int64{"y": soundSize})
					})
				}
			}
		}
	}
}

// Only an answer about the file itself tells the client that it was cut.
func TestLearnsThatItWasCut(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	for name, tt := range map[string]struct {
		learns step
		want   error // of the next RENAME
	}{
		"nothing":                 {func(*testing.T, *Session) {}, ErrCutBack},
		"asks for the size":       {asks(soundSize), nil},
		"lists the directory":     {lists("/"), nil},
		"lists another directory": {lists("/d"), ErrCutBack},
		"asks for another file, and deletes it": { // a program that replaces the file of the final name
			func(t *testing.T, s *Session) {
				t.Helper()
				asksAnother(t, s)
				if err := s.Remove("/other"); err != nil {
					t.Error(err)
				}
			}, ErrCutBack,
		},
		"moves another file": {
			func(t *testing.T, s *Session) {
				t.Helper()
				if _, err := s.Move("/other", "/moved", false); err != nil {
					t.Error(err)
				}
			}, ErrCutBack,
		},
		"goes on with it": {
			func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x", writeOff)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.WriteAt([]byte("the rest"), soundSize); err != nil {
					t.Error(err)
				}
				if err := h.Close(false); err != nil {
					t.Error(err)
				}
			}, nil,
		},
	} {
		for what, first := range map[string][]step{
			"a CLOSE cut it":  {asks(damagedSize), opens(winscpResume, ErrCutBack)},
			"an OPEN cut it":  {asks(damagedSize), opens(writeOff, ErrCutBack)},
			"a RENAME cut it": {renames(ErrCutBack)}, // it may know the size from a listing
		} {
			t.Run(what+", "+name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				damaged(t, dir)
				s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
				if err := s.Mkdir("/d"); err != nil {
					t.Fatal(err)
				}
				makes("other", 1)(t, s)
				for _, do := range append(first, tt.learns, renames(tt.want)) {
					do(t, s)
				}
			})
		}
	}
}

// A damaged piece that is not what the client sent last under the name, or
// that is not known to be damaged, is renamed like any other file.
func TestRenamesWhatIsNotDamaged(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	marked := func(m func(mark) string) step { // changes the mark
		return onHost(func(r *os.Root) error {
			f, err := r.OpenFile("x", os.O_RDWR, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			old, _ := markOn(f)
			return setxattr(f, unfinishedAttr, m(old))
		})
	}
	for name, tt := range map[string]struct {
		policy ConflictPolicy
		user   string
		first  step
		want   int64 // the size of y
		err    error // of the first RENAME
	}{
		"another user's":                         {ConflictRename, "bob", nil, damagedSize, nil},
		"another user's, and bob may replace it": {ConflictOverwrite, "bob", nil, soundSize, ErrCutBack},
		"nobody's, and alice may replace it": {
			ConflictOverwrite, "alice",
			marked(func(m mark) string { m.user = ""; return m.String() }), soundSize, ErrCutBack,
		},
		"nobody may go on with it": {
			ConflictRename, "alice",
			marked(func(m mark) string { m.noResume = true; return m.String() }), damagedSize, nil,
		},
		"the older part has the gap": {
			ConflictRename, "alice",
			marked(func(m mark) string { m.from = damagedSize; return m.String() }), damagedSize, nil,
		},
		"its upload has ended": {
			ConflictRename, "alice",
			marked(func(m mark) string { return mark{user: m.user, size: damagedSize}.String() }), damagedSize, nil,
		},
		"a host program has emptied it since": {
			ConflictRename, "alice",
			func(t *testing.T, s *Session) {
				t.Helper()
				asks(damagedSize)(t, s)
				makes("x", 0)(t, s)
				onHost(func(r *os.Root) error { return r.Chtimes("x", time.Time{}, time.Now().Add(time.Hour)) })(t, s)
			}, 0, nil,
		},
		"a host program has changed it": {
			ConflictRename, "alice",
			onHost(func(r *os.Root) error { return r.Chtimes("x", time.Time{}, time.Now().Add(-time.Hour)) }), damagedSize, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			damaged(t, dir)
			opts := DefaultMountOptions()
			opts.OnConflict = tt.policy
			s := as(t, inbox(t, dir, opts), tt.user, "full")
			if tt.first != nil {
				tt.first(t, s)
			}
			if renames(tt.err)(t, s); tt.err != nil {
				renames(tt.err)(t, s) // it has learned nothing
				asks(tt.want)(t, s)
				renames(nil)(t, s)
			}
			checkSizes(t, dir, map[string]int64{"y": tt.want})
		})
	}
}

// PuTTY and FileZilla open the file first, which cuts it, and then ask for
// its size on the handle.
func TestNothingLeftAfterCut(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictOverwrite} {
		for name, tt := range map[string]struct {
			between []step
			want    error
		}{
			"nothing":               {nil, ErrCutBack},
			"asks for another file": {[]step{asksAnother}, ErrCutBack},
			"asks for the size":     {[]step{asks(soundSize)}, nil},
			"sets the size":         {[]step{sizes(soundSize)}, nil},
		} {
			dir := t.TempDir()
			damaged(t, dir)
			mustWrite(t, filepath.Join(dir, "other"), "data")
			opts := DefaultMountOptions()
			opts.OnConflict = policy
			s := as(t, inbox(t, dir, opts), "alice", "full")
			t.Logf("%s, %s", policy, name)
			opens(writeOff, tt.want, tt.between...)(t, s)
			renames(tt.want)(t, s)
		}
	}
}

// The name that a client uses and the one that the file has mean one file.
func TestNothingLeftUnderEitherName(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const asked, copied = "/x", "/x (1)"
	for _, names := range [][2]string{{asked, asked}, {asked, copied}, {copied, asked}, {copied, copied}} {
		for _, fl := range []OpenFlags{winscpResume, writeOff} {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			tbl := inbox(t, dir, DefaultMountOptions())
			up := as(t, tbl, "alice", "full")
			losesBytes(t, up)
			s := as(t, tbl, "alice", "full")
			if fi, err := s.Stat(names[0]); err != nil || fi.Size() != lossySize {
				t.Fatalf("Stat = %v, %v", fi, err)
			}
			if err := up.openWriter(copied).Close(true); err != nil {
				t.Fatal(err)
			}
			h, err := s.OpenWrite(names[1], fl)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Close(false); !errors.Is(err, ErrPastEnd) {
				t.Errorf("asked for %s, and closed %s: %v", names[0], names[1], err)
			}
			for i, want := range []error{ErrCutBack, nil} {
				if i == 1 { // it learns the size
					if fi, err := s.Stat(names[0]); err != nil || fi.Size() != keptSize {
						t.Errorf("Stat = %v, %v", fi, err)
					}
				}
				if _, err := s.Move(names[1], "/y", false); !errors.Is(err, want) {
					t.Errorf("asked for %s, and renamed %s: %v, want %v", names[0], names[1], err, want)
				}
			}
			checkSizes(t, dir, map[string]int64{"x": 5, "y": keptSize})
		}
	}
}

// The client asked for a name that stands for another file, and that is gone
// before it opens it or, as JSch, renames it at once. The older file that has
// the name is not what it means.
func TestNothingLeftButCopyGone(t *testing.T) {
	t.Parallel()
	const old = 5 // the size of the older file
	left := map[string]int64{"x": old}
	for name, tt := range map[string]struct {
		steps []step
		want  map[string]int64
	}{
		"not opened":          {[]step{deletes("x (1)"), renames(ErrAnotherFile)}, left},
		"before the OPEN":     {[]step{deletes("x (1)"), opens(winscpResume, ErrPastEnd), renames(ErrAnotherFile)}, left},
		"while it is open":    {[]step{opens(winscpResume, ErrPastEnd, deletes("x (1)")), renames(ErrAnotherFile)}, left},
		"the older one, too":  {[]step{gone("x", "x (1)"), opens(winscpResume, ErrPastEnd), renames(fs.ErrNotExist)}, map[string]int64{}},
		"both before the end": {[]step{opens(winscpResume, ErrPastEnd, gone("x", "x (1)")), renames(fs.ErrNotExist)}, map[string]int64{}},
	} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		tbl := inbox(t, dir, DefaultMountOptions())
		breaksOff(t, as(t, tbl, "alice", "full"))
		s := as(t, tbl, "alice", "full")
		t.Log(name)
		for _, do := range append([]step{asks(int64(len("a piece")))}, tt.steps...) {
			do(t, s)
		}
		checkSizes(t, dir, tt.want)
	}
}

// The size that a file had before the client changed it itself says nothing
// about what is there now: the client can rename that, whole or not.
func TestRenamesWhatItChanged(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const old = 5 // the size of the older file
	breaks := func(fl OpenFlags) step {
		return func(t *testing.T, s *Session) {
			t.Helper()
			h, err := s.OpenWrite("/x", fl)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("n"), 0); err != nil {
				t.Fatal(err)
			}
			if err := failWrite(t, s.openWriter(h.Path()), "ew", 1, 1); err == nil {
				t.Fatal("the write did not fail")
			}
			if err := h.Close(false); !errors.Is(err, errWriteFailed) && err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tt := range map[string]struct {
		policy ConflictPolicy
		steps  []step
		want   map[string]int64
	}{
		"sent anew, by TRUNC":     {ConflictRename, []step{asks(old), breaks(put), renames(nil)}, map[string]int64{"x": old, "y": 1}},
		"sent anew, by scp":       {ConflictRename, []step{asks(old), breaks(winscpResume), renames(nil)}, map[string]int64{"x": old, "y": 1}},
		"cut, and it is open yet": {ConflictOverwrite, []step{asks(old), opens(writeOff, nil, sizes(2), renames(nil))}, map[string]int64{"y": 2}},
	} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		opts := DefaultMountOptions()
		opts.OnConflict = tt.policy
		s := as(t, inbox(t, dir, opts), "alice", "full")
		t.Log(name)
		for _, do := range tt.steps {
			do(t, s)
		}
		checkSizes(t, dir, tt.want)
	}
}

// What the client was told of a file says nothing about another that it has
// moved to that name.
func TestSizesAfterMove(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		policy       ConflictPolicy
		target, goes string // where the client moves the file, and where it goes
		gone         bool   // the file that was there before is
	}{
		{ConflictOverwrite, "/y", "/y", false},
		{ConflictRename, "/y", "/y (1)", false}, // STAT of /y answers for it
		{ConflictRename, "/y", "/y (1)", true},
	} {
		dir := t.TempDir()
		for name, data := range map[string]string{"x": "new", "y": "older", "y (1)": "old"} {
			if name != "y (1)" || tt.gone {
				mustWrite(t, filepath.Join(dir, name), data+" file")
			}
		}
		opts := anyFile()
		opts.OnConflict = tt.policy
		s := as(t, inbox(t, dir, opts), "alice", "full")
		asked := tt.target
		if tt.gone {
			asked = tt.goes
		}
		if _, err := s.Stat(asked); err != nil {
			t.Fatal(err)
		}
		if tt.gone {
			deletes("y (1)")(t, s)
			mustWrite(t, filepath.Join(dir, "x"), "1")
		}
		if m, err := s.Move("/x", tt.target, true); err != nil || m.Final != tt.goes {
			t.Fatalf("Move = %+v, %v", m, err)
		}
		h, err := s.OpenWrite(asked, winscpResume)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Close(false); err != nil {
			t.Errorf("%+v: nothing left to send for %s: %v", tt, asked, err)
		}
	}
}

// Somebody else has opened the damaged piece to go on with it, where everyone
// may do that: its user can rename it all the same.
func TestRenamesWhileAnotherGoesOn(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	dir := t.TempDir()
	damaged(t, dir)
	tbl := inbox(t, dir, anyFile())
	h, err := as(t, tbl, "bob", "full").OpenWrite("/x", reput)
	if err != nil {
		t.Fatal(err)
	}
	renames(nil)(t, as(t, tbl, "alice", "full"))
	if err := h.Close(false); err != nil {
		t.Error(err)
	}
	checkSizes(t, dir, map[string]int64{"y": damagedSize})
}

// A link to a damaged piece, or its directory, is renamed as it is.
func TestRenamesBesideDamaged(t *testing.T) {
	t.Parallel()
	needMarks(t)
	needGaps(t)
	dir := t.TempDir()
	damaged(t, dir)
	symlink(t, "x", filepath.Join(dir, "link"))
	opts := DefaultMountOptions()
	opts.Symlinks = SymlinksInsideOnly
	s := as(t, inbox(t, dir, opts), "alice", "full")
	if _, err := s.Move("/link", "/moved", false); err != nil {
		t.Error(err)
	}
	checkSizes(t, dir, map[string]int64{"x": damagedSize, "moved": -1})
}

const (
	lossySize = 12 // of an upload that losesBytes, while it runs
	keptSize  = 4  // and once it has ended
)

// losesBytes begins an upload to /x, and has the second of its three writes
// fail.
func losesBytes(t *testing.T, s *Session) {
	t.Helper()
	h, err := s.OpenWrite("/x", put)
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range []int64{0, 8} {
		if _, err := h.WriteAt([]byte("data"), off); err != nil {
			t.Fatal(err)
		}
	}
	if err := failWrite(t, h, "data", 4, 0); err == nil {
		t.Fatal("the write succeeded")
	}
}

// The client was told the size of a file that another connection still writes.
// That upload has lost bytes, and cuts the file there when it ends.
func TestNothingLeftCutMeanwhile(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const full, cut = lossySize, keptSize
	fails := losesBytes
	ends := func(t *testing.T, s *Session) { // its connection broke
		t.Helper()
		if err := s.openWriter("/x").Close(true); err != nil {
			t.Fatal(err)
		}
	}
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion, ConflictOverwrite, ConflictReject} {
		for name, steps := range map[string][]on{
			"before the CLOSE": {
				{c0, fails},
				{c1, asks(full)},
				{c0, ends},
				{c1, opens(winscpResume, ErrPastEnd)},
				{c1, renames(ErrCutBack)},
				{c1, renames(ErrCutBack)},
				{c1, asks(cut)},
				{c1, opens(winscpResume, nil)},
				{c1, renames(nil)},
			},
			"before the RENAME": {
				{c0, fails},
				{c1, asks(full)},
				{c0, ends},
				{c1, renames(ErrCutBack)},
				{c1, asksMany},
				{c1, renames(ErrCutBack)},
				{c1, asks(cut)},
				{c1, renames(nil)},
			},
			"only later": {
				{c0, fails},
				{c1, asks(full)},
				{c1, opens(winscpResume, ErrBusy)},
				{c1, renames(ErrBusy)},
				{c0, ends},
				{c1, renames(ErrCutBack)},
				{c1, asks(cut)},
				{c1, renames(nil)},
			},
		} {
			t.Run(string(policy)+", "+name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				opts := DefaultMountOptions()
				opts.OnConflict = policy
				play(t, dir, "full", opts, steps)
				checkSizes(t, dir, map[string]int64{"y": cut})
			})
		}
	}
}

// As in TestNothingLeftCutMeanwhile, but the client has something left to
// send, from the size that it was told on. Users who may write anywhere get the
// same answer, or the file would have zeros in front of what they send.
func TestGoesOnBehindCut(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const rest = "rest"
	ends := func(t *testing.T, s *Session) {
		t.Helper()
		if err := s.openWriter("/x").Close(true); err != nil {
			t.Fatal(err)
		}
	}
	clients := map[string]OpenFlags{"WinSCP": winscpResume, "OpenSSH": reput, "PuTTY": writeOff}
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion, ConflictOverwrite, ConflictReject} {
		for client, fl := range clients {
			anywhere := ErrPastEnd
			if policy == ConflictOverwrite && !fl.Append {
				anywhere = nil
			}
			for name, tt := range map[string]struct {
				told []step // what it has asked before the file is cut
				off  int64
				want error
			}{
				"where it was":        {[]step{asks(lossySize)}, lossySize, ErrPastEnd},
				"asked for another":   {[]step{asks(lossySize), asksAnother}, lossySize, ErrPastEnd},
				"behind that":         {[]step{asks(lossySize)}, lossySize + 1, anywhere},
				"in front of that":    {[]step{asks(lossySize)}, lossySize - 1, anywhere},
				"where the file ends": {[]step{asks(lossySize)}, keptSize, nil},
				"without a question":  {nil, lossySize, anywhere},
			} {
				t.Run(fmt.Sprintf("%s, %s, %s", policy, client, name), func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					mustWrite(t, filepath.Join(dir, "other"), "")
					opts := DefaultMountOptions()
					opts.OnConflict = policy
					steps := []on{{c0, losesBytes}}
					for _, do := range tt.told {
						steps = append(steps, on{c1, do})
					}
					s := play(t, dir, "full", opts, append(steps, on{c0, ends}))[c1]
					h, err := s.OpenWrite("/x", fl)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := h.WriteAt([]byte(rest), tt.off); !errors.Is(err, tt.want) {
						t.Errorf("the first write = %v, want %v", err, tt.want)
					}
					_ = h.Close(false)
					want := int64(keptSize)
					if tt.want == nil {
						want = tt.off + int64(len(rest))
					}
					checkSizes(t, dir, map[string]int64{"x": want, "other": 0})
				})
			}
		}
	}
}

// A connection that broke right before the CLOSE leaves a whole file. Its
// client comes back while gosftpd still holds the old one, or later.
func TestNothingLeftOfWhole(t *testing.T) {
	t.Parallel()
	begins := func(t *testing.T, s *Session) {
		t.Helper()
		h, err := s.OpenWrite("/x", put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("whole"), 0); err != nil {
			t.Fatal(err)
		}
	}
	ends := func(t *testing.T, s *Session) {
		t.Helper()
		if err := s.openWriter("/x").Close(true); err != nil {
			t.Fatal(err)
		}
	}
	for _, policy := range []ConflictPolicy{ConflictRename, ConflictVersion, ConflictOverwrite, ConflictReject} {
		opts := DefaultMountOptions()
		opts.OnConflict = policy
		running := opens(winscpResume, nil)
		if policy == ConflictOverwrite {
			running = opens(winscpResume, ErrBusy) // the OPEN decides, and has always been refused
		}
		for _, steps := range [][]on{
			{{c0, begins}, {c1, asks(5)}, {c1, running}, {c1, renames(nil)}},
			{{c0, begins}, {c0, ends}, {c1, asks(5)}, {c1, opens(winscpResume, nil)}, {c1, renames(nil)}},
		} {
			dir := t.TempDir()
			play(t, dir, "full", opts, steps)
			if got := contents(t, dir); !maps.Equal(got, map[string]string{"y": "whole"}) {
				t.Errorf("%s: the files are %q", policy, got)
			}
		}
	}
}

// A file is gone since the client was told its size. The OPEN creates a new
// one, which must not take the place of what is gone.
func TestNothingLeftButGone(t *testing.T) {
	t.Parallel()
	create := OpenFlags{Write: true, Creat: true, Excl: true}
	writes := func(data string) step {
		return func(t *testing.T, s *Session) {
			t.Helper()
			if _, err := s.openWriter("/x").WriteAt([]byte(data), 0); err != nil {
				t.Error(err)
			}
		}
	}
	gone := func(t *testing.T, s *Session) { // and the client is told so
		t.Helper()
		if _, err := s.Lstat("/x"); !errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
	}
	none, empty := map[string]int64{}, map[string]int64{"x": 0}
	for name, tt := range map[string]struct {
		steps []step // "x" has 4 bytes at first
		want  map[string]int64
	}{
		"goes on with it":           {[]step{asks(4), deletes("x"), opens(winscpResume, ErrPastEnd), renames(fs.ErrNotExist)}, none},
		"goes on with APPEND":       {[]step{asks(4), deletes("x"), opens(reput, ErrPastEnd), renames(fs.ErrNotExist)}, none},
		"tries again":               {[]step{asks(4), deletes("x"), opens(winscpResume, ErrPastEnd), opens(winscpResume, ErrPastEnd)}, none},
		"knows that it is gone":     {[]step{asks(4), deletes("x"), gone, opens(winscpResume, nil)}, empty},
		"has listed the directory":  {[]step{asks(4), deletes("x"), lists("/"), opens(winscpResume, nil)}, empty},
		"has deleted it itself":     {[]step{asks(4), removes(nil), opens(winscpResume, nil)}, empty},
		"has moved it itself":       {[]step{asks(4), renames(nil), opens(winscpResume, nil)}, map[string]int64{"x": 0, "y": 4}},
		"has never asked":           {[]step{deletes("x"), opens(winscpResume, nil)}, empty},
		"it was empty":              {[]step{makes("x", 0), asks(0), deletes("x"), opens(winscpResume, nil)}, empty},
		"asks once it is open":      {[]step{asks(4), deletes("x"), opens(winscpResume, nil, asks(0))}, empty},
		"creates a file":            {[]step{asks(4), deletes("x"), opens(create, nil), opens(winscpResume, nil)}, empty},
		"sends a new one":           {[]step{asks(4), deletes("x"), opens(put, nil), opens(winscpResume, nil)}, empty},
		"sends an empty one by scp": {[]step{asks(4), deletes("x"), opens(winscpResume, nil, sizes(0)), opens(winscpResume, nil)}, empty},
		"sends a shorter one by scp": {
			[]step{asks(4), deletes("x"), opens(winscpResume, nil, writes("new")), opens(winscpResume, nil)},
			map[string]int64{"x": 3},
		},
		"sends a shorter one over it by scp": {
			[]step{asks(4), opens(winscpResume, nil, writes("new")), opens(winscpResume, nil)},
			map[string]int64{"x": 4, "x (1)": 3},
		},
		"another program has written a shorter one": {
			[]step{asks(4), makes("x", 2), opens(winscpResume, ErrPastEnd), opens(winscpResume, ErrPastEnd), asks(2), opens(winscpResume, nil)},
			map[string]int64{"x": 2},
		},
		"asks for a directory, and goes on with it": {
			[]step{asks(4), deletes("x"), func(t *testing.T, s *Session) {
				t.Helper()
				if _, err := s.Stat("/"); err != nil {
					t.Error(err)
				}
			}, opens(winscpResume, ErrPastEnd)}, none,
		},
		"asked for a directory, where it sends an empty file now": {
			[]step{deletes("x"), onHost(func(r *os.Root) error { return r.Mkdir("x", 0o700) }), func(t *testing.T, s *Session) {
				t.Helper()
				if fi, err := s.Stat("/x"); err != nil || !fi.IsDir() {
					t.Errorf("Stat = %v, %v", fi, err)
				}
			}, deletes("x"), opens(winscpResume, nil)}, map[string]int64{"x": 0},
		},
		"another program has written a shorter one, and it asks for many others": {
			[]step{asks(4), makes("x", 2), opens(winscpResume, ErrPastEnd), asksMany, opens(winscpResume, ErrPastEnd)},
			map[string]int64{"x": 2},
		},
		"goes on with APPEND, and asks for many others": {
			[]step{asks(4), deletes("x"), opens(reput, ErrPastEnd), asksMany, opens(winscpResume, ErrPastEnd)},
			map[string]int64{},
		},
		"another program has written a longer one": {
			[]step{asks(4), makes("x", 5), opens(winscpResume, nil)},
			map[string]int64{"x": 5},
		},
	} {
		for _, atomic := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", atomic uploads"}[atomic], func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				mustWrite(t, filepath.Join(dir, "x"), "data")
				opts := anyFile()
				opts.AtomicUploads = atomic
				s := as(t, inbox(t, dir, opts), "alice", "full")
				for _, do := range tt.steps {
					do(t, s)
				}
				checkSizes(t, dir, tt.want)
			})
		}
	}
}
