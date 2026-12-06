// Package ward is the runner layer: runner backends, the workspace-handoff
// gate, conformance, and operating modes (plan §5.7).
//
// The first backend realizes the fresh_vm_read_only_volume_handoff isolation
// class proven on Apple container 1.1.0 by the workspace-handoff spike
// (docs/spikes/workspace-handoff.md). Its handoff gate enforces the spike's
// required backend contract, checks 1-5 and 7 plus teardown: the
// credential-bearing writer VM is proven terminated by observed state (never
// scheduling intent), the workspace is remounted read-only in a fresh
// credential-free exporter VM whose mounts are verified against a generated
// allowlist before execution, and the exported output has its digests
// verified and scanned before anything reaches the out-of-process gauntlet
// worker. Check 6 — running only the trusted export helper — is gauntlet
// logic (daemon/internal/export) that ships inside the pinned exporter image;
// the gate collects its output but never owns its content.
//
// The credential-bearing writer receives exactly one per-run host-only
// network. Its only route beyond that network is a daemon-side CONNECT proxy
// advertised at the network's host gateway; the proxy admits only configured
// canonical DNS host:port authorities and, under provider_registry, the run's
// declared registry hosts on port 443, and requires matching TLS SNI before
// forwarding the ClientHello. The vmnet gateway a guest sees as its host is
// not an address on any macOS interface, so the daemon cannot bind it; the
// proxy listens on all host interfaces and admits only clients in the run's
// attested /24. A registry host comes from run policy, not
// daemon configuration, so the proxy resolves it itself and refuses the
// tunnel unless every address it resolves to is public unicast. After the
// proxy starts, the gate reads back the allowlist it enforces and fails
// closed when that differs from the handoff's request. The gate attests both
// the runtime's host-only mode and the writer's exact named attachment before
// execution. Proxy environment is compared as an exact key/value set
// independent of runtime ordering, and direct external and guest-DNS egress
// remain structurally absent if the writer ignores or clears those variables.
// Suite.Full also requires each configured provider/CDN to reject an
// alternate encrypted HTTP Host; without TLS termination, that
// application-layer rule is an explicit provider assumption rather than a
// property CONNECT can enforce.
//
// Host-only describes the network shape, not absence of a host neighbor: the
// runtime gateway remains an address through which a wildcard-bound host
// service could be reached. The production freesided API therefore enforces
// loopback or an exact address reported by the local Tailscale client as a
// separate fail-before-bind invariant; any other host service needs its own
// declared binding policy, while the ward CONNECT proxy is the deliberate
// agent-reachable exception. The reference-runtime lifecycle test starts the
// real freesided API on loopback, proves it is live from the host, then
// requires the writer to fail a TCP connection to that same port through its
// gateway while the declared provider path succeeds.
//
// The conformance suite (suite.go) is the invocable form of that contract,
// run at the plan §5.7 cadence points without a real work item (doctor
// scheduling is a downstream operations-unit concern). Suite.Full proves the
// whole contract as one pass on the current runtime: a synthetic handoff with
// a benign writer and a seeded fake credential exercises checks 1-5 and 7
// together (including declared-provider success, undeclared CONNECT refusal,
// and direct external-IP refusal), the same handoff then runs again as a second
// run under provider_registry with one declared registry witness (reachable
// through the proxy, with an undeclared authority, a direct connection, and
// DNS still refused), then two of the spike's three negative probes run — the
// read-write-attach exclusion (a second VM cannot attach the workspace a live
// writer holds read-write) and credential-marker containment (the marker is
// absent from the export yet still readable from the detached credential
// volume, so its absence was mount omission, not deletion). A separate
// networkless-export probe verifies an explicit empty runtime attachment set
// before start, then deliberately attempts DNS and a direct-IP connection;
// only a complete green Full pass adds supports_networkless_export and
// supports_enforced_provider_egress to the backend declaration, and a
// completed, generation-current pass also records its outcome durably
// through the suite's ConformanceRecorder (issues #327/#320): a passed
// record carries the explicit proven set, a failed record proves nothing,
// and the capabilities are published only after the pass's own row is
// durable (an unpersisted proof is never declared: a record failure fails
// the pass, and a pass run with no recorder proves but declares nothing),
// since the store gates unattended admission on the durable record, not on
// process state. The third handoff-spike probe
// (same-VM guest unmount is not a detach) needs a CAP_SYS_ADMIN guest
// process, which the gate's ContainerSpec vocabulary deliberately cannot
// express — that minimality is checks 1-2's isolation argument — so it is a
// permanent reference-runtime test driving the CLI directly
// (TestLiveConformanceSameVMRefutation), never a Suite member and never a
// widening of the spec. Every suite result is fail-closed: only nil is
// conformant. A violated check or probe is a *ConformanceFailure naming that
// assertion; an operational error that prevents the suite from reaching a
// verdict remains non-nil and gates unattended operation without pretending a
// specific contract assertion was disproved (the §3.1 non-waivable class,
// which never auto-promotes or offers a bypass).
//
// Suite.PreJob is the lightweight probe run before each unattended job. It
// verifies only cheap preconditions — including the Full-earned capability
// declarations —
// the images are digest-pinned, the runtime is reachable, and a
// create→inspect→delete liveness round-trips — and boots no VM, copies no
// workspace, and exports nothing. It deliberately does NOT re-verify the
// realized isolation Full proves: credential separation holding in a started
// writer, the read-only remount, export digest/scan containment, or the
// negative probes. A green PreJob means the backend is plausibly still
// operable; only Full proves it conformant. The plan §5.7 cadence is
// therefore Full at startup, after configuration changes, and on the doctor
// schedule; PreJob before each job.
//
// Two owner decisions bind this package (issue #76; the Wave 1 planning
// decision note):
//
//   - The same-VM fallback class (terminate the agent process, detach
//     credentials, export in the same VM) is refuted by execution, not merely
//     weaker: release 1.1.0 exposes no host hot-detach, and a guest unmount
//     leaves the credential block device attached and remountable. It must
//     not be implemented, declared, or scaffolded.
//   - The workspace-copy export cost is accepted: the exporter copies the
//     read-only workspace into its own root filesystem because 1.1.0 has no
//     direct named-volume export. No workaround may reach into Apple
//     container's private block-image state.
//
// Runtime-object cleanup is identity-safe under replacement (#138). The
// runtime exposes no immutable object identity (a container's id is its
// caller-chosen name; volumes have only a name) and no conditional delete,
// so a successful create never holds standing authority over its
// deterministic name: every destructive decision requires fresh evidence
// that the observed object is the one this run created — the invocation's
// unpredictable ownership label, with the creation instant captured right
// after each create as a veto on replacements — and an object failing that
// evidence is a foreign replacement, left untouched and counted as absent.
// The window between the last verification and the name-addressed
// stop/delete call is irreducible on this runtime and accepted: the
// freeside-handoff- name prefix is a daemon-owned namespace, and a host
// actor mutating it holds the same user's full runtime authority, outside
// the threat model. Revisit when Apple container exposes immutable runtime
// IDs or conditional deletion.
//
// Beyond the spike's blank-workspace scope, the gate seeds the workspace at a
// declared exact base (plan §5.9) and attests what it actually holds. The
// mechanism is forced by the reference runtime rather than chosen: Apple
// container 1.1.0 refuses to copy into a container that is not running, and a
// copy whose destination lies inside a mounted volume writes nothing while
// still reporting success. So a pinned, credential-free, network-free seeder
// holds the workspace read-write, receives the daemon-owned checkout into its
// own root filesystem, and its fixed command moves the tree onto the mount; a
// separate sentinel copy signals that the staged tree is whole, because a
// directory copy is not atomic. None of that attempt is believed. After the
// seeder is proven absent, a second container mounts the workspace read-only
// and writes what it observes, bound to the invocation's unpredictable
// ownership token, into its own root filesystem, which the gate exports and
// parses. The attestation runs before the writer because the base is a
// pre-writer fact, and a workspace that does not match what was declared fails
// the gate rather than being reported.
//
// What is attested is content, not just a pointer. HEAD names a commit but
// says nothing about what is checked out, and the intended producer makes that
// gap concrete: publish.Transport.FetchBase moves HEAD to the base and never
// checks anything out, so its directory carries a .git and an empty working
// tree. The observer therefore asks the pinned Git in its image for HEAD's
// tree, then compares each regular file's raw blob identity and executable
// mode and refuses extras. This avoids trusting copied index flags and Git
// attribute conversions. Replacement objects are disabled during resolution
// and rejected when present. Independently, the observer reports a digest
// over every file the host computes over the source snapshot, so the two agree
// only if the tree that landed is the tree that was approved. The two proofs
// together bind the writer's starting tree to the declared commit; a
// legitimately empty commit remains clean and is accepted.
//
// The §5.4 leased auth-store mutation path relaxes exactly one mount, under
// evidence at every step. A spec may mark one credential mount Writable only
// together with an AuthStoreLeaseClaim; the gate first requires its source to
// match the claimed identity's immutable trusted volume binding, then acquires
// the per-identity mutation lease itself (only it knows the handoff deadline
// and when the writer is provably absent), sizes the window past its whole
// budget, re-verifies holder and fence at the last instant before the writer starts,
// and releases in teardown only once the writer's absence is proven — an
// unproven writer keeps the window held, with expiry as the backstop. The
// mutation itself is attested, not assumed: two observer VMs digest the
// leased volume through read-only mounts before the writer and after its
// absence proof, under the base observer's exact proof discipline, and the
// result records that the store changed, never what changed (the §5.4 export
// scan remains the content control). Every other credential mount stays
// read-only under the unchanged checks.
//
// Restart safety is the journal plus Recover. The journal (an injected seam,
// like the lease and conformance recorders; the store adapter is the
// daemon's) records identity and unreconstructible proofs only — the run's
// unpredictable ownership token, the spec digest, the held lease, the two
// pre-writer facts, and writer-complete — never per-stage progress: after a
// restart the runtime world classified by the persisted token is the only
// trustworthy account of progress, and a persisted progress bit would be a
// decoded trust bit recovery would believe instead of re-observing. Begin is
// durable before the first runtime object exists; for a leased production run
// it commits with lease acquisition in one store transaction, so neither an
// object nor a mutation window can outlive the daemon unrecorded. Recover
// re-gates the record, the identity-volume binding, and the caller's
// re-supplied spec (digest-bound), then adopts only a writer-complete run
// whose workspace is provably its own — everything earlier lost its egress
// proof with the process and is torn down — re-earning every release check
// with a fresh exporter. A spec that no longer matches the record's digest
// (a later build rebuilt it differently) is trusted for nothing: the run is
// finished from the record alone, by its ownership token and run names, and
// ends lost or canceled, never adopted, because a refusal would retry
// forever. Loss is prove-then-persist: teardown's absence
// proofs, then a full-listing ownership-token audit, then the durable close;
// a nil-error loss is the caller's rerun-safe signal, an error commits
// nothing and is retryable, and no path releases an export that did not just
// pass verification. Serializing Recover against a live Handoff for the same
// run is the caller's contract.
//
// The Antigravity guests are the only containers that touch an Antigravity
// home volume outside a run. The CLI holds its own Google sign-in in that
// home (plan §5.4, Antigravity: A Sign-In the CLI Holds), so the daemon never
// reads, copies, stages, or refreshes it: every guest runs a fixed,
// daemon-authored command on the digest-pinned agy image, and the daemon
// learns only an exit status, a fixed phrase's presence, the plan tier's
// name, or the usage call's window readings. No guest uses ExportRootFS,
// CopyIntoContainer, or ExecRead.
//
//   - The sign-in guest mounts the home writable, alone, with the operator's
//     terminal attached, and runs `agy acp --login`. Its exit status decides
//     nothing; the check and tier guests do. Production attaches the
//     process's own *os.File streams, which the container CLI receives as
//     descriptors, so no Freeside code reads the code the operator pastes.
//   - The trust guest is networkless and reads the home's settings.json,
//     which the CLI keeps beside its token under ~/.gemini/antigravity-cli, for
//     a trustedWorkspaces key, which an interactive session can write to
//     widen trust for every later run (spike item 2). The run-settings guest
//     also refuses useG1Credits.
//   - The check guest runs `agy models` and reads whether the CLI is signed
//     in from its status and one fixed phrase: signed out, it exits 1 and
//     prints "Please sign in" (spike item 6).
//   - The tier guest opens an ACP session and reads the plan tier's name,
//     which is display text only. Signed out, session/new answers ACP error
//     code -32000 (spike item 6).
//   - The usage guest runs `agy usage --json`, the CLI's account call, which
//     reaches no model (spike item 12).
//
// Every guest but the sign-in guest mounts the home read-only. Each runs
// under its own fresh ownership label, inside its own timeout, and is proved
// deleted, with its network, before the next one starts.
//
// Usage collection (plan §10) is read-only under one enrollment's own
// credential. Every UsageCollector reads only: it never redeems a reset
// credit and never answers for an enrollment other than the one asked. The
// lifecycle in internal/usagecollect calls it outside any store transaction
// and decides what reaches the record. What reading only means depends on who
// holds the credential. The Claude collector makes no request of its own: it
// answers from the writer turn's capture, reads no credential, and starts no
// process. A collector over a CLI-held store, the Antigravity one, reads
// only through the CLI's own account call (`agy usage --json`, never ACP),
// on the home mounted read-only under a read hold whose approval names a
// usage reading. It writes nothing to the store; any token renewal is the
// CLI's, in memory, and dies with the guest. The daemon makes no
// token-bearing request of its own for the reading (plan §5.4, Antigravity:
// A Sign-In the CLI Holds). TestAntigravityUsageCollectorReadsTheHomeReadOnlyAndWritesNothing
// holds that promise.
//
// Model discovery asks an enrollment's pinned Claude CLI which models and
// effort levels it can run. The CLI lists them in its answer to the control
// protocol's initialize request, which it gives without running a turn; the
// stream's system/init record carries no model list.
//
// The Claude CLI's --safe-mode makes it ignore the workspace's .claude
// settings, commands, hooks, and MCP config, so the review launch passes it
// and a reviewed repository cannot configure its own review.
//
// Codex merges a named TOML sandbox profile with ambient configuration, so
// it can inherit permissions; a --sandbox-state-json state fixes the effective
// profile, which is why the review access probe passes one.
//
// Neither pinned CLI names the account it is signed in to: the Claude CLI
// exposes no account identity, and no supported Antigravity interface names
// the Google account (spike item 3). An enrollment's account binding is
// therefore the operator's attestation. Enrollment reports a failed copy into
// its container with the runtime's error, which names paths, never file
// contents.
//
// A CodexReviewLifecycle's per-run gate is process-local, so every review
// source and recovery path that can address the same run IDs shares one
// instance; composition builds one per review provider.
//
// Facts about the systems outside this package that its code relies on and
// no test here can observe. Apple container 1.1.0 reports a container created
// but never started as stopped, and reports a pinned image in
// configuration.image.reference as name@digest, dropping any tag. Its
// `--network none` yields an empty configuration.networks set. It takes
// memory with a unit suffix at 1 MiB granularity, defaults to 4 CPUs and
// 1 GiB without size flags, and refuses a create under 200 MiB ("minimum
// memory amount allowed is 200 MiB"). It enforces the declared CPU cap and
// memory limit inside the guest with a cgroup whose cpu.max and memory.max
// hold exactly those values; the VM itself gets one extra CPU, and once a
// build has touched guest memory the VM costs the host 137 to 155 MiB more
// than its declared size until it is deleted, which the per-VM overhead
// (VMOverheadMiB; devlog/2026-11-02-1210-vm-overhead-reservation.md) covers.
// It reports no peak memory: container stats gives current usage only. Its
// export first asks the already-running XPC service to write a private temp
// archive, so a resource limit on the CLI child does not bound that writer,
// and ward never presents one as doing so.
// Its copy error names host and guest paths, never the copied file's
// contents. On any Unix host, a child that reads the terminal must stay in
// the terminal's foreground process group, or its first read stops it with
// SIGTTIN. On Linux, an unprivileged process can neither write into, rename,
// nor unlink a root-owned directory that only root may write, inside a
// root-owned sticky directory; the writer-outcome marker relies on that, not
// on its nonce, which a writer sharing the launcher's PID namespace can read
// from the launcher's cmdline. Claude Code answers a stream-json initialize
// control_request with its models, commands, and agents without running a
// turn, and still contacts the provider while it starts. The project image's
// Go launcher keeps a caller-set GOCACHE, and scripts/check.sh passes a set
// GOLANGCI_LINT_CACHE through, so the verification room's build-cache
// environment reaches both tools.
//
// Layout, by concept:
//
//   - errors.go        the Check vocabulary and typed ConformanceFailure
//   - check_failure.go a ConformanceFailure as the domain's screened
//     handoff check record
//   - runtime.go       the Runtime seam over the container runtime, and its
//     report vocabulary
//   - seed.go          workspace seeding: host-side source verification, the
//     seeder lifecycle, and the read-only base attestation
//   - runtime_cli.go   CLIRuntime, the os/exec-backed Apple container
//     implementation (one of the package's two os/exec importers, with
//     verification_room.go)
//   - runtime_ops.go   runtimeOps, the runtime and configuration primitives
//     the handoff gate and the review lifecycle share
//   - helper_role.go   runHelperRole, the one create-to-absence sequence a
//     short-lived seeder or observer runs
//   - launch_record.go the one structured record per launch that sizes are
//     tuned from, how the launch ended, memory-limit kill detection, and the
//     stopped-helper check
//   - rootwalk.go      walkRoot, raw relative-name traversal under an os.Root
//   - egress.go        the host-only network lifecycle and exact CONNECT
//     allowlist proxy
//   - config.go        Backend configuration and validation
//   - spec.go          HandoffSpec and its validation: pinned image refs,
//     credential mounts and manifest policy, launch-state policy, and the
//     observer tool registry
//   - sizes.go         launch classes and the CPU and memory each declares
//   - launch_guard.go  the reservation a start runs under, carried in its
//     context and in its containers' ai.freeside.reservation label
//   - backend.go       the exec.RunnerBackend implementation and its frozen
//     capability declaration
//   - conformance.go   pure verifiers for checks 1, 2, 4, and 5, the seeding
//     roles' allowlist, and the seeded-base proof
//   - handoff.go       the gate lifecycle: seeding, checks 3-5 sequencing,
//     the lease lifecycle and credential-store observation, and teardown
//   - handoff_roles.go handoffRoles, the one ordered table of handoff roles
//     that names, binds, tears down, and recovers each run object
//   - state.go         per-launch state volumes (config root, continuity,
//     scratch): creation, seeding, and the observed proof
//   - prompt.go        PromptFile, the bounded user prompt delivered as a file
//   - input.go         operator input files: the manifest rules, the staged
//     archive with byte-for-byte digest checks, and the observed listing proof
//   - staged_volume.go the seeder/observer handshake that fills a read-only
//     writer input volume
//   - instruction.go   the Claude instruction bundle composed from the
//     exact-base snapshot, its seeding, and its observation from another VM
//   - stall.go         stallWatch, the running writer's stall heartbeat (§5.12)
//   - writer_outcome.go the writer's exit-status marker proof and ErrWriterFailed
//   - failure_evidence.go bounded diagnostic output from a failed launch
//   - live_transcript.go the running-writer registry and the bounded,
//     ownership-checked read of its transcript for the live view (#1926)
//   - read_hold.go     shared auth-store read holds for a read-only handoff
//   - journal.go       the durable handoff record and HandoffJournal seam
//   - cancellation_coverage.go CancellationCoverage, the tasks that predate
//     runtime ownership journaling
//   - task_judgments.go TaskJudgments, the task-owned journal under advisory
//     inference calls
//   - never_launched.go NeverLaunched, the proof that a warded invocation a
//     task Stop covers never reached the runtime
//   - recover.go       restart-safe recovery: adopt-or-loss, the orphan
//     audit, and the committed outcome
//   - recover_unmatched.go recovery of a record whose spec digest no longer
//     matches: record-only teardown to a committed loss or cancellation
//   - runtime_release.go releasing a closed run's rig names once the runtime
//     lists no object under them
//   - export_verify.go check 7: safe archive extraction, manifest and digest
//     verification, and the fail-closed output-scanner hook
//   - export_sweep.go  startup sweep of export directories whose run's closed
//     record names another directory or none
//   - suite.go         the invocable conformance suite: Full (checks 1-5, 7,
//     agent egress probes, two handoff negative probes, and networkless
//     export) plus PreJob
//   - lineup_probe.go  one lineup probe call through an image, and the
//     credentials a probe container reads
//   - lineup_probe_home.go a lineup probe on a CLI-held home, mounted
//     read-only under a read hold
//   - claude_model_discovery.go the initialize probe's model report, decoded
//     into an enrollment's discovered model catalog, and the report checks
//     both harnesses share
//   - codex_model_discovery.go the Codex model/list probe's pages, decoded
//     into the same report
//   - antigravity_model_discovery.go the agy models guest, run under a
//     read hold, and its list decoded into the same report, Google's
//     models only
//   - auth_enrollment.go EnrollmentBootstrap, a harness client's first
//     enrollment (§5.4)
//   - auth_adoption.go adopting a flag-era identity's existing store as an
//     enrollment
//   - antigravity_sign_in.go, antigravity_auth_enrollment.go
//     the Antigravity guests (sign-in, trust, sign-in check, tier, run
//     settings; usage lives in antigravity_usage.go) that run the CLI on its home volume without the daemon
//     reading it, and enrollment and re-sign-in over them
//   - claude_auth_enrollment.go, claude_auth_probe.go
//     the redacting Claude SetupToken and the enrollment probe's verdict
//   - codex_auth_enrollment.go, codex_auth_refresh.go, codex_auth_renewal.go
//     Codex login enrollment, the host-only refresh transaction and
//     re-enrollment marker, and operator renewal under the same lifetime gates
//   - credential_manifest.go, credential_integrity.go, credential_read.go
//     networkless, read-only observers over credential stores: the volume
//     manifest proof, the integrity observation, and the setup-token read
//   - review_credential.go ReviewCredential, a redacting holder of the
//     credential one review launch delivers
//   - review_provider.go the reviewProvider and credentialStrategy seams, and
//     the Codex provider
//   - claude_review.go the Claude review provider and its setup-token
//     credential strategy
//   - cli_held_review.go the CLI-held credential strategy: the home gate,
//     the read hold a launch takes, and the checks it runs under it
//   - antigravity_review.go the Antigravity review provider: the agy -p
//     command and its settings, and the result line a review's findings
//     come from
//   - antigravity_review_tree.go the paths an Antigravity review removes
//     from its workspace, derived from the reviewed commit's git objects
//   - codex_review.go, codex_review_lifecycle.go, codex_review_lifecycle_owner.go
//     the review topology request and its refusals, the durable launch
//     journal and intent states, and CodexReviewLifecycle, the runtime owner
//   - codex_review_workspace.go the candidate checkout snapshot into a
//     ward-owned volume, its HEAD and tree proof, the strip of a removal
//     set, and its cleanup
//   - codex_review_inputs.go the task's attachments seeded into a ward-owned
//     input volume for the reviewer, and its listing proof
//   - codex_review_access.go the sandboxed probe that the review can read the
//     candidate
//   - codex_review_volume_lease.go serialized review-volume attachment leases
//   - codex_review_collection.go inspect, collect, clean up, and abort a
//     stopped review
//   - codex_review_source.go the review source's configuration, instruction
//     artifacts, and the persisted outcome and its re-gates
//   - codex_review_usage.go usage measurements from a Codex transcript
//   - codex_review_rig_recovery.go RecoverCodexReviewResources, journal
//     reconciliation scoped to one runtime namespace
//   - review_evidence.go decoding a retained review journal at the read-only
//     client boundary
//   - usage_collector.go, claude_usage_collector.go
//     the UsageCollector port (§10) and the Claude collector that answers
//     from writer-turn captures
//   - antigravity_held_guest.go the read-hold sequence an Antigravity guest
//     that answers the daemon runs under: the hold, the writable-mount
//     refusal, the run-settings check, and the rechecks around the run
//   - antigravity_usage.go, antigravity_usage_collector.go
//     the Antigravity usage guest, the decode of its answer into the Gemini
//     windows Freeside tracks, and the collector that runs it under a read
//     hold
//   - verification_room.go ProjectImageRoom, networkless recipe runs in the
//     admitted project image (the second os/exec importer)
//   - verification_ownership.go task-bound verification launch ownership,
//     StopRun's owned cleanup, ProveInvocationAbsent's per-invocation
//     absence proof, and ProveInvocationContainersAbsent, the same proof
//     without the quiescence condition for the operator-confirmed release
//
// The full-lifecycle integration test and the conformance suite's
// reference-runtime members (Suite.Full/PreJob end to end, and the
// same-VM-refutation probe) run only against the reference runtime (Apple
// container 1.1.0 on macOS) and are opt-in via FREESIDE_WARD_LIVE_TEST=1; CI
// does not run them, a recorded verification gap. The seeding and
// base-attestation path is in that same class: the fake models the reference
// runtime's copy semantics (running-only, and silently discarded into a mount)
// so the fail-closed paths are covered in CI, but the guest-side behaviour of
// the seeder and observer commands is proven only by the opt-in live run.
// Everything else, including every check's failure path and the suite's
// orchestration and fail-closed results, runs against the scripted fake
// runtime.
package ward
