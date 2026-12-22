// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

const (
	fxpAttrs         = 105
	fxpExtendedReply = 201

	opUnsupported = 8
)

// pipelined serves h's session as the server does, sends it an INIT and
// ps without waiting for answers, and returns the first n answers, each
// without its length.
func pipelined(t *testing.T, h *Handler, n int, ps ...[]byte) [][]byte {
	t.Helper()
	in, client := io.Pipe()
	resp, out := io.Pipe()
	rs := sftp.NewRequestServer(h.Gate(sftpPipe{in, out}), h.Handlers(), sftp.WithStartDirectory("/"))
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
	go func() { _, _ = client.Write(seq(append([][]byte{pkt(fxpInit, uint32(3))}, ps...)...)) }()
	got := make(chan [][]byte, 1)
	go func() {
		var answers [][]byte
		for range n {
			var l [4]byte
			if _, err := io.ReadFull(resp, l[:]); err != nil {
				break
			}
			b := make([]byte, binary.BigEndian.Uint32(l[:]))
			if _, err := io.ReadFull(resp, b); err != nil {
				break
			}
			answers = append(answers, b)
		}
		got <- answers
	}()
	select {
	case answers := <-got:
		return answers
	case <-time.After(30 * time.Second):
		t.Fatal("no answers in 30s")
		return nil
	}
}

// limitsAnswer is the gate's answer to limits@openssh.com, without its
// length: the longest packet, READ and WRITE, and the open handles.
func limitsAnswer(id uint32, handles uint64) []byte {
	return pkt(fxpExtendedReply, id, uint64(256*1024), uint64(32*1024), uint64(256*1024-1024), handles)[4:]
}

// versionExtensions returns the extensions of the VERSION packet p, which
// is without its length, as name and data.
func versionExtensions(t *testing.T, p []byte) [][2]string {
	t.Helper()
	if len(p) < 5 || p[0] != fxpVersion {
		t.Fatalf("not a VERSION: % x", p)
	}
	b := p[5:]
	str := func() string {
		if len(b) < 4 || len(b)-4 < int(binary.BigEndian.Uint32(b)) {
			t.Fatalf("a cut extension pair in % x", p)
		}
		n := 4 + binary.BigEndian.Uint32(b)
		s := string(b[4:n])
		b = b[n:]
		return s
	}
	var exts [][2]string
	for len(b) > 0 {
		exts = append(exts, [2]string{str(), str()})
	}
	return exts
}

// OpenSSH's sftp asks for limits@openssh.com when VERSION lists it, and
// sizes its requests by the answer (ADR 0004). The gate lists it once, as
// pkg/sftp does not, and answers in the request's turn, also among
// requests sent without waiting, with the session's limit of open handles.
// A request with another name stays pkg/sftp's.
func TestGateLimits(t *testing.T) {
	t.Parallel()

	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: shareWith(t, "a.txt", "data"), Options: vfs.DefaultMountOptions()}}, vfs.Options{Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	s, errs := tbl.Session("alice", tbl.FullAccess())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	defer s.Close()
	h := New(s, audit.Discard(), slog.New(slog.DiscardHandler), nil, 10)

	got := pipelined(t, h, 7,
		pkt(fxpExtended, uint32(1), "limits@openssh.com"),
		pkt(fxpStat, uint32(2), "a.txt"),
		pkt(fxpExtended, uint32(3), "limits@openssh.com"),
		pkt(fxpExtended, uint32(4), "limits@openssh.co"),
		pkt(fxpExtended, uint32(5), "limits@openssh.com", "more"),
		pkt(fxpInit, uint32(3)),
	)
	if len(got) != 7 {
		t.Fatalf("%d answers, want 7: % x", len(got), got)
	}
	for _, i := range []int{0, 6} {
		exts := versionExtensions(t, got[i])
		n := 0
		for _, e := range exts {
			if e[0] == "limits@openssh.com" {
				n++
				if e[1] != "1" {
					t.Errorf("limits@openssh.com version %q, want 1", e[1])
				}
			}
		}
		if n != 1 {
			t.Errorf("VERSION %d lists limits@openssh.com %d times, want once: %q", i, n, exts)
		}
	}
	for i, id := range map[int]uint32{1: 1, 3: 3, 5: 5} {
		if want := limitsAnswer(id, 10); !bytes.Equal(got[i], want) {
			t.Errorf("answer %d = % x, want % x", i, got[i], want)
		}
	}
	if got[2][0] != fxpAttrs || binary.BigEndian.Uint32(got[2][1:]) != 2 {
		t.Errorf("the STAT between the requests was answered with % x", got[2])
	}
	if got[4][0] != fxpStatus || binary.BigEndian.Uint32(got[4][1:]) != 4 || binary.BigEndian.Uint32(got[4][5:]) != opUnsupported {
		t.Errorf("another extension was answered with % x, want pkg/sftp's refusal", got[4])
	}
}

