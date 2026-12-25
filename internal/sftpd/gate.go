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
	typeHandle        = 102
	typeExtended      = 200
	typeExtendedReply = 201
)

// writeFlags are the flags of an OPEN that begin an upload in pkg/sftp: WRITE,
// APPEND, CREAT and TRUNC.
const writeFlags = 0x02 | 0x04 | 0x08 | 0x10

// attrSize is the flag of attributes that have a size.
const attrSize = 0x01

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
	respHandle         // notes the handle of an upload
)

var errGateClosed = errors.New("sftp connection closed")

// Gate wraps the connection of a pkg/sftp request server. pkg/sftp v1.13
// carries out READs and WRITEs in parallel with each other and with all that
// comes after them, except that a CLOSE waits for what came before it. That is
// too much in five cases:
//
//   - A READ or WRITE sent after the CLOSE of its handle uses the upload or
//     directory while it is closed, and an atomic upload is published then.
//   - The first WRITE to a handle can decide which file the upload goes to, by
//     its offset (vfs.WriteHandle), and which file FSTAT and FSETSTAT are about.
//   - An FSETSTAT that sets the size of an upload would cut off what a WRITE
//     sent after it has written already.
//   - A READ from an upload's handle is carried out as a WRITE of zeros, also
//     when the client opened the file for reading and writing.
//   - A WRITE to an upload that overtakes an earlier one leaves a gap in the
//     file when gosftpd is killed between the two.
//
// The gate keeps OPEN, OPENDIR, CLOSE, the first WRITE and that FSETSTAT apart
// from every request that uses a handle: any but the CLOSE passes once every
// earlier request is answered, and a request with a handle once the latest of
// those five is answered. A READ from an upload fails, as one from a file that
// is only open for writing. The answer to its OPEN has the handle of an upload,
// and with one OPEN at a time the gate knows which answer that is. The WRITEs
// after the first do not wait here for each other: the gate gives each a turn,
// and the upload carries them out in that order (see turns).
// pkg/sftp answers in request order, so the gate counts requests and
// answers instead of trusting the ids clients choose. It waits only for
// requests already passed on, which pkg/sftp answers without reading more.
// pkg/sftp forgets a handle before it answers its CLOSE, so a request sent
// after the CLOSE fails. Clients learn handles from the answer to their
// OPEN and do not use them after their CLOSE, so apart from the first WRITE
// and a change of the size they wait only when they use another handle right
// after an OPEN or CLOSE.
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
	sent     uint64             // requests passed to the server
	answered uint64             // answers that the server began to write; one with a handle to note counts once that is noted
	written  uint64             // answers written
	barrier  uint64             // number of the latest request that others wait for, see admit (1-based)
	opening  uint64             // number of the latest OPEN of an upload
	uploads  map[string]*upload // the handles of the open uploads
	begins   *upload            // what the latest OPEN of an upload begins
	limits   []uint64           // numbers of the limits@openssh.com requests not yet answered
	ending   bool               // no more requests are passed on
	closed   bool               // nor are any answered

	handles uint64 // the open handles a session may have, for limits@openssh.com

	buf []byte // the packet being passed to the server
	in  []byte // its unread part

	hdr    [9]byte // length, type and id of the response being written
	nhdr   int
	skip   int    // bytes of that response after hdr
	mode   int    // what is done with that response
	handle []byte // its bytes after hdr, for respHandle

	broken   bool        // a write failed: what comes next would be no response to the client
	panicked func(v any) // told what Write recovered from
}

// upload is what the gate knows of an open upload.
type upload struct {
	begun bool // a WRITE has come
	turns turns
}

func newUpload() *upload { return &upload{turns: turns{free: make(chan struct{})}} }

// writes returns the turns of the writes to the upload whose OPEN is being
// carried out; there are none without a gate.
func (g *Gate) writes() *turns {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return &g.begins.turns
}

// NewGate wraps rwc, for a session that may have DefaultMaxHandles open
// handles.
func NewGate(rwc io.ReadWriteCloser) *Gate {
	g := &Gate{r: rwc, w: rwc, c: rwc, handles: DefaultMaxHandles, uploads: map[string]*upload{}, begins: newUpload(), panicked: func(v any) { panic(v) }}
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
	if err := g.admit(g.buf); err != nil {
		return err
	}
	g.in = g.buf
	return nil
}

