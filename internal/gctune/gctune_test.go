// SPDX-License-Identifier: Apache-2.0

package gctune

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
)

// childEnv makes the test binary run child instead of the tests: Start's
// effects are the process's, so each test looks at a new process.
const childEnv = "GCTUNE_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		child()
		return
	}
	os.Exit(m.Run())
}

// child prints whether Start allocated the ballast and whether a second
// call did, how much of the ballast is resident (-1 where that is not
// measured), and the heap goal after a collection.
func child() {
	started := Start()
	again := Start()
	resident, _, err := Resident()
	if errors.Is(err, errors.ErrUnsupported) {
		resident = -1
	} else if err != nil {
		panic(err)
	}
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/heap/goal:bytes"}}
	metrics.Read(s)
	fmt.Println(started, again, resident, s[0].Value.Uint64())
}

// runChild runs child with GOGC set to gogc, or unset if gogc is "-".
func runChild(t *testing.T, gogc string) (started, again bool, resident int, goal uint64) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GOGC=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, childEnv+"=1")
	if gogc != "-" {
		cmd.Env = append(cmd.Env, "GOGC="+gogc)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := fmt.Sscan(string(out), &started, &again, &resident, &goal); err != nil {
		t.Fatalf("child printed %q: %v", out, err)
	}
	return started, again, resident, goal
}

func TestStart(t *testing.T) {
	t.Parallel()

	for _, gogc := range []string{"-", ""} {
		started, again, resident, goal := runChild(t, gogc)
		if !started || again {
			t.Fatalf("GOGC %q: Start, Start = %t, %t; want the ballast once", gogc, started, again)
		}
		if goal < 2*BallastSize {
			t.Errorf("GOGC %q: heap goal %d, want at least %d", gogc, goal, 2*BallastSize)
		}
		// With transparent huge pages always on, a huge page at either
		// end may also hold touched memory.
		if resident > BallastSize/2 {
			t.Errorf("GOGC %q: %d bytes of the ballast are resident", gogc, resident)
		}
	}
}

func TestStartLeavesGOGC(t *testing.T) {
	t.Parallel()

	started, _, _, goal := runChild(t, "100")
	if started {
		t.Fatal("Start allocated the ballast with GOGC set")
	}
	if goal >= 2*BallastSize {
		t.Errorf("heap goal %d with GOGC set", goal)
	}
}
