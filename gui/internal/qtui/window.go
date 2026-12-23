// SPDX-License-Identifier: Apache-2.0

//go:build unix

// Package qtui is the window of gosftpd-gui in Qt 6 Widgets through miqt:
// the only package that knows the toolkit (ADR 0013). What the window
// does is in package app; this package lays it out and runs app's calls
// off the Qt main thread, which keeps every widget.
package qtui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// state is what the window is doing.
type state int

const (
	loading    state = iota // reading the configuration
	idle                    // not sharing
	working                 // writing the configuration, starting gosftpd
	sharing                 // gosftpd serves
	stopping                // gosftpd stops
	restarting              // gosftpd stops and starts again (Restart now)
	broken                  // the configuration could not be read: nothing may change it
)

// Options are the window's command-line options.
type Options struct {
	// StartSharing starts sharing once the configuration is read, as the
	// Start sharing button does, if a folder was shared before.
	StartSharing bool
}

// Window is the main window: the "Share a folder" screen.
type Window struct {
	app  *app.App
	opts Options
	win  *qt.QMainWindow

	folders     []*folderRow
	folderRows  *qt.QVBoxLayout
	noFolder    *qt.QLabel
	addFolder   *qt.QPushButton
	people      *qt.QLabel
	peopleBox   *qt.QVBoxLayout
	peopleRows  []*personRow
	addPersonB  *qt.QPushButton
	name        *qt.QLineEdit
	usePassword *qt.QRadioButton
	useKey      *qt.QRadioButton
	password    *qt.QLineEdit
	generate    *qt.QPushButton
	key         *qt.QLineEdit
	port        *qt.QSpinBox
	onConflict  *qt.QComboBox

	start      *qt.QPushButton
	stop       *qt.QPushButton
	stopNow    *qt.QPushButton
	restartNow *qt.QPushButton

	details *qt.QGroupBox
	fields  map[string]*qt.QLineEdit
	userBox *qt.QComboBox // the user of the details: who may sign in

	actState     *qt.QLabel
	actFilter    *qt.QLineEdit
	actClear     *qt.QPushButton
	actTable     *qt.QTableWidget
	actEmpty     *qt.QLabel
	actWarnings  *qt.QPlainTextEdit
	actWarnLabel *qt.QLabel
	snap         app.Snapshot // the activity, as last read
	actShown     string       // which entries the table shows (entriesKey)
	actStateBare string       // the state shown, without who is connected

	connected *qt.QLabel
	status    *qt.QLabel
	more      *qt.QPlainTextEdit
	poll      *qt.QTimer

	cur   app.Current
	state state
	// unsaved are the folders as the list shows them while they differ
	// from the configuration, which cannot be written while a folder is
	// not found; nil otherwise.
	unsaved  []supervisor.Folder
	user     string             // the user of the connection details, "" for nobody
	users    []string           // the users they offer (userBox)
	shown    supervisor.Details // the connection details shown
	who      []string           // who is connected, as last shown
	quitDone bool               // quit once gosftpd has exited
	// closing is set when the window is closed while a start is under
	// way, for the job off the main thread not to start gosftpd.
	closing atomic.Bool
	// busy is set while a change of people or folders runs.
	busy bool
	// offerRestart shows Restart now: a change applies only once gosftpd
	// starts again, or people connected keep their old access.
	offerRestart bool
	// confirm asks a yes or no question (askYesNo; tests replace it).
	confirm func(title, text string) bool
	// askFolder asks for a folder and returns its path, "" for none
	// (tests replace it).
	askFolder func(title string) string
	// quit ends the program (tests replace it).
	quit func()
}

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

// detail is a line of the connection details, with the accessible name
// of its Copy button.
type detail struct{ key, label string }

var detailLines = []detail{
	{"host", "Host"},
	{"addresses", "This computer's addresses"},
	{"port", "Port"},
	{"user", "User"},
	{"fingerprint", "Host key fingerprint"},
	{"known_hosts", "known_hosts line"},
	{"command", "Command"},
}

// newLabel is a label that shows text as it is. Qt takes a text that looks
// like HTML for markup: names, paths and messages could change how the
// window looks, or make Qt read a file.
func newLabel(text string) *qt.QLabel {
	l := qt.NewQLabel2()
	l.SetTextFormat(qt.PlainText)
	l.SetWordWrap(true)
	l.SetText(text)
	return l
}

