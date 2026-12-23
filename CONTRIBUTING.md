# Contributing

Thanks for your interest in gosftpd. The project is in alpha (0.x); please
read [ROADMAP.md](ROADMAP.md) and the [non-goals](docs/adr/0002-non-goals.md)
before proposing larger changes, and open an issue first to discuss them.

## Development setup

You need Go 1.26.9 or newer and
[golangci-lint](https://golangci-lint.run/welcome/install/) v2.14 as a
binary (its docs advise against `go install`); `make lint test` is what a
pull request needs to pass locally. Both include the desktop app in `gui/`,
which needs cgo and Qt 6's development files (`qt6-base-dev` on Debian and
Ubuntu). Without them, `go vet ./...`, `golangci-lint run ./...` and `go test
./...` check everything else, and CI checks the app.
[docs/development.md](docs/development.md) has the rest: the tools, every
make target, the tests and what CI runs.
[docs/architecture.md](docs/architecture.md) explains how the code is
organized.

## Pull requests

- Every bug fix comes with a regression test.
- Packages live under `internal/` (the app's under `gui/internal/`), the
  programs under `cmd/` and `gui/cmd/`; there is no public Go API before 1.0.
- Each `.go` file starts with `// SPDX-License-Identifier: Apache-2.0`.
- Commit messages and PR titles follow
  [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/)
  (`feat:`, `fix:`, `docs:`, `ci:`, `chore(deps):` …).
- Everything is written in English: code, comments, tests, documentation,
  commit messages, issues and pull requests
  ([ADR 0006](docs/adr/0006-english.md)).
- Sign off your commits (`git commit -s`) to certify the
  [Developer Certificate of Origin](https://developercertificate.org/).
- Update the documentation the change touches and the `Unreleased` section of
  [CHANGELOG.md](CHANGELOG.md). A new page also gets a row in
  [docs/docs-checklist.md](docs/docs-checklist.md).
- CI must be green: `ci-ok` passes only when every job of `ci.yml` passed or
  was skipped ([what they check](docs/development.md#ci)).
