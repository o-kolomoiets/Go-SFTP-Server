// SPDX-License-Identifier: Apache-2.0

//go:build unix

package qtui

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/o-kolomoiets/go-sftp-server/gui/internal/app"
)

// docs is the folder Docs of TestFoldersAtRandom: one directory after
// another in one place, in a directory that may be closed too. Each holds a
// file with its number, or with own a folder of partner's that does.
type docs struct {
	t           *testing.T
	above, path string
	own         bool
	at          int // the number of the one that is there, -1 for none
	away        []int
	mode        []os.FileMode // of each
	shut        bool          // above is closed
}

// make makes another directory.
func (d *docs) make() {
	d.t.Helper()
	d.at = len(d.mode)
	d.mode = append(d.mode, 0o700)
	in := d.path
	if mkdirs(d.t, d.path); d.own {
		in = filepath.Join(d.path, "partner")
		mkdirs(d.t, in)
	}
	if err := os.WriteFile(filepath.Join(in, "number"), []byte(strconv.Itoa(d.at)), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

func (d *docs) chmod(m os.FileMode) bool {
	if d.at < 0 || d.mode[d.at] == m {
		return false
	}
	d.mode[d.at] = m
	chmod(d.t, d.path, m)
	return true
}

// name is where the directory n is once it is moved away.
func (d *docs) name(n int) string { return fmt.Sprintf("%s.%d", d.path, n) }

// open reports whether the one that is there is open.
func (d *docs) open() bool { return d.at >= 0 && d.mode[d.at] == 0o700 && !d.shut }

// closed reports whether there is one that is closed, or may be.
func (d *docs) closed() bool { return d.shut || d.at >= 0 && !d.open() }

// opened runs f while every directory is open.
func (d *docs) opened(f func()) {
	d.t.Helper()
	set := func(mode func(n int) os.FileMode) {
		d.t.Helper()
		for n := range d.mode {
			path := d.path
			if n != d.at {
				path = d.name(n)
			}
			if err := os.Chmod(path, mode(n)); err != nil {
				d.t.Fatal(err)
			}
		}
	}
	if d.shut {
		chmod(d.t, d.above, 0o700)
		defer chmod(d.t, d.above, 0)
	}
	set(func(int) os.FileMode { return 0o700 })
	defer set(func(n int) os.FileMode { return d.mode[n] })
	f()
}

// do does what to the directory, if it can be done.
func (d *docs) do(what string, random *rand.Rand) bool {
	d.t.Helper()
	if d.shut {
		if what == "shut" {
			return false
		}
		chmod(d.t, d.above, 0o700)
		if what == "unshut" {
			d.shut = false
			return true
		}
		defer chmod(d.t, d.above, 0)
	}
	switch what {
	case "shut":
		chmod(d.t, d.above, 0)
		d.shut = true
		return true
	case "away":
		if d.at >= 0 {
			rename(d.t, d.path, d.name(d.at))
			d.away, d.at = append(d.away, d.at), -1
			return true
		}
	case "back":
		if d.at < 0 && len(d.away) > 0 {
			i := random.IntN(len(d.away))
			d.at, d.away = d.away[i], slices.Delete(d.away, i, i+1)
			rename(d.t, d.name(d.at), d.path)
			return true
		}
	case "make":
		if d.at < 0 {
			d.make()
			return true
		}
	case "close":
		return d.chmod(0)
	case "close to lists":
		return d.chmod(0o311)
	case "open":
		return d.chmod(0o700)
	}
	return false
}

// Whatever happens to a folder, between looks or while gosftpd refuses its
// configuration: once gosftpd has read it, the window, whoever connects then
// and the one who is connected all the time agree on what is shared. What
// happens is the same each time. To try more, set GUI_RANDOM_LOOKS, and
// GUI_RANDOM_SEED to another number.
func TestFoldersAtRandom(t *testing.T) {
	looks, seed := 14, uint64(1)
	for name, set := range map[string]func(string) error{
		"GUI_RANDOM_LOOKS": func(s string) (err error) { looks, err = strconv.Atoi(s); return err },
		"GUI_RANDOM_SEED":  func(s string) (err error) { seed, err = strconv.ParseUint(s, 10, 64); return err },
	} {
		if s := os.Getenv(name); s != "" {
			if err := set(s); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	var other uint64
	for _, own := range []bool{false, true} {
		for _, landlock := range []bool{true, false} {
			t.Run(fmt.Sprintf("own=%v,landlock=%v", own, landlock), func(t *testing.T) {
				foldersAtRandom(t, own, landlock, looks, rand.New(rand.NewPCG(seed, other)))
			})
			other++
		}
	}
}

func foldersAtRandom(t *testing.T, own, landlock bool, looks int, random *rand.Rand) {
	t.Helper()
	dir := t.TempDir()
	inbox := filepath.Join(dir, "Inbox")
	d := &docs{t: t, above: filepath.Join(dir, "Team"), own: own}
	d.path = filepath.Join(d.above, "Docs")
	mkdirs(t, inbox, d.above)
	t.Cleanup(func() { // else what is in them could not be removed
		_ = os.Chmod(d.above, 0o700)
		paths, _ := filepath.Glob(d.path + "*")
		for _, p := range paths {
			_ = os.Chmod(p, 0o700)
		}
	})
	d.make()
	w, a, _ := newWindow(t, Options{})
	key := share(t, w, inbox, d.path)
	stop(t, w)
	var right string // config.toml
	byHand(t, a, func(s string) string {
		if own {
			s = strings.Replace(s, `"`+d.path+`"`, `"`+d.path+`/{user}"`, 1)
		}
		if !landlock {
			s = strings.Replace(s, "[server]\n", "[server]\nlandlock = 'off'\n", 1)
		}
		right = s + "\n"
		return right
	})
	w = open(t, a, Options{})
	mainthread.Wait(func() { w.start.Click() })
	started(t, w)

	refused, inboxNow, inboxGot := false, "", ""
	// What the status told of Docs last, and which directory it said is shared.
	last, shared := "open", 0
	stands := func(reached bool) string { // how it stands with Docs
		switch {
		case d.open() && d.at == shared:
			return "open"
		case d.open():
			return "another"
		case !d.closed():
			return "gone"
		case reached:
			return "closed, but used"
		}
		return "closed"
	}
	mayUse := func(inbox string) {
		t.Helper()
		inboxNow = inbox
		mainthread.Wait(func() { w.applyAccess(person(w, "partner").p, map[string]string{"Inbox": inbox, "Docs": "full"}) })
		settled(t, w, "partner's access", sharing)
	}
	mayUse("full")
	var do func(string) // runs a command as the one who is connected; nil for nobody
	var end func()
	number := filepath.Join(dir, "number")
	get := func(do func(string)) string { // the number that a download finds
		_ = os.Remove(number)
		do("get /Docs/number " + number)
		b, _ := os.ReadFile(number)
		return string(b)
	}
	tells := map[string]string{ // what the status says of how it stands with Docs
		"open": " again.", "another": anotherDocs + " shared instead.", "another, not shared yet": "Docs is another folder now",
		"gone": "The folder Docs was not found", "closed": "so it cannot be shared", "closed, but used": "but people can still reach files in it",
	}
	told := func() { // by gosftpd's restart, for a change or once nobody is connected
		said := status(w)
		if strings.Contains(said, tells["another"]) {
			last, shared = "open", d.at
			return
		}
		for _, how := range []string{"gone", "closed", "closed, but used"} { // it was not made, for that reason
			if strings.Contains(said, tells[how]) {
				last = how
			}
		}
	}
	check := func() {
		t.Helper()
		look(t, w)
		// A restart follows that waited only for what the look found.
		waitFor(t, "the look, and what it brings about", func() bool { return !w.busy && w.state == sharing && !w.restartDue() })
	}
	ops := []string{"away", "back", "make", "close", "close to lists", "open", "shut", "unshut", "refuse", "obey", "obey", "change", "connect", "disconnect", "look", "look", "look", "look"}
	trace := []string{""}
	for looks > 0 && !t.Failed() {
		op, done := ops[random.IntN(len(ops))], true
		if op == "look" && op == trace[len(trace)-1] {
			continue
		}
		mainthread.Wait(func() { w.checked = time.Now().Add(time.Hour) }) // no look but ours
		switch op {
		case "refuse", "obey":
			if done = refused != (op == "refuse"); done {
				refused = !refused
				byHand(t, a, func(string) string { return map[bool]string{true: right + "listne = 3\n", false: right}[refused] })
			}
		case "change":
			if done = !refused; done {
				mayUse(map[string]string{"full": "read", "read": "full"}[inboxNow])
				told()
				if stands(false) == "open" { // which the list shows
					last = "open"
				}
			}
		case "connect":
			if done = do == nil; done {
				do, end = commands(t, w, "partner", key)
				inboxGot = inboxNow
			}
		case "disconnect":
			if done = do != nil; done {
				mainthread.Wait(func() { w.setStatus("") })
				end()
				do = nil
				waitFor(t, "partner to be gone", func() bool { return len(w.who) == 0 && !w.busy && w.state == sharing })
				told()
			}
		case "look":
			looks--
		default:
			done = d.do(op, random)
		}
		if !done {
			continue
		}
		if trace = append(trace, op); op != "look" {
			continue
		}

		before := status(w)
		check()
		asked, said := reloads(t, a), status(w)
		anew := func(c string) { _, _ = sftp(t, w, "partner", key, "-"+c+"\n") }
		served := get(anew)
		check()
		wrong := func(format string, args ...any) {
			t.Helper()
			t.Errorf("%s\n after %s\n directory %d, modes %v, closed above %v; the status says %q", fmt.Sprintf(format, args...), strings.Join(trace[max(0, len(trace)-40):], ", "), d.at, d.mode, d.shut, said)
		}
		if n, s := reloads(t, a), status(w); n != asked || s != said {
			wrong("a second look had gosftpd read its configuration %d times, and says %q", n-asked, s)
		}
		var u app.Unshared
		var waits, keeps bool
		mainthread.Wait(func() {
			u, waits, keeps = w.cur.Unshared, slices.Contains(w.serves.pending, "mounts.Docs.path"), len(w.keepers()) > 0
		})
		if slices.Contains(u.Missing, "Docs") == d.open() || slices.Contains(u.Closed, "Docs") != d.closed() {
			wrong("missing %q, of these closed %q", u.Missing, u.Closed)
		}

		// The status tells what is new, and nothing that is not so any more.
		// While gosftpd refuses, it may share another directory than this one.
		reached := served != ""
		if refused {
			reached = slices.Contains(u.Reachable, "Docs")
		}
		now := stands(reached)
		if now == "another" && (waits || refused && !strings.Contains(said, tells["another"])) {
			now = "another, not shared yet"
		}
		isNew := now != last || now == "another"
		if isNew && !strings.Contains(said, tells[now]) {
			wrong("the status does not say %q", tells[now])
		}
		for text, may := range map[string]bool{
			"The folder Docs was not found":             now == "gone",
			"so it cannot be shared":                    now == "closed",
			"but people can still reach files in it":    now == "closed, but used",
			"The folder Docs is there again":            d.open(),
			"You may open the folder Docs again":        d.open(),
			"Docs is another folder now":                d.open(),
			anotherDocs + " shared instead":             served == strconv.Itoa(d.at),
			anotherDocs + " shared once the server":     waits && (!refused || said == before),
			"gosftpd refused to read its configuration": refused,
		} {
			if strings.Contains(said, text) && !may {
				wrong("that is not so: %q", text)
			}
		}
		if last = now; now == "another" {
			last, shared = "open", d.at
		}
		if refused {
			continue // gosftpd shares what it did
		}
		want := ""
		if (d.open() || slices.Contains(u.Reachable, "Docs")) && !waits {
			want = strconv.Itoa(d.at)
		}
		if served != want {
			wrong("whoever connects gets %q, want %q", served, want)
		}
		if do == nil {
			continue
		}
		// What either has of Docs, also while nobody can do anything there. A
		// folder of one's own is opened as one connects: so it stays as it is.
		has, gets := "", served
		if own {
			has = get(do)
		} else {
			d.opened(func() { has, gets = get(do), get(anew) })
		}
		if more := has != "" && has != gets || inboxGot == "full" && inboxNow == "read"; keeps != more {
			wrong("the one connected has %q of Docs and %s of Inbox, whoever connects %q and %s: the window says that they keep more: %v", has, inboxGot, gets, inboxNow, keeps)
		}
		if lacks := has == "" && gets != ""; isNew && d.open() && strings.Contains(said, "partner has Docs once they connect again.") != lacks {
			wrong("the one connected has %q of Docs, whoever connects %q", has, gets)
		}
	}
	t.Logf("%d steps, %d directories, gosftpd read its configuration %d times", len(trace), len(d.mode), reloads(t, a))
	if do != nil {
		end()
	}
}

// reloads is how often gosftpd was asked to read its configuration.
func reloads(t *testing.T, a *app.App) int {
	t.Helper()
	b, err := os.ReadFile(a.G.Layout.AuditLog())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), `"event":"server.reload"`)
}
