# Fix Dead Writer-Start Assertion in Ward Handoff Test

## Bottom Line

Replaced the dead `"start "+names.Agent` check in
`TestHandoffRejectsNetworkReplacementBeforeWriterStart`
(`daemon/internal/ward/handoff_test.go`) with
`fx.rt.callIndex("start-container "+names.Agent) >= 0` (#4164, found during
the second-half ward comment audit in
`devlog/2026-12-05-1711-ward-comment-audit-second-half.md`). The change
modifies what a Tier A gate refusal test asserts, so it stays Tier A work
under `AGENTS.md` (Assurance Tiers, Classification) and keeps the full
refute-first, fresh-context review, and mandatory decision-note bar.

## Decisions

- **Use `fx.rt.callIndex("start-container "+names.Agent) >= 0`.** Chose
  `fakeRuntime.callIndex` over updating the string inside
  `slices.Contains(fx.rt.calls, ...)` because `callIndex` acquires
  `fx.rt.mu` while reading `fx.rt.calls` and matches the existing
  `"start-container "` assertions elsewhere in
  `daemon/internal/ward/handoff_test.go`. `fakeRuntime.StartContainer`
  records `"start-container <id>"` under `f.mu` before any error or hook
  checks, so the check detects any attempted writer start with
  `names.Agent`.
- **Keep production code and other tests unchanged.** A search across
  `daemon/internal/ward/` confirmed line 589 of `handoff_test.go` was the
  only `"start "` call lookup; the other `slices.Contains(fx.rt.calls, ...)`
  checks already match `fakeRuntime`'s recorded verbs (such as
  `"create-container "` in `CreateContainer`).

## Assurance

- **Tier A classification:** Although `_test.go` files alone do not classify
  a change as Tier A by path, `TestHandoffRejectsNetworkReplacementBeforeWriterStart`
  guards a Tier A ward egress refusal gate (preventing writer execution on a
  replaced provider network). Changing what a Tier A gate test asserts keeps
  the Tier A bar (`AGENTS.md`, Assurance Tiers, Classification).
- **Refute-first check (reverted mutation):** Temporarily mutating
  `case evidenceForeign:` in `Handoff` (`daemon/internal/ward/handoff.go`)
  to call `_ = b.rt.StartContainer(ctx, names.Agent)` immediately before
  returning `CheckAgentEgress` proved the bug and fix:
  - Before the fix, `TestHandoffRejectsNetworkReplacementBeforeWriterStart`
    passed despite the writer starting on the replaced network.
  - After the fix, the same mutation failed the test with
    `"writer started after the provider network was replaced"`.
  - After reverting `daemon/internal/ward/handoff.go` (empty diff confirmed),
    the test and full daemon checks passed.
- **Fresh-context pre-push review:** A read-only reviewer in a fresh context
  inspected the fixed diff against `handoff_test.go`, `runtime_fake_test.go`,
  `handoff.go`, and `egress.go` and returned `no findings`.

## Revisit When

`fakeRuntime.StartContainer` changes its recorded call format or uses a
typed call record instead of formatted strings.
