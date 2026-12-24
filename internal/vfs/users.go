// SPDX-License-Identifier: Apache-2.0

package vfs

import (
	"cmp"
	"io/fs"
	"os"
	"time"
)

// What the table remembers per user, across all of the user's connections:
// clients such as rclone spread one transfer over several SSH connections
// (upload on one, rename, set the time and check the size on others).
//
//   - owned: regular files the user created, so that uploaders may rename
//     and set times on them with only the write permission (temporary
//     upload names); an entry holds the file's identity and expires
//     OwnTTL after the user last changed the file. It also holds whether
//     the file's last upload was closed with result ok, for the hooks'
//     "uploaded" mark (ADR 0010). While it lasts the user may also
//     continue the file under resume = "own" (ADR 0015); an unfinished
//     upload is marked on disk for longer, see unfinished.go.
//   - redirects: stat_redirect, see Session.Stat.
//   - sent: what the user sent to a name that was taken, see sent.go.
type userState struct {
	owned     recorded[userKey, ownEntry]
	redirects recorded[userKey, redirect]
	sent      recorded[userKey, *sent]
}

// userKey names a path in a mount directory (shared by the table
// generations that use it); rel is the mount-relative host path.
type userKey struct {
	dir *dir
	rel string
}

type ownEntry struct {
	id      fileID
	until   time.Time
	arrived bool // the last upload was closed with result ok; no rename since
	// unfinished: the last upload broke off or was refused, and no rename
	// since. The file's mark says so for longer, where there is one.
	unfinished bool
	// passed: a client that goes on with an upload by this name does not mean
	// the file, and would add the end of another one to it. The user has
	// uploaded to the name again since, and the upload went elsewhere (a copy,
	// a temporary file).
	passed bool
	// whole: an upload to the file ended well, and then the user has renamed
	// it, and so says that it was not cancelled, or has uploaded to its name
	// again, as with passed: nobody may continue it, whatever its name.
	whole bool
	// broken: the file is not what the client sent up to its size, whatever
	// its name: nobody may continue it.
	broken bool
	// session is the one that uploaded or moved the file to its name, and
	// means it by that, see Session.note; 0: the user has given it up since.
	session uint64
}

// redirect points STAT, LSTAT and SETSTAT of a requested path at the name
// an upload or rename actually used. An upload that OpenWrite opened under
// another name holds its entry while it is open: the entry does not
// expire, and the upload's close starts its RedirectTTL.
type redirect struct {
	final string // mount-relative
	until time.Time
	open  *WriteHandle // the upload holding the entry, or nil
}

const (
	// RedirectTTL is how long a stat redirect lasts after the upload ended
	// or the move.
	RedirectTTL = 60 * time.Second
	// OwnTTL is how long a user's own upload keeps its "own" status after
	// the user last changed it.
	OwnTTL = time.Hour

	maxRedirects  = 1024 // per user
	maxOwned      = 4096 // per user
	maxSent       = 4096 // names per user
	maxSendings   = 16   // per name
	maxUserStates = 8192 // users with recorded state
)

// state returns the user's state, creating it; t.umu must be held. It
// returns nil when too many users have state (zero-config accepts any
// name): then nothing is recorded, which only costs convenience.
func (t *Table) state(user string) *userState {
	if st := t.users[user]; st != nil {
		return st
	}
	if len(t.users) >= maxUserStates {
		t.sweep()
		if len(t.users) >= maxUserStates {
			return nil
		}
	}
	st := &userState{
		owned:     newRecorded[userKey, ownEntry](),
		redirects: newRecorded[userKey, redirect](),
		sent:      newRecorded[userKey, *sent](),
	}
	t.users[user] = st
	return st
}

// lookup returns the user's state without creating it; t.umu must be held.
func (t *Table) lookup(user string) *userState { return t.users[user] }

// tidy drops the user's state once it holds nothing; t.umu must be held.
func (t *Table) tidy(user string) {
	if st := t.users[user]; st != nil && st.owned.len() == 0 && st.redirects.len() == 0 && st.sent.len() == 0 {
		delete(t.users, user)
	}
}

