// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	qt "github.com/mappu/miqt/qt6"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// The people (M5b-04): the list of those of the configuration, the form
// for a new one, and the dialogs that ask about them.

// personRow is a person in the list.
type personRow struct {
	p        supervisor.Person
	w        *qt.QWidget
	access   *qt.QPushButton
	password *qt.QPushButton
	toggle   *qt.QPushButton // Disable or Enable
	remove   *qt.QPushButton
}

// permChoice is a choice of what a person may do in a folder: a
// permission preset of gosftpd, or none.
type permChoice struct{ value, label string }

var permChoices = []permChoice{
	{"", "No access"},
	{"read", "Read: download files"},
	{"upload", "Upload: add new files"},
	{"readwrite", "Read and write: download, upload, rename"},
	{"full", "Full: also delete"},
}

// permWords are the permission presets as the list of people shows them.
var permWords = map[string]string{"readwrite": "read and write"}

// onConflictChoices are the values of on_conflict in the order of their
// combo box, with what they mean.
var onConflictChoices = []permChoice{
	{"rename", "Keep both: the new file gets another name"},
	{"reject", "Refuse the upload"},
	{"overwrite", "Replace the old file"},
	{"version", "Replace it and keep the old one as a version"},
}

// pathsMove says how the person's paths change when their folders go
// from before to after, "" when they do not: gosftpd shows a person with
// one folder its files at the top, and a person with more each folder as
// a directory (ADR 0013, "Lifecycle").
func pathsMove(name string, before, after map[string]string) string {
	if len(before) == 0 || len(after) == 0 || (len(before) == 1) == (len(after) == 1) {
		return ""
	}
	if len(before) == 1 {
		folder := slices.Collect(maps.Keys(before))[0]
		return fmt.Sprintf("%s's files in %s move from the top to a directory: /report.pdf becomes /%s/report.pdf. Tell them, or their programs will not find the old paths.", name, folder, folder)
	}
	folder := slices.Collect(maps.Keys(after))[0]
	return fmt.Sprintf("%s keeps only %s, whose files move to the top: /%s/report.pdf becomes /report.pdf. Tell them, or their programs will not find the old paths.", name, folder, folder)
}

// showPeople lists the people of the configuration with what each may do.
func (w *Window) showPeople() {
	for _, r := range w.peopleRows {
		r.w.Hide()
		r.w.DeleteLater()
	}
	w.peopleRows = nil
	if len(w.cur.People) == 0 {
		w.people.SetText("Add the person who may connect.")
	} else {
		w.people.SetText("These people may connect. Add someone else below.")
	}
	for _, p := range w.cur.People {
		w.addPersonRow(p)
	}
}

func (w *Window) addPersonRow(p supervisor.Person) {
	r := &personRow{p: p, w: qt.NewQWidget2()}
	l := qt.NewQHBoxLayout2()
	l.SetContentsMargins(0, 0, 0, 0)
	r.w.SetLayout(l.QLayout)
	l.AddWidget2(newLabel(personText(p)).QWidget, 1)
	r.access = newButton("Access…", func() { w.editAccess(r.p) })
	r.access.SetAccessibleName("Access of " + p.Name)
	r.password = newButton("Password…", func() { w.newPassword(r.p) })
	r.password.SetAccessibleName("New password for " + p.Name)
	toggle := "Disable"
	if p.Status == "disabled" {
		toggle = "Enable"
	}
	r.toggle = newButton(toggle, func() { w.toggle(r.p) })
	r.toggle.SetAccessibleName(toggle + " " + p.Name)
	r.remove = newButton("Remove", func() { w.removePerson(r.p) })
	r.remove.SetAccessibleName("Remove " + p.Name)
	for _, b := range []*qt.QPushButton{r.access, r.password, r.toggle, r.remove} {
		l.AddWidget(b.QWidget)
	}
	w.peopleBox.AddWidget(r.w)
	r.w.Show() // as in addRow
	w.peopleRows = append(w.peopleRows, r)
}

