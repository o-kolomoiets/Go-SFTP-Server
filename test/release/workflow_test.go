// SPDX-License-Identifier: Apache-2.0

package release

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The parts of release.yml that the tests of its scripts do not reach
// (ADR 0012). The workflow is read as text, in the layout it is written
// in: jobs at two spaces, a step's "- " at six and its keys at eight.

// workflowSteps returns the steps of a job of .github/workflows/FILE, each
// from its "- " line to the next step, without the comment lines between
// the keys.
func workflowSteps(t *testing.T, file, job string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	inJob, inSteps := false, false
	for line := range strings.Lines(string(data)) {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "#") && indent < 10:
		case !inJob:
			inJob = line == "  "+job+":\n"
		case !inSteps:
			inSteps = line == "    steps:\n"
		case strings.HasPrefix(line, "      - "):
			steps = append(steps, line)
		case len(steps) > 0 && (trimmed == "" || indent >= 8):
			steps[len(steps)-1] += line
		default:
			return steps
		}
	}
	return steps
}

// stepNamed returns the step with this name.
func stepNamed(t *testing.T, steps []string, name string) string {
	t.Helper()
	var found []string
	for _, s := range steps {
		if strings.HasPrefix(s, "      - name: "+name+"\n") || strings.Contains(s, "\n        name: "+name+"\n") {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d steps named %q", len(found), name)
	}
	return found[0]
}

// stepMap returns the entries of a mapping key of a step, such as env or
// with, written one per line.
func stepMap(step, key string) map[string]string {
	m := map[string]string{}
	_, rest, ok := strings.Cut(step, "\n        "+key+":\n")
	if !ok {
		return m
	}
	for line := range strings.Lines(rest) {
		entry, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "          ")
		if !ok || strings.HasPrefix(entry, " ") {
			break
		}
		k, v, _ := strings.Cut(entry, ": ")
		m[k] = v
	}
	return m
}

// runScript returns the script of a step's "run: |", unindented.
func runScript(t *testing.T, step string) string {
	t.Helper()
	_, rest, ok := strings.Cut(step, "\n        run: |\n")
	if !ok {
		t.Fatalf("the step has no run: |\n%s", step)
	}
	var script strings.Builder
	for line := range strings.Lines(rest) {
		if body, ok := strings.CutPrefix(line, "          "); ok {
			script.WriteString(body)
		} else if strings.TrimSpace(line) == "" {
			script.WriteString("\n")
		} else {
			break
		}
	}
	return script.String()
}

// TestReleaseGoReleaserTag checks that release.yml's GoReleaser step names
// the tag the guard checked. On its own GoReleaser builds the highest tag
// on HEAD in git's version sort, which can be a tag the guard does not
// count, such as v0.9.0-dev.
func TestReleaseGoReleaserTag(t *testing.T) {
	t.Parallel()
	var found []string
	for _, s := range workflowSteps(t, "release.yml", "release") {
		if strings.Contains(s, "uses: goreleaser/goreleaser-action@") {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the release job has %d GoReleaser steps, want 1", len(found))
	}
	step := found[0]
	if args := stepMap(step, "with")["args"]; !strings.HasPrefix(args, "release ") {
		t.Errorf("the GoReleaser step runs %q, want release", args)
	}
	if got := stepMap(step, "env")["GORELEASER_CURRENT_TAG"]; got != "${{ github.ref_name }}" {
		t.Errorf("the GoReleaser step sets GORELEASER_CURRENT_TAG to %q, want ${{ github.ref_name }}:\n%s", got, step)
	}
}

// TestReleaseConcurrency checks that release.yml runs one run at a time,
// whatever the tag, and cancels none in progress: a run dispatched during
// another waits, and its guard then sees the other run's tag, so that
// latest does not move backwards when two runs would overlap.
func TestReleaseConcurrency(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), "\nconcurrency:\n")
	if !ok {
		t.Fatal("release.yml has no workflow-level concurrency")
	}
	var got []string
	for line := range strings.Lines(rest) {
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#") {
			break
		}
		if entry := strings.TrimSpace(line); entry != "" && !strings.HasPrefix(entry, "#") {
			got = append(got, entry)
		}
	}
	if want := []string{"group: release"}; !slices.Equal(got, want) {
		t.Errorf("release.yml's concurrency is %q, want %q", got, want)
	}
}

