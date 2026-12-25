// SPDX-License-Identifier: Apache-2.0

//go:build unix

package app

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// The activity view (M5b-05, ADR 0013 "Activity"): what the audit log
// says, read from where Clear activity left it, and the warnings of the
// operational log in plain words.

// Entry is a finished transfer or change of the audit log, as the
// activity view lists it.
type Entry struct {
	Time   time.Time
	User   string
	What   string // what happened, in plain words
	Folder string // the shared folder it was in, "" for a failed login
	File   string // the path the person saw; for a rename, from → to; for a failed login, the address it came from
	Bytes  int64  // uploads and downloads
	Failed bool   // a refusal, or a result other than ok
	Times  int    // how many failed logins in a row it stands for
}

// Describe puts an audit event of a transfer or change in plain words.
func Describe(e supervisor.Event) Entry {
	en := Entry{Time: e.Time, User: e.User, Folder: e.Mount, File: e.Path, Times: max(e.Times, 1)}
	switch e.Name {
	case "auth.failure":
		why, ok := loginReasons[e.Reason]
		if !ok {
			why = plainReason(e.Reason)
		}
		en.What, en.File, en.Failed = "Could not sign in: "+why, "from "+e.RemoteHost(), true
		if en.Times > 1 {
			en.What += fmt.Sprintf(" (%d times)", en.Times)
		}
	case "fs.upload":
		en.Bytes = e.Bytes
		if e.FinalPath != "" {
			en.File = e.FinalPath
		}
		switch {
		case e.Conflict == "renamed":
			en.What = "Uploaded under another name: " + e.Path + " existed"
		case e.Conflict == "overwritten":
			en.What = "Uploaded, replacing the file"
		case e.Conflict == "versioned":
			en.What = "Uploaded, the old file kept as a version"
		case e.StartOffset > 0:
			// The rest of an upload that broke off, or not: a program may
			// add to any file. The event does not tell which.
			en.What = "Uploaded, added to the end of the file"
		default:
			en.What = "Uploaded"
		}
	case "fs.download":
		en.What, en.Bytes = "Downloaded", e.Bytes
	case "fs.rename":
		to := e.FinalPath
		if to == "" {
			to = e.TargetPath
		}
		en.What, en.File = "Renamed", cmp.Or(e.ActualPath, e.Path)+" → "+to
	case "fs.remove":
		en.What, en.File = "Deleted", cmp.Or(e.ActualPath, e.Path)
	case "fs.mkdir":
		en.What = "Created a folder"
	case "fs.rmdir":
		en.What = "Removed a folder"
	case "fs.setstat":
		en.What = "Changed times or permissions"
	case "fs.denied":
		en.What, en.Failed = "Refused", true
		if verb, ok := opVerbs[strings.TrimPrefix(e.Op, "fs.")]; ok {
			en.What = "Refused to " + verb
		} else if e.Op != "" {
			en.What += " (" + e.Op + ")"
		}
		if e.Reason != "" {
			en.What += ": " + plainReason(e.Reason)
		}
	default:
		en.What = e.Name
	}
	switch {
	case e.Result == "" || e.Result == "ok" || en.Failed:
	case e.Name == "fs.upload":
		en.What, en.Failed = failedUpload(e), true
	default:
		noun, ok := failedNouns[e.Name]
		if !ok {
			noun = e.Name
		}
		en.What, en.Failed = noun+" failed: "+plainResult(e.Result), true
	}
	return en
}

// failedUpload says how an upload failed, and that what arrived of it may
// be in the folder, under the file's own name. Only "may": an upload that
// would have become a new version leaves the file as it was, which the
// event does not tell.
func failedUpload(e supervisor.Event) string {
	what := "Upload failed"
	switch e.Result {
	case "aborted":
		what = "Upload cut off"
	case "denied":
		what = "Upload refused"
	}
	// Opening a file to replace it empties it.
	if e.Bytes == 0 && e.Conflict != "overwritten" {
		return what + ": nothing arrived"
	}
	return what + ": the file may be incomplete"
}

