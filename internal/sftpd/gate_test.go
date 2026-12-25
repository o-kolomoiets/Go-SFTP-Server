// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"encoding/binary"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

type rwc struct {
	io.Reader
	io.Writer
}

func (rwc) Close() error { return nil }

// readPackets reads the next n bytes from g in a goroutine.
func readPackets(g *Gate, n int) <-chan []byte {
	got := make(chan []byte, 1)
	go func() {
		b := make([]byte, n)
		if _, err := io.ReadFull(g, b); err != nil {
			b = nil
		}
		got <- b
	}()
	return got
}

func held(t *testing.T, got <-chan []byte, what string) {
	t.Helper()
	select {
	case <-got:
		t.Fatalf("%s passed the gate too early", what)
	case <-time.After(50 * time.Millisecond):
	}
}

func passed(t *testing.T, got <-chan []byte, want []byte, what string) {
	t.Helper()
	select {
	case b := <-got:
		if !bytes.Equal(b, want) {
			t.Fatalf("%s = %x, want %x", what, b, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s is still held", what)
	}
}

// A request with a handle waits for the answer to the latest OPEN, and an
// OPEN for the answers to every earlier request (see Gate); other requests
// pass at once. Answers are counted, so request ids do not matter.
func TestGateOrdersOpens(t *testing.T) {
	t.Parallel()

	read := pkt(fxpRead, uint32(7), "1", uint64(0), uint32(10))
	open := pkt(fxpOpen, uint32(7), "a", uint32(1), uint32(0)) // the same id
	stat := pkt(fxpStat, uint32(8), "a")
	write := pkt(fxpWrite, uint32(9), "2", uint64(0), "x")
	short := []byte{0, 0, 0, 2, 99, 1} // a short packet passes whole
	var out bytes.Buffer
	g := NewGate(rwc{bytes.NewReader(seq(read, open, stat, write, short)), &out})
	answer := func(id uint32) {
		t.Helper()
		a := pkt(fxpStatus, id, uint32(0), "", "")
		// Answers may be written in parts.
		for _, part := range [][]byte{a[:3], a[3:7], a[7:]} {
			if _, err := g.Write(part); err != nil {
				t.Fatal(err)
			}
		}
	}

	passed(t, readPackets(g, len(read)), read, "READ")
	got := readPackets(g, len(open))
	held(t, got, "OPEN before the earlier READ is answered")
	answer(7)
	passed(t, got, open, "OPEN")

	passed(t, readPackets(g, len(stat)), stat, "STAT")
	got = readPackets(g, len(write))
	held(t, got, "WRITE before the OPEN is answered")
	answer(7)
	passed(t, got, write, "WRITE")
	passed(t, readPackets(g, len(short)), short, "short packet")
	if out.Len() != 2*len(pkt(fxpStatus, uint32(7), uint32(0), "", "")) {
		t.Fatalf("answers were not passed on: %x", out.Bytes())
	}
}

// The first WRITE with data to an upload passes alone, as an OPEN does: it can
// decide which file the upload goes to. Those after it do not wait for each
// other.
func TestGateOrdersFirstWrites(t *testing.T) {
	t.Parallel()
	status, handle := pkt(fxpStatus, uint32(0), uint32(0), "", ""), pkt(fxpHandle, uint32(0), "1")
	stat := pkt(fxpStat, uint32(7), "a")
	open := pkt(fxpOpen, uint32(1), "a", uint32(2|8), uint32(0))
	first := pkt(fxpWrite, uint32(1), "1", uint64(0), "a")
	second := pkt(fxpWrite, uint32(2), "1", uint64(1), "b")
	third := pkt(fxpWrite, uint32(3), "1", uint64(2), "c")
	fstat := pkt(fxpFstat, uint32(4), "1")
	empty := append(pkt(fxpWrite, uint32(5), "2", uint64(0), ""), "x"...) // pkg/sftp goes by the length
	binary.BigEndian.PutUint32(empty, uint32(len(empty)-4))
	other := pkt(fxpWrite, uint32(6), "2", uint64(9), "x")
	closed := pkt(fxpClose, uint32(8), "1")
	reused := pkt(fxpWrite, uint32(9), "1", uint64(0), "a")
	g := NewGate(rwc{bytes.NewReader(seq(open, open, stat, first, second, third, fstat, empty, other, closed, reused)), io.Discard})
	answer := func(ps ...[]byte) {
		t.Helper()
		for _, p := range ps {
			if _, err := g.Write(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	next := func(p []byte) <-chan []byte { return readPackets(g, len(p)) }

	passed(t, next(open), open, "OPEN")
	answer(handle)
	passed(t, next(open), open, "another OPEN")
	answer(pkt(fxpHandle, uint32(0), "2"))
	passed(t, next(stat), stat, "STAT")
	got := next(first)
	held(t, got, "the first WRITE before the STAT is answered")
	answer(status)
	passed(t, got, first, "the first WRITE")
	got = next(second)
	held(t, got, "the second WRITE before the first is answered")
	answer(status)
	passed(t, got, second, "the second WRITE")
	passed(t, next(third), third, "the third WRITE, with the second not answered")
	passed(t, next(fstat), fstat, "FSTAT")
	passed(t, next(empty), empty, "a WRITE without data")
	got = next(other)
	held(t, got, "the first WRITE to another upload")
	answer(status, status, status, status)
	passed(t, got, other, "the first WRITE to another upload")
	got = next(closed)
	held(t, got, "CLOSE before that WRITE is answered")
	answer(status)
	passed(t, got, closed, "CLOSE")
	got = next(reused)
	held(t, got, "a WRITE after the CLOSE")
	answer(status)
	passed(t, got, reused, "a WRITE after the CLOSE")
	if len(g.uploads) != 1 {
		t.Errorf("uploads %v after one of two was closed", g.uploads)
	}
}

// An FSETSTAT that sets the size of an upload passes alone, too: carried out
// next to the WRITEs that a client sends after it, it would cut off what they
// wrote. One that sets only times waits for nobody, and so does one for a file
// that is no upload.
func TestGateOrdersSizes(t *testing.T) {
	t.Parallel()
	status, handle := pkt(fxpStatus, uint32(0), uint32(0), "", ""), pkt(fxpHandle, uint32(0), "1")
	open := pkt(fxpOpen, uint32(1), "a", uint32(2|8|16), uint32(0))
	first := pkt(fxpWrite, uint32(2), "1", uint64(0), "a")
	second := pkt(fxpWrite, uint32(3), "1", uint64(1), "b")
	size := pkt(fxpFsetstat, uint32(4), "1", uint32(attrSize), uint64(2))
	third := pkt(fxpWrite, uint32(5), "1", uint64(2), "c")
	times := pkt(fxpFsetstat, uint32(6), "1", uint32(attrAcmodtime), uint32(1), uint32(1))
	fourth := pkt(fxpWrite, uint32(7), "1", uint64(3), "d")
	unknown := pkt(fxpFsetstat, uint32(8), "2", uint32(attrSize), uint64(2))
	short := pkt(fxpFsetstat, uint32(9), "1", uint16(0))
	g := NewGate(rwc{bytes.NewReader(seq(open, first, second, size, third, times, fourth, unknown, short)), io.Discard})
	answer := func(ps ...[]byte) {
		t.Helper()
		for _, p := range ps {
			if _, err := g.Write(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	next := func(p []byte) <-chan []byte { return readPackets(g, len(p)) }

	passed(t, next(open), open, "OPEN")
	answer(handle)
	passed(t, next(first), first, "the first WRITE")
	answer(status)
	passed(t, next(second), second, "the second WRITE")
	got := next(size)
	held(t, got, "FSETSTAT of a size before the WRITE is answered")
	answer(status)
	passed(t, got, size, "FSETSTAT of a size")
	got = next(third)
	held(t, got, "a WRITE before that FSETSTAT is answered")
	answer(status)
	passed(t, got, third, "a WRITE")
	passed(t, next(times), times, "FSETSTAT of times")
	passed(t, next(fourth), fourth, "a WRITE after that")
	passed(t, next(unknown), unknown, "FSETSTAT of what is no upload")
	passed(t, next(short), short, "a short FSETSTAT")
}

// pkg/sftp carries out a READ from the handle of an upload as a WRITE of
// zeros. The gate has it refused, also when the client could only guess the
// handle, and whichever parts the answers are written in; other READs pass.
func TestGateRefusesReadsFromUploads(t *testing.T) {
	t.Parallel()
	const guess, upload, download, dir = "1", "2", "3", "4"
	read := func(handle string) []byte { return pkt(fxpRead, uint32(1), handle, uint64(0), uint32(10)) }
	g := NewGate(rwc{bytes.NewReader(seq(
		pkt(fxpOpen, uint32(1), "a", uint32(1|2), uint32(0)), read(guess),
		pkt(fxpOpen, uint32(1), "b", uint32(16), uint32(0)),
		pkt(fxpOpen, uint32(1), "c", uint32(1|32), uint32(0)),
		pkt(fxpOpendir, uint32(1), "d"),
		read(upload), read(download), read(dir), read("5"), read(""),
		pkt(fxpClose, uint32(1), upload), read(upload),
	)), io.Discard})
	next := func(want []byte, what string) {
		t.Helper()
		passed(t, readPackets(g, len(want)), want, what)
	}
	next(pkt(fxpOpen, uint32(1), "a", uint32(1|2), uint32(0)), "OPEN")
	got := readPackets(g, len(read(guess)))
	answer := pkt(fxpHandle, uint32(1), guess)
	for i := range answer { // byte by byte
		held(t, got, "a READ before the handle of the OPEN is known")
		if _, err := g.Write(answer[i : i+1]); err != nil {
			t.Fatal(err)
		}
	}
	passed(t, got, read("-"), "a READ from an upload")
	for i, p := range [][]byte{pkt(fxpOpen, uint32(1), "b", uint32(16), uint32(0)), pkt(fxpOpen, uint32(1), "c", uint32(1|32), uint32(0)), pkt(fxpOpendir, uint32(1), "d")} {
		got := readPackets(g, len(p))
		if i == 0 { // the refusal; with nothing to wait for, the next answers are in one piece
			if _, err := g.Write(pkt(fxpStatus, uint32(1), uint32(4), "bad file descriptor", "")); err != nil {
				t.Fatal(err)
			}
		}
		passed(t, got, p, "an OPEN")
		if _, err := g.Write(pkt(fxpHandle, uint32(1), strconv.Itoa(2+i))); err != nil {
			t.Fatal(err)
		}
	}
	next(read("-"), "a READ from an upload")
	for _, handle := range []string{download, dir, "5", ""} {
		next(read(handle), "a READ")
	}
	next(pkt(fxpClose, uint32(1), upload), "CLOSE")
	answers := bytes.Repeat(pkt(fxpStatus, uint32(1), uint32(4), "", ""), 6)
	if _, err := g.Write(answers); err != nil {
		t.Fatal(err)
	}
	next(read(upload), "a READ after the CLOSE") // which pkg/sftp refuses
}

// A client can write to as many handles as it can think of: the gate
// remembers those that the server gave out, and until they are closed.
func TestGateRemembersUploads(t *testing.T) {
	t.Parallel()
	g := NewGate(rwc{bytes.NewReader(nil), io.Discard})
	admit := func(p []byte) {
		t.Helper()
		if err := g.admit(p); err != nil {
			t.Fatal(err)
		}
	}
	open := pkt(fxpOpen, uint32(1), "a", uint32(2), uint32(0))
	for i := range 100 {
		handle := strconv.Itoa(i)
		admit(open)
		if _, err := g.Write(pkt(fxpHandle, uint32(1), handle)); err != nil {
			t.Fatal(err)
		}
		for _, p := range [][]byte{
			pkt(fxpWrite, uint32(1), "9"+handle, uint64(0), "a"),
			pkt(fxpWrite, uint32(1), strings.Repeat("1", 1000), uint64(0), "a"),
			pkt(fxpWrite, uint32(1), handle, uint64(0))[:20], // cut off
			pkt(fxpWrite, uint32(1), handle, uint64(0)),
			pkt(fxpWrite, uint32(1))[:9],
			pkt(fxpRead, uint32(1)),
			pkt(fxpWrite, uint32(1), uint32(1<<31), "a"),
			pkt(fxpOpen, uint32(1), "a")[:12],
		} {
			barrier := g.barrier
			admit(p)
			if g.barrier != barrier && p[4] != fxpOpen {
				t.Errorf("%x taken for a first write", p)
			}
			if _, err := g.Write(pkt(fxpStatus, uint32(1), uint32(4), "", "")); err != nil {
				t.Fatal(err)
			}
		}
		if up := g.uploads[handle]; up == nil || up.begun || len(g.uploads) != i/2+1 {
			t.Fatalf("handle %s: uploads %v", handle, g.uploads)
		}
		if i%2 == 0 {
			admit(pkt(fxpClose, uint32(1), handle))
			if _, err := g.Write(pkt(fxpStatus, uint32(1), uint32(0), "", "")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestGateCloseReleases(t *testing.T) {
	t.Parallel()

	opendir := pkt(fxpOpendir, uint32(1), "/")
	g := NewGate(rwc{bytes.NewReader(seq(opendir, pkt(fxpReaddir, uint32(2), "1"))), io.Discard})
	passed(t, readPackets(g, len(opendir)), opendir, "OPENDIR")
	done := make(chan error)
	go func() {
		_, err := g.Read(make([]byte, 64))
		done <- err
	}()
	_ = g.Close()
	if err := <-done; err == nil {
		t.Fatal("a held READDIR passed after Close")
	}
}

// A request with a handle also waits for the answer to the latest CLOSE:
// pkg/sftp would serve a READ or WRITE in parallel with the CLOSE of its
// handle. CLOSEs sent in a row pass one at a time.
func TestGateOrdersCloses(t *testing.T) {
	t.Parallel()

	close1 := pkt(fxpClose, uint32(1), "1")
	stat := pkt(fxpStat, uint32(2), "a")
	close2 := pkt(fxpClose, uint32(3), "2")
	write := pkt(fxpWrite, uint32(4), "1", uint64(0), "x")
	g := NewGate(rwc{bytes.NewReader(seq(close1, stat, close2, write)), io.Discard})
	answer := func(id uint32) {
		t.Helper()
		if _, err := g.Write(pkt(fxpStatus, id, uint32(0), "", "")); err != nil {
			t.Fatal(err)
		}
	}

	passed(t, readPackets(g, len(close1)), close1, "CLOSE")
	passed(t, readPackets(g, len(stat)), stat, "STAT")
	got := readPackets(g, len(close2))
	held(t, got, "CLOSE before the earlier CLOSE is answered")
	answer(1)
	passed(t, got, close2, "second CLOSE")

	got = readPackets(g, len(write))
	held(t, got, "WRITE before the CLOSE is answered")
	answer(2)
	held(t, got, "WRITE before the second CLOSE is answered")
	answer(3)
	passed(t, got, write, "WRITE")
}

// Once there are no more requests, Read returns only when all of them are
// answered: pkg/sftp drops the answers it has not written by then.
func TestGateEndsAfterTheAnswers(t *testing.T) {
	t.Parallel()

	stat := pkt(fxpStat, uint32(1), "a")
	a := pkt(fxpStatus, uint32(1), uint32(0), "", "")
	for name, end := range map[string][]byte{
		"the end":        nil,
		"a cut packet":   stat[:len(stat)-1],
		"a refused size": {0xff, 0, 0, 0},
		"no size":        {0, 0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewGate(rwc{bytes.NewReader(seq(stat, stat, end)), io.Discard})
			passed(t, readPackets(g, 2*len(stat)), seq(stat, stat), "both requests")
			got := readPackets(g, 4)
			held(t, got, name+" before any answer")
			for _, part := range [][]byte{a, a[:12]} {
				if _, err := g.Write(part); err != nil {
					t.Fatal(err)
				}
				held(t, got, name+" before the last answer is written")
			}
			if _, err := g.Write(a[12:]); err != nil {
				t.Fatal(err)
			}
			var want []byte // Read fails
			if len(end) == 4 {
				want = end // which pkg/sftp refuses
			}
			passed(t, got, want, name)
		})
	}
}

// A session that a panic ends takes no more requests. It ends once those
// before are answered, and without that when the client does not read the
// answers.
func TestGateSettles(t *testing.T) {
	t.Parallel()

	stat := pkt(fxpStat, uint32(1), "a")
	g := NewGate(rwc{bytes.NewReader(seq(stat, stat)), io.Discard})
	passed(t, readPackets(g, len(stat)), stat, "the request before the panic")
	settled := make(chan []byte)
	go func() { g.settle(time.Hour); close(settled) }()
	held(t, settled, "the end before the answer")
	late := readPackets(g, len(stat))
	if _, err := g.Write(pkt(fxpStatus, uint32(1), uint32(0), "", "")); err != nil {
		t.Fatal(err)
	}
	passed(t, settled, nil, "the end")
	passed(t, late, nil, "the request after the panic")

	g = NewGate(rwc{bytes.NewReader(stat), io.Discard})
	passed(t, readPackets(g, len(stat)), stat, "a request that is not answered")
	g.settle(time.Millisecond)
	passed(t, readPackets(g, 1), nil, "what follows")
}
