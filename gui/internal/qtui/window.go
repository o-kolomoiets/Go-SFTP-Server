// SPDX-License-Identifier: Apache-2.0

//go:build unix

// Package qtui is the window of gosftpd-gui in Qt 6 Widgets through miqt:
// the only package that knows the toolkit (ADR 0013). What the window
// does is in package app; this package lays it out and runs app's calls
// off the Qt main thread, which keeps every widget.
package qtui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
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
	restarting              // gosftpd stops and starts again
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
	app    *app.App
	opts   Options
	win    *qt.QMainWindow
	scroll *qt.QScrollArea // all but the buttons and the messages

	folders     []*folderRow
	folderRows  *qt.QVBoxLayout
	noFolder    *qt.QLabel
	addFolder   *qt.QPushButton
	people      *qt.QLabel
	peopleBox   *qt.QVBoxLayout
	peopleRows  []*personRow
	addPersonB  *qt.QPushButton
	name        *qt.QLineEdit
	nameNote    *qt.QLabel // which names may be used (nameHint)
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
	portNote   *qt.QLabel // why the port cannot be changed now

	details *qt.QGroupBox
	fields  map[string]*qt.QLineEdit
	userBox *qt.QComboBox // the user of the details: who may sign in
	copyAll *qt.QPushButton
	// detailControls are the controls of the details, as they stand there.
	detailControls []*qt.QWidget

	actState     *qt.QLabel
	actFilter    *qt.QLineEdit
	actClear     *qt.QPushButton
	actTable     *qt.QTableWidget
	actWidths    []int // what the texts of each column need
	actNote      *qt.QLabel
	actWarnings  *qt.QPlainTextEdit
	actWarnLabel *qt.QLabel
	snap         app.Snapshot // the activity, as last read
	actShown     string       // which entries the table shows (entriesKey)
	actStateBare string       // the state shown, without who is connected

	connected *qt.QLabel
	waiting   *qt.QLabel // what does not apply yet (waits)
	status    *qt.QLabel
	more      *qt.QPlainTextEdit
	poll      *qt.QTimer

	cur      app.Current
	shows    int // how often a configuration was shown
	state    state
	user     string             // the user of the connection details, "" for nobody
	users    []string           // the users they offer (userBox)
	shown    supervisor.Details // the connection details shown
	who      []string           // who is connected, as last shown
	quitDone bool               // quit once gosftpd has exited
	// serves is what gosftpd serves since it read a configuration last, for
	// the reads'th time (Snapshot.Reloads), and before what it did until
	// then. Once nobody is connected, the window restarts it for what waits
	// for that. held is set after an error, until the next change: then only
	// Restart now does.
	serves, before served
	reads          int
	held           bool
	// unread is why gosftpd has not read the configuration as it is now, and
	// retell is set once the status said so, until it says that it has.
	unread unread
	retell bool
	// has is what the people connected got, by connection.
	has map[string]grant
	// hurry ends the wait of a restart under way when it is closed; nil
	// when there is none, or it was closed.
	hurry chan struct{}
	// leave has a restart under way not start gosftpd again, because the
	// window was closed.
	leave context.CancelFunc
	// closing is set when the window is closed while a start is under
	// way, for the job off the main thread not to start gosftpd.
	closing atomic.Bool
	// busy is set while a change of people or folders runs, and dialogs
	// counts the dialogs open.
	busy    bool
	dialogs int
	// patience is how long a job off the main thread may take (run).
	patience time.Duration
	// checking is set while the window looks for the folders, which it
	// last began at checked.
	checking bool
	checked  time.Time
	// told is what the status told last of the folders that are not simply
	// shared, by name. A change that finds another one says nothing of it:
	// the next look does.
	told map[string]standing
	// lost is the control that gets the focus back, nil for none, and
	// keeping is set while keepFocus runs.
	lost    *lostFocus
	keeping bool
	// note is what the window has to say about the configuration it
	// opened with, until sharing starts for the first time.
	note string
	// confirm asks a yes or no question (askYesNo; tests replace it).
	confirm func(question, text string) bool
	// askAccess asks what a person may do in each folder (askAccessForm;
	// tests replace it).
	askAccess func(name string, folders []supervisor.Folder, access map[string]string, isNew bool) (map[string]string, bool)
	// askFolder asks for a folder and returns its path, "" for none
	// (tests replace it).
	askFolder func(title string) string
	// askName asks for the name of a folder that cannot have its own
	// (askNameForm; tests replace it).
	askName func(path, suggested string, taken []string) (name string, ok bool)
	// quit ends the program (tests replace it).
	quit func()
}

