// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"time"
)

// SFTP v3 packet types the gate looks at.
const (
	typeVersion       = 2
	typeOpen          = 3
	typeClose         = 4
	typeRead          = 5
	typeWrite         = 6
	typeFstat         = 8
	typeFsetstat      = 10
	typeOpendir       = 11
	typeReaddir       = 12
	typeExtended      = 200
	typeExtendedReply = 201
)

// maxPacket is pkg/sftp's limit; longer packets are passed on unread for
// pkg/sftp to refuse.
const maxPacket = 256 * 1024

// What the gate answers to limits@openssh.com (ADR 0004). A WRITE may
// carry as much data as OpenSSH's own server takes, 1 KiB less than the
// longest packet, which leaves room for the rest of the request. A READ
// is answered with at most pkg/sftp's default, 32 KiB.
const (
	limitsName     = "limits@openssh.com"
	maxReadLength  = 32 * 1024
	maxWriteLength = maxPacket - 1024
)

// limitsExtension is the name and version the gate adds to the extensions
// of VERSION.
var limitsExtension = func() []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(limitsName)))
	b = append(b, limitsName...)
	b = binary.BigEndian.AppendUint32(b, 1)
	return append(b, '1')
}()

// What the gate does with a response.
const (
	respPass    = iota // passes it on
	respVersion        // adds limitsExtension to a VERSION
	respLimits         // answers limits@openssh.com in place of pkg/sftp's refusal
)

var errGateClosed = errors.New("sftp connection closed")

// Gate wraps the connection of a pkg/sftp request server. pkg/sftp v1.13
// registers the handle of an OPEN before it opens the file, in another
// goroutine than the one serving READ and WRITE. A client that sends a
// request with a guessed handle while an OPEN is in progress races with it
// (Request.Method is written and read unsynchronized), and a torn read can
// crash the process. Likewise, a READ or WRITE sent after the CLOSE of its
// handle runs in parallel with the CLOSE: it uses the upload or directory
// while it is closed, and an atomic upload is published then.
//
// The gate keeps OPEN, OPENDIR and CLOSE apart from every request that uses
// a handle: an OPEN passes once every earlier request is answered, and a
// request with a handle once the latest OPEN, OPENDIR or CLOSE is answered.
// pkg/sftp answers in request order, so the gate counts requests and
// answers instead of trusting the ids clients choose. It waits only for
// requests already passed on, which pkg/sftp answers without reading more.
// pkg/sftp forgets a handle before it answers its CLOSE, so a request sent
// after the CLOSE fails. Clients learn handles from the answer to their
// OPEN and do not use them after their CLOSE, so they wait only when they
// use another handle right after an OPEN or CLOSE.
//
// The gate also answers limits@openssh.com, which pkg/sftp does not know,
// so that OpenSSH's sftp writes in larger requests (ADR 0004): it adds the
// name to VERSION, passes the request on, and writes its answer in place of
// pkg/sftp's refusal, which comes in the request's turn.
type Gate struct {
	r io.Reader
	w io.Writer
	c io.Closer

	mu       sync.Mutex
	cond     sync.Cond
	sent     uint64   // requests passed to the server
	answered uint64   // answers that the server began to write
	written  uint64   // answers written
	barrier  uint64   // number of the latest OPEN, OPENDIR or CLOSE (1-based)
	limits   []uint64 // numbers of the limits@openssh.com requests not yet answered
	ending   bool     // no more requests are passed on
	closed   bool     // nor are any answered

	handles uint64 // the open handles a session may have, for limits@openssh.com

	buf []byte // the packet being passed to the server
	in  []byte // its unread part

	hdr  [9]byte // length, type and id of the response being written
	nhdr int
	skip int // bytes of that response after hdr
	mode int // what is done with that response

	broken   bool        // a write failed: what comes next would be no response to the client
	panicked func(v any) // told what Write recovered from
}

