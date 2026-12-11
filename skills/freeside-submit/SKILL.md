---
name: freeside-submit
description: Submit GitHub issues to a Freeside daemon as tasks, fire-and-forget, from any machine paired with it. Use when the user wants named issues, a tracker's Startable now units, or an issue set already listed in the conversation (for example by standup or fixit) submitted, sent, or queued to Freeside, such as "submit #512 to Freeside", "send tracker #835's startable units to Freeside", or "queue those on Freeside". It submits, prints one table, and stops. Not for "Handle #N" or plan-and-handle, where an agent implements the issue in this session; exit-run; place-work; standup's "start what's ready"; inspecting, watching, or managing a Freeside task or run; or editing Freeside's own submission code.
---

# Freeside Submit

Submit GitHub issues to a Freeside daemon (`prod`) as tasks. The bundled
client checks the daemon, skips issues that aren't free to start, sends one
submission per remaining issue, prints one table, and exits. Freeside runs
the work from there; this skill never watches it.

The client is `scripts/freeside_submit.py` in this skill's directory, the
one holding this file; `<skill-dir>` below stands for that directory's
absolute path. It needs `python3` (3.9 or newer) and `gh` signed in to
GitHub. It needs no SSH key and no local Freeside install.

## Gather the Issues

Take the issues from the user's request in one of three forms, never mixed:

- **Named issues:** `512`, `#512`, or the issue's URL.
- **A tracker:** `--tracker 835`. The client reads the tracker's
  **Startable now** bullet itself; don't work out which units are startable.
- **A set listed earlier in the conversation,** such as a standup's
  startable units or a fixit's chosen issues: pass those numbers. If it's
  unclear which listed set the user means, ask before submitting.

Run the client with a checkout of the issues' repository as the working
directory. It submits only issues of the repository `gh repo view` names
there. If the current directory isn't such a checkout, ask the user where
one is; don't guess.

## Run the Client

```sh
python3 -I <skill-dir>/scripts/freeside_submit.py submit 512 513
python3 -I <skill-dir>/scripts/freeside_submit.py submit --tracker 835
```

Add `--task-line role=enrollment/model/effort`, once per role, only when the
user chose what runs a role, such as
`--task-line implementer=claude-1/claude-opus-5-5/high`.

Run the command once per request. Start a rerun yourself only after the
user finishes pairing or unlocks the keychain (below).

## Pair Once per Machine

When the client isn't paired it prints two pairing steps and exits `2`.
It prints them after a refused or unusable stored token too, and exits `3`.
Show the user both steps exactly as printed and explain:

1. Step 1 runs on the daemon host, as the daemon's user. It prints a
   private, one-time `submit_only` pairing code.
2. The user runs step 2 in their own terminal window on this machine and
   types the code at its hidden prompt.

Keep the pairing code and the device token out of this conversation:

- Never ask for the code, and never read, type, pipe, or relay it.
- Never run step 1 yourself, even on the daemon host: it prints the code.
- Never run step 2 yourself, and don't suggest a shell passthrough such as
  Claude Code's `!` prefix, which records the command and its output in the
  transcript.
- Never read, print, or pass on the stored token, in a file or the
  keychain.

When the user says pairing is done, run the submit command again.

## Read the Result

The table has one row per issue: `issue`, `status`, and a task id or reason.

| Status           | Meaning                                                                                        |
| ---------------- | ---------------------------------------------------------------------------------------------- |
| `submitted`      | Freeside accepted the task; the row names its task id.                                         |
| `already active` | An unfinished Freeside task already holds this issue; the row names it.                        |
| `skipped`        | The issue is closed, an open PR closes it, or someone holds a live claim or planning reservation. |
| `failed`         | The daemon or `gh` refused; the row says why.                                                  |
| `unknown`        | The daemon gave no definite answer; the row names the command id.                              |

- **Exit `0`:** every row is `submitted`, `already active`, or `skipped`.
  A tracker whose **Startable now** bullet lists no unit also exits `0`
  with no table; relay the line the client prints.
- **Exit `1`:** some row failed or is unknown.
- **Exit `2`:** with the pairing steps, the client isn't paired; without
  them, it's a usage error, so fix the arguments.
- **Exit `3`:** a check before submitting failed, such as an unreachable
  daemon, a refused token, closed admission, or a repository the daemon
  doesn't serve. The client names the reason and submits nothing.

A locked login keychain (exit `3`, naming `security unlock-keychain`) needs
the user: ask them to unlock it, and don't run the unlock yourself, since it
asks for their password.

## Stop After the Table

Give the user the table and any pre-flight message, then stop.

- Don't retry a `skipped` row or work around its reason.
- Don't resubmit a `failed` or `unknown` row unless the user asks. A rerun
  is safe while the earlier task is unfinished: an issue the first run did
  submit then reads as `already active`.
- Don't watch, inspect, or manage the submitted tasks.
- Don't fall back to plan-and-handle, `Handle #N`, or any other way of
  starting the work when the client stops.
