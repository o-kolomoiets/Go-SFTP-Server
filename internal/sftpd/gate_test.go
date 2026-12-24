// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"bytes"
	"io"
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
	open := pkt(fxpOpen, uint32(7), "a", uint32(2), uint32(0)) // the same id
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