const (
	pollEvery  = 500 * time.Millisecond // the audit log
	checkEvery = 10 * time.Second       // whether the folders are there
)

// New builds the window for a. It reads the configuration once it is
// shown.
func New(a *app.App, opts Options) *Window {
	w := &Window{app: a, opts: opts, fields: map[string]*qt.QLineEdit{}, patience: 2 * time.Minute}
	w.confirm = w.askYesNo
	w.askAccess = w.askAccessForm
	w.askName = w.askNameForm
	w.askFolder = func(title string) string {
		w.dialogs++
		defer func() { w.dialogs-- }()
		home, _ := os.UserHomeDir()
		return qt.QFileDialog_GetExistingDirectory3(w.win.QWidget, title, home)
	}
	w.quit = qt.QCoreApplication_Quit
	w.win = qt.NewQMainWindow2()
	w.win.SetWindowTitle("Share a folder") // on Linux, Qt adds the app's name

	page := qt.NewQVBoxLayout2()
	page.AddWidget(newLabel("Share folders on this computer with people you choose. " +
		"They connect with an SFTP program, such as FileZilla, WinSCP or sftp, using the details shown once sharing starts.").QWidget)
	page.AddWidget(w.buildFolders().QWidget)
	page.AddWidget(w.buildPeople().QWidget)
	page.AddWidget(w.buildServer().QWidget)
	page.AddWidget(w.buildDetails().QWidget)
	page.AddWidget(w.buildActivity().QWidget)
	page.AddStretch()
	content := qt.NewQWidget2()
	content.SetLayout(page.QLayout)
	w.scroll = qt.NewQScrollArea2()
	w.scroll.SetWidgetResizable(true)
	// It takes the focus, for keyboard scrolling: a screen reader names it.
	w.scroll.SetAccessibleName("Share a folder")
	w.scroll.SetWidget(content)

	// The buttons and what they led to stay in sight below the page.
	frame := qt.NewQVBoxLayout2()
	frame.AddWidget2(w.scroll.QWidget, 1)
	frame.AddLayout(w.buildButtons().QLayout)
	w.status = newLabel("")
	w.status.SetTextInteractionFlags(qt.TextSelectableByMouse | qt.TextSelectableByKeyboard)
	frame.AddWidget(w.status.QWidget)
	w.more = qt.NewQPlainTextEdit2()
	w.more.SetReadOnly(true)
	w.more.SetAccessibleName("Details of the last message")
	w.more.SetVisible(false)
	frame.AddWidget(w.more.QWidget)
	// Below what a change did: what of it does not apply yet.
	w.waiting = newLabel("")
	w.waiting.SetVisible(false)
	frame.AddWidget(w.waiting.QWidget)
	central := qt.NewQWidget2()
	central.SetLayout(frame.QLayout)
	w.win.SetCentralWidget(central)

	w.poll = qt.NewQTimer2(w.win.QObject)
	w.poll.OnTimeout(w.tick)

	w.win.OnCloseEvent(w.closeEvent)
	w.setState(loading)
	return w
}

func (w *Window) buildButtons() *qt.QHBoxLayout {
	w.start = newButton("Start sharing", w.startSharing)
	w.stop = newButton("Stop sharing", w.stopClicked)
	w.stopNow = newButton("Stop now", w.stopNowClicked)
	w.stopNow.SetAccessibleDescription("Ends the connections still open")
	w.restartNow = newButton("Restart now", w.restartClicked)
	w.restartNow.SetAccessibleDescription("Starts the server again, to apply what waits for that")
	buttons := qt.NewQHBoxLayout2()
	for _, b := range []*qt.QPushButton{w.start, w.stop, w.stopNow, w.restartNow} {
		buttons.AddWidget(b.QWidget)
	}
	buttons.AddStretch()
	return buttons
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
	w.addFolder = newButton("Add folder…", w.chooseFolder)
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
	w.nameNote = newLabel("")
	w.name.OnTextChanged(func(string) { w.hintName() })
	w.hintName()
	name := qt.NewQVBoxLayout2()
	name.AddWidget(w.name.QWidget)
	name.AddWidget(w.nameNote.QWidget)
	form.AddRow4("Name:", name.QLayout)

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
	w.generate = newButton("Generate…", w.generatePassword)
	w.generate.SetAccessibleName("Generate a password")
	pw.AddWidget(w.password.QWidget)
	pw.AddWidget(w.generate.QWidget)
	form.AddRow4("Password:", pw.QLayout)

	w.key = qt.NewQLineEdit2()
	w.key.SetAccessibleName("Public key")
	w.key.SetPlaceholderText("ssh-ed25519 AAAA… (their public key, never a private key)")
	form.AddRow3("Public key:", w.key.QWidget)
	l.AddLayout(form.QLayout)
	w.addPersonB = newButton("Add person", w.addPerson)
	w.addPersonB.SetAccessibleDescription("Adds the person at once. With several folders, it first asks what they may do in each")
	row := qt.NewQHBoxLayout2()
	row.AddWidget(w.addPersonB.QWidget)
	row.AddStretch()
	l.AddLayout(row.QLayout)
	return box
}

