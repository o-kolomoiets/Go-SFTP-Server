// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// SFTP has no way to tell a client that its file went to another name because
// the one it asked for was taken. The client goes on to rename the name it
// asked for, or to remove it after a failure, and means the file it sent (ADR
// 0017). So the table remembers what a user sent to a name, as long as the
// name alone does not say it.

// sent is what a user sent to one name.
type sent struct {
	dir   string     // the name's directory
	list  []*sending // in the order in which it began or, once it has, ended
	looks []look     // what the user's sessions have seen, the latest last

	// gave is the place in the order of the last request to remove the name,
	// see givesUp; 0: there was none.
	gave uint64
}

// look is what a session has seen of a name: places in the order in which
// things happen, see tick; 0: it has not.
type look struct {
	session uint64
	listed  uint64 // it listed the directory last
	read    uint64 // it read the file of that name last
	told    uint64 // the upload about which it got its last answer by the name, by where that began; 0: it was about another file, or the session has listed, read or moved something since
}

// sending is an upload or a move of a user to a name. It counts as long as its
// session lasts, for the user's other sessions for OwnTTL, and after a failure
// for RedirectTTL.
type sending struct {
	session uint64       // that sent it
	final   string       // mount-relative: where it went; "": nothing is there, or not yet (a temporary file)
	file    fs.FileInfo  // the file there, to tell it from another that gets the name later
	open    *WriteHandle // the upload, until it is closed
	ended   time.Time    // when it ended, or first failed

	failed bool // the upload broke off, or something of it was refused or failed
	alone  bool // a failure concerns only this session: see decide
	goesOn bool // it went on with an upload that had nothing left to send

	// Places in the order of all that happens, see tick; 0: it has not.
	began uint64
	shown uint64 // clients see what became of it: before that, its file is a temporary one
	over  uint64 // it ended, or first failed
}

// sessions numbers the sessions of the process.
var sessions atomic.Uint64

// tick returns the next place in the order in which things happen, which times
// do not tell when they are equal; t.umu must be held.
func (t *Table) tick() uint64 {
	t.order++
	return t.order
}

// sentUntil says when an entry expires, see recorded.
func sentUntil(n *sent) (time.Time, bool) {
	var last time.Time
	for _, e := range n.list {
		if e.open != nil {
			return time.Time{}, true
		}
		if e.ended.After(last) {
			last = e.ended
		}
	}
	return last.Add(OwnTTL), false
}

// tells reports whether n says more than the name does, which is enough once
// all that was sent got it.
func (n *sent) tells(name string) bool {
	return slices.ContainsFunc(n.list, func(e *sending) bool { return e.final != name || e.open != nil })
}

// without removes the entries for which f holds, and reports whether what is
// left tells anything.
func (n *sent) without(name string, f func(*sending) bool) bool {
	n.list = slices.DeleteFunc(n.list, f)
	return n.tells(name)
}

// look returns what n says of the session's looks. Beyond maxSendings it drops
// the session that has not looked for the longest time.
func (n *sent) look(session uint64) *look {
	l := look{session: session}
	if i := slices.IndexFunc(n.looks, func(l look) bool { return l.session == session }); i >= 0 {
		l = n.looks[i]
		n.looks = slices.Delete(n.looks, i, i+1)
	} else if len(n.looks) >= maxSendings {
		n.looks = slices.Delete(n.looks, 0, 1)
	}
	n.looks = append(n.looks, l)
	return &n.looks[len(n.looks)-1]
}

// add adds e, and drops the oldest entry beyond maxSendings that no upload
// holds.
func (n *sent) add(e *sending) {
	if len(n.list) >= maxSendings {
		if i := slices.IndexFunc(n.list, func(e *sending) bool { return e.open == nil }); i >= 0 {
			n.list = slices.Delete(n.list, i, i+1)
		}
	}
	n.list = append(n.list, e)
}

// under returns the last of what was sent that went to file, or nil.
func (n *sent) under(file string) *sending {
	return n.latest(func(e *sending) bool { return e.final == file })
}

// answers notes that the session has got an answer by the name about e or, if
// that is nil, about another file or none.
func (n *sent) answers(session uint64, e *sending) {
	var told uint64
	if e != nil {
		told = e.began
	}
	if told != 0 || n.toldOf(session) != 0 {
		n.look(session).told = told
	}
}

// toldOf returns look.told of the session.
func (n *sent) toldOf(session uint64) uint64 {
	for _, l := range n.looks {
		if l.session == session {
			return l.told
		}
	}
	return 0
}