// personText is a person as the list shows them: name, how they sign in,
// what they may do, and whether they are disabled.
func personText(p supervisor.Person) string {
	how := signIn(p)
	if len(how) == 0 {
		how = append(how, "no way to sign in")
	}
	access := "No folder"
	if len(p.Access) > 0 {
		parts := make([]string, 0, len(p.Access))
		for _, folder := range slices.Sorted(maps.Keys(p.Access)) {
			perm := p.Access[folder]
			if words, ok := permWords[perm]; ok {
				perm = words
			}
			parts = append(parts, folder+": "+perm)
		}
		access = strings.Join(parts, ", ")
	}
	s := fmt.Sprintf("%s (%s). %s", p.Name, strings.Join(how, " or "), access)
	switch p.Status {
	case "disabled":
		s += ". Disabled"
	case "expired": // set by hand
		s += ". Expired: they may no longer log in"
	}
	return s
}

// signIn is what the person signs in with.
func signIn(p supervisor.Person) []string {
	var how []string
	if p.Password {
		how = append(how, "password")
	}
	if p.Keys > 0 {
		how = append(how, "public key")
	}
	return how
}

// accessForm is a dialog that asks what a person may do in each folder.
type accessForm struct {
	dlg    *qt.QDialog
	combos []*qt.QComboBox // by folder, in the order of the configuration
	ok     *qt.QPushButton
	choice func() map[string]string // folder name to permissions
}

// newAccessForm builds the dialog for the person named name, who may do
// access now. isNew is set for a person who is added: they need a folder.
func (w *Window) newAccessForm(name string, folders []supervisor.Folder, access map[string]string, isNew bool) *accessForm {
	f := &accessForm{dlg: qt.NewQDialog(w.win.QWidget)}
	f.dlg.SetWindowTitle("Access of " + name)
	l := qt.NewQVBoxLayout2()
	f.dlg.SetLayout(l.QLayout)
	intro := fmt.Sprintf("What %s may do in each folder", name)
	if isNew {
		intro += ", at least one"
	}
	if slices.ContainsFunc(folders, func(f supervisor.Folder) bool { return f.ReadOnly }) {
		intro += ". In a read-only folder nobody changes anything, whatever you choose"
	}
	l.AddWidget(newLabel(intro + ":").QWidget)
	form := qt.NewQFormLayout2()
	values := make([][]string, len(folders))
	f.choice = func() map[string]string {
		m := map[string]string{}
		for i, c := range f.combos {
			if v := values[i][c.CurrentIndex()]; v != "" {
				m[folders[i].Name] = v
			}
		}
		return m
	}
	for n, folder := range folders {
		c := newComboBox()
		for _, ch := range permChoices {
			c.AddItem(ch.label)
			values[n] = append(values[n], ch.value)
		}
		cur := access[folder.Name]
		i := slices.Index(values[n], cur)
		if i < 0 { // set by hand: kept unless changed
			c.AddItem("As set by hand: " + cur)
			values[n] = append(values[n], cur)
			i = len(values[n]) - 1
		}
		c.SetCurrentIndex(i)
		text := folder.Name
		if folder.ReadOnly {
			text += " (read only)"
		}
		c.SetAccessibleName(text)
		c.OnCurrentIndexChanged(func(int) { f.ok.SetEnabled(!isNew || len(f.choice()) > 0) })
		label := newLabel(text + ":")
		label.SetWordWrap(false)
		label.SetBuddy(c.QWidget)
		form.AddRow(label.QWidget, c.QWidget)
		f.combos = append(f.combos, c)
	}
	l.AddLayout(form.QLayout)
	buttons := qt.NewQDialogButtonBox7(qt.QDialogButtonBox__Ok|qt.QDialogButtonBox__Cancel, f.dlg.QWidget)
	buttons.OnAccepted(f.dlg.Accept)
	buttons.OnRejected(f.dlg.Reject)
	l.AddWidget(buttons.QWidget)
	f.ok = buttons.Button(qt.QDialogButtonBox__Ok)
	f.ok.SetEnabled(!isNew || len(access) > 0)
	return f
}

