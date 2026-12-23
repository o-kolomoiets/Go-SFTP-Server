// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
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
// Find… when it is not.
func (w *Window) markFound(r *folderRow) {
	text := fmt.Sprintf("%s: %s", r.folder.Name, r.folder.Path)
	if r.folder.PerPerson() {
		text += " (a folder of their own for each person)"
	}
	missing := slices.Contains(w.cur.Missing, r.folder.Name)
	if missing {
		text += " (not found)"
	}
	r.label.SetText(text)
	r.find.SetVisible(missing)
}

// setMissing marks the folders that were not found.
func (w *Window) setMissing(names []string) {
	w.cur.Missing = names
	for _, r := range w.folders {
		w.markFound(r)
	}
	w.updateEnabled()
}

// notFound says that the folders of names are missing, and what to do.
func notFound(folders []supervisor.Folder, names []string) string {
	var text string
	them := "them"
	if len(names) == 1 {
		path := ""
		for _, f := range folders {
			if f.Name == names[0] {
				path = " at " + f.Dir()
			}
		}
		them = "it"
		text = fmt.Sprintf("The folder %s was not found%s. If you moved or renamed it, press Find… next to it; "+
			"if it is on a disk that is not connected, connect it", names[0], path)
	} else {
		text = fmt.Sprintf("The folders %s were not found. If you moved or renamed them, press Find… next to each; "+
			"if they are on a disk that is not connected, connect it", listed(names))
	}
	if len(folders) > len(names) { // one has to stay
		text += "; to share without " + them + ", press Remove"
	}
	return text + "."
}