func (n *sent) drop(e *sending) {
	n.list = slices.DeleteFunc(n.list, func(o *sending) bool { return o == e })
}

// ends notes that e has ended or failed, unless it had failed before.
func (t *Table) ends(n *sent, e *sending, failed bool) {
	if e.failed {
		return
	}
	e.failed, e.ended, e.over = failed, t.now(), t.tick()
	if e.shown == 0 {
		e.shown = e.over
	}
	n.drop(e)
	n.list = append(n.list, e)
}

// of returns the entry of the upload h, or nil.
func (n *sent) of(h *WriteHandle) *sending {
	for _, e := range n.list {
		if e.open == h {
			return e
		}
	}
	return nil
}

// lasts reports whether e still counts for the session that it is of (mine),
// or for another one of the user.
func (e *sending) lasts(now time.Time, mine bool) bool {
	if e.failed {
		return !now.After(e.ended.Add(RedirectTTL))
	}
	return mine || e.open != nil || !now.After(e.ended.Add(OwnTTL))
}

// known reports whether the client of a session may know that what e sent is
// there beside the file that has the name, and means what it says when it moves
// one. A listing on another connection counts only once the client that sent
// the file has had time to rename it: a program that transfers files in the
// background shows the directory meanwhile. It does not count when e broke off:
// that long after it, only a client that has come back to finish the upload,
// and was told about it, can mean e.
func (n *sent) known(e *sending, session uint64, now time.Time) bool {
	return e.shown != 0 && slices.ContainsFunc(n.looks, func(l look) bool {
		if l.session == session {
			return max(l.listed, l.read) > e.shown
		}
		return !e.failed && l.listed > e.shown && e.open == nil && now.After(e.ended.Add(RedirectTTL))
	})
}

// cleansUp reports whether the client of a session can be cleaning up after e
// when it removes the name: the upload failed, or its session gives it up, as
// rclone does without closing it before 1.76. Once the client may know both
// files, it means what it says; what it saw before the failure does not count.
func (n *sent) cleansUp(e *sending, session uint64, now time.Time) bool {
	mine := e.session == session
	if !e.failed {
		return mine && e.open != nil && !n.known(e, session, now)
	}
	return e.lasts(now, mine) && !slices.ContainsFunc(n.looks, func(l look) bool {
		return l.listed > e.over || l.read > e.over && (l.session == e.session || l.session == session)
	})
}

// gaveUp reports whether the user has given e up: asked to remove the name
// since e began.
func (n *sent) gaveUp(e *sending) bool { return e.began < n.gave }

// idle reports whether e went on with a file, and nothing was sent: that is
// not what the client removes.
func (e *sending) idle() bool { return e.goesOn || e.open != nil && e.open.untouched() }

// is reports whether cur is the file that was sent. When that was deleted, a
// new one can get its inode number, but hardly its size and the time of its
// last change as well.
func (e *sending) is(cur fs.FileInfo) bool {
	return e.file != nil && os.SameFile(e.file, cur) &&
		(e.open != nil || e.file.Size() == cur.Size() && e.file.ModTime().Equal(cur.ModTime()))
}

// at reports whether the file at rel is the one that was sent.
func (e *sending) at(v *view, rel string) bool {
	cur, err := v.root.Lstat(rel)
	return err == nil && e.is(cur)
}

// there reports whether the file is still where it went.
func (e *sending) there(v *view) bool { return e.final != "" && e.at(v, e.final) }

// note adds e to what the user sent to asked. One that has ended and got the
// name matters only once there is another that did not: until then, only the
// record of the user's files says which session sent it.
func (s *Session) note(v *view, asked string, e sending) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	k := userKey{v.m.dir, asked}
	var n *sent
	if st := t.lookup(s.user); st != nil {
		n, _ = st.sent.get(k)
	}
	if n == nil && e.final == asked && e.open == nil {
		return
	}
	st := t.state(s.user)
	if st == nil {
		return
	}
	now := t.now()
	if n == nil {
		makeRoom(&st.sent, maxSent, now, sentUntil)
		n = &sent{dir: filepath.Dir(asked)}
		if o, ok := st.owned.get(k); ok && !now.After(o.until) {
			at := t.tick()
			n.add(&sending{session: o.session, final: asked, file: o.id.fi, ended: o.until.Add(-OwnTTL), began: at, shown: at, over: at})
		}
	}
	e.session, e.began, e.ended = s.id, t.tick(), now
	if e.final != "" {
		e.shown = e.began
	}
	if e.open == nil {
		e.shown, e.over = e.began, e.began
	}
	n.add(&e)
	st.sent.set(k, n)
}