// New builds the window for a. It reads the configuration once it is
// shown.
func New(a *app.App, opts Options) *Window {
	w := &Window{app: a, opts: opts, fields: map[string]*qt.QLineEdit{}}
	w.confirm = w.askYesNo
	w.askFolder = func(title string) string {
		home, _ := os.UserHomeDir()
		return qt.QFileDialog_GetExistingDirectory3(w.win.QWidget, title, home)
	}
	w.quit = qt.QCoreApplication_Quit
	w.win = qt.NewQMainWindow2()
	w.win.SetWindowTitle("gosftpd: share a folder")
	central := qt.NewQWidget2()
	page := qt.NewQVBoxLayout2()
	central.SetLayout(page.QLayout)
	scroll := qt.NewQScrollArea2()
	scroll.SetWidgetResizable(true)
	// It takes the focus, for keyboard scrolling: a screen reader names it.
	scroll.SetAccessibleName("Share a folder")
	scroll.SetWidget(central)
	w.win.SetCentralWidget(scroll.QWidget)

	page.AddWidget(newLabel("Share folders on this computer with people you choose. " +
		"They connect with an SFTP program, such as FileZilla, WinSCP or sftp, using the details shown once sharing starts.").QWidget)

	page.AddWidget(w.buildFolders().QWidget)
	page.AddWidget(w.buildPeople().QWidget)
	page.AddWidget(w.buildServer().QWidget)

	buttons := qt.NewQHBoxLayout2()
	w.start = qt.NewQPushButton3("Start sharing")
	w.start.OnClicked(w.startSharing)
	w.stop = qt.NewQPushButton3("Stop sharing")
	w.stop.OnClicked(func() { w.stopSharing(false) })
	w.stopNow = qt.NewQPushButton3("Stop now")
	w.stopNow.SetAccessibleDescription("Ends the connections still open")
	w.stopNow.OnClicked(func() { w.stopSharing(true) })
	w.restartNow = qt.NewQPushButton3("Restart now")
	w.restartNow.SetAccessibleDescription("Starts the server again to apply the last change")
	w.restartNow.OnClicked(func() { w.restart(true) })
	buttons.AddWidget(w.start.QWidget)
	buttons.AddWidget(w.stop.QWidget)
	buttons.AddWidget(w.stopNow.QWidget)
	buttons.AddWidget(w.restartNow.QWidget)
	buttons.AddStretch()
	page.AddLayout(buttons.QLayout)

	page.AddWidget(w.buildDetails().QWidget)
	page.AddWidget(w.buildActivity().QWidget)

	w.status = newLabel("")
	w.status.SetTextInteractionFlags(qt.TextSelectableByMouse | qt.TextSelectableByKeyboard)
	page.AddWidget(w.status.QWidget)
	w.more = qt.NewQPlainTextEdit2()
	w.more.SetReadOnly(true)
	w.more.SetAccessibleName("Details of the last message")
	w.more.SetVisible(false)
	page.AddWidget(w.more.QWidget)
	page.AddStretch()

	w.poll = qt.NewQTimer2(w.win.QObject)
	w.poll.OnTimeout(w.pollActivity)

	w.win.OnCloseEvent(w.closeEvent)
	w.setState(loading)
	return w
}

func (w *Window) buildFolders() *qt.QGroupBox {
	box := qt.NewQGroupBox3("Folders")
	l := qt.NewQVBoxLayout2()
	box.SetLayout(l.QLayout)
	w.noFolder = newLabel("No folder yet: add the folder people may upload to or read from.")
	l.AddWidget(w.noFolder.QWidget)
	w.folderRows = qt.NewQVBoxLayout2()
	l.AddLayout(w.folderRows.QLayout)
	l.AddWidget(newLabel("A person with one folder sees its files at the top. A person with more sees each folder as a directory with the name shown.").QWidget)
	w.addFolder = qt.NewQPushButton3("Add folder…")
	w.addFolder.OnClicked(w.chooseFolder)
	row := qt.NewQHBoxLayout2()
	row.AddWidget(w.addFolder.QWidget)
	row.AddStretch()
	l.AddLayout(row.QLayout)
	return box
}

