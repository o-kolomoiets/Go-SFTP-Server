// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"path/filepath"
	"slices"
	"testing"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

// Tab goes through every control once, as they stand in the window: from
// left to right, then down.
func TestTabOrder(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _ := shared(t, inbox, docs)
	mainthread.Wait(func() {
		w.askAccess = func(_ string, folders []supervisor.Folder, _ map[string]string, _ bool) (map[string]string, bool) {
			return app.FullAccess(folders), true
		}
		w.name.SetText("bob")
		w.usePassword.SetChecked(true)
		w.password.SetText("correct horse")
		w.start.Click()
	})
	started(t, w)
	mainthread.Wait(func() {
		if len(w.folders) != 2 || len(w.peopleRows) != 2 {
			t.Errorf("%d folders and %d people", len(w.folders), len(w.peopleRows))
		}
		w.more.SetVisible(true)
		cs := w.controls()
		takesTab := func(c *qt.QWidget) bool {
			return c.IsVisible() && c.IsEnabled() && c.FocusPolicy()&qt.TabFocus != 0 && c.FocusProxy() == nil
		}
		var want, got []int
		for i, c := range cs {
			if takesTab(c.w) {
				want = append(want, i)
			}
		}
		got = append(got, 0)
		for c := w.scroll.NextInFocusChain(); !same(c, w.scroll.QWidget); c = c.NextInFocusChain() {
			if !takesTab(c) {
				continue
			}
			i := slices.IndexFunc(cs, func(o control) bool { return same(o.w, c) })
			if i < 0 {
				t.Errorf("Tab comes to a %s that is not one of the controls: %q", c.MetaObject().ClassName(), c.AccessibleName())
			}
			got = append(got, i)
		}
		if len(want) < 30 || !slices.Equal(got, want) {
			t.Errorf("Tab goes through the controls %v, want %v", got, want)
		}
		at := func(c control) (x, y int) {
			from := qt.NewQPoint2(0, 0)
			defer from.Delete()
			p := c.w.MapTo2(w.win.QWidget, from)
			return p.X(), p.Y()
		}
		for n := 2; n < len(want); n++ { // the page, which holds them, comes first
			a, b := cs[want[n-1]], cs[want[n]]
			if b.part == "buttons" && a.part != "buttons" {
				continue // from the end of the page, which scrolls, to below it
			}
			ax, ay := at(a)
			bx, by := at(b)
			if below, right := by >= ay+a.w.Height(), by+b.w.Height() > ay && bx >= ax+a.w.Width(); !below && !right {
				t.Errorf("%s %d stands at %d,%d, and %s %d, which Tab comes to before, at %d,%d", b.part, b.n, bx, by, a.part, a.n, ax, ay)
			}
		}
	})
}

// A change leaves the keyboard focus where it was, or next to it, also
// when it lists the folders and people anew, and a person who goes
// somewhere else meanwhile stays there.
func TestFocusStays(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _ := shared(t, inbox, docs)
	has := func(what string, c func() *qt.QWidget) {
		t.Helper()
		mainthread.Wait(func() {
			if !same(w.win.FocusWidget(), c()) {
				i := slices.IndexFunc(w.controls(), func(c control) bool { return same(c.w, w.win.FocusWidget()) })
				t.Errorf("%s: the focus is on the control %d", what, i)
			}
		})
	}
	press := func(b *qt.QPushButton) {
		b.SetFocus()
		b.Click()
	}

	mainthread.Wait(func() {
		w.onConflict.SetFocus()
		w.onConflict.SetCurrentIndex(1)
		w.setOnConflict(1)
	})
	settled(t, w, "on_conflict", idle)
	has("after a choice", func() *qt.QWidget { return w.onConflict.QWidget })

	mainthread.Wait(func() { press(person(w, "partner").toggle) })
	settled(t, w, "partner to be disabled", idle)
	has("after Disable", func() *qt.QWidget { return person(w, "partner").toggle.QWidget })

	mainthread.Wait(func() {
		press(person(w, "partner").toggle)
		if !w.busy || !same(w.win.FocusWidget(), w.scroll.QWidget) {
			t.Error("no change runs, or the page does not have the focus meanwhile")
		}
		w.name.SetFocus()
		w.name.SetText("amy")
	})
	settled(t, w, "partner to be enabled", idle)
	has("after Name was clicked meanwhile", func() *qt.QWidget { return w.name.QWidget })
	if got := on(w.name.Text); got != "amy" {
		t.Errorf("Name has %q after the change", got)
	}

	mainthread.Wait(func() {
		w.name.SetText("")
		w.confirm = func(string, string) bool { return true }
		press(row(t, w, "Docs").remove)
	})
	settled(t, w, "Docs to go", idle)
	has("after a folder was removed, with one left", func() *qt.QWidget { return w.addFolder.QWidget })

	mainthread.Wait(func() { press(w.start) })
	started(t, w)
	has("after Start sharing", func() *qt.QWidget { return w.stop.QWidget })
	mainthread.Wait(func() { press(w.stop) })
	settled(t, w, "the stop", idle)
	has("after Stop sharing", func() *qt.QWidget { return w.start.QWidget })
}
