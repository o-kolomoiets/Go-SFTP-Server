// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"strings"
	"time"
)

// Event is a line of the audit log (docs/audit-log.md), with the fields
// the GUI shows.
type Event struct {
	Time            time.Time `json:"time"`
	Name            string    `json:"event"`
	ConnID          string    `json:"conn_id"`
	SessionID       string    `json:"session_id"`
	User            string    `json:"user"`
	RemoteAddr      string    `json:"remote_addr"`
	Op              string    `json:"op"`
	Path            string    `json:"path"`
	TargetPath      string    `json:"target_path"`
	FinalPath       string    `json:"final_path"`
	ActualPath      string    `json:"actual_path"` // the file that a request meant, if not Path
	VersionPath     string    `json:"version_path"`
	Mount           string    `json:"mount"`
	Conflict        string    `json:"conflict"`
	Bytes           int64     `json:"bytes"`
	StartOffset     int64     `json:"start_offset"` // of an upload that added to a file
	Result          string    `json:"result"`
	Reason          string    `json:"reason"`
	RestartRequired string    `json:"restart_required"`
	Unavailable     string    `json:"mounts_unavailable"`
	Trigger         string    `json:"trigger"` // of a reload that gosftpd made by itself: disk
	Disconnected    int       `json:"disconnected"`
	Landlock        string    `json:"landlock"`
	Attempts        int       `json:"attempts"`

	// Times is how many events in a row Activity put together in this one.
	Times int `json:"-"`
}

// ReloadResult is a server.reload event.
type ReloadResult struct {
	OK     bool
	Reason string // why it failed: config, mounts, audit_output or internal
	// RestartRequired are the keys that changed but apply only at a
	// restart; under Landlock also a new folder, or upload rights on a
	// read-only one (ADR 0011).
	RestartRequired []string
	// Unavailable are the folders that gosftpd does not share since.
	Unavailable []string
	// Disconnected is how many connections the reload closed: those of
	// the people disabled or removed (disconnect_removed_users).
	Disconnected int
}

func (e Event) reloadResult() ReloadResult {
	return ReloadResult{
		OK: e.Result == "ok", Reason: e.Reason, Disconnected: e.Disconnected,
		RestartRequired: split(e.RestartRequired), Unavailable: split(e.Unavailable),
	}
}

// split returns the names of a comma-separated list.
func split(list string) []string {
	var names []string
	for name := range strings.SplitSeq(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// Follower reads the audit log as it grows.
type Follower struct {
	path    string
	off     int64
	partial []byte
	last    fs.FileInfo
}

// NewFollower follows the audit log at path from its start.
func NewFollower(path string) *Follower { return &Follower{path: path} }

// Offset is how far Poll has read.
func (f *Follower) Offset() int64 { return f.off }

// Position is where the next event begins: Offset less a line still
// being written. A follower moved there with Seek reads every event
// after those Poll returned.
func (f *Follower) Position() int64 { return f.off - int64(len(f.partial)) }

// Last makes Poll read only about the last n bytes of the log: from the
// first line that begins in them. A log that does not exist yet, or is
// shorter, is read from its start.
func (f *Follower) Last(n int64) error {
	f.off, f.partial, f.last = 0, nil, nil
	file, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil {
		return err
	}
	if fi.Size() <= n {
		return nil
	}
	start := fi.Size() - n
	buf := make([]byte, 64*1024)
	m, err := file.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	f.last = fi
	if i := bytes.IndexByte(buf[:m], '\n'); i >= 0 {
		f.off = start + int64(i) + 1
	} else {
		f.off = fi.Size() // no line begins within reach: only what follows
	}
	return nil
}

// Resume makes Poll read from off, the Position of an earlier follower of
// the same file. A log shorter than off, or another file, is read from
// its start, with reset.
func (f *Follower) Resume(off int64) {
	f.off, f.partial, f.last = off, nil, nil
}

// Skip moves to the end of the log without reading it: Poll then returns
// only the events written after. A log that does not exist yet is
// followed from its start.
func (f *Follower) Skip() error {
	fi, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.off, f.partial, f.last = 0, nil, nil
		return nil
	}
	if err != nil {
		return err
	}
	f.off, f.partial, f.last = fi.Size(), nil, fi
	return nil
}

// Poll returns the events written since the last Poll; a line still
// being written waits for the next one. reset is true when the log
// became another file or shorter (truncated, rotated, deleted): the
// events then come from its start, and what was shown before them is
// gone. A log that does not exist yet has no events.
func (f *Follower) Poll() (events []Event, reset bool, err error) {
	file, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		if f.last != nil || f.off > 0 {
			f.off, f.partial, f.last, reset = 0, nil, nil, true
		}
		return nil, reset, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	fi, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if (f.last != nil && !os.SameFile(f.last, fi)) || fi.Size() < f.off {
		f.off, f.partial, reset = 0, nil, true
	}
	f.last = fi
	if fi.Size() == f.off {
		return nil, reset, nil
	}
	if _, err := file.Seek(f.off, io.SeekStart); err != nil {
		return nil, reset, err
	}
	data, err := io.ReadAll(io.LimitReader(file, fi.Size()-f.off))
	if err != nil {
		return nil, reset, err
	}
	f.off += int64(len(data))
	data = append(f.partial, data...)
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		f.partial = data
		return nil, reset, nil
	}
	f.partial = append([]byte(nil), data[end+1:]...)
	for line := range bytes.SplitSeq(data[:end], []byte{'\n'}) {
		var e Event
		if json.Unmarshal(line, &e) == nil && e.Name != "" {
			events = append(events, e)
		}
	}
	return events, reset, nil
}

