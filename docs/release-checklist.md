# Release checklist

Releases are made from `main` by workflows
([ADR 0012](adr/0012-distribution.md)): **Tag release** tags the version
and starts **Release**, which builds, signs and verifies a draft release;
the owner checks the draft and publishes it, and publishing starts **Verify
release**. Version numbers follow SemVer; while the configuration schema is
still settling they are `0.y.z`, and a minor release may break the
configuration only with a **BREAKING:** entry and a migration note in the
CHANGELOG. A pre-release is `X.Y.Z-alpha.N`, `-beta.N` or `-rc.N`.

## Before

1. All work for the release is merged and the `ci-ok` check is green on
   `main`: it needs every CI job, among them both interop jobs (OpenSSH
   9.6 with paramiko, rclone and lftp; OpenSSH 10.6), the `systemd` job
   (the packaged unit under systemd), `goreleaser-check`, `reproducible`,
   `packages` and `docker`. **Tag release** refuses a commit whose `ci-ok`
   did not pass. The nightly **Fuzz** workflow is green on the commit to
   tag, and no `fuzz: ... failed` issue is open; if the commit is newer
   than the last nightly run, start the workflow by hand (**Actions → Fuzz
   → Run workflow**) and wait for it.
2. The manual client checklists in [interop.md](interop.md): WinSCP,
   FileZilla and Cyberduck. Optional for a 0.x release; required for
   `v1.0.0` and its release candidates (ROADMAP M6), with the results
   recorded in interop.md.
3. `CHANGELOG.md`: for a release, move the `Unreleased` entries into
   `## [X.Y.Z] - YYYY-MM-DD`, keep an empty `Unreleased`, and update the
   comparison links at the bottom. A pre-release without a section of its
   own takes the `Unreleased` entries as its notes, which must not be
   empty then. Merge the change through a pull request: the draft's notes
   are that section, as `.github/scripts/release-notes.sh` extracts it.
   A stable version also needs its full documentation update merged
   ([docs-checklist.md](docs-checklist.md)); the first release candidate
   makes it due.
4. Locally on the merged `main`, with GoReleaser v2.20.7 (the version
   `release.yml` names), syft and a Docker daemon with buildx:

   ```sh
   make lint test interop vuln   # needs Qt 6 for gui/, see development.md
   goreleaser check
   goreleaser release --snapshot --clean --skip=sign   # dist/, and both images in Docker
   ```

   A snapshot skips publishing, and with it the signatures of the images,
   but not the signature of `checksums.txt`, which needs the release's
   OIDC token: `--skip=sign` leaves it out. Without syft or Docker, pass
   `--skip=sign,sbom,docker`. Delete `dist/` and the two images
   afterwards.
