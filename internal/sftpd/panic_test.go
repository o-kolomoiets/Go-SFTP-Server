// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/hooks"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/testutil"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// pkg/sftp calls the methods of a session in goroutines of its own, so each
// has to recover from a panic itself. In a session without a file system all
// of them panic.
func TestMethodsRecover(t *testing.T) {
	t.Parallel()
	testutil.NeedMemoryFaults(t)

	// Those that the server calls, in goroutines that recover.
	own := []string{"Gate", "Handlers", "Serve", "SetHooks"}
	methods := []string{
		"Get", "Put", "Open", "Setstat", "Rename", "PosixRename", "Rmdir", "Remove", "Mkdir",
		"Link", "Symlink", "List", "Stat", "Lstat", "Readlink", "StatVFS",
	}
	h := reflect.TypeFor[*Handler]()
	panics := 0.0
	for m := range h.Methods() {
		if slices.Contains(own, m.Name) {
			continue
		}
		for _, method := range methods {
			broken, metrics := brokenSession()
			args := []reflect.Value{reflect.ValueOf(broken)}
			for j := 1; j < m.Type.NumIn(); j++ {
				switch in := m.Type.In(j); {
				case in == reflect.TypeFor[*sftp.Request]():
					args = append(args, reflect.ValueOf(&sftp.Request{Method: method, Filepath: "/a", Target: "/b"}))
				case strings.HasPrefix(m.Name, "Lookup"):
					args = append(args, reflect.ValueOf(strconv.Itoa(virtualID)))
				case in.Kind() == reflect.String:
					args = append(args, reflect.ValueOf("/a"))
				default:
					t.Fatalf("%s: what is a %s?", m.Name, in)
				}
			}
			out := m.Func.Call(args)
			n, _ := metrics.Value("gosftpd_panics_total")
			panics += n
			if last := out[len(out)-1]; last.Kind() == reflect.String {
				if n == 0 {
					t.Errorf("%s did not panic", m.Name)
				}
			} else if err, ok := reflect.TypeAssert[error](last); n > 0 && (!ok || !errors.Is(err, errInternal)) {
				t.Errorf("%s of a %s request panicked and returned %v, want %v", m.Name, method, out[len(out)-1], errInternal)
			}
			if n > 0 != broken.broken() {
				t.Errorf("%s of a %s request: %v panics, but the session's end is %v", m.Name, method, n, broken.broken())
			}
		}
	}
	if panics < 60 {
		t.Errorf("only %v calls panicked", panics)
	}

	for name, call := range map[string]func(h *Handler) error{
		"read": func(h *Handler) error {
			_, err := (&reader{h: h, f: new(os.File)}).ReadAt(make([]byte, 1), 0)
			return err
		},
		"close download": func(h *Handler) error { r := &reader{h: h}; r.TransferError(io.EOF); return r.Close() },
		"write":          func(h *Handler) error { _, err := (&writer{h: h}).WriteAt(make([]byte, 1), 0); return err },
		"close upload":   func(h *Handler) error { w := &writer{h: h}; w.TransferError(io.EOF); return w.Close() },
		"list":           func(h *Handler) error { _, err := (&lister{h: h}).ListAt(make([]os.FileInfo, 1), 0); return err },
		"close listing":  func(h *Handler) error { l := &lister{h: h}; l.TransferError(io.EOF); return l.Close() },
	} {
		broken, metrics := brokenSession()
		broken.handles = 1
		err := call(broken)
		if n, _ := metrics.Value("gosftpd_panics_total"); n == 0 || !errors.Is(err, errInternal) {
			t.Errorf("%s: %v panics and %v, want %v", name, n, err, errInternal)
		}
		if strings.HasPrefix(name, "close") && broken.handles != 0 {
			t.Errorf("%s: the handle is still taken", name)
		}
	}
}

func brokenSession() (*Handler, *obs.Metrics) {
	m := obs.NewMetrics("test")
	return New(nil, nil, slog.New(slog.DiscardHandler), m, 8), m
}

