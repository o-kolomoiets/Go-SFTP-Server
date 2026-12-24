// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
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

// redirected returns the client path of the file for which STAT of vp answers.
func (s *Session) redirected(vp string) string {
	v, rel, err := s.resolve(vp)
	if err != nil || v == nil {
		return vp
	}
	return s.virtual(v, s.shown(v, rel))
}

// step is what a client or the clock does in a test.
type step func(*testing.T, *Session)

func after(d time.Duration) step {
	return func(_ *testing.T, s *Session) {
		s.t.now = func() time.Time { return time.Now().Add(d) }
	}
}

func lists(dir string) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		listNames(t, s, dir)
	}
}

// movesTo renames /x.
func movesTo(name string) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := s.Move("/x", name, false); err != nil {
			t.Error(err)
		}
	}
}

func reads(name string) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		f, err := s.OpenRead(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

// wantFiles compares the files below dir with want, by their contents. It
// leaves out temporary files: an upload may still run.
func wantFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := contents(t, dir)
	maps.DeleteFunc(got, func(name, _ string) bool { return isTempName(filepath.Base(name)) })
	if !maps.Equal(got, want) {
		t.Errorf("files %q, want %q", got, want)
	}
}

// An upload that went to another name because the one it asked for was taken:
// what the client moves next by that name is what it sent, and not the older
// file, until it can know that there are two. For a minute that also goes for
// the user's other connections. A file that is known not to be whole never gets
// another name once the user has sent it again, whoever has listed the
// directory. What the client removes is the file that it names.
func TestMeantFile(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const old, sent = "older", "what the client sent"
	do := func(ss ...step) []step { return ss }
	for name, tt := range map[string]struct {
		older string // what the older file is: "whole", "piece" or "running"
		off   bool   // stat_redirect
		mine  []step // of the session that uploaded
		other []step // of another one of the user, afterwards
		by    string // which one moves or removes the file: "mine" or "other"
		want  string // what is moved
	}{
		"at once":                         {"whole", false, nil, nil, "mine", sent},
		"after a day":                     {"whole", false, do(after(24 * time.Hour)), nil, "mine", sent},
		"without redirects":               {"whole", true, nil, nil, "mine", sent},
		"it listed another directory":     {"whole", false, do(lists("/sub")), nil, "mine", sent},
		"it listed the directory":         {"whole", false, do(lists("/")), nil, "mine", old},
		"it read the older file":          {"whole", false, do(reads("/x")), nil, "mine", old},
		"the other listed just now":       {"whole", false, nil, do(lists("/")), "mine", sent},
		"the other listed a while ago":    {"whole", false, nil, do(lists("/"), after(2*time.Minute)), "mine", old},
		"the other moves":                 {"whole", false, nil, nil, "other", sent},
		"the other, no redirects":         {"whole", true, nil, nil, "other", sent},
		"the other, after a while":        {"whole", false, nil, do(after(2 * time.Minute)), "other", old},
		"the other listed, moves":         {"whole", false, nil, do(lists("/")), "other", old},
		"the other read it, moves":        {"whole", false, nil, do(reads("/x")), "other", old},
		"piece, listed":                   {"piece", false, do(lists("/")), nil, "mine", sent},
		"piece, listed after a day":       {"piece", false, do(after(24*time.Hour), lists("/")), nil, "mine", sent},
		"piece, the other moves":          {"piece", false, nil, nil, "other", sent},
		"piece, the other lists, moves":   {"piece", false, nil, do(lists("/")), "other", sent},
		"piece, the other, no redirects":  {"piece", true, nil, nil, "other", sent},
		"piece, the other, after 2 hours": {"piece", false, nil, do(after(2 * time.Hour)), "other", old},
		"running, listed":                 {"running", false, do(lists("/")), nil, "mine", sent},
		"running, the other moves":        {"running", false, nil, nil, "other", sent},
	} {
		for _, op := range []string{"rename", "posix-rename", "remove"} {
			t.Run(name+", "+op, func(t *testing.T) {
				t.Parallel()
				opts := DefaultMountOptions()
				opts.StatRedirect = !tt.off
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
				tbl := inbox(t, dir, opts)
				s, other, third := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
				switch tt.older {
				case "whole":
					mustWrite(t, filepath.Join(dir, "x"), old)
				case "piece":
					piece(t, third, "/x", old)
				case "running": // for too short a time to have a mark
					h, err := third.OpenWrite("/x", put)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = h.Close(true) })
					if _, err := h.WriteAt([]byte(old), 0); err != nil {
						t.Fatal(err)
					}
				}
				if h, err := upload(t, s, "/x", put, sent); err != nil || h.Path() != "/x (1)" {
					t.Fatalf("upload = %v, %v", h, err)
				}
				for _, f := range tt.mine {
					f(t, s)
				}
				for _, f := range tt.other {
					f(t, other)
				}
				if tt.by == "other" {
					s = other
				}
				if op == "remove" {
					if actual, err := s.RemoveAt("/x"); err != nil || actual != "" {
						t.Fatalf("RemoveAt = %q, %v", actual, err)
					}
					wantFiles(t, dir, map[string]string{"x (1)": sent})
					return
				}
				m, err := s.Move("/x", "/y", op == "posix-rename")
				if err != nil {
					t.Fatal(err)
				}
				if tt.want == old {
					wantFiles(t, dir, map[string]string{"y": old, "x (1)": sent})
					if m.Actual != "" {
						t.Errorf("Actual = %q", m.Actual)
					}
					return
				}
				wantFiles(t, dir, map[string]string{"x": old, "y": sent})
				if m.Actual != "/x (1)" {
					t.Errorf("Actual = %q", m.Actual)
				}
				// From here on the name is the older file's again, for every session.
				for _, s := range []*Session{s, other} {
					if m, err := s.Move("/x", "/z", true); err != nil || m.Actual != "" {
						t.Errorf("the next Move = %+v, %v", m, err)
					}
					if _, err := s.Move("/z", "/x", true); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

// After an upload that failed, a client removes what it left by the name it
// asked for, some without closing the upload first. The older file of that name
// stays, also when nothing is left of the upload, when the client removes twice,
// and when another connection removes, as with rclone.
func TestCleanUpAfterFailure(t *testing.T) {
	t.Parallel()
	const old = "older"
	type failure struct {
		policy ConflictPolicy
		atomic bool
		fail   step
		left   string // the copy that the upload left
		alone  bool   // no other connection cleans up after it
	}
	tooLarge := func(fl OpenFlags, closes bool) step {
		return func(t *testing.T, s *Session) {
			t.Helper()
			h, err := s.OpenWrite("/x", fl)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("more than 8 bytes"), 0); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("write = %v", err)
			}
			if closes {
				_ = h.Close(false)
			} else {
				t.Cleanup(func() { _ = h.Close(true) })
			}
		}
	}
	sizeRefused := func(t *testing.T, s *Session) {
		t.Helper()
		h, err := s.OpenWrite("/x", put)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(true) })
		if err := h.truncate(9); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("truncate = %v", err)
		}
	}
	for name, f := range map[string]failure{
		"in place":                {ConflictRename, false, tooLarge(put, true), "x (1)", false},
		"by its size, not closed": {ConflictRename, false, sizeRefused, "x (1)", false},
		"in place, not closed":    {ConflictRename, false, tooLarge(put, false), "x (1)", false},
		"atomic":                  {ConflictRename, true, tooLarge(put, true), "", false},
		"atomic, not closed":      {ConflictRename, true, tooLarge(put, false), "", false},
		"atomic, overwrite":       {ConflictOverwrite, true, tooLarge(put, true), "", false},
		"version":                 {ConflictVersion, false, tooLarge(put, true), "", false},
		"an I/O error":            {ConflictRename, false, failsMidway, "x (1)", false},
		"a broken session":        {ConflictRename, false, breaksOff, "x (1)", false},
		"before any byte":         {ConflictRename, false, func(t *testing.T, s *Session) { t.Helper(); piece(t, s, "/x", "") }, "", false},
		"by the first write":      {ConflictReject, false, refusedFirst, "", true},
		"by scp's first write":    {ConflictRename, false, tooLarge(winscpResume, true), "x (1)", true},
		"by scp's, not closed":    {ConflictRename, false, tooLarge(winscpResume, false), "x (1)", true},
		"by scp's, not in place":  {ConflictRename, true, tooLarge(winscpResume, true), "", true},
		"by scp's, over the file": {ConflictVersion, false, tooLarge(winscpResume, true), "", true},
	} {
		for who, tt := range map[string]struct {
			steps []step // of the session that removes
			other bool   // than the one that uploaded
			older bool   // it means the older file

			sender, third step // of the one that uploaded, and of a third
		}{
			"at once":                      {},
			"another":                      {other: true},
			"after a listing":              {steps: []step{lists("/")}, older: true},
			"another, after a listing":     {steps: []step{lists("/")}, other: true, older: true},
			"after reading it":             {steps: []step{reads("/x")}, older: true},
			"another, after reading it":    {steps: []step{reads("/x")}, other: true, older: true},
			"another, the first read it":   {sender: reads("/x"), other: true, older: true},
			"a third read it":              {third: reads("/x")},
			"after two minutes":            {steps: []step{after(2 * time.Minute)}, older: true},
			"another, after two minutes":   {steps: []step{after(2 * time.Minute)}, other: true, older: true},
			"after making it a directory":  {steps: []step{makesDir}, older: true},
			"another that went on with it": {steps: []step{goesOn}, other: true},
		} {
			t.Run(name+", "+who, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				opts := DefaultMountOptions()
				opts.OnConflict, opts.AtomicUploads, opts.MaxFileSize = f.policy, f.atomic, 8
				tbl := inbox(t, dir, opts)
				s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
				if _, err := upload(t, other, "/x", put, old); err != nil {
					t.Fatal(err)
				}
				f.fail(t, s)
				if tt.sender != nil {
					tt.sender(t, s)
				}
				if tt.third != nil {
					tt.third(t, as(t, tbl, "alice", "full"))
				}
				if tt.other {
					s = other
				}
				for _, step := range tt.steps {
					step(t, s)
				}
				actual, err := s.RemoveAt("/x")
				switch {
				case who == "after making it a directory":
					if !errors.Is(err, ErrIsDir) {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
				case tt.older, tt.other && f.alone:
					if err != nil || actual != "" {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
					if _, err := os.Lstat(filepath.Join(dir, "x")); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the file that the client named is still there: %v", err)
					}
				default:
					if f.left == "" && !errors.Is(err, ErrAnotherFile) || f.left != "" && (err != nil || actual != "/"+f.left) {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
					if fi, err := s.Stat("/x"); f.left != "" && (err != nil || fi.Size() != int64(len(old))) {
						t.Errorf("Stat after that = %v, %v", fi, err)
					}
					if actual, err := s.RemoveAt("/x"); !errors.Is(err, ErrAnotherFile) || !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the second RemoveAt = %q, %v", actual, err)
					}
					wantFiles(t, dir, map[string]string{"x": old})
					listNames(t, s, "/") // now the client knows which file it is
					if actual, err := s.RemoveAt("/x"); err != nil || actual != "" {
						t.Errorf("RemoveAt after a listing = %q, %v", actual, err)
					}
				}
			})
		}
	}
}

