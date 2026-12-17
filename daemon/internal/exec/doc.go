// Package exec holds the daemon's execution contract: StageDriver,
// ReviewSource (docs/plan.md §5.3), and the RunnerBackend capability model
// (§5.7). It is spine-owned; contract changes require kind:contract work
// units. It holds interfaces, contract types, and validation only (no provider
// code, I/O, or persistence), with three stated exceptions whose removal is
// also a kind:contract change:
//
//   - review_instruction.go: ComposeCodexReviewInstructions (provider code),
//     kept here so the review contract carries ReviewInstructionBinding and
//     the engine, ward, and freesided preflight produce identical bytes and
//     digests.
//   - usage_claude.go: ExtractClaudeUsage (provider code), parsing Claude's
//     transcript result envelope or summing assistant-message usage when
//     absent; shared by exec/claude and the ward's review sources.
//   - materialize.go: Materializer (I/O via injected InputSource), because
//     MaterializingStageDriver is the one production start seam that verifies
//     input digests before a real driver commits an invocation intent.
//
// Production implementations live in exec/stage and exec/claude (Claude stage
// driver), exec/codex and exec/antigravity (the judges of the cordoned Codex
// and Antigravity reviews' proof launches), and ward.CodexReviewSource, which
// serves Codex and Claude review as one type configured per provider.
// Permanent scripted fakes live in exec/fake.
//
// Every operation is keyed by the daemon-generated domain.InvocationID passed
// to Start or RequestReview so invocations stay reconcilable across daemon
// restarts and provider crashes: one committed intent and at most one accepted
// result (§5.3). Collect and Poll re-deliver that result idempotently;
// accepting it at most once is the engine's durable job, never the driver's.
//
// Layout, by concept:
//
//   - status.go             invocation Status vocabulary
//   - driver.go             StageDriver, StartSpec, and StageResult (§5.3)
//   - materialize.go        digest-verified immutable stage inputs
//   - review.go             ReviewSource, ReviewRequest, and ReviewResult (§5.3)
//   - review_instruction.go review-instruction binding and Codex bundle builder
//   - summary.go            bounded StageResult summaries
//   - usage.go              UsageMeasurement (numbers-only usage report)
//   - usage_claude.go       Claude transcript usage and quota-refusal parsing
//   - usage_capture.go      ClaudeUsageCapture windows, rate-limit events, and
//     its shape validation
//   - capability.go         Capability, RunnerBackend, and CheckCapabilities (§5.7)
//   - errors.go             sentinel errors
//
// See docs/plan.md §5.3 (operation sets, session durability) and §5.7
// (backends declare capabilities, policy states minimums, no silent downgrade).
//
// # Conventions
//
// Alongside domain's enum and validation conventions, this package sets two
// patterns (devlog/2026-07-13-1957-exec-interfaces.md):
//
//   - Each implementation of a contract interface carries a compile-time
//     assertion, such as var _ exec.StageDriver = (*fake.StageDriver)(nil),
//     so signature drift fails the build, not a test. StageDriver and
//     ReviewSource implementations also run internal/exec/contract suites
//     through a harness that drives lifecycle scenarios while keeping
//     assertions in the runner.
//   - Typed refusals (see CapabilityRefusal) carry machine-readable details
//     and Unwrap to a sentinel so errors.Is matches the class and errors.As
//     reads the facts.
//
// # Errors
//
// Drivers and validators wrap sentinels with %w so callers can match them with
// errors.Is. ErrInputUnavailable and ErrPreJobRefused are operating-state
// failures: the durable outbox intent stays pending for a later pass and the
// daemon keeps running, while missing or corrupt admitted bytes use permanent
// integrity classes. ErrStartHostUnsupported holds only its own invocation: an
// attempt admitted before hosts were recorded can't start on this build, and
// the operator stops its task.
//
// # Materialization
//
// Materialization resolves by digest only (never paths or workspace state) and
// refuses zero or negative limits rather than treating them as unlimited.
// Attachments count against neither prompt-role limit: each is bounded by its
// admitted size, a shorter digest-matching body means the admitted record is
// wrong, and errors name the attachment's index, never its name. Accessors
// return detached copies so a driver can't rewrite bytes another consumer or
// replay observes. A nil vendor-instruction content is the admitted snapshot
// of a missing host file, not a lookup to perform later.
//
// StartWithInputs owns duplicate arbitration: it serializes concurrent starts
// per id, calls load at most once for the winning caller, and commits no
// intent when load fails so a waiting contender may then win.
//
// # Reviews
//
// A review for a head other than the expected one never gates the current
// head; a clean review is an empty Findings list, with no separate verdict
// field to drift from it. Unclassified source failures are contradictions
// (never guessed retryable), and nil failure usage keeps an unobserved failure
// distinct from an observed zero.
//
// Request-authority verification runs before Inspect (failing closed on a
// rewritten persisted request before it can relaunch anything) and again
// before a delivered result satisfies readiness. On mismatch, the source tears
// down what the original request started before reporting the contradiction,
// because the engine never inspects that invocation again and a rejected
// request must not strand a credential-bearing topology. Attachment lists
// enter the authority digest (empty omitted to preserve the pre-attachment
// shape and digest); RequestedAt is an operational observation, not delegated
// authority.
//
// Review instruction sources have one canonical order, so reordering is an
// authority change rather than another encoding. In the composed bundle,
// deeper repository scopes override shallower ones, and the host block is
// final and globally authoritative.
//
// # Statuses and Summaries
//
// StatusGone is not terminal: Inspect can observe nothing more, but a result
// committed before the loss stays collectable by invocation id. StatusBlocked
// is terminal: a retry is a new stage carrying the human's answer.
//
// MaxSummaryBytes bounds agent-controlled text in terminal rows and attention
// reasons while fitting an error string or leading question. TruncateSummary
// keeps the head (for questions); TruncateFailureSummary keeps both ends (for
// wrapped error chains whose specific cause sits at the end). Both normalize to
// valid UTF-8 first so durable bodies and extracted summary columns match byte
// for byte.
//
// # Claude Usage
//
// Transcript telemetry is untrusted agent output: any doubt yields no reading
// rather than an error. The pinned CLI (2.1.332, measured) reports per-turn
// token counts but cumulative total_cost_usd, so token counts are summed
// across results while cost comes from the last result (a sum missing a turn
// would under-report, so it yields nothing). Without a result, the CLI
// (2.1.319) emits one assistant line per content block repeating its message's
// usage, so each message id counts once; output_tokens there is the stream's
// starting placeholder and stays unobserved
// (devlog/2026-11-20-1017-partial-usage-source.md).
//
// Usage-capture bounds keep agent transcripts from growing the stage result.
// Any CLI token longer than maxClaudeUsageTokenBytes drops the whole capture;
// raise that bound when the CLI adopts a longer name. Window names follow
// domain.QuotaRefusal's rule so captured tokens stay storable as usage
// windows, and resets past year 9999 are refused because JSON can't marshal
// them. For each window, the last rate_limit_event sets its status (a later
// allowed event clears an earlier rejection); a quota refusal needs no result
// record because a refused turn need not finish.
//
// The pinned CLI names the Fable weekly bucket ClaudeFableWindow in its seed
// and events, but reports it in get_usage under rate_limits.model_scoped as an
// array of per-model buckets; the reader maps that entry to ClaudeFableWindow
// so answers, events, and refusals share one window
// (devlog/2026-11-10-1830-claude-fable-window.md). On the setup-token path,
// that array holds at most one entry from the CLI's allowlist ("Fable" or a
// versioned "Fable 5.1"); anything else is left out rather than sinking the
// answer's other windows.
package exec