// hintName says beside the name field which names may be used.
func (w *Window) hintName() {
	hint := nameHint(strings.TrimSpace(w.name.Text()))
	if hint == w.nameNote.Text() {
		return
	}
	w.nameNote.SetText(hint)
	w.name.SetAccessibleDescription(hint)
	announce(w.nameNote.QObject)
}

func (w *Window) buildServer() *qt.QGroupBox {
	box := qt.NewQGroupBox3("Server")
	form := qt.NewQFormLayout2()
	box.SetLayout(form.QLayout)
	w.port = newSpinBox()
	w.port.SetRange(1, 65535)
	w.port.SetValue(app.DefaultPort)
	w.port.SetAccessibleName("Port")
	w.port.SetMaximumWidth(120)
	w.portNote = newLabel("")
	port := qt.NewQHBoxLayout2()
	port.AddWidget(w.port.QWidget)
	port.AddWidget2(w.portNote.QWidget, 1)
	form.AddRow4("Port:", port.QLayout)
	w.onConflict = newComboBox()
	for _, ch := range onConflictChoices {
		w.onConflict.AddItem(ch.label)
	}
	w.onConflict.SetAccessibleName("When an upload has the name of an existing file")
	w.onConflict.OnActivated(w.setOnConflict)
	form.AddRow3("When an upload has the name of an existing file:", w.onConflict.QWidget)
	return box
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
				w.fail("Could not read the configuration. Fix it, then start gosftpd-gui again.", joinNonEmpty(err.Error(), commandOf(err)))
				return
			}
			w.show(cur)
			w.checked = time.Now()
			w.setState(idle)
			// The activity, also while not sharing: what the log says.
			w.tick()
			w.poll.Start(int(pollEvery / time.Millisecond))
			if len(cur.ByHand) > 0 {
				w.note = fmt.Sprintf("config.toml has settings made by hand: %s. gosftpd uses them. "+
					"A change of the folders, of the port or of what happens with existing files writes the file again without them, "+
					"and so does the first password: the window asks first.", strings.Join(cur.ByHand, ", "))
				w.showMore(w.note)
			}
			switch {
			case !cur.Configured:
				w.setStatus("Add a folder and a person, then press Start sharing.")
			case w.opts.StartSharing:
				w.startSharing()
			case len(cur.Missing) > 0:
				w.setStatus(w.tellOf(cur.Unshared))
			default:
				w.setStatus("Press Start sharing to share these folders again.")
			}
		}
	})
}

// run calls job off the main thread with a context, then the function it
// returns on the main thread.
func (w *Window) run(job func(ctx context.Context) func()) {
	limit := w.patience
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		done := job(ctx)
		cancel()
		mainthread.Start(done)
	}()
}

// show shows the configuration cur. A port that was typed and not used yet
// stays, unless the configuration has another one now.
func (w *Window) show(cur app.Current) {
	if cur.Configured && (!w.cur.Configured || cur.Port() != w.cur.Port()) {
		w.port.SetValue(cur.Port())
	}
	w.cur = cur
	others := w.app.Replaced()
	maps.DeleteFunc(w.told, func(name string, _ standing) bool { return w.standing(name, others) == isShared })
	w.showConfig()
}

// showConfig shows the folders and the people as the configuration has
// them, also after a change that was not made.
func (w *Window) showConfig() {
	w.shows++
	w.keepFocus(func() {
		w.showFolders()
		w.showPeople()
		w.showUser(w.user)
		w.updateEnabled()
		w.orderTabs()
	})
}

