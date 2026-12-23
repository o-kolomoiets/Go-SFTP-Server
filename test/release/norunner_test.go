// SPDX-License-Identifier: Apache-2.0

package release

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// workflowRun is a run of a workflow as the runs endpoint returns it.
type workflowRun struct {
	ID         int     `json:"id"`
	HeadSHA    string  `json:"head_sha"`
	Conclusion *string `json:"conclusion"`
	RunAttempt int     `json:"run_attempt"`
}

// workflowRuns answers pulls and actions/workflows/FILE/runs from the state
// in dir: pulls.json, and runs-FILE.json with the newest run first.
func workflowRuns(dir, path string, query url.Values) (int, any) {
	read := func(name string, v any) error {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(data, v)
	}
	if path == "pulls" {
		pulls := []map[string]int{}
		if err := read("pulls.json", &pulls); err != nil {
			return 500, map[string]string{"message": err.Error()}
		}
		return 200, pulls
	}
	file, ok := strings.CutSuffix(strings.TrimPrefix(path, "actions/workflows/"), "/runs")
	if !ok {
		return 404, notFound
	}
	var all []workflowRun
	if err := read("runs-"+file+".json", &all); err != nil {
		return 500, map[string]string{"message": err.Error()}
	}
	selected := []workflowRun{}
	for _, r := range all {
		if sha := query.Get("head_sha"); sha == "" || r.HeadSHA == sha {
			selected = append(selected, r)
		}
	}
	total := len(selected)
	if n, err := strconv.Atoi(query.Get("per_page")); err == nil && n < total {
		selected = selected[:n]
	}
	return 200, map[string]any{"total_count": total, "workflow_runs": selected}
}

// runJob is a job as the jobs endpoint returns it.
type runJob struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	RunnerID   int    `json:"runner_id"`
}

// ran returns a job that a runner ran, and that ended so.
func ran(name, conclusion string) runJob {
	return runJob{Name: name, Conclusion: conclusion, RunnerID: 7}
}

// unstarted returns a job that GitHub cancelled for lack of a runner.
func unstarted(name string) runJob {
	return runJob{Name: name, Conclusion: "cancelled"}
}