func (w *Window) buildPeople() *qt.QGroupBox {
	box := qt.NewQGroupBox3("People")
	l := qt.NewQVBoxLayout2()
	box.SetLayout(l.QLayout)
	w.people = newLabel("")
	l.AddWidget(w.people.QWidget)
	w.peopleBox = qt.NewQVBoxLayout2()
	l.AddLayout(w.peopleBox.QLayout)

	form := qt.NewQFormLayout2()
	w.name = qt.NewQLineEdit2()
	w.name.SetAccessibleName("Name")
	w.name.SetPlaceholderText("for example partner")
	form.AddRow3("Name:", w.name.QWidget)

	how := qt.NewQHBoxLayout2()
	w.usePassword = qt.NewQRadioButton3("Password")
	w.useKey = qt.NewQRadioButton3("Public key")
	w.usePassword.SetChecked(true)
	w.usePassword.OnToggled(func(bool) { w.updateEnabled() })
	how.AddWidget(w.usePassword.QWidget)
	how.AddWidget(w.useKey.QWidget)
	how.AddStretch()
	form.AddRow4("Signs in with:", how.QLayout)

	pw := qt.NewQHBoxLayout2()
	w.password = qt.NewQLineEdit2()
	w.password.SetEchoMode(qt.QLineEdit__Password)
	w.password.SetAccessibleName("Password")
	w.generate = qt.NewQPushButton3("Generate…")
	w.generate.SetAccessibleName("Generate a password")
	w.generate.OnClicked(w.generatePassword)
	pw.AddWidget(w.password.QWidget)
	pw.AddWidget(w.generate.QWidget)
	form.AddRow4("Password:", pw.QLayout)

	w.key = qt.NewQLineEdit2()
	w.key.SetAccessibleName("Public key")
	w.key.SetPlaceholderText("ssh-ed25519 AAAA… (their public key, never a private key)")
	form.AddRow3("Public key:", w.key.QWidget)
	l.AddLayout(form.QLayout)
	w.addPersonB = qt.NewQPushButton3("Add person")
	w.addPersonB.SetAccessibleDescription("Adds the person at once, with access to every folder")
	w.addPersonB.OnClicked(w.addPerson)
	row := qt.NewQHBoxLayout2()
	row.AddWidget(w.addPersonB.QWidget)
	row.AddStretch()
	l.AddLayout(row.QLayout)
	return box
}

func (w *Window) buildServer() *qt.QGroupBox {
	box := qt.NewQGroupBox3("Server")
	form := qt.NewQFormLayout2()
	box.SetLayout(form.QLayout)
	w.port = qt.NewQSpinBox2()
	w.port.SetRange(1, 65535)
	w.port.SetValue(app.DefaultPort)
	w.port.SetAccessibleName("Port")
	w.port.SetMaximumWidth(120)
	form.AddRow3("Port:", w.port.QWidget)
	w.onConflict = qt.NewQComboBox2()
	for _, ch := range onConflictChoices {
		w.onConflict.AddItem(ch.label)
	}
	w.onConflict.SetAccessibleName("When an upload has the name of an existing file")
	w.onConflict.OnActivated(w.setOnConflict)
	form.AddRow3("When an upload has the name of an existing file:", w.onConflict.QWidget)
	return box
}