// tick is the window's own work, every pollEvery: it reads the activity,
// and the configuration when gosftpd has without being asked, as for a
// SIGHUP or a disk that answers again; it starts gosftpd again when that
// waited for the last person to disconnect, and looks for the folders now
// and then.
func (w *Window) tick() {
	if w.readActivity(false) && w.quiet() {
		w.do(change{look: true, run: func(context.Context, app.Current) (app.Change, error) { return app.Change{Reloaded: true}, nil }})
		return
	}
	if w.restartDue() {
		w.restart("")
		return
	}
	w.showWaiting()
	if time.Since(w.checked) >= checkEvery {
		w.checked = time.Now()
		w.checkFolders()
	}
}

// generatePassword puts a new password in the password field and shows it
// once, to copy.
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
	f := app.Form{
		Folders:    w.listedFolders(),
		Port:       w.port.Value(),
		OnConflict: onConflictChoices[max(w.onConflict.CurrentIndex(), 0)].value,
	}
	f.Person.Name = strings.TrimSpace(w.name.Text())
	if w.usePassword.IsChecked() {
		f.Person.Password = w.password.Text()
	} else {
		f.Person.Key = strings.TrimSpace(w.key.Text())
	}
	return f
}

// refused shows why the form cannot be used, and goes to its field.
func (w *Window) refused(err error) {
	w.fail(err.Error(), "")
	fe, ok := errors.AsType[*app.FieldError](err)
	if !ok {
		return
	}
	switch fe.Field {
	case app.FieldFolders:
		w.focus(w.addFolder.QWidget)
	case app.FieldPort:
		w.focus(w.port.QWidget)
	case app.FieldOnConflict:
		w.focus(w.onConflict.QWidget)
	case app.FieldName:
		w.focus(w.name.QWidget)
	case app.FieldPassword, app.FieldKey:
		if w.usePassword.IsChecked() {
			w.focus(w.password.QWidget)
		} else {
			w.focus(w.key.QWidget)
		}
	}
}

// focus moves the focus to c, and the page to where it is.
func (w *Window) focus(c *qt.QWidget) {
	c.SetFocus()
	w.scroll.EnsureWidgetVisible(c)
}

// startSharing writes the form to the configuration and starts gosftpd.
func (w *Window) startSharing() {
	if w.state != idle || w.busy {
		return
	}
	f, cur := w.form(), w.cur
	if err := f.Check(cur); err != nil {
		w.refused(err)
		return
	}
	if !f.Person.Empty() {
		folders := f.Folders
		if cur.Configured {
			folders = cur.Settings.Folders
		}
		var ok bool
		if f.Person.Access, ok = w.newAccess(f.Person.Name, folders); !ok {
			return
		}
	}
	rewrites := cur.Configured && f.Port != cur.Port() || f.Person.Password != "" && cur.PasswordRewrites()
	if rewrites && len(cur.ByHand) > 0 {
		if !w.mayRewrite() {
			if f.Port != cur.Port() {
				w.port.SetValue(cur.Port())
				w.setStatus(fmt.Sprintf("Nothing was changed: the settings made by hand stay, and the port is %d again.", cur.Port()))
			}
			return
		}
		cur.Drop = true
	}
	w.setState(working)
	w.setStatus("Writing the configuration…")
	w.run(func(ctx context.Context) func() {
		warnings, applyErr := w.app.Apply(ctx, cur, f)
		after, loadErr := w.load()
		if err := firstError(applyErr, loadErr); err != nil {
			return func() {
				if loadErr == nil && after.Configured { // else the form is all there is
					w.show(after)
				}
				w.setState(idle)
				w.fail(summary(err), joinNonEmpty(commandOf(err), warnings))
			}
		}
		if w.closing.Load() {
			return func() { w.setState(idle) } // quits
		}
		mainthread.Start(func() {
			w.show(after)
			w.clearPerson(f.Person)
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
				w.startFailed(err, "", warnings)
				return
			}
			w.started(details, f.Person.Name, "")
			w.toDetails()
		}
	})
}