// A client that gives an upload up may remove it without closing it, though
// nothing of it was refused, as rclone before 1.76 does. That goes for its own
// connection only; and what it is sending under the very name comes before what
// another connection failed to send there. An upload that it goes on with, and
// has not sent anything to, is none that it gives up.
func TestCleanUpWhileOpen(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		atomic, free bool // free: no older file has the name
		before       step // what another connection does before it
		other        step // and after it
		fl           OpenFlags
		nothing      bool // is sent
		byOther      bool // the other one removes
		want         map[string]string
		err          error
	}{
		"its copy":                    {want: map[string]string{"x": "older"}},
		"a temporary file":            {atomic: true, want: map[string]string{"x": "older"}, err: ErrAnotherFile},
		"by another connection":       {byOther: true, want: map[string]string{"x (1)": "sent"}},
		"it has the name":             {free: true, want: map[string]string{}},
		"it has the name, one failed": {free: true, other: breaksOff, want: map[string]string{"x (1)": "a piece"}},
		"it has the name since another failed": {
			before: func(t *testing.T, s *Session) {
				t.Helper()
				piece(t, s, "/x", "") // nothing is left of it
				if err := s.views[0].root.Remove("x"); err != nil {
					t.Fatal(err)
				}
			},
			byOther: true, want: map[string]string{"x": "sent"}, err: ErrAnotherFile,
		},
		"it goes on with what another sent": {
			before: func(t *testing.T, s *Session) {
				t.Helper()
				if h, err := upload(t, s, "/x", put, "sent before"); err != nil || h.Path() != "/x (1)" {
					t.Fatalf("upload = %v, %v", h, err)
				}
			},
			fl: reput, nothing: true, want: map[string]string{"x (1)": "sent before"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			opts := DefaultMountOptions()
			opts.AtomicUploads = tt.atomic
			tbl := inbox(t, dir, opts)
			s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
			if !tt.free {
				mustWrite(t, filepath.Join(dir, "x"), "older")
			}
			if tt.before != nil {
				tt.before(t, other)
			}
			if tt.fl == (OpenFlags{}) {
				tt.fl = put
			}
			h, err := s.OpenWrite("/x", tt.fl)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close(true) })
			if !tt.nothing {
				if _, err := h.WriteAt([]byte("sent"), 0); err != nil {
					t.Fatal(err)
				}
			}
			if tt.other != nil {
				tt.other(t, other)
			}
			if tt.byOther {
				s = other
			}
			if _, err := s.RemoveAt("/x"); !errors.Is(err, tt.err) {
				t.Errorf("RemoveAt: %v, want %v", err, tt.err)
			}
			wantFiles(t, dir, tt.want)
		})
	}
}

// An upload whose file the client removed while it was open has failed, also
// when it is closed like a whole one: the next removal cleans up as well.
func TestCleanUpTwiceWhileOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "older")
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	h, err := s.OpenWrite("/x", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("sent"), 0); err != nil {
		t.Fatal(err)
	}
	if actual, err := s.RemoveAt("/x"); err != nil || actual != "/x (1)" {
		t.Errorf("RemoveAt = %q, %v", actual, err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if actual, err := s.RemoveAt("/x"); !errors.Is(err, ErrAnotherFile) {
		t.Errorf("the second RemoveAt = %q, %v", actual, err)
	}
	wantFiles(t, dir, map[string]string{"x": "older"})
}

// What the client saw while the upload was running does not tell it what
// becomes of it: when it removes the name after the failure, it cleans up.
// What it saw after the failure does, also when the CLOSE comes last.
func TestCleanUpSeenBefore(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		byOther bool // another connection of the user has listed the directory
		refused bool // else the connection breaks
		after   bool // the listing came after the refusal
	}{
		"listed, refused":            {false, true, false},
		"listed by another, refused": {true, true, false},
		"listed by another, broken":  {true, false, false},
		"refused, listed":            {false, true, true},
		"refused, listed by another": {true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			opts := DefaultMountOptions()
			opts.MaxFileSize = 8
			tbl := inbox(t, dir, opts)
			s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
			h, err := s.OpenWrite("/x", put)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte("sent"), 0); err != nil {
				t.Fatal(err)
			}
			sees := func() {
				if tt.byOther {
					listNames(t, other, "/")
				} else {
					listNames(t, s, "/")
				}
			}
			if !tt.after {
				sees()
			}
			if tt.refused {
				if _, err := h.WriteAt([]byte(" and more"), 4); !errors.Is(err, ErrTooLarge) {
					t.Fatalf("write = %v", err)
				}
			}
			want, left := "/x (1)", map[string]string{"x": "older"}
			if tt.after {
				sees()
				want, left = "", map[string]string{"x (1)": "sent"}
			}
			if err := h.Close(!tt.refused); err != nil {
				t.Fatal(err)
			}
			if !tt.refused {
				s = other // the client goes on by it
			}
			if actual, err := s.RemoveAt("/x"); err != nil || actual != want {
				t.Errorf("RemoveAt = %q, %v; want %q", actual, err, want)
			}
			wantFiles(t, dir, left)
		})
	}
}

// A client that has ignored a refusal cleans up once it is through with its
// file, however long that took.
func TestCleanUpLongAfterRefusal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "older")
	opts := DefaultMountOptions()
	opts.MaxFileSize = 8
	s := as(t, inbox(t, dir, opts), "alice", "full")
	h, err := s.OpenWrite("/x", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("more than 8 bytes"), 0); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("write = %v", err)
	}
	after(2*time.Minute)(t, s)
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if actual, err := s.RemoveAt("/x"); err != nil || actual != "/x (1)" {
		t.Errorf("RemoveAt = %q, %v", actual, err)
	}
	wantFiles(t, dir, map[string]string{"x": "older"})
}

// A failure of an upload that goes on with an earlier one counts from then on.
func TestCleanUpAfterSecondFailure(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "older")
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	breaksOff(t, s)
	after(50*time.Second)(t, s)
	h, err := s.OpenWrite("/x", reput)
	if err != nil || h.Path() != "/x (1)" {
		t.Fatalf("%v, %v", h, err)
	}
	if _, err := h.WriteAt([]byte(" and more"), h.minOffset); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(true); err != nil {
		t.Fatal(err)
	}
	after(100*time.Second)(t, s)
	if actual, err := s.RemoveAt("/x"); err != nil || actual != "/x (1)" {
		t.Errorf("RemoveAt = %q, %v", actual, err)
	}
	wantFiles(t, dir, map[string]string{"x": "older"})
}

// breaksOff has the connection of an upload to x break.
func breaksOff(t *testing.T, s *Session) {
	t.Helper()
	piece(t, s, "/x", "a piece")
}

// failsMidway has the disk fail an upload to x after 3 bytes.
func failsMidway(t *testing.T, s *Session) {
	t.Helper()
	failing(t, s, "/x")
}

func failing(t *testing.T, s *Session, vp string) {
	t.Helper()
	h, err := s.OpenWrite(vp, put)
	if err != nil {
		t.Fatal(err)
	}
	if err := failWrite(t, h, "broken", 0, 3); err == nil {
		t.Fatal("the write did not fail")
	}
	if err := h.Close(false); err != nil && !errors.Is(err, errWriteFailed) {
		t.Fatal(err)
	}
}

// refusedFirst has the first write of an upload to x refused.
func refusedFirst(t *testing.T, s *Session) {
	t.Helper()
	h, err := s.OpenWrite("/x", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("new"), 0); !errors.Is(err, ErrConflict) {
		t.Errorf("write = %v", err)
	}
	if err := h.Close(false); !errors.Is(err, ErrConflict) {
		t.Errorf("close = %v", err)
	}
}

// makesDir removes x, as another program, and makes a directory of that name.
func makesDir(t *testing.T, s *Session) {
	t.Helper()
	if err := s.views[0].root.Remove("x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir("/x"); err != nil {
		t.Fatal(err)
	}
}

// goesOn opens x to continue it, and finds that it has nothing left to send.
func goesOn(t *testing.T, s *Session) {
	t.Helper()
	h, err := s.OpenWrite("/x", winscpResume)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
}

// Two programs use the same account and the same temporary name: each moves
// and removes its own file.
func TestTwoProgramsOneName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	a, b := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	if h, err := upload(t, b, "/scan.tmp", put, "b's"); err != nil || h.Path() != "/scan.tmp" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	ha, err := a.OpenWrite("/scan.tmp", put)
	if err != nil || ha.Path() != "/scan (1).tmp" {
		t.Fatalf("upload = %v, %v", ha, err)
	}
	if _, err := ha.WriteAt([]byte("a's"), 0); err != nil {
		t.Fatal(err)
	}
	if m, err := b.Move("/scan.tmp", "/scan-b", false); err != nil || m.Actual != "" {
		t.Errorf("b's Move = %+v, %v", m, err)
	}
	// b's next one gets the name while a's upload still runs, and is still
	// being written when a's is moved.
	hb, err := b.OpenWrite("/scan.tmp", put)
	if err != nil || hb.Path() != "/scan.tmp" {
		t.Fatalf("upload = %v, %v", hb, err)
	}
	if _, err := hb.WriteAt([]byte("b's next"), 0); err != nil {
		t.Fatal(err)
	}
	if err := ha.Close(false); err != nil {
		t.Fatal(err)
	}
	if m, err := a.Move("/scan.tmp", "/scan-a", false); err != nil || m.Actual != "/scan (1).tmp" || !m.Uploaded {
		t.Errorf("a's Move = %+v, %v", m, err)
	}
	if _, err := upload(t, a, "/scan.tmp", put, "a's next"); err != nil {
		t.Fatal(err)
	}
	// b's upload runs, so its file is not whole, but it is b's own.
	if m, err := b.Move("/scan.tmp", "/scan-b2", false); err != nil || m.Actual != "" {
		t.Errorf("b's next Move = %+v, %v", m, err)
	}
	if err := hb.Close(false); err != nil {
		t.Fatal(err)
	}
	if actual, err := a.RemoveAt("/scan (1).tmp"); err != nil || actual != "" {
		t.Errorf("RemoveAt = %q, %v", actual, err)
	}
	wantFiles(t, dir, map[string]string{"scan-a": "a's", "scan-b": "b's", "scan-b2": "b's next"})
}

// A program that spreads its work over connections, as rclone does: it
// uploads on one, moves on another, and starts over on a third. Its temporary
// name stays taken by a piece that nobody removes.
func TestMeantAcrossConnections(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	conn := make([]*Session, 3)
	for i := range conn {
		conn[i] = as(t, tbl, "alice", "full")
	}
	piece(t, as(t, tbl, "alice", "full"), "/x.partial", "an old piece")
	want := map[string]string{"x.partial": "an old piece"}
	for i := range 6 {
		up, move := conn[i%3], conn[(i+1)%3]
		data := strconv.Itoa(i)
		if h, err := upload(t, up, "/x.partial", put, data); err != nil || h.Path() != "/x (1).partial" {
			t.Fatalf("upload %d = %v, %v", i, h, err)
		}
		if m, err := move.Move("/x.partial", "/"+data, true); err != nil || m.Actual != "/x (1).partial" || !m.Uploaded {
			t.Errorf("Move %d = %+v, %v", i, m, err)
		}
		want[data] = data
	}
	wantFiles(t, dir, want)

	// The first attempt fails, is removed on another connection, and the
	// file is sent again on that one. The first connection moves it.
	failing(t, conn[0], "/x.partial")
	if actual, err := conn[1].RemoveAt("/x.partial"); err != nil || actual != "/x (1).partial" {
		t.Errorf("RemoveAt = %q, %v", actual, err)
	}
	if _, err := upload(t, conn[1], "/x.partial", put, "again"); err != nil {
		t.Fatal(err)
	}
	if m, err := conn[0].Move("/x.partial", "/y", true); err != nil || m.Actual != "/x (1).partial" {
		t.Errorf("Move = %+v, %v", m, err)
	}
	want["y"] = "again"
	wantFiles(t, dir, want)
}

