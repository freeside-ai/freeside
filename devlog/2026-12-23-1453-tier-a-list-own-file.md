# The Tier A Path List Gets Its Own File

The Tier A path list moved from `AGENTS.md` to `docs/tier-a-paths.md`
(#4977, owner-approved). The rule stays in `AGENTS.md`: what each tier
requires, how to classify a change, and when to look a path up. No path
changed tier, and no entry was reworded.

## Why

At `e3800c1de` the list was 41,055 of the 111,175 bytes in `AGENTS.md`, and
every agent carried it on every turn. Most turns classify nothing, and
`scripts/tier-a-lookup.sh` already answers the question for a given path.

The expected saving is an estimate, not a measurement: about 10,000 tokens
per turn at 4 bytes per token. Much of that is probably cached input, so the
cost saving is likely smaller. #4818 can't count it: that issue freezes
project instructions within each benchmark pair and rules out moving this
list behind lookup tools as part of its own work.

## Decisions

- **Chose a plain document over a nested `AGENTS.md` or an `@` import.** The
  daemon composes every `AGENTS.md`, and every `CLAUDE.md` with its imports,
  into the instructions each agent carries. Either choice would have put the
  list straight back.
- **The lookup is an instruction, run twice.** An agent looks its paths up
  before the first commit, because the refute-first pass comes before that
  commit, and again before handoff. An agent that can't run the script reads
  the document.
- **A finding that rests on a tier quotes the lookup's line.** The daemon's
  finding adjudicator gets the instruction text and no tools, so it can no
  longer see the list. The drift auditor and the publication author lose
  sight of it too, but neither is asked to classify a path.
- **CI reports the tier and never blocks on it.** The `tier-a-paths` job
  prints each changed path's tier. Chose a report over a gate because being
  on a Tier A path isn't a fault, and CI can't tell whether the extra review
  happened.
- **The whole file is the list.** With no section to find, a heading of any
  level only closes the current item. A missing or empty list still exits 2,
  so the resolve check from `devlog/2026-11-07-1053-tier-a-path-check.md`
  stays and still can't pass vacuously.

## Accepted Risks

- **An agent can skip the lookup** and treat a Tier A change as ordinary. The
  instruction and the CI report reduce this; neither prevents it.
- **An agent's edit to the list no longer draws the importer's advisory
  finding,** which `AGENTS.md` gets by its name. No protection replaces it,
  because Freeside's trust profile protects no path of its own by owner
  decision (`devlog/2026-11-12-0908-freeside-unprotected-paths.md`). Instead,
  the lookup prints a line for the list file saying that changing which paths
  it lists needs a decision note, and the CI report shows that line.
- **The CI report reads the pull request's own copy of the list.** A pull
  request that removes an entry and edits that file reports the file as
  unlisted. The list file's line is what tells the reviewer to look.

Revisit when the instruction composers start including other files, or when
tiers are classified in code.
