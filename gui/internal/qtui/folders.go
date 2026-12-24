// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	qt "github.com/mappu/miqt/qt6"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// The shared folders. Before the first share the list is a part of the
// form that Start sharing writes; later it shows the configuration, and
// every change of it is written at once.

// folderRow is a shared folder in the list.
type folderRow struct {
	folder supervisor.Folder
	w      *qt.QWidget
	label  *qt.QLabel
	find   *qt.QPushButton // Find…, for a folder that is not where it was
	access *qt.QComboBox
	remove *qt.QPushButton
}

// Access choices of a folder, in the order of its combo box.
const (
	accessUpload = iota
	accessRead
)

// showFolders lists the folders of the configuration and shows its
// on_conflict.
func (w *Window) showFolders() {
	for _, r := range w.folders {
		r.w.Hide()
		r.w.DeleteLater()
	}
	w.folders = nil
	for _, f := range w.cur.Settings.Folders {
		w.addRow(f)
	}
	i := slices.IndexFunc(onConflictChoices, func(c permChoice) bool { return c.value == w.cur.Settings.OnConflict })
	w.onConflict.SetCurrentIndex(max(i, 0))
}

func (w *Window) addRow(f supervisor.Folder) {
	r := &folderRow{folder: f, w: qt.NewQWidget2()}
	l := qt.NewQHBoxLayout2()
	l.SetContentsMargins(0, 0, 0, 0)
	r.w.SetLayout(l.QLayout)
	r.label = newLabel("")
	l.AddWidget2(r.label.QWidget, 1)
	r.find = newButton("Find…", func() { w.findFolder(r) })
	r.find.SetAccessibleName("Find " + f.Name)
	r.find.SetAccessibleDescription("Asks where the folder is now. The people who may use it keep their access")
	l.AddWidget(r.find.QWidget)
	w.markFound(r)
	r.access = newComboBox()
	r.access.AddItem("People may upload")
	r.access.AddItem("Read only")
	if f.ReadOnly {
		r.access.SetCurrentIndex(accessRead)
	}
	// On Linux Qt names a combo box by its current text: a screen reader
	// takes what it is for from its buddy label. The name serves macOS.
	r.access.SetAccessibleName("Access to " + f.Name)
	r.label.SetBuddy(r.access.QWidget)
	r.access.OnActivated(func(int) { w.folderAccessChanged(r) })
	l.AddWidget(r.access.QWidget)
	r.remove = newButton("Remove", func() {
		if w.cur.Configured {
			w.removeSharedFolder(r)
		} else {
			w.removeRow(r)
		}
	})
	r.remove.SetAccessibleName("Remove " + f.Name)
	l.AddWidget(r.remove.QWidget)
	w.folderRows.AddWidget(r.w)
	r.w.Show() // at once, for giveFocus: Qt would show it later
	w.folders = append(w.folders, r)
}

// removeRow takes a folder from the form of a first share.
func (w *Window) removeRow(r *folderRow) {
	i := slices.Index(w.folders, r)
	if i < 0 {
		return
	}
	w.folders = slices.Delete(w.folders, i, i+1)
	r.w.Hide()
	r.w.DeleteLater()
	w.setStatus(fmt.Sprintf("Removed %s.", r.folder.Name))
	w.updateEnabled()
	w.addFolder.SetFocus()
}

// markFound shows whether the folder of r is where it should be, with
// Find… when it is not, and whether it may be opened.
func (w *Window) markFound(r *folderRow) {
	text := fmt.Sprintf("%s: %s", r.folder.Name, r.folder.Path)
	if r.folder.PerPerson() {
		text += " (a folder of their own for each person)"
	}
	missing, closed := slices.Contains(w.cur.Missing, r.folder.Name), slices.Contains(w.cur.Closed, r.folder.Name)
	switch {
	case closed:
		text += " (you may not open it)"
	case missing:
		text += " (not found)"
	}
	r.label.SetText(text)
	r.find.SetVisible(missing && !closed)
}

