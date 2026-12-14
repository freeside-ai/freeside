# Turn Off Claude's Built-In Plugins in Cordoned Launches (#4734)

Work unit: #4734. Scope: `daemon/internal/cordon/`,
`daemon/internal/exec/claude/` (a live check, no production change),
`daemon/README.md`, and this note. Tier A: the cordon's fixed settings decide
what prompt content an agent loads, and admission's `context_severance` proof
depends on it. Extends `2026-11-09-0847-claude-builtin-plugins-off.md`, which
fixed the same failure for the agent image.

## Finding

On 2026-12-14 every cordoned Claude launch proof fell short of
`context_severance`, which kept the #4617 cutover from finishing. Severance
needs an init event with no plugins and no MCP servers. Claude Code 2.1.346
loads `cc-plugin-privacy`, `cc-plugin-plugin-authoring`, and
`cc-plugin-verbs` under `--safe-mode`. The cordon's settings turned off only
`agents-md@builtin`. The image's managed settings don't help, because a
cordoned launch runs the host's CLI.

## Decisions

**Chose all 22 ids in the 2.1.346 binary over the three that load today.**
One machine's init event can't show a plugin that loads only for another
account, and that plugin would stop the cutover again. An id the build
doesn't know does no harm: the list passes on 2.1.341, which has no
`cc-plugin-plan`. No single switch turns them all off on 2.1.346: the
wildcards did nothing, the short ids of two loaded plugins did nothing, and
`--bare` can't use a subscription token.

**Chose a list fixed in code over finding the plugins at run time.** The list
is part of the cordon's configuration digest, so a change to it makes every
host prove again. A list read from the CLI would let the CLI under test
decide its own settings, and would need a second launch to read it.

**Kept both judges unchanged.** An empty `plugins` list stays the proof.
Accepting a plugin by name would trust the vendor's description of it. When a
later build adds a plugin, the judge refuses the launch, which is the safe
result.

**Chose `--settings` over managed settings on the host.** Managed settings
are machine-wide and would change the owner's own Claude sessions.

**Chose a check that runs the CLI directly over one that goes through the
cordon's launch.** `Backend.Launch` and `Backend.Review` refuse when the app
that started the test holds the screen recording or accessibility approval.
The check needs only the launch arguments, so `cordon.AgentArgs` is exported
and the check calls it instead of holding a copy.

## Limits

- **`cc-plugin-sec-default` ignores `--settings`.** It reads only managed
  settings. It didn't load on a host that has none. A host that has them, or
  an account whose organization sets them, could load it, and the judge would
  then refuse the launch. The list names it, but that entry can't turn it
  off.
- **The check uses a made-up token.** The plugins that load under a real
  subscription token are proven only by the launch proofs `prod` runs at
  start.

Revisit when a Claude Code release offers one switch for every built-in
plugin, when a launch proof names a plugin this list can't turn off, or when
the check fails on a build the owner wants to move to.