// startFailed shows why gosftpd did not start; before is what to say
// first. A folder that another one took the place of is told with it: the
// next look would tell of it instead of the error.
func (w *Window) startFailed(err error, before, warnings string) {
	fail := func(summary, more string) {
		if others := w.app.Replaced(); len(others) > 0 {
			summary = strings.TrimSuffix(summary, ".") + ". " + replaced(others, sharedLater)
			w.app.Told(others)
		}
		w.fail(before+summary, more)
	}
	if me, ok := errors.AsType[*app.MissingError](err); ok {
		before = cmp.Or(before, "Sharing did not start. ")
		fail(w.tellOf(me.Unshared), warnings)
		return
	}
	if _, ok := errors.AsType[*supervisor.VersionError](err); ok {
		fail("This gosftpd-gui and its gosftpd come from different releases: install them again from one release.", err.Error())
		return
	}
	se, ok := errors.AsType[*supervisor.StartError](err)
	if !ok {
		fail(err.Error(), joinNonEmpty(commandOf(err), warnings))
		return
	}
	if se.Kind != "listen" {
		fail(se.Error(), joinNonEmpty(warnings, se.Stderr))
		return
	}
	why := "Another program may use this port: choose another one."
	if strings.Contains(se.Message, "permission denied") {
		why = "This system keeps ports below 1024 for itself: choose a higher one, such as 2022."
	}
	fail(fmt.Sprintf("Could not listen on %s: %s. %s", se.Address, se.Message, why), joinNonEmpty(warnings, se.Stderr))
	w.focus(w.port.QWidget)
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
// when that is "" or nobody who may sign in, for the first who may; msg
// says what happened, "" for a first start. It shows the warnings the
// server logged about its configuration. The commands' own warnings are
// shown only when one fails: those of an init that wrote a configuration
// without the person added next would mislead.
func (w *Window) started(d supervisor.Details, user, msg string) {
	w.showDetails(d, user)
	w.who, w.has, w.held, w.unread, w.retell, w.told = nil, nil, false, unread{}, false, nil
	w.serves, w.reads = served{cur: w.cur}, w.snap.Reloads
	w.serves.cur.Dirs = w.app.Opened(w.cur.Settings.Folders)
	w.before = w.serves
	w.connected.SetText("Nobody is connected.")
	w.setState(sharing)
	if msg == "" {
		msg = fmt.Sprintf("Sharing on port %d. Send the connection details to the people who connect.", d.Port)
	}
	if names := w.app.Replaced(); len(names) > 0 {
		msg += " " + replaced(names, sharedNow)
		w.app.Told(names)
	}
	w.setStatus(msg)
	w.showMore(joinNonEmpty(w.note, strings.Join(w.app.LogTail(), "\n")))
	w.note = ""
	done := w.app.Done()
	go func() {
		<-done
		mainthread.Start(func() {
			if w.app.Done() == done { // else a restart replaced this server
				w.exited()
			}
		})
	}()
	if w.quitDone {
		// The window was closed while the server started.
		w.stopSharing(false)
	}
}

// waits30 is what gosftpd does with the connections when it stops.
const waits30 = "The server waits up to 30 s for them to finish, then cuts their transfers."

// stopClicked is Stop sharing: with people connected it asks first and
// names them.
func (w *Window) stopClicked() {
	if len(w.who) == 0 || w.confirm("Stop sharing?", isAre(w.who)+" connected. "+waits30) {
		w.stopSharing(false)
	}
}

// stopNowClicked is Stop now: with people connected it asks first and
// names them, as Stop sharing does, unless that was pressed before it.
func (w *Window) stopNowClicked() {
	if w.state == sharing && len(w.who) > 0 && !w.confirm("Stop sharing now?", isAre(w.who)+" connected. Their connections end at once, and transfers under way are cut off.") {
		return
	}
	w.stopSharing(true)
}

// stopSharing stops gosftpd: at once with now, else after the open
// connections end, for up to 30 s.
func (w *Window) stopSharing(now bool) {
	switch {
	case w.state == sharing:
		w.setState(stopping)
		w.showMore("") // an error before does not matter any more
		w.app.Stop()
		if now {
			w.stopSharing(true)
			return
		}
		w.setStatus(w.stopText())
	case w.state == stopping && now:
		w.stopNow.SetEnabled(false)
		w.setStatus("Stopping now…")
		go w.app.StopNow()
	}
}

// exited is gosftpd's exit.
func (w *Window) exited() {
	if w.state == restarting {
		return // the exit of the server Restart replaces: restarted reports
	}
	err := w.app.Exited()
	w.who, w.has, w.held, w.unread, w.retell = nil, nil, false, unread{}, false
	w.serves, w.before = served{}, served{}
	w.setState(idle)
	if err != nil {
		// Also on stderr: a window closed to quit is gone before anyone
		// reads it.
		fmt.Fprintln(os.Stderr, "gosftpd-gui:", err)
		first, more, _ := strings.Cut(err.Error(), "\n")
		w.fail(first, more)
	} else {
		w.setStatus("Sharing stopped.") // below may stand what a change made meanwhile says
	}
}

// closeEvent stops sharing before the window closes (ADR 0013, Q3),
// asking first when someone is connected.
func (w *Window) closeEvent(super func(*qt.QCloseEvent), ev *qt.QCloseEvent) {
	if w.state == sharing && len(w.who) > 0 {
		if !w.confirm("Stop sharing?", isAre(w.who)+" connected. Closing the window stops sharing. "+waits30) {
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
	case stopping:
		w.quitDone = true
		w.whoChanged()
	case restarting:
		// The server does not start again: the restart becomes a stop
		// (restarted). A new one that serves already is stopped (started).
		w.quitDone = true
		w.leave()
		w.setStatus(w.stopText())
	}
	ev.Ignore()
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
func (w *Window) updateEnabled() { w.keepFocus(w.enable) }

func (w *Window) enable() {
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
	// What is typed for a new person waits for a button: it may go on
	// while a change runs, or a restart that came by itself.
	typing := w.state != loading && w.state != broken
	for _, c := range []*qt.QWidget{w.name.QWidget, w.usePassword.QWidget, w.useKey.QWidget} {
		c.SetEnabled(typing)
	}
	pw := typing && w.usePassword.IsChecked()
	w.password.SetEnabled(pw)
	w.generate.SetEnabled(pw)
	w.key.SetEnabled(typing && !w.usePassword.IsChecked())
	w.addPersonB.SetVisible(configured)
	w.addPersonB.SetEnabled(editable)
	w.onConflict.SetEnabled(editable)
	// The port changes when sharing starts.
	w.port.SetEnabled(!w.busy && w.state == idle)
	note := ""
	if w.state == sharing || w.state == stopping || w.state == restarting {
		note = "Stop sharing to change it."
	}
	w.portNote.SetText(note)
	w.port.SetAccessibleDescription(note)
	w.start.SetEnabled(!w.busy && w.state == idle)
	w.stop.SetEnabled(w.state == sharing)
	w.stopNow.SetEnabled(w.state == sharing || w.state == stopping)
	// Clear activity once the first read of the log is done, off the
	// window's thread.
	w.actClear.SetEnabled(w.state != loading)
	w.details.SetVisible(w.state == sharing || w.state == stopping || w.state == restarting)
	w.showWaiting()
}

// setStatus shows a message in the status line and announces it.
func (w *Window) setStatus(text string) {
	w.status.SetText(text)
	announce(w.status.QObject)
}

// fail shows an error: the summary in the status line, and what gosftpd
// wrote, as it wrote it, below. gosftpd does not start again by itself
// then, which would wipe the error out, until the next change.
func (w *Window) fail(summary, more string) {
	w.held = true
	w.setStatus("Error: " + summary)
	w.showMore(more)
}

// appendMore adds text to the details pane, keeping what it shows.
func (w *Window) appendMore(text string) {
	w.showMore(joinNonEmpty(w.more.ToPlainText(), text))
}

// showMore shows text in the details pane, "" for none.
func (w *Window) showMore(text string) {
	text = strings.TrimSpace(text)
	w.more.SetPlainText(text)
	w.more.SetFixedHeight(w.moreHeight(text))
	w.more.SetVisible(text != "")
}

// moreHeight is the height of the details pane for text: what it needs, or
// about seven lines, to scroll in, as the page needs the room.
func (w *Window) moreHeight(text string) int {
	const most = 120
	border := 2 * (w.more.FrameWidth() + int(w.more.Document().DocumentMargin()))
	metrics := w.more.FontMetrics()
	// The status is as wide. A line wraps between words, so earlier.
	width := max((w.status.Width()-border)*9/10, 1)
	height := border
	for line := range strings.Lines(text) {
		height += (1 + metrics.HorizontalAdvance(line)/width) * metrics.LineSpacing()
	}
	return min(height+metrics.Leading()+2, most)
}
