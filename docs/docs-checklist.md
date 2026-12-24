# Documentation checklist

The documentation moves with the program, in two ways:

- **With every change:** the pull request that changes what a user sees
  also changes the page that explains it, the example configuration and
  `CHANGELOG.md` (Unreleased). See [Conventions](development.md#conventions).
- **A full update, at the milestones below:** someone reads every page
  and the README as a new user would, runs what they show, and records the
  GIFs and screenshots again. Small pull requests keep each page correct;
  only a full update keeps the whole readable, complete and current.

A weekly task outside this repository asks whether a full update is due. It
can also be started by hand at any time: work through this page.

## When a full update is due

Last full update: `10a3745`, 2026-12-24, for v0.6.0.

One of these since that commit is enough:

1. **A release is near:** the first release candidate of a version is
   published. The full update is merged before the stable version is
   tagged.
2. **A milestone is done:** its row in the summary of
   [TASKS.md](../TASKS.md) turned ✅.
3. **A big feature landed:** a new command, a new section of the
   configuration, a new screen of the desktop app, a new platform or a new
   way to install.
4. **Small changes added up:** five or more new entries under Added,
   Changed, Deprecated or Removed in `CHANGELOG.md` that a user notices.
5. **A picture is wrong:** a GIF, a screenshot or a pasted transcript
   shows something the program no longer prints or draws.

Refactoring, tests, CI and dependency updates do not count. Neither does a
full update that is already open as a pull request: finish that one.

To see what changed since the last one:

```sh
BASE=10a3745   # the commit above
git fetch origin main
git log --first-parent --oneline "$BASE..origin/main"
git diff "$BASE" origin/main -- CHANGELOG.md
git diff --stat "$BASE" origin/main -- internal/cli internal/config gui packaging
```

## The full update

Work on one branch and open one pull request, `docs: full update for …`.

### 1. List what is new

From the commands above, write down each thing a user can now do, must do
differently or can no longer do. Every entry of the list ends on a page:
where it is explained, and for the few that matter most to someone who has
never heard of gosftpd, in the README as well. The list goes into the pull
request's description, each entry with its page.

### 2. The README

The README is for someone who decides in a minute whether to try gosftpd.

- **The top:** the first paragraphs still say what gosftpd is, for whom,
  and why; the strongest new feature is there if it changes the answer.
- **Try it in one minute:** every command, run as written on a clean
  system; the pasted output is what they print.
- **Why gosftpd, Files from strangers, A partner inbox:** what gosftpd now
  does is named; each protection it claims is in
  [security.md](security.md).
- **From your desktop, A throwaway server:** the systems the app is
  packaged for, what its window can do, and the sample output.
- **Proof, not promises:** each number (coverage, checks, tests,
  benchmarks) measured again, with the version it belongs to.
- **How it compares, Client compatibility:** the other programs' rows
  checked against their current versions, in their documentation or source,
  and the versions compared named below the table; clients as in
  [interop.md](interop.md).
- **Install, Released and on its way, Roadmap:** what is released, what is
  only on `main`, and what comes next, as `TASKS.md` and the Releases page
  have it. The README does not promise a version that is not published:
  the version numbers move with the release, in step 13 of the
  [release checklist](release-checklist.md#after).
- **Documentation:** the list links every page a user needs.

### 3. Pictures

Record a picture again when what it shows changed, or when it was made
with a version older than the last stable release. Never edit or stage
one. After a new recording, its alt text describes the new picture, and
the text around it names the right version. Record on a machine that is
otherwise idle and does not run Docker: the app shows every address of the
machine, Docker's too.

| Picture | Shows | Made with |
|---|---|---|
| `docs/assets/demo.gif` | README: a server and a client in a terminal | `docs/assets/record-demo.py` and `agg`, with the release's binary |
| `docs/assets/gui-demo.gif` | README: the desktop app and a partner's upload | `docs/assets/record-gui-demo.py`, with the release's installed package |
| `docs/assets/gui-share.png` | gui.md: before sharing | `test/gui/e2e.py --screenshots`, with the same package |
| `docs/assets/gui-sharing.png` | gui.md: while sharing | `test/gui/e2e.py --screenshots`, with the same package |
| `docs/assets/gui-activity.png` | gui.md: the activity | `test/gui/e2e.py --screenshots`, with the same package |

A big feature that is easier to see than to describe gets a picture of its
own, with a script that makes it again, and a row here.

### 4. Every page

Read each page from top to bottom, run its commands with the release's
binary as an ordinary user, and compare it with its source. Where the page
is right and the program is not, the program is fixed, in a pull request
of its own, before the stable version.

| Page | Compare with |
|---|---|
| `docs/quickstart.md` | A clean system: from nothing to a first upload |
| `docs/install.md` | The assets of the last release; the packages of `packaging/`; the blocks that CI runs |
| `docs/gui.md` | The app itself, screen by screen, on each system it ships for |
| `docs/configuration.md` | `gosftpd config example --full` and `internal/config`: every key, its default, and an example of the new ones |
| `docs/operations.md` | Reload, stop, backups, upgrades: what the last version changed for someone who upgrades |
| `docs/audit-log.md` | The events and fields of `internal/audit` |
| `docs/metrics.md` | What `/metrics` and the health checks answer |
| `docs/hooks.md` | The events, variables and signatures of `internal/hooks` |
| `docs/security.md` | What is protected and what is not, with the limits stated as openly as the protection |
| `docs/security/threat-model.md` | New surface: a listener, a file format, a program that is run |
| `docs/security/hardening.md` | The current defaults: advice that became a default goes |
| `docs/security/self-assessment.md` | The findings fixed and found since |
| `docs/compatibility.md` | Every new command, flag, key, metric and path: promised or not |
| `docs/interop.md` | The clients and versions that the `interop` CI job runs, and what users reported |
| `docs/benchmarks.md` | A new run after a change to the transfer path |
| `docs/migrate-from-atmoz.md` | The image, run with atmoz/sftp's own examples |
| `docs/recipes/retention.md` | The commands, run |
| `docs/recipes/volume-encryption.md` | The commands, run |
| `docs/examples/compose.yaml` | The Compose block of install.md |
| `docs/architecture.md` | The packages, and the way of a connection and a request through them |
| `docs/development.md` | The make targets, CI jobs and tools |
| `docs/DEPENDENCIES.md` | `go.mod` and `gui/go.mod` |
| `docs/release-checklist.md` | How the last release really went |
| `docs/docs-checklist.md` | How this update really went |
| `CHANGELOG.md` | Unreleased: each entry says what changed for the user; nothing is "for now" or "coming" that has arrived |
| `SECURITY.md`, `CONTRIBUTING.md` | The supported versions; the commands |
| `gosftpd help` and the man pages | The same words as the pages use |

On every page: no feature described as coming that is there, no limit that
is gone, the same name for the same thing everywhere, links that lead
somewhere, and the most common task first. Dates in examples (`expires`, in
the pages, `gosftpd config example --full` and `--help`) are a year ahead:
someone copies them long after.

### 5. Check it

- `go test ./test/docs/ ./test/release/` passes, as a user other than root.
  It compares part of the pages with the code and follows the first steps of
  the README and the quickstart; the rest is what this checklist is for.
- Someone who did not write the text (another person, or an agent given
  only the pages, not the repository) follows the quickstart, and the page
  of each big new feature, on a clean system, as the person who shares and
  as the one who connects. Whatever they had to guess is a mistake on the
  page.
- The README is read once more on GitHub, in the light and the dark theme
  and on a phone: the pictures load, the tables fit.

### 6. Finish

Set the commit, the date and the version under
[When a full update is due](#when-a-full-update-is-due), here and in its
`BASE=`, to the last commit of `main` that the update covers. Add a line to
the log in `TASKS.md`, and write down there what was left out and why.
