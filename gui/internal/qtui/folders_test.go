// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
)

func folderNames(w *Window) string {
	var names []string
	for _, r := range w.folders {
		names = append(names, r.folder.Name)
	}
	return strings.Join(names, ",")
}

// row returns the row of the folder named name; an empty one, and an
// error, if there is none.
func row(t *testing.T, w *Window, name string) *folderRow {
	t.Helper()
	for _, r := range w.folders {
		if r.folder.Name == name {
			return r
		}
	}
	t.Errorf("no row of %s", name)
	return w.folders[0]
}

// shared returns a window, and its App, that has shared folders, by their
// paths, with partner, and shares no more.
func shared(t *testing.T, folders ...string) (*Window, *app.App) {
	t.Helper()
	w, a, _ := newWindow(t, Options{})
	share(t, w, folders...)
	stop(t, w)
	return w, a
}

// look has the window look for its folders now, as it does every
// checkEvery.
func look(t *testing.T, w *Window) {
	t.Helper()
	mainthread.Wait(func() { w.checked = time.Time{} })
	waitFor(t, "a look for the folders", func() bool { return !w.checked.IsZero() && !w.checking && !w.busy })
}

// find presses Find… next to the folder named name, and chooses path.
func find(t *testing.T, w *Window, name, path string) {
	t.Helper()
	mainthread.Wait(func() {
		ask := w.askFolder
		w.askFolder = func(string) string { w.askFolder = ask; return path }
		row(t, w, name).find.Click()
	})
	waitFor(t, "Find… of "+name, func() bool { return !w.busy })
}

// Folders change at once, once something was shared. Another folder never
// takes the name of one that is shared, and the last one cannot go.
func TestFolders(t *testing.T) {
	dir := t.TempDir()
	inbox, other := filepath.Join(dir, "Inbox"), filepath.Join(dir, "more", "Inbox")
	mkdirs(t, inbox, filepath.Dir(other), other, filepath.Join(dir, "{user}"))
	w, a := shared(t, inbox)
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)

	add(t, w, other)
	settled(t, w, "the other Inbox to be shared", sharing)
	mainthread.Wait(func() {
		if got := folderNames(w); got != "Inbox,Inbox 2" || w.waiting.IsVisible() || !a.Sharing() {
			t.Errorf("folders %s, waiting %q", got, w.waiting.Text())
		}
		if s := w.status.Text(); !strings.HasPrefix(s, "Added "+other+" as Inbox 2. Nobody may use it yet: press Access… next to a name.") {
			t.Errorf("status after Add folder…: %q", s)
		}
		w.AddFolder(inbox)
		if s := w.status.Text(); s != inbox+" is shared already, as Inbox." || w.busy {
			t.Errorf("status after the same folder again: %q", s)
		}
		w.AddFolder(filepath.Join(dir, "{user}"))
		if s := w.status.Text(); !strings.Contains(s, "stands for the person who connects") || w.busy || len(w.folders) != 2 {
			t.Errorf("status after a folder named {user}: %q", s)
		}
		answer := false
		w.confirm = func(question, text string) bool {
			if question != "Stop sharing Inbox?" || !strings.Contains(text, "partner loses access to Inbox") {
				t.Errorf("asked %q: %s", question, text)
			}
			return answer
		}
		row(t, w, "Inbox").remove.Click()
		if w.busy {
			t.Error("Inbox goes after No")
		}
		answer = true
		row(t, w, "Inbox").remove.Click()
	})
	settled(t, w, "Inbox to go", sharing)
	mainthread.Wait(func() {
		if got := folderNames(w); got != "Inbox 2" || w.folders[0].remove.IsEnabled() || len(person(w, "partner").p.Access) != 0 {
			t.Errorf("folders %s, Remove enabled %v, partner %+v", got, w.folders[0].remove.IsEnabled(), person(w, "partner").p)
		}
		if s := w.status.Text(); !strings.HasPrefix(s, "Stopped sharing Inbox. partner may use no folder now:") {
			t.Errorf("status after Remove: %q", s)
		}
	})
}