// askAccessForm asks with an accessForm: Window.askAccess, which tests
// replace. ok is false when the person cancelled.
func (w *Window) askAccessForm(name string, folders []supervisor.Folder, access map[string]string, isNew bool) (chosen map[string]string, ok bool) {
	f := w.newAccessForm(name, folders, access, isNew)
	defer f.dlg.DeleteLater()
	if w.exec(f.dlg) != int(qt.QDialog__Accepted) {
		return nil, false
	}
	return f.choice(), true
}

// newAccess is what a new person may do: with one folder, upload to it or
// read it; with more, what the window asks for each. ok is false when
// that was cancelled.
func (w *Window) newAccess(name string, folders []supervisor.Folder) (access map[string]string, ok bool) {
	if len(folders) == 1 {
		return app.FullAccess(folders), true
	}
	if access, ok = w.askAccess(name, folders, nil, true); !ok || len(access) == 0 {
		w.setStatus("Nothing was changed.")
		return nil, false
	}
	return access, true
}

// editAccess asks what the person may do in each folder.
func (w *Window) editAccess(p supervisor.Person) {
	if access, ok := w.askAccess(p.Name, w.cur.Settings.Folders, p.Access, false); ok {
		w.applyAccess(p, access)
	}
}

// applyAccess writes what the person may do: folder name to permissions.
func (w *Window) applyAccess(p supervisor.Person, access map[string]string) {
	if maps.Equal(access, p.Access) {
		return
	}
	if move := pathsMove(p.Name, p.Access, access); move != "" && !w.confirm("Change the paths of "+p.Name+"?", move) {
		return
	}
	done := fmt.Sprintf("Changed what %s may do.", p.Name)
	if w.cur.Settings.OnConflict == "overwrite" && slices.Contains(slices.Collect(maps.Values(access)), "upload") {
		done += " " + cannotReplace([]string{p.Name})
	}
	w.do(change{done: done, run: func(ctx context.Context, cur app.Current) (app.Change, error) {
		return w.app.SetAccess(ctx, cur, p.Name, access)
	}})
}

// passwordForm is the dialog that asks for a new password for a person,
// typed or generated.
type passwordForm struct {
	dlg    *qt.QDialog
	intro  *qt.QLabel
	field  *qt.QLineEdit
	warned bool // it says that OK may end their connection
}

func (w *Window) newPasswordForm(p supervisor.Person) *passwordForm {
	f := &passwordForm{dlg: qt.NewQDialog(w.win.QWidget), field: qt.NewQLineEdit2(), warned: p.Password && w.cuts() && slices.Contains(w.who, p.Name)}
	f.dlg.SetWindowTitle("New password for " + p.Name)
	l := qt.NewQVBoxLayout2()
	f.dlg.SetLayout(l.QLayout)
	intro := fmt.Sprintf("The new password for %s. A public key they have keeps working.", p.Name)
	if f.warned {
		intro += fmt.Sprintf(" %s is connected: if they signed in with the old password, OK ends their connection at once, and a transfer under way is cut off.", p.Name)
	}
	f.intro = newLabel(intro)
	l.AddWidget(f.intro.QWidget)
	row := qt.NewQHBoxLayout2()
	f.field.SetEchoMode(qt.QLineEdit__Password)
	f.field.SetAccessibleName("New password")
	gen := newButton("Generate…", func() {
		pw := supervisor.GeneratePassword()
		f.field.SetText(pw)
		w.showGenerated(p.Name, pw)
	})
	gen.SetAccessibleName("Generate a password")
	row.AddWidget(f.field.QWidget)
	row.AddWidget(gen.QWidget)
	l.AddLayout(row.QLayout)
	buttons := qt.NewQDialogButtonBox7(qt.QDialogButtonBox__Ok|qt.QDialogButtonBox__Cancel, f.dlg.QWidget)
	buttons.OnAccepted(f.dlg.Accept)
	buttons.OnRejected(f.dlg.Reject)
	l.AddWidget(buttons.QWidget)
	return f
}

