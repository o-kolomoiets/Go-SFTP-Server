# Development

How to build and test gosftpd, and what CI runs. How the code is organized
is in [architecture.md](architecture.md); how to propose a change is in
[CONTRIBUTING.md](../CONTRIBUTING.md).

## What you need

- Go 1.26.9 or newer (the `go` line of `go.mod`; ROADMAP §4.6).
- [golangci-lint](https://golangci-lint.run/welcome/install/) v2.14, as a
  binary.
- The other tools are in `tools/go.mod`, a module of their own so that they
  stay out of gosftpd's dependencies: actionlint, go-licenses, govulncheck,
  gotestsum and staticcheck. Run them with
  `go tool -modfile=tools/go.mod NAME`.
- For some tests and scripts: OpenSSH's `sftp`, `scp` and `ssh-keygen`; jq;
  Docker with Compose (the container image, the packages and the
  benchmarks); Python 3.
- For the desktop app: cgo and Qt 6's development files (`qt6-base-dev` on
  Debian and Ubuntu, `qt6-qtbase-devel` on Fedora); on macOS, Xcode 26.
  `make`, `make test` and `make lint` include `gui/`, so they need them too;
  `go test ./...` and `go build ./cmd/gosftpd` at the top do not.

## The repository

| Path | What is there |
|---|---|
| `cmd/`, `internal/` | gosftpd ([architecture.md](architecture.md)) |
| `gui/` | The desktop app, a Go module of its own (ADR 0013) |
| `tools/` | The development tools' module |
| `test/` | Tests beyond the unit tests: scripts that run real clients, containers and systemd, and Go tests of the documentation and the release scripts |
| `packaging/` | The container image, the systemd unit, the package scripts, the desktop app's packages and `.dmg` |
| `docs/` | The documentation and the [design decisions](adr/) |
| `.github/` | The workflows and the scripts the release runs |
| `ROADMAP.md`, `TASKS.md` | The plan, and the record of what was done |

## Make targets

