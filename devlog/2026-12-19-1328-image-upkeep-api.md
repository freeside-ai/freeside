# Retire Image Upkeep From the Client API

Level 9 removes the image-policy adoption kind, its facts and Swift
manifest details, and the upkeep payload on run holds (#4626). This lets
the [image retirement](2026-12-11-0129-retire-ward-and-images.md) proceed
without tying the client contract to the engine removal in #4628.
Signet projects holds separately from stored observations. It keeps
`image_upkeep_pending` because stored history uses that reason and the
engine can still record it. A held timeline's digest changes once when
the payload key disappears. The versioned `freesided inspect task` record
embeds the same task history. Projecting holds only for client responses
and their digests preserves the inspection format and its full details.

The floor stays at 8. The generated level 8 Swift client at `5362d02c9`
decoded the held-run golden's hold and the issue-comment facts golden
with the respective keys omitted. Signet returns 404 for stored adoption
facts, so it never sends the removed kind. Raising the floor would force
an unnecessary app upgrade.

The daemon still stores and processes adoption decisions. An existing
open item remains in the inbox, but the app cannot enable its actions
without facts. Retiring the Signet decision path, reconciling open items,
and removing image schedule and restart-blocker values require separate
work once producers stop.
