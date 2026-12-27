# Recover Automation Effects by Obligation

For [#5077](https://github.com/freeside-ai/freeside/issues/5077), the durable
identity starts with the repository, role, PR, and approval event or merge
commit. A head alone would collapse a second approval. A delivery ID would
duplicate cleanup. Each action then names its own target so a disconnected
checkout cannot cause a second tracker edit.

Keep immutable attempts as the reservation ledger. A separate counter could
drift from the intent on rollback. Count the attempt against concurrency until
reconciliation and against cost and uses thereafter. Retain the old pin for
evidence, but match current authority on every start.

## Refutation

The restore tests confirmed that SQLite generated columns break checkpoint
copying. Derive lookup values from the encoded body in the insert instead.
The replay tests disprove that aborting an intent spends capacity, reopening
allows an uncertain retry, or resuming a role renews a revoked grant.

Review confirmed that a prepared request can go stale before it runs.
Keep immutable payloads behind a stable obligation so a verified successor
or concurrent tracker edit can change the request without resetting its
budget. Compare a bound approval with the effective publication head and
accept the publisher's short branch name alongside the exact ref.

Project aliases can share a repository. Enforce holder succession across
them. Reject host-specific holds on shared actions because they could
never match. Persist an empty scan independently so a restart cannot lose
the adoption boundary.

Further review showed that a hand-back can outlive the head it reports.
Bind its steps to that transition while rework advances separately. A
published unit may belong to another project on the same repository, so
check its repository and effective head. Reject truncated UTF-8 advice
before JSON replacement can expand it past the stored limit.

A manual merge can have the same ref name in two repositories. Preserve
the head repository for tracker cleanup and refuse foreign ref and host
work. Give each judgment call its own identity because identical answers
can incur separate usage. Reject lossy text at the record boundary,
including non-UTF-8 Git paths that would change the reconstructed digest.

An observed label with an unknown head still supersedes an older grant.
Only the proven head can start work. Polling a merge again changes its
observation time, so compare material facts and retain the first evidence
under that event identity.

A transfer can replay an observed event under another project. Separate
the per-project observation keys from the repository-wide episode key.
Resolve the first observation before computing the occurrence ID and
return that ID to callers so a later poll cannot change the binding.

Keep the control revision with the intent to distinguish pre-pause and
post-resume authorization. Use the same representable timestamp range
for revocations as for attempts. A five-digit year would fail decoding,
though no present daemon clock supplies it.