// newPassword asks for a new password for the person.
func (w *Window) newPassword(p supervisor.Person) {
	f := w.newPasswordForm(p)
	ok := w.exec(f.dlg) == int(qt.QDialog__Accepted)
	pw := f.field.Text()
	f.field.SetText("")
	f.dlg.DeleteLater()
	if !ok {
		w.oldPassword(p)
		return
	}
	w.applyPassword(p, pw, f.warned)
}

// oldPassword says that the person has no new password: they may have
// been sent the one that was generated.
func (w *Window) oldPassword(p supervisor.Person) {
	if p.Password {
		w.setStatus(fmt.Sprintf("Nothing was changed: %s signs in with the old password.", p.Name))
	} else {
		w.setStatus(fmt.Sprintf("Nothing was changed: %s has no password.", p.Name))
	}
}

// applyPassword gives the person a new password. warned is whether the
// window said already that this may end their connection.
func (w *Window) applyPassword(p supervisor.Person, pw string, warned bool) {
	if err := supervisor.CheckPassword(pw); err != nil {
		w.fail(err.Error(), "")
		return
	}
	if p.Password && !warned && !w.mayCut(p.Name, "Change the password of "+p.Name+"?", " if they signed in with the old password") {
		w.oldPassword(p)
		return
	}
	w.do(change{
		done:     p.Name + " has a new password.",
		rewrites: w.cur.PasswordRewrites(),
		run: func(ctx context.Context, cur app.Current) (app.Change, error) {
			return w.app.SetPassword(ctx, cur, p.Name, pw)
		},
	})
}

// mayCut asks before a change that ends the connections of the person
// named name, when they are connected.
func (w *Window) mayCut(name, question, when string) bool {
	return !w.cuts() || !slices.Contains(w.who, name) || w.confirm(question, endsNow(name, when))
}

// endsNow says that a change ends the connection of the person named name;
// when is on what condition, "" for none.
func endsNow(name, when string) string {
	return fmt.Sprintf("%s is connected. Their connection ends at once%s, and a transfer under way is cut off.", name, when)
}

// cuts reports whether gosftpd ends the connections of people who may not
// sign in any more: always, unless that was turned off by hand.
func (w *Window) cuts() bool {
	return !slices.Contains(w.cur.ByHand, "reload.disconnect_removed_users")
}

// toggle disables or enables the person.
func (w *Window) toggle(p supervisor.Person) {
	if p.Status == "disabled" {
		done := p.Name + " may log in again."
		if expired(p, time.Now()) { // set by hand
			done = p.Name + " is no longer disabled, but their access has expired: they may not log in."
		}
		w.do(change{done: done, run: func(ctx context.Context, cur app.Current) (app.Change, error) {
			return w.app.Enable(ctx, cur, p.Name)
		}})
		return
	}
	if !w.mayCut(p.Name, "Disable "+p.Name+"?", "") {
		return
	}
	w.do(change{done: p.Name + " may no longer log in.", run: func(ctx context.Context, _ app.Current) (app.Change, error) {
		return w.app.Disable(ctx, p.Name)
	}})
}

// expired reports whether the person's access has an end, and has passed it.
func expired(p supervisor.Person, now time.Time) bool {
	if p.Expires == nil {
		return false
	}
	end, err := time.Parse(time.RFC3339, *p.Expires)
	return err == nil && !now.Before(end)
}

func (w *Window) removePerson(p supervisor.Person) {
	text := p.Name + " may no longer log in."
	if w.cuts() && slices.Contains(w.who, p.Name) {
		text += " " + endsNow(p.Name, "")
	}
	if !w.confirm("Remove "+p.Name+"?", text+" To let them in again, add them again.") {
		return
	}
	w.do(change{done: fmt.Sprintf("Removed %s.", p.Name), run: func(ctx context.Context, _ app.Current) (app.Change, error) {
		return w.app.Remove(ctx, p.Name)
	}})
}