// failedNouns name an operation that failed.
var failedNouns = map[string]string{
	"fs.download": "Download", "fs.rename": "Rename", "fs.remove": "Delete", "fs.mkdir": "Creating a folder",
	"fs.rmdir": "Removing a folder", "fs.setstat": "Changing times or permissions",
}

// plainResult says a result other than ok in plain words.
func plainResult(r string) string {
	switch r {
	case "aborted":
		return "cut off before the end"
	case "denied":
		return "refused"
	case "error":
		return "an error"
	}
	return strings.ReplaceAll(r, "_", " ")
}

// plainReason says why gosftpd refused something (fs.denied's reason).
func plainReason(r string) string {
	if text, ok := plainReasons[r]; ok {
		return text
	}
	return strings.ReplaceAll(r, "_", " ")
}

// plainReasons are the reasons that name a setting, or that gosftpd's own
// words put for the person who connects.
var plainReasons = map[string]string{
	"file exists (on_conflict=reject)":                                                  "a file of this name exists",
	"file too large (max_file_size)":                                                    "the file is too large",
	"not enough free space on the server":                                               "not enough free space on this computer",
	"existing data is immutable":                                                        "what the file holds may not be changed",
	"only your own unfinished uploads can be resumed":                                   "they can add to the end of their own unfinished uploads only",
	"the end of this unfinished upload was damaged and is cut off now; resume it again": "a crash had damaged the end of this unfinished upload; it is cut off now, and they can continue it",
	"mount_unavailable":                                                                 "the folder cannot be opened",
}

// loginReasons say why a login failed (auth.failure's reason): with one,
// the password or key was right.
var loginReasons = map[string]string{
	"":                   "wrong password or key",
	"disabled":           "they are disabled",
	"expired":            "their access has expired",
	"address":            "not allowed from this address",
	"key_expired":        "their key has expired",
	"key_revoked":        "their key was revoked",
	"cert_expired":       "their certificate has expired",
	"cert_not_yet_valid": "their certificate is not valid yet",
	"cert_principal":     "their certificate is for someone else",
	"cert_invalid":       "their certificate cannot be used",
	"removed":            "what they sign in with was just changed",
	"stopping":           "sharing was just being stopped",
}

// opVerbs say what a refused operation (fs.denied's op) would have done.
var opVerbs = map[string]string{
	"upload": "upload", "download": "download", "remove": "delete", "rename": "rename",
	"mkdir": "create a folder", "rmdir": "remove a folder", "setstat": "change times or permissions",
	"list": "list a folder", "stat": "look at a file", "write": "write", "read": "read",
}

// Filter keeps the entries that contain every word of text in their
// person, folder, file or description, ignoring case; all of them for an
// empty text.
func Filter(entries []Entry, text string) []Entry {
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		return entries
	}
	var out []Entry
	for _, e := range entries {
		all := strings.ToLower(e.User + "\n" + e.Folder + "\n" + e.File + "\n" + e.What)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(all, w) }) {
			out = append(out, e)
		}
	}
	return out
}

// Snapshot is what the activity view shows.
type Snapshot struct {
	Sharing   bool
	Landlock  string               // v2 to v5, off, unavailable; "" before server.start
	Connected []supervisor.Session // the oldest first; none when not sharing
	Entries   []Entry              // the newest first
	Older     bool                 // the log has older entries, which are not listed
	Warnings  []Warning            // the newest last
	// Pending are the settings that apply only once gosftpd starts again
	// (Restart), as the last reload named them. That may be one that
	// gosftpd made by itself, because a disk answered again.
	Pending []string
	// Unavailable are the folders that gosftpd does not share, by the same
	// reload.
	Unavailable []string
	// Reloads counts the reloads that succeeded: a session with a lower
	// number began before the last one.
	Reloads int
}

// Warning is a warning or error of gosftpd, in plain words.
type Warning struct {
	Time  time.Time // of the last one
	Text  string
	Times int // how often it came
}

