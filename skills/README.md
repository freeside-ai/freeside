# Skills

`skills/` holds agent skills that people install into an external harness
(Claude Code, Codex, Antigravity, T3 Code) so its agents can hand work to
Freeside. Each skill is one directory with a `SKILL.md`.

These are not the skills Freeside is developed with: those live in
`.claude/skills/` and `.agents/skills/` and stay there.

| Skill             | What it does                                                                                                        |
| ----------------- | ------------------------------------------------------------------------------------------------------------------- |
| `freeside-submit` | Submits GitHub issues, or a tracker's **Startable now** units, to a Freeside daemon as tasks, then prints one table and exits. |

## License

`skills/` is licensed under CC BY-SA 4.0 ([`LICENSE`](LICENSE)), including
any script a skill bundles. The rest of the repository is
AGPL-3.0-or-later. The exception is ADR 0001's 2026-12-10 amendment
([`docs/decisions/0001-license-freeside-under-agpl.md`](../docs/decisions/0001-license-freeside-under-agpl.md)).

## Install

Install a skill one of two ways.

- **`npx skills add`**, which copies the skill into each harness's skill
  directory:

  ```sh
  npx skills add freeside-ai/freeside --skill freeside-submit
  ```

  Pass `--skill`. Without it the installer offers every skill it finds in
  the repository: `skills add` 1.10.1 discovers the skills Freeside is
  developed with too (`exit-run`, `plan-wave`, and `review-wave`, from
  `.claude/skills/` and `.agents/skills/`), not only `skills/`.

- **`scripts/link-skills.sh`**, from a clone of this repository, which
  symlinks each skill under `skills/` into `~/.claude/skills`,
  `~/.agents/skills`, and `~/.gemini/config/skills`. Rerun it after a pull
  that adds or removes a skill; a pull alone updates the linked skills.
  `--dry-run` shows what it would change, `--adopt` replaces an earlier
  copied install, and `--help` describes both.

  ```sh
  scripts/link-skills.sh
  ```

## Pair `freeside-submit`

`freeside-submit` talks to the daemon as a paired device with the
`submit_only` scope, which may only read the sync revision and submit
tasks. Pair it once per machine:

1. On the daemon host, as the daemon's user, mint a `submit_only` code. For
   an installed `prod`:

   ```sh
   freesided pairing-code -state-dir "$HOME/Library/Application Support/Freeside/daemon" -scope submit_only
   ```

   It prints `api_url`, `pairing_code`, and `expires_at`. The code is
   private, works once, and expires in ten minutes.

2. On the machine you'll submit from, in your own terminal rather than
   through an agent, run the client from the installed skill's directory
   and type the code at the hidden prompt:

   ```sh
   python3 -I <skill-dir>/scripts/freeside_submit.py pair --url <api_url>
   ```

   From another machine, use the daemon's Tailscale address in place of a
   loopback `api_url`.

   An agent whose harness has a private secret card that delivers the
   value to one command as a file, such as T3 Code's, can run this step
   for you: you type the code into the card, and the code never enters
   the transcript. The skill's `SKILL.md` describes the flow.

The client keeps the device token in the login keychain on macOS, and in a
`0600` file under `$XDG_CONFIG_HOME/freeside-submit/` (by default
`~/.config/freeside-submit/`) elsewhere. A locked keychain stops pairing
and submission until you unlock it. Pairing checks the keychain before it
sends the code, so a locked keychain leaves the code unused and enrolls no
device. To stop a machine submitting, revoke its
device from an operator device (the Mac or iPhone app).