// A folder whose own name cannot be used gets one that the person chooses.
func TestFolderNameAsked(t *testing.T) {
	w, _, inbox := newWindow(t, Options{})
	dir := filepath.Join(filepath.Dir(inbox), "Übergabe 2026")
	mkdirs(t, dir)
	name, ok, asked := "", false, 0
	mainthread.Wait(func() {
		w.askName = func(path, suggested string, taken []string) (string, bool) {
			asked++
			if path != dir || suggested != "Ubergabe 2026" || !slices.Equal(taken, []string{"Inbox"}) {
				t.Errorf("asked for the name of %s with %q, taken %q", path, suggested, taken)
			}
			return name, ok
		}
	})
	add(t, w, inbox, dir) // a question only about dir
	mainthread.Wait(func() {
		if folderNames(w) != "Inbox" || w.status.Text() != "Nothing was changed." {
			t.Errorf("after Cancel: folders %s, status %q", folderNames(w), w.status.Text())
		}
		name, ok = "Uebergabe", true
	})
	add(t, w, dir)
	mainthread.Wait(func() {
		if folderNames(w) != "Inbox,Uebergabe" || asked != 2 || w.status.Text() != "Added "+dir+" as Uebergabe." {
			t.Errorf("folders %s, asked %d times, status %q", folderNames(w), asked, w.status.Text())
		}

		f := w.newNameForm(dir, "Ubergabe 2026", []string{"Inbox"})
		defer f.dlg.DeleteLater()
		f.dlg.Show()
		width := f.dlg.Width()
		for _, tc := range []struct {
			text string
			ok   bool
			note string
		}{
			{"Ubergabe 2026", true, folderRule},
			{" Uebergabe ", true, folderRule},
			{"", false, folderRule},
			{"inbox", false, "Another folder has this name. Try inbox 2."},
			{"Übergabe", false, "This name cannot be used. " + folderRule + " Try Ubergabe."},
			{"a/b", false, "This name cannot be used. " + folderRule + " Try b."},
			{"NUL", false, "This name cannot be used. " + folderRule + " Try Folder NUL."},
		} {
			f.field.SetText(tc.text)
			if f.ok.IsEnabled() != tc.ok || f.note.Text() != tc.note || f.field.AccessibleDescription() != tc.note {
				t.Errorf("%q: OK enabled %v, %q", tc.text, f.ok.IsEnabled(), f.note.Text())
			}
			qt.QCoreApplication_SendPostedEvents() // the new layout
			if all := f.note.HeightForWidth(f.note.Width()); f.note.Height() < all || f.dlg.Width() != width {
				t.Errorf("%q: the note needs %d pixels and has %d; the dialog is %d wide, was %d", tc.text, all, f.note.Height(), f.dlg.Width(), width)
			}
		}
	})
}

// A folder made read-only leaves people who may only upload with nothing:
// the window names them.
func TestReadOnly(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _ := shared(t, inbox)
	readOnly := func(choice int) {
		mainthread.Wait(func() {
			w.folders[0].access.SetCurrentIndex(choice)
			w.folderAccessChanged(w.folders[0])
		})
		settled(t, w, "the change", idle)
	}
	readOnly(accessRead)
	if s := status(w); !strings.HasPrefix(s, "Inbox is read-only. partner may only upload to it, so they can do nothing there any more: to let them download, press Access…") || !on(func() bool { return w.cur.Settings.Folders[0].ReadOnly }) {
		t.Errorf("status: %q", s)
	}
	readOnly(accessUpload)
	if s := status(w); s != "People may upload to Inbox, if their access allows it." || on(func() bool { return w.cur.Settings.Folders[0].ReadOnly }) {
		t.Errorf("status: %q", s)
	}
}

