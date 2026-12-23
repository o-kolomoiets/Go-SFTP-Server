// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"slices"

	qt "github.com/mappu/miqt/qt6"
)

// The keyboard: Tab goes through the controls as they stand in the window,
// and a change does not take the focus from where the person has it. Qt
// moves it on when a control is disabled, which every change does for a
// moment, and forgets it with the rows that are listed anew. The page has
// it meanwhile: there no key does anything but scroll.

// control is a control of the window: the nth of a part of it, which finds
// it again once the folders and the people were listed anew.
type control struct {
	part string
	n    int
	w    *qt.QWidget
}

// controls are the controls as they stand in the window.
func (w *Window) controls() []control {
	var cs []control
	add := func(part string, ws ...*qt.QWidget) {
		for i, c := range ws {
			cs = append(cs, control{part, i, c})
		}
	}
	add("page", w.scroll.QWidget)
	for _, r := range w.folders {
		add("folder "+r.folder.Name, r.find.QWidget, r.access.QWidget, r.remove.QWidget)
	}
	add("folders", w.addFolder.QWidget)
	for _, r := range w.peopleRows {
		add("person "+r.p.Name, r.access.QWidget, r.password.QWidget, r.toggle.QWidget, r.remove.QWidget)
	}
	add("people", w.name.QWidget, w.usePassword.QWidget, w.useKey.QWidget, w.password.QWidget, w.generate.QWidget, w.key.QWidget, w.addPersonB.QWidget)
	add("server", w.port.QWidget, w.onConflict.QWidget)
	add("details", w.detailControls...)
	add("activity", w.actFilter.QWidget, w.actClear.QWidget, w.actTable.QWidget, w.actWarnings.QWidget)
	add("buttons", w.start.QWidget, w.stop.QWidget, w.stopNow.QWidget)
	// On its own: pressed twice, it must not leave the focus on Stop sharing.
	add("restart", w.restartNow.QWidget)
	add("messages", w.status.QWidget, w.more.QWidget)
	return cs
}

// orderTabs has Tab go through the controls as they stand in the window:
// Qt would come to the rows of folders and people last, as they are made
// last.
func (w *Window) orderTabs() {
	cs := w.controls()
	for i := 1; i < len(cs); i++ {
		qt.QWidget_SetTabOrder(cs[i-1].w, cs[i].w)
	}
}

func same(a, b *qt.QWidget) bool {
	return a == nil && b == nil || a != nil && b != nil && a.UnsafePointer() == b.UnsafePointer()
}

// lostFocus is the control that gets the focus back.
type lostFocus struct {
	control
	at int // where it stood among the controls
}

// keepFocus runs f, which disables controls or lists them anew, and gives
// the focus back to the control that had it as soon as that can take it,
// unless the person has moved on.
func (w *Window) keepFocus(f func()) {
	if w.keeping { // a part of what an outer one runs
		f()
		return
	}
	w.keeping = true
	defer func() { w.keeping = false }()
	if now := w.win.FocusWidget(); w.lost == nil || !same(now, w.scroll.QWidget) {
		w.lost = nil
		cs := w.controls()
		if i := slices.IndexFunc(cs, func(c control) bool { return same(c.w, now) }); i >= 0 {
			w.lost = &lostFocus{control: cs[i], at: i}
		}
	}
	f()
	w.giveFocus()
}

// giveFocus gives the focus to the control that lost it. When that is
// gone, or stays disabled or hidden once nothing is under way, another one
// of its part gets it, or else the next one.
func (w *Window) giveFocus() {
	if w.lost == nil {
		return
	}
	cs := w.controls()
	usable := func(c control) bool { return c.w.IsVisible() && c.w.IsEnabled() }
	beside := func(c control) bool { return c.part == w.lost.part && usable(c) }
	i := slices.IndexFunc(cs, func(c control) bool { return c.part == w.lost.part && c.n == w.lost.n })
	if i < 0 || !usable(cs[i]) {
		if w.busy || w.state != idle && w.state != sharing {
			w.scroll.SetFocus()
			return
		}
		at := min(w.lost.at, len(cs)-1)
		for _, look := range []func() int{
			func() int { return after(cs, at, beside) },
			func() int { return slices.IndexFunc(cs, beside) },
			func() int { return after(cs, at, usable) },
			func() int { return slices.IndexFunc(cs, usable) }, // the page always is
		} {
			if i = look(); i >= 0 {
				break
			}
		}
	}
	w.lost = nil
	if !same(cs[i].w, w.win.FocusWidget()) {
		cs[i].w.SetFocus()
	}
}

// after is the index of the first of cs from i on that ok takes, -1 for
// none.
func after(cs []control, i int, ok func(control) bool) int {
	if j := slices.IndexFunc(cs[i:], ok); j >= 0 {
		return i + j
	}
	return -1
}
