// Package exec holds the daemon's execution contract: the StageDriver and
// ReviewSource interfaces every driver implements (plan §5.3) and the
// RunnerBackend capability model (§5.7). It is spine-owned and changes only
// through kind:contract work units. It is interfaces, contract types, and
// validation: no provider code, no I/O, no persistence. Three files are
// stated exceptions, each with the reason it lives here:
//
//   - review_instruction.go: ComposeCodexReviewInstructions builds Codex's
//     review-instruction bundle (provider code). The review contract carries
//     its ReviewInstructionBinding, and the engine, the ward, and freesided
//     preflight must produce the same bytes and digest.
//   - usage_claude.go: ExtractClaudeUsage parses Claude's transcript result
//     envelope, or sums its assistant messages' usage when the transcript
//     has none (provider code), shared by exec/claude and the ward's review
//     sources.
//   - materialize.go: Materializer reads stage inputs through the injected
//     InputSource (I/O), because MaterializingStageDriver is the one
//     production start seam: it verifies input digests before a real driver
//     commits an invocation intent.
//
// Moving any of these out of exec is a kind:contract change. Real drivers
// (Claude, CodexGitHubReview) and runner backends land in their own lanes;
// the permanent scripted fakes live in exec/fake.
//
// Every operation is keyed by the daemon-generated domain.InvocationID handed
// to Start/RequestReview, so an external invocation is reconcilable across
// daemon restarts and provider crashes: one committed invocation intent and
// at most one accepted result (§5.3). Collect and Poll are idempotent
// re-deliveries of the committed result; accepting it at most once is the
// caller's job (the Wave 2 engine, durably), never the driver's.
//
// Layout, by concept:
//
//   - status.go             the shared invocation Status vocabulary
//   - driver.go             StageDriver and its StartSpec/StageResult contract (§5.3)
//   - materialize.go        digest-verified immutable stage inputs
//   - review.go             ReviewSource and its ReviewRequest/ReviewResult contract (§5.3)
//   - review_instruction.go the review-instruction binding and Codex bundle composition
//   - summary.go            the bounded StageResult summary (TruncateSummary)
//   - usage.go              UsageMeasurement, the numbers-only usage report
//   - usage_claude.go       Claude transcript usage extraction (ExtractClaudeUsage)
//   - usage_capture.go      ClaudeUsageCapture, the writer's post-turn provider windows
//     and rate-limit events, and its shape validation
//   - capability.go         Capability, RunnerBackend, CheckCapabilities (§5.7)
//   - errors.go             sentinel errors (wrapped with %w)
//
// See docs/plan.md §5.3 (execution and review operation sets, the
// at-most-one-accepted-result guarantee, session durability) and §5.7 (the
// ward's capability model: backends declare, policy states minimums, no
// silent downgrade).
//
// # Conventions
//
// Patterns set here for later lanes to copy (recorded for spine review in the
// Wave 0 exec devlog entry), on top of the domain package's enum and
// validation conventions, which this package follows:
//
//   - Every implementation of a contract interface carries a compile-time
//     assertion (var _ exec.StageDriver = (*fake.StageDriver)(nil)) so a
//     signature drift fails the build, not a test. StageDriver and
//     ReviewSource implementations also call the shared runners in
//     internal/exec/contract from their own tests, using an implementation
//     harness to realize lifecycle scenarios without moving assertions out
//     of the runner.
//   - A typed refusal is a struct error carrying the machine-readable facts
//     (which capabilities are missing) plus an Unwrap to a sentinel, so
//     errors.Is matches the class and errors.As reaches the details; see
//     CapabilityRefusal.
//
// Drivers and validators wrap the sentinel errors with %w, so callers match a
// class with errors.Is. ErrInputUnavailable and ErrPreJobRefused are
// operating-state failures: the durable outbox intent stays pending for a
// later pass and the daemon keeps running, while missing or corrupt admitted
// bytes use their permanent integrity classes. ErrStartHostUnsupported holds
// only its own invocation; an attempt admitted before hosts were recorded
// can't start on this build, and the operator stops its task.
//
// Materialization resolves by digest only; paths and current workspace state
// never enter it. Zero or negative limits are refused rather than read as
// unlimited. Attachments count against neither prompt-role limit: each is
// bounded by its admitted size, and a body that matches its digest but is
// shorter than recorded means the admitted record is wrong. Errors name an
// attachment's index, never its name. Accessors return detached copies, so a
// driver can't rewrite bytes another consumer or replay observes. A nil
// vendor-instruction content is the admitted snapshot of a missing host file,
// not a lookup to perform later.
//
// StartWithInputs owns duplicate arbitration: it serializes concurrent starts
// for one id, calls load at most once for the winning caller, and commits no
// intent when load fails, so a waiting contender may then win.
//
// A review result for a head other than the one expected never gates the
// current head. The request-authority verifier runs before Inspect, so a
// rewritten persisted request fails closed before it can relaunch anything,
// and again before a delivered result satisfies readiness. On a mismatch the
// source tears down what the original request started before reporting the
// contradiction, because the engine never inspects that invocation again and
// a rejected request must not strand a credential-bearing topology. An
// unclassified source failure is a contradiction, never guessed retryable,
// and nil failure usage keeps an unobserved failure distinct from an observed
// zero.
//
// A review request's attachment list enters its authority digest, so a
// rewritten list fails the re-check; an empty list is omitted, which keeps a
// request without attachments in the shape and digest it had before reviewers
// received inputs. Request time is an operational observation, not delegated
// authority. A clean review is an empty Findings list, with no separate
// verdict field to drift from it.
//
// Review instruction sources have one canonical order, so reordering is an
// authority change, not another encoding. In the composed bundle the host
// block is final and globally authoritative, and deeper repository scopes
// override shallower ones before it.
//
// StatusGone is not a terminal outcome: Inspect can observe nothing more, but
// a result committed before the loss stays collectable by invocation id.
// StatusBlocked is terminal: a retry is a new stage carrying the human's
// answer.
//
// MaxSummaryBytes is long enough for an error string or a leading question
// and short enough that agent-controlled text can't balloon a terminal row or
// an attention reason. Questions keep their head; failure text keeps both
// ends, because a wrapped error chain puts its specific cause at the end.
// Both normalize to valid UTF-8 first, so the durable body and an extracted
// summary column agree byte for byte.
//
// Usage telemetry read from a Claude transcript is untrusted agent output,
// and any doubt gives no reading rather than an error. The pinned CLI
// (2.1.332, measured) reports each streamed turn's token counts for that turn
// but total_cost_usd for the session so far, so token counts are summed over
// results and the cost is the last result's; a sum missing a turn would
// under-report, so it yields nothing. In a transcript with no result, the CLI
// (2.1.319) writes one assistant line per content block, each repeating its
// message's usage, so each message id counts once; output_tokens there is the
// stream's starting placeholder, so the partial sum reports output as
// unobserved (devlog/2026-11-20-1017-partial-usage-source.md).
//
// The usage capture's bounds keep a transcript the agent wrote from growing
// the stage result. A CLI token over the length bound drops the whole
// capture, so raise the bound when the CLI adopts a longer name; the pinned
// CLI's tokens are under 20 bytes. Window names follow the rule
// domain.QuotaRefusal applies, so a captured token stays storable as a usage
// window. A reset past year 9999 can't marshal as JSON and is refused as
// malformed. For each window the last rate_limit_event is its latest status,
// so a later allowed event clears an earlier rejection. A quota refusal needs
// no result record, because a refused turn need not finish.
//
// The pinned CLI names the Fable weekly bucket ClaudeFableWindow in its seed
// and events but reports it in get_usage under rate_limits.model_scoped, as
// an array of per-model buckets; the reader maps that entry to the same name
// so the answer, the events, and a refusal describe one window
// (devlog/2026-11-10-1830-claude-fable-window.md). On the setup-token path
// that array holds at most one entry, named from the CLI's allowlist ("Fable"
// or a versioned "Fable 5.1"); anything else there is left out rather than
// sinking the answer's other windows.
package exec
