# Credit Only the Integrated Change That Merged

[Issue #5092](https://github.com/freeside-ai/freeside/issues/5092) implements
the completion rule in [ADR 0005](../docs/decisions/0005-repository-landing-and-cleanup.md).
Keep the approved binding as the starting point. Derive a successor only
for a particular observed merge. Changing the general binding would let a
completion proof influence the next ref update and make the approval check
depend on its own result.

The proof joins separately recorded facts. An update's logical obligation
can survive a payload replacement. Resolve the actual intent, payload,
positive result, and observed push. Bind the tree comparison and the two
check proofs to that attempt and target. A PR observation lacks the target
SHA, so require an independent merge commit observation with ordered parents
and the verified result tree. No candidate or client may supply trusted
tree comparisons, merge parents, or check results.

## Refutations

- **Confirmed.** Publication permits advisory instruction changes. A
  negative case for a nested `AGENTS.md` passed the publication filter.
  Landing includes the full import inventory and the grant's project
  exclusions. The same case and a project-specific control now fail closed.
- **Confirmed.** A completion stored before the merge could gain support
  later. Require support on write and on replay. The prerequisite test
  checks that supplying the merge alone cannot revive a refused write.
- **Disproved by substitution tests.** A different push actor, predecessor,
  payload, receipt, check target, review recipe, or merge parent cannot
  complete a unit. Revoking a used grant also removes read-time support.
- **Disproved by recovery tests.** An outstanding receipt on an exact
  proof survives restart. Positive settlement earns one milestone.
  Proven absence permits cancellation. Hand-back followed by rework on
  the same head never restores the original grant of approval.
- **Confirmed.** The approval shape permits a positive actor ID belonging
  to the writer itself. Reject the designated bot even when the event
  carries write permission.
- **Confirmed.** Reentry can prove a clean intermediate while the next
  repair is in flight. Walk from the approved head and require the
  effective head on that chain. Reject a clean head outside it.
- **Confirmed.** A later pause or an observation gap after the merge
  could invalidate credit. Check the dispatch control at the intent's
  revision and coverage from approval through merge. Keep checking the
  holder, grant revocations, and policy on replay.
- **Confirmed.** A project can retain its paused control after the
  repository transfers to another project. Check the repository role's
  latest generation before accepting credit.
- **Confirmed.** A repeated merge read after restart changes its observation
  time. Return the first digest for the same facts, and refuse conflicting
  observations.
- **Confirmed.** A protected path could disappear in the first integration.
  Bind the original comparison to the approval and screen both comparisons.
- **Confirmed.** The approved recipe set includes retained recipes and
  other projects. Bind the trusted tip recipe to the step and require
  both that exact digest and current approval. The default-branch recipe
  registry records only the first commit for each digest, so a commit
  lookup there would reject later tips with unchanged recipes.
- **Confirmed.** Alias normalization can hide a protected suffix in a Git
  filename containing a colon. Check the literal and normalized names.
- **Confirmed.** A revocation during recovery can skip a milestone. Count
  only successful appends in the recovery log.
- **Confirmed.** A same-ID rename can leave a trust profile under the
  former repository name. Require the current project binding before
  selecting the profile.
- **Confirmed.** A literal path validator rejected escaped glob characters.
  Apply the trust profile's pattern rules to the exclusion inventory.
- **Confirmed.** A gap after the last push can precede the first durable
  merge observation. Require coverage through the last push while the
  attempt is pending and through the observed merge before credit.

Register the pending proof with the merge attempt. Waiting until the
response arrives would leave an independent poll free to cancel the task
first. The live dispatcher and observer remain separate work.