// Session is a person connected: an SFTP session that has started and
// not ended, or a connection without one, on which they can start another
// at any time.
type Session struct {
	ConnID, SessionID string // SessionID is "" for a connection without one
	User, RemoteAddr  string
	Since             time.Time
	// Without are the folders that gosftpd could not open for the session,
	// though the person may use them. Homeless are those of them that hold a
	// folder of each person's own, but none of this one's.
	Without, Homeless []string
	// Reloads is Activity's when the person signed in: what gosftpd had read
	// by then applies to the connection for as long as it lasts.
	Reloads int
}

// lacks notes that gosftpd could not open the folder named name.
func (s *Session) lacks(name, reason string) {
	s.Without = append(slices.Clip(s.Without), name)
	if reason == "home_missing" || reason == "home_not_dir" {
		s.Homeless = append(slices.Clip(s.Homeless), name)
	}
}

// MaxTransfers is how many transfers Activity keeps.
const MaxTransfers = 2000

// Activity is what the audit log says now: whether gosftpd serves, who
// is connected and the latest transfers.
type Activity struct {
	Running  bool
	Landlock string // server.start's landlock: v2 to v5, off, unavailable, ...
	Sessions map[string]Session
	// conns are the connections open, by ConnID; User is "" before a login.
	conns     map[string]Session
	Transfers []Event // the newest last
	Dropped   bool    // there were more transfers, older ones
	// Pending are the settings that wait for a restart: what the last
	// reload named, also one that gosftpd made by itself.
	Pending []string
	// Unavailable are the folders that gosftpd does not share, by the same
	// reload: whoever connects gets them no more.
	Unavailable []string
	// Reloads counts the reloads that succeeded.
	Reloads int
	// Known are the people of the configuration. Failed logins of others
	// are not listed: anyone who finds the server tries names.
	Known map[string]bool
}

// transferEvents are the events Activity lists: finished transfers and
// changes, and what was refused. It lists the failed logins of people it
// knows too.
var transferEvents = map[string]bool{
	"fs.upload": true, "fs.download": true, "fs.rename": true, "fs.remove": true,
	"fs.mkdir": true, "fs.rmdir": true, "fs.setstat": true, "fs.denied": true,
}

