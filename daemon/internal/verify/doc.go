// Package verify is the gauntlet's clean verifier (§5.6, §5.15): it re-runs
// the trusted verification recipe against the exact candidate head in a fresh
// daemon-materialized workspace and emits the evidence channel.
//
// Trust model:
//
//   - Trusted recipe: loaded only from approved control-plane config or the
//     trusted base commit (§5.8). The candidate head's copy is data, compared
//     and risk-flagged on divergence, never executed.
//   - Execution class: the recipe names each command's execution class
//     (project image or macOS host). The caller supplies a room per class, and
//     a missing room fails closed instead of running in another room.
//   - Path applicability: a recipe may scope a command to change sets touching
//     given paths. Those rules live inside the trusted recipe digest, evaluate
//     against the caller's audited change set, and record skipped commands as
//     NotApplicable with a proof rather than a pass.
//   - Exact binding: outputs bind to the trusted recipe's sha256 digest and
//     the exact head SHA; a head missing from the checkout fails closed before
//     any command runs.
//   - Verifier provenance: evidence contains only verifier-authored artifacts
//     (the report and transcript under capture "none"), stamped via
//     domain.NewArtifact, so publish eligibility originates in trusted policy
//     and candidate-planted files cannot enter evidence_snapshot.
//   - Verification-control paths: changes to dependency pins, build
//     entrypoints, lint config, or the recipe path are risk-flagged from the
//     importer's audited change account; gating stays downstream.
//
// Lanes: commands run one at a time unless every applicable command goes to one
// room that allows two at once (LanedRoom) and none asks for history; then up
// to two run, started in recipe order, each in its own workspace. The Result is
// the serial run's. Once a command fails, none after it starts, those before it
// finish, and one after it is canceled, waited for, and left out of the report,
// so the lowest failing ordinal decides. The room settles the runs an earlier
// pass left before any command's time starts. One goroutine does all the work but
// the room call, so the git runner and the progress callback are never shared.
//
// Base comparison: when the command that decides a failed run exited above
// zero in a room that can run it on the base (BaseRoom), Verify runs it once
// more on a fresh workspace of Options.BaseSHA and returns the outcome as
// Result.BaseComparison: passed, failed, or missing with a reason. It starts
// after every lane has ended and after the evidence is built, so it changes
// neither the outcome nor the report, the transcript, or any digest. A command
// that ended with no exit code is not compared. Only a canceled context turns a
// base run into an error.
//
// Progress: an optional Options.Progress callback hears each recipe command
// just before the verifier prepares and runs it, with its index, the recipe's
// command count, and its argv from the trusted recipe. With two lanes an
// earlier command may still be running then. It is display only: it returns
// nothing, carries no command output and no time, and a run's Result is the
// same without it.
//
// Outcome split, matching the importer: integrity violations (invalid options,
// unreadable trusted recipe, head mismatch, room failure) fail closed with
// typed errors and no Result; policy signals accumulate as Findings without
// blocking execution. Git plumbing runs through internal/gitrun's hardened
// process seam, adding verifier-only line-ending and attribute pins while
// keeping this package's error classes and sha1 requirement.
//
// Named residual (§5.6): verification runs candidate test code inside the
// warded verifier (for example, running `go test` runs candidate tests);
// containment is the room's job. ProcRoom is a process-level room for tests
// and bring-up only: it scrubs the environment but cannot deny network or
// filesystem access, so it is a weaker isolation class than a ward room (§5.7)
// and must never silently replace ward isolation.
//
// Layout, by concept:
//
//   - errors.go          fail-closed sentinels for recipe, checkout, and git
//     failures
//   - options.go         Options and defaults (recipe path, caps, timeouts)
//   - recipe.go          recipe format, Command ExecutionClass (§5.7), path
//     rules, and capture modes (§5.15)
//   - applicability.go   change-set command selection and NotApplicable
//     proofs (§6)
//   - source.go          base/evaluated-commit bindings, trusted recipe loading
//     (§5.8), and divergence detection
//   - recipe_at_commit.go CommitReader, bounded recipe reads, and
//     MaterializeCommit, each at one exact commit
//   - gitrunner.go       git plumbing over internal/gitrun with verifier-only
//     pins
//   - materialize.go     head binding and fresh, proven workspace
//     materialization
//   - history.go         verifier-written .git and range variables for commands
//     requesting history
//   - exact.go           MaterializeExact, writing a commit tree as exact
//     object bytes
//   - room.go            Room, EnvRoom, LanedRoom, and BaseRoom seams and
//     observed step results
//   - lanes.go           the recipe's run: lane choice, command order, and the
//     failure rule
//   - base_comparison.go the failed command's one run on the base commit
//   - procroom.go        ProcRoom, weaker process-level room for tests and
//     bring-up
//   - finding.go         FindingKind and risk-flag findings
//   - flag.go            verification-control path class and flagging (§5.6)
//   - evidence.go        verifier-authored report and transcript artifacts
//   - build_cache.go     ward-room build cache setup and report recording
//   - scratch.go         verification scratch parent and startup sweep of
//     stopped-daemon leftovers
//   - verify.go          Verify orchestrator and Result
//
// Lane: gauntlet. See docs/plan.md §5.6 (workspace handoff, import, and clean
// verification), §5.8 (trusted config), and §5.15 (evidence and images);
// decision note devlog/2026-07-17-0035-clean-verifier.md.
package verify