// A folder that this user may not open is not added: gosftpd would not
// start with it, and nobody could connect any more. One that they may not
// write to is added read-only.
func TestAddWithoutPermission(t *testing.T) {
	dir := t.TempDir()
	inbox, closed, locked := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Closed"), filepath.Join(dir, "Locked")
	mkdirs(t, inbox, closed, locked, filepath.Join(locked, "in"))
	chmod(t, closed, 0)
	chmod(t, locked, 0o500)
	w, a, _ := newWindow(t, Options{})
	refused := func() {
		t.Helper()
		before := on(func() string { return folderNames(w) })
		for path, want := range map[string]string{
			closed:                     "Error: You have no permission to open " + closed + ", so it cannot be shared: choose another folder.",
			filepath.Join(closed, "x"): "Error: You have no permission to open " + closed + "/x, so it cannot be shared: choose another folder.",
			filepath.Join(dir, "x"):    "Error: " + dir + "/x was not found, or its disk does not answer: choose another folder, or try again.",
		} {
			add(t, w, path)
			if s, got := status(w), on(func() string { return folderNames(w) }); s != want || got != before {
				t.Errorf("status %q, folders %s, want %q and %s", s, got, want, before)
			}
		}
	}
	refused()
	key := share(t, w, inbox)
	pid := on(func() int { return w.shown.PID })
	refused()
	if on(func() int { return w.shown.PID }) != pid || !a.Sharing() {
		t.Error("a refused folder stopped or restarted the server")
	}

	add(t, w, locked)
	settled(t, w, "Locked to be shared", sharing)
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Added "+locked+" as Locked, read-only: you have no permission to write to it, so nobody can upload to it. Nobody may use it yet:") || !row(t, w, "Locked").folder.ReadOnly {
			t.Errorf("status %q, folder %+v", s, row(t, w, "Locked").folder)
		}
		row(t, w, "Locked").access.SetCurrentIndex(accessUpload)
		w.folderAccessChanged(row(t, w, "Locked"))
	})
	settled(t, w, "uploads to Locked", sharing)
	if s := status(w); !strings.HasPrefix(s, "People may upload to Locked, if their access allows it. You have no permission to write to Locked yourself, so people can upload only to the folders in it where you have.") {
		t.Errorf("status %q", s)
	}
	waitFor(t, "what waits for a restart", func() bool { return w.state == sharing && !w.busy && !w.waiting.IsVisible() })
	if out, err := sftp(t, w, "partner", key, "put "+key+" x\n"); err != nil {
		t.Errorf("partner no longer uploads: %v\n%s", err, out)
	}
}

// A shared folder that is closed to this user later on is named as such,
// and gosftpd is neither started nor restarted without it.
func TestFolderCloses(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a := shared(t, inbox, docs)
	const why = "You have no permission to open the folder Docs at "
	hint := docs + ", so it cannot be shared: to share without it, press Remove."
	chmod(t, docs, 0)
	mainthread.Wait(func() { w.start.Click() })
	settled(t, w, "the start to be refused", idle)
	mainthread.Wait(func() {
		if s := w.status.Text(); s != "Error: Sharing did not start. "+why+hint || a.Sharing() {
			t.Errorf("status %q", s)
		}
		if r := row(t, w, "Docs"); r.label.Text() != "Docs: "+docs+" (you may not open it)" || r.find.IsVisible() {
			t.Errorf("row %q, Find… visible %v", r.label.Text(), r.find.IsVisible())
		}
	})
	chmod(t, docs, 0o700)
	look(t, w)
	if s := status(w); s != "You may open the folder Docs again. Press Start sharing to share these folders again." {
		t.Errorf("status: %q", s)
	}
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	pid := on(func() int { return w.shown.PID })
	chmod(t, docs, 0)
	mainthread.Wait(func() { w.restart("") }) // before the window has looked
	settled(t, w, "the restart to be refused", sharing)
	if s := status(w); s != "Error: The server was not restarted, and shares as before. "+why+hint || on(func() int { return w.shown.PID }) != pid || !a.Sharing() {
		t.Errorf("status %q", s)
	}

	// Missing and closed at once: each is told what to do about it.
	rename(t, inbox, inbox+".away")
	look(t, w)
	if s := status(w); !strings.HasPrefix(s, "The folder Inbox was not found at "+inbox+". If you moved or renamed it, press Find…") {
		t.Errorf("status: %q", s)
	}
	both := on(func() string { return cannotShare(w.cur.Settings.Folders, w.cur.Missing, w.cur.Closed) })
	if !strings.HasPrefix(both, "The folder Inbox was not found") || !strings.HasSuffix(both, " "+why+docs+", so it cannot be shared.") {
		t.Errorf("both: %q", both)
	}
	rename(t, inbox+".away", inbox)
}

