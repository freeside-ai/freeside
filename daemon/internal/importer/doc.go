// Package importer is the gauntlet's hostile importer (§5.6): it
// validates the export helper's manifest and content blobs and produces
// one or more daemon-authored clean commits on a fresh daemon-owned checkout at
// the enforced base SHA. Every handoff byte is untrusted: the importer
// never trusts workspace .git, hooks, config, or agent-written
// manifests, and re-validates everything the manifest claims before any
// of it can influence the import.
//
// Exactly two channels leave the agent workspace and never mix (§5.6).
// The repo-change channel (manifest.json + blobs/, with the optional opaque
// .freeside-commit-plan.json metadata member) drives commit construction. The
// evidence channel (evidence.json + evidence/, plan
// §5.15) carries typed, provenance-bearing agent artifacts; it is
// optional. Valid entries route into labeled domain AgentClaims on the
// Result (never an item's evidence snapshot, never auto-uploaded); the
// declared media type is validated against blob magic bytes. The two
// stores stay physically separate, so an evidence digest never resolves
// through a repo blob or vice versa.
//
// Outcomes split into two classes, deliberately:
//
//   - Integrity violations fail closed as typed errors (no Result, no
//     commit): an unreadable, oversized, or invalid manifest, a path
//     smuggling a git-metadata component, a path that is both a file
//     and a directory, blob and base violations, and any invalid
//     evidence (a malformed evidence manifest, forged provenance, a
//     content/media-type magic mismatch, or an oversized evidence
//     blob). Evidence has no waivable-finding class: it is agent context
//     that either validates into a claim or fails the import closed.
//   - Policy violations accumulate as Findings on the Result: §5.6's
//     non-regular change class, §5.5 automation-control and §5.8
//     reviewer-instruction paths, allowlist and size policy, path
//     collisions, and best-effort secret matches. All lift as
//     publish-blocking except reviewer-instruction paths, which lift as
//     advisory (§5.8, revision 42) and publish surfaced in the PR body,
//     and automation-control paths, which lift as advisory only when the
//     bound trust profile's candidate_automation_changes is advisory
//     (§5.5; Policy.CandidateAutomationChanges).
//
// Publish-blocking findings still produce the commit when the tree can
// faithfully represent the candidate: §5.5 routes blocked changes
// through control-plane change, which needs the imported commit to
// exist, and §12 forbids such changes reaching publication, not import;
// the publication gate consumes Result.Findings. The commit is withheld
// only when the tree cannot faithfully hold the candidate, or when a decoded
// commit-plan secret must prevent fallback: a changed non-regular kind, an
// invalid_path entry, a needed-but-omitted blob, or a commit-plan secret
// (FindingKind.blocksCommit is the dispatch).
//
// Two facts from outside the package shape the policy. CI runs a changed
// automation-control path with implicit GITHUB_TOKEN and OIDC authority even
// when the change names no secret, so the path itself is the finding.
// Production composition calls ValidatePathPatterns on the operator's
// allowlist before a writer starts, so a malformed glob fails there instead of
// stranding a finished export in an import that retries forever.
//
// Layout, by concept:
//
//   - errors.go   fail-closed sentinels
//   - finding.go  FindingKind enum, Finding, the blocking dispatch
//   - options.go  Options and Policy with defaults
//   - handoff.go  manifest intake: capped read, strict decode,
//     re-validation at the trust boundary
//   - evidence.go the evidence channel: optional manifest intake, magic/
//     type validation, and routing into labeled agent claims
//   - review_guide.go the reserved review-guide entry: its strict decoder,
//     shared with the engine, the trims that fit it to its caps, the
//     omission of a file over its read bound, and the claim's binding to
//     the built commit
//   - commit_plan.go the opaque plan intake, tolerant decoded-string secret
//     pass, strict V1 validation, exact-cover resolution, and tree-order checks
//   - plan_check.go read-only CheckCommitPlan convenience entry point and
//     PlanProblemCode registry (decides nothing for Import)
//   - message.go the built-in versioned publishing-message screening rules
//   - paths.go    structural path gates (git-component injection,
//     file/directory conflicts)
//   - blobs.go    blob store audit and content verification
//   - open.go     no-follow, non-blocking opens of handoff files and
//     directories, relative to a pinned directory descriptor
//   - change.go   ChangeKind enum and the derived Change shapes
//   - gitrunner.go  importer methods over internal/gitrun's hardened process
//     seam; no hooks, no user/system/workspace config, scratch index, pinned
//     identity, no working-tree materialization
//   - commit.go   scratch-index tree and atomic multi-commit construction with
//     the exact-tree acceptance cross-check and one compare-and-swap ref move
//   - derive.go   change derivation against the enforced base (the
//     manifest is a full snapshot; what changed is computed here, never
//     taken from workspace parentage)
//   - ignored.go  exact-base ignore matching for untracked additions (regular
//     files, symlinks, and nested repositories); excluded content never enters
//     construction, and only findings about that absent content drop
//   - importer.go the Import orchestrator and Result
//   - policy.go   §5.5/§5.8 path classes, the declared-scope
//     allowlist, and size policy over the change set
//   - trustconfig.go Policy.WithProtectedPaths: widening by the repository's
//     trust-anchored protected-path configuration, and the profile's
//     commit-plan, message-ruleset, and automation-change stance
//   - collision.go  case- and Unicode-normalization-fold collisions on
//     a case-insensitive checkout (the reference deployment is APFS)
//   - secrets.go  best-effort secret scan of added/modified textual
//     content (§5.4), findings by rule and line, never the bytes
//
// Lane: gauntlet. See docs/plan.md §5.4–§5.8 and the export package
// (the manifest+blob wire contract's producer).
package importer