// panicWriter is an audit output that panics once, instead of writing an
// event with the text on in it.
type panicWriter struct {
	syncBuffer
	on   string
	done atomic.Bool
}

func (w *panicWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(w.on)) && w.done.CompareAndSwap(false, true) {
		panic("test")
	}
	return w.syncBuffer.Write(p)
}

// panicky returns a session of alice on a flattened mount of share that logs
// its panics nowhere, and its metrics.
func panicky(t *testing.T, share string, o vfs.MountOptions, events io.Writer) (*Handler, *obs.Metrics) {
	t.Helper()
	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: share, Options: o}}, vfs.Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tbl.Close() })
	s, errs := tbl.Session("alice", tbl.FullAccess())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	t.Cleanup(func() { s.Close() })
	m := obs.NewMetrics("test")
	return New(s, audit.New(events, slog.New(slog.DiscardHandler)), slog.New(slog.DiscardHandler), m, 8), m
}

const writeCreat = 0x02 | 0x08 // open flags

// After a panic, the requests that came before it are answered as ever, and
// what they wrote is in the files. The one that panicked, and those after it,
// fail; the session is hung up, and every event is there.
func TestPanicEndsSession(t *testing.T) {
	t.Parallel()

	share := shareWith(t, "old.txt", "old")
	events := &panicWriter{on: `"fs.mkdir"`}
	h, m := panicky(t, share, vfs.DefaultMountOptions(), events)
	c := dial(h)
	var answers bytes.Buffer
	read := make(chan struct{})
	go func() { defer close(read); _, _ = io.Copy(&answers, c.answers) }()

	// The session may end before it has read all of them.
	_, _ = c.w.Write(seq(
		pkt(fxpInit, uint32(3)),
		pkt(fxpOpen, uint32(1), "new.txt", uint32(writeCreat), uint32(0)),
		pkt(fxpWrite, uint32(2), "1", uint64(0), "hello"),
		pkt(fxpOpen, uint32(3), "old.txt", uint32(1), uint32(0)),
		pkt(fxpMkdir, uint32(4), "dir", uint32(0)),
		pkt(fxpMkdir, uint32(5), "late", uint32(0)),
		pkt(fxpWrite, uint32(6), "1", uint64(5), " again"),
	))
	if err := c.end(t); !errors.Is(err, errInternal) {
		t.Errorf("Serve() = %v, want %v", err, errInternal)
	}
	<-read
	got := parse(answers.Bytes())
	for _, id := range []uint32{1, 3} {
		if a := got[id]; a.typ != fxpHandle {
			t.Errorf("OPEN %d before the panic: %+v, want a handle", id, a)
		}
	}
	if a := got[2]; !a.ok() {
		t.Errorf("the WRITE before the panic: %+v, want OK", a)
	}
	for _, id := range []uint32{4, 5, 6} {
		if a, ok := got[id]; ok && (a.typ != fxpStatus || a.code != uint32(sftp.ErrSSHFxFailure)) {
			t.Errorf("request %d: %+v, want FAILURE or no answer", id, a)
		}
	}
	if b, err := os.ReadFile(filepath.Join(share, "new.txt")); err != nil || !strings.HasPrefix(string(b), "hello") {
		t.Errorf("new.txt = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(share, "late")); err == nil {
		t.Error("a request after the panic made a directory")
	}
	if h.handles != 0 || len(h.open) != 0 {
		t.Errorf("%d handles and %d files still open", h.handles, len(h.open))
	}
	log := events.String()
	for _, want := range []string{
		`"event":"fs.mkdir","mount":"share","path":"/dir","result":"error"}`,
		// "error" when the last WRITE has come to be refused.
		`"event":"fs.upload","mount":"share","path":"/new.txt","final_path":"/new.txt",.*"result":"(aborted|error)"}`,
		`"event":"fs.download","mount":"share","path":"/old.txt",.*"result":"aborted"}`,
	} {
		if !regexp.MustCompile(want).MatchString(log) {
			t.Errorf("no %s in the audit log:\n%s", want, log)
		}
	}
	for series, want := range map[string]float64{
		"gosftpd_panics_total": 1,
		`gosftpd_sftp_operations_total{op="mkdir",result="error"}`: 1,
	} {
		if v, ok := m.Value(series); !ok || v != want {
			t.Errorf("%s = %v, want %v", series, v, want)
		}
	}
}

// Also when the client reads no more answers and does not react to the end of
// the session, it is hung up, and what it had open is closed.
func TestPanicWithoutTheClient(t *testing.T) {
	t.Parallel()

	events := &panicWriter{on: `"fs.mkdir"`}
	h, _ := panicky(t, t.TempDir(), vfs.DefaultMountOptions(), events)
	in, w := io.Pipe()
	answers, out := io.Pipe()
	hungUp, ended := make(chan struct{}), make(chan error, 1)
	go func() { ended <- h.Serve(sftpPipe{in, out}, func() { close(hungUp) }) }()
	for _, p := range [][]byte{
		pkt(fxpInit, uint32(3)),
		pkt(fxpOpen, uint32(1), "new.txt", uint32(writeCreat), uint32(0)),
	} {
		if _, err := w.Write(p); err != nil {
			t.Fatal(err)
		}
		if _, err := readAnswer(answers); err != nil {
			t.Fatal(err)
		}
	}

	go func() {
		_, _ = w.Write(seq(pkt(fxpWrite, uint32(2), "1", uint64(0), "hello"), pkt(fxpMkdir, uint32(3), "dir", uint32(0))))
	}()
	select {
	case <-hungUp:
	case err := <-ended:
		t.Fatalf("Serve() = %v while the client's side is open", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the session is not hung up")
	}
	for start := time.Now(); len(h.opened()) > 0; time.Sleep(time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("the upload is still open")
		}
	}
	if log := events.String(); !strings.Contains(log, `"event":"fs.upload"`) {
		t.Errorf("no event of the upload:\n%s", log)
	}
	// As when the connection ends.
	_, _ = w.Close(), answers.Close()
	if err := <-ended; !errors.Is(err, errInternal) {
		t.Errorf("Serve() = %v, want %v", err, errInternal)
	}
}

// trapPipe is what a session runs on. Once armed it panics, one time, in its
// method at.
type trapPipe struct {
	sftpPipe
	at    string
	armed atomic.Bool
}

func (p *trapPipe) spring(at string) {
	if at == p.at && p.armed.CompareAndSwap(true, false) {
		panic("test")
	}
}

func (p *trapPipe) Read(b []byte) (int, error)  { p.spring("read"); return p.sftpPipe.Read(b) }
func (p *trapPipe) Write(b []byte) (int, error) { p.spring("write"); return p.sftpPipe.Write(b) }

// pkg/sftp reads requests and writes answers in goroutines of its own too.
func TestPanicOnTheChannel(t *testing.T) {
	t.Parallel()

	for _, at := range []string{"read", "write"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			events := &syncBuffer{}
			h, m := panicky(t, t.TempDir(), vfs.DefaultMountOptions(), events)
			in, w := io.Pipe()
			answers, out := io.Pipe()
			pipe := &trapPipe{sftpPipe: sftpPipe{in, out}, at: at}
			ended := make(chan error, 1)
			go func() { ended <- h.Serve(pipe, func() { w.Close(); answers.Close() }) }()
			for i, p := range [][]byte{
				pkt(fxpInit, uint32(3)),
				pkt(fxpOpen, uint32(1), "new.txt", uint32(writeCreat), uint32(0)),
				pkt(fxpWrite, uint32(2), "1", uint64(0), "hello"),
				pkt(fxpMkdir, uint32(3), "dir", uint32(0)),
			} {
				last := i == 3
				if last {
					pipe.armed.Store(true)
				}
				if _, err := w.Write(p); err != nil && !last {
					t.Fatal(err)
				}
				if _, err := readAnswer(answers); err != nil != last {
					t.Fatalf("answer %d: %v", i, err)
				}
			}
			select {
			case err := <-ended:
				if !errors.Is(err, errInternal) {
					t.Errorf("Serve() = %v, want %v", err, errInternal)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the session does not end")
			}
			if n, _ := m.Value("gosftpd_panics_total"); n != 1 {
				t.Errorf("%v panics counted, want 1", n)
			}
			if h.handles != 0 || len(h.open) != 0 {
				t.Errorf("%d handles and %d files still open", h.handles, len(h.open))
			}
			if want := `"event":"fs.upload",.*"result":"aborted"}`; !regexp.MustCompile(want).MatchString(events.String()) {
				t.Errorf("no %s in the audit log:\n%s", want, events)
			}
		})
	}
}

