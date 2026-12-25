// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cli

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A gosftpd that is killed leaves of every upload what the client had sent
// first, without a gap: its writes are carried out in the order in which they
// were sent. Clients go on at the size of the file, and not every file system
// could tell where a gap is (ADR 0015).
func TestKilledServerLeavesNoGap(t *testing.T) {
	stdinEOFChild()
	t.Parallel()
	const kills, uploads = 12, 4
	dir := t.TempDir()
	alice := newSigner(t)
	path := detailsConfig(t, dir, `listen = ["127.0.0.1:0"]`, "", alice)
	sent := make([]byte, 24<<20)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(sent)
	cut := 0
	for kill := range kills {
		g := supervise(t, "TestKilledServerLeavesNoGap", path)
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(g.details.Port))
		names := make([]string, uploads)
		var writing, over sync.WaitGroup
		for i := range names {
			names[i] = strconv.Itoa(kill) + "-" + strconv.Itoa(i)
			writing.Add(1)
			over.Go(func() { sendAhead(t, addr, alice, names[i], sent, sync.OnceFunc(writing.Done)) })
		}
		writing.Wait()
		time.Sleep(time.Duration(kill) * 3 * time.Millisecond)
		if err := g.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-g.exited
		over.Wait()
		for _, name := range names {
			got, err := os.ReadFile(filepath.Join(dir, "data", name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(sent, got) {
				at := 0
				for at < len(sent) && got[at] == sent[at] {
					at++
				}
				t.Errorf("%s: the %d bytes that a killed server left are not those that were sent from byte %d on", name, len(got), at)
			}
			if len(got) < len(sent) {
				cut++
			}
		}
	}
	if cut < kills*uploads/2 {
		t.Errorf("only %d of %d uploads were cut off", cut, kills*uploads)
	}
}

// sendAhead uploads data to the file name as OpenSSH's sftp does, without
// waiting for the answers, but in writes of different lengths: a short one
// would overtake a long one easily. It calls writing, once or more often, when
// the first of them is answered, and ends when the connection does.
func sendAhead(t *testing.T, addr string, key ssh.Signer, name string, data []byte, writing func()) {
	t.Helper()
	defer writing()
	err := func() error {
		c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: "alice", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 30 * time.Second})
		if err != nil {
			return err
		}
		defer c.Close()
		s, err := c.NewSession()
		if err != nil {
			return err
		}
		w, err := s.StdinPipe()
		if err != nil {
			return err
		}
		r, err := s.StdoutPipe()
		if err != nil {
			return err
		}
		if err := s.RequestSubsystem("sftp"); err != nil {
			return err
		}
		text := func(b []byte, s string) []byte { return append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...) }
		send := func(b []byte) error {
			_, err := w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...))
			return err
		}
		receive := func(typ byte) ([]byte, error) {
			var n [4]byte
			if _, err := io.ReadFull(r, n[:]); err != nil {
				return nil, err
			}
			b := make([]byte, binary.BigEndian.Uint32(n[:]))
			if _, err := io.ReadFull(r, b); err != nil {
				return nil, err
			}
			if b[0] != typ {
				return nil, errors.New("unexpected answer: " + strconv.Quote(string(b)))
			}
			return b, nil
		}
		if err := send([]byte{1, 0, 0, 0, 3}); err != nil { // INIT
			return err
		}
		if _, err := receive(2); err != nil { // VERSION
			return err
		}
		open := append(text([]byte{3, 0, 0, 0, 1}, "/"+name), 0, 0, 0, 0x02|0x08|0x10, 0, 0, 0, 0)
		if err := send(open); err != nil {
			return err
		}
		answer, err := receive(102) // HANDLE
		if err != nil {
			return err
		}
		for i, off := 0, 0; off < len(data); i++ {
			n := min([]int{200_000, 10, 30_000, 1, 1}[i%5], len(data)-off)
			b := append([]byte{6, 0, 0, 0, 2}, answer[5:]...) // WRITE with the handle
			b = text(binary.BigEndian.AppendUint64(b, uint64(off)), string(data[off:off+n]))
			if send(b) != nil {
				return nil // the server is killed
			}
			if i == 0 {
				if _, err := receive(101); err != nil { // STATUS
					return err
				}
				writing()
				go func() { _, _ = io.Copy(io.Discard, r) }()
			}
			off += n
		}
		return nil
	}()
	if err != nil {
		t.Errorf("upload of %s: %v", name, err)
	}
}
