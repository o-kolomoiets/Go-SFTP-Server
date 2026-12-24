// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"encoding/binary"
	"io"
	"testing"
	"time"
)

// client is the client's side of a session.
type client struct {
	h       *Handler
	w       *io.PipeWriter // its requests
	answers *io.PipeReader
	ended   chan error // gets what Serve returned
}

// sftpPipe is the server's side of the connection: it reads what the client
// wrote and writes the answers.
type sftpPipe struct {
	io.Reader
	io.WriteCloser
}

// dial serves h's session as the server does.
func dial(h *Handler) *client {
	in, w := io.Pipe()
	answers, out := io.Pipe()
	c := &client{h: h, w: w, answers: answers, ended: make(chan error, 1)}
	hangUp := func() {
		_ = out.Close()
		_ = in.CloseWithError(io.EOF)
	}
	go func() {
		err := h.Serve(sftpPipe{in, out}, hangUp)
		hangUp()
		c.ended <- err
	}()
	return c
}

// close ends the session, unless it has ended, and returns what Serve
// returned.
func (c *client) close(t *testing.T) error {
	t.Helper()
	_ = c.w.Close()
	_ = c.answers.Close()
	return c.wait(t)
}

// wait waits for the end of the session, in which nothing may panic.
func (c *client) wait(t *testing.T) error {
	t.Helper()
	err := c.end(t)
	if c.h.broken() {
		t.Fatal("something in the session panicked")
	}
	return err
}

// readAnswer reads the next answer, without its length.
func readAnswer(r io.Reader) ([]byte, error) {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint32(n[:]))
	_, err := io.ReadFull(r, b)
	return b, err
}

func (c *client) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-c.ended:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the session did not end within 30s")
		return nil
	}
}
