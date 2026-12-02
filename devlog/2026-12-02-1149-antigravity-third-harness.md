# Antigravity as a Third Harness on a Sign-In Its CLI Holds

Decision scope: plan revision 146, #3938, tracker #3937. Evidence: #3939's
[spike note](2026-12-02-1100-antigravity-spike.md) and
[report](../docs/spikes/antigravity-harness.md), on `main` at `f15e0431`.
The owner decided everything below marked as the owner's, on 2026-12-01 and
2026-12-02, and recorded it in #3938; the owner accepts the revision by
merging its pull request.

Phase 1 and phase 2 here are #3939's names for this harness's reviewer and
writer stages. The plan calls them the reviewer phase and the writer phase,
so they don't read as the roadmap's Phase 1 and Phase 2.

## The Owner's Decisions

The owner is the decider for each of these (2026-12-01).

1. **Two phases, split by route.** A reviewer over headless `agy -p
   --json-schema` with Freeside's findings schema and strict decode, then a
   writer over `agy acp`, because ACP has mid-turn steering, live
   per-call permission answers, typed tool and diff events, and a telemetry
   switch. A launch that ends in a structured answer uses `-p`; an
   open-ended writer run uses ACP.
2. **The daemon never reads, refreshes, copies, or substitutes an `agy`
   token.** The unmodified CLI holds and renews its own sign-in.
3. **One Google account per deployment,** with no pooling and no rotation.
4. **Runs never spend purchased credits.**
5. **Left out:** judgment calls, specification runs, and review steering.
6. **Every real sign-in or plan use waits for the owner's explicit
   approval.**

The three answers to the issue's owner input:

1. **Data use (2026-12-01).** Telemetry is off on the account before the
   first run, and the owner checks it at each sign-in. Only fixture and
   public repository content went to Antigravity before this revision; the
   revision makes private repository content a per-project owner choice.
2. **Decision 6 once the harness runs (2026-12-02).** One standing approval
   per enrollment, given at sign-in and enrollment, naming each kind of call
   the daemon may make without a person (in phase 1: a review, a model list,
   a usage reading, and a proof launch), checked at each launch, and ended
   by withdrawal or a new sign-in. The owner chose the shape Claude and Codex
   enrollments have, where enrolling is the approval. Decision 6 stays per
   sign-in and per listed use for the spike and the proofs.
3. **Other vendors' models (2026-12-01).** Google models only, in both
   phases: item 8 of the terms would put the owner under the other vendor's
   terms, and a Claude model reached through `agy` adds nothing over the
   Claude reviewer Freeside already runs.

From #3939 (owner, 2026-12-02, by merging #3940 without changing the note):
phase 1 is a go on the note's conditions, phase 2 is a go to plan after
phase 1's proof, and provider-side web search and subagents are accepted for
a reviewer. The alternative the note named was to stop until a build offers
a switch.

## Choices This Revision Made

**Chose a new auth method under `subscription_contained` over a fourth
credential mode,** because the mode says who holds the token, and that is
still the CLI. What differs is who signs in and who renews. The revision
states it as an exception subsection in §5.4 and leaves the enum members to
the contract unit.

**Chose one §5.4 subsection plus a one-sentence pointer at each passage it
overrides, over rewriting those passages,** so the Claude and Codex contract
reads as it did and every exception is findable from the rule it bends.

**Chose to keep the plan to commitments and leave the mechanism in #3939's
note.** File names, flags, and settings keys (the token file, the credit
setting, the telemetry flag, the sign-in command) stay there and in the
units; the plan names only the two routes.

**Chose phase 2 as planned, not startable** (planner, 2026-12-02), over
admitting the writer now: it waits for phase 1's exit proof and the owner's
go, and the owner then names its call kinds on the standing approval, with
no second revision.

**Chose the reviewer and the shadow reviewer for phase 1, and kept the
researcher off** (planner, 2026-12-02): both review roles run the review
launch, while the researcher's one tool is the web search this harness
can't keep inside the ward, and the owner's decisions don't name it.

**Chose a ward on the daemon's host as the only place an Antigravity launch
runs** (planner, 2026-12-02), over admitting the cordon, which the spike
left unproved and which needs a macOS sign-in to prove.

**Proposed a usage ceiling at 10% remaining for the owner to accept or
drop** (planner, 2026-12-02), over no ceiling. It reuses the exhausted mark
and adds no new reader of a usage reading. The spike's 29 prompts moved the
five-hour window by 0.2% and the weekly one by 0.05% on Google AI Ultra.

**Chose to proceed on the terms' silence about unattended use,** recorded
as a §14 risk with a re-read at each sign-in, over waiting for an answer
from Google (planner; the owner can overrule it).

