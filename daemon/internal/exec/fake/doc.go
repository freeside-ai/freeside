// Package fake holds the permanent scripted fakes of the exec contract
// (plan §5.3): first-class fixtures every lane tests against, not throwaway
// mocks. Names stutter deliberately (fake.StageDriver implements
// exec.StageDriver), following httptest.
//
// Determinism is structural: scenarios are scripted by invocation id before
// Start or RequestReview, and progression is call-step-counted (delays count
// Inspect or Poll calls, never clocks), with no goroutines, no randomness,
// and ctx ignored. A mutex keeps the fakes safe under concurrent callers (the
// engine's tests) without affecting single-caller determinism.
//
// # Durability and Restart Boundary
//
// Crash scenarios split the §5.3 boundary into three durable facets (scripted
// scenarios, committed invocation intents, and committed results) against one
// transient facet (per-invocation session progress, lost on crash or restart).
// A session lost before any result leaves ErrNoResult; see exec for StatusGone
// and Collect/Poll redelivery rules.
//
// Persistence is opt-in: NewStageDriver and NewReviewSource stay in memory,
// while NewStageDriverAt(dir) and NewReviewSourceAt(dir) persist the three
// durable facets to atomic-rename JSON files under dir and reload them on
// construction. Reconstructing from dir is the restart boundary: intents
// without a committed result read as lost while committed results remain
// collectable by id. On-disk state is clock-free (no timestamps, sorted map
// keys), so equal runs write byte-identical files. Each mutator commits its
// in-memory change and durable write together, panicking on persistence
// failure (unwritable dir, full disk) rather than leaving half-committed state.
//
// Paired with the store's inbox/outbox ledger (plan §5.9), these fakes form
// the provider half of the effectively-once boundary.
// TestDaemonRecoversAcrossSIGKILL (cmd/freesided/kill_recovery_test.go) reuses
// NewStageDriverAt's dir across a real SIGKILL and restart, and daemoncompose
// builds scenario-daemon fakes the same way
// (internal/daemoncompose/scenario_compose.go).
//
// # Scripting Rules
//
// An outcome outside AllOutcomes (including "") makes Inspect return an error
// once pending and running inspects are spent; OutcomeBlocked and
// OutcomeCancel are stage-only and fail the same way on review scripts. Cancel
// of a lost stage session is a no-op. A review result's BaseSHA, Admission,
// InstructionDigest, and CompletedAt default to the request's values
// (RequestedAt for CompletedAt) when empty; setting them explicitly models a
// source returning another value.
//
// Layout, by concept:
//
//   - stagedriver.go     fake.StageDriver and StageScript
//   - reviewsource.go    fake.ReviewSource and ReviewScript
//   - persist.go         durable-state load and atomic-write helpers
//   - runnerbackend.go   fake.RunnerBackend, a capability-declaring value
//   - clone.go           slice and location clones keeping results value-identical
//   - reviewadmission.go fixed valid review admission snapshot and AdmitReview hook
package fake