// wentThere notes that what the client sent, or moved, to asked got the name.
func (s *Session) wentThere(v *view, asked string, e sending) {
	s.clearRedirect(v, asked)
	s.note(v, asked, e)
}

// wentElsewhere notes that what the client sent, or moved, to asked is at final,
// which e says, or will be there.
func (s *Session) wentElsewhere(v *view, asked, final string, e sending) {
	s.note(v, asked, e)
	if v.opts().StatRedirect {
		s.setRedirect(v, asked, redirect{final: final, open: e.open})
	}
}

// goesOn notes that the client opened asked to go on with an upload that went
// to final, as a stat redirect told it, and had nothing left to send: by asked
// it means that file now, whichever session sent it.
func (s *Session) goesOn(v *view, asked, final string) {
	if file, err := v.root.Lstat(final); err == nil {
		s.wentElsewhere(v, asked, final, sending{final: final, file: file, goesOn: true})
	}
}

// uploadFails notes that a request of the upload h was refused or failed: the
// client may clean up without closing the handle.
func (s *Session) uploadFails(h *WriteHandle) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	if n, _ := st.sent.get(userKey{h.v.m.dir, h.requested}); n != nil {
		if e := n.of(h); e != nil {
			t.ends(n, e, true)
		}
	}
}

// uploadEnds completes what was noted when the upload h began, and starts the
// RedirectTTL of its stat redirect. finished is whether the upload ended well,
// removed whether nothing is left of it.
func (s *Session) uploadEnds(h *WriteHandle, finished, removed bool) {
	if h.requested == "" {
		return // it was refused before that
	}
	var file fs.FileInfo
	if !removed {
		if cur, err := h.v.root.Lstat(h.rel); err == nil && os.SameFile(cur, h.ino) {
			file = cur
		}
	}
	if h.inPlace && file != nil {
		s.changed(h.v, h.ino, file, finished && (h.written.Load() > 0 || h.changed.Load()))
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
	n, _ := st.sent.get(k)
	if n == nil {
		return
	}
	e := n.of(h)
	if e == nil {
		return // the user has moved the file
	}
	if e.goesOn = h.untouched(); e.goesOn && !finished {
		n.drop(e) // the file is what it was
	} else {
		if t.ends(n, e, !finished); file != nil || removed {
			e.ended = now // a client that ignored a refusal cleans up now, unless it has before
		}
		if e.open, e.file, e.final = nil, file, h.rel; removed {
			e.final = ""
		}
	}
	if st.sent.set(k, n); !n.tells(k.rel) {
		st.sent.delete(k)
		t.tidy(s.user)
	}
}

// changed notes that the user has changed a file, or its times: it is still the
// one that was sent, if it was before. whole is whether an upload that went on
// with it ended well.
func (s *Session) changed(v *view, before, after fs.FileInfo, whole bool) {
	s.eachSent(func(k userKey, n *sent) {
		if k.dir != v.m.dir {
			return
		}
		for _, e := range n.list {
			if e.is(before) {
				e.file, e.failed = after, e.failed && !whole
			}
		}
	})
}

// eachSent calls f for what the user sent to every name that says less.
func (s *Session) eachSent(f func(userKey, *sent)) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	for e := st.sent.head; e != nil; {
		next := e.next
		f(e.k, e.v)
		e = next
	}
}

// movedAway notes that the user has moved the file at rel, by the name asked:
// nothing that was sent there is left to move, and the names it was sent to
// mean themselves again, for every session of the user.
func (s *Session) movedAway(v *view, asked, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	st.sent.deleteFunc(func(k userKey, n *sent) bool {
		return k.dir == v.m.dir && !n.without(k.rel, func(e *sending) bool { return e.final == rel })
	})
	st.redirects.deleteFunc(func(k userKey, r redirect) bool { return k.dir == v.m.dir && r.final == rel })
	s.usedUp(v, asked)
}

// usedUp notes that the client has moved or removed what it meant by asked, so
// that it means the file of that name from now on; t.umu must be held.
func (s *Session) usedUp(v *view, asked string) {
	st := s.t.lookup(s.user)
	if st == nil {
		return
	}
	k := userKey{v.m.dir, asked}
	st.redirects.delete(k)
	if n, _ := st.sent.get(k); n != nil {
		if n.without(asked, func(e *sending) bool { return e.session == s.id && !e.nameless() }) {
			n.answers(s.id, nil)
		} else {
			st.sent.delete(k)
		}
	}
	s.t.tidy(s.user)
}

