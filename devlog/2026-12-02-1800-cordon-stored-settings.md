# Compose the Cordon From Stored Settings

Issue #3850. Tier A: stored run settings (`internal/domain/instance_settings.go`,
`internal/daemoncompose/settings_gate.go`, `internal/daemoncompose/run_settings.go`)
and the cordon's configuration (`internal/daemoncompose/cordon_backend.go`).

## Decision

The installed daemon and a deputy compose the cordon from settings, not
only from `-cordon-*` flags. Two new instance sections hold it: `cordon`
(`agent_cli`, `agent_cli_sha256`, `projects`, optional `protected_roots`)
and `execution_host_launcher` (`socket`). A deputy's settings file takes
optional keys of the same names and shapes. `scripts/prod-onboard.sh` sets
both through `prod_onboard.instance_sections` after the import, never
through the imported `settings`.

Before this, nothing but a hand-started daemon could configure a cordon, so
the installed daemon and every deputy held each writer of the default class
under `backend_not_conformant` until a project chose the warded class.

## Rejected Options

- **One `cordon` section holding the socket too.** Rejected because the
  daemon reaches named hosts' launchers whether or not it composes a cordon
  on its own host. A launcher-only daemon would need a cordon section with
  empty paths, which the shape check would have to accept, so an empty
  `agent_cli` could no longer mean a mistake.
- **Store the three durations.** Rejected because no operator has needed a
  value other than the flags' defaults, and each stored field is one more
  input the settings gate validates and the configuration digest binds. The
  defaults moved to exported constants that the flags and the settings path
  share, so the two can't drift. Revisit when a host needs a different stall
  limit or end grace.
- **Derive `protected_roots` instead of storing it.** Rejected because the
  daemon can't see another instance's root on the same Mac: a deputy beside
  `prod` is the case the field exists for. The daemon's own configured
  directories stay protected without being named, as with the flags.
- **Check paths exist in the settings gate.** Rejected because the gate runs
  on the writer's host while the paths are the run account's, and a set
  that passed would still go stale. The gate checks shape (clean absolute
  paths, a 64-digit lowercase digest, no repeated root). Existence is
  checked where it matters, at composition: the installed daemon's start
  fails under a named `cordon` host check whose fix names the section, and
  serves driverless as for any other failed host check.
- **Let onboarding import the sections with the rest of `settings`.**
  Rejected because the imported settings are the deputy file's shape, and
  the onboarding config already names instance sections it sets after the
  import (`image_builds`, `agent_base`). The script refuses
  `settings.cordon` and `settings.execution_host_launcher` with a message
  naming where they go, so a cordon can't be half-applied.
- **Change the API schema.** Not needed: `GET /settings` lists sections by
  name and returns each value as stored JSON, so the new sections appear
  without a contract change. The app's fixture lists them.

## Trust Boundary

The sections are stored authority: they choose which binary runs every
cordoned writer and which roots it can't reach. `LoadRunSettings` re-runs
the current settings gate on every read, so a stored value the current
rules refuse (tested with a digest rewritten to uppercase in the database)
fails the load rather than composing. The conformance suite still checks
the binary's digest against the file, so a stored path to a replaced binary
fails the proof, and the class stays undeclared.

## Refute-First Pass

One fresh-context reviewer tried to prove the change wrong. Each claim
below is confirmed or disproved by the check named.

- **Disproved: a mistyped key drops silently.** Section values decode
  strictly, so `protected_root` for `protected_roots` is refused
  (`settings_test.go` unknown-key case).
- **Disproved: a stored bit outlives current rules.** The loader re-checks
  every section on read (`TestLoadRunSettingsRefusesAStoredCordonCurrentRulesRefuse`).
- **Disproved: `prod`'s database or root is reachable by a launch.** The
  database sits inside the protected publication state directory, and the
  rule file already denies the instance root.
- **Confirmed and fixed: `cordon: null` passed the onboarding guard.**
  `has("cordon")` is true for null, and `settings set -value null` clears
  the section, so a cordoned project imported with no cordon. Every
  `instance_sections` value must now be an object.
- **Confirmed and fixed: a class named after the import never reached
  the store.** A directory imported warded, whose config then named
  `cordoned_host_process`, skipped both the import and the warded set and
  reported success. The script records the class the import carried and
  sets a different named class once.
- **Confirmed and fixed: the `cordon` check's labels.** Evidence named
  only flags, the fix blamed the section for a missing daemon directory,
  and the backend's own refusals (a protected root inside the runs root)
  got the unnamed card. Evidence now names the section field beside the
  flag, the fix names either cause, and `cordon.ErrInvalidConfig` maps to
  the named check.

## Departure

The acceptance test shows a stored cordon reaches composition and that a
failed proof leaves the unattended floor unmet, so a writer holds. It does
not show a passing proof offering the class: that needs a real sandboxed
conformance pass, which a unit test can't stub because the backend declares
only from a proof the cordon package concludes itself.