// sweep removes expired entries and empty states; t.umu must be held.
func (t *Table) sweep() {
	now := t.now()
	for user, st := range t.users {
		deleteExpired(&st.owned, now, ownUntil)
		deleteExpired(&st.redirects, now, redirUntil)
		deleteExpired(&st.sent, now, sentUntil)
		t.tidy(user)
	}
}

func ownUntil(e ownEntry) (time.Time, bool)   { return e.until, false }
func redirUntil(r redirect) (time.Time, bool) { return r.until, r.open != nil }

// own records that the session's user created the file fi at rel;
// arrived records that its upload was closed with result ok.
func (s *Session) own(v *view, rel string, fi os.FileInfo, arrived bool) {
	s.record(v, rel, ownEntry{id: identify(fi), arrived: arrived, session: s.id}, nil)
}

// record sets the entry of the user's file at rel, for OwnTTL from now; h is
// the upload that ends with it, or nil.
func (s *Session) record(v *view, rel string, e ownEntry, h *WriteHandle) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	now := t.now()
	st := t.state(s.user)
	if st == nil {
		return
	}
	k := userKey{v.m.dir, rel}
	if _, ok := st.owned.get(k); !ok {
		makeRoom(&st.owned, maxOwned, now, ownUntil)
	}
	e.until = now.Add(OwnTTL)
	if h != nil {
		if h.gone.Load() {
			return // e is about the new file
		}
		// Asked for under the lock: passOver tells the upload before it
		// looks for the entry.
		e.passed = h.passed.Load()
		e.broken = h.broken.Load() || h.closeErr != nil
	}
	st.owned.set(k, e)
}

// isCreated reports whether rel is a file this user created and nobody has
// changed since: an upload of the user still open on it, or a recorded file
// whose identity still matches.
func (s *Session) isCreated(v *view, rel string) bool {
	cur, err := v.root.Lstat(rel)
	if err != nil || !cur.Mode().IsRegular() {
		return false
	}
	e, ok := s.entry(v, rel)
	return ok && e.id.matches(cur) || s.uploading(v, cur)
}

// entry returns the entry of the user's file at rel, unless it has expired.
func (s *Session) entry(v *view, rel string) (e ownEntry, ok bool) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		e, ok = st.owned.get(userKey{v.m.dir, rel})
	}
	return e, ok && !t.now().After(e.until)
}

// uploading reports whether an upload of this user to a file of their own
// has cur open. While it does its inode cannot be reused, so the device and
// inode are proof enough; claim notices when it is in the moment after.
func (s *Session) uploading(v *view, cur os.FileInfo) bool {
	t := s.t
	t.wmu.Lock()
	defer t.wmu.Unlock()
	for _, h := range t.writing {
		if h.owned && !h.gone.Load() && h.s.user == s.user && h.v.m.dir == v.m.dir && os.SameFile(h.ino, cur) {
			return true
		}
	}
	return false
}

// whose reports what the file f, open at rel, is to this user: own is
// whether they uploaded it and nobody has changed it since; unfinished is
// whether they may continue it under resume = "own". It may be only a piece
// of the user's file when an upload of theirs left it unfinished, still has
// it open (a connection that broke may take a while to end), or was closed
// within OwnTTL: a cancelled upload looks to a server like one that has
// sent everything.
//
// The table knows more than the mark: a mark may have outlived the end of
// its upload, when the file system took it but not its removal.
func (s *Session) whose(v *view, rel string, f *os.File, fi os.FileInfo) (own, unfinished bool) {
	m, _ := markOn(f)
	if s.uploading(v, fi) {
		return true, true
	}
	return s.left(v, rel, m, fi)
}

// left is whose for a file with the mark m that no upload has open.
func (s *Session) left(v *view, rel string, m mark, fi os.FileInfo) (own, unfinished bool) {
	if e, ok := s.entry(v, rel); ok && e.id.matches(fi) {
		return true, !e.passed && !e.whole && !e.broken
	}
	own = m.user != "" && m.user == s.user && m.fits(fi)
	return own, own && !m.noResume
}