// What gosftpd refuses by the path alone is refused before it is asked, in
// plain words: a folder in or around a shared one, or with the app's own
// files.
func TestFolderInAnother(t *testing.T) {
	dir := t.TempDir()
	inbox, sub, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Inbox", "2026"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, sub, docs)
	w, a := shared(t, inbox)
	state := a.G.Layout.Dir
	const both = "which is shared already: a folder and one inside it cannot both be shared."
	refused := map[string]string{
		sub:                 "Error: " + sub + " is inside the folder Inbox, " + both + " To share only this one, remove Inbox first.",
		dir:                 "Error: " + dir + " holds the folder Inbox, " + both + " To share all of it, remove Inbox first.",
		filepath.Dir(state): "Error: " + filepath.Dir(state) + " cannot be shared as a whole: it holds the keys and settings of gosftpd-gui itself. Choose a folder inside it.",
		state:               "Error: " + state + " cannot be shared as a whole: it holds the keys and settings of gosftpd-gui itself. Choose a folder inside it.",
		state + "/audit":    "Error: " + state + "/audit belongs to gosftpd-gui itself: choose another folder.",
	}
	for path, want := range refused {
		add(t, w, path)
		if s, got := status(w), on(func() string { return folderNames(w) }); s != want || got != "Inbox" {
			t.Errorf("status %q, folders %s, want %q", s, got, want)
		}
	}
	add(t, w, docs)
	settled(t, w, "Docs to be shared", idle)
	rename(t, docs, docs+".away")
	look(t, w)
	refused[filepath.Join(dir, "none")] = "Error: " + dir + "/none was not found, or its disk does not answer: choose another folder, or try again."
	for path, want := range refused {
		find(t, w, "Docs", path)
		if s, got := status(w), on(func() string { return row(t, w, "Docs").folder.Path }); s != want || got != docs {
			t.Errorf("Find…: status %q, folder %s, want %q", s, got, want)
		}
	}
	// A name that only begins like the one of a shared folder is no matter.
	add(t, w, docs+".away")
	settled(t, w, "Docs.away to be shared", idle)
	if got := on(func() string { return folderNames(w) }); got != "Docs,Docs.away,Inbox" {
		t.Errorf("folders %s, status %q", got, status(w))
	}
}

// While the window does not share, it tells of a folder that another one
// took the place of all the same, before the start or with it.
func TestReplacedWhileNotSharing(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _ := shared(t, inbox, docs)
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	look(t, w)
	if s := status(w); s != "Docs is another folder now, of the same name and place: that one is shared when you start sharing. Press Start sharing to share these folders again." {
		t.Errorf("status: %q", s)
	}
	mainthread.Wait(func() { w.setStatus("read") })
	look(t, w)
	if s := status(w); s != "read" {
		t.Errorf("told again: %q", s)
	}
	rename(t, inbox, inbox+".old")
	mkdirs(t, inbox)
	mainthread.Wait(func() { w.start.Click() }) // before the window has looked
	started(t, w)
	if s := status(w); !strings.HasPrefix(s, "Sharing on port ") || !strings.HasSuffix(s, " Inbox is another folder now, of the same name and place: that one is shared from now on.") {
		t.Errorf("status: %q", s)
	}
}

