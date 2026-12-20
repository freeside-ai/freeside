# Antigravity Writer Contracts

## Decisions

**Chose a fifth call approval kind, `writer`, over reading "every kind" as
covering it.** A writer edits a checkout on the owner's Google plan, which is
more than any approved call does today. An approval that lists all four older
kinds was given before writers existed, so it still refuses one. `writer`
alone grants none of the other four.

**Chose to derive the expected launch in the daemon over trusting a name in
the reply.** The stage driver builds one `runnerio.ACPWriterLaunch` from its
authenticated intent: invocation, run, workflow run, admission, base, host,
class, harness, model, effort, and the digests of the prompt and input files.
The gate compares it with the stored admission before each launch, export,
recovery, and replay. The returned evidence must name the same launch. A
provider can't supply the binding, and neither can a host. The sign-in, its
generation, and the enrollment aren't repeated in it, because the admission's
digest already fixes them.

**Chose a separate writer record over widening the read-only session's.** The
session record names only a run, and its policy allows no edit. If one record
served both, a read-only session that ended well could look like finished
writer work. The writer's record has its own file and version, and the
session's is unchanged.

**Chose one rule for success, checked at every boundary, over trusting exit
zero.** A clean exit says nothing about the turns before it.
`CheckACPWriterEnd` needs the matching launch, the matching process
end, a signed-in CLI, no relay failure, and a completed last turn. The cordon,
the launcher's client, the gate, the stage driver, and a kept receipt all call
it.

**Chose a final refusal over a retry for unproven evidence.** Asking again
returns the same bytes, so the attempt ends failed. A canceled run stays
canceled, since it releases nothing either way.

**Chose to put the trusted instructions in the ACP prompt over an instruction
file.** The cordoned CLI gets no instruction file to read. A distinct
instruction delivery and prompt delivery keep a Claude or Codex intent from
being replayed as this one, and the driver refuses a prompt that omits the
admitted instructions.

**Chose a request type with no launch over an unused launch kind.** The
backend validates an Antigravity writer request and then refuses it. No launch
kind exports for a writer, so a matching result still releases no candidate.

## Rejected

- **A token field left empty in the launch frame.** A frame of its own has
  nowhere to put a token, and the strict decoder refuses one that carries it.
- **Reading an old record as a writer's.** An export record or receipt without
  evidence stays valid only for a launch that names no ACP writer.

## Refute-First Findings

- **Confirmed and fixed: a mismatch could end a live run.** The gate compared
  the launch with its admission before it asked the backend to recover, and
  first reported a mismatch as a final refusal. The stage would have recorded
  the run failed with its process possibly alive. The gate now returns an error
  that holds the recovery until the end is proven.
- **Disproved: the admission digest might leave the sign-in out.**
  `ExecutionAdmission.ComputeID` covers the auth identity and the whole agent
  binding, so the enrollment and its generation change the digest.
- **Confirmed and fixed in review: a policy breach could hide in an earlier
  turn.** A superseded turn naming a call the policy refused still counted
  toward success. No relay writes one, so such a turn is now malformed.
- **Confirmed and fixed in review: a missing sign-out flag read as signed in.**
  Nothing else in the result reports a sign-out, so evidence must now state it.
- **Declined in review: requiring the evidence's exit code to be present.** It
  must equal the process end the cordon records apart from it, so leaving it
  out cannot hide a failure.

## Still Closed

Live use needs the writer unit (#3959): a provider, admission, home holds, the
write policy, containment, the launch kind, and a conformance pass. It also
needs the sign-in work in #3954, the owner's separate go-ahead, and an explicit
`writer` approval on the chosen host.

Revisit when `agy acp` reports a result that names its own request, or when a
second ACP harness needs the same binding.