func (w *Window) buildDetails() *qt.QGroupBox {
	w.details = qt.NewQGroupBox3("Connection details")
	l := qt.NewQVBoxLayout2()
	w.details.SetLayout(l.QLayout)
	l.AddWidget(newLabel("Send these to the people who connect, to each with their own user. " +
		"People on this network can use one of the addresses instead of the host. " +
		"The fingerprint lets them check that they reach this computer.").QWidget)
	form := qt.NewQFormLayout2()
	for _, d := range detailLines {
		lower := strings.ToLower(d.label[:1]) + d.label[1:]
		row := qt.NewQHBoxLayout2()
		var text func() string
		label := newLabel(d.label + ":")
		label.SetWordWrap(false)
		if d.key == "user" {
			w.userBox = qt.NewQComboBox2()
			w.userBox.SetAccessibleName(d.label)
			w.userBox.OnActivated(func(i int) { w.showUser(w.userBox.ItemText(i)) })
			// A screen reader takes what it is for from its label (addRow).
			label.SetBuddy(w.userBox.QWidget)
			row.AddWidget2(w.userBox.QWidget, 1)
			text = func() string { return w.user }
		} else {
			field := qt.NewQLineEdit2()
			field.SetReadOnly(true)
			field.SetAccessibleName(d.label)
			row.AddWidget(field.QWidget)
			w.fields[d.key] = field
			text = field.Text
		}
		copyButton := qt.NewQPushButton3("Copy")
		copyButton.SetAccessibleName("Copy " + lower)
		copyButton.OnClicked(func() {
			t := text()
			if t == "" {
				w.setStatus("There is nothing to copy.")
				return
			}
			qt.QGuiApplication_Clipboard().SetText(t)
			w.setStatus(fmt.Sprintf("Copied the %s. Other programs can read what you copy.", strings.TrimPrefix(lower, "this ")))
		})
		row.AddWidget(copyButton.QWidget)
		form.AddRow2(label.QWidget, row.QLayout)
	}
	w.fields["addresses"].SetPlaceholderText("none: this computer is not on a network")
	w.fields["command"].SetPlaceholderText("nobody can sign in: add or enable a person")
	l.AddLayout(form.QLayout)
	w.connected = newLabel("")
	l.AddWidget(w.connected.QWidget)
	w.details.SetVisible(false)
	return w.details
}

// Show shows the window and reads the configuration.
func (w *Window) Show() {
	w.win.Resize(720, 760)
	w.win.Show()
	w.setStatus("Reading the configuration…")
	w.run(func(ctx context.Context) func() {
		cur, err := w.app.Load(ctx)
		return func() {
			if err != nil {
				// Nothing may be written over a configuration that was
				// not read (app.Apply refuses it too).
				w.setState(broken)
				w.fail("Could not read the configuration. Fix it, then start gosftpd-gui again.", err.Error())
				return
			}
			w.loaded(cur)
			w.setState(idle)
			// The activity, also while not sharing: what the log says.
			w.pollActivity()
			w.poll.Start(500)
			if len(cur.ByHand) > 0 {
				w.showMore(fmt.Sprintf("config.toml has settings made by hand: %s. gosftpd uses them. "+
					"A change of the folders, of the port or of what happens with existing files writes the file again without them, "+
					"and so does the first password: the window asks first.", strings.Join(cur.ByHand, ", ")))
			}
			switch {
			case !cur.Configured:
				w.setStatus("Add a folder and a person, then press Start sharing.")
			case w.opts.StartSharing:
				w.startSharing()
			case len(cur.Missing) > 0:
				w.setStatus(notFound(cur.Settings.Folders, cur.Missing))
			default:
				w.setStatus("Press Start sharing to share these folders again.")
			}
		}
	})
}

// run calls job off the main thread with a context, then the function it
// returns on the main thread.
func (w *Window) run(job func(ctx context.Context) func()) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		done := job(ctx)
		cancel()
		mainthread.Start(done)
	}()
}

// loaded shows the configuration that was read.
func (w *Window) loaded(cur app.Current) {
	w.cur = cur
	w.showFolders()
	if cur.Configured {
		w.port.SetValue(cur.Port())
	}
	w.showPeople()
}

// showFolders lists the folders of the configuration, or as they were
// changed since (unsaved), and shows its on_conflict.
func (w *Window) showFolders() {
	for _, r := range w.folders {
		r.w.Hide()
		r.w.DeleteLater()
	}
	w.folders = nil
	folders := w.cur.Settings.Folders
	if w.unsaved != nil {
		folders = w.unsaved
	}
	for _, f := range folders {
		w.addRow(f)
	}
	i := slices.IndexFunc(onConflictChoices, func(c permChoice) bool { return c.value == w.cur.Settings.OnConflict })
	w.onConflict.SetCurrentIndex(max(i, 0))
}

// chooseFolder asks for a folder to share.
func (w *Window) chooseFolder() {
	if path := w.askFolder("Choose a folder to share"); path != "" {
		w.AddFolder(path)
	}
}