// nameless reports whether e is an upload to a temporary file that still runs:
// no request can be about that.
func (e *sending) nameless() bool { return e.shown == 0 }

// givesUp notes that the client asks to remove the name, whether it may or
// not: a program that finds its upload wrong does that before it sends the
// file again. What was sent there may look well, for a program whose source
// ended too early closes its upload like any other, and it may stay, for the
// client may not delete it, or deletes the older file instead.
func (s *Session) givesUp(v *view, asked string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	k := userKey{v.m.dir, asked}
	if n, _ := st.sent.get(k); n != nil {
		n.gave = t.tick()
	}
	if e, ok := st.owned.get(k); ok {
		e.session = 0
		st.owned.replace(k, e)
	}
}

// hasRemoved notes that the client has removed the file at rel, which it meant
// by asked. If that was what is left of an upload, the upload has failed, and
// is still noted: a client that cleans up twice does not mean the older file
// the second time either.
func (s *Session) hasRemoved(v *view, asked, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if rel == asked || st == nil {
		s.usedUp(v, asked)
		return
	}
	k := userKey{v.m.dir, asked}
	if n, _ := st.sent.get(k); n != nil {
		for _, e := range slices.Clone(n.list) {
			if e.final == rel {
				t.ends(n, e, true)
			}
		}
	}
	if r, ok := st.redirects.get(k); ok && r.final == rel {
		st.redirects.delete(k)
	}
}

// movedDir notes that the user has moved a directory from or to rel: the names
// below it mean themselves.
func (s *Session) movedDir(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	below := func(k userKey) bool {
		return k.dir == v.m.dir && strings.HasPrefix(k.rel, rel+string(filepath.Separator))
	}
	st.sent.deleteFunc(func(k userKey, _ *sent) bool { return below(k) })
	st.redirects.deleteFunc(func(k userKey, _ redirect) bool { return below(k) })
	t.tidy(s.user)
}

// listed notes that the client lists the directory dir.
func (s *Session) listed(v *view, dir string) {
	s.eachSent(func(k userKey, n *sent) {
		if k.dir == v.m.dir && n.dir == dir {
			l := n.look(s.id)
			l.listed, l.told = s.t.tick(), 0
		}
	})
}

// hasRead notes that the client reads the file at rel: it is told about that
// file from now on.
func (s *Session) hasRead(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return
	}
	k := userKey{v.m.dir, rel}
	st.redirects.delete(k)
	if n, _ := st.sent.get(k); n != nil {
		l := n.look(s.id)
		l.read, l.told = t.tick(), 0
	}
	t.tidy(s.user)
}

// sentTo returns a copy of what the user sent to rel, or nil.
func (s *Session) sentTo(v *view, rel string) *sent {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	st := t.lookup(s.user)
	if st == nil {
		return nil
	}
	n, _ := st.sent.get(userKey{v.m.dir, rel})
	if n == nil {
		return nil
	}
	c := &sent{dir: n.dir, list: make([]*sending, len(n.list)), looks: slices.Clone(n.looks), gave: n.gave}
	for i, e := range n.list {
		e := *e
		c.list[i] = &e
	}
	return c
}

// latest returns the last of what was sent for which f holds, or nil.
func (n *sent) latest(f func(*sending) bool) *sending {
	for _, e := range slices.Backward(n.list) {
		if f(e) {
			return e
		}
	}
	return nil
}

// whole reports whether e, which was sent to rel, is all that its client has to
// send, as far as the session can know: it ended well, and nobody has begun to
// go on with the file. An upload of the session itself may still run. One that
// got the name itself counts as long as it has it.
func (s *Session) whole(v *view, e *sending, rel string) bool {
	mine := e.session == s.id
	switch {
	case e.failed, e.final != rel && !e.lasts(s.t.now(), mine), !e.there(v):
		return false
	case e.open != nil:
		return mine
	}
	return e.goesOn || !s.unfinishedAt(v, e.final)
}

