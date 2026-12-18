# Admit A Codex Implementer Only On Its Pinned Join

Scope: #406, Tier A. The issue and its plan comment set the contract; #407
(native launch and credentials), #408 (the Codex implementation stage on
Cordon), and #4909 (the owner-approved attended proof) build on it. The agent
made the choices below; the owner can veto any of them before the PR lands.

A tree may now select a `codex_cli` enrollment for the implementer, through a
new `codex_implementation_v1` adapter. Registration adds a selectable,
refusable agent and nothing else: no proof, no provider wiring, no launch, and
no permission to spend a subscription. No real credential, CLI, or
subscription was used; every check runs on synthetic records.

## The Gate

**A Codex writer is checked by an explicit join, not by capabilities alone.**
Specification and implementation are both writer launches, and the
remediator shares the implementation launch, so an adapter that covers one
covers all three. Matching on capabilities would have let a Codex implementer
line answer for the specifier or remediator. The join in
`engine/codex_writer_admission.go` names the role, the pinned adapter digest,
an OpenAI identity, a ChatGPT OAuth login held as a contained subscription
with read-only snapshot support, and the ChatGPT subscription route rebuilt
from code. Admission and the prelaunch task-line check both run it, and
admission also refuses every runner class but `cordoned_host_process`.

**The join keys on the enrollment's harness client, not on the adapter.** A
line whose enrollment is `codex_cli` is a Codex writer whatever adapter the
tree pairs with it, so a tree that edits the adapter or adds another can't
step around the pin. Claude, Antigravity, and every review launch skip the
join and keep their existing paths.

**The reference values sit in their own Tier A file.** The pinned adapter
and the ChatGPT route the join compares against live in
`agentbaseline/codex_writer_pin.go`, which joins the Tier A list. Listing
all of `fragments.go` or `tree.go` would have made every Claude adapter or
baseline tree edit Tier A. A widened route authority there would pass the
join, so that file needs the full review bar.

**Existing check codes, no new enum value.** Refusals reuse `agent_role`,
`agent_launch_coverage`, and `agent_resolution`, so the API schema and the
app don't change. The message names the Codex rule.

**The writer adapter declares no read tools.** The review launch needs read
tools and auxiliary-inference control, so the writer adapter can't satisfy
review, and the review adapter declares no mutation tools, so it can't
satisfy a writer. One tree may hold both on the one ChatGPT route, which is
emitted once; a second definition under the same name is refused.

**Adoption doesn't select it.** `freesided auth adopt` writes the same tree
as before, and every existing golden and review digest is unchanged.

## Boundaries Left To #408

These follow from registering without wiring, and stay fail-closed:

- **No proof producer.** Nothing proves the writer adapter's
  `implementation` launch yet, and `ProveSelectedAdapter` records nothing
  when no candidate shares the digest, so a Codex implementer is refused
  under `agent_launch_coverage`.
- **One egress set and one vendor file per deployment.** A lineup mixing a
  Codex implementer with Claude writers refuses one side on its egress or
  vendor instructions.
- **The Claude cordon proofs ride on the implementer line.** The Claude
  adapter's cordoned `implementation` and `review` proofs both take their
  candidate from the implementer. With a Codex implementer, the pass runs
  no Claude candidate, so a Claude remediator or reviewer keeps only its
  last record. A Codex line that fails to resolve records a failed row for
  both, which withdraws their coverage. Both fail closed, and nothing
  adoption writes reaches them. A fresh-context review found this.
- **`preflight` refuses a mixed lineup.** It probes one writer credential
  volume, and a Codex implementer mounts another.
- **The ward-class cutover check refuses a Codex implementer.** That is the
  right answer until a ward isn't the cutover's reference class.

Revisit when #408 adds the provider and proof wiring, or when another vendor
needs a writer join, since a second one would make the pattern worth
generalizing.