// setUnshared marks the folders that cannot be shared now.
func (w *Window) setUnshared(u app.Unshared) {
	w.cur.Unshared = u
	for _, r := range w.folders {
		w.markFound(r)
	}
	w.updateEnabled()
}

// standing is how it stands with a folder.
type standing int

const (
	isShared    standing = iota // gosftpd shares it, or does once it starts
	isMissing                   // it is not there
	isClosed                    // this user may not open it, and so it cannot be shared
	isReachable                 // nor this one, but people reach files in it all the same
	isAnother                   // another directory took its place (Replaced), and is shared
	isApart                     // the same, but gosftpd does not share that one, or not yet
)

// standing is how it stands with the folder named name; others are those
// where another directory took the place.
func (w *Window) standing(name string, others []string) standing {
	switch u := w.cur.Unshared; {
	case slices.Contains(u.Reachable, name):
		return isReachable
	case slices.Contains(u.Closed, name):
		return isClosed
	case slices.Contains(u.Missing, name):
		return isMissing
	case slices.Contains(others, name):
		if when := w.sharedWhen(name); when == sharedNow || when == sharedLater {
			return isAnother
		}
		return isApart
	}
	return isShared
}

// sharedWhen says when the directory is shared that took the place of the
// folder named name: whether it is, gosftpd says.
func (w *Window) sharedWhen(name string) string {
	byRestart := app.SharedByRestart(w.serves.pending, name)
	switch {
	case w.unread != unread{}:
		return ""
	case w.state != sharing:
		return sharedLater
	case !slices.Contains(w.serves.unavailable, name), byRestart && w.restartDue(): // which follows at once
		return sharedNow
	case byRestart:
		return sharedAfter
	}
	return notShared
}

// allShared reports whether nothing is to be told of any folder.
func (w *Window) allShared() bool {
	return len(w.cur.Missing) == 0 && len(w.app.Replaced()) == 0
}

// tellOf marks the folders that cannot be shared now, and returns what the
// status has to say of them.
func (w *Window) tellOf(u app.Unshared) string {
	w.setUnshared(u)
	w.told = map[string]standing{}
	for _, name := range u.Missing {
		w.told[name] = w.standing(name, nil)
	}
	return cannotShare(w.cur.Settings.Folders, u, u.Missing)
}

// cannotShare says why the folders of names, which are among those of u,
// cannot be shared now, and what to do.
func cannotShare(folders []supervisor.Folder, u app.Unshared, names []string) string {
	remove := len(folders) > len(u.Missing) // one that can be shared has to stay
	gone, closed := without(names, u.Closed), common(names, u.Closed)
	var said []string
	if len(gone) > 0 {
		said = append(said, notFound(folders, gone, remove))
	}
	if shut := without(closed, u.Reachable); len(shut) > 0 {
		said = append(said, mayNotOpen(folders, shut, remove, false))
	}
	if open := common(closed, u.Reachable); len(open) > 0 {
		said = append(said, mayNotOpen(folders, open, remove, true))
	}
	return strings.Join(said, " ")
}

// notFound says that the folders of names are not there, and what to do.
func notFound(folders []supervisor.Folder, names []string, remove bool) string {
	text := fmt.Sprintf("The folder %s was not found%s. If you moved or renamed it, press Find… next to it; "+
		"if it is on a disk that is not connected, connect it", names[0], at(folders, names[0]))
	if len(names) > 1 {
		text = fmt.Sprintf("The folders %s were not found. If you moved or renamed them, press Find… next to each; "+
			"if they are on a disk that is not connected, connect it", listed(names))
	}
	if remove {
		text += "; to share without " + them(names) + ", press Remove"
	}
	return text + "."
}

