// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// The attribute flags of SFTP v3.
const (
	attrSize        = 0x1
	attrPermissions = 0x4
	attrAcmodtime   = 0x8

	fxpHandle = 102
)

// roundTrips serves a session on a flattened mount of share, as session
// does, but sends each packet only once the one before is answered: every
// answer is there, in order.
func roundTrips(t *testing.T, share string, o vfs.MountOptions, al *audit.Logger, ps ...[]byte) []answer {
	t.Helper()
	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: share, Options: o}}, vfs.Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	s, errs := tbl.Session("alice", tbl.FullAccess())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	defer s.Close()
	h := New(s, al, slog.New(slog.DiscardHandler), nil, 8)
	in, client := io.Pipe()
	resp, out := io.Pipe()
	rs := sftp.NewRequestServer(NewGate(sftpPipe{in, out}), h.Handlers(), sftp.WithStartDirectory("/"))
	go func() {
		_ = rs.Serve()
		_ = out.Close()
	}()
	defer func() {
		_ = client.Close()
		_ = rs.Close()
		_ = in.CloseWithError(io.EOF)
		_ = resp.Close()
	}()

	var got []answer
	done := make(chan error, 1)
	go func() {
		next := func() (answer, error) {
			var n [4]byte
			if _, err := io.ReadFull(resp, n[:]); err != nil {
				return answer{}, err
			}
			b := make([]byte, binary.BigEndian.Uint32(n[:]))
			if _, err := io.ReadFull(resp, b); err != nil {
				return answer{}, err
			}
			a := answer{typ: b[0]}
			if a.typ == fxpStatus && len(b) >= 9 {
				a.code = binary.BigEndian.Uint32(b[5:])
			}
			return a, nil
		}
		for _, p := range append([][]byte{pkt(fxpInit, uint32(3))}, ps...) {
			if _, err := client.Write(p); err != nil {
				done <- err
				return
			}
			a, err := next()
			if err != nil {
				done <- err
				return
			}
			got = append(got, a)
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no answer in 30s")
	}
	if got[0].typ != fxpVersion {
		t.Fatalf("the answer to INIT: %+v", got[0])
	}
	return got[1:]
}

func wantStatus(t *testing.T, a answer, want uint32, what string) {
	t.Helper()
	if a.typ != fxpStatus || a.code != want {
		t.Fatalf("%s: answer %+v, want STATUS %d", what, a, want)
	}
}