// Folders that were moved are named as not found, and Find… shares them
// from their new place with the people they had, also when both moved.
func TestFindFolder(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox, docs)
	rename(t, inbox, inbox+".new")
	rename(t, docs, docs+".new")

	w := open(t, a, Options{})
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "The folders Docs and Inbox were not found.") {
			t.Errorf("status with both folders moved: %q", s)
		}
		if r := row(t, w, "Inbox"); r.label.Text() != "Inbox: "+inbox+" (not found)" || !r.find.IsVisible() {
			t.Errorf("row %q, Find… visible %v", r.label.Text(), r.find.IsVisible())
		}
		w.start.Click()
	})
	settled(t, w, "the start to fail", idle)
	if s := status(w); !strings.HasPrefix(s, "Error: Sharing did not start. The folders Docs and Inbox were not found.") {
		t.Errorf("status after Start sharing: %q", s)
	}
	find(t, w, "Inbox", "") // cancelled
	if got := on(func() string { return row(t, w, "Inbox").folder.Path }); got != inbox {
		t.Errorf("a cancelled Find… changed the folder to %s", got)
	}
	// Each is saved at once, though the other is still missing.
	find(t, w, "Inbox", inbox+".new")
	mainthread.Wait(func() {
		if s := w.status.Text(); s != "Found Inbox at "+inbox+".new. The people who may use it keep their access." {
			t.Errorf("status after Inbox was found: %q", s)
		}
		if in, d := row(t, w, "Inbox"), row(t, w, "Docs"); in.label.Text() != "Inbox: "+inbox+".new" || in.find.IsVisible() || !d.find.IsVisible() {
			t.Errorf("rows %q and %q, Find… visible %v and %v", in.label.Text(), d.label.Text(), in.find.IsVisible(), d.find.IsVisible())
		}
	})
	find(t, w, "Docs", inbox+".new")
	if s := status(w); !strings.Contains(s, "is shared already, as Inbox") {
		t.Errorf("status after the folder of Inbox was chosen for Docs: %q", s)
	}
	find(t, w, "Docs", docs+".new")
	mainthread.Wait(func() {
		if len(w.cur.Missing) != 0 || len(person(w, "partner").p.Access) != 2 {
			t.Errorf("missing %q, partner may use %v (status %q)", w.cur.Missing, person(w, "partner").p.Access, w.status.Text())
		}
		w.start.Click()
	})
	started(t, w)
}

// A look for the folders that something else overtook, which looked too,
// does not count.
func TestOvertakenLook(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, _ := shared(t, inbox)
	rename(t, inbox, inbox+".away")
	mainthread.Wait(func() {
		w.checked = time.Now() // no other look
		w.checkFolders()
		w.showConfig()
	})
	waitFor(t, "the look", func() bool { return !w.checking })
	mainthread.Wait(func() {
		if len(w.cur.Missing) != 0 {
			t.Errorf("an old look says that %q are missing", w.cur.Missing)
		}
	})
}

// While sharing, the window tells of a folder that goes away, on its row
// too, and has gosftpd share it again when it is back. No restart is made
// or offered meanwhile, since gosftpd would not start without it.
func TestFolderGoesAway(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, a := shared(t, inbox, docs)
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	pid := on(func() int { return w.shown.PID })

	rename(t, docs, docs+".away")
	look(t, w)
	mainthread.Wait(func() {
		if r := row(t, w, "Docs"); !r.find.IsVisible() || !strings.HasSuffix(r.label.Text(), " (not found)") {
			t.Errorf("row %q, Find… visible %v", r.label.Text(), r.find.IsVisible())
		}
		if s := w.status.Text(); !strings.HasPrefix(s, "The folder Docs was not found at "+docs+".") {
			t.Errorf("status with Docs gone: %q", s)
		}
		w.setStatus("read")
	})
	look(t, w)
	if s := status(w); s != "read" {
		t.Errorf("told again: %q", s)
	}

	// Another change is saved, and applies as far as it can.
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "host_key_auto_generate = true", "host_key_auto_generate = false", 1)
	})
	mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": "read", "Docs": "read"}) })
	settled(t, w, "partner's access", sharing)
	mainthread.Wait(func() {
		w.tick()
		if got := w.waiting.Text(); !strings.HasSuffix(got, "It cannot without the folder Docs: find or remove it first.") || w.restartNow.IsVisible() {
			t.Errorf("waiting %q, Restart now visible %v", got, w.restartNow.IsVisible())
		}
		if w.state != sharing || w.shown.PID != pid || !a.Sharing() {
			t.Error("restarted with a folder missing")
		}
	})

	// Back: read again, and with it comes the restart that waited.
	rename(t, docs+".away", docs)
	look(t, w)
	waitFor(t, "the restart", func() bool { return w.state == sharing && w.shown.PID != pid })
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "The folder Docs is there again.") {
			t.Errorf("status with Docs back: %q", s)
		}
		if r := row(t, w, "Docs"); r.find.IsVisible() || w.waiting.IsVisible() {
			t.Errorf("row %q, waiting %q", r.label.Text(), w.waiting.Text())
		}
	})
	if pid == on(func() int { return w.shown.PID }) {
		t.Error("not restarted")
	}

	// Find… asks nothing about a folder that is back meanwhile.
	pid = on(func() int { return w.shown.PID })
	rename(t, docs, docs+".away")
	look(t, w)
	rename(t, docs+".away", docs)
	mainthread.Wait(func() { row(t, w, "Docs").find.Click() })
	waitFor(t, "Docs to be back", func() bool { return !w.busy && w.state == sharing && len(w.cur.Missing) == 0 })
	if s := status(w); !strings.HasPrefix(s, "The folder Docs is there again.") {
		t.Errorf("status after Find… of a folder that is back: %q", s)
	}
}

