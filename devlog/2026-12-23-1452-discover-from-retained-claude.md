# Claude Model Discovery Runs The Retained Build

Work unit: #4841. Tier A: the change decides which host Claude executable
receives a setup token during model discovery, and how every host Claude
launch lays out its private copy.

## Decision

Model discovery resolves its CLI at each call with
`cordon.RetainedClaudeCLI`: the cordon's retained copy when it is intact,
and the configured `agent_cli` otherwise. #4830 made the cordon run a
retained copy, but discovery still read the vendor's path, so a vendor
update that removed the approved build ended discovery while launches kept
running. This is what `RetainedCodexCLI` already does for Codex.

`claudeinference` now keeps a bundled build's shape in its private copy:
the executable, `Contents/Info.plist`, and
`Contents/_CodeSignature/CodeResources`. macOS kills a lone copy of the
executable that Claude 2.1.347 and later ships, so reading the retained
copy alone would still have failed. The driver follows links before it
decides the layout, because the documented `~/.local/bin/claude` setting
leads to a bundle.

Rejected options:

- **Running the retained copy in place.** It would skip the private copy,
  but the driver hashes the bytes as it writes them, and that is what ties
  the bytes that run to the pin. A repair can also replace the retained
  copy between a check and an exec.
- **Letting discovery repair the copy.** Repair belongs to the cordon's
  pin check, which holds the repair lock. Discovery that finds a repair
  in progress falls back and, at worst, keeps the last catalog.

Judgment calls, `auth add`, and `probe-lineup` keep their configured path
and get the bundle layout, because they share the driver.

## Refutation

- **Running bytes that don't match the pin.** Disproved by a check: with
  other bytes in the retained copy, at the configured path, or in both,
  only the approved build ever runs, and discovery fails when neither
  matches. A link that moves between choosing the layout and copying the
  bytes changes only the layout; the digest still decides what runs.
- **Altered signed files beside a pinned executable.** Allowed: the driver
  doesn't check the signature of a build at the configured path. macOS
  killed a private copy of 2.1.357 whose signed files were altered. The
  retained copy's signature is checked before it is chosen.
- **Choosing the build once, when the daemon composes discovery.**
  Confirmed as a test gap by the fresh-context review, and closed: the
  removed-source test now makes the retained copy after discovery is
  composed.
- **A retained bundle losing to the configured path.** Allowed as a test
  gap: the choice checks Anthropic's real signature, so no stand-in bundle
  can pass it. By hand on 2.1.357, the intact bundle was chosen with the
  source gone, and one with an altered `Info.plist` was not. The bundle
  checks themselves have tests in `cordon`.
- **A stalled `codesign` or first exec.** Allowed: `codesign` runs under
  its own time limit, and the driver's existing 30-second `--version` limit
  bounds the exec.

Revisit when Anthropic changes the bundle's signed layout, or when
`claudeinference` stops running a private copy.