// AddFolder adds the folder at path to the list, which people may upload
// to. Its name is none of the configuration's: a folder removed from a
// list that is not saved yet still has its people there, who must not get
// the new folder in its place.
func (w *Window) AddFolder(path string) {
	path = filepath.Clean(path)
	names := make([]string, 0, len(w.folders)+len(w.cur.Settings.Folders))
	for _, r := range w.folders {
		if r.folder.Path == path {
			w.setStatus(fmt.Sprintf("%s is shared already, as %s.", path, r.folder.Name))
			return
		}
		names = append(names, r.folder.Name)
	}
	for _, f := range w.cur.Settings.Folders {
		names = append(names, f.Name)
	}
	f := supervisor.Folder{Name: app.FolderName(path, names), Path: path}
	added := fmt.Sprintf("Added %s as %s.", path, f.Name)
	if !w.cur.Configured {
		w.addRow(f)
		w.setStatus(added)
		return
	}
	folders := append(w.listedFolders(), f)
	if len(w.unfound(folders)) == 0 {
		added = fmt.Sprintf("Shared %s as %s.", path, f.Name)
		if len(w.cur.People) > 0 {
			added += " Give people access to it with Access…."
		}
	}
	w.setFolders(folders, added)
}

func (w *Window) addRow(f supervisor.Folder) {
	r := &folderRow{folder: f, w: qt.NewQWidget2()}
	l := qt.NewQHBoxLayout2()
	l.SetContentsMargins(0, 0, 0, 0)
	r.w.SetLayout(l.QLayout)
	r.label = newLabel("")
	l.AddWidget2(r.label.QWidget, 1)
	r.find = qt.NewQPushButton3("Find…")
	r.find.SetAccessibleName("Find " + f.Name)
	r.find.SetAccessibleDescription("Asks where the folder is now. The people who may use it keep their access")
	r.find.OnClicked(func() { w.findFolder(r) })
	l.AddWidget(r.find.QWidget)
	w.markFound(r)
	r.access = qt.NewQComboBox2()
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
	r.remove = qt.NewQPushButton3("Remove")
	r.remove.SetAccessibleName("Remove " + f.Name)
	r.remove.OnClicked(func() {
		if w.cur.Configured {
			w.removeSharedFolder(r)
		} else {
			w.removeRow(r)
		}
	})
	l.AddWidget(r.remove.QWidget)
	w.folderRows.AddWidget(r.w)
	w.folders = append(w.folders, r)
	w.updateEnabled()
}

// markFound shows whether the folder of r is where it should be, with
// Find… when it is not.
func (w *Window) markFound(r *folderRow) {
	text := fmt.Sprintf("%s: %s", r.folder.Name, r.folder.Path)
	there := len(w.unfound([]supervisor.Folder{r.folder})) == 0
	if !there {
		text += " (not found)"
	}
	r.label.SetText(text)
	r.find.SetVisible(!there)
}

// unfound returns the names of those of folders that are not where the
// configuration has them.
func (w *Window) unfound(folders []supervisor.Folder) []string {
	var names []string
	for _, f := range folders {
		if slices.Contains(w.cur.Missing, f.Name) && slices.ContainsFunc(w.cur.Settings.Folders, func(o supervisor.Folder) bool {
			return o.Name == f.Name && o.Path == f.Path
		}) {
			names = append(names, f.Name)
		}
	}
	return names
}

// notFound says that the folders of names are missing, and what to do.
func notFound(folders []supervisor.Folder, names []string) string {
	if len(names) != 1 {
		return fmt.Sprintf("The folders %s were not found. If you moved or renamed them, press Find… next to each; "+
			"if they are on a disk that is not connected, connect it.", listed(names))
	}
	path := ""
	for _, f := range folders {
		if f.Name == names[0] {
			path = " at " + f.Path
		}
	}
	return fmt.Sprintf("The folder %s was not found%s. If you moved or renamed it, press Find… next to it; "+
		"if it is on a disk that is not connected, connect it.", names[0], path)
}

// notFoundIn is notFound when err is about a missing folder, which gosftpd
// names by its path; "" otherwise.
func notFoundIn(cur app.Current, err error) string {
	for _, f := range cur.Settings.Folders {
		if slices.Contains(cur.Missing, f.Name) && strings.Contains(err.Error(), f.Path) {
			return notFound(cur.Settings.Folders, cur.Missing)
		}
	}
	return ""
}