// look is whose for f, which was just opened at rel, together with what f
// is. An upload of the user that ends meanwhile sets its mark too late for
// the look at the marks and is gone when whose looks for open ones, so a
// file that does not seem to be the user's is looked at twice, and again
// while it changes, within reason: anybody may be writing to it.
func (s *Session) look(v *view, rel string, f *os.File) (fi os.FileInfo, own, unfinished bool, err error) {
	for i := range 10 {
		before := fi
		if fi, err = f.Stat(); err != nil {
			return nil, false, false, osError(err)
		}
		if !fi.Mode().IsRegular() {
			return nil, false, false, ErrNotRegular
		}
		if i > 1 && identify(before).matches(fi) {
			break
		}
		if own, unfinished = s.whose(v, rel, f, fi); own {
			break
		}
	}
	return fi, own, unfinished, nil
}

// uploadedAgain notes an upload to the name of the user's file at rel: it
// gives up what is there, so the arrived mark ends (ADR 0010). elsewhere is
// whether the upload writes another file.
func (s *Session) uploadedAgain(v *view, rel string, elsewhere bool) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		k := userKey{v.m.dir, rel}
		if e, ok := st.owned.get(k); ok && (e.arrived || elsewhere) {
			e.arrived, e.passed, e.whole = false, e.passed || elsewhere, e.whole || e.arrived && elsewhere
			st.owned.replace(k, e)
		}
	}
}

// arrived reports whether cur at rel completes an upload of this user: a
// recorded file whose last upload was closed with result ok, unchanged
// since, not renamed since, and with no upload of it open (ADR 0010).
func (s *Session) arrived(v *view, rel string, cur os.FileInfo) bool {
	e, ok := s.entry(v, rel)
	return ok && e.arrived && e.id.matches(cur) && !s.t.writingFile(cur)
}

// moveCreated follows a rename by the user. own is whether the file was the
// user's before (checked by isCreated, with its identity and expiry): only
// then is it the user's under the new name, with its new change time.
// Either way, neither name keeps an earlier entry. A rename clears what the
// entry says about uploads to the name (arrived, unfinished, passed), but not
// that the file is broken, or that it was whole; keep (a change in place, such
// as setting times) keeps all.
// How an upload that still runs ends is recorded under its old name only, so
// under the new one the file counts as broken, until the upload changes it.
func (s *Session) moveCreated(v *view, from, to string, own, keep bool) {
	e := s.takeEntry(v, from, to)
	if !own || e.id.fi == nil {
		return
	}
	if cur, err := v.root.Lstat(to); err == nil && os.SameFile(e.id.fi, cur) {
		broken := e.broken || !keep && s.uploading(v, cur)
		e = ownEntry{arrived: e.arrived, unfinished: e.unfinished, passed: e.passed, whole: e.whole, session: e.session}
		if !keep {
			e = ownEntry{session: s.id, whole: e.whole || e.arrived}
		}
		e.id, e.broken = identify(cur), broken
		s.record(v, to, e, nil)
	}
}

// takeEntry returns the entry of the user's file at from, and removes that at
// from and at to.
func (s *Session) takeEntry(v *view, from, to string) (e ownEntry) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		e, _ = st.owned.get(userKey{v.m.dir, from})
		st.owned.delete(userKey{v.m.dir, from})
		st.owned.delete(userKey{v.m.dir, to})
		t.tidy(s.user)
	}
	return e
}

// refreshCreated re-records rel after a change by its owner.
func (s *Session) refreshCreated(v *view, rel string) { s.moveCreated(v, rel, rel, true, true) }

