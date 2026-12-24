// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"
)

// elsewhere says where an upload or a move of a session went when the name it
// asked for was taken. SFTP has no way to tell the client: it goes on to
// rename the name it asked for, or to remove it after a failure, and means the
// file it sent (ADR 0017). It counts as long as the session lasts, for the
// user's other sessions for OwnTTL, and after a failure for RedirectTTL.
type elsewhere struct {
	final  string       // mount-relative; "": nothing is left of an upload that failed
	file   fs.FileInfo  // the file there, to tell it from another that gets the name later
	open   *WriteHandle // the upload, while it runs
	ended  time.Time    // when it ended, or the file was moved
	failed bool         // the upload broke off or was refused
	seen   bool         // the session has listed the directory since, or read the older file: it may know both
	listed bool         // another connection of the user has listed the directory since
}

// elsewhereKey is the name that was asked for and the session that did.
type elsewhereKey struct {
	userKey
	session uint64
}

// sessions numbers the sessions of the process.
var sessions atomic.Uint64

func elsewhereUntil(e elsewhere) (time.Time, bool) { return e.ended.Add(OwnTTL), e.open != nil }

// lasts reports whether e still counts for the session that it is of (mine),
// or for another one of the user.
func (e *elsewhere) lasts(now time.Time, mine bool) bool {
	if e.failed {
		return !now.After(e.ended.Add(RedirectTTL))
	}
	return mine || e.open != nil || !now.After(e.ended.Add(OwnTTL))
}

// known reports whether the client may know both files, and means what it
// says. A listing on another connection counts only once the client that sent
// the file has had time to rename it: a program that transfers files in the
// background shows the directory meanwhile.
func (e *elsewhere) known(now time.Time) bool {
	return e.seen || e.listed && e.open == nil && now.After(e.ended.Add(RedirectTTL))
}

// there reports whether the file is still where it went. When it was deleted,
// a new file can get both its name and its inode number, but not the time of
// its last change.
func (e *elsewhere) there(v *view) bool {
	if e.final == "" || e.file == nil {
		return false
	}
	cur, err := v.root.Lstat(e.final)
	return err == nil && os.SameFile(e.file, cur) && (e.open != nil || e.file.ModTime().Equal(cur.ModTime()))
}

// wentElsewhere notes that what the client sent, or moved, to asked is the
// file at final. open is the upload that is still running, or nil.
func (s *Session) wentElsewhere(v *view, asked, final string, file fs.FileInfo, open *WriteHandle) {
	s.note(v, asked, elsewhere{final: final, file: file, open: open})
	if v.opts().StatRedirect {
		s.setRedirect(v, asked, redirect{final: final, open: open})
	}
}

// sentNothing notes that an upload to asked failed and left nothing.
func (s *Session) sentNothing(v *view, asked string) { s.note(v, asked, elsewhere{failed: true}) }

func (s *Session) note(v *view, asked string, e elsewhere) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.state(s.user)
	if st == nil {
		return
	}
	e.ended = t.now()
	k := elsewhereKey{userKey{v.m.dir, asked}, s.id}
	if _, ok := st.elsewhere.get(k); !ok {
		makeRoom(&st.elsewhere, maxRedirects, e.ended, elsewhereUntil)
	}
	st.elsewhere.set(k, e)
}

// wentThere notes that by rel the client means the file of that name again:
// what it sent there got the name, or it has moved or removed the file.
func (s *Session) wentThere(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		k := userKey{v.m.dir, rel}
		st.redirects.delete(k)
		st.elsewhere.delete(elsewhereKey{k, s.id})
		t.tidy(s.user)
	}
}

// closedElsewhere completes what was noted when the upload h began, if that is
// still about h, and starts the RedirectTTL of its stat redirect. finished is
// whether the upload ended well, removed whether its file is gone.
func (s *Session) closedElsewhere(h *WriteHandle, finished, removed bool) {
	if h.requested == "" {
		return
	}
	var file fs.FileInfo
	if !removed {
		if cur, err := h.v.root.Lstat(h.rel); err == nil && os.SameFile(cur, h.ino) {
			file = cur
		}
	}
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	now, k := t.now(), userKey{h.v.m.dir, h.requested}
	if r, ok := st.redirects.get(k); ok && r.open == h {
		r.open, r.until = nil, now.Add(RedirectTTL)
		st.redirects.set(k, r)
	}
	if e, ok := st.elsewhere.get(elsewhereKey{k, s.id}); ok && e.open == h {
		e.open, e.ended, e.file, e.failed = nil, now, file, !finished
		st.elsewhere.set(elsewhereKey{k, s.id}, e)
	}
}

// goesOn notes that the client opened asked to go on with an upload that went
// to final, as a stat redirect told it, and had nothing left to send: by asked
// it means that file now, whichever session sent it.
func (s *Session) goesOn(v *view, asked, final string) {
	if file, err := v.root.Lstat(final); err == nil {
		s.note(v, asked, elsewhere{final: final, file: file})
	}
}