// fakeDocker stands for docker in the step that moves latest: it logs its
// arguments to docker.log in the state directory, and imagetools inspect
// names the digest that imagetools create gave the tag last.
const fakeDocker = `#!/bin/sh
printf '%s\n' "$*" >>"$GOSFTPD_FAKE_GH/docker.log"
for last; do :; done
case "$1 $2 $3" in
"buildx imagetools create") printf '%s\n' "${last#*@}" >"$GOSFTPD_FAKE_GH/latest" ;;
"buildx imagetools inspect") printf '{"digest":"%s"}\n' "$(cat "$GOSFTPD_FAKE_GH/latest")" ;;
*) exit 2 ;;
esac
`

// TestReleaseLatest runs the script of release.yml's step that points
// latest at the verified image, for v0.5.0, with the fake gh and a fake
// docker. It runs the guard again first: a tag made while the run was in
// progress, which the concurrency group does not stop, makes v0.5.0 no
// longer the highest, and latest is left to that tag's run.
func TestReleaseLatest(t *testing.T) {
	t.Parallel()
	step := stepNamed(t, workflowSteps(t, "release.yml", "release"), "latest names the verified image")
	if got := stepMap(step, "env")["GH_TOKEN"]; got != "${{ github.token }}" {
		t.Errorf("the step sets GH_TOKEN to %q, want ${{ github.token }} for the guard", got)
	}
	script := runScript(t, step)
	const (
		repo   = "ghcr.io/o-kolomoiets/gosftpd"
		digest = "4b825dc642cb6eb9a060e54bf8d69288fbee4904a8fd2f4a1cfb7c1d7e1d0a5c"
	)
	for _, tt := range []struct {
		name   string
		tags   []string    // besides v0.4.0 and v0.5.0
		fail   [][2]string // failOn arguments
		code   int
		stderr string // a part of standard error
	}{
		{name: "the highest tag"},
		{
			name: "a higher tag made during the run",
			tags: []string{"v0.5.1"},
			code: 1, stderr: "v0.5.0 is not the highest release tag of o-kolomoiets/Go-SFTP-Server: v0.5.1 is",
		},
		{
			name: "a higher pre-release made during the run",
			tags: []string{"v0.6.0-rc.1"},
			code: 1, stderr: "v0.6.0-rc.1 is",
		},
		{
			name: "the tags cannot be listed",
			fail: [][2]string{{"matching-refs", "500"}},
			code: 1, stderr: "cannot list the tags of o-kolomoiets/Go-SFTP-Server",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeGitHub(t)
			for _, tag := range append([]string{"v0.4.0", "v0.5.0"}, tt.tags...) {
				f.tag(tag, f.commits[1])
			}
			f.release("v0.4.0", 200)
			for _, fail := range tt.fail {
				f.failOn(fail[0], fail[1])
			}
			if err := os.WriteFile(filepath.Join(f.bin, "docker"), []byte(fakeDocker), 0o700); err != nil {
				t.Fatal(err)
			}
			// The checkout, as far as the step uses it: the scripts and
			// dist/digests.txt.
			dir := t.TempDir()
			for _, d := range []string{".github", "dist"} {
				if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(scripts(t), filepath.Join(dir, ".github", "scripts")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "dist", "digests.txt"), []byte(digest+"  "+repo+":v0.5.0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// As GitHub Actions runs a bash step.
			got := f.bash(dir, []string{"GITHUB_REF=refs/tags/v0.5.0", "GITHUB_REF_NAME=v0.5.0"},
				"--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			if got.code != tt.code || !strings.Contains(got.stderr, tt.stderr) {
				t.Errorf("the step = exit %d\n%s\nstderr: %s\nwant exit %d, stderr with %q", got.code, got.stdout, got.stderr, tt.code, tt.stderr)
			}
			var calls []string
			if data, err := os.ReadFile(filepath.Join(f.dir, "docker.log")); err == nil {
				calls = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			var want []string
			if tt.code == 0 {
				want = []string{
					"buildx imagetools create --tag " + repo + ":latest " + repo + "@sha256:" + digest,
					"buildx imagetools inspect " + repo + ":latest --format {{json .Manifest}}",
				}
			}
			if !slices.Equal(calls, want) {
				t.Errorf("docker ran as\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// TestCIOK runs the script of ci-ok's step that checks every job of the
// run, with the fake gh. needs.test.result has said success while a cell
// of the test matrix had failed or had been cancelled before it ran, so
// ci-ok must not rest on needs alone: ci-ok is the required check and the
// one tag.yml requires before it tags.
func TestCIOK(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, ciOK, _ := strings.Cut(string(data), "\n  ci-ok:\n")
	if !strings.Contains(ciOK, "\n    permissions:\n      actions: read") {
		t.Error("ci-ok has no permissions: actions: read, which listing the run's jobs needs")
	}
	step := stepNamed(t, workflowSteps(t, "ci.yml", "ci-ok"), "Fail if a job of this run did not succeed")
	if got := stepMap(step, "env")["GH_TOKEN"]; got != "${{ github.token }}" {
		t.Errorf("the step sets GH_TOKEN to %q, want ${{ github.token }}", got)
	}
	script := runScript(t, step)
	type job struct {
		Name       string  `json:"name"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
	}
	done := func(name, conclusion string) job { return job{name, "completed", &conclusion} }
	green := []job{
		done("lint", "success"),
		done("test (ubuntu-24.04-arm, 1.26.x)", "success"),
		done("test (macos-latest, 1.26.x)", "success"),
		done("coverage", "skipped"),
		{Name: "ci-ok", Status: "in_progress"},
	}
	for _, tt := range []struct {
		name   string
		jobs   []job
		fail   string // failOn argument
		code   int
		stdout string // a part of standard output
	}{
		{name: "every job succeeded or was skipped", jobs: green},
		{
			name: "a failed matrix cell",
			jobs: append(slices.Clone(green), done("test (ubuntu-24.04-arm, 1.27.x)", "failure")),
			code: 1, stdout: "::error::test (ubuntu-24.04-arm, 1.27.x): failure",
		},
		{
			name: "a cell cancelled before it ran",
			jobs: append(slices.Clone(green), done("test (macos-latest, 1.27.x)", "cancelled")),
			code: 1, stdout: "::error::test (macos-latest, 1.27.x): cancelled",
		},
		{name: "the jobs cannot be listed", jobs: green, fail: "actions/runs", code: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeGitHub(t)
			body, err := json.Marshal(map[string]any{"total_count": len(tt.jobs), "jobs": tt.jobs})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.dir, "jobs.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.fail != "" {
				f.failOn(tt.fail, "500")
			}
			// As GitHub Actions runs a bash step.
			got := f.bash(t.TempDir(), []string{"GITHUB_RUN_ID=42"}, "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			if got.code != tt.code || !strings.Contains(got.stdout, tt.stdout) {
				t.Errorf("the step = exit %d\n%s\nstderr: %s\nwant exit %d, stdout with %q", got.code, got.stdout, got.stderr, tt.code, tt.stdout)
			}
		})
	}
}

// jobBlock returns a job of .github/workflows/FILE as written, from its
// name to the next job.
func jobBlock(t *testing.T, file, job string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	in := false
	for line := range strings.Lines(string(data)) {
		top := strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":\n")
		switch {
		case line == "  "+job+":\n":
			in = true
		case in && top:
			return b.String()
		}
		if in {
			b.WriteString(line)
		}
	}
	if !in {
		t.Fatalf("%s has no job %s", file, job)
	}
	return b.String()
}

// stepIndex returns the index of the first step for which match is true,
// or -1.
func stepIndex(steps []string, match func(string) bool) int {
	for i, s := range steps {
		if match(s) {
			return i
		}
	}
	return -1
}

// TestReleaseOneGo checks that every gosftpd of a release is built with
// one Go (ADR 0013): generate gives the Go it resolved, read before any
// third-party code runs there and with its patch release, and the jobs
// that build, gui-linux, gui-check and release, set up exactly that one,
// with no newer patch release and no Actions cache, and check it.
func TestReleaseOneGo(t *testing.T) {
	t.Parallel()
	if gen := jobBlock(t, "release.yml", "generate"); !strings.Contains(gen, "\n    outputs:\n") ||
		!strings.Contains(gen, "      go-version: ${{ steps.go.outputs.version }}\n") {
		t.Errorf("generate gives no go-version output from its step go:\n%s", gen)
	}
	steps := workflowSteps(t, "release.yml", "generate")
	goStep := stepIndex(steps, func(s string) bool { return strings.HasPrefix(s, "      - id: go\n") })
	generate := stepIndex(steps, func(s string) bool { return strings.Contains(s, "make generate") })
	if goStep < 0 || generate < 0 || goStep > generate {
		t.Errorf("generate reads the Go version at step %d and runs make generate at step %d: want the version first", goStep, generate)
	} else if !strings.Contains(steps[goStep], `^[0-9]+\.[0-9]+\.[0-9]+$`) {
		t.Errorf("generate's Go version is not held to a patch release:\n%s", steps[goStep])
	}
	for _, job := range []string{"gui-linux", "gui-macos", "gui-check", "release"} {
		steps := workflowSteps(t, "release.yml", job)
		setup := stepIndex(steps, func(s string) bool { return strings.Contains(s, "uses: actions/setup-go@") })
		if setup < 0 || stepIndex(steps[setup+1:], func(s string) bool { return strings.Contains(s, "uses: actions/setup-go@") }) >= 0 {
			t.Errorf("%s has no setup-go step, or more than one", job)
			continue
		}
		with := stepMap(steps[setup], "with")
		want := map[string]string{"go-version": "${{ needs.generate.outputs.go-version }}", "check-latest": "false", "cache": "false"}
		for k, v := range want {
			if with[k] != v {
				t.Errorf("%s sets up Go with %s: %q, want %q", job, k, with[k], v)
			}
		}
		// An empty output would make setup-go fall back to the runner's Go
		// with a warning.
		if setup+1 >= len(steps) || !strings.Contains(steps[setup+1], `test "$(go env GOVERSION)" = "go$GO_VERSION"`) {
			t.Errorf("%s does not check the Go it set up right after setup-go", job)
		}
	}
}

// TestReleaseUntrustedJobs checks that the jobs that run third-party code
// or parse what it wrote, gui-linux (miqt's C++, nfpm, syft, the build
// images), gui-macos (miqt's C++, Qt's tools, syft) and gui-check (the
// packages and the .dmg), follow the rules of generate (ADR 0012, 0013):
// no permission but contents: read, no secret, and the guard right after
// the checkout.
func TestReleaseUntrustedJobs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"generate", "gui-linux", "gui-macos", "gui-check"} {
		job := jobBlock(t, "release.yml", name)
		if !strings.Contains(job, "\n    permissions:\n      contents: read\n    outputs:\n") {
			t.Errorf("%s has permissions other than contents: read:\n%s", name, job)
		}
		if strings.Contains(job, "secrets.") {
			t.Errorf("%s uses a secret:\n%s", name, job)
		}
		steps := workflowSteps(t, "release.yml", name)
		if len(steps) < 2 || !strings.Contains(steps[0], "uses: actions/checkout@") ||
			!strings.Contains(steps[1], "name: Release guard\n") || !strings.Contains(steps[1], "run: .github/scripts/release-guard.sh\n") {
			t.Errorf("%s does not run the guard right after the checkout", name)
		}
	}
	if !strings.Contains(stepNamed(t, workflowSteps(t, "release.yml", "gui-linux"), "make gui-packages, and the SBOMs"), "VERSION: ${{ github.ref_name }}\n") {
		t.Error("gui-linux does not build the packages with the tag as VERSION, the version GoReleaser gives gosftpd")
	}
	if !strings.Contains(stepNamed(t, workflowSteps(t, "release.yml", "gui-macos"), "make gui-macos, the app's checks, and the SBOM"), "VERSION: ${{ github.ref_name }}\n") {
		t.Error("gui-macos does not build the app with the tag as VERSION, the version GoReleaser gives gosftpd")
	}
	check := stepNamed(t, workflowSteps(t, "release.yml", "gui-check"), "The GUI's packages and app carry gosftpd as GoReleaser builds it")
	for _, want := range []string{
		"VERSION: ${{ github.ref_name }}\n",
		`.github/scripts/release-gui.sh check "$RUNNER_TEMP/gui-linux" "$RUNNER_TEMP/gui-macos" "$RUNNER_TEMP/gui" "$GITHUB_REF_NAME"`,
		"GOSFTPD_ONLY=1 packaging/gui/build.sh\n",
		"GOSFTPD_ONLY=1 packaging/gui/macos/build.sh\n",
		`.github/scripts/release-gui.sh gosftpd "$RUNNER_TEMP/gui" out/gui/gosftpd out/gui-macos/gosftpd`,
		`.github/scripts/release-gui.sh source "$RUNNER_TEMP/gui"`,
		`echo "files-sha256=$(cd "$RUNNER_TEMP/gui" && sha256sum -- * | sha256sum | cut -d' ' -f1)"`,
	} {
		if !strings.Contains(check, want) {
			t.Errorf("gui-check's step does not have %q:\n%s", want, check)
		}
	}
}

// TestReleaseArtifactIDs checks that the jobs download each artifact by
// the id its job gave: an artifact that another job of the run deleted
// and uploaded again under the same name has another id. Each GUI
// artifact goes into a directory of its own, after a step that checks
// that each id is one number: in one directory, a file of one GUI job
// could replace the other's, and a GUI job controls its outputs.
func TestReleaseArtifactIDs(t *testing.T) {
	t.Parallel()
	const (
		linux = "${{ needs.gui-linux.outputs.artifact-id }}"
		macos = "${{ needs.gui-macos.outputs.artifact-id }}"
	)
	for job, ids := range map[string][]string{
		"gui-check": {linux + " ${{ runner.temp }}/gui-linux", macos + " ${{ runner.temp }}/gui-macos"},
		"release": {
			"${{ needs.generate.outputs.out-artifact-id }} ${{ runner.temp }}/generated",
			linux + " ${{ runner.temp }}/gui-linux", macos + " ${{ runner.temp }}/gui-macos",
		},
	} {
		var got []string
		steps := workflowSteps(t, "release.yml", job)
		first := -1
		for i, s := range steps {
			if strings.Contains(s, "uses: actions/download-artifact@") {
				with := stepMap(s, "with")
				if with["name"] != "" || with["pattern"] != "" || with["merge-multiple"] != "" {
					t.Errorf("%s downloads an artifact by name, or merges artifacts: %q", job, with)
				}
				got = append(got, with["artifact-ids"]+" "+with["path"])
				if first < 0 && strings.Contains(with["artifact-ids"], "gui-") {
					first = i
				}
			}
		}
		if !slices.Equal(got, ids) {
			t.Errorf("%s downloads the artifacts %q, want %q", job, got, ids)
		}
		idCheck := stepIndex(steps, func(s string) bool {
			return strings.Contains(s, "name: The GUI artifacts' ids\n") &&
				strings.Contains(s, "LINUX_ID: "+linux+"\n") && strings.Contains(s, "MACOS_ID: "+macos+"\n") &&
				strings.Contains(s, "run: '[[ $LINUX_ID =~ ^[0-9]+$ && $MACOS_ID =~ ^[0-9]+$ ]]'")
		})
		if idCheck < 0 || idCheck > first {
			t.Errorf("%s does not check the GUI artifacts' ids before it downloads them", job)
		}
	}
	for job, output := range map[string]string{
		"generate":  "      out-artifact-id: ${{ steps.out.outputs.artifact-id }}\n",
		"gui-linux": "      artifact-id: ${{ steps.gui.outputs.artifact-id }}\n",
		"gui-macos": "      artifact-id: ${{ steps.gui.outputs.artifact-id }}\n",
	} {
		if !strings.Contains(jobBlock(t, "release.yml", job), output) {
			t.Errorf("%s has no output %q", job, output)
		}
	}
}

// TestReleaseGUIFiles checks the order of the release job's GUI steps:
// after gui-check, the artifacts checked into GUI_DIR before GoReleaser
// lists and uploads them, and, after GoReleaser and before the
// attestations, dist's two gosftpd compared with gui-check's,
// checksums.txt checked and the draft's GUI files compared with GUI_DIR's.
func TestReleaseGUIFiles(t *testing.T) {
	t.Parallel()
	if !strings.Contains(jobBlock(t, "release.yml", "release"), "    needs: [generate, gui-linux, gui-macos, gui-check]\n") {
		t.Error("the release job does not need gui-check")
	}
	steps := workflowSteps(t, "release.yml", "release")
	// The files gui-check checked, by SHA-256: an artifact cannot change
	// under its id, but the ids come from the GUI jobs.
	check := stepIndex(steps, func(s string) bool {
		return strings.Contains(s, `.github/scripts/release-gui.sh check "$RUNNER_TEMP/gui-linux" "$RUNNER_TEMP/gui-macos" "$RUNNER_TEMP/gui" "$GITHUB_REF_NAME"`) &&
			strings.Contains(s, "FILES_SHA256: ${{ needs.gui-check.outputs.files-sha256 }}") &&
			strings.Contains(s, `files=$(cd "$RUNNER_TEMP/gui" && sha256sum -- * | sha256sum | cut -d' ' -f1)`) &&
			strings.Contains(s, `if [ "$files" != "$FILES_SHA256" ]; then`)
	})
	goreleaser := stepIndex(steps, func(s string) bool { return strings.Contains(s, "uses: goreleaser/goreleaser-action@") })
	after := stepIndex(steps, func(s string) bool {
		return strings.Contains(s, "GOSFTPD_SHA256: ${{ needs.gui-check.outputs.gosftpd-sha256 }}") &&
			strings.Contains(s, `sha256sum <dist/gosftpd_linux_amd64_v1/gosftpd`) &&
			strings.Contains(s, "GOSFTPD_DARWIN_SHA256: ${{ needs.gui-check.outputs.gosftpd-darwin-sha256 }}") &&
			strings.Contains(s, `sha256sum <dist/gosftpd-other_darwin_arm64_v8.0/gosftpd`) &&
			strings.Contains(s, `release-gui.sh checksums "$RUNNER_TEMP/gui" dist/checksums.txt`) &&
			strings.Contains(s, `gh release download "$GITHUB_REF_NAME" -p 'gosftpd-gui*' -p 'qtbase-everywhere-src-*'`)
	})
	attest := stepIndex(steps, func(s string) bool { return strings.Contains(s, "uses: actions/attest@") })
	if check < 0 || goreleaser < 0 || after < 0 || attest < 0 || check >= goreleaser || goreleaser >= after || after >= attest {
		t.Errorf("the release job's GUI steps: check %d, GoReleaser %d, gosftpd, checksums and draft %d, attest %d; want them in that order", check, goreleaser, after, attest)
	}
	for _, parser := range []string{"release-gui.sh gosftpd", "7z", "dpkg-deb", "rpm2cpio", "cpio", "hdiutil", "tar "} {
		if stepIndex(steps, func(s string) bool { return strings.Contains(s, parser) }) >= 0 {
			t.Errorf("the release job parses the GUI packages (%s): gui-check does, without credentials", parser)
		}
	}
	if goreleaser >= 0 {
		if got := stepMap(steps[goreleaser], "env")["GUI_DIR"]; got != "${{ runner.temp }}/gui" {
			t.Errorf("the GoReleaser step sets GUI_DIR to %q, want the checked directory, ${{ runner.temp }}/gui", got)
		}
	}
}

// TestGoReleaserGUIGlobs checks that .goreleaser.yaml lists and uploads
// the same GUI files: checksum.extra_files and release.extra_files have
// the one glob, which is empty without GUI_DIR.
func TestGoReleaserGUIGlobs(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const glob = `'{{ if isEnvSet "GUI_DIR" }}{{ .Env.GUI_DIR }}/*{{ end }}'`
	var got []string
	section := ""
	for line := range strings.Lines(string(data)) {
		if line != "" && line[0] != ' ' && line[0] != '#' && strings.Contains(line, ":") {
			section, _, _ = strings.Cut(line, ":")
		}
		if strings.Contains(line, "GUI_DIR") && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			value, _, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- glob:")), " #")
			got = append(got, section+" "+value)
		}
	}
	if want := []string{"checksum " + glob, "release " + glob}; !slices.Equal(got, want) {
		t.Errorf(".goreleaser.yaml's GUI globs are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