// Apply takes in an event, in the order of the log.
func (a *Activity) Apply(e Event) {
	if a.Sessions == nil {
		a.Sessions, a.conns = map[string]Session{}, map[string]Session{}
	}
	key := e.ConnID + "/" + e.SessionID
	switch {
	case e.Name == "server.start":
		// Only sessions after the last server.start count: a stop that
		// was cut short wrote no session.end.
		a.Running, a.Landlock, a.Pending, a.Unavailable = true, e.Landlock, nil, nil
		clear(a.Sessions)
		clear(a.conns)
	case e.Name == "server.reload":
		if r := e.reloadResult(); r.OK { // else it serves what it did
			a.Pending, a.Unavailable = r.RestartRequired, r.Unavailable
			a.Reloads++
		}
	case e.Name == "server.stop":
		a.Exited()
	case e.Name == "conn.accept":
		a.conns[e.ConnID] = Session{}
	case e.Name == "auth.success":
		// With audit.events set by hand, the log may not tell when the
		// connection ends: then only sessions count.
		if _, ok := a.conns[e.ConnID]; ok {
			a.conns[e.ConnID] = Session{ConnID: e.ConnID, User: e.User, RemoteAddr: e.RemoteAddr, Since: e.Time, Reloads: a.Reloads}
		}
	case e.Name == "session.start":
		s := Session{ConnID: e.ConnID, SessionID: e.SessionID, User: e.User, RemoteAddr: e.RemoteAddr, Since: e.Time, Reloads: a.Reloads}
		if c := a.conns[e.ConnID]; c.User != "" {
			s.Reloads = c.Reloads
		}
		a.Sessions[key] = s
	case e.Name == "session.end":
		delete(a.Sessions, key)
	case e.Name == "conn.close":
		delete(a.conns, e.ConnID)
		for k, s := range a.Sessions {
			if s.ConnID == e.ConnID {
				delete(a.Sessions, k)
			}
		}
	case e.Name == "auth.failure":
		// With no attempt, whoever it was left before they tried.
		if !a.Known[e.User] || e.Attempts == 0 {
			return
		}
		// Programs try again and again: one entry for a series from one
		// address, so that it does not push the transfers out.
		if n := len(a.Transfers); n > 0 && sameLogin(a.Transfers[n-1], e) {
			e.Times = max(a.Transfers[n-1].Times, 1) + 1
			a.Transfers[n-1] = e
			return
		}
		a.list(e)
	case transferEvents[e.Name]:
		// Without an op it is about the folder itself.
		if s, ok := a.Sessions[key]; ok && e.Name == "fs.denied" && e.Op == "" && e.Mount != "" {
			s.lacks(e.Mount, e.Reason)
			a.Sessions[key] = s
			if c := a.conns[e.ConnID]; c.User != "" && !slices.Contains(c.Without, e.Mount) {
				c.lacks(e.Mount, e.Reason)
				a.conns[e.ConnID] = c
			}
		}
		a.list(e)
	}
}

// list adds e to the transfers, which keep the newest.
func (a *Activity) list(e Event) {
	a.Transfers = append(a.Transfers, e)
	if n := len(a.Transfers) - MaxTransfers; n > 0 {
		a.Transfers, a.Dropped = a.Transfers[n:], true
	}
}

// sameLogin reports whether two events are failed logins of one person
// from one address for one reason.
func sameLogin(x, y Event) bool {
	return x.Name == y.Name && x.User == y.User && x.Reason == y.Reason && x.RemoteHost() == y.RemoteHost()
}

// RemoteHost is the address of the one who connected, without the port.
func (e Event) RemoteHost() string {
	if host, _, err := net.SplitHostPort(e.RemoteAddr); err == nil {
		return host
	}
	return e.RemoteAddr
}

// Clear forgets the transfers so far.
func (a *Activity) Clear() { a.Transfers, a.Dropped = nil, false }

// Exited is gosftpd's exit: nobody is connected any more, also after a
// stop that wrote neither session.end nor server.stop (Stop now, or a
// stop after the GUI died).
func (a *Activity) Exited() {
	a.Running, a.Pending, a.Unavailable = false, nil, nil
	clear(a.Sessions)
	clear(a.conns)
}

// Reset forgets the transfers: the log became another file or shorter, and
// Poll reads it again from its start. The rest stays, such as who is
// connected: that log does not tell of what came before.
func (a *Activity) Reset() { a.Clear() }

// Connected returns the sessions, and the connections of people that have
// none, the oldest first.
func (a *Activity) Connected() []Session {
	out := make([]Session, 0, len(a.Sessions))
	busy := map[string]bool{}
	for _, s := range a.Sessions {
		out = append(out, s)
		busy[s.ConnID] = true
	}
	for id, c := range a.conns {
		if c.User != "" && !busy[id] {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(x, y Session) int {
		if c := x.Since.Compare(y.Since); c != 0 {
			return c
		}
		return strings.Compare(x.ConnID+x.SessionID, y.ConnID+y.SessionID)
	})
	return out
}
