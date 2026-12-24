// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// Once a folder was shared, every change is a gosftpd command, run at
// once, and read by gosftpd at once while it shares (ADR 0013,
// "Lifecycle"). What it cannot apply at once the window names until it
// does: settings that need a restart, and the access of people who are
// connected (ADR 0013, "Restarts").

// change is a change of the configuration.
type change struct {
	done     string // what it did, to say once it is done
	look     bool   // it changes nothing, and tells of the folders (looked)
	rewrites bool   // it writes config.toml again, without what was set there by hand
	run      func(ctx context.Context, cur app.Current) (app.Change, error)
	then     func() // called once it succeeded; may be nil
}

// quiet reports whether nothing is under way that the window's own checks
// would disturb.
func (w *Window) quiet() bool {
	return !w.busy && w.dialogs == 0 && !w.quitDone && (w.state == idle || w.state == sharing)
}

// do runs a change off the main thread, reads the configuration again and
// shows both. It asks first when the change drops settings made by hand.
func (w *Window) do(c change) {
	if w.busy || w.state != idle && w.state != sharing {
		// gosftpd stopped or started again while a question was open.
		w.showConfig()
		w.fail("Nothing was changed: the server was stopping or starting. Try again now.", "")
		return
	}
	cur := w.cur
	if c.rewrites && len(cur.ByHand) > 0 {
		if !w.mayRewrite() {
			w.showConfig()
			return
		}
		cur.Drop = true
	}
	before := w.now()
	w.busy = true
	wasSharing := w.state == sharing
	w.updateEnabled()
	if !c.look {
		w.setStatus("Saving…")
	}
	w.run(func(ctx context.Context) func() {
		did, err := c.run(ctx, cur)
		after, loadErr := w.load()
		return func() {
			w.busy = false
			if loadErr == nil {
				told := maps.Clone(w.told)
				w.show(after)
				if c.look { // it tells what is back
					w.told = told
				}
			}
			w.readActivity(true)
			if err == nil && c.then != nil {
				c.then()
			}
			if err = firstError(err, loadErr); c.look {
				w.looked(before, did, err)
			} else {
				w.changed(c.done, before, did, err, wasSharing)
			}
			w.afterChange()
		}
	})
}

