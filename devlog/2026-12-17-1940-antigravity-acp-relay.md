# Relay An Antigravity Session Over ACP Under The Cordon

Scope: #3956. The issue and its plan set the contract, and
`devlog/2026-12-17-1045-antigravity-on-cordon.md` sets the launch this reuses.
The agent made the choices below; the owner can veto any of them before the PR
lands. No real sign-in, plan use, or `agy` run was made for this work: the
facts about the real CLI come from item 14 of
`docs/spikes/antigravity-harness.md`, and anything it didn't measure is marked.

**The owner allowed development ahead of use.** On 2026-12-17 the owner let
this relay be built in parallel with the writer work. Nothing routes to it:
live writer use still waits for the writer policy (#3959), #3954, call
approval, writer conformance, and the owner's go-ahead. So the session is a
`Backend` method and a launch kind, with no admission, recovery, or export
path, and the `kindWriter` export gate is unchanged.

## Permission

**Allow only an unambiguous read of one regular workspace file; reject the
rest.** Chose this over trusting the call's kind or title, which the agent
writes. A call is allowed only when its kind is `read`, its name `read_file`,
every path it carries (locations, and the path-named fields of `rawInput` and
`args`) names the same relative file, its title agrees, every other field is a
scalar that isn't text, and each component, looked up through an `os.Root` on
the workspace, is a real directory and finally a regular file. Edits and
commands are rejected until #3959 supplies the writer policy. A scalar-only
rule for other fields keeps a second, unnamed path from riding along, at the
cost of refusing reads with richer inputs, which the spike never saw.

**Answer once, with the offered once-only option, or cancel.** Chose cancel
over picking any reject option when no single `reject_once` is offered,
because a standing reject or an invented id could be replayed or misread. A
tool call id asked about twice is rejected, so no answer is replayed.

**Judge what ran without asking, too.** The spike showed in-workspace reads
ask nothing, so the CLI's own rules decide them. Chose to judge every call
reported completed against the same policy over trusting the CLI's
classification: a completed call fails its turn when the policy, judging the
asked call merged with every later update, would not allow it, unless it is a
search or think call nobody was asked about; one outside any turn fails the
relay. An allowed call is judged again because the agent can rename its path
or kind after the answer.

**Keep the sign-in protections; leave the rest in ask mode.** The session's
settings file denies the network tools, `mcp`, and reads of the sign-in, and
grants nothing, not even the review's `command(git)`. The spike did not
measure whether `agy acp` honors `--settings`, so the relay never depends on
it: the cordon's rules and the relay's answers hold either way. The live test
is the first measure. Revisit when it shows `--settings` ignored on `acp`.

**Pass `--disable-telemetry` on every `acp` launch.** The spike saw ACP with
the flag never contact the telemetry host. The sign-in and its tier check run
`agy acp` too, so they now pass it.

## Turns

**A clean exit proves nothing; the relay's turn records are the result.** Each
prompt is one turn, answered only by the reply to its own request id. A steer
from the inbox is sent as a new prompt and marks the running turn superseded
at once, without waiting for its reply, because the spike showed a steer
supersedes the running turn; the late reply is recorded and otherwise ignored.
Several waiting messages are joined into one steer. A rejected or cancelled
permission makes the turn refused, through a failed tool update or an empty
`end_turn`. Cancel sends `session/cancel` and records `cancelled` only when the
CLI answers with that stop reason, which the spike confirmed it does; a turn
the CLI never finished is `lost`. A permission request that arrives while a
superseded turn's reply is outstanding can't be attributed, so it refuses the
running turn. Chose failing closed over guessing which turn asked.

**Decode strictly and fail the relay on any malformed frame.** Chose this over
skipping a bad frame, because a skipped answer or update could make a refused
turn read as completed. Error text never includes the agent's bytes, and an
unknown stop reason is recorded as `other`.

## Transcript

**The relay's records are the transcript, bounded per line.** Both directions
are recorded in order as `{"dir","msg"}` lines, with the decision's fixed
reason on each answer, and the raw stdout isn't written twice. Frames are
capped below the live view's 1 MiB record limit, and the relay encodes without
HTML escaping so a maximal prompt stays under it too. The live reader and the
export scan withhold a Google credential in these records as in any
transcript, including one split across the scan's reads.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before it was
committed.

- **Confirmed and fixed: a steer the relay won't send hid the running turn.**
  A slash-command steer was recorded as the newest turn, so a refusal during
  the turn still running was credited to nothing and the turn read completed.
  The running turn is now the newest unfinished one.
- **Confirmed and fixed: a CLI that stops reading its input wedged the run.**
  The relay blocked answering it, the stdout copy blocked behind the relay
  while holding the stall clock's lock, and neither the stall limit nor
  cancellation could end the run. The stall clock is now marked without
  holding its lock across the write, and once the process has ended its
  unread input is discarded so the relay drains.
- **Confirmed and fixed: steers taken after the turn cap or a relay failure
  were dropped.** The feed now checks that the relay can take a prompt before
  it takes messages from the inbox.
- **Confirmed and fixed: an allowed call wasn't judged again.** See
  Permission.
- **Allowed by decision: a failure after a completed turn leaves that turn
  completed.** The result's failure is stated to vouch for none of its turns,
  rather than rewriting a turn the relay saw complete.
- **Unconfirmed, declined: a slash command hidden behind a byte-order mark.**
  Prompt text comes from the request and the operator's inbox, not the agent,
  so this guards no trust boundary.
- **Unconfirmed, left to the live test: an update before `session/new`
  answers.** The spike's order has the answer first; the relay fails closed if
  the CLI differs.

A second round on the fixed revision found:

- **Confirmed and fixed: a steer erased a violation.** Superseding a turn in
  which a refused or unapproved call had already completed recorded it
  superseded. Such a turn now ends failed with the violation.
- **Confirmed and fixed: a steer could be taken after the CLI exited.** The
  feed now stops taking inbox messages as soon as the process has ended,
  rather than when the launch's end is proved.
- **Fixed as cheap: a path starting with `~` or holding `$` is rejected.** A
  checkout can hold a directory named `~`, and if the CLI expands such a path
  its read would land in its own home, where the sign-in is.
- **Fixed as cheap: a steer with a NUL is refused like a first prompt.**
- **Allowed by decision: an unasked search or think call isn't judged by
  path.** The CLI runs these on its own rules, the cordon's rules contain what
  any process reads, and the spike didn't show a search outside the
  workspace. Revisit when the live test shows one.
- **Declined: ending the CLI when the relay finishes.** Stopping the watch
  would record the run canceled. The live test asserts the CLI exits when its
  input closes; revisit if it doesn't.
- **Declined: limiting the calls the relay remembers.** A run's calls are
  bounded by its stall limit and turn cap, and the memory is the
  supervisor's own.
- **Declined: checking the live test's checkout for the refused write.** The
  run's checkout isn't exported to the test, and the refusal the relay
  records is what the test proves.

A third round found no blocker, which ended the review. Its findings:

- **Fixed: a last update could relabel a call as a thought.** A call any
  update named as another kind is now always judged.
- **Fixed: an allowed answer dropped paths an earlier notification named.**
  They are now kept, so the completed call is judged against both.
- **Fixed: a refused turn the agent then cancelled read as an unasked
  cancellation.** It now reads refused.
- **Declined: a steer the relay won't send is taken from the inbox.** The
  failed turn records it, the text is the operator's own, and a batch over the
  prompt limit needs more than 64 messages inside one poll.
