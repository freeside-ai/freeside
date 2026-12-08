# Run Linux Daemon Tests as Root, and Make Four Mode Tests Hold There

## Bottom Line

Four daemon tests that faulted a path with `os.Chmod` failed every
project-image proof at `main` since 12-05, because the room runs the recipe
as root and root ignores mode bits (#4345). Two now use a fault that fails
for any uid; the two cordon tests now expect what the account can really do
under each uid. No test skips under root, and production code is unchanged.
`daemon CI`'s Linux test matrix now runs as root (the owner's choice,
2026-12-08), so a test that passes only as an ordinary user fails on its own
pull request. The two cordon tests join
the darwin selection, so their ordinary-user case still runs on every pull
request.

## Per-Test Choices

- **`TestRemoveCheckDatabaseDirReportsACopyItCannotRemove`: a path under a
  regular file.** Both `os.RemoveAll` calls in `removeCheckDatabaseDir` fail
  with `ENOTDIR` for any uid, and Go counts only `ENOENT` as not-exist. The
  assertion is unchanged.
- **`TestUndoUpdateRemovesTheCheckpointLastSoAFailedRemovalResumes`: a
  non-empty directory at `latest.backup`.** `os.Remove` refuses it for any
  uid, as #4317's directory fault did for a read. The test now also asserts
  the error names the backup, so a fault that stops taking effect fails the
  test, then puts the file back for the rerun.
- **`TestCreateTargetsProbeOnlyWhereTheAccountCouldWrite` and
  `TestReadTargetsTakeTheHomesEntriesLiterally`: the expectation follows the
  uid.** The suite asks `access(2)` and `open(2)`, which succeed for root
  whatever the mode, so no fixture fault holds for root. An ordinary user's
  mode-0500 cache and mode-0 file stay out of the probe set; root's are in
  it, and nothing else under the cache is. `internal/cordon/probe_test.go`
  already follows the uid the same way.

## Rejected

- **A skip under root.** The cordon tests check the conformance suite's
  control (it probes only places the account itself can reach, so a refused
  probe proves the cordon, not the mode bits), and the other two feed Tier A
  cleanup and restore paths. A skip would disable each check under root, in
  the room where it failed and now in Linux CI.
- **A test-only access seam for the cordon suite.** It would let a fixture
  deny root, but it changes production code, a non-goal of #4345.
- **Extra root jobs in CI.** Running the existing Linux matrix as root adds
  no jobs or wall time; the macOS jobs keep the ordinary-user case.

## Coverage the Pre-existing Root Checks Keep

On a pull request, the macOS job runs only the darwin selection, so a test's
ordinary-user branch that Linux no longer runs is covered on pull requests
only when that selection lists it. Of the existing `os.Geteuid()` checks in
daemon tests, only `internal/export`'s
`TestEmitEvidenceWriteFailureLeavesNoManifest` is in it. These keep their
ordinary-user branch on macOS after merge only (`macos-main`):

- `internal/claudeinference`: `TestCompleteNamesProcessFailures`.
- `internal/cordon`: `TestProbeChecksPassOnlyARefusalTheirTargetAllows`.
- `internal/cordonhost`: `TestCheckInstallReadsTheRealHost`,
  `TestCheckPrivateRefusesAFileAnotherAccountOwns`.
- `internal/daemoncompose`: `TestSweepImageScratchContinuesAfterFailedRemoval`.
- `internal/daemonlock`: `TestRigLeasePreservesAuthoritativeManifestWhenSeedPublishFails`,
  `TestRigLeaseGlobalPublishFailureLeavesTheStateRootRecoverable`.
- `internal/daemonshell`: `TestChooseTailscaleCLI`,
  `TestReadTailscaledIPsRefusesAServerThatIsNotRoot`,
  `TestSocketOwnedByRefusesASocketTheAccountOwns`.
- `internal/engine`: `TestReviewWorkspaceStagingAdversarialEntriesLeftIntact`,
  `TestReviewWorkspaceStagingDeleteFailureIsLoudAndRetainsRecord`.
- `internal/exec/stage`: `TestTerminalSeedCleanupFailureIsReportedNotSwallowed`,
  `TestTerminalSeedCleanupWarnsPerFailingPath`.
- `internal/publish`: `TestStoreBackedJanitorFailsThePassWhenTheJournalCannotBeWritten`,
  `TestSaveAppPreservesOldCredentialsOnFailure`,
  `TestListAppsDoesNotAttributePostPromotionCleanup`,
  `TestDeficientRegistrationRootIsKeystoreWide`.
- `internal/ward`: `TestRecoverCodexReviewAdoptsOnlyRecordedOwnerLease`,
  `TestCodexReviewCredentialStagingFailuresStayRetryable`,
  `TestReadSetupTokenDropsTheTokenWhenItCannotCleanUp`,
  `TestSweepUnnamedExportsContinuesAfterFailedRemoval`,
  `TestVerifyNoStraysWithholdsTheWalkedPathFromAWalkFailure`,
  `TestHandoffTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails`,
  `TestPrepareCodexReviewWorkspaceTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails`.

The reverse also holds: branches that run only as root now run in Linux
CI, in `internal/engine`'s
`TestSnapshotVendorInstructionsRejectsInvalidSourceStates` and in
`internal/macverify`'s room tests, which chown a job directory to a stand-in
slot uid when `os.Getuid()` is 0. Converting these checks or
listing them in the darwin selection is out of scope for #4345.

## Refutation

- **A fault might not hold for root.** Disproved: all four tests pass as
  root in `golang:1.27.4-bookworm` and as an ordinary user on macOS.
- **The new faults might not catch a regression.** Disproved by mutation,
  both as root in the container and as an ordinary user on macOS:
  `removeCheckDatabaseDir` returning nil, and `removeFiles` using
  `os.RemoveAll`, each fail their test. Flipping the uid condition in each
  cordon test fails it under both uids.
- **The CI change might not catch the class.** Disproved by a run of the
  root job before the test fixes, which failed on the four tests (linked
  from the pull request).

Revisit when the room stops running recipes as root, or when the darwin
selection stops being the only macOS coverage on pull requests.
