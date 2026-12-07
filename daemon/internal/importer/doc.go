// Package importer is the gauntlet's hostile importer (§5.6): it validates
// the export helper's manifest and content blobs and writes one or more
// daemon-authored clean commits on a fresh daemon-owned checkout at the
// enforced base SHA. Every handoff byte is untrusted: the importer never
// trusts workspace .git, hooks, config, or agent-written manifests, and
// re-validates every manifest claim before acting on it.
//
// Two channels leave the agent workspace and never mix (§5.6). The
// repo-change channel (manifest.json + blobs/, with the optional opaque
// .freeside-commit-plan.json member) drives commit construction. The optional
// evidence channel (evidence.json + evidence/, §5.15) carries typed,
// provenance-bearing agent artifacts. The importer validates each declared
// media type against the blob's magic bytes and routes valid entries into
// labeled domain AgentClaims on Result, never into an item's evidence snapshot
// and never auto-uploaded. The two stores stay physically separate so an
// evidence digest never resolves against a repo blob or vice versa.
//
// Outcomes split into two classes:
//
//   - Integrity violations fail closed as typed errors (no Result, no
//     commit): unreadable, oversized, or invalid manifests; git-metadata path
//     smuggling; file/directory path conflicts; blob or base violations; and
//     any invalid evidence (malformed manifest, forged provenance,
//     magic/media-type mismatch, or oversized blob). Evidence never produces a
//     waivable finding; it either validates into a claim or fails closed.
//   - Policy violations accumulate as Findings on Result: non-regular changes
//     (§5.6), automation-control (§5.5) and reviewer-instruction (§5.8)
//     paths, allowlist and size limits, path collisions, and best-effort
//     secret matches. All are publish-blocking except reviewer-instruction
//     paths (advisory, surfaced in the PR body, §5.8) and automation-control
//     paths when the bound trust profile sets candidate_automation_changes to
//     advisory (§5.5; Policy.CandidateAutomationChanges).
//
// Publish-blocking findings still produce a commit when the tree can
// faithfully represent the candidate: §5.5 routes blocked changes through
// control-plane change, which needs the imported commit, and §12 blocks
// publication rather than import (the publication gate consumes
// Result.Findings). The commit is withheld only when the tree cannot represent
// the candidate or a decoded commit-plan secret must block fallback: a changed
// non-regular entry, an invalid_path entry, a needed-but-omitted blob, or a
// commit-plan secret (FindingKind.blocksCommit).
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
//   - errors.go      fail-closed sentinels
//   - finding.go     FindingKind enum, Finding, blocking dispatch
//   - options.go     Options, Policy, defaults
//   - handoff.go     manifest intake: capped read, strict decode, re-validation
//   - evidence.go    optional evidence channel intake, magic/type checks, and
//     claim routing
//   - review_guide.go the reserved review-guide entry: its strict decoder
//     (shared with the engine), trims that fit it to its caps, omission of
//     a file over its read bound, and the claim's binding to the built
//     commit
//   - commit_plan.go opaque plan intake, tolerant decoded-string secret pass,
//     strict V1 validation, exact-cover resolution, and tree-order checks
//   - plan_check.go  read-only CheckCommitPlan and PlanProblemCode (decides
//     nothing for Import)
//   - message.go     versioned publishing-message screening rules
//   - paths.go       structural path gates (git-component injection,
//     file/directory conflicts)
//   - blobs.go       blob store audit and content verification
//   - open.go        no-follow, non-blocking opens relative to a pinned
//     directory fd
//   - change.go      ChangeKind enum and derived Change shapes
//   - gitrunner.go   importer methods over internal/gitrun (no hooks, no
//     user/system/workspace config, scratch index, pinned identity, no
//     working-tree materialization)
//   - commit.go      scratch-index tree and atomic multi-commit build with
//     exact-tree cross-check and compare-and-swap ref move
//   - derive.go      change derivation against enforced base (the manifest is a
//     full snapshot; changes never come from workspace parentage)
//   - ignored.go     exact-base ignore matching for untracked additions;
//     excluded content never enters construction, and only findings about that
//     absent content drop
//   - importer.go    Import orchestrator and Result
//   - policy.go      §5.5/§5.8 path classes, declared-scope allowlist, and
//     size policy
//   - trustconfig.go Policy.WithProtectedPaths, which widens policy by the
//     repository's trust-anchored protected paths, and the profile's
//     commit-plan, message-ruleset, and automation-change stances
//   - collision.go   case- and Unicode-normalization collisions on
//     case-insensitive checkouts (reference deployment is APFS)
//   - secrets.go     best-effort secret scan of added/modified text (§5.4),
//     reporting rule and line, never bytes
//
// Lane: gauntlet. See docs/plan.md §5.4–§5.8 and the export package (the
// manifest+blob wire contract's producer).
package importer