// NewGate wraps rwc, for a session that may have DefaultMaxHandles open
// handles.
func NewGate(rwc io.ReadWriteCloser) *Gate {
	g := &Gate{r: rwc, w: rwc, c: rwc, handles: DefaultMaxHandles, panicked: func(v any) { panic(v) }}
	g.cond.L = &g.mu
	return g
}

// Gate wraps the connection of h's request server.
func (h *Handler) Gate(rwc io.ReadWriteCloser) *Gate {
	g := NewGate(rwc)
	g.handles = uint64(h.maxHandles) //nolint:gosec // positive, see New
	g.panicked = func(v any) { h.panicked(v, "", "") }
	return g
}

// Read passes the client's packets on one at a time. After the last one it
// waits until all are answered, however long the client takes to read that:
// pkg/sftp ends once Read fails, and drops the answers that it has not
// written by then.
func (g *Gate) Read(p []byte) (int, error) {
	if len(g.in) == 0 {
		if err := g.next(); err != nil {
			g.drain()
			return 0, err
		}
	}
	n := copy(p, g.in)
	g.in = g.in[n:]
	return n, nil
}

func (g *Gate) next() error {
	if cap(g.buf) < 4 {
		g.buf = make([]byte, 4, 64*1024)
	}
	g.buf = g.buf[:4]
	if _, err := io.ReadFull(g.r, g.buf); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(g.buf)
	if n == 0 || n > maxPacket {
		g.drain()    // as at the end of the session, which this is:
		g.in = g.buf // pkg/sftp refuses the length and reads nothing more
		return nil
	}
	if size := 4 + int(n); cap(g.buf) < size {
		b := make([]byte, size)
		copy(b, g.buf)
		g.buf = b
	} else {
		g.buf = g.buf[:size]
	}
	if _, err := io.ReadFull(g.r, g.buf[4:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	if err := g.admit(g.buf[4], isLimits(g.buf)); err != nil {
		return err
	}
	g.in = g.buf
	return nil
}

// isLimits reports whether the request p is limits@openssh.com.
func isLimits(p []byte) bool {
	const at = 4 + 1 + 4 // the name, after length, type and id
	return len(p) >= at+4+len(limitsName) && p[4] == typeExtended &&
		binary.BigEndian.Uint32(p[at:]) == uint32(len(limitsName)) &&
		string(p[at+4:at+4+len(limitsName)]) == limitsName
}

// admit holds an OPEN or OPENDIR until every earlier request is answered,
// and a request with a handle until the latest OPEN, OPENDIR or CLOSE is.
func (g *Gate) admit(typ byte, limits bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var wait func() bool
	switch typ {
	case typeOpen, typeOpendir:
		wait = func() bool { return g.answered < g.sent }
	case typeClose, typeRead, typeWrite, typeFstat, typeFsetstat, typeReaddir:
		wait = func() bool { return g.answered < g.barrier }
	default:
		wait = func() bool { return false }
	}
	for wait() && !g.ending && !g.closed {
		g.cond.Wait()
	}
	if g.ending || g.closed {
		return errGateClosed
	}
	g.sent++
	switch typ {
	case typeOpen, typeOpendir, typeClose:
		g.barrier = g.sent
	}
	if limits {
		g.limits = append(g.limits, g.sent)
	}
	return nil
}

// Write passes the server's responses on, notes which requests they
// answer, and makes the changes for limits@openssh.com. pkg/sftp calls it in
// a goroutine of its own, so it recovers from a panic (see serve.go).
func (g *Gate) Write(p []byte) (n int, err error) {
	defer func() {
		if v := recover(); v != nil {
			n, err = 0, errInternal
			defer g.panicked(v)
		}
		if g.broken {
			g.shut()
		}
	}()
	if g.broken {
		return 0, errGateClosed
	}
	g.broken = true // unless all goes well
	if out := g.scan(p); len(out) > 0 {
		if _, err := g.w.Write(out); err != nil {
			return 0, err
		}
	}
	if g.nhdr == 0 && g.skip == 0 {
		g.wrote()
	}
	g.broken = false
	return len(p), nil
}

// wrote notes that the answers that the server began to write are written.
func (g *Gate) wrote() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.written = g.answered
	g.cond.Broadcast()
}

// drain waits until the answers to all requests passed on are written, or
// can be written no more.
func (g *Gate) drain() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.written < g.sent && !g.closed {
		g.cond.Wait()
	}
}