// mayNotOpen says that the folders of names are closed to this user, and
// what to do. reachable is whether people can use some of what is in them
// all the same.
func mayNotOpen(folders []supervisor.Folder, names []string, remove, reachable bool) string {
	text, but, next := fmt.Sprintf("You have no permission to open the folder %s%s, ", names[0], at(folders, names[0])), "so it cannot be shared", names[0]
	if len(names) > 1 {
		text, but, next = fmt.Sprintf("You have no permission to open the folders %s, ", listed(names)), "so they cannot be shared", "each"
	}
	if reachable {
		but = "but people can still reach files in " + them(names)
	}
	text += but + ": "
	if remove {
		return text + "to share without " + them(names) + ", press Remove."
	}
	return text + "to share another one, press Add folder…, then Remove next to " + next + "."
}

// at is " at " and where the folder named name should be.
func at(folders []supervisor.Folder, name string) string {
	for _, f := range folders {
		if f.Name == name {
			return " at " + f.Dir()
		}
	}
	return ""
}

func them(names []string) string {
	if len(names) == 1 {
		return "it"
	}
	return "them"
}

// When the directory is shared that took the place of a folder: "" for when
// gosftpd reads its configuration again.
const (
	sharedNow   = " shared instead"
	sharedLater = " shared when you start sharing"
	sharedAfter = " shared once the server has started again"
	notShared   = " not shared (the warnings under Activity say why)"
)

// replaced says that other directories stand where the folders of names
// were, and when those are shared.
func replaced(names []string, when string) string {
	text, that := names[0]+" is another folder now, of the same name and place", "that one is"
	if len(names) > 1 {
		text, that = listed(names)+" are other folders now, of the same names and places", "those are"
	}
	if when != "" {
		text += ": " + that + when
	}
	return text + "."
}

// there says that the folders of names are back.
func there(names []string) string {
	if len(names) == 1 {
		return fmt.Sprintf("The folder %s is there again.", names[0])
	}
	return fmt.Sprintf("The folders %s are there again.", listed(names))
}