// Only what is known to be whole gets the final name in place of what the
// client itself sent, or of the piece that it names: no other piece, nothing
// that is still on its way, and, for the connection whose upload failed,
// nothing that was sent before that.
func TestMeantOnlyIfWhole(t *testing.T) {
	t.Parallel()
	needMarks(t)
	whole := func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := upload(t, s, "/x", put, "whole"); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(t *testing.T, s *Session) {
		t.Helper()
		h := killed(t, s, "/x", "on its way")
		t.Cleanup(func() { _ = h.Close(true) })
	}
	for name, tt := range map[string]struct {
		mine, other step // their uploads, one after the other
		otherFirst  bool
		actual      string // what the session of the upload mine moves: "" is x itself
	}{
		"sent again":                {failsMidway, whole, false, "/x (2)"},
		"failed again":              {failsMidway, failsMidway, false, "/x (1)"},
		"broke off again":           {failsMidway, breaksOff, false, "/x (1)"},
		"is being sent again":       {failsMidway, runs, false, "/x (1)"},
		"was sent before":           {failsMidway, whole, true, "/x (2)"},
		"a third one, whole":        {nil, whole, false, "/x (1)"},
		"a third one, broken off":   {nil, breaksOff, false, ""},
		"a third one, on its way":   {nil, runs, false, ""},
		"a third one, nothing sent": {nil, nil, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tbl := inbox(t, dir, DefaultMountOptions())
			piece(t, as(t, tbl, "alice", "full"), "/x", "older")
			s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
			if tt.otherFirst {
				tt.other(t, other)
			}
			if tt.mine != nil {
				tt.mine(t, s)
			}
			if tt.other != nil && !tt.otherFirst {
				tt.other(t, other)
			}
			if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != tt.actual {
				t.Errorf("Move = %+v, %v, want %q", m, err, tt.actual)
			}
		})
	}
}

// Every attempt that breaks off leaves its piece to the ones after it: none
// of them gets the final name, however much later the whole file comes.
func TestPiecesStayPieces(t *testing.T) {
	t.Parallel()
	for _, marks := range []bool{true, false} {
		t.Run(fmt.Sprintf("marks=%v", marks), func(t *testing.T) {
			t.Parallel()
			if marks {
				needMarks(t)
			}
			dir := t.TempDir()
			tbl := inbox(t, dir, DefaultMountOptions())
			want := map[string]string{"x": "whole"}
			for i, name := range []string{"x.tmp", "x (1).tmp"} {
				s := as(t, tbl, "alice", "upload")
				h := piece(t, s, "/x.tmp", strconv.Itoa(i))
				if h.Path() != "/"+name {
					t.Fatalf("attempt %d went to %s", i, h.Path())
				}
				if !marks {
					withoutMark(t, s, name)
				}
				want[name] = strconv.Itoa(i)
			}
			if marks { // gosftpd was restarted, on another day
				tbl = inbox(t, dir, DefaultMountOptions())
				after(24*time.Hour)(t, as(t, tbl, "alice", "upload"))
			}
			s := as(t, tbl, "alice", "upload")
			if h, err := upload(t, s, "/x.tmp", put, "whole"); err != nil || h.Path() != "/x (2).tmp" {
				t.Fatalf("upload = %v, %v", h, err)
			}
			listNames(t, s, "/")
			if m, err := s.Move("/x.tmp", "/x", false); err != nil || m.Actual != "/x (2).tmp" || !m.Uploaded {
				t.Errorf("Move = %+v, %v", m, err)
			}
			wantFiles(t, dir, want)
			// The older piece cannot be continued by its name: that means the
			// newer upload.
			if _, err := s.OpenWrite("/x.tmp", reput); err == nil {
				t.Error("a piece that was sent again is continued")
			}
		})
	}
}

// withoutMark takes the mark off the file at rel, as on a file system that has
// no extended attributes.
func withoutMark(t *testing.T, s *Session, rel string) {
	t.Helper()
	f, err := s.views[0].root.OpenFile(rel, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := removexattr(f, unfinishedAttr); err != nil {
		return // it has none
	}
	s.refreshCreated(s.views[0], rel)
}

// A rename that fails leaves the name standing for what the client sent: many
// clients remove the target, or ask the user, and try again. The target is
// the file that they name, also after an upload to its name (WinSCP removes
// it before it renames NAME.filepart).
func TestMeantAfterFailedRename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x.tmp"), "an old piece")
	mustWrite(t, filepath.Join(dir, "x"), "last week's")
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	for _, name := range []string{"/x", "/x.tmp"} {
		if _, err := upload(t, s, name, put, "whole"); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := s.Move("/x.tmp", "/x", false); !errors.Is(err, ErrExists) {
			t.Fatalf("rename onto a file: %v", err)
		}
	}
	if actual, err := s.RemoveAt("/x"); err != nil || actual != "" {
		t.Fatalf("remove = %q, %v", actual, err)
	}
	if _, err := s.Move("/x.tmp", "/x", false); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, dir, map[string]string{"x": "whole", "x (1)": "whole", "x.tmp": "an old piece"})
	if m, err := s.Move("/x.tmp", "/z", false); err != nil || m.Actual != "" {
		t.Errorf("the old piece: Move = %+v, %v", m, err)
	}
	if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "" {
		t.Errorf("what has the name now: Move = %+v, %v", m, err)
	}
}

// What the client sent is gone, or another file has its name and perhaps its
// inode: the client does not get the older file instead, nor the other one.
func TestMeantFileGone(t *testing.T) {
	t.Parallel()
	for _, another := range []string{"", "bob's", "made", "written over", "over"} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		tbl := inbox(t, dir, DefaultMountOptions())
		s := as(t, tbl, "alice", "full")
		if _, err := upload(t, s, "/x", put, "sent"); err != nil {
			t.Fatal(err)
		}
		sent := filepath.Join(dir, "x (1)")
		fi, err := os.Stat(sent)
		if err != nil {
			t.Fatal(err)
		}
		switch another {
		case "made": // by a program, in its place at once, as long and as old
			tmp := filepath.Join(dir, "tmp")
			mustWrite(t, tmp, another)
			err = cmp.Or(os.Chtimes(tmp, fi.ModTime(), fi.ModTime()), os.Rename(tmp, sent))
		case "written over": // which keeps the inode
			mustWrite(t, sent, another)
			err = os.Chtimes(sent, fi.ModTime(), fi.ModTime())
		case "over": // the same, by as many bytes
			mustWrite(t, sent, another)
			err = os.Chtimes(sent, fi.ModTime(), fi.ModTime().Add(time.Second))
		default:
			err = os.Remove(sent) // a program on the host
		}
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"x": "older"}
		if another == "bob's" {
			if h, err := upload(t, as(t, tbl, "bob", "upload"), "/x", put, another); err != nil || h.Path() != "/x (1)" {
				t.Fatalf("upload = %v, %v", h, err)
			}
		}
		if another != "" {
			want["x (1)"] = another
		}
		if another == "made" || another == "bob's" { // the client sets the times of its upload by the name
			mtime := fi.ModTime().Add(-time.Hour)
			if err := s.Setstat("/x", Attrs{Atime: mtime, Mtime: mtime, HasTimes: true}); err != nil {
				t.Error(err)
			}
		}
		if _, err := s.Move("/x", "/y", true); !errors.Is(err, ErrAnotherFile) || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("rename: %v", err)
		}
		wantFiles(t, dir, want)
	}
}

// The latest upload to a name counts, and one that got the name itself, or
// went on in the file of that name, ends what was noted before.
func TestMeantLatestUpload(t *testing.T) {
	t.Parallel()
	opts := anyFile()
	opts.StatRedirect = false // else the resume continues the copy
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "0")
	s := as(t, inbox(t, dir, opts), "alice", "full")
	for i := range 3 {
		if _, err := upload(t, s, "/x", put, strconv.Itoa(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := s.Move("/x", "/y", true); err != nil || m.Actual != "/x (3)" {
		t.Errorf("after three uploads: %+v, %v", m, err)
	}
	if _, err := upload(t, s, "/x", put, "4"); err != nil { // x (3) again
		t.Fatal(err)
	}
	h, err := s.OpenWrite("/x", reput)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(false); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Move("/x", "/z", true); err != nil || m.Actual != "" {
		t.Errorf("after a resume of the file itself: %+v, %v", m, err)
	}
	if _, err := s.Move("/z", "/x", true); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(t, s, "/x", put, "5"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "x")); err != nil { // another program
		t.Fatal(err)
	}
	if h, err := upload(t, s, "/x", put, "6"); err != nil || h.Path() != "/x" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	if m, err := s.Move("/x", "/w", true); err != nil || m.Actual != "" {
		t.Errorf("after an upload that got the name: %+v, %v", m, err)
	}
}

// on is a step on one of a user's connections.
type on struct {
	conn int
	do   step
}

const c0, c1, c2 = 0, 1, 2 // connections of the user

// play takes the steps on three connections of alice to a mount at dir.
func play(t *testing.T, dir, perm string, opts MountOptions, steps []on) []*Session {
	t.Helper()
	tbl := inbox(t, dir, opts)
	conn := []*Session{as(t, tbl, "alice", perm), as(t, tbl, "alice", perm), as(t, tbl, "alice", perm)}
	for _, step := range steps {
		step.do(t, conn[step.conn])
	}
	return conn
}

// sends uploads data to x.
func sends(data string) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := upload(t, s, "/x", put, data); err != nil {
			t.Fatal(err)
		}
	}
}

// begins starts an upload to x that others may overtake, and ends closes the
// uploads of the session.
func begins(t *testing.T, s *Session) {
	t.Helper()
	killed(t, s, "/x", "began first")
}

func ends(t *testing.T, s *Session) {
	t.Helper()
	for _, hs := range s.writers {
		if err := hs[0].Close(false); err != nil {
			t.Fatal(err)
		}
	}
}

// aborts breaks off the upload that went to x (1).
func aborts(t *testing.T, s *Session) {
	t.Helper()
	if err := s.openWriter("/x (1)").Close(true); err != nil {
		t.Fatal(err)
	}
}

// fails has a write of each upload of the session fail.
func fails(t *testing.T, s *Session) {
	t.Helper()
	for _, hs := range s.writers {
		if err := failWrite(t, hs[0], "broken", 0, 3); err == nil {
			t.Error("the write did not fail")
		}
	}
}