// TestRerunNoRunner runs .github/scripts/rerun-no-runner.sh as no-runner.yml
// does, and checks which runs it runs again. The pull requests 7 and 8 are
// open.
func TestRerunNoRunner(t *testing.T) {
	t.Parallel()
	type run struct {
		id         int
		workflow   string // ci.yml when empty
		on         string // the commit: main, main-before, pull-7, pull-7-before, pull-8
		conclusion string // failure when empty, null while the run goes on
		attempt    int    // 1 when 0
		jobs       []runJob
	}
	ok, gate := ran("lint", "success"), ran("ci-ok", "failure")
	mac := []runJob{ok, {Name: "bench", Conclusion: "skipped"}, unstarted("test (macos-15-intel, 1.27.x)"), unstarted("gui-macos"), gate}
	for _, tt := range []struct {
		name   string
		runs   []run // the newest first
		pushed bool  // pull request 7 gets a commit once the jobs of its run are read
		fail   [][2]string
		want   []int // the runs it asks GitHub to run again
		code   int
		stdout string // a part of standard output
	}{
		{
			name: "nothing failed",
			runs: []run{
				{id: 1, on: "main", conclusion: "success"},
				{id: 2, on: "pull-7", conclusion: "null", jobs: mac},
				{id: 3, workflow: "gui-macos.yml", on: "main-before", conclusion: "success"},
			},
		},
		{
			name:   "on main",
			runs:   []run{{id: 1, on: "main", jobs: mac}},
			want:   []int{1},
			stdout: "ci.yml, heads/main: run 1, attempt 1\n  no runner: test (macos-15-intel, 1.27.x)\n  no runner: gui-macos\n  runs again\n",
		},
		{
			name: "everywhere",
			runs: []run{
				{id: 1, on: "main", jobs: mac},
				{id: 2, on: "pull-7", jobs: mac},
				{id: 3, on: "pull-8", jobs: mac},
				{id: 4, workflow: "gui-macos.yml", on: "main-before", jobs: []runJob{unstarted("app")}},
				{id: 5, workflow: "release.yml", on: "main-before", jobs: []runJob{ran("generate", "success"), unstarted("gui-macos"), {Name: "release", Conclusion: "skipped"}}},
			},
			want: []int{1, 2, 3, 4, 5},
		},
		{
			name:   "another job failed",
			runs:   []run{{id: 2, on: "pull-7", jobs: append([]runJob{ran("interop", "failure")}, mac...)}},
			stdout: "  failed: interop\n  no runner: test (macos-15-intel, 1.27.x)\n  no runner: gui-macos\n  left alone: not every job lacked a runner\n",
		},
		{
			name:   "another job was cancelled while it ran",
			runs:   []run{{id: 2, on: "pull-7", jobs: append([]runJob{ran("gui", "cancelled")}, mac...)}},
			stdout: "left alone: not every job lacked a runner",
		},
		{
			name:   "another job failed without a runner",
			runs:   []run{{id: 2, on: "pull-7", jobs: append([]runJob{{Name: "bad runs-on", Conclusion: "failure"}}, mac...)}},
			stdout: "left alone: not every job lacked a runner",
		},
		{
			name: "a job failed, and every job had a runner",
			runs: []run{{id: 1, on: "main", jobs: []runJob{ok, ran("interop", "failure"), gate}}},
		},
		{
			name: "only ci-ok failed",
			runs: []run{{id: 1, on: "main", jobs: []runJob{ok, gate}}},
		},
		{
			name: "a cancelled run",
			runs: []run{{id: 2, on: "pull-7", conclusion: "cancelled", jobs: mac}},
		},
		{
			name: "the last attempt but one",
			runs: []run{{id: 2, on: "pull-7", attempt: 11, jobs: mac}},
			want: []int{2},
		},
		{
			name:   "the last attempt",
			runs:   []run{{id: 2, on: "pull-7", attempt: 12, jobs: mac}},
			stdout: "left alone after 12 attempts",
		},
		{
			name: "a run of an older commit",
			runs: []run{{id: 2, on: "pull-7-before", jobs: mac}, {id: 1, on: "main-before", jobs: mac}},
		},
		{
			name: "a newer run of the same commit",
			runs: []run{{id: 3, on: "pull-7", conclusion: "success"}, {id: 2, on: "pull-7", jobs: mac}},
		},
		{
			name:   "a push meanwhile",
			runs:   []run{{id: 2, on: "pull-7", jobs: mac}, {id: 3, on: "pull-8", jobs: mac}},
			pushed: true,
			want:   []int{3},
			stdout: "left alone: pull/7/head is on a newer commit now",
		},
		{
			name: "GitHub refuses one",
			runs: []run{{id: 2, on: "pull-7", jobs: mac}, {id: 3, on: "pull-8", jobs: mac}},
			fail: [][2]string{{"runs/2/rerun-failed-jobs", "403"}},
			want: []int{2, 3},
			code: 1,
		},
		{
			name: "GitHub does not answer",
			runs: []run{{id: 1, on: "main", jobs: mac}},
			fail: [][2]string{{"actions/runs/1/jobs", "network"}},
			code: 1,
		},
		{
			name:   "workflow commands in a job's name",
			runs:   []run{{id: 2, on: "pull-7", jobs: []runJob{unstarted("x\n::error::y ##[error]z")}}},
			want:   []int{2},
			stdout: "  no runner: x???error??y ???error?z\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeGitHub(t)
			commits := map[string]string{"main-before": f.commits[0], "main": f.commits[1]}
			for _, name := range []string{"pull-7-before", "pull-7", "pull-7-after", "pull-8"} {
				commits[name] = strings.TrimSpace(f.git("-C", f.repo, "commit-tree", "-p", "main", "-m", name, "main^{tree}"))
			}
			f.git("-C", f.repo, "update-ref", "refs/pull/7/head", commits["pull-7"])
			f.git("-C", f.repo, "update-ref", "refs/pull/8/head", commits["pull-8"])
			if tt.pushed {
				f.pushDuring("actions/runs/2/jobs", "refs/pull/7/head", commits["pull-7-after"])
			}
			for _, x := range tt.fail {
				f.failOn(x[0], x[1])
			}
			write := func(name string, v any) {
				data, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("pulls.json", []map[string]int{{"number": 7}, {"number": 8}})
			runs := map[string][]workflowRun{}
			for _, r := range tt.runs {
				file, conclusion := "ci.yml", "failure"
				if r.workflow != "" {
					file = r.workflow
				}
				if r.conclusion != "" {
					conclusion = r.conclusion
				}
				w := workflowRun{ID: r.id, HeadSHA: commits[r.on], RunAttempt: max(r.attempt, 1)}
				if conclusion != "null" {
					w.Conclusion = &conclusion
				}
				runs[file] = append(runs[file], w)
				write("jobs-"+strconv.Itoa(r.id)+".json", map[string]any{"jobs": r.jobs})
			}
			for file, list := range runs {
				write("runs-"+file+".json", list)
			}

			r := f.run(t.TempDir(), "rerun-no-runner.sh", nil, "12")
			if r.code != tt.code {
				t.Errorf("exit status %d, want %d", r.code, tt.code)
			}
			if !strings.Contains(r.stdout, tt.stdout) {
				t.Errorf("standard output lacks %q", tt.stdout)
			}
			var got []int
			again := regexp.MustCompile(`^api --silent --method POST repos/` + fakeRepository + `/actions/runs/(\d+)/rerun-failed-jobs$`)
			for _, call := range f.calls() {
				if m := again.FindStringSubmatch(call); m != nil {
					id, _ := strconv.Atoi(m[1])
					got = append(got, id)
				} else if strings.Contains(call, "POST") {
					t.Errorf("unexpected call: gh %s", call)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("runs again %v, want %v", got, tt.want)
			}
			if t.Failed() {
				t.Logf("standard output:\n%s\nstandard error:\n%s", r.stdout, r.stderr)
			}
		})
	}
}

// TestNoRunnerWorkflow checks that no-runner.yml starts when a run ends of
// each workflow whose runs the script looks at, which it knows by their
// names and the script by their files, and that it checks out main: with a
// token that may start workflows, nothing of a pull request may run.
func TestNoRunnerWorkflow(t *testing.T) {
	t.Parallel()
	read := func(name ...string) string {
		data, err := os.ReadFile(filepath.Join(append([]string{root, ".github"}, name...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	workflow := read("workflows", "no-runner.yml")
	m := regexp.MustCompile(`(?m)^    workflows: \[(.*)\]$`).FindStringSubmatch(workflow)
	if m == nil {
		t.Fatal("no-runner.yml has no workflows: [...]")
	}
	got := strings.Split(m[1], ", ")
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^ *again (\S+\.yml)`).FindAllStringSubmatch(read("scripts", "rerun-no-runner.sh"), -1) {
		name := regexp.MustCompile(`(?m)^name: (.*)$`).FindStringSubmatch(read("workflows", m[1]))
		if name == nil {
			t.Fatalf("%s has no name", m[1])
		}
		if !slices.Contains(want, name[1]) {
			want = append(want, name[1])
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("no-runner.yml starts after %q, the script looks at %q", got, want)
	}
	for _, step := range workflowSteps(t, "no-runner.yml", "rerun") {
		if strings.Contains(step, "uses: actions/checkout@") {
			if ref, ok := stepMap(step, "with")["ref"]; ok {
				t.Errorf("no-runner.yml checks out %s, want main:\n%s", ref, step)
			}
		}
	}
}