func shareWith(t *testing.T, name, content string) string {
	t.Helper()
	share := t.TempDir()
	if err := os.WriteFile(filepath.Join(share, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return share
}

// SETSTAT sets only a file's size and times. Permissions and ownership are
// ignored without an error, as clients send them with "put -p"; a size
// beyond 2^62 and attributes cut short are malformed.
func TestSetstat(t *testing.T) {
	t.Parallel()

	share := shareWith(t, "f.txt", "hello")
	before, err := os.Stat(filepath.Join(share, "f.txt"))
	if err != nil {
		t.Fatal(err)
	}
	o := vfs.DefaultMountOptions()
	o.MinFreeSpace = 0
	got := roundTrips(t, share, o, audit.Discard(),
		pkt(fxpSetstat, uint32(1), "f.txt", uint32(attrPermissions), uint32(0o600)),
		pkt(fxpSetstat, uint32(2), "f.txt", uint32(attrSize), uint64(1<<62+1)),
		pkt(fxpSetstat, uint32(3), "f.txt", uint32(attrSize|attrAcmodtime), uint64(2)), // no times
	)
	wantStatus(t, got[0], uint32(sftp.ErrSSHFxOk), "permissions only")
	wantStatus(t, got[1], uint32(sftp.ErrSSHFxBadMessage), "a size beyond 2^62")
	wantStatus(t, got[2], uint32(sftp.ErrSSHFxBadMessage), "attributes cut short")
	fi, err := os.Stat(filepath.Join(share, "f.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 5 || fi.Mode() != before.Mode() {
		t.Fatalf("f.txt: size %d, mode %v; want 5 and %v, as before", fi.Size(), fi.Mode(), before.Mode())
	}
}

// failingWriter is an audit log whose disk is gone.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk gone") }

// Once a write to the audit log fails, gosftpd refuses the changes it could
// not record: by a request, by the posix-rename extension and an upload.
func TestAuditUnavailable(t *testing.T) {
	t.Parallel()

	share := shareWith(t, "f.txt", "hello")
	o := vfs.DefaultMountOptions()
	o.MinFreeSpace = 0
	got := roundTrips(t, share, o, audit.New(failingWriter{}, slog.New(slog.DiscardHandler)),
		pkt(fxpMkdir, uint32(1), "a", uint32(0)), // done, but its audit line fails
		pkt(fxpMkdir, uint32(2), "d", uint32(0)),
		pkt(fxpExtended, uint32(3), "posix-rename@openssh.com", "f.txt", "g.txt"),
		pkt(fxpOpen, uint32(4), "n.txt", uint32(0x02|0x08), uint32(0)), // WRITE|CREAT
	)
	wantStatus(t, got[0], uint32(sftp.ErrSSHFxOk), "the first MKDIR")
	wantStatus(t, got[1], uint32(sftp.ErrSSHFxFailure), "MKDIR")
	wantStatus(t, got[2], uint32(sftp.ErrSSHFxFailure), "posix-rename")
	wantStatus(t, got[3], uint32(sftp.ErrSSHFxFailure), "an upload")
	for _, name := range []string{"d", "g.txt", "n.txt"} {
		if _, err := os.Lstat(filepath.Join(share, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after the audit log failed: %v", name, err)
		}
	}
}

// A session holds at most the handles New was given (8 here): one more
// upload or directory fails until a handle is closed.
func TestTooManyHandles(t *testing.T) {
	t.Parallel()

	o := vfs.DefaultMountOptions()
	o.MinFreeSpace = 0
	var ps [][]byte
	for i := range 8 {
		ps = append(ps, pkt(fxpOpen, uint32(1+i), "f"+string(rune('a'+i)), uint32(0x02|0x08), uint32(0)))
	}
	ps = append(ps,
		pkt(fxpOpen, uint32(20), "z", uint32(0x02|0x08), uint32(0)),
		pkt(fxpOpendir, uint32(21), "/"),
		pkt(fxpClose, uint32(22), "1"), // pkg/sftp numbers handles from 1
		pkt(fxpOpendir, uint32(23), "/"),
	)
	for i := range 8 {
		ps = append(ps, pkt(fxpClose, uint32(30+i), string(rune('2'+i))))
	}
	got := roundTrips(t, t.TempDir(), o, audit.Discard(), ps...)
	for i := range 8 {
		if got[i].typ != fxpHandle {
			t.Fatalf("upload %d: %+v, want a handle", i+1, got[i])
		}
	}
	wantStatus(t, got[8], uint32(sftp.ErrSSHFxFailure), "a ninth upload")
	wantStatus(t, got[9], uint32(sftp.ErrSSHFxFailure), "a ninth handle for a directory")
	wantStatus(t, got[10], uint32(sftp.ErrSSHFxOk), "CLOSE")
	if got[11].typ != fxpHandle {
		t.Fatalf("OPENDIR after a CLOSE: %+v, want a handle", got[11])
	}
	for i, a := range got[12:] {
		wantStatus(t, a, uint32(sftp.ErrSSHFxOk), "CLOSE "+string(rune('2'+i)))
	}
}

// A STAT's listing has one entry: pkg/sftp asks for it at offset 0, and any
// later offset is the end.
func TestStatListerEnd(t *testing.T) {
	t.Parallel()

	l := statLister{nil}
	if n, err := l.ListAt(make([]os.FileInfo, 1), 1); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("ListAt(1) = %d, %v; want 0, EOF", n, err)
	}
}

// A long listing shows the virtual owner by the user's name; any other
// owner or group keeps its number.
func TestLookupName(t *testing.T) {
	t.Parallel()

	h := &Handler{}
	if got := h.LookupUserName("4242"); got != "4242" {
		t.Fatalf("LookupUserName(4242) = %q", got)
	}
	if got := h.LookupGroupName("4243"); got != "4243" {
		t.Fatalf("LookupGroupName(4243) = %q", got)
	}
}

// A packet longer than the gate's first buffer passes whole; one cut short
// by the end of the connection is an unexpected EOF, not a clean end.
func TestGateLongAndCutPackets(t *testing.T) {
	t.Parallel()

	long := pkt(fxpWrite, uint32(1), "1", uint64(0), strings.Repeat("x", 100*1024))
	g := NewGate(rwc{Reader: bytes.NewReader(long), Writer: io.Discard})
	b, err := io.ReadAll(g)
	if err != nil || !bytes.Equal(b, long) {
		t.Fatalf("a %d-byte packet: read %d bytes, %v", len(long), len(b), err)
	}

	cut := pkt(fxpStat, uint32(1), "some/file")
	g = NewGate(rwc{Reader: bytes.NewReader(cut[:len(cut)-3]), Writer: io.Discard})
	if _, err := io.ReadAll(g); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a packet cut short: %v, want an unexpected EOF", err)
	}
}

// failingLister fails to close with the error of an os.Root file, which
// names the host path.
type failingLister struct{ vfs.Lister }

func (failingLister) Close() error {
	return &fs.PathError{Op: "close", Path: "/srv/secret/dir", Err: syscall.EIO}
}

// Closing a download or a listing can fail (EIO on a network filesystem);
// the client gets a status without the host path, not the error's text.
func TestCloseErrorsHideHostPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: dir, Options: vfs.DefaultMountOptions()}}, vfs.Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	s, errs := tbl.Session("alice", tbl.FullAccess())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	defer s.Close()
	h := New(s, audit.Discard(), slog.New(slog.DiscardHandler), nil, 8)

	f, err := os.Create(filepath.Join(dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close() // closing it again fails with "close <host path>: file already closed"
	h.open.Add(2)
	r := &reader{h: h, f: f, path: "/f", start: time.Now()}
	l := &lister{Lister: failingLister{}, h: h, path: "/d"}
	for name, err := range map[string]error{"download": r.Close(), "listing": l.Close()} {
		if err == nil {
			t.Errorf("%s: closing did not fail", name)
			continue
		}
		var st status
		if !errors.As(err, &st) || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "/srv/secret") {
			t.Errorf("%s: close error %q (%T), want a status without the host path", name, err, err)
		}
	}
}