// gosftpd keeps the directories it shares open, wherever they are moved
// to. A folder that was moved is shared no more all the same, except with
// those connected, and one that takes its place is shared instead.
func TestMovedFolderIsNotShared(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	w, _, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs)
	put := func(name string) error {
		_, err := sftp(t, w, "partner", key, "put "+key+" /Docs/"+name+"\n")
		return err
	}
	in := func(dir, name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	if err := put("one"); err != nil || !in(docs, "one") {
		t.Fatalf("an upload to Docs: %v", err)
	}
	end := connect(t, w, "partner", key)

	rename(t, docs, docs+".away")
	look(t, w)
	if err := put("two"); err == nil || in(docs+".away", "two") {
		t.Errorf("an upload to Docs after it was moved: %v", err)
	}
	if _, err := sftp(t, w, "partner", key, "put "+key+" /Inbox/two\n"); err != nil {
		t.Errorf("an upload to Inbox once Docs was moved: %v", err)
	}
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "The folder Docs was not found at "+docs+".") || !strings.HasSuffix(s, "to share without it, press Remove.") {
			t.Errorf("status: %q", s)
		}
		if got := w.waiting.Text(); got != "partner keeps the access they had until they disconnect. Stop sharing ends their connections." || w.restartNow.IsVisible() {
			t.Errorf("waiting %q, Restart now visible %v", got, w.restartNow.IsVisible())
		}
	})
	end()
	waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 && !w.waiting.IsVisible() })

	// Back: where Landlock confines gosftpd, a directory that is not the
	// one it began with needs a restart, which comes by itself.
	shared := func(name, dir string) {
		t.Helper()
		look(t, w)
		waitFor(t, name+" in Docs", func() bool { return w.state == sharing && !w.busy && !w.waiting.IsVisible() })
		if err := put(name); err != nil || !in(dir, name) {
			t.Errorf("an upload to Docs: %v (status %q)", err, status(w))
		}
	}
	rename(t, docs+".away", docs)
	shared("three", docs)

	// Another one of the same name takes its place between two looks.
	rename(t, docs, docs+".old")
	mkdirs(t, docs)
	shared("four", docs)
	if in(docs+".old", "four") {
		t.Error("an upload to Docs went to the one of before")
	}
	if s := status(w); !strings.HasPrefix(s, "Docs is another folder now, of the same name and place: that one is shared from now on.") {
		t.Errorf("status: %q", s)
	}
	mainthread.Wait(func() { w.setStatus("read") })
	look(t, w)
	if s := status(w); s != "read" {
		t.Errorf("told again: %q", s)
	}
}

// A folder that is removed while another one is missing is taken from its
// people at once, not only once the other is found.
func TestRemoveWithOneMissing(t *testing.T) {
	dir := t.TempDir()
	inbox, docs, pics := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs"), filepath.Join(dir, "Pics")
	mkdirs(t, inbox, docs, pics)
	w, _, _ := newWindow(t, Options{})
	key := share(t, w, inbox, docs, pics)
	rename(t, pics, pics+".away")
	look(t, w)
	mainthread.Wait(func() {
		w.confirm = func(string, string) bool { return true }
		row(t, w, "Docs").remove.Click()
	})
	settled(t, w, "Docs to go", sharing)
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Stopped sharing Docs.") || folderNames(w) != "Inbox,Pics" {
			t.Errorf("status %q, folders %s", s, folderNames(w))
		}
	})
	if out, err := sftp(t, w, "partner", key, "put "+key+" /Docs/x\n"); err == nil {
		t.Errorf("partner still uploads to Docs:\n%s", out)
	}
	if out, err := sftp(t, w, "partner", key, "put "+key+" /Inbox/x\n"); err != nil {
		t.Errorf("partner no longer uploads to Inbox: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(docs, "x")); err == nil {
		t.Error("a file arrived in Docs")
	}
}