// settle passes no more requests on and drains, but not longer than d: after
// that, nothing waits any more.
func (g *Gate) settle(d time.Duration) {
	defer time.AfterFunc(d, g.shut).Stop()
	g.end()
	g.drain()
}

func (g *Gate) end() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ending = true
	g.cond.Broadcast()
}

// scan notes the responses in p and returns what to write in its place: p
// itself, unless a response is changed or a header is incomplete. The bytes
// of an incomplete header are written once it is complete and the gate
// knows what to do with the response.
func (g *Gate) scan(p []byte) []byte {
	var out []byte
	verbatim := g.nhdr == 0 // out is p[:i] so far, not yet copied
	keep := func(i, j int) {
		if !verbatim {
			out = append(out, p[i:j]...)
		}
	}
	replace := func(i int, b []byte) { // b follows p[:i]
		if verbatim {
			out = append(out, p[:i]...)
			verbatim = false
		}
		out = append(out, b...)
	}
	for i := 0; i < len(p); {
		if g.skip > 0 {
			n := min(g.skip, len(p)-i)
			g.skip -= n
			if g.mode == respLimits {
				replace(i, nil)
			} else {
				keep(i, i+n)
			}
			i += n
			if g.skip == 0 && g.mode == respVersion {
				replace(i, limitsExtension)
			}
			continue
		}
		held := g.nhdr
		n := copy(g.hdr[held:], p[i:])
		g.nhdr += n
		if g.nhdr < len(g.hdr) {
			replace(i, nil)
			break
		}
		g.nhdr = 0
		size := int(binary.BigEndian.Uint32(g.hdr[:4]))
		g.skip = max(size-5, 0)
		g.mode = g.answer(g.hdr[4])
		switch g.mode {
		case respPass:
			if held > 0 { // the start of the header, held from the last write
				replace(i, g.hdr[:held])
			}
			keep(i, i+n)
		case respVersion:
			h := g.hdr
			binary.BigEndian.PutUint32(h[:4], uint32(size+len(limitsExtension))) //nolint:gosec // a packet length
			replace(i, h[:])
			if g.skip == 0 {
				replace(i+n, limitsExtension)
			}
		case respLimits:
			replace(i, g.limitsReply(g.hdr[5:9]))
		}
		i += n
	}
	if verbatim {
		return p
	}
	return out
}

// answer notes a response of type typ and says what to do with it.
func (g *Gate) answer(typ byte) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answered++
	g.cond.Broadcast()
	switch {
	case len(g.limits) > 0 && g.limits[0] == g.answered:
		g.limits = g.limits[1:]
		return respLimits
	case typ == typeVersion:
		return respVersion
	}
	return respPass
}

// limitsReply is the answer to the limits@openssh.com request with the id
// id.
func (g *Gate) limitsReply(id []byte) []byte {
	b := binary.BigEndian.AppendUint32(make([]byte, 0, 41), 1+4+4*8)
	b = append(b, typeExtendedReply)
	b = append(b, id...)
	b = binary.BigEndian.AppendUint64(b, maxPacket)
	b = binary.BigEndian.AppendUint64(b, maxReadLength)
	b = binary.BigEndian.AppendUint64(b, maxWriteLength)
	return binary.BigEndian.AppendUint64(b, g.handles)
}

func (g *Gate) shut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	g.cond.Broadcast()
}

// Close closes the connection and releases a held packet.
func (g *Gate) Close() error {
	g.shut()
	return g.c.Close()
}
