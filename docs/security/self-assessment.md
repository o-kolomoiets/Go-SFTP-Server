# Security self-assessment

How gosftpd measures up to its own security checklist,
[ROADMAP §7.2](../../ROADMAP.md#72-security-checklist), checked against
the code on 2026-12-15. The controls themselves are described in
[security.md](../security.md); the threats they answer, in the
[threat model](threat-model.md).

## Method

Three reviews, one per part of the checklist (P0, P1, P2 and P3), checked
every claim of every item against the code, not against the documents:

- where the control is enforced;
- which test fails if it stops holding (the test was read, not judged by
  its name; where in doubt, the check was removed in a scratch copy to see
  whether a test noticed);
- whether a request, a configuration or a local user of the host gets
  around it.

Each claim gets one of four results:

| Result | Meaning |
|---|---|
| Met | The code does what the item says, and a test would notice if it stopped. |
| Met differently | A later decision changed the item; the row names it. |
| Partly | Part of the claim holds; the gap is named. |
| Not met | |

Rows marked "fixed" were found by this assessment and fixed with it, each
with a test that fails without the fix. The [findings](#findings) at the
end list what is still open, and what is kept as it is.

Test names below are checked by `test/docs`: each must exist, as must each
file named.

## P0

| Claim | Result | Where | Tested by |
|---|---|---|---|
| `golang.org/x/crypto` ≥ v0.56.0 as a direct dependency, `pkg/sftp`, a current Go | Met: v0.62.0, v1.13.13 and Go 1.26.9 | `go.mod` | |
| govulncheck clean | Met | CI job `vuln` scans the main and tools modules on every change, job `gui` the desktop app's; `vuln.yml` scans the latest release each week | `.github/workflows/ci.yml`, `.github/workflows/vuln.yml` |
| Handshake deadline | Met: one deadline for key exchange and login | `internal/server/server.go` | `TestSilentClientTimesOut` (fails without the deadline) |
| Only `session` channels and the `sftp` subsystem | Met | `internal/server/server.go` | `TestOnlySFTPSubsystem`: exec, shell, another subsystem, `direct-tcpip` |
| `exit-status` | Met | `internal/server/server.go` | `TestExitStatus` (status 0), `TestPanicEndsOnlyItsSession` (status 1) |
| `DiscardRequests` | Met differently ([ADR 0008](../adr/0008-host-key-rotation.md)): every global request is refused except `hostkeys-prove-00@openssh.com` | `internal/server/hostkeys.go` | `TestHostKeyAnnouncement`, `TestHostKeyProofRefused` |
| All file operations through `os.Root` | Met: `renameat2` and `unlinkat` take directory descriptors opened through it and a single name | `internal/vfs` | `TestLexicalEscape`, `TestSymlinkEscape`, `FuzzResolveInRoot`, `TestErrorsDoNotLeakHostPaths` |
| One `resolve()` for all paths, the rename target too | Met. A resume on a name redirected to an upload's copy reuses the name `resolve()` gave the copy; it stays inside the mount | `internal/vfs/session.go` | `TestResolve`, `FuzzResolve`, `TestSymlinkEscape` |
| Symlink and hard link requests get `OP_UNSUPPORTED` | Met | `internal/sftpd/sftpd.go` | `TestSymlinkAndLinkRefused`, `TestErrorsDoNotLeakHostPaths` |
| `hardlink@openssh.com` is not advertised | Met: only `posix-rename@openssh.com`, `statvfs@openssh.com` and `limits@openssh.com` | `internal/sftpd/sftpd.go`, `internal/sftpd/gate.go` | `TestCompatibilityExtensions` (against [compatibility.md](../compatibility.md)) |
| FIFOs and devices are not opened | Met, **fixed**: a FIFO where a request named a directory (a listing, or the parent of a rename, removal or upload) blocked the session; directories are now opened with `O_DIRECTORY` | `internal/vfs/open_unix.go` | `TestFIFONotOpened`, `TestFIFONotOpenedAsDirectory` |
| Errors mapped without host paths | Met, **fixed**: a failed close of a download or a listing sent its error text, which names the host path | `internal/sftpd/errors.go` | `TestToStatus`, `TestErrorsDoNotLeakHostPaths`, `TestCloseErrorsHideHostPaths` |
| nil check of `r.Attributes()` | Met | `internal/sftpd/sftpd.go` | `TestSetstat` (attributes cut short) |
| Identity only through `Permissions` | Met: only the authentication callbacks read the name the client sent, to check or record it; a forbidigo rule in `.golangci.yml` fails any other `User()` call on an x/crypto/ssh type or on a type of the server package (which could embed one) | `internal/server/server.go`, `internal/auth/auth.go` | `TestUserNameChange`, `TestPinnedUser`, `TestNoKeyOracle`; the lint rule |
| Allowlist of `authorized_keys` options | Met: every option accepted is enforced; `command=` only as `internal-sftp` or `sftp-server` | `internal/auth/authorized_keys.go` | `TestParseAuthorizedKeys`, `FuzzAuthorizedKeys`, `TestPublicKeyExpired` |
| `MaxAuthTries = 6` | Met: the default, configurable from 1 to 20 | `internal/server/server.go` | `TestMaxAuthTriesKeyOffers`, `TestSecurityDefaults`, `TestServerDefaultsMatch` |
| Crypto policy without SHA-1, CBC and DSA | Met ([§7.6](../../ROADMAP.md#76-crypto-policy)) | `internal/server/crypto.go` | `TestCryptoPolicies`, `TestCryptoPoliciesMatchRoadmap`, `TestServerSigAlgs`, `TestPublicKeyAuthAlgorithms`, CI job `ssh-audit` |
| Host key 0600, refused if more open | Met | `internal/hostkey/hostkey.go` | `TestLoadRejectsOpenPermissions` |
| RSA signs only with SHA-2 | Met. Host, user and CA keys need 2048 bits (host keys: **fixed**, they had no minimum) | `internal/hostkey/hostkey.go` | `TestLoadRSAUsesSHA2`, `TestLoadRefusesSmallRSA`, `TestHostKeyProofRSAAlgorithm` |
| The conflict policy covers OPEN | Met. Opens that continue a file follow `resume` instead: only the user's own unfinished upload ([ADR 0015](../adr/0015-resume-own-uploads.md)) | `internal/vfs/write.go`, `internal/vfs/unfinished.go` | `TestConflictRename`, `TestConflictReject`, `TestConflictOverwrite`, `TestAtomicConflictAtPublish`, `TestResumeOwn` |
| … RENAME | Met differently: the classic RENAME never replaces a file, whatever the policy | `internal/vfs/session.go` | `TestRename` |
| … `posix-rename@openssh.com` | Met | `internal/vfs/session.go` | `TestPosixRenameOverwrite`, `TestVersionMove` |
| EXCL always wins over the policy | Met, **fixed**: with `atomic_uploads`, a name taken while the upload was written went through the policy at close (`overwrite` replaced the other file) | `internal/vfs/write.go`, `internal/vfs/publish.go` | `TestExcl`, `TestAtomicExclAtPublish` |
| `max_open_handles` | Met (per SFTP session) | `internal/sftpd/sftpd.go` | `TestHandleLimit`, `TestTooManyHandles` |
| JSON escaping in the audit log | Met | `internal/audit/audit.go` | `TestEventFormat` |
| Secrets are not logged | Met: passwords reach no logger, webhook URLs are logged as scheme and host | `internal/hooks/webhook.go` | `TestWebhookErrorsWithoutToken`, `TestPasswordsNotLogged` |
| An audit log write error is handled per D20 | Met: fail-closed refuses new connections, uploads and file commands | `internal/audit/audit.go`, `internal/sftpd/sftpd.go` | `TestFailClosed`, `TestFailOpen`, `TestAuditFailClosed`, `TestAuditUnavailable` |
| CI: govulncheck, staticcheck and gosec, `-race` | Met | `.golangci.yml`, `.github/workflows/ci.yml` | |
| `SECURITY.md`, private vulnerability reporting | Met (reporting is enabled) | `SECURITY.md` | |

## P1

| Claim | Result | Where | Tested by |
|---|---|---|---|
| Connection limits: global, per address, before login | Met. An IPv6 client counts per /64; the time connections hold a slot before login without logging in counts toward a ban | `internal/server/limits.go`, `internal/server/server.go` | `TestLimiter`, `TestConnectionLimits`, `TestSilentFlood`, `TestPreauthSlotFreedAtLogin`, `TestProxyAdmission`, `TestHeldSlotsBan`, `TestSlowServerNotCharged`, `TestAuditStallNotCharged`, `TestBanTableHold`, `TestBanTableHoldWide` |
| Ban table bounded by LRU | Met (65 536 sources; the time they held slots too; 4 096 IPv6 /48s, each with at most 4 × `after_failures` failure times) | `internal/auth/ban.go` | `TestBanTable`, `TestBanTableBounded`, `TestBanTableWideBounded`, `TestBanTableWide`, `TestBanTableWideNeedsFourSources`, `TestBans`, `TestPasswordFailuresBan` |
| Idle timeout and keepalive | Met: only SFTP data counts as activity | `internal/server/limits.go` | `TestIdleTimeout`, `TestKeepalive` |
| Passwords only when enabled | Met: public keys only by default; atmoz specs with passwords and `serve --ephemeral` enable them | `internal/config/config.go` | `TestMethods` |
| argon2id `m=19456,t=2,p=1` | Met for new hashes; imported hashes up to 64 MiB and bcrypt are accepted | `internal/auth/password.go` | `TestHashPassword`, `TestParsePasswordHash` |
| Semaphore | Met: one check per `GOMAXPROCS` | `internal/auth/auth.go` | `TestCheckPasswordTakesASlot` |
| Dummy hash, constant time | Met for attempts one after another | `internal/auth/pad.go`, `internal/auth/password.go` | `TestPasswordPadding`, `TestPasswordClasses`, `TestPasswordTiming` (skipped under `-race`; CI runs it without `-race` on Linux and Windows) |
| Certificates: `IsUserAuthority` (GO-2026-5015) | Met differently ([ADR 0007](../adr/0007-user-certificates.md)): `CertChecker.Authenticate` is not used; a CA that nothing trusts is refused before the signature is checked. Whether this user trusts the CA is checked after it, so that an unknown user costs the same | `internal/auth/cert.go` | `TestCertificateChecks`, `FuzzCertificate`, `TestCertificateLogin` |
| … principal is the user | Met differently (ADR 0007): the user's name by default, other principals by configuration; none or an empty one refused | `internal/auth/cert.go` | `TestCertificateChecks`, `TestCertificateZeroConfig` |
| … `force-command` refused | Met differently (ADR 0007): accepted only as `internal-sftp` or `sftp-server`, which change nothing; every other critical option refused | `internal/auth/cert.go` | `TestCertificateChecks`, `TestSFTPOnlyCommand` |
| `max_file_size` | Met: by the end offset of every write and truncation | `internal/vfs/write.go` | `TestMaxFileSize` |
| `min_free_space` | Met, **fixed**: checked when a file is opened for writing, on the filesystem of its directory and of the opened file, and again while the uploads there write: after each MiB they write together, at once for a growth of a MiB or more (against the limit plus the growth), before every write once a check found too little (it was checked only at open, on the mount's root) | `internal/vfs/space.go`, `internal/vfs/write.go` | `TestMinFreeSpace`, `TestMinFreeSpaceWhileWriting`, `TestMinFreeSpaceShared`, `TestMinFreeSpaceSparse`, `TestMinFreeSpaceGrowth`, `TestMinFreeSpaceHugeOffset`, `TestMinFreeSpaceConcurrent`, `TestMinFreeSpaceLowChecksEveryWrite`, `TestMinFreeSpaceRecovers`, `TestMinFreeSpaceLargeGrowthsInTurn`, `TestMinFreeSpaceUnknownKeepsLastCheck`, `TestMinFreeSpaceTruncateAfterRefusal`, `TestMinFreeSpaceTruncOpenCountsFromZero`, `TestMinFreeSpaceOldCheckKeepsCount`, `TestMinFreeSpaceCutsAtRefusal`, `TestMinFreeSpaceCutAfterTruncate`, `TestMinFreeSpaceResumeCut`, `TestMinFreeSpaceChecksOpenedFile`, `TestMinFreeSpaceBindMountedFile` (Linux, as root in a mount namespace) |
| Atomic uploads | Met | `internal/vfs/publish.go` | `TestAtomicUpload`, `TestAtomicUploadAborted`, `TestAtomicResumeRefused` |
| Janitor | Met, **fixed**: it removed the temporary file of an upload still open after 24 hours without a write | `internal/vfs/publish.go` | `TestCleanTemp`, `TestCleanTempKeepsOpenUploads` |
| Fuzzing of parsers and `resolve()` | Met: 11 targets, 10 minutes each nightly (`fuzz.yml`) and 60 seconds each in CI (`fuzz-smoke`) | `.github/workflows/fuzz.yml` | `FuzzResolve`, `FuzzResolveInRoot`, `FuzzConflictName`, `FuzzParseConfig`, `FuzzAtmozSpec`, `FuzzAuthorizedKeys`, `FuzzCertificate`, `FuzzProxyHeader`, `FuzzHostKeyProof`, `FuzzRequestServer`, `FuzzFolderName` (the desktop app); `TestFuzzMatrices` checks that both workflows list every target |
| Isolation suite on Windows | Not met; Windows builds are not released | `.goreleaser.yaml` | |
| systemd sandbox (§9.4) | Met: the shipped unit has every directive of §9.4 | `packaging/systemd/gosftpd.service` | `TestPackagingAgrees`, `test/systemd/lint.sh`, `test/systemd/run.sh` |
| `serve` refuses uid 0 without `--allow-root` | Met | `internal/cli/serve.go` | `TestCheckRoot`, `TestServeRefusesRoot` (uid 0 injected, so it runs as any user) |
| Scorecard, actions pinned by SHA | Met: 8.0 on 2026-12-14; every `uses:` is pinned by commit | `.github/workflows/scorecard.yml` | |
| Unit test of the `modern` and `compat` profiles | Met | `internal/server/crypto.go` | `TestCryptoPolicies` |

## P2

| Claim | Result | Where | Tested by |
|---|---|---|---|
| Landlock on Linux | Met ([ADR 0011](../adr/0011-proxy-systemd-landlock.md)): applied after start-up, ABI 2 or newer; `required` fails without it; `off` is logged | `internal/sandbox` | `TestLandlockServe`, `TestApply`, `TestProbeUnderSeccomp`, `TestStartOff`, `test/systemd/run.sh` |
| Host certificates | Met: checked as OpenSSH checks them, offered only while valid | `internal/hostkey/cert.go` | `TestParseCertificate`, `TestHostCertificate` |
| Key rotation | Met (ADR 0008): crash-safe steps; a retired key is no longer served | `internal/hostkey/rotate.go` | `TestRotation`, `TestRotationCrash`, `TestServeHostKeyRotation` |
| Signed releases, SBOM, provenance | Met: `checksums.txt` and, since v0.6.0, `digests.txt` signed with cosign; an SBOM for each archive, for the desktop app's packages and `.dmg`, and for the image; SLSA provenance in `*.intoto.jsonl`; the image signed and attested; all verified before and after publishing | `.goreleaser.yaml`, `.github/workflows/release.yml` | `.github/workflows/verify-release.yml` |
| PROXY protocol only from `trusted_proxies` | Met ([ADR 0011](../adr/0011-proxy-systemd-landlock.md), [configuration.md](../configuration.md#behind-a-load-balancer)): a header from any other peer ends the connection; a trusted peer must send one | `internal/server/proxy.go` | `TestProxyHeaderFromUntrustedPeer`, `TestProxyAdmission`, `TestReadProxyHeader`, `TestProxyHandshakeDeadline`, `FuzzProxyHeader` |
| `fs.protected_hardlinks=1`, `fs.protected_symlinks=1` recommended | Met, **fixed** in the documents: [hardening.md](hardening.md#filesystem) and [security.md](../security.md#limits-of-the-protection) | | |

## P3 (after 1.0)

None of these exists yet, as planned: MFA, a FIPS build, refusing files
with more than one link, an external audit or OSS-Fuzz. Of KRLs, the text
form of a revocation list is supported; a binary KRL is refused.

## Findings

Fixed with this assessment:

1. **A FIFO named as a directory blocked the session** (medium). Its
   connection kept its slot, and a stop waited for it. Needs a FIFO in a
   mount, which only a local user of the host can create.
2. **Closing a download or a listing could send the host path** (low), on
   an I/O error such as from a network filesystem.
3. **EXCL was lost with `atomic_uploads`** (low to medium): under
   `overwrite` an exclusive create could replace a file another client had
   just created.
4. **The janitor removed the temporary file of an upload still open** (low)
   after 24 hours without a write.
5. **Documents**: `min_free_space` was said to keep room for the audit log;
   the recipe for a compromised host key ended in a reload, which keeps the
   running keys when the new one cannot be loaded (now: restart); the
   `fs.protected_hardlinks` recommendation was missing.

Fixed since:

1. **`min_free_space` did not stop an upload already open** (medium). One
   user could fill the filesystem; with the audit log on it and
   `on_error = "fail-closed"`, that stopped service for everyone. It is
   now checked again while uploads write; all of them together take about
   a MiB below the limit.
2. **Host keys had no minimum RSA size** (low); they now need 2048 bits,
   as user and CA keys.
3. **`landlock = "off"` wrote no line to the operational log** (low); only
   the audit log's `server.start` said it.
4. **Four sources filled the slots before login** (medium, availability):
   with the defaults, 64 slots and 16 per address, four addresses or four
   IPv6 /64s held them all, again every `handshake_timeout`. The time
   connections hold a slot before login without logging in now counts
   toward a ban, a failure per `handshake_timeout`, at most one per
   connection, less the time the server spends on them itself; so a source
   holding 16 slots is banned after one round, also when its connections
   leave just before the timeout or end it with a PROXY protocol header.
   The wait for a password hashing slot is the server's time: a source
   waiting behind others' hashes holds its slots longer, but pays a
   failure for each password. Many addresses still can, as each is banned
   only after ten such failures: rate-limit new connections in the firewall
   ([hardening.md](hardening.md#checklist)).
5. **Bans counted only an IPv6 /64** (low to medium): a client with a /48
   moved to another /64 and was never banned. The /48 is now banned too,
   after 4 × `after_failures` failures from at least four of its /64s,
   with the time held before login summed over the /48 as well; a client
   with many /48s is left to the firewall and the CPU limit of
   password checks. Clients sharing a /48 can ban one another, as behind
   one NAT address.
   Behind a local relay without PROXY protocol every client is loopback,
   which is exempt by default.
6. **Two checks no test would miss** (low). Where a connection's identity
   comes from: the two sources agree, so no test could tell them apart; a
   forbidigo rule in `.golangci.yml` now fails a `User()` call on an
   x/crypto/ssh type, or on a type of the server package that could embed
   one, outside the seven places in the authentication callbacks that
   check or record the name, each marked. The root refusal of `serve`,
   tested only as root: `TestServeRefusesRoot` gives serve uid 0, so it
   runs as any user, and checks that a refused start leaves every
   directory it could write to as it was.
7. **`digests.txt` of a release was not signed** (low): `cosign verify` and
   `gh attestation verify` of the image held the digest it names to the
   release's identity. From v0.6.0 the release signs it as it signs
   `checksums.txt`, as `digests.txt.sigstore.json`, and the documented
   verification checks it.
8. **A resume could append to another user's file** in a shared mount, also
   under `on_conflict = "reject"` (low, was documented as D6). By default
   users now continue only their own unfinished uploads
   ([ADR 0015](../adr/0015-resume-own-uploads.md)); `resume =
   "append-only"` keeps the old behaviour for mounts that need it.
9. **A panic in an SFTP session ended the process** (medium): only a
   connection's own goroutine recovered, and the packaged unit did not
   restart a server that had crashed. A panic now ends only its
   session or connection, and the unit restarts gosftpd after a crash that
   nothing can recover from ([ADR 0016](../adr/0016-contain-panics.md)).

Kept as they are, and documented:

1. **The janitor skips mounts that are read-only now or gone** (low):
   their leftovers stay. It leaves `read_only` mounts alone (under
   Landlock, one read-only since start has no right to remove files
   there), and a mount taken out of the configuration is not known.
   [operations.md](../operations.md#stop-restart-and-interrupted-uploads)
   and [configuration.md](../configuration.md) say so, with the command
   that removes them.

Beyond §7.2, the roadmap asks before v1.0 for an OpenSSF Scorecard of at
least 7 (8.0 now; its Signed-Releases check is at 6 until two more releases
with provenance), the OpenSSF Best Practices badge and GitHub's immutable
releases, both for the owner to set up, and, if possible, an external review.
