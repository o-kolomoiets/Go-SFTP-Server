// SPDX-License-Identifier: Apache-2.0

package faults

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"
)

// TestFaults checks ADR 0016 for the whole server: it compiles gosftpd with a
// possible panic in front of every statement, lets one after another happen
// while the server gets requests or reloads (TestFaultWorker in internal/cli),
// and fails for the places where a panic ends or breaks more than it may,
// apart from those in accepted. The environment variable FAULTS is a regular
// expression for the functions to try.
func TestFaults(t *testing.T) {
	if os.Getenv("FAULTS") == "" {
		t.Skip("takes 16 minutes; run make faults")
	}
	functions, err := regexp.Compile(os.Getenv("FAULTS"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Abs("../../out/faults")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o750); err != nil {
		t.Fatal(err)
	}
	places, overlay := instrument(t, filepath.Join(dir, "src"))
	r := &run{t: t, dir: dir, binary: filepath.Join(dir, "cli.test"), places: places}
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-overlay", overlay, "-o", r.binary, "../../internal/cli")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	type result struct {
		scenario string
		fault.Result
	}
	worst := map[int64]result{}
	tried := map[string][]int64{}
	for _, s := range []struct{ scenario, without string }{
		{"reload", ""},
		{"reload with a silent disk", "reload"}, // only what it reaches in addition
		{"requests", ""},
	} {
		reached := slices.DeleteFunc(r.reached(s.scenario), func(n int64) bool {
			return !functions.MatchString(places[n-1].fn) || slices.Contains(tried[s.without], n)
		})
		tried[s.scenario] = reached
		began := time.Now()
		harmful := r.panicAt(s.scenario, reached)
		for n, res := range harmful {
			if res.Harm > worst[n].Harm {
				worst[n] = result{s.scenario, res}
			}
		}
		t.Logf("%s: %d of %d places, %d with harm, in %v", s.scenario, len(reached), len(places), len(harmful), time.Since(began).Round(time.Second))
	}

	type kind struct {
		fn   string
		harm fault.Harm
	}
	found := map[kind][]string{}
	most := map[kind]int{}
	fns := map[string]bool{}
	for n, res := range worst {
		k := kind{places[n-1].fn, res.Harm}
		what := fmt.Sprintf("%v\n%s: %s", places[n-1], res.scenario, strings.Join(res.Details, "; "))
		found[k] = append(found[k], fmt.Sprintf("%s (%d.log)", strings.ReplaceAll(what, "\n", ": "), n))
		fns[k.fn] = true
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.log", n)), []byte(what+"\n\n"+res.Log), 0o600); err != nil {
			t.Error(err)
		}
	}
	for _, a := range accepted {
		for fn, n := range a.statements {
			most[kind{fn, a.harm}] += n
		}
	}
	for _, fn := range slices.Sorted(maps.Keys(fns)) {
		may := 0
		for harm := fault.Failed; harm > fault.None; harm-- {
			at := found[kind{fn, harm}]
			may += most[kind{fn, harm}]
			if len(at) > may {
				slices.Sort(at)
				t.Errorf("a panic in %s %s at %d places, and %d are accepted:\n\t%s", fn, harm, len(at), may, strings.Join(at, "\n\t"))
			}
			may = max(0, may-len(at)) // the rest may do less
		}
	}
	if t.Failed() {
		t.Logf("the logs are in %s", dir)
	}
}

// run has worker processes try places.
type run struct {
	t           *testing.T
	dir, binary string
	places      []place // number n is at n-1
}

// reached returns the places that a scenario reaches. Some depend on timing,
// so it runs three times.
func (r *run) reached(scenario string) []int64 {
	r.t.Helper()
	w := r.start(scenario)
	defer w.stop()
	var all []int64
	for range 3 {
		res, _ := w.try(0)
		if res.Harm != fault.None {
			r.t.Fatalf("%s, without a panic, %s: %s\n%s", scenario, res.Harm, strings.Join(res.Details, "\n"), res.Log)
		}
		all = append(all, res.Places...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// panicAt lets the places panic, in as many processes as there are CPUs, and
// returns the results of those that did harm. It tries these three times,
// and leaves out what does not happen each time: on a busy machine
// something can take too long.
func (r *run) panicAt(scenario string, places []int64) map[int64]fault.Result {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		harmful = map[int64]fault.Result{}
		todo    = make(chan int64)
	)
	for range runtime.NumCPU() {
		wg.Go(func() {
			w := r.start(scenario)
			defer func() { w.stop() }()
			for n := range todo {
				var res fault.Result
				for i := range 3 {
					before := res
					var alive bool
					if res, alive = w.try(n); !alive {
						w.stop()
						w = r.start(scenario)
					}
					if res.Harm == fault.None {
						if i > 0 {
							r.t.Logf("%s: %v: a panic %s, but not every time: %s", scenario, r.places[n-1], before.Harm, strings.Join(before.Details, "; "))
						}
						break
					}
				}
				if res.Harm != fault.None {
					mu.Lock()
					harmful[n] = res
					mu.Unlock()
				}
			}
		})
	}
	for _, n := range places {
		todo <- n
	}
	close(todo)
	wg.Wait()
	return harmful
}

// worker is a process that runs TestFaultWorker.
type worker struct {
	cmd     *exec.Cmd
	places  io.WriteCloser
	results *os.File
	next    *json.Decoder // of results
	output  *os.File
}

func (r *run) start(scenario string) *worker {
	must := func(err error) {
		if err != nil {
			panic(fmt.Sprint("cannot start a worker: ", err)) // from any goroutine
		}
	}
	output, err := os.CreateTemp(r.dir, "output")
	must(err)
	must(os.Remove(output.Name())) // it lasts while it is open
	results, theirs, err := os.Pipe()
	must(err)
	cmd := exec.CommandContext(r.t.Context(), r.binary, "-test.run=^TestFaultWorker$", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "GOSFTPD_FAULTS="+scenario)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.ExtraFiles = []*os.File{theirs}
	places, err := cmd.StdinPipe()
	must(err)
	must(cmd.Start())
	theirs.Close()
	return &worker{cmd, places, results, json.NewDecoder(results), output}
}

// try lets place n panic. If that ends the process, or if there is no result
// after half a minute, alive is false.
func (w *worker) try(n int64) (res fault.Result, alive bool) {
	from, _ := w.output.Seek(0, io.SeekEnd)
	late := time.AfterFunc(30*time.Second, func() { _ = w.cmd.Process.Signal(syscall.SIGQUIT) })
	defer late.Stop()
	_, _ = fmt.Fprintln(w.places, n)
	if err := w.next.Decode(&res); err != nil {
		_ = w.cmd.Wait()
	} else {
		alive = true
	}
	if alive && res.Harm != fault.Failed {
		return res, true
	}
	said, _ := io.ReadAll(io.NewSectionReader(w.output, from, 1<<24))
	res.Log += string(said)
	if !alive {
		res.Reached = true
		if late.Stop() {
			why := regexp.MustCompile(`(?m)^(panic|fatal error): .*`).FindString(res.Log)
			res.Add(fault.Crashes, cmp.Or(why, "see the log"))
		} else {
			res.Add(fault.Breaks, "something waits for ever")
		}
	}
	return res, alive
}

// stop ends the process, if it still runs.
func (w *worker) stop() {
	w.places.Close()
	_ = w.cmd.Wait()
	w.results.Close()
	w.output.Close()
}
