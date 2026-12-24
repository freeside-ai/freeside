// Package intake holds the label-initiator intake contract (plan §5.12): typed
// parsing for the WIP-cap and initiator-mode policy keys, and pure gates that
// start execution composes. The reconciliation loop that counts WIP tasks,
// runs these gates under the store write lock, and records the start or
// refusal lives in internal/daemoncompose/intake_reconcile.go.
//
// The WIP cap counts a project's work-in-progress tasks from recorded task
// lifecycle facts, not runs, so two runs of one task use one slot.
// PolicyRunWIPCap keeps its run-named key for policy compatibility and is
// separate from UsagePool.MaxParallelExecutions, which can cap a usage pool's
// parallel executions. MaxRunWIPCap fails closed on an implausible cap rather
// than treating it as unlimited, because the cap bounds concurrent autonomous
// runs.
//
// The WIP-cap and origin gates take policy and facts read under the store
// write that records the start or its refusal, so a concurrent count or filing
// cannot slip past them. Issue content carries no authority: OriginEvidence
// has no field a title, body, or label could set. DemotesAutoStart keeps its
// daemon-filed and repository rules separate, even though the second implies
// the first today, so a later issue-event authority profile can relax the
// repository rule while leaving the per-issue rule standing. An operator's
// start decision on a demoted card is explicit human admission and stays
// outside this gate.
//
// ActiveClaim decides whether someone already holds an issue, under the rules
// in docs/coordination.md (Claiming). Its evidence is untrusted GitHub text, so
// only a counted author's claim holds the issue, and a claim can only delay
// work. CountedAuthors.CanWrite is asked only about an author whose claim is
// otherwise active, because GitHub hides private organization membership from
// the association it reports. A counted author's claim whose expiry can't be
// read holds the issue until it is fixed or removed.
package intake
