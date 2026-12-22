// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/o-kolomoiets/go-sftp-server/internal/gctune"
)

// childEnv makes the test binary run start, as gosftpd does, with every
// package's initialisation before it, and print the ballast's resident and
// whole size.
const childEnv = "GOSFTPD_MAIN_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		start()
		resident, size, err := gctune.Resident()
		if err != nil {
			panic(err)
		}
		fmt.Println(resident, size)
		return
	}
	os.Exit(m.Run())
}

// TestBallastNotResident checks that nothing before gctune.Start has used
// memory that the ballast would then be given and cleared.
func TestBallastNotResident(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("mincore(2) on Linux only")
	}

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
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var resident, size int
	if _, err := fmt.Sscan(string(out), &resident, &size); err != nil {
		t.Fatalf("child printed %q: %v", out, err)
	}
	if size != gctune.BallastSize {
		t.Fatalf("a ballast of %d bytes", size)
	}
	// With transparent huge pages always on, a huge page at either end
	// may also hold touched memory.
	if resident > size/2 {
		t.Errorf("%d bytes of the ballast are resident", resident)
	}
}
