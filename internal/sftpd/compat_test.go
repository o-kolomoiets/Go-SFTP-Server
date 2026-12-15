// SPDX-License-Identifier: Apache-2.0

package sftpd

import (
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/o-kolomoiets/go-sftp-server/internal/audit"
	"github.com/o-kolomoiets/go-sftp-server/internal/vfs"
)

// advertised returns the extension names of the VERSION packet a session
// sends in answer to INIT.
func advertised(t *testing.T) []string {
	t.Helper()
	tbl, err := vfs.Open([]vfs.MountSpec{{Name: "share", Path: t.TempDir(), Options: vfs.DefaultMountOptions()}}, vfs.Options{Flatten: true})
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
		_ = resp.Close()
	}()
	go func() { _, _ = client.Write(pkt(fxpInit, uint32(3))) }()
	got := make(chan []byte, 1)
	go func() {
		var n [4]byte
		if _, err := io.ReadFull(resp, n[:]); err != nil {
			got <- nil
			return
		}
		b := make([]byte, binary.BigEndian.Uint32(n[:]))
		if _, err := io.ReadFull(resp, b); err != nil {
			got <- nil
			return
		}
		got <- append(n[:], b...)
	}()
	var b []byte
	select {
	case b = <-got:
	case <-time.After(30 * time.Second):
		t.Fatal("no answer to INIT in 30s")
	}
	if len(b) < 9 || b[4] != fxpVersion {
		t.Fatalf("no VERSION packet: % x", b)
	}
	b = b[4 : 4+binary.BigEndian.Uint32(b)][5:] // after the type and the version
	var names []string
	str := func() string {
		if len(b) < 4 || len(b) < 4+int(binary.BigEndian.Uint32(b)) {
			t.Fatalf("a cut extension pair: % x", b)
		}
		n := binary.BigEndian.Uint32(b)
		v := string(b[4 : 4+n])
		b = b[4+n:]
		return v
	}
	for len(b) > 0 {
		names = append(names, str())
		str() // the extension's data
	}
	return names
}

// TestCompatibilityExtensions checks that the SFTP extensions gosftpd
// advertises are those docs/compatibility.md lists, statvfs only where the
// platform has it.
func TestCompatibilityExtensions(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	// The list after "It advertises these extensions:", up to the SSH item.
	_, list, ok := strings.Cut(string(b), "advertises these extensions:\n")
	list, _, _ = strings.Cut(list, "\n- **SSH:**")
	if !ok {
		t.Fatal("docs/compatibility.md lists no extensions")
	}
	var want []string
	for _, m := range regexp.MustCompile("(?m)^ +- `([^`]+)`").FindAllStringSubmatch(list, -1) {
		if m[1] == "statvfs@openssh.com" && !vfs.StatFSSupported {
			continue
		}
		want = append(want, m[1])
	}
	got := advertised(t)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("advertised extensions %v, docs/compatibility.md lists %v", got, want)
	}
}