// Activity polls the audit log and returns what the activity view
// shows. Before the first share there is no log, and nothing to show.
func (a *App) Activity() (Snapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.pollLocked()
	s := Snapshot{Sharing: a.srv != nil, Reloads: a.activity.Reloads}
	if s.Sharing {
		s.Connected = a.activity.Connected()
		s.Landlock, s.Pending, s.Unavailable = a.activity.Landlock, a.activity.Pending, a.activity.Unavailable
	}
	s.Older = a.activity.Dropped || a.skipped
	for _, e := range slices.Backward(a.activity.Transfers) {
		s.Entries = append(s.Entries, Describe(e))
	}
	for _, w := range a.warnings {
		s.Warnings = append(s.Warnings, w.Warning)
	}
	return s, err
}

// warning is a Warning and what a reload does with it.
type warning struct {
	Warning
	seq   int  // the number of the last line of the log that said it
	state bool // about the configuration: every reload says it again while it holds
}

// maxWarnings is how many warnings the App keeps, each once.
const maxWarnings = 50

// warnLocked takes in a line of the log as a warning. One that is there
// already moves to the end: each is shown once, at its last time. a.mu is
// held.
func (a *App) warnLocked(at time.Time, r supervisor.LogRecord) {
	w := warning{Warning: Warning{Time: at, Text: PlainRecord(r), Times: 1}, seq: a.logSeq, state: a.repeated(r)}
	if i := slices.IndexFunc(a.warnings, func(o warning) bool { return o.Text == w.Text }); i >= 0 {
		if !w.state { // said again, not come again
			w.Times += a.warnings[i].Times
		}
		a.warnings = slices.Delete(a.warnings, i, i+1)
	}
	a.warnings = append(a.warnings, w)
	if len(a.warnings) > maxWarnings {
		a.warnings = a.warnings[len(a.warnings)-maxWarnings:]
	}
}

// What gosftpd logs when it begins to read its configuration again by
// itself, because a disk that did not answer does, and once it has.
const (
	reloadsItself = "a disk that did not answer does now"
	hasReloaded   = "configuration reloaded"
)

// reloadsItselfLocked follows, by the messages gosftpd logs, a reload that
// nobody asked for. a.mu is held.
func (a *App) reloadsItselfLocked(msg string) {
	switch {
	case strings.HasPrefix(msg, reloadsItself):
		a.itself, a.itselfFrom, a.reloaded = true, a.logSeq, true
	case msg == hasReloaded && a.itself:
		a.itself = false
		a.saidAgainLocked(a.itselfFrom)
	}
}

// saidAgainLocked drops the warnings about the configuration up to the line
// from of the log: a reload has succeeded that began after it, and what of
// them still holds, it logged again. a.mu is held.
func (a *App) saidAgainLocked(from int) {
	a.warnings = slices.DeleteFunc(a.warnings, func(w warning) bool { return w.state && w.seq <= from })
}

// repeated reports whether a reload that succeeds logs r again while it
// holds. What gosftpd says of Landlock when it starts holds until it stops,
// and is said only then.
func (a *App) repeated(r supervisor.LogRecord) bool {
	return aboutConfiguration(r) || r.Msg == "landlock" && a.reloaded
}

// ClearActivity hides the entries shown so far, here and in later runs
// of the GUI: the place in the audit log is kept in the preferences. The
// audit log itself is never changed: it is the record of who uploaded
// what (D20). The warnings shown so far go too.
func (a *App) ClearActivity() error {
	a.mu.Lock()
	f := a.followerLocked()
	pos := f.Position()
	a.activity.Clear()
	a.skipped = false
	a.warnings = nil
	a.mu.Unlock()
	if a.PrefsPath == "" {
		return nil
	}
	path := a.G.Layout.AuditLog()
	sum, err := tailSum(path, pos)
	if err != nil {
		return err
	}
	// A broken preferences file is written anew.
	p, _ := LoadPrefs(a.PrefsPath)
	p.ActivityFrom, p.ActivityLog, p.ActivityTail = pos, fileID(path), sum
	return SavePrefs(a.PrefsPath, p)
}