// replaced says that other directories stand where the folders of names
// were.
func replaced(names []string) string {
	if len(names) == 1 {
		return names[0] + " is another folder now, of the same name and place: that one is shared from now on."
	}
	return listed(names) + " are other folders now, of the same names and places: those are shared from now on."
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

// placeholder reports whether path cannot be shared because of its name,
// which would stand for the person who connects, and says so.
func (w *Window) placeholder(path string) bool {
	if filepath.Base(path) != supervisor.UserPlaceholder {
		return false
	}
	w.fail(path+" cannot be shared under this name, which stands for the person who connects: rename the folder first.", "")
	return true
}

// AddFolder adds the folder at path to the list, which people may upload
// to.
func (w *Window) AddFolder(path string) {
	path = filepath.Clean(path)
	if w.placeholder(path) {
		return
	}
	names := make([]string, 0, len(w.folders))
	for _, r := range w.folders {
		if r.folder.Path == path {
			w.setStatus(fmt.Sprintf("%s is shared already, as %s.", path, r.folder.Name))
			return
		}
		names = append(names, r.folder.Name)
	}
	name := app.FolderName(path, names)
	if name != filepath.Base(path) {
		var ok bool
		if name, ok = w.askName(path, name, names); !ok {
			w.setStatus("Nothing was changed.")
			return
		}
	}
	f := supervisor.Folder{Name: name, Path: path}
	added := fmt.Sprintf("Added %s as %s.", path, f.Name)
	if !w.cur.Configured {
		w.addRow(f)
		w.updateEnabled()
		w.orderTabs()
		w.setStatus(added)
		return
	}
	if len(w.cur.People) > 0 {
		added += " Nobody may use it yet: press Access… next to a name."
	}
	w.setFolders(append(w.listedFolders(), f), added)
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
	f.dlg.SetLayout(l.QLayout)
	l.AddWidget(newLabel(fmt.Sprintf("The name that people see for %s:", path)).QWidget)
	f.field.SetAccessibleName("Name of the folder")
	f.field.SelectAll()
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
	if !w.cur.Configured || r.folder.ReadOnly == (r.access.CurrentIndex() == accessRead) {
		return
	}
	done := fmt.Sprintf("People may upload to %s, if their access allows it.", r.folder.Name)
	if !r.folder.ReadOnly {
		done = r.folder.Name + " is read-only."
		var only []string // who can do nothing with it any more
		for _, p := range w.cur.People {
			if p.Access[r.folder.Name] == "upload" {
				only = append(only, p.Name)
			}
		}
		if len(only) > 0 {
			done += fmt.Sprintf(" %s may only upload to it, and now can neither upload nor download: to let them download, press Access… next to the name and choose Read.", listed(only))
		}
	}
	w.setFolders(w.listedFolders(), done)
}

// removeSharedFolder stops sharing a folder of the configuration, after
// asking when people have it.
func (w *Window) removeSharedFolder(r *folderRow) {
	var who, moves, nothing []string
	for _, p := range w.cur.People {
		if _, ok := p.Access[r.folder.Name]; !ok {
			continue
		}
		who = append(who, p.Name)
		after := maps.Clone(p.Access)
		delete(after, r.folder.Name)
		if len(after) == 0 {
			nothing = append(nothing, p.Name)
		}
		if move := pathsMove(p.Name, p.Access, after); move != "" {
			moves = append(moves, move)
		}
	}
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
	w.busy = true
	w.updateEnabled()
	w.run(func(context.Context) func() {
		found := w.app.Look([]supervisor.Folder{r.folder})
		return func() {
			w.busy = false
			w.updateEnabled()
			switch {
			case w.quitDone: // the window was closed meanwhile
				w.afterChange()
			case len(found.Missing) == 0: // it is back
				found.Missing = without(w.cur.Missing, []string{r.folder.Name})
				w.foldersChecked(found)
			default:
				where := "Where is the folder " + r.folder.Name + " now?"
				if r.folder.PerPerson() {
					where = "Where is the folder now that holds those of each person in " + r.folder.Name + "?"
				}
				if path := w.askFolder(where); path != "" {
					w.moveFolder(r.folder, path)
				}
			}
		}
	})
}

// moveFolder shares the folder at path as f, which was not found: the
// people who may use it keep their access.
func (w *Window) moveFolder(f supervisor.Folder, path string) {
	path = filepath.Clean(path)
	if w.placeholder(path) {
		return
	}
	moved := path
	if f.PerPerson() { // path is the directory that holds those of the people
		moved = filepath.Join(path, supervisor.UserPlaceholder)
	}
	folders := w.listedFolders()
	i := slices.IndexFunc(folders, func(o supervisor.Folder) bool { return o.Name == f.Name })
	if i < 0 {
		return
	}
	if folders[i].Path == moved { // back meanwhile, or the next check tells
		w.checkFolders()
		return
	}
	if j := slices.IndexFunc(folders, func(o supervisor.Folder) bool { return o.Path == moved }); j >= 0 {
		w.fail(fmt.Sprintf("%s is shared already, as %s. Choose the folder %s, or remove it.", path, folders[j].Name, f.Name), "")
		return
	}
	folders[i].Path = moved
	w.setFolders(folders, fmt.Sprintf("Found %s at %s. The people who may use it keep their access.", f.Name, path))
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

// foldersChecked shows which folders are missing now, and tells of those
// that were there before, are there again or are others now. While
// sharing, it has gosftpd look too.
func (w *Window) foldersChecked(found app.Found) {
	gone, back := without(found.Missing, w.cur.Missing), without(w.cur.Missing, found.Missing)
	if len(gone) == 0 && len(back) == 0 && !found.Stale {
		return
	}
	w.setMissing(found.Missing)
	var said []string
	if len(back) > 0 {
		said = append(said, there(back))
	}
	if len(found.Replaced) > 0 {
		said = append(said, replaced(found.Replaced))
	}
	if len(gone) == 0 && len(said) == 0 { // a disk that gave no answer has given one
		gone = found.Missing
	}
	if len(gone) > 0 {
		said = append(said, notFound(w.cur.Settings.Folders, gone))
	}
	if w.state == idle && len(found.Missing) == 0 {
		said = append(said, "Press Start sharing to share these folders again.")
	}
	done := strings.Join(said, " ")
	if w.state == sharing && (found.Stale || len(back) > 0) {
		w.do(change{done: done, run: func(ctx context.Context, _ app.Current) (app.Change, error) { return w.app.Recheck(ctx) }})
		return
	}
	w.setStatus(done)
}

// without returns names less those of others.
func without(names, others []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(others, n) })
}