// text returns the string that the request p begins with after its id, and
// what follows it: the path of an OPEN, the name of an extended request, or
// the handle of those that have one. It is nil when p ends too early.
func text(p []byte) (s, rest []byte) {
	const at = 4 + 1 + 4 // after length, type and id
	if len(p) < at+4 {
		return nil, nil
	}
	n := binary.BigEndian.Uint32(p[at:])
	if p = p[at+4:]; uint64(n) > uint64(len(p)) {
		return nil, nil
	}
	return p[:n], p[n:]
}

// admit holds an OPEN or OPENDIR, and the first WRITE to an upload and a change
// of its size, until every earlier request is answered, and another request
// with a handle until the latest of those, or CLOSE, is.
func (g *Gate) admit(p []byte) error {
	typ := p[4]
	name, rest := text(p)
	g.mu.Lock()
	defer g.mu.Unlock()
	alone := false // whether requests with a handle have to wait for its answer
	switch typ {
	case typeOpen, typeOpendir:
		g.wait(g.sent)
		alone = true
	case typeClose, typeRead, typeWrite, typeFstat, typeFsetstat, typeReaddir:
		g.wait(g.barrier)
		alone = g.uses(typ, name, rest)
	}
	if g.ending || g.closed {
		return errGateClosed
	}
	g.sent++
	if alone {
		g.barrier = g.sent
	}
	if typ == typeWrite && len(rest) >= 8+4 {
		if up := g.uploads[string(name)]; up != nil {
			up.turns.add(int64(binary.BigEndian.Uint64(rest))) //nolint:gosec // the offset, as pkg/sftp takes it
		}
	}
	if typ == typeOpen && len(rest) >= 4 && binary.BigEndian.Uint32(rest)&writeFlags != 0 {
		g.opening, g.begins = g.sent, newUpload()
	}
	if typ == typeExtended && string(name) == limitsName {
		g.limits = append(g.limits, g.sent)
	}
	return nil
}

// uses does what a request that uses handle needs, given that the latest
// OPEN is answered, and reports whether others have to wait for its answer.
// g.mu is held.
func (g *Gate) uses(typ byte, handle, rest []byte) (alone bool) {
	up := g.uploads[string(handle)]
	switch {
	case typ == typeClose:
		delete(g.uploads, string(handle))
		return true
	case up == nil:
	case typ == typeRead:
		for i := range handle {
			handle[i] = '-' // no handle of pkg/sftp, which are numbers
		}
	case typ == typeWrite && !up.begun && len(rest) >= 8+4 && binary.BigEndian.Uint32(rest[8:]) > 0: // offset and length
		up.begun = true
		g.wait(g.sent)
		return true
	case typ == typeFsetstat && len(rest) >= 4 && binary.BigEndian.Uint32(rest)&attrSize != 0:
		g.wait(g.sent)
		return true
	}
	return false
}

// wait waits until the first n requests are answered; g.mu is held.
func (g *Gate) wait(n uint64) {
	for g.answered < n && !g.ending && !g.closed {
		g.cond.Wait()
	}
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
	end := func(i int) { // p[:i] ends with the end of a response
		switch g.mode {
		case respVersion:
			replace(i, limitsExtension)
		case respHandle:
			g.opened()
		}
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
			if g.mode == respHandle {
				g.handle = append(g.handle, p[i:i+n]...)
			}
			if i += n; g.skip == 0 {
				end(i)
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
		case respPass, respHandle:
			if held > 0 { // the start of the header, held from the last write
				replace(i, g.hdr[:held])
			}
			keep(i, i+n)
		case respVersion:
			h := g.hdr
			binary.BigEndian.PutUint32(h[:4], uint32(size+len(limitsExtension))) //nolint:gosec // a packet length
			replace(i, h[:])
		case respLimits:
			replace(i, g.limitsReply(g.hdr[5:9]))
		}
		if i += n; g.skip == 0 {
			end(i)
		}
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
	if typ == typeHandle && g.answered+1 == g.opening {
		return respHandle
	}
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

// opened notes the handle in the answer to the OPEN of an upload, which
// requests with that handle wait for.
func (g *Gate) opened() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.handle) > 4 { // after its length
		g.uploads[string(g.handle[4:])] = g.begins
	}
	g.handle = g.handle[:0]
	g.answered++
	g.cond.Broadcast()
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