// gone has another program delete files.
func gone(names ...string) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		for _, name := range names {
			if err := s.views[0].root.Remove(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func removes(want error) step {
	return func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := s.RemoveAt("/x"); !errors.Is(err, want) {
			t.Errorf("RemoveAt = %v, want %v", err, want)
		}
	}
}

func setsTimes(t *testing.T, s *Session) {
	t.Helper()
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := s.Setstat("/x", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil {
		t.Error(err)
	}
}

// The user's latest upload or move to a name counts, on whichever connection:
// one that got the name ends what the earlier ones left, and one that did not
// is not hidden by them.
func TestMeantLatestOfAll(t *testing.T) {
	t.Parallel()
	needMarks(t)
	running := func(t *testing.T, s *Session) {
		t.Helper()
		h := killed(t, s, "/x", "on its way")
		t.Cleanup(func() { _ = h.Close(true) })
	}
	moves := func(src, dst string) step {
		return func(t *testing.T, s *Session) {
			t.Helper()
			if err := s.views[0].root.Rename(src, dst); err != nil { // another program
				t.Fatal(err)
			}
		}
	}
	atomic := func(o *MountOptions) { o.AtomicUploads = true }
	goesOnAt := func(name, data string) step { // with an upload that broke off, by its own name
		return func(t *testing.T, s *Session) {
			t.Helper()
			h, err := s.OpenWrite(name, reput)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.WriteAt([]byte(data), h.minOffset); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(false); err != nil {
				t.Fatal(err)
			}
		}
	}
	makesLonger := func(t *testing.T, s *Session) { // goes on with the file, sets its size, and breaks off
		t.Helper()
		h, err := s.OpenWrite("/x", writeOff)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.truncate(9); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(true); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct {
		opts   func(*MountOptions)
		steps  []on
		remove bool // else rename to y
		by     int
		want   map[string]string // "x" is "older" at first
		err    error
	}{
		"sent again after a piece, removed": {
			nil,
			[]on{{c0, breaksOff}, {c0, gone("x")}, {c1, sends("again")}},
			true, c1,
			map[string]string{"x (1)": "a piece"},
			nil,
		},
		"sent again after a piece, removed by a third": {
			nil,
			[]on{{c0, breaksOff}, {c0, gone("x")}, {c1, sends("again")}},
			true, c2,
			map[string]string{"x (1)": "a piece"},
			nil,
		},
		"sent again after nothing was left, removed": {
			atomic,
			[]on{{c0, breaksOff}, {c0, gone("x")}, {c1, sends("again")}},
			true, c1,
			map[string]string{},
			nil,
		},
		"sent again after a failure, renamed by the first": {
			nil,
			[]on{{c0, failsMidway}, {c0, gone("x")}, {c1, sends("again")}},
			false, c0,
			map[string]string{"x (1)": "", "y": "again"},
			nil,
		},
		"sent again after nothing was left, renamed by the first": {
			atomic,
			[]on{{c0, failsMidway}, {c0, gone("x")}, {c1, sends("again")}},
			false, c0,
			map[string]string{"y": "again"},
			nil,
		},
		"sent again after both were taken": {
			nil,
			[]on{{c0, sends("first")}, {c0, gone("x", "x (1)")}, {c1, sends("again")}},
			false, c0,
			map[string]string{"y": "again"},
			nil,
		},
		"sent again after both were taken, hours ago": {
			nil,
			[]on{{c0, sends("first")}, {c0, gone("x", "x (1)")}, {c1, sends("again")}, {c0, after(3 * time.Hour)}},
			false, c0,
			map[string]string{"y": "again"},
			nil,
		},
		"moved there after a piece, removed": {
			nil,
			[]on{{c0, breaksOff}, {c0, gone("x")}, {c1, func(t *testing.T, s *Session) {
				t.Helper()
				if _, err := upload(t, s, "/t", put, "again"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Move("/t", "/x", false); err != nil {
					t.Fatal(err)
				}
			}}},
			true, c1,
			map[string]string{"x (1)": "a piece"},
			nil,
		},
		"the older one went elsewhere, the newer broke off": {
			nil,
			[]on{{c0, sends("monday's")}, {c0, gone("x")}, {c1, breaksOff}},
			false, c2,
			map[string]string{"x (1)": "monday's", "y": "a piece"},
			nil,
		},
		"the older one went elsewhere, the newer runs": {
			nil,
			[]on{{c0, sends("monday's")}, {c0, gone("x")}, {c1, running}},
			false, c2,
			map[string]string{"x (1)": "monday's", "y": "on its way"},
			nil,
		},
		"it broke off again after a whole one": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c0, sends("whole")}, {c0, breaksOff}},
			false, c1,
			map[string]string{"x": "a piece", "x (2)": "a piece", "y": "whole"},
			nil,
		},
		"it is being sent again after a whole one": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c0, sends("whole")}, {c0, running}},
			false, c1,
			map[string]string{"x": "a piece", "x (2)": "on its way", "y": "whole"},
			nil,
		},
		"it ended last, though it began first": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c0, begins}, {c1, sends("whole")}, {c0, ends}},
			false, c2,
			map[string]string{"x": "a piece", "x (2)": "whole", "y": "began first"},
			nil,
		},
		"a second one of its session began later": {
			nil,
			[]on{{c0, begins}, {c0, sends("whole")}, {c0, ends}},
			false, c0,
			map[string]string{"x": "older", "x (2)": "whole", "y": "began first"},
			nil,
		},
		"a piece completed by its own name": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c1, breaksOff}, {c2, goesOnAt("/x (1)", ", and the rest")}},
			false, c2,
			map[string]string{"x": "a piece", "y": "a piece, and the rest"},
			nil,
		},
		"a piece, opened by its own name, nothing sent": {
			nil,
			[]on{{c0, breaksOff}, {c1, goesOnAt("/x (1)", "")}},
			true, c0,
			map[string]string{"x": "older"},
			nil,
		},
		"another failed, removed by one that sent before": {
			nil,
			[]on{{c0, sends("whole")}, {c1, failsMidway}},
			true, c0,
			map[string]string{"x": "older", "x (1)": "whole"},
			nil,
		},
		"a program gave it the name": {
			nil,
			[]on{{c0, sends("sent")}, {c0, moves("x (1)", "x")}},
			false, c0,
			map[string]string{"y": "sent"},
			nil,
		},
		"the older one could not be read": {
			nil,
			[]on{{c0, sends("sent")}, {c0, moves("x", "z")}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				if f, err := s.OpenRead("/x"); err == nil {
					f.Close()
					t.Fatal("it was read")
				}
			}}, {c0, moves("z", "x")}},
			false, c0,
			map[string]string{"x": "older", "y": "sent"},
			nil,
		},
		"continued on another connection": {
			func(o *MountOptions) { o.Resume = ResumeAppendOnly },
			[]on{{c0, sends("sent")}, {c1, func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x (1)", reput)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.WriteAt([]byte(", more"), 4); err != nil {
					t.Fatal(err)
				}
				if err := h.Close(false); err != nil {
					t.Fatal(err)
				}
			}}},
			false, c0,
			map[string]string{"x": "older", "y": "sent, more"},
			nil,
		},
		"made longer on another connection that broke off, removed": {
			nil,
			[]on{{c0, sends("whole")}, {c1, makesLonger}},
			true, c1,
			map[string]string{"x": "older"},
			nil,
		},
		"it failed two minutes ago": {
			nil,
			[]on{{c0, failsMidway}, {c0, after(2 * time.Minute)}},
			false, c0,
			map[string]string{"x (1)": "", "y": "older"},
			nil,
		},
		"another sent its own since": {
			nil,
			[]on{{c0, sends("mine")}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x": "older", "x (2)": "another's", "y": "mine"},
			nil,
		},
		"a piece, and the whole one still runs and was listed": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c0, begins}, {c0, lists("/")}},
			false, c0,
			map[string]string{"x": "a piece", "y": "began first"},
			nil,
		},
		"it failed, another sent its own, and it had nothing left to send": {
			nil,
			[]on{{c0, failsMidway}, {c1, sends("another's")}, {c0, goesOn}},
			true, c0,
			map[string]string{"x": "older", "x (2)": "another's"},
			nil,
		},
		"a piece, and one that began meanwhile still runs, listed": {
			nil,
			[]on{{c0, gone("x")}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				h := killed(t, s, "/x", "a piece")
				begins(t, s)
				if err := h.Close(true); err != nil {
					t.Fatal(err)
				}
			}}, {c0, lists("/")}},
			false, c0,
			map[string]string{"x": "a piece", "y": "began first"},
			nil,
		},
		"another sent it again after a failure, removed": {
			nil,
			[]on{{c0, failsMidway}, {c0, gone("x")}, {c1, sends("again")}},
			true, c0,
			map[string]string{"x (1)": ""},
			nil,
		},
		"another that began before the failure got the name, removed": {
			nil,
			[]on{{c0, gone("x")}, {c1, begins}, {c0, failsMidway}, {c1, ends}},
			true, c0,
			map[string]string{"x": "began first"},
			nil,
		},
		"another got the name while it runs, removed": {
			nil,
			[]on{{c0, begins}, {c0, gone("x")}, {c1, sends("whole")}},
			true, c0,
			map[string]string{"x": "whole"},
			nil,
		},
		"one failed, another runs elsewhere, removed by a third": {
			nil,
			[]on{{c0, failsMidway}, {c1, begins}},
			true, c2,
			map[string]string{"x": "older", "x (2)": "began first"},
			nil,
		},
		"one failed, another runs under the name, removed by a third": {
			nil,
			[]on{{c0, failsMidway}, {c0, gone("x")}, {c1, begins}},
			true, c2,
			map[string]string{"x (1)": ""},
			nil,
		},
		"asked while another sends it again": {
			atomic,
			[]on{{c0, sends("first")}, {c2, begins}, {c1, asks(5)}},
			false, c1,
			map[string]string{"x": "older", "y": "first"},
			nil,
		},
		"asked after another failed, and nothing was left": {
			atomic,
			[]on{{c0, failsMidway}, {c1, asks(5)}},
			false, c1,
			map[string]string{"y": "older"},
			nil,
		},
		"listed before it had a name": {
			atomic,
			[]on{{c0, begins}, {c0, lists("/")}, {c1, lists("/")}, {c0, ends}},
			false, c0,
			map[string]string{"x": "older", "y": "began first"},
			nil,
		},
		"the older one read before it had a name": {
			atomic,
			[]on{{c0, begins}, {c0, reads("/x")}, {c0, ends}},
			false, c0,
			map[string]string{"x": "older", "y": "began first"},
			nil,
		},
		"the older one read by another": {
			nil,
			[]on{{c0, sends("sent")}, {c1, reads("/x")}},
			false, c0,
			map[string]string{"x": "older", "y": "sent"},
			nil,
		},
		"a piece, and the whole one is gone": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c1, sends("whole")}, {c1, gone("x (1)")}},
			false, c2,
			map[string]string{"x": "a piece"},
			ErrAnotherFile,
		},
		"a piece, and the whole one is gone, after a while": {
			nil,
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c1, sends("whole")}, {c1, gone("x (1)")}, {c1, after(2 * time.Minute)}},
			false, c2,
			map[string]string{"y": "a piece"},
			nil,
		},
		"a piece, and a try to go on with it": {
			func(o *MountOptions) { o.StatRedirect, o.Resume = false, ResumeAppendOnly }, // else it goes on with the whole one
			[]on{{c0, gone("x")}, {c0, breaksOff}, {c1, sends("whole")}, {c2, func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x", reput)
				if err != nil || h.Path() != "/x" {
					t.Fatalf("%v, %v", h, err)
				}
				if err := h.Close(true); err != nil {
					t.Fatal(err)
				}
			}}},
			false, c0,
			map[string]string{"x": "a piece", "y": "whole"},
			nil,
		},
		"nothing was left, and a program took the name": {
			nil,
			[]on{{c0, gone("x")}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				piece(t, s, "/x", "")
			}}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				if err := s.views[0].root.WriteFile("x", []byte("a program's"), 0o600); err != nil {
					t.Fatal(err)
				}
			}}},
			true, c1,
			map[string]string{"x": "a program's"},
			ErrAnotherFile,
		},
		"it was refused to go on with what is gone, not closed": {
			atomic,
			[]on{{c0, gone("x")}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x", reput)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = h.Close(true) })
				if err := s.views[0].root.WriteFile("x", []byte("a program's"), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := h.WriteAt([]byte("the rest"), 6); !errors.Is(err, ErrPastEnd) {
					t.Fatalf("write = %v", err)
				}
			}}},
			false, c0,
			map[string]string{"y": "a program's"},
			nil,
		},
		"it got the name, another sent its own since": {
			nil,
			[]on{{c0, gone("x")}, {c0, sends("mine")}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x (1)": "another's", "y": "mine"},
			nil,
		},
		"it got the name, another set its times and sent its own": {
			nil,
			[]on{{c0, gone("x")}, {c0, sends("mine")}, {c1, setsTimes}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x (1)": "another's", "y": "mine"},
			nil,
		},
		"it got the name from a temporary file, another sent its own since": {
			atomic,
			[]on{{c0, gone("x")}, {c0, sends("mine")}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x (1)": "another's", "y": "mine"},
			nil,
		},
		"a program gave it the name, another sent its own since": {
			nil,
			[]on{{c0, sends("mine")}, {c0, moves("x (1)", "x")}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x (1)": "another's", "y": "mine"},
			nil,
		},
		"it had the name, a program put its own there, sent again": {
			nil,
			[]on{{c0, gone("x")}, {c0, sends("mine")}, {c0, moves("x", "taken")}, {c0, makes("x", 3)}, {c1, sends("again")}},
			false, c0,
			map[string]string{"taken": "mine", "x": "\x00\x00\x00", "y": "again"},
			nil,
		},
		"it moved a file there that went elsewhere and is gone, sent again": {
			nil,
			[]on{{c0, func(t *testing.T, s *Session) {
				t.Helper()
				if _, err := upload(t, s, "/t", put, "mine"); err != nil {
					t.Fatal(err)
				}
				if m, err := s.Move("/t", "/x", true); err != nil || m.Final != "/x (1)" {
					t.Fatalf("Move = %+v, %v", m, err)
				}
			}}, {c0, gone("x (1)")}, {c1, sends("again")}},
			false, c0,
			map[string]string{"x": "older", "y": "again"},
			nil,
		},
		"it failed, and so did another, whose file has no mark": {
			nil,
			[]on{{c0, failsMidway}, {c1, breaksOff}, {c1, func(t *testing.T, s *Session) {
				t.Helper()
				nextTick(t, t.TempDir()) // the change does not go unnoticed
				onHost(func(r *os.Root) error {
					f, err := r.OpenFile("x (2)", os.O_WRONLY, 0)
					if err != nil {
						return err
					}
					defer f.Close()
					return removexattr(f, unfinishedAttr)
				})(t, s)
			}}},
			false, c0,
			map[string]string{"x": "older", "x (2)": "a piece", "y": ""},
			nil,
		},
		"it failed, and another had nothing left to send": {
			nil,
			[]on{{c0, failsMidway}, {c1, breaksOff}, {c2, goesOn}},
			false, c0,
			map[string]string{"x": "older", "x (1)": "", "y": "a piece"},
			nil,
		},
		"it failed, and another's was continued and broke off": {
			func(o *MountOptions) { o.Resume = ResumeAppendOnly },
			[]on{{c0, failsMidway}, {c1, sends("another's")}, {c2, func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x (2)", reput)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.WriteAt([]byte(", more"), h.minOffset); err != nil {
					t.Fatal(err)
				}
				if err := h.Close(true); err != nil {
					t.Fatal(err)
				}
			}}},
			false, c0,
			map[string]string{"x": "older", "x (2)": "another's, more", "y": ""},
			nil,
		},
		"still running, and listed by another a while ago": {
			nil,
			[]on{{c0, begins}, {c1, lists("/")}, {c0, after(2 * time.Minute)}},
			false, c0,
			map[string]string{"x": "older", "y": "began first"},
			nil,
		},
		"listed by another before it was sent, a while ago": {
			nil,
			[]on{{c0, sends("first")}, {c1, lists("/")}, {c0, sends("second")}, {c0, after(2 * time.Minute)}},
			false, c0,
			map[string]string{"x": "older", "x (1)": "first", "y": "second"},
			nil,
		},
		"another listed and then read the older one, a while ago": {
			nil,
			[]on{{c0, sends("sent")}, {c1, lists("/")}, {c1, reads("/x")}, {c0, after(2 * time.Minute)}},
			false, c0,
			map[string]string{"x (1)": "sent", "y": "older"},
			nil,
		},
		"runs through a temporary file, listed, removed": {
			atomic,
			[]on{{c0, begins}, {c0, lists("/")}},
			true, c0,
			map[string]string{"x": "older"},
			ErrAnotherFile,
		},
		"the older one read before another upload failed, removed": {
			nil,
			[]on{{c0, sends("first")}, {c0, reads("/x")}, {c0, breaksOff}},
			true, c0,
			map[string]string{"x": "older", "x (1)": "first"},
			nil,
		},
		"it moved a file there, another sent its own since": {
			nil,
			[]on{{c0, gone("x")}, {c0, func(t *testing.T, s *Session) {
				t.Helper()
				if _, err := upload(t, s, "/t", put, "mine"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Move("/t", "/x", false); err != nil {
					t.Fatal(err)
				}
			}}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x (1)": "another's", "y": "mine"},
			nil,
		},
		"it got the name hours before another sent its own": {
			nil,
			[]on{{c0, gone("x")}, {c0, sends("mine")}, {c0, after(2 * time.Hour)}, {c1, sends("another's")}},
			false, c0,
			map[string]string{"x": "mine", "y": "another's"},
			nil,
		},
		"another's upload runs, moved by a third": {
			nil,
			[]on{{c0, sends("sent")}, {c1, begins}},
			false, c2,
			map[string]string{"x": "older", "x (2)": "began first", "y": "sent"},
			nil,
		},
		"another listed before it was sent": {
			nil,
			[]on{{c0, sends("first")}, {c1, lists("/")}, {c0, sends("second")}},
			false, c1,
			map[string]string{"x": "older", "x (1)": "first", "y": "second"},
			nil,
		},
		"a third listed, another moves": {
			nil,
			[]on{{c0, sends("sent")}, {c2, lists("/")}},
			false, c1,
			map[string]string{"x": "older", "y": "sent"},
			nil,
		},
		"both are known, and nothing has the name": {
			nil,
			[]on{{c0, sends("sent")}, {c0, lists("/")}, {c0, gone("x")}},
			false, c0,
			map[string]string{"y": "sent"},
			nil,
		},
		"both are known to another, and nothing has the name": {
			nil,
			[]on{{c0, sends("sent")}, {c1, lists("/")}, {c0, gone("x")}},
			false, c1,
			map[string]string{"x (1)": "sent"},
			fs.ErrNotExist,
		},
		"never closed and removed, sent again, times set by the first": {
			nil,
			[]on{{c0, begins}, {c0, removes(nil)}, {c1, sends("whole")}, {c0, setsTimes}},
			false, c2,
			map[string]string{"x": "older", "y": "whole"},
			nil,
		},
		"another broke off before it sent more": {
			func(o *MountOptions) { o.Resume = ResumeAppendOnly },
			[]on{{c0, sends("sent")}, {c1, func(t *testing.T, s *Session) {
				t.Helper()
				h, err := s.OpenWrite("/x", reput)
				if err != nil || h.Path() != "/x (1)" {
					t.Fatalf("%v, %v", h, err)
				}
				if err := h.Close(true); err != nil {
					t.Fatal(err)
				}
			}}},
			true, c1,
			map[string]string{"x (1)": "sent"},
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			opts := DefaultMountOptions()
			if tt.opts != nil {
				tt.opts(&opts)
			}
			conn := play(t, dir, "full", opts, tt.steps)
			var err error
			if tt.remove {
				_, err = conn[tt.by].RemoveAt("/x")
			} else {
				_, err = conn[tt.by].Move("/x", "/y", false)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("%v, want %v", err, tt.err)
			}
			wantFiles(t, dir, tt.want)
		})
	}
}

// Who asks to remove a name, whether they may or not, gives up what they sent
// there: what is sent again since is what a rename means. When its source
// breaks off, rclone closes the upload like a whole one or, before 1.76, not at
// all. It tries to remove what it sent, sends the file again, and renames it,
// each on any of its connections.
func TestMeantAfterGivenUp(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for name, tt := range map[string]struct {
		perm  string
		steps []on              // then the first connection renames x to y
		want  map[string]string // "x" is "older" at first
	}{
		"cut short, given up, sent again": { // rclone, whose source broke off
			"full",
			[]on{{c0, gone("x")}, {c0, sends("half")}, {c0, removes(nil)}, {c1, sends("whole")}},
			map[string]string{"y": "whole"},
		},
		"cut short, given up in vain, sent again": {
			"upload",
			[]on{{c0, gone("x")}, {c0, sends("half")}, {c0, removes(ErrDenied)}, {c1, sends("whole")}},
			map[string]string{"x": "half", "y": "whole"},
		},
		"cut short, given up in vain on another, sent again": {
			"upload",
			[]on{{c0, gone("x")}, {c0, sends("half")}, {c2, removes(ErrDenied)}, {c1, sends("whole")}},
			map[string]string{"x": "half", "y": "whole"},
		},
		"cut short beside the older, given up in vain, sent again": {
			"upload",
			[]on{{c0, sends("half")}, {c0, removes(ErrDenied)}, {c1, sends("whole")}},
			map[string]string{"x": "older", "x (1)": "half", "y": "whole"},
		},
		"given up in vain, both are known": {
			"upload",
			[]on{{c0, gone("x")}, {c0, sends("half")}, {c0, removes(ErrDenied)}, {c1, sends("whole")}, {c0, lists("/")}},
			map[string]string{"x (1)": "whole", "y": "half"},
		},
		"given up before it was sent": {
			"upload",
			[]on{{c2, sends("first")}, {c0, removes(ErrDenied)}, {c0, sends("mine")}, {c1, sends("another's")}},
			map[string]string{"x": "older", "x (1)": "first", "x (3)": "another's", "y": "mine"},
		},
		"never closed, given up in vain, sent again": { // rclone before 1.76
			"upload",
			[]on{{c0, gone("x")}, {c0, begins}, {c0, removes(ErrDenied)}, {c1, sends("whole")}},
			map[string]string{"x": "began first", "y": "whole"},
		},
		"never closed, given up in vain, sent again itself, listed by another": {
			"upload",
			[]on{
				{c0, gone("x")},
				{c0, begins},
				{c0, removes(ErrDenied)},
				{c0, sends("whole")},
				{c1, lists("/")},
				{c0, after(RedirectTTL + time.Second)},
			},
			map[string]string{"x": "began first", "y": "whole"},
		},
		"never closed, given up in vain, sent and moved, sent again": {
			"upload",
			[]on{
				{c0, gone("x")},
				{c0, begins},
				{c0, removes(ErrDenied)},
				{c0, sends("whole")},
				{c0, movesTo("/z")},
				{c0, sends("another")},
				{c1, lists("/")},
				{c0, after(RedirectTTL + time.Second)},
			},
			map[string]string{"x": "began first", "y": "another", "z": "whole"},
		},
		"never closed, the older one removed on another, sent again": {
			"full",
			[]on{{c0, begins}, {c1, removes(nil)}, {c1, sends("whole")}},
			map[string]string{"x (1)": "began first", "y": "whole"},
		},
		"given up while it ran, ended, sent again": {
			"upload",
			[]on{{c0, begins}, {c1, removes(ErrDenied)}, {c0, ends}, {c1, sends("whole")}},
			map[string]string{"x": "older", "x (1)": "began first", "y": "whole"},
		},
		"given up while it ran, sent again, failed only then": {
			"upload",
			[]on{{c0, begins}, {c1, removes(ErrDenied)}, {c1, sends("whole")}, {c0, fails}},
			map[string]string{"x": "older", "x (1)": "broan first", "y": "whole"},
		},
		"given up though nothing was left, sent again": {
			"full",
			[]on{{c1, failsMidway}, {c1, removes(nil)}, {c0, begins}, {c1, removes(ErrAnotherFile)}, {c2, sends("whole")}, {c0, ends}},
			map[string]string{"x": "older", "x (1)": "began first", "y": "whole"},
		},
		"sent again after a failure, given up in vain": {
			"upload",
			[]on{{c0, failsMidway}, {c1, sends("whole")}, {c1, removes(ErrDenied)}},
			map[string]string{"x": "older", "x (1)": "", "y": "whole"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			conn := play(t, dir, tt.perm, DefaultMountOptions(), tt.steps)
			if _, err := conn[c0].Move("/x", "/y", true); err != nil {
				t.Error(err)
			}
			wantFiles(t, dir, tt.want)
		})
	}
}

// An atomic upload that gets its name is what the client is told of from then
// on, though one that ended before went elsewhere, whichever began first.
func TestAtomicGotTheName(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]bool{"before it": false, "meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := DefaultMountOptions()
			opts.AtomicUploads = true
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			s := as(t, inbox(t, dir, opts), "alice", "full")
			var h *WriteHandle
			begins := func() {
				var err error
				if h, err = s.OpenWrite("/x", put); err != nil {
					t.Fatal(err)
				}
				if _, err := h.WriteAt([]byte("the second"), 0); err != nil {
					t.Fatal(err)
				}
			}
			if meanwhile {
				begins()
			}
			if h, err := upload(t, s, "/x", put, "first"); err != nil || h.Path() != "/x (1)" {
				t.Fatalf("upload = %v, %v", h, err)
			}
			if err := os.Remove(filepath.Join(dir, "x")); err != nil { // another program
				t.Fatal(err)
			}
			if !meanwhile {
				begins()
			}
			if err := h.Close(false); err != nil || h.Path() != "/x" {
				t.Fatalf("Close = %v, at %s", err, h.Path())
			}
			if fi, err := s.Stat("/x"); err != nil || fi.Size() != int64(len("the second")) {
				t.Errorf("Stat = %v, %v", fi, err)
			}
			if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "" {
				t.Errorf("Move = %+v, %v", m, err)
			}
			wantFiles(t, dir, map[string]string{"x (1)": "first", "y": "the second"})
		})
	}
}

