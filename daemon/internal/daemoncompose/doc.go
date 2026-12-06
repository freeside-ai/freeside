// Package daemoncompose builds and starts a freesided daemon. Start is the
// whole start: it takes the database lock, opens the control socket, the
// listeners, and the store, builds the attention service and usage
// collection, composes one execution lane, runs the startup doctor pass
// and convergences, starts every loop, and publishes readiness. A start
// that fails releases everything it acquired, in reverse order. The lanes
// and phases it composes are:
//
//   - The Claude composition (-driver claude). ComposeClaudeWorkflow builds
//     the Claude driver, its GitHub wiring, the judgment roles and their
//     credentials, the agent selection and its conformance record, and the
//     engine around them. ComposeClaudeLoops builds the loops that
//     composition runs: the durable scheduler and the jobs it arms, the
//     intake and active-resource reconcilers, and the image-upkeep
//     trigger. ClaudeStartupConfig carries what both read from the start
//     options.
//   - The scripted scenario lane (ComposeScenario, -driver scenario).
//   - The walking-skeleton fake lane (ComposeFakeWorkflow and
//     SeedWalkingSkeleton, -driver fake).
//   - The startup storage phases (SeedStartupFixture and
//     MaintainLocalBackups).
//   - ProductionEngine, the one builder that turns a production
//     composition's parts into engine options for both the Claude workflow
//     and the scenario.
//
// Start is the one function here that starts loops; the Compose functions
// build and return. Package main keeps the flags and their translation
// into StartOptions, the control routes, and the CLI commands (preflight,
// deputy, rig, auth, and the rest). It supplies through StartOptions what
// only it has: the readiness environment name, the build version, the
// auth identity label, the fake driver's auto-scripting wrapper (beside
// the kill-recovery checkpoints), and OpenControl, which opens the control
// socket as a ControlSocket that serves main's routes. StartSeams holds the
// test seams; production leaves them unset.
//
// Usage collection runs one collector per harness client. Claude's answers
// from the writer turns' captures, fed by the engine's sink. Antigravity's
// runs `agy usage --json` in the review image, so it is composed only when
// the daemon's reviewer is an unattended CLI-held one; until
// ReviewAuthModes admits cli_held, no production start composes it, and an
// Antigravity pool reports no collector.
//
// The scenario lane runs only under -environment ephemeral, against an
// in-process fake forge; run refuses any other environment before the
// store opens. ScenarioParts carries seven values the scenario does not
// build itself, and Start builds and passes each one: the admission
// floor, the two delivery validators, the export recorder, and the agent
// expiry margin its lineup admits with, from the Tier A claude_driver.go;
// the publication watch registrations, from scheduler.go; and the import
// authority, from internal/admissionauth. Start builds each but the margin
// exactly as the scenario built it there, and passes the Claude
// composition's own margin: the import authority and export recorder are
// bare, not the Claude composition's configured values.
//
// The agent-base bump reads npm's registry document for
// @anthropic-ai/claude-code at its /latest path, which describes the
// release the package's latest dist-tag names.
//
// The host check looks git up on the daemon's PATH alone: launchd's
// default PATH holds /usr/bin, where macOS keeps git once the command line
// tools are installed.
//
// Some exports exist only for package main's tests. Those tests need
// fixtures main owns (the auth adopt command, preflight, run, main's
// configuration, the doctor command, or the seeded template store), so they
// stay in main and
// reach this package through exported names. Main's production code uses
// none of these: ActivateAgentSelection, ActiveResourceReconciler,
// AdapterConformanceLeaser, AgentSelectionGate, AgentSelectionItemPrefix,
// AttendedAdmissionFloor, BindRigRuntimeResources,
// CheckJudgmentRolesAtStartup, CheckWriterRoles,
// ClaudeReviewConfigurationDigest, ComposeHostVerificationExecutor,
// ErrJudgmentCredentialUnavailable, ErrRetiredIdentityOwnsWork,
// ExactBaseFetcher, HeldJudgmentCredential, ImageRepairProject,
// InferenceLedgerItemPrefix, InvocationStallNotice, JudgmentCredentials,
// JudgmentRoleHealth, JudgmentRoleItemPrefix, JudgmentRoleOfCause,
// LedgerHealthSubject, LogEffectiveReviewConfiguration,
// NativeReviewObserver, NewCredentialIntegrityProbe, NewJudgmentRoleHealth,
// ObserveCompositionBaseInputs, PendingImageRepairTask,
// ProductionCredentialIntegrityObservers, PromptPackages,
// ProveSelectedClaudeAdapter, RecordObservedAdapterConformance,
// ReportRoleFailure, RequireManualProjectsFit,
// ResolveReviewSelection, ReviewAdmission, ReviewAdmitter, RoleCausePrefix,
// ShadowReviewConfigurationDigests, ShadowReviewProvider,
// StoreConformanceRecorder, TaskRuntimeCoverageFile, UnprovableTaskStop,
// and WriterLineages, with the exported fields of ActiveResourceReconciler,
// the active-resource reconcile's result, AdapterConformanceLeaser,
// CredentialIntegrityObservers' SetupToken, Daemon (but its embedded
// shell), HeldJudgmentCredential, JudgmentCredentials, JudgmentRoleHealth,
// PromptPackages, the shadow review digests, StartSeams (but Now), and
// StoreConformanceRecorder.
//
// Test helpers that tests on both sides use are copied into both packages,
// identical apart from package qualifiers, so a change to one copy belongs
// in the other. In this
// package's test files they are: active_resource_native_test.go
// (testReviewerLogin, testReviewers, staticReview, execStoreSQL),
// active_resource_test.go (activeResourceTestTime, armActiveTestSchedules,
// engineScheduleID, readActiveItem, exactPull, activePullFacts,
// assertNoActiveCompletion), agent_selection_test.go
// (testObservedClaudeCapabilities, recordTestClaudeAdapterConformance),
// auth_add_test.go (authAddTestToken), auth_usage_test.go (usageManifest,
// seedUsageEnrollment, blockingUsageCollector),
// codex_model_discovery_test.go (codexModelDiscoveryTestImage,
// codexDiscoveredReport), completion_reconcile_test.go (storeRevision),
// external_review_reentry_test.go
// (externalTestMaintainerID, externalTestMaintainerLogin,
// externalTestMaintainer, activateExternalTestProfile,
// externalReentryActivity, externalReentryReconciler, reconcileClean),
// inference_test.go (judgmentFixture), judgment_credential_test.go
// (judgmentSentinelToken, judgmentSecondToken, judgmentTestToken),
// judgment_roles_test.go (judgmentTestSites), model_discovery_test.go
// (modelDiscoveryTestImage, discoveredReport), preflight_test.go
// (mustRoutedReviewProvider), prompt_packages_test.go
// (priorArtifactsTestDirective, promptPackagesFixture),
// readiness_reentry_test.go (reentryTestBase, reentryTestHead,
// reentryTestReviewID, reentryReadyItem, readReentry), rig_test.go
// (rigCommandRoots), scheduler_test.go (schedTestStore,
// schedTestResolvedPolicy, seedCaptureRun, readyBindingAuthority,
// seedReadyBindingAuthority, capturedRunNamed,
// capturedRunWithCriterion, capturedRunAtHead), setup_test.go
// (sharedSetupTestKey, setupTestKey), startup_test.go (testEvidenceTime,
// testRunEvidenceMetadata, lockedBuffer), and submission_egress_test.go
// (submissionEgressCase, submissionEgressCases, withSubmissionEgress,
// checkSubmissionEgressError, assertEgressPolicyAbsent). Main's copies sit
// in the same file names, except main_test.go for startup_test.go.
//
// Facts about the host that the cordon and execution-host code rely on:
// cfprefsd and verification jobs use the per-user temporary and cache
// directories confstr names (DARWIN_USER_TEMP_DIR, DARWIN_USER_CACHE_DIR),
// not HOME or TMPDIR, which a test harness or a shell may replace. A Unix
// socket's path is limited to 104 bytes on macOS, so each forward's local
// socket sits in a short directory of its own. TCP sends bytes that sat in
// either machine's buffers again at most about a minute after a dropped
// path returns, which bounds how long a launch whose connection dropped
// can still reach a lost host's launcher.
//
// Active-resource reconciliation is a process cadence, not a durable
// schedule kind: Run makes an immediate startup pass and then one pass per
// interval. The tip-advance entry point runs inside a pass, so it hands the
// tip off and returns rather than doing upkeep's work. Run logs each failure
// at error severity with a timestamp because this is the GitHub-facing loop
// where a recurring credential or rate-limit failure shows up. It logs a
// pass's reactions refusals before it handles the pass's error, since
// noteReactionsRefusal has already marked them reported, and a pass that
// fails because Run's context was canceled is shutdown, not a failure. Each
// project's run lists the attention items again rather than reading the
// pass's list, because the project's previous run may have outlived that
// pass and written newer versions, and a convergence that read an older
// version would be refused as stale.
//
// CheckWriterImage runs selection with no proved image. A restored proof can
// change which serving image the daemon picks, never whether one serves:
// every image the proved-image rule can pick, the pointer or record-order
// rule can pick too.
//
// A Tailscale-bound daemon also serves the identical API on 127.0.0.1 at the
// same port, so a same-host client always has a path a host VPN cannot drop;
// a twin bind failure is fatal, since the daemon must never be reachable
// only over the Tailscale address. A host that cannot name itself fails the
// start rather than pair devices under an empty name.
//
// The startup doctor pass takes no credential-integrity probe, so it reports
// recorded marks only and starting the daemon starts no observer container;
// scheduled passes run the live probe except while an update drain or an
// execution pause is in force. The probe runs before the doctor's lock,
// because it lasts as long as its observer containers and the unattended
// engine waits on that lock before every dispatch. Project readiness reads
// GitHub only in each project's own loop, so a doctor pass reruns only its
// store-local checks, and a failed doctor check still refreshes readiness. A
// usage reading goes stale once one scheduled doctor pass has been missed
// (twice the doctor interval), the same age the bootstrap's stale_at uses.
//
// Usage collection and model discovery observe and are not supervised
// components: nothing they meet stops the daemon. Attention deliveries are
// supervised, except that a channel that cannot publish leaves the daemon
// without phone notifications rather than stopping it: pairing already
// fails closed on the same check, and the inbox still works. The
// production publication lane runs in its own loop, because one task holds a
// clone, a containerized verification, and GitHub calls for minutes.
//
// Label intake is a polling loop beside the active-resource reconciler. A
// failure for one initiator or occurrence is logged and isolated, never
// fatal to the loop. JudgmentSites is the same list preflight checks, so a
// site added there is checked by preflight too.
//
// Claude startup order matters. The session closer is registered as soon as
// the driver exists, because Reconcile can resume credential-bearing
// sessions before later steps succeed. The daemon's memory reservations are
// recovered before any site reserves, and leftover image scratch is swept
// after builder recovery and before any upkeep pass or rebuild. A review
// role the lineup cannot fill stops startup. Orphaned handoffs get their
// first adoption attempt before the engine loop, a failed stranded-export
// sweep is logged and never stops startup, and operator messages a stopped
// daemon left are settled before the command surface serves. LiftUpdateDrain
// runs just before the ward proof launches and again after the stored-state
// steps. ComposeClaudeLoops builds loops without starting them, and the
// doctor and janitor cadences run on the durable scheduler after their
// direct startup passes. Every repository's image upkeep shares one rebuild
// and its build gate. Cordon paths derive from the state directory, not the
// seed root, because the cordon denies writes under the daemon's root and
// the seed root can sit outside it. The inference ledger allows 20 calls per
// root: it reserves each site's full bound per call, so that is the call
// ceiling at the largest bound (120 seconds). StartupBindings.Agents falls
// back from the Claude lineup to the scenario lineup, and with neither the
// operator hooks answer signet.ErrOperatorSettingUnavailable.
//
// The doctor and janitor keep their obligations in every mode, attended_dev
// included. Startup runs each obligation once directly, so a fresh
// schedule's first fire is one interval out, and an unchanged schedule keeps
// its durable clock across a restart. A failed image-upkeep or
// agent-base-bump fire changed nothing, so it is logged and the next fire
// retries; neither stops the daemon as a doctor or janitor failure does. The
// bump is armed only where its handler is registered, and whether a fire
// opens a task is read at the fire, so a setting change applies without a
// restart.
//
// Image upkeep runs one worker per served repository. All of them share the
// publication lane's project-image rebuild and so take one build gate; a nil
// rebuild (no -base-build-ref) leaves upkeep able to keep a current image
// and record what it cannot rebuild. That rebuild builder holds no token
// source: it reads the candidate from the lane's own checkout and never
// reaches the forge. A failed upkeep pass is not fatal, since the doctor's
// schedule retries, and a tip handed off but not run when the daemon stops
// is covered by the next start pass, which reads the tip itself.
//
// The judgment configuration digest commits to the configuration and to no
// credential: ComposeJudgments reads none, and each call's token is its
// enrollment generation's, which the call record names. A held-work notice
// that freesided raise-item files uses an ID the engine's own held-work
// sweep cannot parse, so the engine never resolves it; the startup stall
// sweep resolves it in the same write as the stall notices.
//
// Local backup evidence is maintained at startup before anything can admit
// work, because orphan reconciliation resumes writers through the unattended
// admission gate, which reads backup health. Carrier rows written before
// proposal paths persisted their evidence bodies are rebuilt from the
// durable proposal rows first, so the same pass sees them. A durable row
// this binary cannot reconstruct is reported through backup health, never
// fatal: startup is the one pass an operator cannot retry past, and the
// usual cause is a downgrade that starting is what lets them undo.
//
// CheckImageInStore uses `container image inspect`, which reads only the
// local container store: it needs no rig lease and contacts no registry, so
// a pinned digest whose seeding registry is gone fails the check rather than
// being pulled again.
//
// ConvergeStoredState runs the startup steps that touch only the store, in
// Start's order; Start and freesided check-database both call it, so the
// check runs the code a start runs rather than a copy. Even explicit fake
// execution starts without sample work: SeedWalkingSkeleton runs only under
// -seed-walking-skeleton.
package daemoncompose