// listed is names as a sentence has them: "a", "a and b", "a, b and c".
func listed(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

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

// generatePassword puts a new password in the password field and shows it
// once, to copy. The dialog, and so the password in plain text, goes when
// it closes.
func (w *Window) generatePassword() {
	p := supervisor.GeneratePassword()
	w.password.SetText(p)
	w.usePassword.SetChecked(true)
	who := strings.TrimSpace(w.name.Text())
	if who == "" {
		who = "the person"
	}
	w.showGenerated(who, p)
}

// form is what the person filled in.
func (w *Window) form() app.Form {
	f := app.Form{Port: w.port.Value(), OnConflict: onConflictChoices[max(w.onConflict.CurrentIndex(), 0)].value}
	for _, r := range w.folders {
		fo := r.folder
		fo.ReadOnly = r.access.CurrentIndex() == accessRead
		f.Folders = append(f.Folders, fo)
	}
	f.Person.Name = strings.TrimSpace(w.name.Text())
	if w.usePassword.IsChecked() {
		f.Person.Password = w.password.Text()
	} else {
		f.Person.Key = strings.TrimSpace(w.key.Text())
	}
	return f
}

// startSharing writes the form to the configuration and starts gosftpd.
func (w *Window) startSharing() {
	if w.state != idle {
		return
	}
	f := w.form()
	if err := f.Check(w.cur); err != nil {
		w.fail(err.Error(), "")
		w.focusFor(f)
		return
	}
	port, saved := f.Port == w.cur.Port(), w.unsaved == nil
	password := f.Person.Password != "" && w.cur.PasswordRewrites()
	if w.cur.Configured && (!port || !saved || password) && !w.mayRewrite() {
		if !port {
			w.port.SetValue(w.cur.Port())
			w.setStatus(fmt.Sprintf("Nothing was changed: the settings made by hand stay, and the port is %d again.", w.cur.Port()))
		}
		return
	}
	w.setState(working)
	w.setStatus("Writing the configuration…")
	cur := w.cur
	w.run(func(ctx context.Context) func() {
		warnings, applyErr := w.app.Apply(ctx, cur, f)
		after, loadErr := w.app.Load(ctx)
		if applyErr != nil || loadErr != nil {
			return func() {
				if loadErr == nil {
					w.cur = after
					w.showPeople()
					for _, r := range w.folders {
						w.markFound(r)
					}
				}
				w.setState(idle)
				err := firstError(applyErr, loadErr)
				if s := notFoundIn(w.cur, err); s != "" {
					w.fail(s, joinNonEmpty(err.Error(), warnings))
					return
				}
				w.fail(err.Error(), warnings)
			}
		}
		if w.closing.Load() {
			return func() { w.setState(idle) } // quits
		}
		mainthread.Start(func() {
			w.cur, w.unsaved = after, nil
			w.showFolders()
			w.showPeople()
			if f.Person.Name != "" {
				w.name.SetText("")
				w.password.SetText("")
				w.key.SetText("")
			}
			w.setStatus("Starting the server…")
		})
		details, err := w.app.Start(ctx, func(int) {
			mainthread.Start(func() {
				w.setStatus("The server a previous gosftpd-gui started is still stopping. Waiting for it to exit…")
			})
		})
		return func() {
			if err != nil {
				w.setState(idle)
				w.startFailed(err, warnings)
				return
			}
			w.started(details, f.Person.Name)
		}
	})
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// focusFor moves the focus to the field a refused form needs.
func (w *Window) focusFor(f app.Form) {
	switch {
	case len(f.Folders) == 0:
		w.addFolder.SetFocus()
	case f.Person.Name == "" && (len(w.cur.People) == 0 || f.Person.Password != "" || f.Person.Key != ""):
		w.name.SetFocus()
	case w.usePassword.IsChecked():
		w.password.SetFocus()
	default:
		w.key.SetFocus()
	}
}

func (w *Window) startFailed(err error, warnings string) {
	var se *supervisor.StartError
	var ve *supervisor.VersionError
	switch {
	case errors.As(err, &se) && se.Kind == "listen":
		why := fmt.Sprintf("Another program may use port %d: choose another port.", w.port.Value())
		if strings.Contains(se.Message, "permission denied") {
			why = "This system keeps ports below 1024 for itself: choose a higher one, such as 2022."
		}
		w.fail(fmt.Sprintf("Could not listen on %s: %s. %s", se.Address, se.Message, why), joinNonEmpty(warnings, se.Stderr))
		w.port.SetFocus()
	case errors.As(err, &se) && notFoundIn(w.cur, se) != "":
		w.fail(notFoundIn(w.cur, se), joinNonEmpty(warnings, se.Stderr))
	case errors.As(err, &se):
		w.fail(se.Error(), joinNonEmpty(warnings, se.Stderr))
	case errors.As(err, &ve):
		w.fail("This gosftpd-gui and its gosftpd come from different releases: install them again from one release.", ve.Error())
	default:
		w.fail(err.Error(), warnings)
	}
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

// started shows the connection details of the running server, for user or,
// when that is "" or nobody who may sign in, for the first who may. It
// shows the warnings the server logged about its configuration. The
// commands' own warnings are shown only when one fails: those of an init
// that wrote a configuration without the person added next would mislead.
func (w *Window) started(d supervisor.Details, user string) {
	w.shown = d
	w.fields["host"].SetText(d.Host)
	w.fields["addresses"].SetText(strings.Join(d.Addresses, ", "))
	w.fields["port"].SetText(strconv.Itoa(d.Port))
	w.fields["fingerprint"].SetText(d.HostKeyFingerprint)
	w.fields["known_hosts"].SetText(d.KnownHosts)
	w.showUser(user)
	for _, f := range w.fields {
		f.SetCursorPosition(0)
	}
	w.who = nil
	w.offerRestart = false
	w.connected.SetText("Nobody is connected.")
	w.setState(sharing)
	w.setStatus(fmt.Sprintf("Sharing on port %d. Send the connection details to the people who connect.", d.Port))
	w.showMore(strings.Join(w.app.LogTail(), "\n"))
	w.poll.Start(500)
	done := w.app.Done()
	go func() {
		<-done
		mainthread.Start(w.exited)
	}()
	if w.quitDone {
		// The window was closed while the server started.
		w.stopSharing(false)
	}
}

// stopSharing stops gosftpd: at once with now, else after the open
// connections end, for up to 30 s.
func (w *Window) stopSharing(now bool) {
	switch {
	case w.state == sharing:
		w.setState(stopping)
		w.app.Stop()
		if now {
			w.stopSharing(true)
			return
		}
		if len(w.who) > 0 {
			w.setStatus(fmt.Sprintf("Stopping: waiting up to 30 s for %s to disconnect. Stop now ends their connections.", strings.Join(w.who, ", ")))
		} else {
			w.setStatus("Stopping…")
		}
	case w.state == stopping && now:
		w.stopNow.SetEnabled(false)
		w.setStatus("Stopping now…")
		go w.app.StopNow()
	}
}

// exited is gosftpd's exit.
func (w *Window) exited() {
	if w.state == restarting {
		return // the exit of the server Restart replaces: restart reports
	}
	w.offerRestart = false
	err := w.app.Exited()
	w.who = nil
	w.details.SetVisible(false)
	w.setState(idle)
	if err != nil {
		// Also on stderr: a window closed to quit is gone before anyone
		// reads it.
		fmt.Fprintln(os.Stderr, "gosftpd-gui:", err)
		summary, more, _ := strings.Cut(err.Error(), "\n")
		w.fail(summary, more)
	} else {
		w.setStatus("Sharing stopped.")
	}
}

// closeEvent stops sharing before the window closes (ADR 0013, Q3),
// asking first when someone is connected.
func (w *Window) closeEvent(super func(*qt.QCloseEvent), ev *qt.QCloseEvent) {
	if w.state == sharing && len(w.who) > 0 {
		if !w.confirm("Stop sharing?", isAre(w.who)+" connected. Closing the window stops sharing and may cut their transfers.") {
			ev.Ignore()
			return
		}
		// gosftpd may have exited while the question was open: the
		// state is looked at again below.
	}
	if w.busy {
		// A change runs gosftpd commands: close once it is done
		// (afterChange), not half-way through.
		w.quitDone = true
		w.setStatus("Closing once the change is saved…")
		ev.Ignore()
		return
	}
	switch w.state {
	case idle, loading, broken:
		super(ev)
		return
	case working:
		// Quit once the start has finished: the job does not start
		// gosftpd any more, or stops it if it has started already.
		w.quitDone = true
		w.closing.Store(true)
		w.setStatus("Closing…")
	case sharing:
		w.quitDone = true
		w.stopSharing(false)
	case stopping, restarting:
		// Quit once gosftpd has exited; a restart's new server is
		// stopped as soon as it serves (started).
		w.quitDone = true
	}
	ev.Ignore()
}

func isAre(names []string) string {
	if len(names) == 1 {
		return names[0] + " is"
	}
	return strings.Join(names, ", ") + " are"
}

// setState enables what the person may do now.
func (w *Window) setState(s state) {
	w.state = s
	w.updateEnabled()
	if s == idle && w.quitDone && !w.busy && !w.app.Sharing() {
		mainthread.Start(w.quit)
	}
}

// updateEnabled enables what the person may change now. Before a first
// share the form is written by Start sharing; once a folder was shared,
// people and folders change at once, also while sharing (a reload), but
// not while a change, a start or a stop runs.
func (w *Window) updateEnabled() {
	configured := w.cur.Configured
	editable := !w.busy && (w.state == idle || configured && w.state == sharing)
	for _, r := range w.folders {
		r.access.SetEnabled(editable)
		r.find.SetEnabled(editable)
		// A configuration needs a folder: the last one cannot go.
		r.remove.SetEnabled(editable && (!configured || len(w.folders) > 1))
	}
	w.noFolder.SetVisible(len(w.folders) == 0)
	w.addFolder.SetEnabled(editable)
	for _, r := range w.peopleRows {
		for _, b := range []*qt.QPushButton{r.access, r.password, r.toggle, r.remove} {
			b.SetEnabled(editable)
		}
	}
	for _, c := range []*qt.QWidget{w.name.QWidget, w.usePassword.QWidget, w.useKey.QWidget, w.onConflict.QWidget} {
		c.SetEnabled(editable)
	}
	pw := editable && w.usePassword.IsChecked()
	w.password.SetEnabled(pw)
	w.generate.SetEnabled(pw)
	w.key.SetEnabled(editable && !w.usePassword.IsChecked())
	w.addPersonB.SetVisible(configured)
	w.addPersonB.SetEnabled(editable)
	// The port changes when sharing starts.
	w.port.SetEnabled(!w.busy && w.state == idle)
	w.start.SetEnabled(!w.busy && w.state == idle)
	w.stop.SetEnabled(w.state == sharing)
	w.stopNow.SetEnabled(w.state == sharing || w.state == stopping)
	w.restartNow.SetVisible(w.offerRestart && w.state == sharing)
	// Clear activity once the first read of the log is done, off the
	// window's thread.
	w.actClear.SetEnabled(w.state != loading)
	w.restartNow.SetEnabled(!w.busy)
	w.details.SetVisible(w.state == sharing || w.state == stopping || w.state == restarting)
}

// setStatus shows a message in the status line and announces it.
func (w *Window) setStatus(text string) {
	w.status.SetText(text)
	announce(w.status.QObject)
}

// fail shows an error: the summary in the status line, and what gosftpd
// wrote, as it wrote it, below.
func (w *Window) fail(summary, more string) {
	w.setStatus("Error: " + summary)
	w.showMore(more)
}

// appendMore adds text to the details pane, keeping what it shows.
func (w *Window) appendMore(text string) {
	w.showMore(joinNonEmpty(w.more.ToPlainText(), text))
}

func (w *Window) showMore(text string) {
	text = strings.TrimSpace(text)
	w.more.SetPlainText(text)
	w.more.SetVisible(text != "")
}

// announce tells screen readers that the text of obj changed: without an
// event, a changed label is not spoken (ADR 0013, "Look and behaviour").
func announce(obj *qt.QObject) {
	if !qt.QAccessible_IsActive() {
		return
	}
	ev := qt.NewQAccessibleEvent(obj, qt.QAccessible__NameChanged)
	defer ev.Delete()
	qt.QAccessible_UpdateAccessibility(ev)
}