// Once the client has given a directory another name, the names in it mean the
// files that are there now, and those of the directory that has its old name,
// also when another program has moved one of the two.
func TestMeantAfterDirectoryMoved(t *testing.T) {
	t.Parallel()
	for name, byProgram := range map[string]string{"both": "", "the old one": "new", "the new one": "live"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "live", "x"), "older")
			mustWrite(t, filepath.Join(dir, "live2", "x"), "older") // stays
			mustWrite(t, filepath.Join(dir, "new", "x"), "new")
			s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
			for _, name := range []string{"/live/x", "/live2/x", "/new/x"} {
				if h, err := upload(t, s, name, put, "sent"); err != nil || h.Path() != name+" (1)" {
					t.Fatalf("upload = %v, %v", h, err)
				}
			}
			for _, r := range [][2]string{{"live", "old"}, {"new", "live"}} {
				var err error
				if r[0] == byProgram {
					err = s.views[0].root.Rename(r[0], r[1])
				} else {
					_, err = s.Move("/"+r[0], "/"+r[1], false)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if fi, err := s.Stat("/live/x"); err != nil || fi.Size() != int64(len("new")) {
				t.Errorf("Stat = %v, %v", fi, err)
			}
			for _, name := range []string{"/live/x", "/old/x"} {
				if m, err := s.Move(name, name+"2", false); err != nil || m.Actual != "" {
					t.Errorf("Move of %s = %+v, %v", name, m, err)
				}
			}
			if m, err := s.Move("/live2/x", "/live2/x2", false); err != nil || m.Actual != "/live2/x (1)" {
				t.Errorf("Move in the directory that stayed = %+v, %v", m, err)
			}
			wantFiles(t, dir, map[string]string{
				"live/x2": "new", "live/x (1)": "sent", "live2/x": "older", "live2/x2": "sent",
				"old/x2": "older", "old/x (1)": "sent",
			})
		})
	}
}

