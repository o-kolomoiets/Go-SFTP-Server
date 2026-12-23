// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// The connection details: what the people who connect need, for one of
// them at a time.

// detail is a line of the connection details, with the accessible name
// of its Copy button.
type detail struct{ key, label string }

var detailLines = []detail{
	{"user", "User"},
	{"host", "Host"},
	{"addresses", "This computer's addresses"},
	{"port", "Port"},
	{"fingerprint", "Host key fingerprint"},
	{"known_hosts", "known_hosts line"},
	{"command", "Command"},
}

func (w *Window) buildDetails() *qt.QGroupBox {
	w.details = qt.NewQGroupBox3("Connection details")
	l := qt.NewQVBoxLayout2()
	w.details.SetLayout(l.QLayout)
	l.AddWidget(newLabel("Choose a person, press Copy all, and send them what it copied. " +
		"If their program does not find the host, they try the first address instead, then the next. " +
		"The fingerprint lets them check that they reach this computer.").QWidget)
	form := qt.NewQFormLayout2()
	for _, d := range detailLines {
		lower := strings.ToLower(d.label[:1]) + d.label[1:]
		row := qt.NewQHBoxLayout2()
		var text func() string
		label := newLabel(d.label + ":")
		label.SetWordWrap(false)
		if d.key == "user" {
			w.userBox = newComboBox()
			w.userBox.SetAccessibleName(d.label)
			w.userBox.OnActivated(func(i int) { w.showUser(w.userBox.ItemText(i)) })
			// A screen reader takes what it is for from its label (addRow).
			label.SetBuddy(w.userBox.QWidget)
			row.AddWidget2(w.userBox.QWidget, 1)
			w.copyAll = qt.NewQPushButton3("Copy all")
			w.copyAll.SetAccessibleName("Copy all details")
			w.copyAll.SetAccessibleDescription("Copies all that this person needs to connect, except a password")
			w.copyAll.OnClicked(w.copyDetails)
			row.AddWidget(w.copyAll.QWidget)
			w.detailControls = append(w.detailControls, w.userBox.QWidget, w.copyAll.QWidget)
			text = func() string { return w.user }
		} else {
			field := qt.NewQLineEdit2()
			field.SetReadOnly(true)
			field.SetAccessibleName(d.label)
			row.AddWidget(field.QWidget)
			w.detailControls = append(w.detailControls, field.QWidget)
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
		w.detailControls = append(w.detailControls, copyButton.QWidget)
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

// showDetails shows the connection details of the running server.
func (w *Window) showDetails(d supervisor.Details, user string) {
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
}

// toDetails moves the page to the connection details: sending them is what
// comes next.
func (w *Window) toDetails() {
	// Once the page is laid out with them.
	mainthread.Start(func() { w.scroll.EnsureWidgetVisible(w.details.QWidget) })
}

// showUser shows the connection details for user: the first person who may
// log in when user may not, and nobody when none may.
func (w *Window) showUser(user string) {
	var names []string
	for _, p := range w.cur.People {
		if p.Status == "active" {
			names = append(names, p.Name)
		}
	}
	if !slices.Contains(names, user) {
		user = strings.Join(names[:min(1, len(names))], "")
	}
	if !slices.Equal(names, w.users) {
		w.users = names
		w.userBox.Clear()
		w.userBox.AddItems(names)
		w.userBox.SetEnabled(len(names) > 0)
	}
	w.userBox.SetCurrentIndex(slices.Index(names, user))
	command := ""
	if user != "" && w.shown.Port != 0 {
		command = w.shown.SFTPCommand(user)
	}
	w.user = user
	w.copyAll.SetEnabled(user != "")
	w.fields["command"].SetText(command)
	w.fields["command"].SetCursorPosition(0)
}

// copyDetails copies all that the person shown needs to connect.
func (w *Window) copyDetails() {
	i := slices.IndexFunc(w.cur.People, func(p supervisor.Person) bool { return p.Name == w.user })
	if i < 0 {
		return
	}
	qt.QGuiApplication_Clipboard().SetText(detailsText(w.shown, w.cur.People[i]))
	msg := fmt.Sprintf("Copied what %s needs to connect: paste it into a message to them.", w.user)
	if w.cur.People[i].Password {
		msg += " Their password is not in it: send that another way."
	}
	w.setStatus(msg)
}

// detailsText is the connection details as a message to the person p.
func detailsText(d supervisor.Details, p supervisor.Person) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("Connect with an SFTP program, such as FileZilla, WinSCP or sftp:")
	line("")
	line("Host: %s", d.Host)
	if others := without(d.Addresses, []string{d.Host}); len(others) > 0 {
		line("If that host is not found, try instead: %s", strings.Join(others, ", then "))
	}
	line("Port: %d", d.Port)
	line("User: %s", p.Name)
	if how := signIn(p); len(how) > 0 {
		line("Sign in with: your %s", strings.ReplaceAll(strings.Join(how, " or your "), "public key", "key"))
	}
	line("Host key fingerprint, to check that you reached the right computer: %s", d.HostKeyFingerprint)
	line("")
	line("In a terminal: %s", d.SFTPCommand(p.Name))
	line("The host key for ~/.ssh/known_hosts, one line: %s", d.KnownHosts)
	return b.String()
}
