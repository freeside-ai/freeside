# Claimant Rule for Closing PRs and the App's Account ID

## Bottom Line

Planning for #1738 settled two questions the claimant rule left open, and
the owner let both stand. An open PR that closes a unit counts as a claim
only when its author would count as a marker author, with the Freeside App
included. `trackercollect` learns the App's numeric account ID from a flag
whose default names this repository's App. Both extend decision 10 in
`devlog/2026-11-12-1014-spec-comment-edit-in-place.md`, which set the
marker rule.

## Decisions

1. **Closing PRs follow the marker author rule.** Chose to count an open
   PR that closes a unit only when its author association is `OWNER`,
   `MEMBER`, or `COLLABORATOR`, or its author is the project's Freeside
   App, over counting every closing PR whoever opened it. The repository is
   public, so before this rule anyone, a fork included, could occupy a unit
   by opening a PR with a close keyword, while the same person's claim
   comment was already ignored. The App is included because it opens this
   repository's PRs already: GitHub reports `freeside-bennelsonweiss[bot]`
   on #4018 and #3591 with association `CONTRIBUTOR`, so the three
   associations alone would drop Freeside's own publications. Any other
   closing PR is reported, as `untrusted-pr-author` in `trackercollect`,
   rather than silently dropped.
2. **The App's account ID comes from a flag with a default.** Chose
   `--app-account-id N` on every mode that reads claims, defaulting to
   308829240, the account ID of `freeside-bennelsonweiss[bot]`, with `0`
   trusting no App. A stale default fails safe: if the App is registered
   again, its markers and PRs read as untrusted and are reported, never
   counted. The README gives the lookup command.
3. **An App marker must be a daemon claim whatever its association.** The
   implementation checks the App's account ID before the association, so a
   release or reservation from the App is never counted even if GitHub one
   day reports the App as `MEMBER`. This follows the claimant rule's "the
   App's marker counts only as a daemon claim" literally instead of relying
   on the association GitHub happens to report.

## Rejected Options

- **Count every closing PR.** Leaves the hole decision 1 closes, and makes
  the PR rule disagree with the marker rule for the same author.
- **A required flag with no default.** Every caller would have to look up
  and pass the ID on every run, and a forgotten flag fails the run instead
  of reading the App's claims.
- **Hard-code the ID with no flag.** Re-registering the App, or running
  the tool on another repository, would need a code change.

## Revisit When

- The App is registered again under a new account: change the default.
- Fork PRs start closing units in practice, so the reported
  `untrusted-pr-author` entries become routine noise.
