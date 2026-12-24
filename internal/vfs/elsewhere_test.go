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

// wantFiles compares the files below dir with want, by their contents.
func wantFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	if got := contents(t, dir); !maps.Equal(got, want) {
		t.Errorf("files %q, want %q", got, want)
	}
}

// An upload that went to another name because the one it asked for was taken:
// what the client moves next by that name is what it sent, and not the older
// file, until it can know that there are two. A file that is known not to be
// whole never gets another name once the user has sent it again, whoever has
// listed the directory. What the client removes is the file that it names.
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
		"the other moves":                 {"whole", false, nil, nil, "other", old},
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
// asked for. The older file of that name stays, also when nothing is left of
// the upload, and when another connection removes, as with rclone.
func TestCleanUpAfterFailure(t *testing.T) {
	t.Parallel()
	const old = "older"
	type failure struct {
		policy ConflictPolicy
		atomic bool
		fail   func(t *testing.T, s *Session)
		left   string // the copy that the upload left
	}
	tooLarge := func(t *testing.T, s *Session) {
		t.Helper()
		h, err := s.OpenWrite("/x", put)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteAt([]byte("more than 8 bytes"), 0); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("write = %v", err)
		}
		_ = h.Close(false)
	}
	for name, f := range map[string]failure{
		"in place":           {ConflictRename, false, tooLarge, "x (1)"},
		"atomic":             {ConflictRename, true, tooLarge, ""},
		"atomic, overwrite":  {ConflictOverwrite, true, tooLarge, ""},
		"version":            {ConflictVersion, false, tooLarge, ""},
		"an I/O error":       {ConflictRename, false, failsMidway, "x (1)"},
		"a broken session":   {ConflictRename, false, func(t *testing.T, s *Session) { t.Helper(); piece(t, s, "/x", "part") }, "x (1)"},
		"before any byte":    {ConflictRename, false, func(t *testing.T, s *Session) { t.Helper(); piece(t, s, "/x", "") }, ""},
		"by the first write": {ConflictReject, false, refusedFirst, ""},
	} {
		for who, tt := range map[string]struct {
			steps []step // of the session that removes
			other bool   // than the one that uploaded
			older bool   // it means the older file
		}{
			"at once":                      {},
			"another":                      {other: true},
			"after a listing":              {steps: []step{lists("/")}, older: true},
			"another, after a listing":     {steps: []step{lists("/")}, other: true, older: true},
			"after reading it":             {steps: []step{reads("/x")}, older: true},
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
				if tt.other {
					s = other
				}
				for _, f := range tt.steps {
					f(t, s)
				}
				actual, err := s.RemoveAt("/x")
				switch {
				case who == "after making it a directory":
					if !errors.Is(err, ErrIsDir) {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
				case tt.older:
					if err != nil || actual != "" {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
					if _, err := os.Lstat(filepath.Join(dir, "x")); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the file that the client named is still there: %v", err)
					}
				default:
					if f.left == "" && !errors.Is(err, fs.ErrNotExist) || f.left != "" && (err != nil || actual != "/"+f.left) {
						t.Errorf("RemoveAt = %q, %v", actual, err)
					}
					wantFiles(t, dir, map[string]string{"x": old})
				}
			})
		}
	}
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
	if err := h.Close(false); err != nil {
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
	breaksOff := func(t *testing.T, s *Session) { t.Helper(); piece(t, s, "/x", "a piece") }
	fails := func(t *testing.T, s *Session) { t.Helper(); failing(t, s, "/x") }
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
		"sent again":                {fails, whole, false, "/x (2)"},
		"failed again":              {fails, fails, false, "/x (1)"},
		"broke off again":           {fails, breaksOff, false, "/x (1)"},
		"is being sent again":       {fails, runs, false, "/x (1)"},
		"was sent before":           {fails, whole, true, "/x (2)"},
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
	for _, another := range []string{"", "bob's", "a program's"} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "x"), "older")
		tbl := inbox(t, dir, DefaultMountOptions())
		s := as(t, tbl, "alice", "full")
		if _, err := upload(t, s, "/x", put, "sent"); err != nil {
			t.Fatal(err)
		}
		sent := filepath.Join(dir, "x (1)")
		if another == "a program's" { // in its place at once, with the same times
			fi, err := os.Stat(sent)
			if err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(dir, "tmp"), another)
			if err := cmp.Or(os.Chtimes(filepath.Join(dir, "tmp"), fi.ModTime(), fi.ModTime()), os.Rename(filepath.Join(dir, "tmp"), sent)); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(sent); err != nil { // a program on the host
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
		if _, err := s.Move("/x", "/y", true); !errors.Is(err, fs.ErrNotExist) {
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
	if m, err := other.Move("x", "z", false); err != nil || m.Actual != "" {
		t.Errorf("Move = %+v, %v", m, err)
	}
	// A file that somebody else marked, or is writing, keeps its mark.
	for _, tt := range []struct {
		name string
		do   func(name string)
	}{
		{"b", func(name string) { piece(t, as(t, tbl, "bob", "full"), name, "bob's") }},
		{"r", func(name string) { killed(t, as(t, tbl, "alice", "full"), name, "it runs") }},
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

// What is remembered is bounded for a user, not for each of their sessions.
func TestElsewhereBounded(t *testing.T) {
	t.Parallel()
	tbl, _ := permFixture(t, DefaultMountOptions())
	a, b := as(t, tbl, "alice", "full"), as(t, tbl, "alice", "full")
	v := a.views[0]
	note := func(s *Session, i int) { s.wentElsewhere(v, strconv.Itoa(i), fmt.Sprintf("%d (1)", i), nil, nil) }
	for i := range maxRedirects/2 + 5 {
		note(a, i)
		note(b, i)
	}
	if n := tbl.users["alice"].elsewhere.len(); n != maxRedirects {
		t.Errorf("%d entries, want %d", n, maxRedirects)
	}
	if sent, _ := a.sent(v, "4"); len(sent) != 0 {
		t.Error("the oldest entries were kept")
	}
	if sent, _ := a.sent(v, "5"); len(sent) != 2 || !sent[0].mine || sent[1].mine || sent[0].final != "5 (1)" {
		t.Errorf("an entry was lost: %+v", sent)
	}
	// With too many users, all that is old goes.
	tbl.now = func() time.Time { return time.Now().Add(OwnTTL + time.Minute) }
	tbl.umu.Lock()
	defer tbl.umu.Unlock()
	if tbl.sweep(); len(tbl.users) != 0 {
		t.Errorf("%d users have state after the entries expired", len(tbl.users))
	}
}
