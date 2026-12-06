// Package intake holds the label-initiator intake contract surface: the typed
// view over the WIP-cap and initiator-mode resolved-policy keys, and the pure
// gates a start decision composes (issue #720, plan §5.12). The cap bounds
// concurrent work-in-progress tasks, counted from recorded task lifecycle
// facts (issue #1318), not runs: two runs of one task use one slot. The
// reconciliation loop that counts WIP tasks, calls these gates under the store
// write lock, and authors the start command or the durable refusal is start
// execution and lands with #659; this package is only the decidable contract
// those calls stand on.
//
// PolicyRunWIPCap keeps its run-named key for policy compatibility, though
// the cap now counts a project's tasks holding a work-in-progress slot (two
// runs of one task use one slot). It is a separate axis from
// UsagePool.MaxParallelExecutions, which caps a usage pool's parallel
// executions. MaxRunWIPCap fails closed on an implausible cap rather than
// treating it as unlimited, since the cap limits concurrent autonomous runs.
//
// The WIP-cap and origin gates are pure functions of policy plus facts the
// caller reads under the store write that records the start or its refusal,
// so a count or a filing that lands concurrently cannot slip past them. A
// marker in issue content carries no authority: OriginEvidence has no field a
// title, body, or label could set. DemotesAutoStart keeps its daemon-filed
// and repository rules separate, though the second implies the first today,
// so a later issue-event authority profile can relax the repository rule and
// leave the per-issue one standing. An operator's start decision on a demoted
// card is the explicit human admission and is not this gate's concern.
package intake
