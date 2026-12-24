// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/gosftpdtest"
	"github.com/o-kolomoiets/go-sftp-server/gui/internal/supervisor"
)

func TestStateText(t *testing.T) {
	since := time.Date(2026, 11, 19, 10, 42, 0, 0, time.Local)
	for _, tc := range []struct {
		s    app.Snapshot
		want string
	}{
		{app.Snapshot{}, "Not sharing."},
		{app.Snapshot{Sharing: true, Landlock: "v5"}, "Sharing. Landlock (v5) limits gosftpd"},
		{app.Snapshot{Sharing: true, Landlock: "unavailable"}, "without Landlock: this system does not offer it"},
		{app.Snapshot{Sharing: true, Connected: []supervisor.Session{{User: "alice", Since: since}}}, "Sharing. Connected: alice since 10:42."},
	} {
		if got := stateText(tc.s); !strings.Contains(got, tc.want) {
			t.Errorf("stateText(%+v) = %q, want %q", tc.s, got, tc.want)
		}
	}
}

func TestWarningText(t *testing.T) {
	now := time.Date(2026, 11, 19, 18, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		w    app.Warning
		want string
	}{
		{app.Warning{Time: now.Add(-time.Hour), Text: "One.", Times: 1}, "17:00:00  One."},
		{app.Warning{Time: now.Add(-48 * time.Hour), Text: "Two.", Times: 3}, "17 Nov 18:00  Two. (3 times)"},
	} {
		if got := warningText(tc.w, now); got != tc.want {
			t.Errorf("warningText = %q, want %q", got, tc.want)
		}
	}
}

func TestSizeAndWhen(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		what string
		want string
	}{
		{0, "Deleted", ""},
		{0, "Uploaded", "0 B"},
		{999, "Downloaded", "999 B"},
		{48000, "Uploaded", "48.0 kB"},
		{3_500_000_000, "Uploaded", "3.5 GB"},
	} {
		if got := size(tc.n, tc.what); got != tc.want {
			t.Errorf("size(%d, %q) = %q, want %q", tc.n, tc.what, got, tc.want)
		}
	}
	now := time.Date(2026, 11, 19, 18, 0, 0, 0, time.Local)
	if got := when(now.Add(-time.Hour), now); got != "17:00:00" {
		t.Errorf("today: %q", got)
	}
	if got := when(now.Add(-48*time.Hour), now); got != "17 Nov 18:00" {
		t.Errorf("before: %q", got)
	}
}

// A long text does not push the file out of sight, and has all the room
// that the others leave, whatever the fonts.
func TestActivityColumns(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(w.poll.Stop)
	const what, file = 2, 5
	renamed := "Uploaded under another name: /report.pdf existed"
	long := strings.Repeat("Refused to upload: they can add to the end of their own unfinished uploads only. ", 2)
	for _, tc := range []struct {
		window int // its width; it opens with 720
		e      app.Entry
		cut    bool // not all of What is in sight
	}{
		{1200, app.Entry{User: "partner", Folder: "Inbox", What: renamed, File: "/2026/report.pdf"}, false},
		{720, app.Entry{User: "partner", Folder: "Inbox", What: long, File: "/a"}, true},
		{720, app.Entry{User: "anna.smith", Folder: "From clients", What: long, File: "/2026/report.pdf"}, true},
		{720, app.Entry{User: strings.Repeat("m", 32), Folder: strings.Repeat("M", 40), What: long, File: "/" + long}, true},
		{1200, app.Entry{}, true}, // the same entry: only the window changes
		{720, app.Entry{}, true},
	} {
		mainthread.Wait(func() {
			w.win.Resize(tc.window, 760)
			if tc.e.What == "" {
				tc.e = w.snap.Entries[0]
				return
			}
			tc.e.Time = time.Now()
			w.snap = app.Snapshot{Entries: []app.Entry{tc.e}}
			w.showActivity(true)
		})
		width := 0
		waitFor(t, "the table", func() bool {
			width = w.actTable.Viewport().Width()
			return w.actTable.IsVisible() && width < tc.window && width > tc.window-200
		})
		mainthread.Wait(func() {
			got, needs := w.actTable.ColumnWidth(what), w.actWidths[what]
			if (got < needs) != tc.cut || got < 100 {
				t.Errorf("%+v: What is %d wide and needs %d", tc.e, got, needs)
			}
			x := w.actTable.ColumnViewportPosition(file)
			switch room := width - x; {
			case room < min(w.actWidths[file], 100):
				t.Errorf("%+v: the file begins at %d of %d", tc.e, x, width)
			case tc.cut && got > 100 && room > min(w.actWidths[file], 140):
				t.Errorf("%+v: What is cut, and the file has %d and needs %d", tc.e, room, w.actWidths[file])
			}
			if tip := w.actTable.Item(0, what).ToolTip(); tip != plainToolTip(tc.e.What) {
				t.Errorf("the tooltip of what happened: %q", tip)
			}
		})
	}
}

