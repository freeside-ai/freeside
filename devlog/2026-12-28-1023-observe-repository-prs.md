# Observe Repository PRs Across Publishers

For #5082, keep the adoption boundary in project and role progress. An
enablement seed or a proven transfer supplies it. Starting at the first
successful read would lose manual merges during an outage. Treat the whole
cutoff second as historical because GitHub cannot order it against transfer.
Retain boundary merges at that exact position so a consumer can see the
tie while the existing occurrence gate excludes it.
Keep the first proven stream boundary even if a transfer precedes the
first committed scan. The successor still
needs explicit adoption for grants outstanding at its own transfer, even
if a later pause or resume omits that transfer record.

Replay the updated range and open approvals instead of advancing a global
timestamp. This trades reads for recovery of delayed facts and shifted
pages. Use GitHub seconds for comparable positions across aliases and
independent IDs for replay. The current head and force-push endpoints
cannot prove the head at grant time. Preserve that uncertainty and require
fresh candidate evidence before selection. A closed PR ceases to be a
candidate without manufacturing a withdrawal.

The HTTP fixtures disprove that a first-page validator can cover the list.
A later page can change independently. They also reject repository rebound,
foreign timeline subjects, and contradictory merge evidence. A fork can
share a branch name with its target, so cleanup must reread the numeric
source identity and closing relations before acting.

Review found that contradictory update times could stop discovery early
and that a deleted fork on an unmerged close could block unrelated merges.
Validate chronology before stopping and establish merge status before
requiring a source. Recheck known merges against refreshed list entries
and skip closed landing histories. Repeating every detail request under
a single deadline would eventually prevent a long-lived project from
finishing a pass. Keep the request timeout and page bounds instead.

An event can arrive after a page was checked but before the scan finishes.
End coverage before the first request and retain later events separately.
Advancing to the last response or newest event would claim the unread
interval between those requests.
An unchanged page body can still carry a changed next link. Check supplied
pagination metadata on conditional responses as well as full reads.
Stable pages can also omit a known PR. Keep facts recovered by direct
lookup, but leave a gap when they contradict collection membership.
