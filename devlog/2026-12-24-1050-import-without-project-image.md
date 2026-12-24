# Import Settings Without a Project Image

Work unit: #4632. Mandatory note: Tier A work on `freesided settings import`
(`daemon/cmd/freesided/settings.go`), which writes the settings that decide
whether a project is served.

## Decision: Change the Import, Not the Scripts

Chose to stop `settings import` from storing the file's `images.agent` as the
project's `agent_image` over having `exit-root.sh` and `prod-onboard.sh` clear
the section after each import. A project sets exactly one of `agent_image` and
`recipe_binding`, and the store refuses a write that leaves both. Both scripts
import again with `-update` when a configuration changes. On a project that
onboarding had bound, that import would add the image back beside the binding
and be refused. Clearing afterwards can't help, because the import itself
fails.

`images.agent` is now optional in the file, and the import lists it under
`not_imported`. An existing settings file stays valid.

**What the import accepts now grants nothing.** A project can be stored with
neither an image nor a binding. The daemon still checks the settings when it
loads them and leaves that project out until onboarding binds a recipe. A test
covers that. An installed `prod` older than this change refuses a file without
`images.agent`, so `prod-onboard.sh` needs a build at or after it.

## Decision: Read the Bound Recipe From the Store

Chose to have `exit-root.sh` and `prod-onboard.sh` read `recipe_binding` with
`settings show` over keeping the approved recipe in their state files. The
approval command writes the binding, and an operator can change it with
`settings set`, so a copy in the state file could disagree with what the
daemon uses.

The binding alone doesn't prove that onboarding finished. The approval stores
it before it promotes the installation and activates the profile, so an
approval that fails in between leaves the binding behind. Both scripts also
require a completed approval in `onboard-approved.json`, and review again
until there is one.

## Decision: Prepare and Store the Same Settings

With a Codex reviewer, the review configuration digest covers the cordon's
Codex CLI as well as the reviewer's own settings, and `prod` refuses to
execute on an approval of another digest. `prod-onboard.sh` stored the cordon
after `auth prepare` had read a file without one, so the owner would have
approved a digest `prod` never accepts, and a rerun repeated it.

Chose to render the cordon into `settings.json` over setting the section
before `auth prepare`, because one file then feeds both the digest and the
store.

A directory an earlier version imported and didn't finish is refused. Its
settings may be older than what `settings set` stored since, and importing it
again would restore the old prompts and agent tree with no warning, while
skipping the import could leave the digest and the store apart. The owner
finishes such a project by hand.

Both scripts also refuse a Codex reviewer with no Codex CLI in the cordon.
The digest then falls back to the container reviewer's form, so the approval
succeeds and every review fails.

## Findings From the Refute-First Pass

No finding blocked the change. Two behaviors stay as they are:

- **An `-update` import keeps an old `agent_image`.** On a project that still
  has one, the import changes the other sections and leaves the image. Nothing
  runs, because the daemon leaves a project with an image out. Both scripts
  refuse such a project before they import.
- **An `-update` import can change a bound project's base ref and allowed
  paths.** The binding names neither, and `settings set` already allows both.
  `exit-root.sh` reviews onboarding again when they change.

## What a Rehearsal Proves Now

The composition preflight and the lineup probe left the daemon with the Ward,
so a rehearsal checks the configuration, the submit inputs, and the reviewer's
stored sign-in, and makes no provider call. A wrong model name or CLI shows
only at the deputy's start checks or its first launch. This loss was accepted
in the plan for #4632 rather than replaced by a new probe.

Revisit when exit runs lose owner time to defects a rehearsal could have
caught with a provider call.