// A client that moves the older file out of the way while its upload to a
// temporary file is under way still means the upload afterwards.
func TestMovedTheOlderMeanwhile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "older")
	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	tbl := inbox(t, dir, opts)
	s := as(t, tbl, "alice", "full")
	h, err := s.OpenWrite("/x", put)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteAt([]byte("sent"), 0); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "" {
		t.Errorf("Move of the older one = %+v, %v", m, err)
	}
	if h, err := upload(t, as(t, tbl, "bob", "upload"), "/x", put, "bob's"); err != nil || h.Path() != "/x" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	if err := h.Close(false); err != nil || h.Path() != "/x (1)" {
		t.Fatalf("Close = %v, at %s", err, h.Path())
	}
	if m, err := s.Move("/x", "/z", false); err != nil || m.Actual != "/x (1)" {
		t.Errorf("Move of the upload = %+v, %v", m, err)
	}
	wantFiles(t, dir, map[string]string{"x": "bob's", "y": "older", "z": "sent"})
}

// Another connection of the user moves the upload by its own name. The name
// that it was sent to means itself then: a connection that lives on for days
// goes on with the next file.
func TestMeantAfterItWasMoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x"), "older")
	tbl := inbox(t, dir, DefaultMountOptions())
	s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	if _, err := upload(t, s, "/x", put, "sent"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Move("/x (1)", "/taken", false); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "x (1)"), "a program's") // it has nothing to do with x
	if fi, err := s.Stat("/x"); err != nil || fi.Size() != int64(len("older")) {
		t.Errorf("Stat = %v, %v", fi, err)
	}
	for _, name := range []string{"x", "x (1)"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil { // by the administrator
			t.Fatal(err)
		}
	}
	if h, err := upload(t, other, "/x", put, "the next"); err != nil || h.Path() != "/x" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	if fi, err := s.Stat("/x"); err != nil || fi.Size() != int64(len("the next")) {
		t.Errorf("Stat = %v, %v", fi, err)
	}
	if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "" {
		t.Errorf("Move = %+v, %v", m, err)
	}
	wantFiles(t, dir, map[string]string{"taken": "sent", "y": "the next"})
}

// A directory that the client makes has the name from then on, and so has
// nothing once the client has removed or moved what was there.
func TestMeantAfterOtherRequests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	mustWrite(t, filepath.Join(dir, "x"), "older")
	if _, err := upload(t, s, "/x", put, "sent"); err != nil {
		t.Fatal(err)
	}
	makesDir(t, s)
	if fi, err := s.Stat("/x"); err != nil || !fi.IsDir() {
		t.Errorf("Stat of the directory = %v, %v", fi, err)
	}
	if m, err := s.Move("/x", "/d", false); err != nil || m.Actual != "" {
		t.Errorf("Move of the directory = %+v, %v", m, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "d")); err != nil || !fi.IsDir() {
		t.Errorf("d: %v, %v", fi, err)
	}
	mustWrite(t, filepath.Join(dir, "x"), "older")
	if h, err := upload(t, s, "/x", put, "sent again"); err != nil || h.Path() != "/x (2)" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	if actual, err := s.RemoveAt("/x"); err != nil || actual != "" {
		t.Fatalf("RemoveAt = %q, %v", actual, err)
	}
	if fi, err := s.Stat("/x"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat of what was removed = %v, %v", fi, err)
	}
	if _, err := s.Move("/x", "/y", false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Move of what was removed: %v", err)
	}
	wantFiles(t, dir, map[string]string{"x (1)": "sent", "x (2)": "sent again"})
}

// A name that the client moved a file from means nothing any more, and one
// that it moved a file to means that file: what it had sent to them before
// went elsewhere.
func TestMeantAfterMove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := as(t, inbox(t, dir, DefaultMountOptions()), "alice", "full")
	mustWrite(t, filepath.Join(dir, "x"), "older")
	if h, err := upload(t, s, "/x", put, "sent to x"); err != nil || h.Path() != "/x (1)" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	listNames(t, s, "/") // so it means the older file by x
	if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "" {
		t.Fatalf("Move of the older file = %+v, %v", m, err)
	}
	if fi, err := s.Stat("/x"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat of the name that it had = %v, %v", fi, err)
	}
	if h, err := upload(t, s, "/y", put, "sent to y"); err != nil || h.Path() != "/y (1)" {
		t.Fatalf("upload = %v, %v", h, err)
	}
	if err := os.Remove(filepath.Join(dir, "y")); err != nil { // another program
		t.Fatal(err)
	}
	if m, err := s.Move("/x (1)", "/y", false); err != nil || m.Final != "/y" {
		t.Fatalf("Move to a name that is free again = %+v, %v", m, err)
	}
	if fi, err := s.Stat("/y"); err != nil || fi.Size() != int64(len("sent to x")) {
		t.Errorf("Stat of what was moved there = %v, %v", fi, err)
	}
	if m, err := s.Move("/y", "/z", false); err != nil || m.Actual != "" {
		t.Errorf("Move of what was moved there = %+v, %v", m, err)
	}
	wantFiles(t, dir, map[string]string{"y (1)": "sent to y", "z": "sent to x"})
}

// A client whose connection broke right before the end finds nothing left to
// send, closes the file and renames it: by that it says that the file is
// whole, and no later upload to its name makes it a piece again.
func TestRenameEndsMark(t *testing.T) {
	t.Parallel()
	needMarks(t)
	dir := t.TempDir()
	tbl := inbox(t, dir, DefaultMountOptions())
	for _, name := range []string{"x", "y"} {
		piece(t, as(t, tbl, "alice", "full"), name+".tmp", "all of "+name)
		s := as(t, tbl, "alice", "full")
		h, err := s.OpenWrite(name+".tmp", winscpResume)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Close(false); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Move(name+".tmp", name, false); err != nil {
			t.Fatal(err)
		}
		if got := markOf(t, filepath.Join(dir, name)); got != (mark{}) {
			t.Errorf("%s is marked as %+v", name, got)
		}
	}
	tbl = inbox(t, dir, DefaultMountOptions()) // after a restart
	s, other := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	if _, err := upload(t, s, "x", put, "newer"); err != nil {
		t.Fatal(err)
	}
	listNames(t, other, "/") // else it means the newer one
	if m, err := other.Move("x", "z", false); err != nil || m.Actual != "" {
		t.Errorf("Move = %+v, %v", m, err)
	}
	// A file that somebody else marked, or is writing, keeps its mark.
	for _, tt := range []struct {
		name string
		do   func(name string)
	}{
		{"b", func(name string) { piece(t, as(t, tbl, "bob", "full"), name, "bob's") }},
		{"r", func(name string) { killed(t, as(t, tbl, "bob", "full"), name, "it runs") }},
		{"m", func(name string) { killed(t, s, name, "it runs here") }},
	} {
		tt.do(tt.name)
		before := markOf(t, filepath.Join(dir, tt.name))
		if _, err := s.Move(tt.name, tt.name+"2", false); err != nil {
			t.Fatal(err)
		}
		if got := markOf(t, filepath.Join(dir, tt.name+"2")); got != before || got.user == "" {
			t.Errorf("%s is marked as %+v, before as %+v", tt.name, got, before)
		}
	}
}

