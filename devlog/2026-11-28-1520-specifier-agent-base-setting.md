# A No-Image Specifier's Image Is the Optional `images.agent_base`

#3705 adds the setting that names the image a project with no project
image runs its warded specifier on: Freeside's `agent-claude` base, pinned
by digest. The owner chose that base on 2026-11-26, while planning #3621,
because the specifier reads source and runs no recipe, so it needs no
project toolchain. The setting reaches `ClaudeDriverConfig.AgentBaseImage`
from the stored settings and from the deputy's `settings.json`; #3621 is
its first reader.

## A New Key, Not a Reused One

Chose a new key, `images.agent_base`, over reusing `images.agent` or
`images.review`:

- **`images.agent` already means something else.** In the deputy's file
  it seeds an absent admitted-image pointer, and in the stored settings it
  is a project's `agent_image`. Giving it a second meaning would let a
  file written for one read as the other, and a field that means something
  new gets a new name (AGENTS.md, Contract Changes).
- **`images.review` is usually the Codex base.** The reviewer's harness
  picks it, so it can't double as the Claude base a specifier needs.

The key sits in the instance `images` section, beside the other images
every project shares, not in a project's settings: the base is Freeside's,
not the project's.

## Not the `agent_base` Section, and Not the Admitted Base

The instance already has an `agent_base` section (#2338, #3726). It names
the repository upkeep builds the base from, and upkeep records the
admitted Claude base that project images build `FROM`. Chose not to read
that record for the specifier. It exists only when the section names the
daemon's repository and a project image is already admitted, since upkeep
publishes the base beside that image; an instance whose projects all have
no image has no such record. So the specifier's image needs its own
setting. Docs and refusals write this one in full, `images.agent_base`, so
the two names stay apart.

Revisit when no-image projects should follow the admitted base once one
exists: that would let upkeep move the specifier's image without the
operator re-pinning it.

## An Unset Key Is Left Out, Not Stored as Null

Chose `omitempty` on a pointer, as `macos_verification.port_base` does,
over an explicit null the first draft of #3705 asked for. Settings
decoding refuses a value that lacks a key unless the key is tagged
`omitempty` (`requireSettingsKeys`), and the store re-checks every stored
revision when it reads it. A required key would make every `images` value
already stored fail to read. Rejected:

- **A migration that rewrites stored `images` values** to add a null. It
  is Tier A data-rewriting work for a key nothing reads yet.
- **Loosening `requireSettingsKeys` for every pointer key.** That would
  make every optional-by-pointer key in every section silently absent,
  where today an absent key is refused unless its type says otherwise.

An `images` value with no agent base therefore encodes to the bytes it had
before this change, and a decoded `"agent_base": null` reads as unset and
encodes without the key. The compatibility runs one way. A daemon built
before this change refuses the key as unknown, and the store re-checks
every revision it reads, not only the current one, so once any `images`
revision sets the key, an older build can't read the instance settings,
even after a later revision leaves the key out. Setting it ties the
database to this build or later; the older build fails loudly rather than
running on a value it can't see. The deputy's file is stricter: its key may be
left out, but a null is refused as `images.agent_base is required`, as
every other optional key there is.
