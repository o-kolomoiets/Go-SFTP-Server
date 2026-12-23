// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/obs"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// pkg/sftp calls the methods of a session in goroutines of its own, so each
// has to recover from a panic itself. In a session without a file system all
// of them panic.
func TestMethodsRecover(t *testing.T) {
	t.Parallel()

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

// After a panic, the requests that came before it are answered as ever, and
// what they wrote is in the files. The one that panicked, and those after it,
// fail; the session ends, although the client does nothing about it, and
// every event is there.
func TestPanicEndsSession(t *testing.T) {
	t.Parallel()

	share := shareWith(t, "old.txt", "old")
	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: share, Options: vfs.DefaultMountOptions()}}, vfs.Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	s, _ := tbl.Session("alice", tbl.FullAccess())
	defer s.Close()
	events := &panicWriter{on: `"fs.mkdir"`}
	m := obs.NewMetrics("test")
	h := New(s, audit.New(events, slog.New(slog.DiscardHandler)), slog.New(slog.DiscardHandler), m, 8)
	c := dial(h)
	var answers bytes.Buffer
	read := make(chan struct{})
	go func() { defer close(read); _, _ = io.Copy(&answers, c.answers) }()

	const write = 0x02 | 0x08 // WRITE|CREAT
	// The session may end before it has read all of them.
	_, _ = c.w.Write(seq(
		pkt(fxpInit, uint32(3)),
		pkt(fxpOpen, uint32(1), "new.txt", uint32(write), uint32(0)),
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
	if a := got[1]; a.typ != fxpHandle {
		t.Errorf("the OPEN before the panic: %+v, want a handle", a)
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