// Atomic uploads get their name when they are closed, and moves when they
// are made: both can go elsewhere.
func TestMeantAtomicAndMoved(t *testing.T) {
	t.Parallel()
	opts := DefaultMountOptions()
	opts.AtomicUploads = true
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "x.tmp"), "an old piece")
	mustWrite(t, filepath.Join(dir, "x"), "last week's")
	s := as(t, inbox(t, dir, opts), "alice", "full")
	if _, err := upload(t, s, "/x.tmp", put, "whole"); err != nil {
		t.Fatal(err)
	}
	m, err := s.Move("/x.tmp", "/x", true)
	if err != nil || m.Actual != "/x (1).tmp" || m.Final != "/x (1)" || !m.Uploaded {
		t.Errorf("Move = %+v, %v", m, err)
	}
	m, err = s.Move("/x", "/y", true)
	if err != nil || m.Actual != "/x (1)" || m.Final != "/y" {
		t.Errorf("the next Move = %+v, %v", m, err)
	}
	wantFiles(t, dir, map[string]string{"x.tmp": "an old piece", "x": "last week's", "y": "whole"})
}

// Times that the user sets on the file, by either name and on any connection,
// do not make it another one.
func TestMeantAfterTimes(t *testing.T) {
	t.Parallel()
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, name := range []string{"/x", "/x (1)"} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		tbl := inbox(t, dir, DefaultMountOptions())
		s, other := as(t, tbl, "alice", "upload"), as(t, tbl, "alice", "upload")
		if _, err := upload(t, s, "/x", put, "sent"); err != nil {
			t.Fatal(err)
		}
		c, err := other.SetstatAt(name, Attrs{Atime: when, Mtime: when, HasTimes: true})
		if err != nil || name == "/x" && c.Actual != "/x (1)" || name != "/x" && c.Actual != "" {
			t.Errorf("SetstatAt(%s) = %+v, %v", name, c, err)
		}
		if m, err := s.Move("/x", "/y", false); err != nil || m.Actual != "/x (1)" {
			t.Errorf("Move = %+v, %v", m, err)
		}
		if fi, err := os.Stat(filepath.Join(dir, "y")); err != nil || !fi.ModTime().Equal(when) {
			t.Errorf("y: %v, %v", fi, err)
		}
	}
}

// A client whose connection broke asks on a new one how much of its file has
// arrived, and is told about the upload that went to another name. When that
// is all, it renames the name; JSch does not even open the file first.
func TestMeantAfterAsking(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const piece, first, old, whole = 7, 11, 5, 5  // the sizes of what breaksOff and begins send, of the older file, and of sends("whole")
	opensOnly := func(t *testing.T, s *Session) { // and its connection breaks
		t.Helper()
		h, err := s.OpenWrite("/x", winscpResume)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Close(true); err != nil {
			t.Error(err)
		}
	}
	goesOnInVain := func(t *testing.T, s *Session) { // without a question
		t.Helper()
		h, err := s.OpenWrite("/x", writeOff)
		if err != nil {
			t.Fatal(err)
		}
		if err := failWrite(t, h, "more", piece, 0); err == nil {
			t.Fatal("the write did not fail")
		}
		if err := h.Close(false); err != nil {
			t.Error(err)
		}
	}
	sendsNothing := func(t *testing.T, s *Session) { // as its connection breaks at once
		t.Helper()
		h, err := s.OpenWrite("/x", put)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Close(true); err != nil {
			t.Error(err)
		}
	}
	cuts := onHost(func(r *os.Root) error { return r.WriteFile("x (1)", []byte("a"), 0o600) })
	getsTheName := onHost(func(r *os.Root) error { return r.Rename("x (1)", "x") })
	for name, tt := range map[string]struct {
		off   bool              // stat_redirect
		steps []on              // then the second connection renames x to y
		want  map[string]string // "x" is "older" at first
		err   error
	}{
		"it broke off":              {false, []on{{c0, breaksOff}, {c1, asks(piece)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"a whole one before it":     {false, []on{{c0, sends("whole")}, {c0, breaksOff}, {c1, asks(piece)}}, map[string]string{"x": "older", "x (1)": "whole", "y": "a piece"}, nil},
		"nobody asked":              {false, []on{{c0, breaksOff}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"another asked":             {false, []on{{c0, breaksOff}, {c2, asks(piece)}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"another found it whole":    {false, []on{{c0, breaksOff}, {c2, asks(piece)}, {c2, opens(winscpResume, nil)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"whole, while another runs": {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, begins}, {c1, opens(winscpResume, nil)}}, map[string]string{"x": "older", "x (2)": "began first", "y": "a piece"}, nil},
		"another broke off":         {false, []on{{c0, breaksOff}, {c2, asks(piece)}, {c2, opensOnly}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"another was refused":       {false, []on{{c0, breaksOff}, {c2, asks(piece)}, {c2, cuts}, {c2, opens(winscpResume, ErrPastEnd)}}, map[string]string{"x (1)": "a", "y": "older"}, nil},
		"another could not go on":   {false, []on{{c0, losesBytes}, {c2, asks(lossySize)}, {c0, aborts}, {c2, opens(writeOff, ErrPastEnd)}}, map[string]string{"x (1)": "data", "y": "older"}, nil},
		"without redirects":         {true, []on{{c0, breaksOff}, {c1, asks(old)}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"it still runs":             {false, []on{{c0, begins}, {c1, asks(first)}}, map[string]string{"x": "older", "y": "began first"}, nil},
		"asked before it ended":     {false, []on{{c0, begins}, {c1, asks(first)}, {c0, aborts}}, map[string]string{"x": "older", "y": "began first"}, nil},
		"hours ago":                 {false, []on{{c0, begins}, {c1, asks(first)}, {c1, after(3 * time.Hour)}}, map[string]string{"x": "older", "y": "began first"}, nil},
		"asked a while ago":         {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"asked again, too late":     {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}, {c1, asks(old)}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"it listed since":           {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, lists("/")}}, map[string]string{"x (1)": "a piece", "y": "older"}, nil},
		"listed by another":         {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, lists("/")}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"whole, a while ago":        {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "whole"}, nil},
		"whole, listed by another":  {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, lists("/")}, {c1, after(2 * time.Minute)}}, map[string]string{"x (1)": "whole", "y": "older"}, nil},
		"whole, sent again":         {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, sends("another")}}, map[string]string{"x": "older", "x (1)": "whole", "y": "another"}, nil},
		"whole, sent again before":  {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, sends("another")}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "x (2)": "another", "y": "whole"}, nil},
		"sent again before":         {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, sends("whole")}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "x (1)": "a piece", "y": "whole"}, nil},
		"sent again in vain":        {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, breaksOff}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "x (2)": "a piece", "y": "a piece"}, nil},
		"sent again, days ago":      {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, sends("whole")}, {c1, after(48 * time.Hour)}}, map[string]string{"x": "older", "x (2)": "whole", "y": "a piece"}, nil},
		"sent again since":          {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, sends("whole")}}, map[string]string{"x": "older", "x (1)": "a piece", "y": "whole"}, nil},
		"asked, then sent again":    {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, sends("whole")}}, map[string]string{"x": "older", "x (1)": "a piece", "y": "whole"}, nil},
		"it is gone":                {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, gone("x (1)")}}, map[string]string{"x": "older"}, ErrAnotherFile},
		"gone, sent again before":   {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, gone("x (1)")}, {c2, sends("another")}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "another"}, nil},
		"it runs, sent again":       {false, []on{{c0, begins}, {c1, asks(first)}, {c2, sends("whole")}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "x (1)": "began first", "y": "whole"}, nil},
		"another got the name":      {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, gone("x")}, {c2, sends("another")}, {c1, after(3 * time.Hour)}}, map[string]string{"x (1)": "a piece", "y": "another"}, nil},
		"whole, another got it":     {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, gone("x")}, {c2, sends("another")}, {c1, after(3 * time.Hour)}}, map[string]string{"x (1)": "whole", "y": "another"}, nil},
		"gone, another got it":      {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, gone("x", "x (1)")}, {c2, sends("another")}, {c1, after(3 * time.Hour)}}, map[string]string{"y": "another"}, nil},
		"another had got it before": {false, []on{{c0, sends("whole")}, {c2, gone("x")}, {c2, sends("another")}, {c0, sends("again")}, {c1, asks(whole)}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "another", "x (1)": "whole", "y": "again"}, nil},
		"then there is none":        {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c2, gone("x")}, {c1, after(2 * time.Minute)}, {c1, findsNone}}, map[string]string{"x (1)": "a piece"}, fs.ErrNotExist},
		"none, then a new one":      {false, []on{{c0, sendsNothing}, {c2, gone("x")}, {c1, findsNone}, {c2, makes("x", 1)}}, map[string]string{"y": "\x00"}, nil},
		"it got the name":           {false, []on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, getsTheName}, {c2, sends("another")}, {c1, after(2 * time.Minute)}}, map[string]string{"x (1)": "another", "y": "whole"}, nil},
		"opened it later":           {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}, {c1, opens(winscpResume, nil)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"found it whole later":      {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}, {c1, opens(winscpResume, nil)}, {c2, asks(piece)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"broke off later":           {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}, {c1, opensOnly}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"set its times later":       {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, after(2 * time.Minute)}, {c1, setsTimes}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"only set its times":        {false, []on{{c0, breaksOff}, {c1, setsTimes}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"only opened it":            {false, []on{{c0, breaksOff}, {c1, opensOnly}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"went on, in vain":          {false, []on{{c0, breaksOff}, {c1, goesOnInVain}, {c1, after(2 * time.Minute)}}, map[string]string{"x": "older", "y": "a piece"}, nil},
		"could not open it":         {false, []on{{c0, begins}, {c1, opens(writeOff, ErrBusy)}, {c0, aborts}, {c1, after(2 * time.Minute)}}, map[string]string{"x (1)": "began first", "y": "older"}, nil},
		"sent it anew, in vain":     {false, []on{{c0, breaksOff}, {c1, failsMidway}, {c1, after(2 * time.Minute)}}, map[string]string{"x (1)": "a piece", "x (2)": "", "y": "older"}, nil},
		"sent its own, moved it":    {false, []on{{c0, breaksOff}, {c1, asks(piece)}, {c1, sends("whole")}, {c1, movesTo("/z")}}, map[string]string{"x (1)": "a piece", "y": "older", "z": "whole"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			opts := DefaultMountOptions()
			opts.StatRedirect = !tt.off
			conn := play(t, dir, "full", opts, tt.steps)
			if _, err := conn[c1].Move("/x", "/y", false); !errors.Is(err, tt.err) {
				t.Errorf("Move = %v, want %v", err, tt.err)
			}
			wantFiles(t, dir, tt.want)
		})
	}
}

// A session that was told about somebody else's file means that one, though the
// user has sent another file that had the name before.
func TestMeantIsAnothers(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for name, last := range map[string][]on{
		"it asked":                        {{c1, asks(3)}},
		"it asked, and had nothing to do": {{c1, asks(3)}, {c1, opens(winscpResume, nil)}},
		"it opened it first":              {{c1, opens(writeOff, nil)}},
	} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		steps := []on{
			{c0, sends("first")},
			{c2, gone("x")},
			{c2, breaksOff},
			{c0, sends("whole")},
			{c2, gone("x")},
			{c2, makes("x", 3)},
			{c1, after(2 * time.Minute)},
		}
		conn := play(t, dir, "full", anyFile(), append(steps, last...))
		if _, err := conn[c1].Move("/x", "/y", false); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		t.Log(name)
		wantFiles(t, dir, map[string]string{"x (1)": "first", "x (2)": "whole", "y": "\x00\x00\x00"})
	}
}

// A client that is told that there is no such file creates it, and may leave it
// empty, as touch and flock do on sshfs. That an upload to the name went
// elsewhere before does not matter.
func TestCreatesWhatIsGone(t *testing.T) {
	t.Parallel()
	needMarks(t)
	for name, tt := range map[string]struct {
		first  []on
		copied string
	}{
		"it sent a copy":         {[]on{{c1, sends("whole")}, {c1, asks(5)}}, "whole"},
		"it was told of a copy":  {[]on{{c0, sends("whole")}, {c1, asks(5)}}, "whole"},
		"it was told of a piece": {[]on{{c0, breaksOff}, {c1, asks(7)}}, "a piece"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "x"), "older")
			play(t, dir, "upload", DefaultMountOptions(), append(tt.first,
				on{c2, gone("x")}, on{c1, after(2 * time.Minute)},
				on{c1, findsNone}, on{c1, opens(winscpResume, nil)}, on{c1, asks(0)}))
			wantFiles(t, dir, map[string]string{"x": "", "x (1)": tt.copied})
		})
	}
}

