# Remove the Discarded Commit-Plan Scans

## Bottom Line

`scanCommitPlanStrings` (`daemon/internal/importer/commit_plan.go`) now
stops calling `scanText` once it has a finding. It still reads every JSON
token to the end and still returns no finding for a malformed or
multi-value document. Its output is unchanged. Tier A work, since
`daemon/internal/importer/` is on the Tier A path list (#4054).

## Decision

- **Chose removing the post-hit `scanText` calls over keeping them for
  uniform cost.** The calls discarded their result, and `scanText`
  (`daemon/internal/importer/secrets.go`) is pure: no state, no I/O. The
  comment that once explained them went in #4029, and the importer
  comment audit (`devlog/2026-12-04-1422-importer-comment-audit.md`)
  filed them as #4054.
- **Uniform-cost scanning doesn't apply here.** The agent wrote
  `.freeside-commit-plan.json`, so timing tells it nothing it doesn't
  already hold. The finding's `Detail` already names the 1-based string
  ordinal of the first match. The function already returns early on
  invalid UTF-8 and on the first syntax error. And `scanText` isn't
  constant-time, so the extra calls never made the cost uniform.
- **The whole-document token walk stays.** A finding counts only for a
  single, well-formed JSON value, so the walk must reach `io.EOF` after
  the first hit. `TestScanCommitPlanStringsReportsOnlyTheFirstSecretYetReadsTheWholeDocument`
  fails if a later change returns at the first hit.

## Refute-First and Review

- **Old and new agree on 300,000 generated inputs.** A scratch test ran
  the base revision's function beside the new one over random well-formed
  and malformed documents, 56,169 of them with a finding, and compared
  every result. No divergence. The scratch test was deleted.
- **An early return at the first hit is caught.** Mutating the function
  to return at its first finding failed the new test and
  `TestScanCommitPlanStringsIgnoresADocumentWithASecondValue`.
- **Fresh-context review: no findings.** One reviewer with the
  pre-push-review brief confirmed `scanText` is pure, the walk is intact,
  and the new test's expected ordinal is right (object keys count as
  strings).

Revisit when the commit-plan file stops being agent-authored, or when a
scan's cost starts to reveal something the scanned author doesn't know.
