// Package runnerio holds the runner-neutral types, inputs, instruction bundle
// composition, redacting credentials, run reports, recovery outcomes, handoff
// spec shapes, and container sizing shared across runner backends without
// depending on a VM runtime.
//
// # Files
//
// Layout, by concept:
//
//   - errors.go the Check vocabulary and typed ConformanceFailure
//   - check_failure.go a ConformanceFailure as the domain's screened handoff
//     check record
//   - rootwalk.go WalkRoot, raw relative-name traversal under an os.Root
//   - sizes.go launch classes and the CPU and memory each declares
//   - input.go operator input files and the manifest rules
//   - prompt.go PromptFile, the bounded user prompt delivered as a file
//   - instruction.go the Claude instruction bundle composed from the
//     exact-base snapshot
//   - setup_token.go the redacting Claude SetupToken
//   - codex_auth.go CodexAuthMode and CodexAccessSnapshot, the refreshed
//     access-only Codex store and its inspection
//   - credential.go the enrollment bootstrap, the setup-token read and
//     integrity results, and the lease and store errors they share
//   - acp_writer.go the ACP writer launch the daemon derives from its
//     admission, the evidence a run returns for it, and CheckACPWriterEnd, the
//     one rule for whether that evidence proves that launch
//   - secret_run.go the check that text carries a run of a secret
//   - claude_answer.go the pass or refusal a Claude CLI answer carries, and
//     the bounds on the text quoted from one
//   - model_report.go the models a CLI reports and the checks on them
//   - usage_collector.go the usage collector interface and its answers
//   - reports.go output scan refusals, failure evidence, stall reports, and
//     writer/journal sentinel errors
//   - recovery.go RecoveryOutcome and RecoveryResult
//   - spec.go HandoffSpec, HandoffResult, and their validation: pinned image
//     refs, credential mounts and manifest policy, launch-state policy,
//     vendor instructions, and workspace seeds
package runnerio