// touched notes that the user set the times of the file at rel.
func (s *Session) touched(v *view, rel string) {
	file, err := v.root.Lstat(rel)
	if err != nil {
		return
	}
	s.eachElsewhere(func(k elsewhereKey, e *elsewhere) {
		if k.dir == v.m.dir && e.final == rel && e.file != nil && os.SameFile(e.file, file) {
			e.file = file
		}
	})
}

// movedAway notes that the user has moved the file at rel: nothing that was
// sent there is left to move, and the names it was sent to mean themselves
// again, for every session of the user.
func (s *Session) movedAway(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	for e := st.elsewhere.head; e != nil; {
		next := e.next
		if e.k.dir == v.m.dir && e.v.final == rel {
			st.elsewhere.delete(e.k)
		}
		e = next
	}
	for e := st.redirects.head; e != nil; {
		next := e.next
		if e.k.dir == v.m.dir && e.v.final == rel {
			st.redirects.delete(e.k)
		}
		e = next
	}
	t.tidy(s.user)
}

// listed notes that the client lists the directory dir.
func (s *Session) listed(v *view, dir string) {
	s.eachElsewhere(func(k elsewhereKey, e *elsewhere) {
		switch {
		case k.dir != v.m.dir || filepath.Dir(k.rel) != dir:
		case k.session == s.id:
			e.seen = true
		default:
			e.listed = true
		}
	})
}

// hasRead notes that the client reads the file at rel: it is told about that
// file from now on.
func (s *Session) hasRead(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		k := userKey{v.m.dir, rel}
		st.redirects.delete(k)
		if e := st.elsewhere.m[elsewhereKey{k, s.id}]; e != nil {
			e.v.seen = true
		}
		t.tidy(s.user)
	}
}

// eachElsewhere calls f for what is noted of the user's sessions, the latest
// first.
func (s *Session) eachElsewhere(f func(elsewhereKey, *elsewhere)) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		for e := st.elsewhere.tail; e != nil; e = e.prev {
			f(e.k, &e.v)
		}
	}
}

// sentFile is what is noted of an upload or a move of the user to a name.
type sentFile struct {
	elsewhere
	mine bool // of this session
}

// whole reports whether the file is there and nothing is known to be missing.
// The user's other sessions may still be writing theirs.
func (e *sentFile) whole(v *view) bool {
	return !e.failed && (e.mine || e.open == nil) && e.there(v)
}

// sent returns what is noted of uploads and moves of the user to rel: that of
// this session first, then that of the others, the latest first, and newer is
// how many of the others are later than this session's.
func (s *Session) sent(v *view, rel string) (sent []sentFile, newer int) {
	now := s.t.now()
	s.eachElsewhere(func(k elsewhereKey, e *elsewhere) {
		mine := k.session == s.id
		switch {
		case k.userKey != (userKey{v.m.dir, rel}) || !e.lasts(now, mine):
		case mine:
			newer = len(sent)
			sent = slices.Insert(sent, 0, sentFile{*e, true})
		default:
			sent = append(sent, sentFile{*e, false})
		}
	})
	return sent, newer
}

// moves returns the file that the client means by rel when it moves it. After
// an upload of the session to rel that went to another name that is the
// upload, not the file whose name was taken: WinSCP and many scripts upload
// under a temporary name and rename it, and would give the final name to the
// older file. If the upload is gone, so is what the client means. A client
// that may know both files means the one it names.
//
// A file that is known not to be whole is never meant when the user has sent
// it again since, whichever of the user's sessions did (rclone uploads on one
// connection and moves on another), and whoever has listed the directory.
func (s *Session) moves(v *view, rel string) (string, error) {
	sent, newer := s.sent(v, rel)
	if len(sent) == 0 {
		return rel, nil
	}
	if mine := sent[0]; mine.mine && !mine.known(s.t.now()) {
		if mine.failed {
			// The client was told, so another connection has sent it again.
			for _, e := range sent[1 : 1+newer] {
				if e.whole(v) {
					return e.final, nil
				}
			}
		}
		if !mine.there(v) {
			return "", fs.ErrNotExist
		}
		return mine.final, nil
	}
	if s.openWriter(s.virtual(v, rel)) != nil || !s.unfinishedAt(v, rel) {
		return rel, nil
	}
	for _, e := range sent {
		if e.whole(v) {
			return e.final, nil
		}
	}
	return rel, nil
}

// removes returns the file that the client means by rel when it removes it:
// the file of that name, unless an upload to rel that went elsewhere has just
// failed. Then the client cleans up, and means what is left of the upload,
// which may be nothing. A client that may know both files means the one it
// names, whichever connection it learned it on.
func (s *Session) removes(v *view, rel string) (string, error) {
	sent, _ := s.sent(v, rel)
	if len(sent) == 0 || sent[0].seen || sent[0].listed {
		return rel, nil
	}
	last := sent[0]
	failed := last.failed || slices.ContainsFunc(sent[1:], func(e sentFile) bool {
		return e.failed && e.final == last.final && e.there(v) // see goesOn
	})
	switch {
	case !failed:
		return rel, nil
	case !last.there(v):
		return "", fs.ErrNotExist
	}
	return last.final, nil
}
