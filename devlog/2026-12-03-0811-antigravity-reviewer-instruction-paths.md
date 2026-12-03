# Antigravity's Workspace Roots in the Reviewer-Instruction Class

Decision scope: #3948, tracker #3937. Evidence: the
[spike note](2026-12-02-1100-antigravity-spike.md) and
[report](../docs/spikes/antigravity-harness.md) item 7, and #3938's
[note](2026-12-02-1149-antigravity-third-harness.md). Tier A by path
(`daemon/internal/importer/`), so this note is mandatory.

## Decisions

- **Whole roots over a file list.** The importer's reviewer-instruction
  class matches `.agents/**`, `.agent/**`, `_agents/**`, and `_agent/**`,
  where it matched only `.agents/skills/**`. The spike found hooks and MCP
  servers from all four roots, and from plugins, running in every launch
  mode, and skills offered over ACP. Rules, agents, and settings it
  planted there weren't seen to load, but the plan lists rules and agents
  among what the CLI loads, and settings and registries sit in the same
  roots. Listing file names would miss the next one the CLI learns
  to load; a whole root covers it without a change here. `.gemini/**`
  and `**/GEMINI.md` already covered the rest of the spike's fixture.
- **Anchored at the repository root over `**/` forms.** The CLI loads its
  roots from the working directory and its ancestors (`docs/plan.md`,
  Antigravity: A Sign-In the CLI Holds; the spike didn't test a nested
  root), and
  the class anchors every vendor directory the same way (`.gemini/**`,
  `.claude/**`, `.codex/**`). `**/` forms would flag ordinary nested
  directories named `agents/` or `_agent/` for no loaded surface.
- **Registries aren't followed.** A registry file under a root
  (`.agents/skills.json`, `.agents/plugins.json`) is detected by its own
  path, so a change that points it somewhere new still surfaces. The
  directories it names (the spike's `tools/agent-skills/`) aren't matched:
  following them needs the registry's contents, not a path pattern, and the
  removal in #3952 follows them.
- **Detection stays advisory.** A match keeps the class's existing effect:
  advisory under the block and advisory stances, fatal under the
  specification finding profile, and never disableable by a trust profile.
  The class's old reason, that launches compose these files from the
  trusted base, doesn't hold for Antigravity, which runs workspace hooks.
  The reason that holds is containment by removal: the plan requires an
  Antigravity launch's working tree to carry none of these files, and
  #3952 builds that removal into the review provider. No Antigravity
  launch exists before it lands, so no launch runs a candidate's copy,
  and the finding surfaces the change for a reader.

## Rejected

- **Detection alone as containment.** The tracker first asked whether
  detecting these files was enough. The spike answered no: a hook would
  run as root beside the sign-in before anyone read the finding. So
  containment moved into the review provider (#3952), and this unit only
  widens detection.
- **Making the new surfaces fatal.** The issue contract keeps the class's
  effect unchanged. A fatal class would block every candidate that
  edits a repository's own Antigravity setup, though removal already keeps
  a candidate's copy from running.

## Refute-First Pass

One fresh-context reviewer tried to prove the change wrong.

- **Confirmed and fixed:** two overclaims in the doc comment and this
  note. One said the CLI never loads a nested root, which the spike didn't
  test. The other said the CLI loads rules, agents, and settings from the
  roots, which the spike didn't see.
- **Disproved by check:** case-folded and alias forms (`.AGENT/`,
  `_agents:ads/`) still match; every near miss fails at its first segment;
  the importer normalizes aliases before matching and git tree paths carry
  no `./` prefix; no other consumer, golden, `api/`, or `app/` file names
  these patterns; every path the spike's fixture plants under the roots,
  `.gemini/`, and the instruction files appears in the test.
- **Allowed by the contract:** a directory a registry names can change
  with no finding while the registry file stays untouched. Removal in
  #3952 covers it. A root-level file named `.agents` or `_agent` also
  matches, as a file named `.gemini` already does.

## Revisit When

- A build of `agy` loads a root from a subdirectory: widen to `**/` forms.
  The spike didn't test a nested root.
- #3952 lands an exported surface list this class can share, or the CLI
  gains a root or a loaded file outside these four roots and `.gemini/`.
