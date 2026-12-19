# Run The Codex Implementation Stage On Cordon

Scope: #408, Tier A. Builds on #406 (#4915, pinned Codex writer admission)
and #407 (#4919, native access-only relay and `CodexWrite`). Companion
issues: #4925 (cordoned Codex exact-resume), #873 (continuation
compatibility, merges-after), #4905 (installed review), #4908
(preparation), and #4909 (attended real task).

## Owner Decision: Fresh-Only Writer, Exact Resume Split To #4925

Before writing code, the offline Darwin probe against the pinned
`codex-cli 0.177.4`
(`sha256:6d04966587a2a8e4673cb93d1e2ea42c750b272b30abfa03c69e70a32012dd53`,
recorded in #408 comment #7858856106) proved that the pin cannot satisfy
`docs/plan.md` §5.8 exact resume:

- `codex exec fork` rejects `--session-id` and `-c thread_id=...`, so the
  daemon cannot journal a chosen successor UUID before launch.
- Codex silently accepts a poisoned rollout JSONL (swapped
  `base_instructions`, appended `developer` messages, edited `world_state`
  that suppresses the fresh instruction bundle, and mismatched
  `session_id`).
- Under Freeside's real cordon rules, supervisor, and relay, a predecessor
  command rewrote its own `base_instructions` and the forked successor
  sent the planted prompt. Even restricting `$CODEX_HOME/sessions` writes
  to the Codex binary fails because `apply_patch` runs inside the Codex
  binary's own process (#407).

On 2026-12-19 the owner chose Option 1: ship #408 fresh-only
(`SessionOneShot`, `--ephemeral`, no `LaunchCapExactResume`, refusing
`resume` and `fork` with typed failures) and split cordoned Codex
exact-resume into #4925. Neither `ClaudeWardAdapter` nor
`CodexImplementationAdapter` declares `LaunchCapExactResume` today, and
§5.8 already records cordoned same-invocation resume as not yet built.

## Trust Boundaries And Design Choices

**Provider selection comes from authenticated admission, never lineup or
model.** `exec.StartSpec` stays unchanged (no shared `StageDriver`
contract churn). `admissionauth.Authority` implements
`stage.HarnessAuthority.AdmittedHarness`, reading the recorded admission's
`AgentBinding.HarnessClient`. `stage.Driver` stores `Harness` on the
durable intent (`PromptCodexCordonV1`, updating `stage.IntentFormat`) and
re-verifies `intent.Harness == admittedHarness` on every `regate`,
preserving one intent owner per invocation and backward-compatible replay
of legacy Claude intents.

**Daemon host only.** Named execution-host launchers refuse
`-cordon-codex-cli` (`cordonhost/launcher.go`), so `codex_writer_admission.go`,
`engine/admission.go` (`signedInHosts`), `cordonGate`, and
`CordonAdapterProof` all restrict Codex writers to `domain.DaemonHostID`.
On mixed hosts, Codex implementation is offered only on `daemon`; a named
host alone is refused.

**Per-vendor egress, host instructions, credentials, and proofs.**
- `engine.AgentSelection.VendorEffectiveEgress` separates Codex
  (`chatgpt.com:443`) from Claude (`ProviderEndpoints`) without combining
  either vendor's permissions.
- `engine.AdmissionEnvironment.VendorInstructionsFor` resolves host
  instructions for the admitted vendor after agent admission and never
  falls back from Codex to Claude's `VendorInstructions`.
- `cordon.Backend.CodexWrite` accepts `HostInstructions` and composes the
  exact trusted-base repository `AGENTS.override.md` / `AGENTS.md` files
  plus admitted host instructions (or explicit absence) into the read-only
  bundle linked at `$CODEX_HOME/AGENTS.md`, while `-c project_doc_max_bytes=0`
  and `-c skills.include_instructions=false` suppress workspace overrides.
- `cordonGate.Launch` branches on `binding.HarnessClient` before reading
  any Claude setup token, reading the Codex access-only snapshot for the
  admitted identity and generation (resolving the OAuth generation's
  `AuthStoreVolume` from the store, since canonical OAuth
  `AdmissionAgentBinding.AuthStoreVolume` is empty).
- `CordonAdapterProof` proves `CodexImplementationAdapter` separately via
  `CodexWrite` and `codex.JudgeCordonWriterConformance`, and resolves
  multi-role vendor candidates via `ProveSelectedAdapterForRoles` so a
  mixed lineup proves both vendors and a broken Codex implementer line
  cannot withdraw Claude remediator or reviewer coverage.

**Bounded Codex completion gate before import.** A zero exit code alone
cannot accept a Codex candidate. `codex.ValidateWriterTranscript` runs via
`stage.ExportCompletionValidator` on both live export and recovery before
`finish`: it requires valid bounded UTF-8 JSONL with no duplicate keys,
exactly one `thread.started` with a non-empty `thread_id`, no conflicting
thread or turn IDs, matched `turn.started`/`turn.completed` pairs with no
open trailing turn, no `turn.failed` or `error` event, and a non-empty
final `agent_message`. Usage extraction records `UsageSourceAdapterTranscript`
metrics best-effort with `ClaudeUsageCapture == nil` and never gates
success.

## Refute-First Review Record

An independent fresh-context Gemini 4 Neon (high thought level) adversarial
review exercised the credential-leak, returned-object, instruction-isolation,
and mixed-lineup surfaces before push.

**Confirmed and fixed:**

- `composePreflight` panicked on `codex_writer_credentials` because
  `newCompositionManifest` did not register the check before
  `evaluateComposition` wrote to it. Fixed by registering
  `codex_writer_credentials` after agent selection and adding a
  `composePreflight` regression test.
- `CordonAdapterProof.servedLaunches()` included `cordonedCodexWriterProof`
  unconditionally whenever a Codex CLI was pinned, which would block CLI
  update adoption, confirmation, and `ProveHeld` on Claude-implementer plus
  Codex-reviewer daemons. Fixed by gating `cordonedCodexWriterProof` in
  `launchProofs` on whether the lineup selects Codex for `implementer` (via
  `roleLineClient` and `treeHasCodexWriterAdapter`).
- `ProveSelectedAdapterForRoles` let a Codex role suppress a broken Claude
  role's conformance failure and could attribute an unknown enrollment on
  one role to another vendor. Fixed by resolving each role's vendor from its
  enrollment or allowlist route and separating own-vendor errors from
  unknown-vendor errors.
- Codex implementer `AuthStoreVolume` paths were omitted from
  `ForbiddenHostPaths` for host-instruction snapshotting, allowing
  `-review-instructions` aliasing an implementer's `auth.json` to pass
  preflight and admission. Fixed in preflight, startup
  `codexForbiddenInstructionPaths` (enabled Codex OAuth identities only,
  skipping retired identities whose `auth.json` may no longer exist on disk),
  and per-admission `stageInputSnapshotForVendor`.
- Minor edge fixes folded across the review rounds: `signedInHosts` preserves
  a `daemon` host-closed hold when `daemon` is closed and a named host is
  open; `composeCodexInstructions` rejects invalid UTF-8 in repo or host
  files; `commitPreJournalCancellationLocked` uses `providerDisplayName`;
  `CheckCodexArgs` refuses standalone `"--"`; `readVerifiedEvidenceBlob`
  bounds reads with `io.LimitReader`; `evaluateCodexWriterCredentials`
  forwards `CodexWriterIdentityID`; `adapterProofSubstitute` checks egress
  for the substitute's client vendor.

**Disproved by check (guards held):**

- Codex writer touching Claude setup tokens or `ReviewProvider` credentials:
  `cordonGate.prepareLaunch` switches on `binding.HarnessClient` before
  reading setup tokens, and `reviewCredential` refuses non-Claude providers.
- Codex writer launching on a named host: refused across admission,
  `cordonGate`, and `CordonAdapterProof`.
- Bypassing `HarnessAuthority`, legacy intent replay, or tampered
  `intent.Harness`: `providerFor` requires `HarnessAuthority` when
  multi-provider is configured, and `regateWithCurrentPolicy` rejects
  `intent.Harness != admittedHarness`.
- Malformed, truncated, oversized (>64 KiB line), duplicate-key,
  conflicting, or failed-turn Codex JSONL transcripts on live export and
  recovery: rejected fail-closed by `ValidateWriterTranscript` via
  `ExportCompletionValidator`; usage stays best-effort with
  `ClaudeUsageCapture == nil`; cancellations exit before export validation.

## Evidence And Outstanding Live Checks

- Verified offline on macOS against `codex-cli 0.177.4`
  (`6d04966587a2a8e4673cb93d1e2ea42c750b272b30abfa03c69e70a32012dd53`) and
  `codex-cli 0.179.0`
  (`dff4bebb18d09865a49a8175b4872cbeebeef752e60cdce0d061fa94ad5ab7bf`)
  with a synthetic snapshot and loopback stand-in provider (no live
  sign-in, network, or subscription spend).
- Production use stays gated behind opt-in live conformance
  (`TestLiveCordonedCodexWriterConformance`), preparation (#4908), the
  attended real task (#4909), and the operator mark.
- Revisit continuation compatibility integration once #873 merges (before
  #408 lands) and revisit exact resume in #4925.
