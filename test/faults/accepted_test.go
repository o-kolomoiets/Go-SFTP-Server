// SPDX-License-Identifier: Apache-2.0

package faults

import (
	"testing"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"
)

// accepted are the functions in which a panic may do more harm than ADR 0016
// allows, and the number of their statements that may do this harm or less.
// Nothing there may be able to panic by itself.
var accepted = []struct {
	why        string
	harm       fault.Harm
	statements map[string]int
}{
	{"deals with the panics of others", fault.Crashes, map[string]int{
		"config.Disks.contain": 2,
		"obs.Metrics.Contain":  3,
		"sftpd.Gate.Write":     2,
		"sftpd.Handler.end":    3,
		"sftpd.Handler.guard":  1,
		"sftpd.reader.ReadAt":  2,
		"sftpd.writer.WriteAt": 2,
	}},
	{"comes before the defer that recovers", fault.Crashes, map[string]int{
		"server.Server.begin":         1,
		"server.Server.serveChannels": 1,
		"server.Server.serveSession":  2,
		"server.Server.watch":         1,
		"sftpd.Handler.Filecmd":       4,
		"sftpd.Handler.Filelist":      3,
		"sftpd.Handler.Fileread":      1,
		"sftpd.Handler.Filewrite":     3,
		"sftpd.Handler.Lstat":         1,
		"sftpd.Handler.PosixRename":   1,
		"sftpd.Handler.StatVFS":       1,
		"sftpd.Handler.begin":         4,
		"sftpd.Handler.list":          1,
		"sftpd.Handler.stat":          1,
		"sftpd.Handler.unsupported":   1,
		"sftpd.lister.ListAt":         1,
	}},
	{"only returns what it has, in a goroutine of pkg/sftp", fault.Crashes, map[string]int{
		"sftpd.Handler.LookupGroupName": 1, // of a function that recovers
		"sftpd.Handler.LookupUserName":  1,
		"sftpd.ownedInfo.Gid":           1,
		"sftpd.ownedInfo.Sys":           1,
		"sftpd.ownedInfo.Uid":           1,
		"sftpd.statLister.ListAt":       2,
		"sftpd.status.Error":            1,
		"sftpd.status.Unwrap":           1,
		"vfs.dirInfo.ModTime":           1,
		"vfs.dirInfo.Mode":              1,
		"vfs.dirInfo.Name":              1,
		"vfs.dirInfo.Size":              1,
	}},
	{"runs when a goroutine ends, after what recovers", fault.Crashes, map[string]int{
		"hooks.runner.run":         2, // done <-
		"obs.limitConn.Close":      3, // net/http calls it
		"obs.limitListener.Accept": 1, // <-l.sem, for limitConn.Close
	}},
	{"a loop that ends until a restart; Serve ends the server, in good order", fault.Breaks, map[string]int{
		"cli.running.reloadLoop":   3,
		"hooks.runner.delivered":   2,
		"hooks.runner.next":        11,
		"hooks.runner.work":        3,
		"obs.limitListener.Accept": 4,
		"server.Server.Serve":      4,
	}},
	{"counts what is limited: connections, password checks, uploads to one file", fault.Breaks, map[string]int{
		"auth.Authenticator.acquire":     1,
		"auth.Authenticator.release":     2,
		"server.Server.admit":            3,
		"server.Server.begin":            1,
		"server.admission.authenticated": 2,
		"server.admission.release":       6,
		"server.admission.takeSource":    3,
		"server.limiter.admit":           5,
		"vfs.Table.release":              3,
	}},
	{"writes the audit log: which event is missing depends on what comes first", fault.Unreported, map[string]int{
		"audit.CategoryOf":      all,
		"audit.Logger.Enabled":  all,
		"audit.Logger.Event":    all,
		"audit.sink.Write":      all,
		"cli.auditOutput.Write": all,
	}},
	{"writes the event that is missing", fault.Unreported, map[string]int{
		"server.Server.serveConn": 1,
		"server.Server.serveSFTP": 3,
		"server.connAuth.config":  3,
	}},
	{"comes between the signal and the event of the reload", fault.Unreported, map[string]int{
		"cli.running.apply":      1,
		"cli.running.reload":     13,
		"cli.running.reloadNow":  5,
		"cli.trustedProxiesAttr": 3,
		"sdnotify.Notify":        1,
		"sdnotify.Reloading":     4,
		"sdnotify.monotonicUsec": 3,
		"sdnotify.send":          2,
	}},
	{"opens the directories of a new mount, or closes those of an old one", fault.Leaves, map[string]int{
		"cli.running.apply":         2,
		"cli.running.closeReplaced": 1,
		"vfs.Table.Close":           5,
		"vfs.Table.openMount":       2,
		"vfs.Table.releaseDir":      4,
		"vfs.open":                  2,
	}},
	{"starts or stops a hook's program or its worker", fault.Leaves, map[string]int{
		"hooks.Dispatcher.Update": 1,
		"hooks.closeAll":          2,
		"hooks.newRunner":         1,
		"hooks.runner.run":        11,
	}},
	{"counts the open connections", fault.Leaves, map[string]int{
		"obs.Gauge.Add":               1,
		"obs.Metrics.ConnectionEnded": 2,
		"server.Server.serveConn":     2,
	}},
}

const all = 1000 // statements: more than any function has

func TestWithFaults(t *testing.T) {
	const src = `package p

import "sync"

type T[K any] struct{ mu sync.Mutex }

func (t *T[K]) M(x int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch x {
	case 1:
		go func() { f() }()
	default:
		if x > 2 {
			return
		}
	}
}

func f() {}
`
	const want = `package p; import "github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"

import "sync"

type T[K any] struct{ mu sync.Mutex }

func (t *T[K]) M(x int) {
	fault.P(11); t.mu.Lock()
	defer t.mu.Unlock()
	fault.P(12); switch x {
	case 1:
		fault.P(13); go func() { fault.P(14); f() }()
	default:
		fault.P(15); if x > 2 {
			fault.P(16); return
		}
	}
}

func f() {}
`
	out, places, err := withFaults("p/p.go", []byte(src), 10)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Errorf("got\n%s", out)
	}
	if len(places) != 6 || places[3] != (place{"internal/p/p.go:12", "p.T.M", "f()"}) {
		t.Errorf("places: %v", places)
	}
}

// TestAccepted checks that the functions in accepted exist.
func TestAccepted(t *testing.T) {
	places, _ := instrument(t, t.TempDir())
	fns := map[string]bool{}
	for _, p := range places {
		fns[p.fn] = true
	}
	for _, a := range accepted {
		for fn := range a.statements {
			if !fns[fn] {
				t.Errorf("accepted has %s, which is not a function of gosftpd", fn)
			}
		}
	}
}
