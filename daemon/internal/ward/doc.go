// Package ward is the runner layer: runner backends, the workspace-handoff
// gate, conformance, and operating modes (plan §5.7).
//
// # Workspace Handoff
//
// The first backend implements the fresh_vm_read_only_volume_handoff isolation
// class, proven on Apple container 1.1.0 in docs/spikes/workspace-handoff.md.
// Its handoff gate enforces the spike's required backend contract (checks 1-5
// and 7 plus teardown):
//
//   - Observed runtime state (never scheduling intent) proves the
//     credential-bearing writer VM has terminated.
//   - A fresh, credential-free exporter VM remounts the workspace read-only;
//     its mounts are verified against a generated allowlist before execution.
//   - Exported output has its digests verified and scanned before anything
//     reaches the out-of-process gauntlet worker.
//
// Check 6 (running only the trusted export helper) is gauntlet logic
// (daemon/internal/export) shipped inside the pinned exporter image; the gate
// collects its output and never owns its content.
//
// Beyond the spike's blank workspace, the gate seeds a declared exact base
// (plan §5.9) and attests what landed. Apple container 1.1.0 forces this path:
// it refuses to copy into a container that is not running, and copies into a
// mounted volume silently write nothing while reporting success. A pinned,
// credential-free, network-free seeder therefore holds the workspace
// read-write, receives the daemon-owned checkout into its own root filesystem,
// and runs its fixed command to move the tree onto the mount; a separate
// sentinel copy signals that the non-atomic directory copy is whole.
//
// None of that seeding attempt is trusted. After proving the seeder absent, a
// second container mounts the workspace read-only and writes what it observes,
// bound to the invocation's unpredictable ownership token, into its own root
// filesystem for the gate to export and parse. Because the base is a
// pre-writer fact, attestation runs before the writer starts and fails the
// gate on any mismatch rather than reporting it.
//
// Attestation proves content, not just HEAD. The intended producer,
// publish.Transport.FetchBase, moves HEAD to the base without checking files
// out, leaving .git and an empty working tree. The observer asks the image's
// pinned Git for HEAD's tree, compares each regular file's raw blob identity
// and executable mode, and refuses extras, avoiding copied index flags and Git
// attribute conversions. Replacement objects are disabled during resolution and
// rejected if present. Independently, the observer reports a digest over every
// file, the same digest the host computes over the source snapshot, so the two
// agree only if the approved tree landed. Together, both proofs bind the
// writer's starting tree to the declared commit; a legitimately empty commit
// stays clean and is accepted.
//
// The §5.4 leased auth-store mutation path relaxes exactly one credential
// mount under evidence at every step:
//
//   - A spec may mark one credential mount Writable only with an
//     AuthStoreLeaseClaim; every other credential mount stays read-only under
//     the unchanged checks.
//   - The gate first requires the mount's source to match the claimed
//     identity's immutable trusted volume binding.
//   - Then the gate acquires the per-identity mutation lease itself (only it
//     knows the handoff deadline and when the writer is provably absent),
//     sizes the window past its whole budget, and re-verifies holder and
//     fence at the last instant before starting the writer.
//   - Teardown releases the lease only after proving the writer absent;
//     otherwise the window stays held with expiry as the backstop.
//   - Two observer VMs attest mutation by digesting the leased volume through
//     read-only mounts before the writer runs and after its absence proof,
//     under the base observer's exact proof discipline. The result records
//     that the store changed, never what changed; the §5.4 export scan stays
//     the content control.
//
// # Writer Egress
//
// The credential-bearing writer receives exactly one per-run host-only network.
// Its only route beyond that network is a daemon-side CONNECT proxy advertised
// at the network's host gateway:
//
//   - The proxy admits only configured canonical DNS host:port authorities
//     and, under provider_registry, the run's declared registry hosts on port
//     443, requiring matching TLS SNI before forwarding the ClientHello.
//   - The proxy listens on all host interfaces and admits only clients in the
//     run's attested /24, because the vmnet gateway a guest sees is not an
//     address on any macOS interface.
//   - The proxy resolves registry hosts itself and refuses the tunnel unless
//     every address is public unicast, because registry hosts come from run
//     policy rather than daemon configuration.
//   - After the proxy starts, the gate reads back the allowlist it enforces
//     and fails closed on mismatch; before execution, it attests both
//     host-only mode and the writer's exact named attachment.
//   - The gate compares proxy environment variables as an exact key/value set
//     independent of runtime ordering; direct external and guest-DNS egress
//     remain structurally absent even if the writer ignores or clears them.
//
// Suite.Full also requires each configured provider or CDN to reject an
// alternate encrypted HTTP Host; without TLS termination, that is an explicit
// provider assumption rather than something CONNECT can enforce.
//
// Host-only is not neighbor-free: a guest can reach a wildcard-bound host
// service through the gateway. The production freesided API therefore enforces
// loopback or an exact address reported by the local Tailscale client as a
// separate fail-before-bind invariant. Other host services need their own
// declared binding policy; the ward CONNECT proxy is the deliberate
// agent-reachable exception. The reference-runtime lifecycle test starts the
// real freesided API on loopback, proves it is live from the host, then
// requires the writer to fail a TCP connection to that port through its gateway
// while the declared provider path succeeds.
//
// # Conformance
//
// The conformance suite (suite.go) is the invocable handoff contract, run at
// plan §5.7 cadence points without a real work item.
//
// Suite.Full proves the whole contract in one pass on the current runtime:
//
//   - Runs a synthetic handoff with a benign writer and seeded fake credential
//     for checks 1-5 and 7 together (including declared-provider success,
//     undeclared CONNECT refusal, and direct external-IP refusal).
//   - Reruns that handoff under provider_registry with one declared registry
//     witness (reachable through the proxy; undeclared authority, direct
//     connection, and DNS refused).
//   - Runs two of the spike's three negative probes: read-write-attach
//     exclusion (a second VM cannot attach the workspace a live writer holds
//     read-write) and credential-marker containment (the marker is absent from
//     the export yet still readable from the detached credential volume,
//     proving mount omission rather than deletion).
//   - Runs a networkless-export probe verifying an explicit empty runtime
//     attachment set before start, then attempting DNS and direct-IP egress.
//
// Declaration and durable recording rules:
//
//   - Only a complete green Suite.Full pass adds supports_networkless_export
//     and supports_enforced_provider_egress to the backend declaration.
//   - A completed, generation-current pass records its outcome durably through
//     ConformanceRecorder: a passed record carries the explicit proven set,
//     and a failed record proves nothing.
//   - Capabilities publish only after that pass's own row is durable. An
//     unpersisted proof is never declared: a record failure fails the pass,
//     and a pass with no recorder proves without declaring anything. The store
//     gates unattended admission on the durable record, not process state.
//
// The third spike probe (same-VM guest unmount is not a detach) needs a
// CAP_SYS_ADMIN guest process, which ContainerSpec deliberately cannot express
// because that minimality is checks 1-2's isolation argument. It lives as a
// permanent reference-runtime test driving the CLI directly
// (TestLiveConformanceSameVMRefutation), never as a Suite member or a widened
// spec.
//
// Every suite result is fail-closed: only nil is conformant. A violated check
// or probe returns *ConformanceFailure naming that assertion. An operational
// error that blocks a verdict stays non-nil and gates unattended operation
// without claiming a contract assertion failed (the §3.1 non-waivable class,
// which never auto-promotes or offers a bypass).
//
// Suite.PreJob runs before each unattended job and checks only cheap
// preconditions (Full-earned capability declarations, digest-pinned images,
// runtime reachability, and a create-inspect-delete liveness round-trip)
// without booting a VM, copying a workspace, or exporting. It never
// re-verifies the isolation Full proves (writer credential separation,
// read-only remount, export digest/scan containment, or negative probes). A
// green PreJob means the backend is plausibly still operable; only Full proves
// it conformant. Plan §5.7 cadence: Full at startup, after configuration
// changes, and on the doctor schedule; PreJob before each job.
//
// # Owner Decisions
//
// Two owner decisions bind this package
// (devlog/2026-07-14-2113-wave1-planning.md):
//
//   - The same-VM fallback class (terminate the agent process, detach
//     credentials, export in the same VM) is refuted by execution, not merely
//     weaker: Apple container 1.1.0 exposes no host hot-detach, and a guest
//     unmount leaves the credential block device attached and remountable. It
//     must not be implemented, declared, or scaffolded.
//   - The workspace-copy export cost is accepted: the exporter copies the
//     read-only workspace into its own root filesystem because 1.1.0 has no
//     direct named-volume export. No workaround may reach into Apple
//     container's private block-image state.
//
// # Runtime Object Cleanup
//
// Cleanup is identity-safe under replacement. Apple container exposes no
// immutable object ID (a container's ID is its caller-chosen name; volumes have
// only a name) and no conditional delete, so a successful create gives no
// standing authority over that name. Every destructive decision requires fresh
// evidence that the observed object is the one this run created: the
// invocation's unpredictable ownership label plus the creation instant captured
// right after create as a veto on replacements. Objects failing that check are
// treated as foreign replacements, left untouched, and counted as absent.
//
// The window between last verification and the name-addressed stop or delete
// call is irreducible on this runtime and accepted: the freeside-handoff- name
// prefix is a daemon-owned namespace, and a host actor mutating it already
// holds the same user's full runtime authority, outside the threat model.
// Revisit when Apple container exposes immutable runtime IDs or conditional
// deletion.
//
// # Read Retry
//
// New wraps its runtime so a list or inspect call whose CLI ran and exited
// non-zero is retried up to runtimeReadRetries times, one PollInterval apart,
// inside the caller's context. A check still passes only on a read that
// succeeded, so a retry can delay a failure but never turn one into a pass. A
// decode failure, a wrong identity, a killed CLI, or an ended context is not
// retried, and no mutation is. The error text stays the exit status alone,
// because list and inspect stderr can name an object the gate didn't create
// (devlog/2026-07-16-1720-ward-handoff-backend.md, round 31); each failed
// attempt instead logs its call, target, attempt, error, and the screened
// 512-byte stderr tail to the daemon log
// (devlog/2026-12-09-0911-ward-read-retry.md).
//
// # Restart Safety
//
// Restart safety pairs the handoff journal (an injected seam, like the lease
// and conformance recorders; the daemon supplies its store adapter) with
// Recover.
//
// The journal records only identity and unreconstructible proofs: the run's
// unpredictable ownership token, spec digest, held lease, two pre-writer
// facts, and writer-complete. It never records per-stage progress, because
// after a restart the runtime world classified by the persisted token is the
// only trustworthy account of progress; a stored progress bit would be a
// decoded trust bit believed instead of re-observed.
//
//   - Begin is durable before the first runtime object exists. For a leased
//     production run, it commits with lease acquisition in one store
//     transaction, so neither an object nor a mutation window outlives the
//     daemon unrecorded.
//   - Recover re-gates the record, identity-volume binding, and caller's
//     re-supplied spec (digest-bound). It adopts only a writer-complete run
//     whose workspace is provably its own, re-earning every release check with
//     a fresh exporter; anything earlier lost its egress proof with the
//     process and is torn down.
//   - If the re-supplied spec no longer matches the record's digest (a later
//     build rebuilt it differently), Recover trusts nothing in it, finishes the
//     run from the record alone by ownership token and run names, and ends lost
//     or canceled, never adopted, because refusing would retry forever.
//   - Loss is prove-then-persist: teardown's absence proofs, a full-listing
//     ownership-token audit, then the durable close. A nil-error loss signals
//     rerun safety; an error commits nothing and is retryable. No path
//     releases an export that did not just pass verification.
//   - Serializing Recover against a live Handoff for the same run is the
//     caller's contract.
//
// # Antigravity Guests
//
// Antigravity guests are the only containers that touch an Antigravity home
// volume outside a run. Because the CLI holds its Google sign-in in that home
// (plan §5.4, Antigravity: A Sign-In the CLI Holds), the daemon never reads,
// copies, stages, or refreshes it. Every guest runs a fixed, daemon-authored
// command on the digest-pinned agy image; the daemon learns only an exit
// status, a fixed phrase's presence, the plan tier's name, or usage window
// readings. No guest uses ExportRootFS, CopyIntoContainer, or ExecRead.
//
//   - Sign-in guest: mounts the home writable, alone, with the operator's
//     terminal attached, and runs `agy acp --login`. Its exit status decides
//     nothing; the check and tier guests do. Production attaches the process's
//     own *os.File streams, which the container CLI receives as descriptors,
//     so no Freeside code reads what the operator pastes.
//   - Trust guest: runs networkless and reads settings.json (kept beside the
//     token under ~/.gemini/antigravity-cli) for trustedWorkspaces, which an
//     interactive session can write to widen trust for every later run (spike
//     item 2). The run-settings guest also refuses useG1Credits.
//   - Check guest: runs `agy models` and tells whether the CLI is signed in
//     from its exit status and one fixed phrase: signed out, it exits 1 and
//     prints "Please sign in" (spike item 6).
//   - Tier guest: opens an ACP session and reads the plan tier's name (display
//     text only). Signed out, session/new returns ACP error code -32000 (spike
//     item 6).
//   - Usage guest: runs `agy usage --json` (never ACP), the CLI's account call
//     reaching no model (spike item 12), with the home mounted read-only under
//     a read hold whose approval names a usage reading.
//
// Every guest except sign-in mounts the home read-only. Each runs under its
// own fresh ownership label and timeout, and is proved deleted along with its
// network before the next starts.
//
// # Usage Collection
//
// Usage collection (plan §10) is read-only under one enrollment's own
// credential. Every UsageCollector only reads: it never redeems a reset credit
// or answers for another enrollment. The lifecycle in internal/usagecollect
// calls it outside any store transaction.
//
//   - The Claude collector makes no request of its own: it answers from the
//     writer turn's capture, reads no credential, and starts no process.
//   - A collector over a CLI-held store, the Antigravity one, reads only
//     through the usage guest above (the CLI's own account call, never ACP)
//     and writes nothing to that store; any token renewal stays in the CLI's
//     memory and dies with the guest. The daemon makes no token-bearing
//     request of its own for the reading (plan §5.4, Antigravity: A Sign-In
//     the CLI Holds).
//
// # Harness Facts
//
//   - Model discovery asks an enrollment's pinned Claude CLI which models and
//     effort levels it can run, reading the control protocol's initialize
//     response (see External Facts) because the stream's system/init record
//     carries no model list.
//   - The Claude CLI's --safe-mode makes it ignore the workspace's .claude
//     settings, commands, hooks, and MCP config, so the review launch passes
//     it and a reviewed repository cannot configure its own review.
//   - Codex merges a named TOML sandbox profile with ambient configuration, so
//     it can inherit permissions; --sandbox-state-json fixes the effective
//     profile, which is why the review access probe passes one.
//   - Neither pinned CLI names the account it is signed in to: the Claude CLI
//     exposes no account identity, and no supported Antigravity interface names
//     the Google account (spike item 3). An enrollment's account binding is
//     therefore the operator's attestation. Enrollment reports a failed copy
//     into its container with the runtime's error, which names paths, never
//     file contents.
//   - A CodexReviewLifecycle's per-run gate is process-local, so every review
//     source and recovery path addressing the same run IDs shares one
//     instance; composition builds one per review provider.
//
// # External Facts
//
// External-system facts this package relies on that no test here can observe.
//
// Apple container 1.1.0:
//
//   - Reports a created-but-never-started container as stopped.
//   - Reports a pinned image in configuration.image.reference as name@digest,
//     dropping any tag.
//   - Yields an empty configuration.networks set for `--network none`.
//   - Takes memory with a unit suffix at 1 MiB granularity, defaults to 4 CPUs
//     and 1 GiB without size flags, and refuses creates under 200 MiB
//     ("minimum memory amount allowed is 200 MiB").
//   - Enforces declared CPU and memory limits inside the guest with a cgroup
//     whose cpu.max and memory.max hold those exact values. The VM gets one
//     extra CPU, and once a build touches guest memory, it costs the host 137
//     to 155 MiB above its declared size until deleted; VMOverheadMiB
//     (devlog/2026-11-02-1210-vm-overhead-reservation.md) covers that
//     overhead.
//   - Reports no peak memory: container stats gives current usage only.
//   - `container stats --format json --no-stream <id>` prints a one-entry
//     array. memoryUsageBytes and memoryLimitBytes are bytes, and the limit
//     equals the declared size; blockReadBytes is a running total since the
//     container started, and cpuUsageUsec is the container's CPU time in
//     microseconds, also a running total since it started. A stopped
//     container prints `[]`. Each field is optional in 1.1.0's source, so a
//     missing one reads as no pressure, or as CPU use unobserved.
//   - A writer that rereads its file cache at its memory limit keeps running
//     and logs no kill line to the boot log, so only those stats show it
//     (docs/spikes/ward-density.md, Memory Thrash).
//   - Linux `kill -1` from an unprivileged sender succeeds whenever any
//     process but PID 1 and the sender exists, even one it may not signal,
//     so ending a writer signals each agent-UID process by PID and succeeds
//     only when one of those signals landed.
//   - Export asks the already-running XPC service to write a private temp
//     archive, so a resource limit on the CLI child does not bound that
//     writer, and ward never claims it does.
//   - Copy errors name host and guest paths, never file contents.
//
// Other systems:
//
//   - Any Unix host: a child reading the terminal must stay in the terminal's
//     foreground process group, or its first read stops it with SIGTTIN.
//   - Linux: an unprivileged process cannot write into, rename, or unlink a
//     root-owned directory that only root may write, inside a root-owned
//     sticky directory. The writer-outcome marker relies on that, not its
//     nonce, which a writer sharing the launcher's PID namespace can read from
//     the launcher's cmdline.
//   - Claude Code: answers a stream-json initialize control_request with its
//     models, commands, and agents without running a turn, while still
//     contacting the provider on startup.
//   - Project image Go and lint caches: the image's Go launcher keeps a
//     caller-set GOCACHE, and scripts/check.sh passes a set
//     GOLANGCI_LINT_CACHE through, so the verification room's build-cache
//     environment reaches both tools.
//
// # Live Tests
//
// The full-lifecycle integration test and reference-runtime conformance tests
// (Suite.Full and Suite.PreJob end to end, and the same-VM-refutation probe)
// run only against Apple container 1.1.0 on macOS and are opt-in via
// FREESIDE_WARD_LIVE_TEST=1; CI does not run them, a recorded verification
// gap. Seeding and base attestation share that gap: the fake runtime models
// 1.1.0's copy semantics (running-only, silently discarded into a mount) so CI
// covers fail-closed paths, while only the live run proves guest-side seeder
// and observer behavior. Everything else, including every check's failure path
// and the suite's orchestration and fail-closed results, runs against the
// scripted fake runtime.
//
// # Files
//
// Layout, by concept:
//
//   - errors.go the Check vocabulary and typed ConformanceFailure
//   - check_failure.go a ConformanceFailure as the domain's screened handoff
//     check record
//   - runtime.go the Runtime seam over the container runtime, and its report
//     vocabulary
//   - seed.go workspace seeding: host-side source verification, the seeder
//     lifecycle, and the read-only base attestation
//   - runtime_cli.go CLIRuntime, the os/exec-backed Apple container
//     implementation (one of two os/exec importers, with verification_room.go)
//   - runtime_retry.go the wrapper New puts around its runtime that retries a
//     list or inspect the CLI exited on (Read Retry)
//   - runtime_ops.go runtimeOps, the runtime and configuration primitives the
//     handoff gate and the review lifecycle share
//   - helper_role.go runHelperRole, the one create-to-absence sequence a
//     short-lived seeder or observer runs
//   - launch_record.go the one structured record per launch that sizes are
//     tuned from, how the launch ended, memory-limit kill detection, and the
//     stopped-helper check
//   - rootwalk.go walkRoot, raw relative-name traversal under an os.Root
//   - egress.go the host-only network lifecycle and exact CONNECT allowlist
//     proxy
//   - config.go Backend configuration and validation
//   - spec.go HandoffSpec and its validation: pinned image refs, credential
//     mounts and manifest policy, launch-state policy, and the observer tool
//     registry
//   - sizes.go launch classes and the CPU and memory each declares
//   - launch_guard.go the reservation a start runs under, carried in its
//     context and in its containers' ai.freeside.reservation label
//   - backend.go the exec.RunnerBackend implementation and its frozen
//     capability declaration
//   - conformance.go pure verifiers for checks 1, 2, 4, and 5, the seeding
//     roles' allowlist, and the seeded-base proof
//   - handoff.go the gate lifecycle: seeding, checks 3-5 sequencing, the
//     lease lifecycle and credential-store observation, and teardown
//   - handoff_roles.go handoffRoles, the one ordered table of handoff roles
//     that names, binds, tears down, and recovers each run object
//   - build_cache_seed.go unpacking a trusted build cache onto a per-run
//     writer volume through a credential-free, network-free seeder
//   - state.go per-launch state volumes (config root, continuity, scratch):
//     creation, seeding, and the observed proof
//   - scratch.go PrepareScratchParent, the start-up sweep of the ward scratch
//     parent
//   - prompt.go PromptFile, the bounded user prompt delivered as a file
//   - input.go operator input files: the manifest rules, the staged archive
//     with byte-for-byte digest checks, and the observed listing proof
//   - staged_volume.go the seeder/observer handshake that fills a read-only
//     writer input volume
//   - instruction.go the Claude instruction bundle composed from the
//     exact-base snapshot, its seeding, and its observation from another VM
//   - stall.go stallWatch, the running writer's stall heartbeat (§5.12),
//     and the CPU time the writer used during a provider silence
//   - memory_pressure.go thrashWatch, which samples a running writer's
//     stats, keeps its latest CPU time for the stall watch, and, when it
//     rereads from disk at its memory limit for MemoryPressureEndWindow,
//     ends the agent's processes so the writer fails as a memory-limit kill
//   - writer_outcome.go the writer's exit-status marker proof and
//     ErrWriterFailed
//   - failure_evidence.go bounded diagnostic output from a failed launch
//   - live_read.go the per-run read-only volume seeded with the static
//     reader binary that the writer's live read runs
//   - live_transcript.go the running-writer registry and the bounded,
//     ownership-checked read of its transcript through that reader for the
//     live view, and the bounded read of a running Codex-lifecycle review
//     container's events file
//   - read_hold.go shared auth-store read holds for a read-only handoff
//   - journal.go the durable handoff record and HandoffJournal seam
//   - cancellation_coverage.go CancellationCoverage, the tasks that predate
//     runtime ownership journaling
//   - task_judgments.go TaskJudgments, the task-owned journal under advisory
//     inference calls
//   - never_launched.go NeverLaunched, the proof that a warded invocation a
//     task Stop covers never reached the runtime
//   - recover.go restart-safe recovery: adopt-or-loss, the orphan audit, and
//     the committed outcome
//   - recover_unmatched.go recovery of a record whose spec digest no longer
//     matches: record-only teardown to a committed loss or cancellation
//   - runtime_release.go releasing a closed run's rig names once the runtime
//     lists no object under them
//   - export_verify.go check 7: safe archive extraction, manifest and digest
//     verification, and the fail-closed output-scanner hook
//   - export_sweep.go startup sweep of export directories whose run's closed
//     record names another directory or none
//   - suite.go the invocable conformance suite: Full (checks 1-5, 7, agent
//     egress probes, two handoff negative probes, and networkless export) plus
//     PreJob
//   - lineup_probe.go one lineup probe call through an image, and the
//     credentials a probe container reads
//   - lineup_probe_home.go a lineup probe on a CLI-held home, mounted
//     read-only under a read hold
//   - claude_model_discovery.go the initialize probe's model report, decoded
//     into an enrollment's discovered model catalog, and the report checks
//     both harnesses share
//   - codex_model_discovery.go the Codex model/list probe's pages, decoded
//     into the same report
//   - antigravity_model_discovery.go the agy models guest, run under a read
//     hold, and its list decoded into the same report, Google's models only
//   - auth_enrollment.go EnrollmentBootstrap, a harness client's first
//     enrollment (§5.4)
//   - auth_adoption.go adopting a flag-era identity's existing store as an
//     enrollment
//   - antigravity_sign_in.go, antigravity_auth_enrollment.go
//     the Antigravity guests (sign-in, trust, sign-in check, tier, run
//     settings) that run the CLI on its home volume without the daemon reading
//     it, and enrollment and re-sign-in over them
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
//   - codex_review.go, codex_review_lifecycle.go,
//     codex_review_lifecycle_owner.go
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
//   - cordoned_review.go the warded Claude and Codex reviews' prompt, result
//     parsing, usage, and outcome re-gates, exported for a cordoned review's
//     source
//   - cordoned_codex_auth.go CodexAccessSnapshot, the refreshed access-only
//     Codex store a cordoned Codex review runs from, read under the same
//     lease and lifetime gates as the warded review's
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
//     the Antigravity usage guest, decoding its answer into the Gemini windows
//     Freeside tracks, and the collector that runs it under a read hold
//   - verification_room.go ProjectImageRoom, networkless recipe runs in the
//     admitted project image (the second os/exec importer)
//   - verification_ownership.go task-bound verification launch ownership,
//     StopRun's owned cleanup, ProveInvocationAbsent's per-invocation
//     absence proof, and ProveInvocationContainersAbsent, the same proof
//     without the quiescence condition for the operator-confirmed release
package ward
