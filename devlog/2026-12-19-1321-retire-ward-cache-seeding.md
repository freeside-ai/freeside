# Stop Ward Cache Seeding Before the Drain

For #4627, we chose to refuse cache inputs while retaining the old object
roles. [Ward retirement](2026-12-11-0129-retire-ward-and-images.md) stops
new admissions before the owner drains existing runs. An older handoff can
still own a seeder and a volume. The cache source was never serialized, so
recovery must look for both objects even when the rebuilt intent has no
source. The existing ownership checks still govern removal. Dropping those
roles now could strand resources.

## Retired Gates

- **Production and selection.** No worker builds caches, and neither writers
  nor verification select one. The checks for a served tip, repository,
  ancestry, image, toolchain, recipe, budget, retention, and interrupted
  builds went with those operations. The per-repository upkeep test stays.
  The store and its own archive checks remain until #4628.
- **Writers.** Stage and Ward refuse a supplied source. No unpack, seeder,
  copy, or writable cache volume remains to fail or isolate. Tests for
  seeded topology, fallback, partial cleanup, and live copy isolation give
  way to refusal before runtime access, a cold handoff, and rejection of
  cache mounts and variables in requested and inspected configurations.
- **Verification.** Removing the optional room method removes the cache
  directory and override inputs that its validation screened. Preparation
  and the recipe still run offline with only the authenticated workspace.
  Old cache evidence never determined whether a verdict could be reused.

## Refutation

Against the pre-change code, 4,096 generated cases per comparison preserved
Claude workspace names, stage workspace decisions, stored preparation
decisions, and cold writer specifications and allowlist decisions. The
handoff role golden still covers both old objects. The refusal fixture
observed neither unpack nor runtime calls. Digest, cold, and absent cache
evidence all allowed reuse under the existing checks.

The Claude scanner, ownership checks, credential seeding, enrollment, and
networkless probe checks matched the original bodies. The test still opens
the temporary store. Moving the probe into a shared fixture brought its log
reader under the subprocess check, so it now bounds the combined output
wait with `procbound.Run`. The probes compiled with their opt-ins off.
This comparison does not establish live runtime behavior.