// addPerson adds the person of the form at once.
func (w *Window) addPerson() {
	p := w.form().Person
	if p.Empty() {
		w.fail("Fill in the person's name, and a password or their public key.", "")
		w.focus(w.name.QWidget)
		return
	}
	if err := p.Check(w.cur); err != nil {
		w.refused(err)
		return
	}
	var ok bool
	if p.Access, ok = w.newAccess(p.Name, w.cur.Settings.Folders); !ok {
		return
	}
	done := fmt.Sprintf("Added %s.", p.Name)
	if w.state == sharing {
		done = fmt.Sprintf("Added %s: the connection details are theirs now, to copy and send.", p.Name)
	}
	w.do(change{
		done:     done,
		rewrites: p.Password != "" && w.cur.PasswordRewrites(),
		run: func(ctx context.Context, cur app.Current) (app.Change, error) {
			return w.app.AddPerson(ctx, cur, p)
		},
		then: func() {
			w.clearPerson(p)
			if w.state == sharing {
				w.showUser(p.Name)
				w.toDetails()
			}
		},
	})
}

// clearPerson empties the form of the person p, who was added, unless
// someone else is being filled in already.
func (w *Window) clearPerson(p app.NewPerson) {
	if now := w.form().Person; now.Name == p.Name && now.Password == p.Password && now.Key == p.Key {
		w.name.SetText("")
		w.password.SetText("")
		w.key.SetText("")
	}
}

// nameHint says which names may be used, or which one to use instead of
// name.
func nameHint(name string) string {
	if name == "" || supervisor.CheckName(name) == nil {
		return "A name has " + supervisor.NameRule + "."
	}
	hint := "This name cannot be used. A name has " + supervisor.NameRule + "."
	if n := supervisor.SuggestName(name); n != "" {
		hint += " Try " + n + "."
	}
	return hint
}

// setOnConflict writes what an upload to an existing file does.
func (w *Window) setOnConflict(i int) {
	if i < 0 || i >= len(onConflictChoices) {
		return
	}
	ch := onConflictChoices[i]
	done := "Uploads to an existing file: " + strings.ToLower(ch.label[:1]) + ch.label[1:] + "."
	if ch.value == "overwrite" {
		done += " " + replaceRisk
	}
	if !w.cur.Configured {
		if ch.value == "overwrite" {
			done += " A person who may only upload, as a new one does, cannot replace files: their upload is refused. " +
				"Once you share, press Access… next to the name to let them."
		}
		w.setStatus(done)
		return
	}
	if ch.value == w.cur.Settings.OnConflict {
		return
	}
	if only := uploadOnly(w.cur); ch.value == "overwrite" && len(only) > 0 {
		done += " " + cannotReplace(only)
	}
	if len(w.who) > 0 {
		done += fmt.Sprintf(" %s connected: for them it applies once they connect again.", isAre(w.who))
	}
	w.do(change{done: done, rewrites: true, run: func(ctx context.Context, cur app.Current) (app.Change, error) {
		return w.app.SetOnConflict(ctx, cur, ch.value)
	}})
}

// replaceRisk is what on_conflict overwrite can cost: gosftpd empties the
// old file when the upload over it begins.
const replaceRisk = "If such an upload breaks off, the old file is gone and only a part of the new one is there. " +
	"To be safe from that, choose to keep the old one as a version."

// uploadOnly are the people who may only upload to a folder: with
// on_conflict overwrite, gosftpd refuses their uploads to an existing
// file.
func uploadOnly(cur app.Current) []string {
	var names []string
	for _, p := range cur.People {
		if access, ok := effective(cur, p.Name); ok && slices.Contains(slices.Collect(maps.Values(access)), "upload") {
			names = append(names, p.Name)
		}
	}
	return names
}

// cannotReplace says that the people of names, who may only upload, are
// refused under on_conflict overwrite.
func cannotReplace(names []string) string {
	return listed(names) + " may only upload, so cannot replace files: such an upload is refused. To let them, press Access… next to the name and choose Read and write."
}