| Command | What it does |
|---|---|
| `make build` | Builds `bin/gosftpd` |
| `make test` | Unit tests with the race detector, in random order, of gosftpd and of `gui/` |
| `make lint` | gofmt, `go vet`, golangci-lint (of both modules) and actionlint |
| `make fmt` | Formats with gofumpt and goimports, through golangci-lint |
| `make tidy` | `go mod tidy` in the three modules |
| `make vuln` | govulncheck on the three modules |
| `make staticcheck` | staticcheck on its own; golangci-lint runs it too |
| `make generate` | Man pages, shell completions, `THIRD_PARTY_LICENSES` and the image's empty directories, into `out/`, as a release makes them |
| `make faults` | Lets every statement of the server panic once ([below](#panics)), on Linux; 16 minutes on four CPUs |
| `make interop` | Real clients against a fresh build ([below](#interop)) |
| `make bench` | The benchmarks against OpenSSH ([benchmarks.md](benchmarks.md)) |
| `make gui` | Builds `bin/gosftpd-gui`, to run as `bin/gosftpd-gui --gosftpd bin/gosftpd`; its first build takes minutes |
| `make gui-packages` | The desktop app's deb, rpm and Arch packages, built in containers as a release builds them; about half an hour cold |
| `make gui-macos` | The desktop app for macOS in a `.dmg`, on macOS |
| `make clean` | Removes `bin/`, `dist/`, `out/` and `coverage/` |

`make` alone runs `lint`, `test` and `build`.

## Tests

### Unit tests

`go test ./...` runs in a few minutes. The tests start real servers in the
process, on loopback, and some log in with OpenSSH's `sftp`; those skip when
it is not installed. They pass on Linux, macOS and Windows, where those that
need a nil pointer skip
([ADR 0016](adr/0016-contain-panics.md#what-still-ends-the-server)); the
tests of `internal/sandbox` apply Landlock where the kernel has it.

Golden files are rewritten with `-update`, given after `-args`:

```sh
go test ./internal/cli/ -args -update   # the command tree, user add's output
go test ./internal/obs/ -args -update   # the metrics output
```

Read the diff before committing it: `cli-surface.golden` is the command
line that [compatibility.md](compatibility.md) promises.

### Fuzzing

Each fuzz target runs for a minute in CI on every change and for ten
minutes each night (`fuzz.yml`, ROADMAP §8.3). To run one:

```sh
go test -run='^$' -fuzz='^FuzzResolve$' -fuzztime=5m ./internal/vfs
```

An input that fails goes into `testdata/fuzz/NAME/` of its package, with the
fix, as a regression case.

### Panics

A panic may end one session, connection, reload or background task, but
never the server ([ADR 0016](adr/0016-contain-panics.md)). `make faults`
checks that for all of the code, on Linux. It compiles gosftpd with a
possible panic in front of every statement. While a server gets all kinds of
requests from three users, or a reload that replaces nearly everything, one of
these places panics. Everything has to work as before then, with nothing left
behind. That is done for each place that the requests or the reload reach.

`faults.yml` runs it each night, and on a pull request that changes the
check itself. When it fails for a function you have changed:

- `make faults FAULTS='vfs\.Table'` tries only the functions that match, and
  `out/faults/` has the server's log for every place.
- Usually something has to be deferred, before the statements that may panic:
  what recovers, or what gives back a lock, a file or a count.
- Some places have to stay, such as those before the `defer` that recovers.
  `accepted` in `test/faults/accepted_test.go` lists them by function, with
  the reason. Nothing there may be able to panic by itself.

### Interop

`test/interop/run.sh` (`make interop`) builds gosftpd without cgo, as a
release does, and runs OpenSSH's `sftp`, `scp` and `ssh` against it: the
cases are in [interop.md](interop.md). paramiko, rclone, lftp, PuTTY,
HAProxy and nginx are tested when installed; `REQUIRE_CLIENTS=1` makes a
missing one a failure, and `REQUIRE_LANDLOCK=1` a kernel without Landlock.
`KEEP_WORK=1` keeps its files.

### More test scripts

| Script | What it tests | Where it runs |
|---|---|---|
| `test/coverage.sh` | The coverage floors of ROADMAP §8.5, from the unit tests and the interop run together | CI |
| `test/ssh-audit.sh` | The algorithms a server offers, with ssh-audit | CI, or locally with ssh-audit |
| `test/docker/run.sh`, `test/docker/atmoz.sh` | The container image: the commands of [install.md](install.md), and atmoz/sftp's examples | CI; locally with the image loaded (never pulled), as a user who is not root with passwordless sudo |
| `test/packages/run.sh` | The deb, rpm and Arch packages under systemd: install, reload, upgrade, removal | CI; it installs into the machine it runs on, so elsewhere only with `GOSFTPD_PACKAGES_TEST=1` on a throwaway machine, or through `test/packages/container.sh` in a privileged container. Both need the packages of a snapshot release |
| `test/packages/gui-containers.sh` | The desktop app's packages, each installed and started on a fresh system of its kind | CI's `gui-packages` job; locally with Docker, after `make gui-packages` |
| `test/systemd/run.sh` | The packaged unit under the host's systemd: Landlock, reloads, hooks, capabilities | CI; elsewhere only with `GOSFTPD_SYSTEMD_TEST=1` on a throwaway machine, since it changes the system |
| `test/systemd/lint.sh` | The unit, the sysusers and tmpfiles files, and the units shown in `docs/`, without a running systemd | CI's `lint` job; locally with systemd's tools, as root or with sudo |
| `test/gui/e2e.py` | The desktop app on Linux through its accessibility tree, sharing a folder and receiving a file | CI's `gui` job |
| `test/bench/run.sh` | The benchmarks | Locally, or the Bench workflow |

One of the desktop app's Go tests, `TestFoldersAtRandom` in
`gui/internal/qtui`, moves, closes and replaces a shared folder in a random
order, the same one each time, and compares what the window says with what
people get. After a change of what the window tells of folders, try more and
other orders, in `gui/`:

```sh
GUI_RANDOM_LOOKS=100 GUI_RANDOM_SEED=2 go test -count=1 -run '^TestFoldersAtRandom$' ./internal/qtui
```

The Go tests in `test/docs` check parts of the documentation against the
code:

- the first steps of the README and of [quickstart.md](quickstart.md),
  followed like a new user: the pages' own commands, in their order, in an
  empty home directory with an SSH key (`TestFirstSteps`; it needs
  OpenSSH's `sftp`, and is skipped as root and on Windows);
- every link between the pages, and the heading it names;
- that every page and picture has a row in
  [docs-checklist.md](docs-checklist.md);
- the command blocks of [install.md](install.md) that the image and package
  tests and the release workflows run (`test/docs/run-block.sh`), that the
  copies of its Docker commands are the same, that the examples name one
  version, and that the Compose examples are valid;
- [compatibility.md](compatibility.md), and the tests that
  [security/self-assessment.md](security/self-assessment.md) names;
- the package table of [architecture.md](architecture.md) (names and
  imports), and in this document the make targets and the CI jobs (names,
  not descriptions);
- that CI and the nightly fuzzing list every fuzz target.

`test/release` tests the scripts and the workflows of a release, and that
[release-checklist.md](release-checklist.md) names every pinned version it
looks for.

## CI

`ci.yml` runs on every pull request and on `main`. `ci-ok` is the only
required check.

| Job | What it checks |
|---|---|
| `lint` | gofmt, `go vet`, `go mod tidy`, golangci-lint, actionlint, a FreeBSD cross-build, the systemd files |
| `test` | The unit tests on Linux (amd64 and arm64), macOS (Intel) and Windows, with Go 1.26 and 1.27; with the race detector except on Windows; the sandbox tests without cgo; a reload during a 1 GiB upload |
| `min-go` | The build with the Go version `go.mod` names, the oldest it allows |
| `interop` | `test/interop/run.sh`, with OpenSSH 9.6p1 and 10.6p1 |
| `systemd` | `test/systemd/run.sh` |
| `coverage` | `test/coverage.sh` |
| `ssh-audit` | `test/ssh-audit.sh` |
| `fuzz-smoke` | Each fuzz target for a minute |
| `goreleaser-check` | A snapshot release: the archives, packages, SBOMs and images it makes, and their size limits |
| `reproducible` | Two cold builds of the commit give the same files |
| `docker` | The image on amd64 and arm64 (`test/docker`) |
| `packages` | The packages (`test/packages`) |
| `vuln` | govulncheck |
| `gui` | The desktop app's module: `go mod tidy`, `go vet`, golangci-lint, the tests, the end-to-end test, govulncheck |
| `gui-changes` | Whether the four jobs below run: on `main`, and when a change touches the app, its package tests, its packaging, `internal/version`, the Makefile, `ci.yml`, the app's release scripts, or a `go.mod` or `go.sum` of gosftpd or the tools |
| `gui-packages-build` | The desktop app's Linux packages, built twice from two checkouts |
| `gui-packages` | The two builds give the same packages; each is installed on a fresh system of its kind |
| `gui-macos` | The macOS app, built and checked |
| `gui-release-checks` | The release's checks of the app's files, on this run's |
| `ci-ok` | That every job above passed or was skipped |

On a busy day GitHub has no macOS runner for hours, and cancels each job that
has waited for one for some 15 minutes: `test (macos-15-intel, …)` or
`gui-macos` is "cancelled" and `ci-ok` red, although nothing failed. There is
nothing to do: when no other job failed, `no-runner.yml` runs them again,
until they get a runner or, after two to three days, it gives up.

The other workflows:

| Workflow | When | What |
|---|---|---|
| `fuzz.yml` | Nightly | Each fuzz target for ten minutes; a failure opens an issue |
| `faults.yml` | Nightly | `make faults` ([above](#panics)); a failure opens an issue |
| `vuln.yml` | Weekly | govulncheck of the latest release's code, with the Go version that built it; a finding opens an issue ([what to do then](release-checklist.md#patch-releases)) |
| `gui-macos.yml` | Weekly | The macOS app on an Apple silicon runner, where it can start |
| `no-runner.yml` | When a run of `ci.yml`, `gui-macos.yml` or `release.yml` has failed, and every two hours | Runs the jobs again that got no runner (`.github/scripts/rerun-no-runner.sh`) |
| `scorecard.yml` | Weekly | OpenSSF Scorecard |
| `bench.yml` | On demand | The benchmarks on a GitHub-hosted runner |
| `tag.yml` | On demand | Checks a version and tags `main` with it, which starts the release |
| `release.yml` | Started by `tag.yml` on the tag | Builds, signs and checks the release, as a draft ([release-checklist.md](release-checklist.md)) |
| `verify-release.yml` | On a published release | The verification commands of [install.md](install.md) against it |

## Conventions

- Everything is in English (ADR 0006).
- A change updates the documentation it touches, `CHANGELOG.md`
  (Unreleased) and the log in `TASKS.md`; a decision that others will ask
  about gets an ADR in `docs/adr/`.
- At a milestone, a release candidate or a big feature, the whole
  documentation gets a full update: README, GIFs, screenshots and every
  page, as [docs-checklist.md](docs-checklist.md) describes.
- Each `.go` file starts with `// SPDX-License-Identifier: Apache-2.0`.
- Pull request titles follow Conventional Commits (`feat:`, `fix:`,
  `docs:`, `test:` …), as CONTRIBUTING.md asks.
- A new dependency follows the rules of [DEPENDENCIES.md](DEPENDENCIES.md).
- Errors that reach a client never name a host path; the audit log names
  only virtual paths.
- A panic ends as little as possible (ADR 0016): every goroutine defers
  `obs.Metrics.Contain`, and every lock is released by a `defer` right after
  it is taken (`internal/obs/rules_test.go`). A test that starts a server
  gives it a log from `testutil.NoPanics`, which fails the test on a panic
  that the server survived.