// Uploads appear in the activity, the filter narrows them, and Clear
// activity hides them.
func TestActivityView(t *testing.T) {
	w, a, share := newWindow(t, Options{})
	key, pub := gosftpdtest.KeyPair(t)
	port := gosftpdtest.FreePort(t)
	add(t, w, share)
	mainthread.Wait(func() {
		a.PrefsPath = filepath.Join(t.TempDir(), "gosftpd-gui.conf")
		if w.actFilter.AccessibleName() == "" || w.actTable.AccessibleName() == "" || w.actTable.TabKeyNavigation() {
			t.Error("the activity's controls: no accessible name, or Tab moves inside the table")
		}
		if !w.actNote.IsVisible() || w.actTable.IsVisible() || w.actState.Text() != "Not sharing." {
			t.Errorf("before the first share: state %q", w.actState.Text())
		}
		w.name.SetText("partner")
		w.useKey.SetChecked(true)
		w.key.SetText(pub)
		w.port.SetValue(port)
		w.start.Click()
	})
	waitFor(t, "sharing", func() bool { return w.state == sharing && strings.HasPrefix(w.actState.Text(), "Sharing") })
	host := on(func() string { return w.fields["host"].Text() })
	if _, err := net.DefaultResolver.LookupHost(t.Context(), host); err != nil {
		t.Skipf("the host name %q does not resolve: %v", host, err)
	}
	known := on(func() string { return w.fields["known_hosts"].Text() })
	file := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(file, make([]byte, 48000), 0o600); err != nil {
		t.Fatal(err)
	}
	gosftpdtest.SFTP(t, host, port, known, "partner", key, "put "+file+" /one.pdf\nput "+file+" /two.pdf\n")
	waitFor(t, "two uploads in the table", func() bool { return w.actTable.IsVisible() && w.actTable.RowCount() == 2 })
	mainthread.Wait(func() {
		row := []string{}
		for c := range activityColumns {
			row = append(row, w.actTable.Item(0, c).Text())
		}
		if row[1] != "partner" || row[2] != "Uploaded" || row[3] != "48.0 kB" || row[4] != "Inbox" || row[5] != "/two.pdf" {
			t.Errorf("newest row: %q", row)
		}
		if w.actNote.IsVisible() {
			t.Errorf("a note below a list of everything: %q", w.actNote.Text())
		}
		w.actFilter.SetText("one")
		if w.actTable.RowCount() != 1 || w.actTable.Item(0, 5).Text() != "/one.pdf" {
			t.Errorf("filter one: %d rows", w.actTable.RowCount())
		}
		w.actFilter.SetText("nothing like it")
		if w.actTable.IsVisible() || !w.actNote.IsVisible() || w.actNote.Text() != "Nothing matches the filter." {
			t.Errorf("filter nothing: table visible %v, %q", w.actTable.IsVisible(), w.actNote.Text())
		}
		w.actFilter.SetText("")
		w.actClear.Click()
		if w.actTable.IsVisible() || !strings.HasPrefix(w.status.Text(), "Cleared the activity view") {
			t.Errorf("after Clear activity: table visible %v, status %q", w.actTable.IsVisible(), w.status.Text())
		}
	})
	if p, err := app.LoadPrefs(on(func() string { return a.PrefsPath })); err != nil || p.ActivityFrom == 0 {
		t.Errorf("preferences after Clear activity: %+v, %v", p, err)
	}
	gosftpdtest.SFTP(t, host, port, known, "partner", key, "put "+file+" /three.pdf\n")
	waitFor(t, "the third upload alone", func() bool {
		return w.actTable.IsVisible() && w.actTable.RowCount() == 1 && w.actTable.Item(0, 5).Text() == "/three.pdf"
	})
	stop(t, w)
	waitFor(t, "the stop", func() bool { return w.actState.Text() == "Not sharing." })
	if n := on(func() int { return w.actTable.RowCount() }); n != 1 {
		t.Errorf("after the stop the table lists %d entries, want the upload still", n)
	}
}

func TestActivityNote(t *testing.T) {
	one := []app.Entry{{User: "alice"}}
	for _, tc := range []struct {
		shown int
		s     app.Snapshot
		want  string
	}{
		{0, app.Snapshot{}, "Nothing yet: uploads, downloads and changes appear here once they finish."},
		{1, app.Snapshot{Entries: one}, ""},
		{0, app.Snapshot{Entries: one}, "Nothing matches the filter."},
		{1, app.Snapshot{Entries: one, Older: true}, "Only the latest entries are here. The activity log has all of them: /st/audit.jsonl."},
		{0, app.Snapshot{Entries: one, Older: true}, "Nothing matches the filter. Only the latest entries are here. The activity log has all of them: /st/audit.jsonl."},
	} {
		if got := activityNote(tc.shown, tc.s, "/st/audit.jsonl"); got != tc.want {
			t.Errorf("%d of %d entries, older ones %v: %q, want %q", tc.shown, len(tc.s.Entries), tc.s.Older, got, tc.want)
		}
	}
}

// A full table is filtered at once: Qt measures the columns after every
// cell set in one that is shown, which took seconds.
func TestActivityFilterFast(t *testing.T) {
	w, _, _ := newWindow(t, Options{})
	mainthread.Wait(func() {
		w.poll.Stop()
		for i := range supervisor.MaxTransfers {
			w.snap.Entries = append(w.snap.Entries, app.Entry{Time: time.Now(), User: "anna", What: "Uploaded", Bytes: 1, Folder: "Photos", File: fmt.Sprintf("/2026/IMG_%04d.jpg", i)})
		}
		w.showActivity(true)
	})
	mainthread.Wait(func() {
		if !w.actTable.IsVisible() || w.actTable.RowCount() != supervisor.MaxTransfers {
			t.Errorf("%d rows, visible %v", w.actTable.RowCount(), w.actTable.IsVisible())
		}
		began := time.Now()
		for _, text := range []string{"a", "an", "ann", "anna"} {
			w.actFilter.SetText(text)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("typing four letters into the filter took %v", took)
		}
		if n := w.actTable.HorizontalHeader().SectionSize(5); n < w.actTable.FontMetrics().HorizontalAdvance("/2026/IMG_0000.jpg") {
			t.Errorf("the column of the files is %d wide, narrower than one", n)
		}
	})
}