// panicLog is a log that panics once, at its first record.
type panicLog struct {
	slog.Handler
	done atomic.Bool
}

func (*panicLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *panicLog) Handle(ctx context.Context, r slog.Record) error {
	if l.done.CompareAndSwap(false, true) {
		panic("test")
	}
	return l.Handler.Handle(ctx, r)
}

// A panic behind the event of a change ends the session, but the change was
// made: that stays its only event, and the client hears of it.
func TestPanicAfterTheEvent(t *testing.T) {
	t.Parallel()

	const id = 9
	for name, tc := range map[string]struct {
		op   string
		reqs []byte
	}{
		"mkdir":        {"mkdir", pkt(fxpMkdir, uint32(id), "dir", uint32(0))},
		"rmdir":        {"rmdir", pkt(fxpRmdir, uint32(id), "empty")},
		"remove":       {"remove", pkt(fxpRemove, uint32(id), "old.txt")},
		"rename":       {"rename", pkt(fxpRename, uint32(id), "old.txt", "new.txt")},
		"posix-rename": {"rename", pkt(fxpExtended, uint32(id), "posix-rename@openssh.com", "old.txt", "new.txt")},
		"upload": {"upload", seq(
			pkt(fxpOpen, uint32(1), "new.txt", uint32(writeCreat), uint32(0)),
			pkt(fxpWrite, uint32(2), "1", uint64(0), "hello"),
			pkt(fxpClose, uint32(id), "1"),
		)},
		"download": {"download", seq(
			pkt(fxpOpen, uint32(1), "old.txt", uint32(1), uint32(0)),
			pkt(fxpRead, uint32(2), "1", uint64(0), uint32(3)),
			pkt(fxpClose, uint32(id), "1"),
		)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			share := shareWith(t, "old.txt", "old")
			if err := os.Mkdir(filepath.Join(share, "empty"), 0o750); err != nil {
				t.Fatal(err)
			}
			events := &syncBuffer{}
			h, m := panicky(t, share, vfs.DefaultMountOptions(), events)
			// A hook without room for the event says so in the log, which
			// panics.
			full := hooks.New(hooks.Options{Log: slog.New(&panicLog{Handler: slog.DiscardHandler}), Transport: http.DefaultTransport})
			full.Update([]hooks.Spec{{Name: "full", On: []string{"fs." + tc.op}}})
			defer full.Close(time.Now())
			h.SetHooks(full, "conn")
			c := dial(h)
			answers := make(chan []byte, 1)
			go func() { b, _ := io.ReadAll(c.answers); answers <- b }()
			if _, err := c.w.Write(seq(pkt(fxpInit, uint32(3)), tc.reqs)); err != nil {
				t.Fatal(err)
			}
			if err := c.end(t); !errors.Is(err, errInternal) {
				t.Errorf("Serve() = %v, want %v", err, errInternal)
			}
			if a := parse(<-answers)[id]; !a.ok() {
				t.Errorf("answered with %+v, want OK", a)
			}
			log := events.String()
			if all, ok := strings.Count(log, "\n"), strings.Count(log, `"event":"fs.`+tc.op+`"`); all != 1 || ok != 1 || !strings.Contains(log, `"result":"ok"}`) {
				t.Errorf("want one event, with the result ok:\n%s", log)
			}
			for series, want := range map[string]float64{
				"gosftpd_panics_total": 1,
				`gosftpd_sftp_operations_total{op="` + tc.op + `",result="ok"}`:    1,
				`gosftpd_sftp_operations_total{op="` + tc.op + `",result="error"}`: 0,
			} {
				if v, _ := m.Value(series); v != want {
					t.Errorf("%s = %v, want %v", series, v, want)
				}
			}
		})
	}
}