// A restart that gosftpd would not survive is not made: it shares as
// before.
func TestRestartKept(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "Inbox")
	mkdirs(t, inbox)
	w, a := shared(t, inbox)
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)
	pid := on(func() int { return w.shown.PID })
	rename(t, inbox, inbox+".away")
	mainthread.Wait(func() { w.restart("") }) // before the window has looked
	settled(t, w, "the restart to be refused", sharing)
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Error: The server was not restarted, and shares as before. The folder Inbox was not found at "+inbox) || w.shown.PID != pid {
			t.Errorf("status %q", s)
		}
		if !row(t, w, "Inbox").find.IsVisible() || !w.held {
			t.Errorf("Find… is not offered, or the window tries again by itself")
		}
	})
	if !a.Sharing() {
		t.Error("sharing stopped")
	}
}

// The only folder is gone for good: another one is added, and then the
// missing one can be removed.
func TestReplaceMissingFolder(t *testing.T) {
	dir := t.TempDir()
	inbox, docs := filepath.Join(dir, "Inbox"), filepath.Join(dir, "Docs")
	mkdirs(t, inbox, docs)
	_, a := shared(t, inbox)
	if err := os.RemoveAll(inbox); err != nil {
		t.Fatal(err)
	}
	w := open(t, a, Options{})
	mainthread.Wait(func() {
		if w.folders[0].remove.IsEnabled() {
			t.Error("the only folder can be removed")
		}
	})
	add(t, w, docs)
	settled(t, w, "Docs to be shared", idle)
	mainthread.Wait(func() {
		if s := w.status.Text(); !strings.HasPrefix(s, "Added "+docs+" as Docs.") || folderNames(w) != "Docs,Inbox" || !row(t, w, "Inbox").find.IsVisible() {
			t.Errorf("after Docs was added: folders %s, status %q", folderNames(w), s)
		}
		w.confirm = func(string, string) bool { return true }
		row(t, w, "Inbox").remove.Click()
	})
	settled(t, w, "Inbox to go", idle)
	mainthread.Wait(func() {
		if len(w.cur.Missing) != 0 || folderNames(w) != "Docs" {
			t.Errorf("missing %q, folders %s, status %q", w.cur.Missing, folderNames(w), w.status.Text())
		}
		w.start.Click()
	})
	started(t, w)
}

// A folder of their own for each person, made by hand, is there when the
// directory that holds them is, and Find… keeps it one for each.
func TestPersonFolders(t *testing.T) {
	dir := t.TempDir()
	inbox, homes := filepath.Join(dir, "Inbox"), filepath.Join(dir, "homes")
	mkdirs(t, inbox, homes, filepath.Join(homes, "partner"))
	_, a := shared(t, inbox)
	byHand(t, a, func(s string) string {
		return strings.Replace(s, "path = \""+inbox+"\"", "path = \""+homes+"/{user}\"", 1)
	})
	w := open(t, a, Options{})
	mainthread.Wait(func() {
		if r := row(t, w, "Inbox"); r.label.Text() != "Inbox: "+homes+"/{user} (a folder of their own for each person)" || r.find.IsVisible() || len(w.cur.Missing) != 0 {
			t.Errorf("row %q, Find… visible %v, missing %q", r.label.Text(), r.find.IsVisible(), w.cur.Missing)
		}
	})
	rename(t, homes, homes+".new")
	look(t, w)
	if s := status(w); !strings.HasPrefix(s, "The folder Inbox was not found at "+homes+".") {
		t.Errorf("status with the homes moved: %q", s)
	}
	find(t, w, "Inbox", homes+".new")
	if got := on(func() string { return row(t, w, "Inbox").folder.Path }); got != homes+".new/{user}" || on(func() int { return len(w.cur.Missing) }) != 0 {
		t.Errorf("Find… shares %s (status %q)", got, status(w))
	}
}