// forgetCleared drops the place Clear activity kept: the log it was a
// place in was truncated, deleted or rotated. a.mu is held.
func (a *App) forgetClearedLocked() {
	if a.PrefsPath == "" {
		return
	}
	if p, err := LoadPrefs(a.PrefsPath); err == nil && p.ActivityFrom != 0 {
		p.ActivityFrom, p.ActivityLog, p.ActivityTail = 0, "", ""
		_ = SavePrefs(a.PrefsPath, p)
	}
}

// maxActivityRead is how much of the audit log the GUI reads when it
// starts: the activity keeps the latest transfers only, and a log of
// years would take long to read.
const maxActivityRead = 4 << 20

// tailLen is how many bytes before the place Clear activity kept must be
// the same for a later GUI to go on from it.
const tailLen = 256

// tailSum is a digest of the bytes of the file at path just before off:
// the same file, also after a copytruncate or a delete that brought back
// its inode, has them only if it is the log Clear activity saw.
func tailSum(path string, off int64) (string, error) {
	if off <= 0 {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	start := max(off-tailLen, 0)
	buf := make([]byte, off-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return "", err
	}
	h := sha256.Sum256(buf)
	return hex.EncodeToString(h[:]), nil
}

// followerLocked returns the follower of the audit log, made on first
// use from where Clear activity left the view. a.mu is held.
func (a *App) followerLocked() *supervisor.Follower {
	if a.follower != nil {
		return a.follower
	}
	path := a.G.Layout.AuditLog()
	a.follower = supervisor.NewFollower(path)
	if a.resumable(path) {
		return a.follower
	}
	if err := a.follower.Last(maxActivityRead); err != nil {
		a.follower = supervisor.NewFollower(path)
	}
	a.skipped = a.follower.Offset() > 0
	return a.follower
}

// resumable moves the follower to the place Clear activity kept, if it
// is a place in this log and not too far back.
func (a *App) resumable(path string) bool {
	if a.PrefsPath == "" {
		return false
	}
	p, err := LoadPrefs(a.PrefsPath)
	if err != nil || p.ActivityFrom <= 0 || p.ActivityLog != fileID(path) {
		return false
	}
	if sum, err := tailSum(path, p.ActivityFrom); err != nil || sum != p.ActivityTail {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Size()-p.ActivityFrom > maxActivityRead {
		return false
	}
	a.follower.Resume(p.ActivityFrom)
	return true
}

// plainWarnings say known warnings and errors of gosftpd's operational
// log in plain words, by the start of their message. Others are shown as
// gosftpd wrote them (ADR 0013, "Activity").
var plainWarnings = []struct{ prefix, text string }{
	{"refusing connection: audit log unavailable", "Connections are refused: the activity log cannot be written. Is the disk full?"},
	{"cannot reopen the audit log", "The activity log cannot be written, so connections are refused until it can. Is the disk full?"},
	{"configuration reload failed half way", "An error in gosftpd kept it from reading the changed configuration to the end: parts of it may apply already. To be sure, stop sharing and start it again. Please report it."},
	{"configuration reload failed", "gosftpd could not read the changed configuration and keeps sharing as before."},
	{"closed connections that did not finish in time", "Stopping cut connections that did not finish in time."},
	{"closed connections wait for a disk that does not answer", "The disk of a folder does not answer: sharing stopped without waiting for it."},
	{"landlock: not available", "This system cannot confine gosftpd with Landlock: it shares without that protection."},
	{"landlock: failed", "gosftpd could not confine itself with Landlock, and did not start."},
	{"accept failed, retrying", "gosftpd could not accept a connection, and tries again."},
	{"this setting changes only at restart", "A changed setting applies only once sharing starts again."},
	{"host keys cannot be used", "The changed host key cannot be used: the one in use stays."},
	{"internal error in an SFTP session", "A connection ended because of an error in gosftpd. The others go on. Please report it."},
	{"internal error in a connection", "A connection ended because of an error in gosftpd. The others go on. Please report it."},
	{"internal error", "Something failed because of an error in gosftpd. Please report it."},
}

// aboutConfiguration reports whether r is about the configuration as it is
// now, not about something that happened: a reload that succeeds logs such
// a warning again while it holds.
func aboutConfiguration(r supervisor.LogRecord) bool {
	return r.Msg == "configuration" || slices.ContainsFunc([]string{
		"mount unavailable", "this setting changes only at restart", "host keys cannot be used", "cannot reopen the audit log",
	}, func(prefix string) bool { return strings.HasPrefix(r.Msg, prefix) })
}

// plainDetails say warnings about the configuration in plain words: those
// that the window's own changes, or a folder that went away, lead to. re
// matches the record's detail, or its err.
var plainDetails = []struct {
	re   *regexp.Regexp
	text string // $1 is the person or the folder
}{
	{regexp.MustCompile(`^mount "(.+?)" is unavailable: .* does not answer: `), "The disk of the folder $1 does not answer. People cannot use the folder until it does."},
	{regexp.MustCompile(`^mount "(.+?)" is unavailable: .*: permission denied$`), "You have no permission to open the folder $1. People who sign in now cannot use it until you have."},
	{regexp.MustCompile(`^mount "(.+?)" is unavailable: `), "The folder $1 cannot be opened: it was moved or deleted, or its disk is not connected. People who sign in now cannot use it until it is back."},
	{regexp.MustCompile(`^users\.(\S+)\.access\b.*: no mounts: `), "$1 may use no folder: they can sign in, but see nothing."},
	{regexp.MustCompile(`^users: no users configured: `), "Nobody can sign in: there is no person."},
	{regexp.MustCompile(`^mounts\.(.+?)\.path\b.* (?:does not exist|is not a directory)\b`), "The folder $1 was not found: it was moved or deleted, or its disk is not connected. People who sign in now cannot use it until it is back."},
	{regexp.MustCompile(`^mounts\.(.+?)\.path\b.*: permission denied; the mount is unavailable\b`), "You have no permission to open the folder $1. People who sign in now cannot use it until you have."},
	{regexp.MustCompile(`^mounts\.(.+?)\.path\b.* does not answer; the mount stays as it was`), "The disk of the folder $1 does not answer. People cannot use the folder until it does."},
	{regexp.MustCompile(`^mounts\.(.+?)\.path\b.* outside the Landlock ruleset\b`), "The folder $1 is shared only once sharing starts again."},
}

// PlainRecord is a record of the operational log in plain words when it
// is a known one, else as FormatRecord shows it.
func PlainRecord(r supervisor.LogRecord) string {
	detail, _ := r.Attrs["detail"].(string)
	switch r.Msg {
	case "mount unavailable":
		detail, _ = r.Attrs["err"].(string)
	case "mount unavailable for this session":
		return fmt.Sprintf("%v could not use the folder %v: it cannot be opened.", r.Attrs["user"], r.Attrs["mount"])
	case "banning source after repeated login failures":
		return blocked(r)
	}
	if detail != "" {
		for _, d := range plainDetails {
			if m := d.re.FindStringSubmatchIndex(detail); m != nil {
				return string(d.re.ExpandString(nil, d.text, detail, m))
			}
		}
	}
	for _, w := range plainWarnings {
		if strings.HasPrefix(r.Msg, w.prefix) {
			if at, ok := r.Attrs["at"].(string); ok { // what a report of an internal error needs
				return fmt.Sprintf("%s It was in %s: %v", w.text, at, r.Attrs["panic"])
			}
			return w.text
		}
	}
	return FormatRecord(r)
}

// blocked says which address gosftpd blocks, for how long, and what ends
// that.
func blocked(r supervisor.LogRecord) string {
	source, _ := r.Attrs["source"].(string) // a CIDR block
	source = strings.TrimSuffix(source, "/32")
	ns, _ := r.Attrs["duration"].(float64)
	long := time.Duration(ns).String()
	if d := time.Duration(ns); d%time.Minute == 0 {
		long = fmt.Sprintf("%d min", d/time.Minute)
	}
	return fmt.Sprintf("%s is blocked for %s after repeated failed logins. To let it in at once, stop sharing and start again.", source, long)
}