// Between the question how much of the file has arrived and the OPEN, a client
// may ask its user whether to go on, as WinSCP does, while the stat redirect
// ends. It opens the file with WRITE and CREAT, and goes on with the one whose
// size it was told all the same, unless it has seen both since, or has sent
// something itself. PuTTY and FileZilla open the file with WRITE alone, and ask
// for its size only then. So they go on with the one for which STAT answers
// now, as do clients that open it with APPEND, whatever they were told before.
func TestGoesOnAfterQuestion(t *testing.T) {
	t.Parallel()
	needMarks(t)
	const piece, whole, running = 7, 5, 11 // the sizes of what breaksOff, sends("whole") and begins send
	type file struct{ name, has string }   // its content, if c1 may go on with it; "": it is refused
	older := file{"/x", ""}
	later := on{c1, after(2 * time.Minute)}
	beginsEmpty := func(t *testing.T, s *Session) {
		t.Helper()
		if _, err := s.OpenWrite("/x", put); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct {
		steps []on
		told  file // that c1 means then
		now   file // for which STAT answers
	}{
		"a piece":                       {[]on{{c0, breaksOff}, {c1, asks(piece)}, later}, file{"/x (1)", "a piece"}, older},
		"another has sent it":           {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c2, sends("another")}, later}, file{"/x (1)", "a piece"}, older},
		"another sends it now":          {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c2, sends("another")}}, file{"/x (1)", "a piece"}, file{"/x (2)", "another"}},
		"another has listed":            {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c2, lists("/")}, later}, file{"/x (1)", "a piece"}, older},
		"another has read":              {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c2, reads("/x")}, later}, file{"/x (1)", "a piece"}, older},
		"it has listed":                 {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c1, lists("/")}, later}, older, older},
		"it has read the other":         {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c1, reads("/x")}, later}, older, older},
		"it has sent another":           {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c1, sends("another")}, later}, older, older},
		"it has moved another":          {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c1, sends("another")}, {c1, movesTo("/y")}, later}, older, older},
		"somebody has removed it":       {[]on{{c0, breaksOff}, {c1, asks(piece)}, {c2, gone("x (1)")}, later}, file{"/x (1)", ""}, older},
		"ran, another sends it now":     {[]on{{c0, begins}, {c1, asks(running)}, {c2, sends("another")}, {c0, aborts}}, file{"/x (1)", "began first"}, file{"/x (2)", "another"}},
		"runs, another sends it now":    {[]on{{c0, begins}, {c1, asks(running)}, {c2, sends("another")}}, file{"/x (1)", ""}, file{"/x (2)", "another"}},
		"refused, then broken off":      {[]on{{c0, begins}, {c1, opens(writeOff, ErrBusy)}, {c0, aborts}, {c2, breaksOff}}, file{"/x (2)", "a piece"}, file{"/x (2)", "a piece"}},
		"a whole one":                   {[]on{{c0, sends("whole")}, {c1, asks(whole)}, later}, file{"/x (1)", "whole"}, older},
		"whole, another breaks off now": {[]on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, breaksOff}}, file{"/x (1)", "whole"}, file{"/x (2)", "a piece"}},
		"whole, another has broken off": {[]on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, breaksOff}, later}, file{"/x (1)", "whole"}, older},
		"whole, another got the name":   {[]on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, gone("x")}, {c2, breaksOff}}, file{"/x (1)", "whole"}, file{"/x", "a piece"}},
		"whole, another moved its own":  {[]on{{c0, sends("whole")}, {c1, asks(whole)}, {c2, sends("another")}, {c2, movesTo("/y")}, later}, file{"/x (1)", "whole"}, older},
		"nothing had arrived":           {[]on{{c0, beginsEmpty}, {c1, asks(0)}, {c0, aborts}, later}, older, older},
		"of that name, another is sent": {[]on{{c0, sends("whole")}, {c2, gone("x")}, {c2, breaksOff}, {c1, asks(piece)}, {c0, sends("another")}}, file{"/x", ""}, file{"/x (2)", "another"}},
		"its own whole one":             {[]on{{c1, sends("whole")}, {c1, asks(whole)}, later}, file{"/x (1)", "whole"}, older},
		"its own, another breaks off":   {[]on{{c1, sends("whole")}, {c1, asks(whole)}, {c2, breaksOff}}, file{"/x (1)", "whole"}, file{"/x (2)", "a piece"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			begin := func() (string, *Session) {
				dir := t.TempDir()
				mustWrite(t, filepath.Join(dir, "x"), "older")
				return dir, play(t, dir, "full", DefaultMountOptions(), tt.steps)[c1]
			}
			_, s := begin()
			h, err := s.OpenWrite("/x", winscpResume)
			if err != nil {
				t.Fatal(err)
			}
			if h.Path() != tt.told.name {
				t.Errorf("it opened %s, want %s", h.Path(), tt.told.name)
			}
			if err := h.Close(true); err != nil {
				t.Error(err)
			}

			_, s = begin()
			when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
			if c, err := s.SetstatAt("/x", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil || cmp.Or(c.Actual, "/x") != tt.now.name {
				t.Errorf("SetstatAt = %+v, %v, want %s", c, err, tt.now.name)
			}

			for _, tt := range []struct {
				fl   OpenFlags
				want file
			}{{winscpResume, tt.told}, {writeOff, tt.now}, {reput, tt.now}} {
				dir, s := begin()
				h, err := s.OpenWrite("/x", tt.fl)
				if err == nil {
					_, err = h.WriteAt([]byte(" goes on"), int64(cmp.Or(len(tt.want.has), len("older"))))
					err = errors.Join(err, h.Close(false))
				}
				if tt.want.has == "" {
					if err == nil {
						t.Errorf("%+v: it went on with a file that is another's, busy or gone", tt.fl)
					}
					continue
				}
				if err != nil {
					t.Errorf("%+v: %v", tt.fl, err)
				}
				if got := readFile(t, filepath.Join(dir, tt.want.name)); got != tt.want.has+" goes on" {
					t.Errorf("%+v: %s has %q", tt.fl, tt.want.name, got)
				}
			}
		})
	}
}

// An FSTAT or FSETSTAT on the handle of an upload arrives as one of the name.
// It means the upload, also when another connection has sent something to that
// name since, which everybody else means then.
func TestHandleMeansItsUpload(t *testing.T) {
	t.Parallel()
	when := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	for c, want := range map[int]struct {
		size   int64
		actual string
	}{
		c0: {11, ""},
		c1: {7, "/x (1)"},
	} {
		s := play(t, t.TempDir(), "full", DefaultMountOptions(), []on{{c0, begins}, {c2, sends("another")}})[c]
		asks(want.size)(t, s)
		if c, err := s.SetstatAt("/x", Attrs{Atime: when, Mtime: when, HasTimes: true}); err != nil || c.Actual != want.actual {
			t.Errorf("SetstatAt = %+v, %v, want %q", c, err, want.actual)
		}
	}
}

// What is remembered is bounded: names for a user, and for a name uploads and
// the sessions that have looked at it.
func TestSentBounded(t *testing.T) {
	t.Parallel()
	tbl, _ := permFixture(t, DefaultMountOptions())
	a, b := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	v := a.views[0]
	note := func(s *Session, name string, n int) {
		s.note(v, name, sending{final: fmt.Sprintf("%s (%d)", name, n)})
	}
	for i := range maxSent + 5 {
		note(a, strconv.Itoa(i), 1)
		note(b, strconv.Itoa(i), 2)
	}
	if n := tbl.users["alice"].sent.len(); n != maxSent {
		t.Errorf("%d names, want %d", n, maxSent)
	}
	if sent := a.sentTo(v, "4"); sent != nil {
		t.Errorf("the oldest names were kept: %+v", sent)
	}
	if sent := a.sentTo(v, "5").list; len(sent) != 2 || sent[0].session != a.id || sent[1].session != b.id || sent[1].final != "5 (2)" {
		t.Errorf("a name was lost: %+v", sent)
	}
	// Of one name, the oldest goes that no upload holds.
	open := &WriteHandle{}
	a.note(v, "x", sending{final: "x (0)", open: open})
	for i := range maxSendings + 5 {
		note(a, "x", i+1)
	}
	sent := a.sentTo(v, "x").list
	if len(sent) != maxSendings || sent[0].open != open || sent[1].final != "x (7)" || sent[maxSendings-1].final != fmt.Sprintf("x (%d)", maxSendings+5) {
		t.Errorf("%d uploads of one name: %+v", len(sent), sent)
	}
	for range maxSendings + 5 {
		as(t, tbl, "alice", "full").answered(v, "x", "x", nil) // STAT answered for the file of that name
	}
	if looks := a.sentTo(v, "x").looks; len(looks) != 0 {
		t.Errorf("%d sessions have learned nothing, and are remembered", len(looks))
	}
	for range maxSendings + 5 {
		as(t, tbl, "alice", "full").listed(v, ".")
	}
	if looks := a.sentTo(v, "x").looks; len(looks) != maxSendings {
		t.Errorf("%d sessions are known to have looked", len(looks))
	}
	// With too many users, all that is old goes, but nothing that is open.
	tbl.now = func() time.Time { return time.Now().Add(OwnTTL + time.Minute) }
	tbl.umu.Lock()
	defer tbl.umu.Unlock()
	if tbl.sweep(); len(tbl.users) != 1 || tbl.users["alice"].sent.len() != 1 {
		t.Errorf("%d users have state after the entries expired", len(tbl.users))
	}
}