5. The versions that Dependabot does not update are current, and the same
   in every file that names them:

   | Tool | Where |
   |---|---|
   | GoReleaser | `version:` of the GoReleaser steps in `release.yml` and `ci.yml` |
   | cosign | `cosign-release:` in `release.yml` and `verify-release.yml` |
   | syft | `syft-version:` in `release.yml` and `ci.yml` |
   | BuildKit | `image=moby/buildkit:VERSION@sha256:DIGEST` in the `driver-opts:` of `release.yml` and `ci.yml` |
   | SBOM scanner | `generator=docker.io/docker/buildkit-syft-scanner:VERSION@sha256:DIGEST` in the `flags` of `dockers_v2` in `.goreleaser.yaml`, and its copy in ADR 0012 |
   | The desktop app's Linux packages | `packaging/gui/build.sh` (ADR 0013): the build images `library/debian`, `library/fedora` and `rockylinux/rockylinux` by digest; `DEBIAN_SNAPSHOT` `20261119T000000Z` and `DEBIAN_QT` `6.4.2+dfsg-10` (Debian 12's Qt as of that snapshot); `FEDORA_RELEASE` `44` and its Qt, `FEDORA_QT` `6.10.2-2.fc44`; `ROCKY_RELEASE` `9.8` (Rocky 9.9 shipped in November 2026, but the vault, which keeps old releases, has no copy of it yet) and its toolchain: `EL9_GCC` `11.5.0-14.el9`, `EL9_BINUTILS` `2.35.2-72.el9`, `EL9_KERNEL_HEADERS` `5.14.0-687.10.1.el9_8.0.1`; `EPEL_QT` `6.10.3-1.el9` with the digests of its four rpms in `EPEL_QT_SHA256`; `NFPM` `v2.49.2` |
   | The desktop app's `.dmg` | `packaging/gui/macos/build.sh` (ADR 0013): Qt's prebuilt universal qtbase from Qt's online repository, `QT_VERSION` `6.12.1` and `QT_BUILD` `202611180803`, checked against Qt's SHA-1 (`QT_SHA1`) and pinned by `QT_SHA256`, and qtbase's source release of the same version, which the release attaches, pinned by `QT_SRC_SHA256`. Follow Qt's current minor, which may raise the minimum macOS (14.4 for 6.12), and Qt's security advisories by hand |

   Update one in a pull request of its own, with `goreleaser-check` green,
   before the release rather than with it: a new GoReleaser or cosign
   changes how the release is built and verified. Pin BuildKit and the
   SBOM scanner by the digest of their multi-platform index, which `docker
   buildx imagetools inspect IMAGE:VERSION` prints (`moby/buildkit`,
   `docker/buildkit-syft-scanner`). A test (`TestChecklistPins` in
   `test/release`) fails when a workflow, `.goreleaser.yaml`,
   `packaging/gui/build.sh` or `packaging/gui/macos/build.sh` pins
   GoReleaser, cosign, syft, an image by digest, Qt or one of the app
   packages' versions that this table does not name; it does not see the
   other versions the workflows set by hand. After a change to the pins of
   `packaging/gui/build.sh`, run `make gui-packages` and install the packages
   as CI does; after one to those of `packaging/gui/macos/build.sh`, run
   `make gui-macos` on a Mac.

## Tag and build

6. **Actions → Tag release → Run workflow**, on `main`, with the version
   without the `v`: `0.5.0`, or `0.5.0-rc.1`. The run checks that the
   version is higher than every release tag, that CHANGELOG.md has its
   notes and that `ci-ok` passed on the commit the run started on; then it
   creates the annotated tag `vX.Y.Z` on that commit and starts
   **Release** on the tag. Start one release at a time: wait until the
   Release run of the previous one has finished.