// load reads the configuration, whatever time the change before it took.
func (w *Window) load() (app.Current, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return w.app.Load(ctx)
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// mayRewrite asks before a change that writes config.toml again, which
// would drop settings made by hand.
func (w *Window) mayRewrite() bool {
	if w.confirm("Drop the settings made by hand?", fmt.Sprintf("%s has settings made by hand: %s. "+
		"This change writes the file again without them. To keep them, press No, quit gosftpd-gui and make the change in the file.",
		w.app.G.Layout.Config(), strings.Join(w.cur.ByHand, ", "))) {
		return true
	}
	w.setStatus("Nothing was changed: the settings made by hand stay.")
	return false
}

// afterChange closes the window if it was closed while the change ran.
func (w *Window) afterChange() {
	if !w.quitDone {
		return
	}
	switch w.state {
	case sharing:
		w.stopSharing(false) // gosftpd's exit quits
	case idle:
		w.setState(idle) // quits
	case loading, working, stopping, restarting, broken:
		// A start, stop or restart under way quits when it ends.
	}
}

// changed shows what a change did: an error, a reload gosftpd refused, or
// done, with who has it only later. before is what was served when it
// began; wasSharing is whether gosftpd shared then.
func (w *Window) changed(done string, before served, c app.Change, err error, wasSharing bool) {
	w.heard(c)
	// What a change finds of the folders, the next look tells.
	w.retell = w.retell && (w.unread != unread{} || !w.allShared())
	w.updateEnabled()
	if wasSharing && w.state != sharing {
		// gosftpd stopped, or stops, during the change: the status says
		// so, and stays.
		note := "Saved meanwhile: " + done + " It applies when sharing starts again."
		if err != nil {
			note = "The change made meanwhile failed: " + err.Error()
		}
		w.appendMore(joinNonEmpty(note, c.Warnings))
		return
	}
	if err != nil {
		text := summary(err)
		_, others := errors.AsType[*supervisor.ChangedError](err)
		switch {
		case c.Reloaded && others: // gosftpd read what they changed, and how things are now
		case c.Reloaded:
			text += " gosftpd read what was saved before the error, and uses it already."
		case c.ReloadFailed == app.ReloadInternal:
			text += " An error in gosftpd also kept it from reading the configuration to the end: parts of what was saved may apply already. To be sure, stop sharing and start it again."
		case c.ReloadFailed != "":
			text += fmt.Sprintf(" gosftpd also refused to read the configuration (%s) and keeps sharing as before.", c.ReloadFailed)
		}
		w.fail(text, joinNonEmpty(commandOf(err), c.Warnings, c.ReloadDetail))
		return
	}
	if u := unreadBy(c); u.why != "" {
		w.fail(done+" But "+u.why, joinNonEmpty(u.more, c.Warnings))
		return
	}
	w.applied(done, w.gain(before, nil), c)
}

// applied says what was done, and what came of it for the people who are
// connected: later is what they have only once they connect again.
func (w *Window) applied(done, later string, c app.Change) {
	w.showMore(c.Warnings)
	switch c.Disconnected {
	case 0:
	case 1:
		done += " Their connection ended."
	default:
		done += fmt.Sprintf(" %d connections ended.", c.Disconnected)
	}
	if later != "" {
		done += " " + later
	}
	w.setStatus(done)
	if w.restartDue() {
		w.restart(done)
	}
}

// unread is why gosftpd has not read the configuration as it is now: a
// sentence, for after "But", and what gosftpd wrote about it. It is empty
// when it has.
type unread struct{ why, more string }

// unreadBy is the one that the reload of c leaves.
func unreadBy(c app.Change) unread {
	switch {
	case c.NoAnswer:
		return unread{"gosftpd does not answer, so this may not apply yet: until then, people have the access they had. Stop now ends their connections.", ""}
	case c.ReloadFailed == app.ReloadInternal:
		return unread{"an error in gosftpd kept it from reading its configuration to the end: this may not apply yet. To be sure, stop sharing and start it again.", c.ReloadDetail}
	case c.ReloadFailed != "":
		return unread{fmt.Sprintf("gosftpd refused to read its configuration (%s), and shares as before until it can.", c.ReloadFailed), c.ReloadDetail}
	}
	return unread{}
}

// heard keeps what came of the reload of c, if there was one. A gosftpd
// that has stopped meanwhile shares nothing as before.
func (w *Window) heard(c app.Change) {
	if w.state != sharing {
		return
	}
	if u := unreadBy(c); u.why != "" {
		w.unread, w.retell = u, true
	} else if c.Reloaded {
		w.unread, w.held = u, false
	}
}

// obeyed notes that gosftpd has read the configuration, as the activity
// says: also when nobody waited for it.
func (w *Window) obeyed() {
	w.before, w.reads = w.serves, w.snap.Reloads
	w.serves = served{cur: w.cur, pending: w.snap.Pending, unavailable: w.snap.Unavailable}
	if w.unread != (unread{}) { // and so is the error in the status
		w.unread, w.held = unread{}, false
	}
}

// summary says what went wrong with a change of the configuration, as a
// sentence.
func summary(err error) string {
	text := strings.TrimSuffix(err.Error(), ".") + "."
	if _, ok := errors.AsType[*supervisor.ChangedError](err); ok {
		text += " This is how things are now: make the change again if you still want it."
	}
	return text
}

// commandOf is the gosftpd command that failed with err, for whoever
// looks into it; "" when it was not one.
func commandOf(err error) string {
	if ce, ok := errors.AsType[*supervisor.CommandError](err); ok {
		return ce.Command()
	}
	return ""
}

// includes reports whether permissions a allow at least what b does, for
// gosftpd's presets: full covers all, readwrite covers read and upload.
func includes(a, b string) bool {
	switch {
	case a == b, b == "":
		return true
	case a == "full":
		return slices.Contains([]string{"read", "upload", "readwrite"}, b)
	case a == "readwrite":
		return b == "read" || b == "upload"
	}
	return false
}

// narrows reports whether access after takes anything away that before
// gave.
func narrows(before, after map[string]string) bool {
	for folder, p := range before {
		if !includes(after[folder], p) {
			return true
		}
	}
	return false
}

// effective is what the person named name may do with cur, folder name to
// permissions: in a read-only folder no more than read it. ok is false for
// someone who may not sign in.
func effective(cur app.Current, name string) (access map[string]string, ok bool) {
	i := slices.IndexFunc(cur.People, func(p supervisor.Person) bool { return p.Name == name })
	if i < 0 || cur.People[i].Status != "active" {
		return nil, false
	}
	access = maps.Clone(cur.People[i].Access)
	for _, f := range cur.Settings.Folders {
		if f.ReadOnly {
			onlyRead(access, f.Name)
		}
	}
	return access, true
}

// onlyRead lowers access to a folder to what a read-only one allows.
func onlyRead(access map[string]string, folder string) {
	switch perm := access[folder]; perm {
	case "", "upload":
		delete(access, folder)
	case "read", "readwrite", "full":
		access[folder] = "read"
	default: // by hand
		access[folder] = "read only: " + perm
	}
}

// served is what gosftpd serves: a configuration that it has read, less what
// of it waits for a restart (pending), the folders that it says it does not
// share (unavailable), and those where whoever connects gets nothing (shut).
// A closed one that it has open is served: whoever connects can do as little
// there as those who are connected, until it can be opened again.
type served struct {
	cur                        app.Current
	pending, unavailable, shut []string
}

// now is what is served now. A look tells what is shut, and gosftpd the rest.
func (w *Window) now() served {
	now := w.serves
	now.shut = w.cur.Shut
	return now
}

// grant is what a connection got when it began, and keeps (ADR 0005): folder
// name to permissions, and to the directory that was that folder.
type grant struct {
	access map[string]string
	dirs   map[string]fs.FileInfo
}

// grant is what a connection of the person named name gets, if gosftpd can
// open their folders: Session.Without tells which it could not. ok is false
// for someone who may not sign in.
func (v served) grant(name string) (g grant, ok bool) {
	g.dirs = v.cur.Dirs
	g.access, ok = effective(v.cur, name)
	for _, k := range v.pending {
		if folder, key := app.MountOf(k); key == "read_only" {
			onlyRead(g.access, folder)
		}
	}
	return g.less(v.unavailable), ok
}

// to is what the person named name gets when they connect. ok is false for
// someone who may not sign in.
func (v served) to(name string) (g grant, ok bool) {
	g, ok = v.grant(name)
	return g.less(v.shut), ok
}

// less is g without the folders of names.
func (g grant) less(names []string) grant {
	g.access = maps.Clone(g.access)
	for _, name := range names {
		delete(g.access, name)
	}
	return g
}

// holds reports whether g has something that is not in now: more access, or
// another directory as one of the folders.
func (g grant) holds(now grant) bool {
	if narrows(g.access, now.access) {
		return true
	}
	for name := range g.access {
		if x, y := g.dirs[name], now.dirs[name]; x != nil && y != nil && !os.SameFile(x, y) {
			return true
		}
	}
	return false
}

// got is what the connection of s has.
func (w *Window) got(s supervisor.Session) grant { return w.has[s.ConnID].less(s.Without) }

// keepers are the people who are connected and have more on a connection
// than on one they would make now.
func (w *Window) keepers() []string {
	ends := w.cuts()
	var names []string
	for _, s := range w.snap.Connected {
		if now, ok := w.now().to(s.User); (ok || !ends) && w.got(s).holds(now) && !slices.Contains(names, s.User) {
			names = append(names, s.User)
		}
	}
	return names
}

// gain says which folders the people connected have, or may do more in, only
// once they connect again: those where they may do more now than before, and
// those of back that they do not have.
func (w *Window) gain(before served, back []string) string {
	var who []string                 // and what they have or may do
	folders := map[string][]string{} // where, by who
	add := func(names []string, does, folder string) {
		if len(names) == 0 {
			return
		}
		if !slices.Contains(who, does) {
			who = append(who, does)
		}
		folders[does] = append(folders[does], folder)
	}
	for _, f := range w.cur.Settings.Folders {
		var has, more []supervisor.Session
		for _, s := range w.snap.Connected {
			had, _ := before.to(s.User)
			now, _ := w.now().to(s.User)
			got, p := w.got(s).access[f.Name], now.access[f.Name]
			gives := !includes(had.access[f.Name], p)
			switch {
			case includes(got, p), slices.Contains(s.Homeless, f.Name): // which connecting again does not change
			case got != "" && gives:
				more = append(more, s)
			case got == "" && (gives || slices.Contains(back, f.Name)):
				has = append(has, s)
			}
		}
		all := app.Names(has)
		some := without(app.Names(more), all)
		add(all, hasHave(all), f.Name)
		add(some, listed(some)+" may do more in", f.Name)
	}
	said := make([]string, len(who))
	for i, does := range who {
		said[i] = fmt.Sprintf("%s %s once they connect again.", does, listed(folders[does]))
	}
	return strings.Join(said, " ")
}

// waits is what of the configuration does not apply yet, and what stands in
// the way.
type waits struct {
	pending []string // the settings that need a restart
	keep    []string // the people who keep more access than they have now
	who     []string // the people connected
	missing []string // the folders that cannot be shared now, without which gosftpd does not start
	closed  []string // those of missing that are there, but may not be opened
	last    bool     // no other folder is left, and so none can be removed
	held    bool     // it does not restart by itself
}

// text says what waits, and until when; "" when nothing does.
func (n waits) text() string {
	var out []string
	if len(n.pending) > 0 {
		out = append(out, "The server has to start again to "+restartDoes(n.pending)+".")
		switch {
		case len(n.missing) > 0:
			out = append(out, fmt.Sprintf("It cannot without %s: %s.", folderNamed(n.missing), n.first()))
		case n.held:
			out = append(out, "Press Restart now to have it do so.")
		case len(n.who) > 0:
			out = append(out, fmt.Sprintf("It does so by itself once nobody is connected. %s connected now: Restart now gives their transfers up to 30 s.", isAre(n.who)))
		}
	}
	if len(n.keep) > 0 {
		out = append(out, fmt.Sprintf("%s keep%s the access they had until they disconnect.", listed(n.keep), s(n.keep)))
		switch {
		case len(n.missing) > 0:
			out = append(out, "Stop sharing ends their connections.")
		case len(n.pending) == 0:
			out = append(out, "Restart now ends their connections.")
		}
	}
	return strings.Join(out, " ")
}

// first says what to do about the folders missing before a restart, of what
// the window offers for them: Find… only for one that is not there.
func (n waits) first() string {
	gone, closed := them(n.missing), them(n.missing)
	if len(n.closed) > 0 && len(n.closed) < len(n.missing) {
		gone, closed = listed(without(n.missing, n.closed)), listed(n.closed)
	}
	find := "find or remove " + gone
	if n.last {
		find = "find " + gone
	}
	switch {
	case len(n.closed) == 0:
		return find + " first"
	case len(n.closed) < len(n.missing):
		return find + ", and remove " + closed + ", first"
	case n.last:
		return "add another one first, then remove " + closed
	}
	return "remove " + closed + " first"
}

// restartDoes says what a restart applies, for the keys of the
// configuration that gosftpd names (restart_required).
func restartDoes(keys []string) string {
	var share, upload, other []string
	for _, k := range keys {
		switch folder, key := app.MountOf(k); key {
		case "path":
			share = append(share, folder)
		case "read_only":
			upload = append(upload, folder)
		default:
			other = append(other, k)
		}
	}
	var out []string
	if len(share) > 0 {
		out = append(out, "share "+folderNamed(share))
	}
	if len(upload) > 0 {
		out = append(out, "let people upload to "+listed(upload))
	}
	if len(other) > 0 {
		out = append(out, "use the new "+listed(other))
	}
	return listed(out)
}

// folderNamed is "the folder a", or "the folders a and b".
func folderNamed(names []string) string {
	if len(names) == 1 {
		return "the folder " + names[0]
	}
	return "the folders " + listed(names)
}

// hasHave is "a has", or "a and b have".
func hasHave(names []string) string {
	if len(names) == 1 {
		return names[0] + " has"
	}
	return listed(names) + " have"
}

// isAre is "a is", or "a and b are".
func isAre(names []string) string {
	if len(names) == 1 {
		return names[0] + " is"
	}
	return listed(names) + " are"
}

// restartDue reports whether the server can start again now to apply
// something, and disturbs nobody.
func (w *Window) restartDue() bool {
	return w.state == sharing && len(w.serves.pending) > 0 && len(w.who) == 0 && len(w.cur.Missing) == 0 && !w.held && w.quiet()
}

// offersRestart reports whether Restart now would do something, and can.
func (w *Window) offersRestart() bool {
	return w.state == sharing && len(w.cur.Missing) == 0 && (len(w.serves.pending) > 0 || len(w.keepers()) > 0)
}

// showWaiting shows what does not apply yet, and Restart now when it helps
// or ends the wait of a restart under way.
func (w *Window) showWaiting() {
	text := ""
	if w.state == sharing && !w.busy && !w.restartDue() { // else it is on its way
		text = waits{
			// Under Landlock, gosftpd asks for a restart also to share a folder
			// that this user may not open, which none helps. It looks again,
			// and says what that needs, once they may.
			pending: slices.DeleteFunc(slices.Clone(w.serves.pending), func(k string) bool {
				folder, key := app.MountOf(k)
				return key == "path" && slices.Contains(w.cur.Missing, folder)
			}),
			keep: w.keepers(), who: w.who,
			missing: w.cur.Missing, closed: w.cur.Closed, last: len(w.cur.Missing) == len(w.folders), held: w.held,
		}.text()
	}
	if text != w.waiting.Text() {
		w.waiting.SetText(text)
		w.waiting.SetVisible(text != "")
		if text != "" {
			announce(w.waiting.QObject)
		}
	}
	w.restartNow.SetVisible(w.hurry != nil && len(w.who) > 0 || w.offersRestart())
	w.restartNow.SetEnabled(!w.busy)
}

// restartClicked is Restart now: with people connected it asks first and
// names them. Pressed again while the restart waits for them, it cuts them
// off.
func (w *Window) restartClicked() {
	if w.hurry != nil {
		close(w.hurry)
		w.hurry = nil
		w.showWaiting()
		w.setStatus("Restarting now…")
		return
	}
	if len(w.who) > 0 && !w.confirm("Restart now?", isAre(w.who)+" connected. "+waits30) {
		return
	}
	if w.state != sharing || w.busy { // gosftpd exited while the question was open
		return
	}
	w.restart("")
}

// restart stops gosftpd and starts it again. done is what the change did
// that it applies, "" for one made earlier.
func (w *Window) restart(done string) {
	now := make(chan struct{})
	leaving, leave := context.WithCancel(context.Background())
	w.hurry, w.leave = now, leave
	w.setState(restarting)
	w.setStatus(w.stopText())
	user := w.user
	w.run(func(ctx context.Context) func() {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(leaving, cancel)()
		d, err := w.app.Restart(ctx, now)
		after, loadErr := w.load() // the new gosftpd has read it, too
		return func() {
			leave()
			if loadErr == nil {
				w.show(after)
			}
			w.restarted(d, user, done, err)
		}
	})
}

// stopText says what gosftpd waits for while it stops or restarts.
func (w *Window) stopText() string {
	does, button := "Stopping", "Stop now"
	switch {
	case w.quitDone:
		does = "Closing"
	case w.state == restarting:
		does, button = "Restarting", "Restart now"
	}
	switch {
	case len(w.who) > 0:
		return fmt.Sprintf("%s: waiting up to 30 s for %s to disconnect. %s ends their connections.", does, listed(w.who), button)
	case does == "Restarting":
		return "Restarting the server…"
	}
	return does + "…"
}

// whoChanged says whom a stop or a restart waits for now, unless the wait
// was ended already.
func (w *Window) whoChanged() {
	if w.state == stopping && w.stopNow.IsEnabled() || w.state == restarting && w.hurry != nil && !w.quitDone {
		w.setStatus(w.stopText())
	}
}

// restarted shows how a restart ended.
func (w *Window) restarted(d supervisor.Details, user, done string, err error) {
	w.hurry, w.leave = nil, nil
	if err == nil {
		msg := "The server started again with the changes."
		if done != "" {
			msg = done + " The server started again to apply it."
		}
		w.started(d, user, msg)
		return
	}
	if _, ok := errors.AsType[*app.KeptError](err); ok {
		const kept = "The server was not restarted, and shares as before"
		if me, ok := errors.AsType[*app.MissingError](err); ok {
			w.fail(kept+". "+w.tellOf(me.Unshared), "")
		} else { // when closing the window ended it, afterChange says more
			w.fail(kept+": "+err.Error(), commandOf(err))
		}
		w.setState(sharing)
		w.afterChange()
		return
	}
	if w.app.Sharing() {
		w.setState(stopping)
		select {
		case <-w.app.Done(): // it exited before the restart began
			w.exited()
			return
		default:
		}
		if w.quitDone { // its exit closes the window
			w.setStatus(w.stopText())
		} else {
			w.fail("The server still waits for connections to end, and does not start again by itself: press Stop now, then Start sharing.", err.Error())
		}
		return
	}
	w.who = nil
	if w.quitDone {
		w.setState(idle) // quits
		return
	}
	fmt.Fprintln(os.Stderr, "gosftpd-gui: restart:", err)
	w.setState(idle)
	w.startFailed(err, "The server stopped to restart and did not start again. ", "")
}