// pkg/sftp may write a response in parts, so the gate changes responses
// whatever the parts: a header cut between two writes is written once it is
// whole and the gate knows whether to change the response.
func TestGateLimitsInParts(t *testing.T) {
	t.Parallel()

	requests := seq(
		pkt(fxpInit, uint32(3)),
		pkt(fxpExtended, uint32(9), "limits@openssh.com"),
		pkt(fxpStat, uint32(10), "a"),
		pkt(fxpInit, uint32(3)),
	)
	posixRename := []byte("\x00\x00\x00\x18posix-rename@openssh.com\x00\x00\x00\x011")
	responses := seq(
		pkt(fxpVersion, uint32(3), posixRename),
		pkt(fxpStatus, uint32(9), uint32(opUnsupported), "", ""),
		pkt(fxpStatus, uint32(10), uint32(0), "", ""),
		pkt(fxpVersion, uint32(3)),
	)
	want := seq(
		pkt(fxpVersion, uint32(3), posixRename, limitsExtension),
		pkt(fxpExtendedReply, uint32(9), uint64(256*1024), uint64(32*1024), uint64(256*1024-1024), uint64(DefaultMaxHandles)),
		pkt(fxpStatus, uint32(10), uint32(0), "", ""),
		pkt(fxpVersion, uint32(3), limitsExtension),
	)
	try := func(cuts ...int) {
		t.Helper()
		var out bytes.Buffer
		g := NewGate(rwc{bytes.NewReader(requests), &out})
		if _, err := io.ReadFull(g, make([]byte, len(requests))); err != nil {
			t.Fatal(err)
		}
		prev := 0
		for _, c := range append(cuts, len(responses)) {
			part := responses[prev:c]
			if n, err := g.Write(part); n != len(part) || err != nil {
				t.Fatalf("cut at %v: Write = %d, %v", cuts, n, err)
			}
			prev = c
		}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("cut at %v: wrote\n% x\nwant\n% x", cuts, out.Bytes(), want)
		}
	}
	for i := range len(responses) + 1 {
		for j := i; j <= len(responses); j++ {
			try(i, j)
		}
	}
	// Each byte on its own.
	try(slices.Collect(func(yield func(int) bool) {
		for i := 1; i < len(responses); i++ {
			if !yield(i) {
				return
			}
		}
	})...)
}

// sameWriter records whether each write got the caller's own bytes.
type sameWriter struct {
	want   [][]byte
	copied bool
}

func (w *sameWriter) Write(p []byte) (int, error) {
	if len(w.want) == 0 || len(p) == 0 || &p[0] != &w.want[0][0] || len(p) != len(w.want[0]) {
		w.copied = true
	}
	if len(w.want) > 0 {
		w.want = w.want[1:]
	}
	return len(p), nil
}

// Responses the gate does not change pass in the writes pkg/sftp made,
// without a copy: a download writes a header and 32 KiB of data per READ.
func TestGatePassesWithoutCopying(t *testing.T) {
	t.Parallel()

	data := pkt(103, uint32(1), string(make([]byte, 32768)))
	status := pkt(fxpStatus, uint32(2), uint32(0), "", "")
	w := &sameWriter{}
	g := NewGate(rwc{bytes.NewReader(nil), w})
	for _, p := range [][]byte{data[:13], data[13:], status, data[:13], data[13:]} {
		w.want = [][]byte{p}
		if n, err := g.Write(p); n != len(p) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if w.copied || len(w.want) != 0 {
			t.Fatalf("the gate copied or held a response it does not change: % x", p[:min(len(p), 16)])
		}
	}
}
