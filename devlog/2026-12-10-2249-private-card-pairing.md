# Private-Card Pairing for `freeside-submit`

Issue #4642. Chose to let a harness's private secret card carry the
`submit_only` pairing code to `freeside_submit.py pair`, over keeping
pairing terminal-only. Chose a write probe for the macOS keychain check,
over a read-only status query.

## The Card Rule

Until now `SKILL.md` forbade the agent any part in step 2: the user typed
the code at the client's hidden prompt in their own terminal. That holds
the code out of the transcript but sends the user to a terminal on each
machine, which the first multi-machine setup on 2026-12-10 did over SSH.

Some harnesses ask the user for a secret in a card outside the transcript
and hand it to one command as a file (T3 Code's `request_secret` with
`delivery: "file"`). The skill now allows exactly one use of that file:
`pair --url <api_url> < "$file"`. The client reads stdin, so the code
never appears in argv or the environment, and the agent sees only the
file's path. The agent may not open, read, print, copy, or move the file.
A delivery that returns the value to the agent, or a reference meant for
another tool, doesn't qualify, and the terminal step stays the fallback.

Rejected: keeping pairing terminal-only. The card gives the same
guarantee the hidden prompt does (the code reaches only the client's
stdin), so refusing it bought no safety and cost a context switch. The
user still runs step 1, because `freesided pairing-code` prints the code
to stdout.

## Why a Write Probe

The live failure was the token write: on a locked login keychain over
SSH, `security -i add-generic-password` refused with "User interaction is
not allowed" after the daemon had already enrolled the device. A
read-only check such as `security show-keychain-info` tests a related
condition, not that write. The probe runs the same `security -i` add
against the same default keychain, under account `pairing-probe` with a
fixed non-secret value, then deletes it. Whatever makes the real write
fail makes the probe fail first, before the code is read or sent.

The post-store revoke message stays: a keychain that locks between the
probe and the store still fails after enrollment, and nothing is worse
than before.

## Refute-First Record

- **The probe delete could remove the token.** Disproved by a check: on a
  scratch keychain holding both items, `delete-generic-password -s
  freeside-submit -a pairing-probe` removed only the probe; the `default`
  item still read back.
- **`security -i` could exit 0 when its command fails.** Disproved: a
  failing command in `security -i` exits non-zero (`returned 1`), which
  the client's store path already relied on in the live incident.
- **The probe leaves an item behind.** Disproved on the success path by
  the suite and by a real add and delete on an unlocked login keychain.
  If the process dies between add and delete, the leftover item holds
  only the fixed non-secret value, and the next probe overwrites it
  (`-U`). Allowed by decision.
- **A desktop session may show an unlock dialog for the probe.** Allowed
  by decision: `store_token` behaves the same way today.
- **The card wording could let the code reach the agent.** Checked: the
  rule names the redirect as the file's only use and excludes any
  delivery that returns the value.
- **The card path could send the code to a loopback URL on the wrong
  machine.** Confirmed by the fresh-context review: step 1 prints the
  daemon host's `api_url`, and only the terminal step carried the
  Tailscale substitution. Fixed: the card path now states it.
- **The revoke message after enrollment lost its only test.** Confirmed by
  the same review. Fixed: a case locks the stand-in keychain after the
  probe and asserts the message.

Revisit when a harness's card can deliver to a command only through argv
or the environment, or when the client stops reading the code from stdin.