// A transfer some of whose requests were lost to a panic has not gone well,
// even if the client still closes it. An upload ends in front of the first
// write that was not carried out, so that its user can resume it.
func TestTransfersAfterPanic(t *testing.T) {
	t.Parallel()

	const block = 1000
	data := bytes.Repeat([]byte("x"), 3*block)
	for _, late := range []bool{false, true} { // whether they came after the panic or panicked themselves
		t.Run(fmt.Sprintf("late=%v", late), func(t *testing.T) {
			t.Parallel()
			if !late {
				testutil.NeedMemoryFaults(t)
			}
			share := shareWith(t, "old.txt", string(data))
			events := &syncBuffer{}
			down, _ := panicky(t, share, vfs.DefaultMountOptions(), events)
			got, err := down.Fileread(&sftp.Request{Method: "Get", Filepath: "/old.txt", Flags: 1})
			if err != nil {
				t.Fatal(err)
			}
			up, _ := panicky(t, share, vfs.DefaultMountOptions(), events)
			put, err := up.Filewrite(&sftp.Request{Method: "Put", Filepath: "/new.txt", Flags: writeCreat})
			if err != nil {
				t.Fatal(err)
			}
			r, w := got.(*reader), put.(*writer)
			read := func(off int64) error { _, err := r.ReadAt(make([]byte, block), off); return err }
			write := func(off int64) error { _, err := w.WriteAt(data[:block], off); return err }
			// pkg/sftp carries requests out side by side: the last block
			// may get there before the one in the middle is lost.
			for _, off := range []int64{0, 2 * block} {
				if err := errors.Join(read(off), write(off)); err != nil {
					t.Fatal(err)
				}
			}
			f, wh := r.f, w.wh
			if late {
				down.panicked("test", "", "")
				up.panicked("test", "", "")
			} else {
				r.f, w.wh = new(os.File), nil
			}
			for what, do := range map[string]func(int64) error{"read": read, "write": write} {
				if err := do(block); !errors.Is(err, errInternal) {
					t.Errorf("the lost %s: %v, want %v", what, err, errInternal)
				}
			}
			r.f, w.wh = f, wh
			for what, c := range map[string]io.Closer{"download": r, "upload": w} {
				if err := c.Close(); !errors.Is(err, errInternal) {
					t.Errorf("closing the %s: %v, want %v", what, err, errInternal)
				}
				if want := `"event":"fs.` + what + `",.*"result":"error"}`; !regexp.MustCompile(want).MatchString(events.String()) {
					t.Errorf("no %s in the audit log:\n%s", want, events)
				}
			}
			if !late {
				return // vfs knows what became of the bytes, see its TestWritePanics
			}
			if fi, err := os.Stat(filepath.Join(share, "new.txt")); err != nil || fi.Size() != block {
				t.Errorf("the upload left %v, %v; want %d bytes", fi, err, block)
			}
		})
	}
}

// fakeFile is an open file that notes its end.
type fakeFile struct{ err error }

func (f *fakeFile) TransferError(err error) { f.err = err }
func (f *fakeFile) Close() error            { f.err = errors.Join(f.err, os.ErrClosed); return nil }

// What a session has open is closed once nothing uses it any more.
func TestCloseAllWaits(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, _ := brokenSession()
		f := &fakeFile{}
		h.keep(f)
		if !h.begin() {
			t.Fatal("a new session has ended")
		}
		h.finish()
		go h.closeAll()
		synctest.Wait()
		if f.err != nil {
			t.Errorf("the file is closed while an operation runs: %v", f.err)
		}
		h.running.Done()
		synctest.Wait()
		if !errors.Is(f.err, io.ErrUnexpectedEOF) || !errors.Is(f.err, os.ErrClosed) {
			t.Errorf("the file is not closed as one that was broken off: %v", f.err)
		}
	})
}