// closedCreated records the final identity of an upload that was closed (st
// is from before that: a network file system may change the times when it
// writes the file out), and whether it was closed with result ok. The
// handle itself proves that the file is the user's (its entry may have been
// evicted while the upload was open).
func (s *Session) closedCreated(h *WriteHandle, st os.FileInfo, ok bool) {
	if h.id == nil || !os.SameFile(h.id, st) {
		return
	}
	if cur, err := h.v.root.Lstat(h.rel); err == nil && os.SameFile(cur, st) {
		s.record(h.v, h.rel, ownEntry{id: identify(cur), arrived: ok, unfinished: !ok, session: s.id}, h)
	}
}

func (s *Session) forget(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		st.owned.delete(userKey{v.m.dir, rel})
		t.tidy(s.user)
	}
}

// told returns the file for which STAT and SETSTAT of rel answer, and the
// session's upload that writes it, if any. An upload of that name comes first:
// an FSTAT on its handle gets here with its path, and another upload may have
// set a redirect for the name since.
func (s *Session) told(v *view, rel string) (file string, h *WriteHandle) {
	if h = s.openWriter(s.virtual(v, rel)); h != nil {
		return rel, h
	}
	if file = s.shown(v, rel); file != rel {
		h = s.openWriter(s.virtual(v, file))
	}
	return file, h
}

// shown returns the file for which STAT of rel answers now: rel itself or,
// through a stat redirect, the user's upload.
func (s *Session) shown(v *view, rel string) string {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	return cmp.Or(t.redirected(s.user, userKey{v.m.dir, rel}), rel)
}

// answered notes that the session has got an answer by the name rel: the size of
// file, or a handle to go on with it, or that there is none, if file is "". cur
// is the file, for another one can have got the name rel since the user has
// sent something there.
func (s *Session) answered(v *view, rel, file string, cur fs.FileInfo) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		if n, _ := st.sent.get(userKey{v.m.dir, rel}); n != nil {
			e := n.under(file)
			if file == "" || file == rel && e != nil && !e.is(cur) {
				e = nil
			}
			n.answers(s.id, e)
		}
	}
}

// lastTold returns the file with which a client goes on by the name rel when it
// has asked for the size before it opens it: the one about which it got its
// last answer, though the redirect may have ended since, or lead elsewhere.
// WinSCP asks its user in between whether to go on. A session that got no such
// answer, or has sent something to the name itself since, goes on with the file
// for which STAT answers now.
func (s *Session) lastTold(v *view, rel string) string {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	k := userKey{v.m.dir, rel}
	if st := t.lookup(s.user); st != nil {
		if n, _ := st.sent.get(k); n != nil {
			told := n.toldOf(s.id)
			e := n.latest(func(e *sending) bool { return e.began == told })
			own := n.latest(func(e *sending) bool { return e.began > told && e.session == s.id })
			if e != nil && e.final != "" && own == nil {
				return e.final
			}
		}
	}
	return cmp.Or(t.redirected(s.user, k), rel)
}

// redirected returns where the live stat redirect of a user's name leads, or
// ""; t.umu must be held.
func (t *Table) redirected(user string, k userKey) string {
	st := t.lookup(user)
	if st == nil {
		return ""
	}
	r, ok := st.redirects.get(k)
	if ok && r.open == nil && t.now().After(r.until) {
		st.redirects.delete(k)
		t.tidy(user)
		return ""
	}
	return r.final
}

// setRedirect sets the redirect of requested, for RedirectTTL from now or,
// while an upload holds it, until that is closed.
func (s *Session) setRedirect(v *view, requested string, r redirect) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	now := t.now()
	st := t.state(s.user)
	if st == nil {
		return
	}
	k := userKey{v.m.dir, requested}
	if _, ok := st.redirects.get(k); !ok {
		makeRoom(&st.redirects, maxRedirects, now, redirUntil)
	}
	r.until = now.Add(RedirectTTL)
	st.redirects.set(k, r)
}

func (s *Session) clearRedirect(v *view, rel string) {
	t := s.t
	t.umu.Lock()
	defer t.umu.Unlock()
	if st := t.lookup(s.user); st != nil {
		st.redirects.delete(userKey{v.m.dir, rel})
		t.tidy(s.user)
	}
}