**Chose to state "a review with no structured answer is a failed review" in
§7 for every harness,** not only Antigravity, because it is true of every
review and Antigravity is where it was measured to matter. The spike's
other soft deny, an empty finding set from a review whose every command was
denied, can't be told from a clean pass by its answer, so the plan commits
the launch to allow the repository reads a review needs and carries the
empty answer as a §14 residual, over claiming the null rule covers it.

**Chose to keep the identity's lease between the sign-in and every run,**
over relying on `container` to refuse the mixed mount. The spike measured
that a second writable guest is refused and that read-only guests share the
volume, but not a writable guest beside read-only ones.

## Rejected Alternatives

- **A daemon-held token with daemon refresh, as Codex has today.** Item 6(a)
  forbids using the plan's credentials "directly within third-party
  software, tools, or services outside the official Antigravity runtime".
- **Token substitution at the proxy (`subscription_injected`).** Items 6(a)
  and 6(b): it uses the credential outside the runtime and modifies what
  the runtime sends.
- **A Gemini API key.** A different route under different terms, not the
  plan sign-in; `api_key_isolated` stays held.
- **Several Google accounts.** The owner's reading of item 6(c), stricter
  than its text.
- **A revision written and held before the spike.** The owner chose one
  revision after the spike on 2026-12-01, so the plan states measured facts.
- **Staging the store's bytes into each run.** It means the daemon reads and
  copies the credential (#3939's note).
- **Detecting the reviewed repository's Antigravity configuration without
  removing it.** A hook would run as root beside the sign-in before anyone
  read the finding.

## Earlier Decisions This Revision Changes

Each holds unchanged for Claude and Codex and gains an Antigravity
exception:

- **Revision 36, the account binding unique across identities, read from
  the credential:** the operator names the Antigravity account.
- **Revision 42, reviewer-instruction edits advisory only:** for Antigravity
  the review launch also removes the CLI's configuration files, because
  they execute; the advisory detection stays.
- **Revision 64, the wardless admission class:** no Antigravity enrollment
  serves it.
- **Revision 65, independence recorded by lineage:** an Antigravity
  selection is of Google lineage.
- **Revisions 72 and 77, usage pools and usage observation:** an Antigravity
  reading is the CLI's own usage read on the read-only home, and the
  proposed ceiling marks a window exhausted at a floor.
- **Revision 111, selections without roles:** an Antigravity enrollment's
  catalog keeps Google's models only.
- **Revision 134, the cordon as the default writer class:** an Antigravity
  launch runs only in a ward.
- **Review's `forbidden` auxiliary-inference policy and #1659's open
  question:** an Antigravity review keeps provider-side search and
  subagents by the owner's acceptance.

## Where the Note's Eleven Clauses Landed

All in §5.4, Antigravity: A Sign-In the CLI Holds, unless named.

1. The sign-in in a Freeside-owned home, runs read-only, sign-in alone: The
   Store, and Concurrency.
2. Re-sign-in through the CLI's own flow; the full-screen interface never on
   the home: The Store, and §10's `add` and `re-enroll`.
3. The account from the operator, one account as an enrollment count: What
   Doesn't Apply, and One Account.
4. The reviewed tree without the CLI's configuration files: A Reviewed
   Repository's Configuration, §5.8, and §12.
5. Provider-side tools, and whether that is acceptable: Provider-Side Tools,
   and §14's prompt-injection row.
6. Telemetry: Data Use.
7. Credits: Spend.
8. Google models only: Models, and the discovered catalog.
9. The shared points: Shared Points.
10. A null answer is a failed review: §7.
11. A mid-turn prompt replaces the turn; usage never over ACP: The Writer,
    and Usage.

The plan states each as a commitment; the flag, file, and settings key
behind it stay in #3939's note.

## Policy Re-Read (2026-12-02)

The terms (https://antigravity.google/terms/) and FAQ
(https://antigravity.google/docs/faq/) still say what #3938 quoted, and
neither carries a date. Item 6 adds that a suspension "will have no impact
on your broader Google account" and lists supported customization (agents,
MCP servers, skills, rules, hooks, plugins) among permitted uses; removing a
reviewed repository's files from the working tree is input Freeside chooses,
not a change to the runtime. No announcement dated 2026-12-01 or 2026-12-02
was found on the blog or changelog. Nothing contradicts decisions 1 to 6.

Revisit when Google publishes a terms change or an answer on unattended
use, when a build of `agy` offers a switch for workspace hooks or
provider-side tools, or when phase 1's exit proof reports.