7. Wait for the **Release** run on `vX.Y.Z` to go green (half an hour for
   `v0.6.0-rc.3`). Its `generate` job builds the man pages, the completions
   and the license file without credentials. `gui-linux` and `gui-macos` build
   the desktop app's packages and `.dmg`, also without credentials, and
   `gui-check` checks that each carries gosftpd as GoReleaser builds it. The
   `release` job builds and pushes the archives, packages and images, signs
   and attests them, signs `digests.txt` and adds it, its signature and the
   provenance bundle to the draft, and runs the verification of
   [install.md](install.md#verify-a-release) against what it built ("The
   documented verification"). For a stable version its last step then moves
   `latest` to the verified image; a pre-release never does.

   A run that is red only because GitHub had no macOS runner for
   `gui-macos` ("cancelled") goes on by itself (`no-runner.yml`,
   [development.md](development.md#ci)).

   Any other red run leaves a draft and the image tag `vX.Y.Z` at most: fix the
   cause and re-run it (**Re-run failed jobs**), which replaces the draft and
   its image. A re-run builds the tag's own commit, so when the fix needs
   another one, as for `v0.6.0-rc.1`, give the version up ([An abandoned
   draft](#an-abandoned-draft)).

   A stable run that is red only at that last step, because a newer tag
   appeared while it ran, cannot be re-run: publish its draft
   ([Only the latest step failed](#only-the-latest-step-failed)).

## Publish

8. Check the draft on the **Releases** page:
   - its tag and title `vX.Y.Z`, marked as a pre-release for `-alpha`,
     `-beta` and `-rc`;
   - its notes, the CHANGELOG section of step 3;
   - its 34 assets: 6 archives (`linux`, `darwin` and `freebsd`, each
     `amd64` and `arm64`), 6 packages (`.deb`, `.rpm` and `.pkg.tar.zst`,
     each for both), 6 SBOMs (`.sbom.json`), the desktop app's 4 packages
     (`gosftpd-gui…`: a deb, an rpm for Fedora, an rpm for EL 9 and an Arch
     package, all amd64) and its `.dmg`
     (`gosftpd-gui_X.Y.Z_macos_arm64.dmg`) with their 5 SBOMs, qtbase's
     source (`qtbase-everywhere-src-QT.tar.xz`), `checksums.txt`,
     `checksums.txt.sigstore.json`, `digests.txt`,
     `digests.txt.sigstore.json` and `gosftpd_X.Y.Z.intoto.jsonl`;
   - the image `ghcr.io/o-kolomoiets/gosftpd:vX.Y.Z` on the package's page,
     and next to it a version tagged `sha256-<digest of vX.Y.Z>`: GHCR has
     no OCI referrers API, so that version holds the image's cosign
     signature. Keep it as long as the release is published.
9. **Publish release**. Publishing starts **Verify release**, which runs
   the same verification against the published assets and pulls the image
   anonymously, by its digest.
10. Wait for **Verify release** to pass. It fails while the GHCR package
    is private: after the first release with an image, set the package
    `gosftpd` to **Public** in its settings and re-run it (or **Actions →
    Verify release → Run workflow** with the tag).

## After

11. The smoke tests, by hand, of what users get, with Docker, `REPO` a
    checkout of the tag and `export V=X.Y.Z`:
    - the verification, as users run it, with your cosign and gh, in an
      empty directory; it downloads the assets. Then `gosftpd version` of
      the extracted archive prints `vX.Y.Z` and the commit of the tag:

      ```sh
      "$REPO/test/docs/run-block.sh" verify
      tar xzf "gosftpd_${V}_linux_amd64.tar.gz" gosftpd && ./gosftpd version
      ```

    - the deb on Debian 12 and 13 and the rpm on EL9, under systemd, as the
      `packages` CI job runs them (privileged containers, a host with
      cgroup v2):

      ```sh
      mkdir "release-$V"
      (cd "release-$V" && gh release download "v$V" -R o-kolomoiets/Go-SFTP-Server -p "gosftpd_${V}_linux_*" -p checksums.txt &&
        sha256sum --check --ignore-missing checksums.txt)
      EXPECT_LEGACY_DROPIN=1 "$REPO/test/packages/container.sh" debian-12 deb "release-$V" "$V"
      "$REPO/test/packages/container.sh" debian-13 deb "release-$V" "$V"
      "$REPO/test/packages/container.sh" el9 rpm "release-$V" "$V"
      ```

    - the desktop app's four packages, each installed and started under Xvfb
      on a fresh system of its kind, as the `gui-packages` CI job runs them
      (`gosftpd-gui --version` prints the tag):

      ```sh
      mkdir "gui-$V"
      (cd "gui-$V" && gh release download "v$V" -R o-kolomoiets/Go-SFTP-Server -p "gosftpd-gui*" -p checksums.txt &&
        sha256sum --check --ignore-missing checksums.txt)
      "$REPO/test/packages/gui-containers.sh" "gui-$V" "v$V"
      ```

    - the Docker Quickstart of install.md, in an empty directory, until
      the container is `healthy`, and a login:

      ```sh
      "$REPO/test/docs/run-block.sh" quickstart
      until [ "$(docker inspect -f '{{.State.Health.Status}}' gosftpd)" = healthy ]; do sleep 1; done
      sftp -P 2022 alice@localhost
      docker rm -f gosftpd && sudo rm -r gosftpd data state
      ```

    - once per milestone, with its first rc (for M5 `v0.5.0-rc.1`), the
      two checks that ADR 0012's Definition of Done gives to the rc:
      - the Quickstart by hand on a clean Ubuntu 24.04 VM, as a user
        other than root under umask 002, copied from install.md as users
        copy it: the container turns `healthy`, `sftp` logs in, and after
        `docker rm -f gosftpd` and the `docker run` line again, the host
        key fingerprint in `docker logs gosftpd` is the first one;
      - the rebuild of
        [install.md's Rebuild a release](install.md#rebuild-a-release),
        in the directory with the `checksums.txt` that the verification
        above checked: each of the 12 archives and packages prints `OK`.
    - once, with a release candidate of v0.6.0, M5b's Definition of Done
      (ROADMAP.md, M5b) by hand: on a clean Linux desktop and on a clean
      Mac with Apple silicon and macOS 14.4 or later, as someone who never
      used gosftpd, install the app from the rc's assets as
      [docs/gui.md](gui.md#install) says, share a folder with one person
      and receive an upload from OpenSSH `sftp` on another computer, in
      under 5 minutes and without a terminal. On the Mac this includes
      the one-time Open Anyway step: take its screenshots for docs/gui.md
      there, and check the `.dmg` against `checksums.txt` as docs/gui.md
      says. Then quit the app and check that no `gosftpd` runs.

12. `go list -m github.com/o-kolomoiets/go-sftp-server@vX.Y.Z` finds the
    version through the Go module proxy.
13. In `README.md`, replace every mention of the previous release and of the
    next one (`grep -n 'v0\.[0-9]' README.md`): the install commands and the
    quick-start comment, the "Released and on its way" and Roadmap tables,
    what the page says is only on `main` or comes "from" this version, the
    links to the docs at the release tag (`blob/vX.Y.Z/docs/...`), and "to
    hear when vX ships". In the docs, the examples name the version too
    (`V=X.Y.Z`, `gosftpd:vX.Y.Z`): the blocks of install.md, with the
    copies of its Quickstart in README.md and docs/quickstart.md;
    migrate-from-atmoz.md; configuration.md (the GitHub Actions step and
    the container example); and docs/examples/compose.yaml, the file that
    install.md's compose block writes. `TestDocVersions` and
    `TestComposeExample` in `test/docs` fail on one that names another
    version than install.md's Quickstart. With the binary from the
    release archive, capture the banner, the partner-inbox `sftp`
    transcript and its audit event again, and record `docs/assets/demo.gif`
    again with `docs/assets/record-demo.py` and `agg`, as its docstring
    says. When the app's screens changed, record `docs/assets/gui-demo.gif`
    again with `docs/assets/record-gui-demo.py`, and take the screenshots
    of docs/gui.md again with `test/gui/e2e.py --screenshots`, as their
    docstrings say. For a stable version, take out what docs/gui.md says of
    release candidates (`grep -n candidate docs/gui.md`).
14. Update `TASKS.md` (and `ROADMAP.md` if the plan changed).

## When something goes wrong

### A tag whose release did not start

If **Tag release** created the tag but did not start **Release** (its log
ends with a failed `gh workflow run`), re-run that Tag release run: it
finds its own tag on the commit it started on and only starts Release. Or
start Release yourself, on the tag:

```sh
gh workflow run release.yml --ref vX.Y.Z -R o-kolomoiets/Go-SFTP-Server
```

or **Actions → Release → Run workflow** with the tag chosen under **Use
workflow from**. A tag made another way, signed and pushed by the owner or
created by hand, is released the same way; Tag release's checks are then
yours: the version is higher than every release tag (the release guard
stops the run otherwise), CHANGELOG.md has its notes, and `ci-ok` passed on
the tag's commit.

### Only the latest step failed

A stable Release run whose only red step is **latest names the verified
image**, with "vX.Y.Z is not the highest release tag of
o-kolomoiets/Go-SFTP-Server: vA.B.C is", met a tag made while it ran: by
Tag release, whose Release run then waited for this one, or by hand. Its
draft and image are complete: "The documented verification" passed, and
only `latest` did not move. Do not re-run it: the release guard fails
every re-run of this tag, in every job, before anything is built. Check
the draft and publish it (steps 8 to 10). Where `latest` ends up depends
on the newer tag:

- **A stable version:** its own Release run moves `latest` to its image
  once its verification passes. Nothing to do.
- **A pre-release:** `latest` stays on the previous stable release, since
  a pre-release never moves it. Once Verify release has passed, point it
  at this release's verified image, by the digest in its `digests.txt`,
  logged in to `ghcr.io` with a token that may write packages:

  ```sh
  V=X.Y.Z   # this release
  DIGEST=$(gh release download "v$V" -R o-kolomoiets/Go-SFTP-Server -p digests.txt -O - |
    awk -v t="ghcr.io/o-kolomoiets/gosftpd:v$V" '$2 == t { print $1 }')
  docker buildx imagetools create --tag ghcr.io/o-kolomoiets/gosftpd:latest "ghcr.io/o-kolomoiets/gosftpd@sha256:$DIGEST"
  ```

  The next stable release moves it from there.
- **A tag made by mistake**, such as `v5.0.0`: remove it first
  ([A tag made by mistake](#a-tag-made-by-mistake)), then point `latest`
  as for a pre-release.

### An abandoned draft

A version given up after its Release run, red or not, leaves a draft and
image versions in GHCR, which are public once the package is. Delete the
draft on the **Releases** page. If the run moved `latest` (a stable
version whose verification passed), point it back to the image of the
previous stable release first, by the digest in that release's
`digests.txt`, logged in to `ghcr.io` (`docker login ghcr.io`) with a token
that may write packages:

```sh
PREV=X.Y.Z   # the previous stable release
DIGEST=$(gh release download "v$PREV" -R o-kolomoiets/Go-SFTP-Server -p digests.txt -O - |
  awk -v t="ghcr.io/o-kolomoiets/gosftpd:v$PREV" '$2 == t { print $1 }')
docker buildx imagetools create --tag ghcr.io/o-kolomoiets/gosftpd:latest "ghcr.io/o-kolomoiets/gosftpd@sha256:$DIGEST"
```

Then delete the abandoned version's image on the package's page, with the
untagged versions pushed with it and the version tagged
`sha256-<its digest>`, which holds its signature. Deleting a version deletes every tag on
it, which is why `latest` moves first; without a previous stable image,
`latest` goes with it. The tag `vX.Y.Z` stays, protected by the tag
ruleset, so the next version must be higher: the next patch, or the next
pre-release.

### A tag made by mistake

A tag in release format created by mistake, such as `v5.0.0` for `v0.5.0`,
outranks every later version: Tag release refuses any version below it,
and the release guard every other tag. Only the owner can remove it, by
bypassing the `v*` tag ruleset (**Settings → Rules → Rulesets**): delete
the tag (`git push --delete origin v5.0.0`), and the draft and the image
versions its Release run made, as for an abandoned draft. A tag that is
not in release format, such as `vtest`, counts for neither.

## Patch releases

A patch release is due within 7 days when `govulncheck` finds a reachable
vulnerability of a dependency or the Go standard library in the latest
release, or when Qt publishes an advisory that matters for the frameworks in
the macOS app, which govulncheck does not see (ADR 0013). Otherwise fixes
ship with the next planned release; one with updated dependencies and
toolchain ships at least once a month
([compatibility.md](compatibility.md#support)).

`vuln.yml` looks each week, and opens an issue "vulnerabilities: vX.Y.Z" when
it finds one. It scans the source of the tag, with the Go version that built
the release; a finding counts as reachable when govulncheck reports it as
called. By hand, on a checkout of `vX.Y.Z` and with the version that
`go version ./gosftpd` prints for the release's binary:

```sh
GOTOOLCHAIN=go1.27.5 go tool -modfile=tools/go.mod govulncheck ./cmd/gosftpd
```

Then read each advisory: govulncheck knows that the code calls a function,
not whether a client can reach what is wrong with it. When none can be used
against gosftpd, say so in the issue and in the CHANGELOG, and leave the
issue open until the next release brings the update: the check opens no
second one while it is open.

`govulncheck -mode=binary` on the release binary does not answer the
question. The binary is stripped, so it is matched by module only, and
GO-2026-5932 (`golang.org/x/crypto/openpgp`, no fix) is always reported as
affecting the code: a known false positive
([DEPENDENCIES.md](DEPENDENCIES.md#go-2026-5932-and-osv-scannertoml)).