// meant returns which of what the user sent to rel the session means by that
// name, or nil: the last that it sent itself or, once that has failed, was
// given up or is gone, what was sent again since. own reports that it has sent
// something. For a session that has not, the name stands for the user's last
// upload to it as long as for STAT: rclone uploads on one connection and moves
// on another. One that the session was told about when it asked counts longer,
// also if it has failed or still runs: when a client finds its file at the full
// size on a new connection, it has nothing to send, and JSch does not even open
// the file. That ends once the user has sent another one that got the name, or
// a whole one while this one is not whole or gone.
func (s *Session) meant(v *view, n *sent, rel string) (e *sending, own bool) {
	now := s.t.now()
	if e = n.latest(func(e *sending) bool { return e.session == s.id && !e.nameless() }); e != nil {
		var since uint64
		if e.failed || !e.there(v) && !e.at(v, rel) {
			since = e.over
		}
		if n.gaveUp(e) && (since == 0 || since > n.gave) {
			since = n.gave
		}
		if since != 0 {
			if again := n.latest(func(e *sending) bool { return e.began > since && s.whole(v, e, rel) }); again != nil {
				return again, true
			}
		}
		if e.lasts(now, true) {
			return e, true
		}
	}
	told := n.toldOf(s.id)
	e = n.latest(func(e *sending) bool {
		return e.began == told || (e.final == rel || e.open == nil && !e.failed) && !now.After(e.ended.Add(RedirectTTL))
	})
	if e != nil && e.began == told {
		part := e.failed || e.open != nil || !e.there(v) && !e.at(v, rel)
		again := n.latest(func(o *sending) bool {
			return (part && o.over > told || o.final == rel && o.began > told) && s.whole(v, o, rel)
		})
		e = cmp.Or(again, e)
	}
	return e, false
}

// moves returns the file that the client means by rel when it moves it. After
// an upload to rel that went to another name that is the upload, see meant, not
// the file whose name was taken: WinSCP and many scripts upload under a
// temporary name and rename it, and would give the final name to the older
// file. If the upload is gone, so is what the client means. A client that may
// know both files means the one it names, if there is one.
//
// A file that is known not to be whole is never meant when the user has sent
// a whole one since, whichever of the user's sessions did, and whoever has
// listed the directory.
func (s *Session) moves(v *view, rel string) (string, error) {
	n := s.sentTo(v, rel)
	if n == nil {
		return rel, nil
	}
	if e, own := s.meant(v, n, rel); e != nil && e.final != rel {
		_, err := v.root.Lstat(rel)
		free := own && errors.Is(err, fs.ErrNotExist)
		switch known := n.known(e, s.id, s.t.now()); {
		case (!known || free) && e.there(v):
			return e.final, nil
		case !known && e.at(v, rel):
			return rel, nil // a program gave it the name
		case !known:
			return "", v.isAnother(rel)
		}
	}
	if h := s.openWriter(s.virtual(v, rel)); h != nil {
		if e := n.of(h); e != nil && !n.gaveUp(e) {
			return rel, nil // it is still sending it
		}
	}
	if !s.unfinishedAt(v, rel) {
		return rel, nil
	}
	piece := n.under(rel)
	since := n.latest(func(e *sending) bool {
		return (piece == nil || e.over == 0 || e.over > piece.began) && s.whole(v, e, rel)
	})
	if since != nil {
		return since.final, nil
	}
	return rel, nil
}

// removes returns the file that the client means by rel when it removes it:
// the file of that name, unless its last upload to rel went elsewhere and has
// just failed, or still runs. Then the client cleans up, and means what is
// left of the upload, which may be nothing. If not the session's own, it can be
// the user's last one: rclone cleans up on any connection.
func (s *Session) removes(v *view, rel string) (string, error) {
	n := s.sentTo(v, rel)
	if n == nil {
		return rel, nil
	}
	now := s.t.now()
	mine := n.latest(func(e *sending) bool { return e.session == s.id && !e.idle() })
	last := n.latest(func(e *sending) bool {
		return !e.idle() && (e.over != 0 || e.final == rel) && (e.session == s.id || !e.failed || !e.alone)
	})
	again := n.latest(func(e *sending) bool { return e.final == rel && e.open == nil && !e.failed })
	nothing := false
	for _, e := range []*sending{mine, last} {
		switch {
		case e == nil || !n.cleansUp(e, s.id, now):
		case e.final == rel, again != nil && e.over != 0 && again.began > e.over: // sent again since, it got the name
			return rel, nil
		case e.there(v):
			return e.final, nil
		default:
			nothing = true
		}
	}
	if nothing {
		return "", v.isAnother(rel)
	}
	return rel, nil
}

// isAnother returns why nothing is done with rel when that means a file that
// is gone.
func (v *view) isAnother(rel string) error {
	if _, err := v.root.Lstat(rel); err != nil {
		return osError(err)
	}
	return ErrAnotherFile
}
