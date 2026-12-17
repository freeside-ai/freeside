# The Cordon Denies The Owner's Antigravity Stores

Work unit: #4650. Tier A: the change edits the cordon's rule file.

## Decision

A cordoned run can neither read nor write `~/.gemini` or
`~/.config/antigravity`. The rule file allows by default, so before this a
run on a host where the owner uses Antigravity could read that sign-in or
change that configuration. The spike records name both paths
(`docs/spikes/antigravity-harness.md`, item 2).

Chose to deny both directories whole over denying only the token and the
plugin secret file. `~/.gemini` also holds settings and state that steer the
owner's own sessions, so a run that could write there could act through a
later session of the owner's, and a file list breaks when the CLI renames a
file. `~/.codex` is denied whole for the same reasons.

The conformance suite names both directories, so every full pass and pre-job
probe checks them on each host. The rule file's bytes are part of the
configuration digest, so each host proves its cordon again after the update.

## Limits

- **The list names known paths.** A store an Antigravity tool keeps anywhere
  else needs its own rule. The records name only these two.
- **A cordoned Antigravity launch must keep its sign-in outside both paths**
  (#4638). Plan §5.4 already requires a home Freeside owns, never the
  owner's, so the deny needs no exemption.

- **A link the owner made is outside the rule.** If `~/.gemini` is itself a
  symlink to another directory, or a file in it has a hard link elsewhere,
  the other name stays readable, and the host probe doesn't notice. A run
  can't create either link. Every denied home path has this limit.
- **The host probes check reads only,** as for `~/.codex`. The launch test
  checks the write denials.

## Refutation

- **Another name for a denied file.** Disproved by a check under
  `sandbox-exec` with the two rules: a different letter case, the
  `/System/Volumes/Data` and `/.vol` paths, `..`, a symlink from an open
  directory, a new hard link, and a clone were all refused. The existing
  rename guards cover the home and `~/.config`, and the launch test still
  refuses both renames.
- **A launch that needs either directory.** Disproved for what runs today:
  no Claude or Codex launch names either path, and no cordoned Antigravity
  launch exists yet.

Revisit when an `agy` version moves its stores, or when the cordon stops
allowing by default.