// listed is names as a sentence has them: "a", "a and b", "a, b and c".
func listed(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// chooseFolder asks for a folder to share.
func (w *Window) chooseFolder() {
	if path := w.askFolder("Choose a folder to share"); path != "" {
		w.AddFolder(path)
	}
}

// unusable says why the folder at path cannot be shared, whatever is
// there; "" when it can. gosftpd refuses it too, in the words of its
// configuration.
func (w *Window) unusable(path string) string {
	own := w.app.G.Layout.Dir
	switch {
	case filepath.Base(path) == supervisor.UserPlaceholder:
		return path + " cannot be shared under this name, which stands for the person who connects: rename the folder first."
	case within(own, path):
		return path + " cannot be shared as a whole: it holds the keys and settings of gosftpd-gui itself. Choose a folder inside it."
	case within(path, own):
		return path + " belongs to gosftpd-gui itself: choose another folder."
	}
	return ""
}

// overlapping returns the names of those of folders that cannot be shared
// beside the one at path, and why: they lie in it, or it lies in them.
func overlapping(path string, folders []supervisor.Folder) (names []string, why string) {
	const both = "a folder and one inside it cannot both be shared."
	for _, f := range folders {
		switch {
		case within(path, f.Dir()):
			return []string{f.Name}, fmt.Sprintf("%s is inside the folder %s, which is shared already: %s", path, f.Name, both)
		case within(f.Dir(), path):
			names = append(names, f.Name)
		}
	}
	switch len(names) {
	case 0:
		return nil, ""
	case 1:
		return names, fmt.Sprintf("%s holds the folder %s, which is shared already: %s", path, names[0], both)
	}
	return names, fmt.Sprintf("%s holds the folders %s, which are shared already: %s", path, listed(names), both)
}

// within reports whether path is the folder dir or lies in it, as gosftpd
// compares them (vfs.PathsOverlap).
func within(path, dir string) bool {
	if runtime.GOOS == "darwin" {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// refusal says why the folder at path cannot be shared as a look found it;
// "" when it can.
func refusal(path string, p app.Place) string {
	switch {
	case p.Closed:
		return "You have no permission to open " + path + ", so it cannot be shared: choose another folder."
	case p.Missing:
		return path + " was not found, or its disk does not answer: choose another folder, or try again."
	}
	return ""
}

// onlyInside says what uploading to a folder comes to that this user may
// not write to.
func onlyInside(f supervisor.Folder) string {
	return fmt.Sprintf("You have no permission to write to %s yourself, so people can upload only to the folders in it where you have.", f.Name)
}

// meanwhile runs job off the window's thread, while nothing can be changed,
// and then what it returns, unless the window was closed.
func (w *Window) meanwhile(job func() func()) {
	w.busy = true
	w.updateEnabled()
	w.run(func(context.Context) func() {
		then := job()
		return func() {
			w.busy = false
			w.updateEnabled()
			if w.quitDone {
				w.afterChange()
				return
			}
			then()
		}
	})
}

// lookAt has then go on with what is at the folder dir, which is not
// shared as it is.
func (w *Window) lookAt(dir string, then func(app.Place)) {
	w.meanwhile(func() func() {
		p := w.app.At(dir)
		return func() { then(p) }
	})
}

// AddFolder adds the folder at path to the list, once a look says that it
// can be shared.
func (w *Window) AddFolder(path string) {
	path = filepath.Clean(path)
	for _, r := range w.folders {
		if r.folder.Dir() == path {
			w.setStatus(fmt.Sprintf("%s is shared already, as %s.", path, r.folder.Name))
			return
		}
	}
	if why := w.unusable(path); why != "" {
		w.fail(why, "")
		return
	}
	w.lookAt(path, func(p app.Place) {
		if why := refusal(path, p); why != "" {
			w.fail(why, "")
			return
		}
		w.addFound(path, p)
	})
}

// addFound adds the folder at path to the list, which people may upload to
// unless this user may not write to it. It takes the place of those that
// cannot be shared beside it, once the person agrees: the last one could
// not be removed before.
func (w *Window) addFound(path string, p app.Place) {
	folders := w.listedFolders()
	names := make([]string, 0, len(folders))
	for _, f := range folders { // also of those that go: people have their access by it
		names = append(names, f.Name)
	}
	over, why := overlapping(path, folders)
	if len(over) > 0 {
		who, moves, _ := w.losing(over)
		if len(who) > 0 {
			why += fmt.Sprintf(" %s lose%s access to %s, and nobody may use %s until you give them access to it.", listed(who), s(who), listed(over), filepath.Base(path))
		}
		if !w.confirm(fmt.Sprintf("Share %s instead of %s?", filepath.Base(path), listed(over)), strings.Join(append([]string{why}, moves...), " ")) {
			w.setStatus("Nothing was changed.")
			return
		}
		folders = slices.DeleteFunc(folders, func(f supervisor.Folder) bool { return slices.Contains(over, f.Name) })
	}
	name := app.FolderName(path, names)
	if name != filepath.Base(path) {
		var ok bool
		if name, ok = w.askName(path, name, names); !ok {
			w.setStatus("Nothing was changed.")
			return
		}
	}
	f := supervisor.Folder{Name: name, Path: path, ReadOnly: p.Locked}
	added := fmt.Sprintf("Added %s as %s.", path, f.Name)
	if p.Locked {
		added = fmt.Sprintf("Added %s as %s, read-only: you have no permission to write to it, so nobody can upload to it.", path, f.Name)
	}
	if !w.cur.Configured {
		for _, r := range slices.Clone(w.folders) {
			if slices.Contains(over, r.folder.Name) {
				w.removeRow(r)
			}
		}
		if len(over) > 0 {
			added += fmt.Sprintf(" Removed %s.", listed(over))
		}
		w.addRow(f)
		w.updateEnabled()
		w.orderTabs()
		w.setStatus(added)
		return
	}
	if len(over) > 0 {
		added += fmt.Sprintf(" Stopped sharing %s.", listed(over))
	}
	if len(w.cur.People) > 0 {
		added += " Nobody may use it yet: press Access… next to a name."
	}
	w.setFolders(append(folders, f), added)
}

// nameForm is a dialog that asks for the name of a folder whose own one
// cannot be used.
type nameForm struct {
	dlg   *qt.QDialog
	field *qt.QLineEdit
	note  *qt.QLabel
	ok    *qt.QPushButton
}

// newNameForm builds the dialog for the folder at path, with the name
// suggested; taken are those of the other folders.
func (w *Window) newNameForm(path, suggested string, taken []string) *nameForm {
	f := &nameForm{dlg: qt.NewQDialog(w.win.QWidget), field: qt.NewQLineEdit3(suggested), note: newLabel("")}
	f.dlg.SetWindowTitle("Name of the folder")
	l := qt.NewQVBoxLayout2()
	l.SetSizeConstraint(qt.QLayout__SetFixedSize) // as large as the note needs, whatever it says
	f.dlg.SetLayout(l.QLayout)
	l.AddWidget(newLabel(fmt.Sprintf("The name that people see for %s:", path)).QWidget)
	f.field.SetAccessibleName("Name of the folder")
	f.field.SelectAll()
	// Wide enough that the dialog keeps its width, whatever the note says.
	f.field.SetMinimumWidth(f.field.FontMetrics().HorizontalAdvance(strings.Repeat("n", 50)))
	l.AddWidget(f.field.QWidget)
	l.AddWidget(f.note.QWidget)
	buttons := qt.NewQDialogButtonBox7(qt.QDialogButtonBox__Ok|qt.QDialogButtonBox__Cancel, f.dlg.QWidget)
	buttons.OnAccepted(f.dlg.Accept)
	buttons.OnRejected(f.dlg.Reject)
	l.AddWidget(buttons.QWidget)
	f.ok = buttons.Button(qt.QDialogButtonBox__Ok)
	check := func(string) {
		hint := folderHint(f.name(), taken)
		f.ok.SetEnabled(hint == folderRule && f.name() != "")
		if hint != f.note.Text() {
			f.note.SetText(hint)
			f.field.SetAccessibleDescription(hint)
			announce(f.note.QObject)
		}
	}
	f.field.OnTextChanged(check)
	check("")
	return f
}

func (f *nameForm) name() string { return strings.TrimSpace(f.field.Text()) }

const folderRule = "A folder's name has " + app.FolderNameRule + "."

// folderHint is folderRule, or what is wrong with name; taken are the
// names of the other folders.
func folderHint(name string, taken []string) string {
	try := app.FolderName(name, taken)
	switch {
	case name == "" || try == name:
		return folderRule
	case app.FolderName(name, nil) == name:
		return fmt.Sprintf("Another folder has this name. Try %s.", try)
	}
	return fmt.Sprintf("This name cannot be used. %s Try %s.", folderRule, try)
}

// askNameForm asks with a nameForm: Window.askName, which tests replace.
// ok is false when the person cancelled.
func (w *Window) askNameForm(path, suggested string, taken []string) (name string, ok bool) {
	f := w.newNameForm(path, suggested, taken)
	defer f.dlg.DeleteLater()
	if w.exec(f.dlg) != int(qt.QDialog__Accepted) {
		return "", false
	}
	return f.name(), true
}

// listedFolders are the folders as the rows show them.
func (w *Window) listedFolders() []supervisor.Folder {
	out := make([]supervisor.Folder, 0, len(w.folders))
	for _, r := range w.folders {
		f := r.folder
		f.ReadOnly = r.access.CurrentIndex() == accessRead
		out = append(out, f)
	}
	return out
}

// setFolders writes the folders. done says what that did.
func (w *Window) setFolders(folders []supervisor.Folder, done string) {
	w.do(change{done: done, rewrites: true, run: func(ctx context.Context, cur app.Current) (app.Change, error) {
		return w.app.SetFolders(ctx, cur, folders)
	}})
}

// folderAccessChanged writes a folder made read-only, or open to uploads.
func (w *Window) folderAccessChanged(r *folderRow) {
	readOnly := r.access.CurrentIndex() == accessRead
	if readOnly == r.folder.ReadOnly {
		return
	}
	if !w.cur.Configured {
		r.folder.ReadOnly = readOnly
	}
	if !readOnly {
		w.lookAt(r.folder.Dir(), func(p app.Place) { w.openToUploads(r.folder, p) })
		return
	}
	if !w.cur.Configured {
		return
	}
	done := r.folder.Name + " is read-only."
	var only []string // who can do nothing with it any more
	for _, p := range w.cur.People {
		if p.Access[r.folder.Name] == "upload" {
			only = append(only, p.Name)
		}
	}
	if len(only) > 0 {
		done += fmt.Sprintf(" %s may only upload to it, so they can do nothing there any more: to let them download, press Access… next to the name and choose Read.", listed(only))
	}
	w.setFolders(w.listedFolders(), done)
}

// openToUploads writes the folder f, which a look found as p, as one that
// people may upload to.
func (w *Window) openToUploads(f supervisor.Folder, p app.Place) {
	folders, but := w.listedFolders(), ""
	switch {
	case p.Closed:
		others := without(w.cur.Missing, []string{f.Name})
		but = mayNotOpen(folders, []string{f.Name}, len(folders) > len(others)+1, slices.Contains(w.cur.Reachable, f.Name))
	case p.Locked && !f.PerPerson(): // else it is the folder that holds theirs
		but = onlyInside(f)
	}
	if !w.cur.Configured {
		if but != "" {
			w.setStatus(but)
		}
		return
	}
	w.setFolders(folders, strings.TrimSpace(fmt.Sprintf("People may upload to %s, if their access allows it. %s", f.Name, but)))
}

// removeSharedFolder stops sharing a folder of the configuration, after
// asking when people have it.
func (w *Window) removeSharedFolder(r *folderRow) {
	who, moves, nothing := w.losing([]string{r.folder.Name})
	if len(who) > 0 && !w.confirm("Stop sharing "+r.folder.Name+"?",
		strings.Join(append([]string{fmt.Sprintf("%s lose%s access to %s. Its files stay where they are.",
			listed(who), s(who), r.folder.Name)}, moves...), " ")) {
		return
	}
	done := fmt.Sprintf("Stopped sharing %s.", r.folder.Name)
	if len(nothing) > 0 {
		done += fmt.Sprintf(" %s may use no folder now: press Access… next to the name to give them another.", listed(nothing))
	}
	w.setFolders(slices.DeleteFunc(w.listedFolders(), func(f supervisor.Folder) bool { return f.Name == r.folder.Name }), done)
}

// losing returns who may use one of the folders of names, and so loses
// access when they are shared no more; how the paths of others of their
// files move then; and who may use no folder any more.
func (w *Window) losing(names []string) (who, moves, nothing []string) {
	for _, p := range w.cur.People {
		after := maps.Clone(p.Access)
		for _, name := range names {
			delete(after, name)
		}
		if len(after) == len(p.Access) {
			continue
		}
		who = append(who, p.Name)
		if len(after) == 0 {
			nothing = append(nothing, p.Name)
		}
		if move := pathsMove(p.Name, p.Access, after); move != "" {
			moves = append(moves, move)
		}
	}
	return who, moves, nothing
}

// s ends a verb whose subject is names: "anna loses", "anna and ben lose".
func s(names []string) string {
	if len(names) == 1 {
		return "s"
	}
	return ""
}

// findFolder asks where a folder is now that was not found, unless it is
// back.
func (w *Window) findFolder(r *folderRow) {
	folders := w.cur.Settings.Folders
	w.meanwhile(func() func() {
		found := w.app.Look(folders)
		return func() {
			if !slices.Contains(found.Missing, r.folder.Name) || slices.Contains(found.Closed, r.folder.Name) {
				w.foldersChecked(found) // it is back, or only closed
				return
			}
			where := "Where is the folder " + r.folder.Name + " now?"
			if r.folder.PerPerson() {
				where = "Where is the folder now that holds those of each person in " + r.folder.Name + "?"
			}
			if path := w.askFolder(where); path != "" {
				w.moveFolder(r.folder, path)
			}
		}
	})
}

// moveFolder shares the folder at path as f, which was not found: the
// people who may use it keep their access.
func (w *Window) moveFolder(f supervisor.Folder, path string) {
	path = filepath.Clean(path)
	if f.Dir() == path { // back meanwhile, or the next check tells
		w.checkFolders()
		return
	}
	folders := w.listedFolders()
	i := slices.IndexFunc(folders, func(o supervisor.Folder) bool { return o.Name == f.Name })
	if i < 0 {
		return
	}
	others := slices.Delete(slices.Clone(folders), i, i+1)
	if j := slices.IndexFunc(others, func(o supervisor.Folder) bool { return o.Dir() == path }); j >= 0 {
		w.fail(fmt.Sprintf("%s is shared already, as %s. Choose the folder %s, or remove it.", path, others[j].Name, f.Name), "")
		return
	}
	why := w.unusable(path)
	if why == "" {
		var over []string
		if over, why = overlapping(path, others); why != "" {
			why += " Choose another one, or remove " + listed(over) + " first."
		}
	}
	if why != "" {
		w.fail(why, "")
		return
	}
	w.lookAt(path, func(p app.Place) {
		if why := refusal(path, p); why != "" {
			w.fail(why, "")
			return
		}
		folders[i].Path = path
		if f.PerPerson() { // path is the directory that holds those of the people
			folders[i].Path = filepath.Join(path, supervisor.UserPlaceholder)
		}
		done := fmt.Sprintf("Found %s at %s. The people who may use it keep their access.", f.Name, path)
		if p.Locked && !f.PerPerson() && !folders[i].ReadOnly {
			done += " " + onlyInside(f)
		}
		w.setFolders(folders, done)
	})
}

// checkFolders looks whether the shared folders are there, off the
// window's thread.
func (w *Window) checkFolders() {
	if !w.cur.Configured || w.checking || !w.quiet() {
		return
	}
	w.checking = true
	shown := w.shows
	folders := w.cur.Settings.Folders
	w.run(func(context.Context) func() {
		found := w.app.Look(folders)
		return func() {
			w.checking = false
			// Otherwise something else is under way, or was done
			// meanwhile, which looked too.
			if w.quiet() && w.shows == shown {
				w.foldersChecked(found)
			}
		}
	})
}

// foldersChecked shows which folders are missing now, and says what is new
// about them. While sharing, it has gosftpd look too when that finds
// something else than when it did last.
func (w *Window) foldersChecked(found app.Found) {
	if !reflect.DeepEqual(w.cur.Unshared, found.Unshared) {
		w.setUnshared(found.Unshared)
	}
	w.cur.Dirs = found.Dirs
	switch {
	case w.state == sharing && found.Stale:
		w.do(change{look: true, run: func(ctx context.Context, _ app.Current) (app.Change, error) { return w.app.Recheck(ctx) }})
	case w.unread != unread{}: // gosftpd still has the ones of before
		if news, _ := w.news(false); news != "" {
			w.fail(news+" But "+w.unread.why, w.unread.more)
		}
	default:
		w.serves.cur.Dirs = found.Dirs
		var c app.Change
		if !w.retell { // else the details are those of an error that is no more
			c.Warnings = w.more.ToPlainText()
		}
		w.tell(w.now(), c)
	}
}

// looked says what is new about the folders once gosftpd was asked to look
// too: before is what it served until then.
func (w *Window) looked(before served, c app.Change, err error) {
	was := w.unread
	w.heard(c)
	w.updateEnabled()
	unknown := !c.Reloaded && unreadBy(c) == unread{}
	switch {
	case err == nil || w.state != sharing:
	case unknown:
		w.unread, w.retell = unread{"gosftpd could not be asked to look too: " + summary(err), commandOf(err)}, true
	case w.unread == unread{}: // what gosftpd read is no more, and nobody can read what is there now
		w.unread, w.retell = unread{"the configuration cannot be read: " + summary(err), commandOf(err)}, true
	}
	switch {
	case w.state != sharing || unknown && err == nil:
		// gosftpd stopped, or stops, which the status says. The next look
		// tells the rest.
	case w.unread != unread{}:
		text, _ := w.news(false)
		switch {
		case text != "":
			text += " But " + w.unread.why
		case w.unread != was: // it was asked again, and refused for something else
			if text = w.unread.why; !strings.HasPrefix(text, "gosftpd ") {
				text = strings.ToUpper(text[:1]) + text[1:]
			}
		default:
			return
		}
		w.fail(text, joinNonEmpty(w.unread.more, c.Warnings))
	default:
		w.tell(before, c)
	}
}

// tell says what is new about the folders now that gosftpd shares them as
// they are, or does not share, and c what it did for that: all that is not
// simply shared when the status said before that gosftpd had not read its
// configuration.
func (w *Window) tell(before served, c app.Change) {
	news, back := w.news(w.retell)
	if news == "" && w.retell {
		news = "gosftpd has read its configuration now, and what was changed applies."
	}
	w.retell = false
	if news != "" {
		w.applied(news, w.gain(before, back), c)
	}
}

// news says how it stands with the folders where that is something else than
// the status told last, or with again of all that are not simply shared.
// Those of back are shared again, or another one in their place now.
func (w *Window) news(again bool) (text string, back []string) {
	folders, others := w.cur.Settings.Folders, w.app.Replaced()
	told := map[string]standing{}
	another := map[string][]string{} // by when they are shared
	var opened, not []string
	for _, f := range folders {
		was, now := w.told[f.Name], w.standing(f.Name, others)
		if now != isShared && now != isAnother {
			told[f.Name] = now
		}
		switch {
		case now == was && !again:
		case now == isAnother, now == isApart:
			when := w.sharedWhen(f.Name)
			another[when] = append(another[when], f.Name)
		case now != isShared:
			not = append(not, f.Name)
		case was == isClosed || was == isReachable:
			opened = append(opened, f.Name)
		case was != isShared:
			back = append(back, f.Name)
		}
	}
	w.told = told
	w.app.Told(slices.Concat(another[sharedNow], another[sharedLater]))
	var said []string
	if len(opened) > 0 {
		said = append(said, "You may open "+folderNamed(opened)+" again.")
	}
	if len(back) > 0 {
		said = append(said, there(back))
	}
	for _, when := range []string{"", sharedNow, sharedLater, sharedAfter, notShared} {
		if names := another[when]; len(names) > 0 {
			said = append(said, replaced(names, when))
		}
	}
	if len(not) > 0 {
		said = append(said, cannotShare(folders, w.cur.Unshared, not))
	}
	if w.state == idle && len(said) > 0 && len(w.cur.Missing) == 0 {
		said = append(said, "Press Start sharing to share these folders again.")
	}
	return strings.Join(said, " "), slices.Concat(opened, back, another[sharedNow])
}

// without returns names less those of others.
func without(names, others []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(others, n) })
}

// common returns those of names that are among others.
func common(names, others []string) []string { return without(names, without(names, others)) }
