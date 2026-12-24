// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"fmt"

	qt "github.com/mappu/miqt/qt6"
)

// The widgets and dialogs that every part of the window uses.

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

// newButton is a button that calls does when it is pressed: by Enter too,
// which Qt has only the buttons of a dialog take.
func newButton(text string, does func()) *qt.QPushButton {
	b := qt.NewQPushButton3(text)
	b.SetAutoDefault(true)
	b.OnClicked(does)
	return b
}

// newComboBox is a combo box that the mouse wheel leaves alone: it scrolls
// the page. Qt's own changes its choice under a wheel that passes over it,
// and so what people may do.
func newComboBox() *qt.QComboBox {
	c := qt.NewQComboBox2()
	c.SetFocusPolicy(qt.StrongFocus) // not by the wheel
	c.OnWheelEvent(func(_ func(*qt.QWheelEvent), ev *qt.QWheelEvent) { ev.Ignore() })
	return c
}

// newSpinBox is a number field that the mouse wheel leaves alone, as
// newComboBox does.
func newSpinBox() *qt.QSpinBox {
	b := qt.NewQSpinBox2()
	b.SetFocusPolicy(qt.StrongFocus)
	b.OnWheelEvent(func(_ func(*qt.QWheelEvent), ev *qt.QWheelEvent) { ev.Ignore() })
	return b
}

// newBox is a message box that shows text as it is, as newLabel does.
func newBox(icon qt.QMessageBox__Icon, title, text string, buttons qt.QMessageBox__StandardButton, parent *qt.QWidget) *qt.QMessageBox {
	box := qt.NewQMessageBox6(icon, title, "", buttons, parent)
	box.SetTextFormat(qt.PlainText)
	box.SetText(text)
	return box
}

// ShowError shows an error in a box of its own, before there is a window.
func ShowError(text string) {
	newBox(qt.QMessageBox__Critical, "gosftpd", text, qt.QMessageBox__Ok, nil).Exec()
}

// exec runs a dialog and returns its answer. The window's own checks and
// restarts wait until it closes.
func (w *Window) exec(d interface{ Exec() int }) int {
	w.dialogs++
	defer func() { w.dialogs-- }()
	return d.Exec()
}

// question is a yes or no question. It stands in the box itself: a title
// is easily missed, and macOS shows none. Enter answers No: the window
// asks only before something that cannot be undone.
func (w *Window) question(question, text string) *qt.QMessageBox {
	box := newBox(qt.QMessageBox__Question, "gosftpd", question+"\n\n"+text, qt.QMessageBox__Yes|qt.QMessageBox__No, w.win.QWidget)
	box.SetDefaultButtonWithButton(qt.QMessageBox__No)
	return box
}

// askYesNo asks a yes or no question: Window.confirm, which tests
// replace.
func (w *Window) askYesNo(question, text string) bool {
	box := w.question(question, text)
	defer box.DeleteLater()
	return w.exec(box) == int(qt.QMessageBox__Yes)
}

// generated is the dialog that shows a generated password.
type generated struct {
	dlg   *qt.QDialog
	field *qt.QLineEdit
	copy  *qt.QPushButton
	note  *qt.QLabel
}

// newGenerated builds the dialog that shows the password p of the person
// named who. It stays open when the password is copied, and goes with the
// password in plain text when it closes.
func (w *Window) newGenerated(who, p string) *generated {
	g := &generated{dlg: qt.NewQDialog(w.win.QWidget)}
	g.dlg.SetWindowTitle("Generated password")
	l := qt.NewQVBoxLayout2()
	l.SetSizeConstraint(qt.QLayout__SetFixedSize) // as large as the note needs, also once copied
	g.dlg.SetLayout(l.QLayout)
	l.AddWidget(newLabel(fmt.Sprintf("The password for %s:", who)).QWidget)
	row := qt.NewQHBoxLayout2()
	g.field = qt.NewQLineEdit3(p)
	g.field.SetReadOnly(true)
	g.field.SetAccessibleName("Generated password")
	g.field.SetMinimumWidth(g.field.FontMetrics().HorizontalAdvance(p) + 40)
	g.copy = newButton("Copy password", func() {
		qt.QGuiApplication_Clipboard().SetText(p)
		g.note.SetText(fmt.Sprintf("Copied. Paste it into a message to %s of its own, not into the one with the connection details, before you copy anything else and before you close this: "+
			"it is shown only now. Other programs can read what you copy.", who))
		announce(g.note.QObject)
	})
	row.AddWidget(g.field.QWidget)
	row.AddWidget(g.copy.QWidget)
	l.AddLayout(row.QLayout)
	g.note = newLabel("Send it to them in a safe way. It is shown only now: gosftpd keeps only a hash of it.")
	l.AddWidget(g.note.QWidget)
	buttons := qt.NewQDialogButtonBox7(qt.QDialogButtonBox__Close, g.dlg.QWidget)
	buttons.OnRejected(g.dlg.Reject)
	l.AddWidget(buttons.QWidget)
	return g
}

// showGenerated shows a generated password once, to copy.
func (w *Window) showGenerated(who, p string) {
	g := w.newGenerated(who, p)
	w.exec(g.dlg)
	g.field.SetText("")
	g.dlg.DeleteLater()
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
