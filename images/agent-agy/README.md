# Antigravity Review Image

The digest-pinned image the Antigravity CLI, `agy`, runs in: the review
provider, the sign-in guest, model discovery, and the usage reading all launch
it (plan §5.4, **Antigravity: A Sign-In the CLI Holds**). It carries one pinned,
unmodified `agy` on the ward's Debian base with `git` and CA certificates, the
guest the spike built by hand
([`docs/spikes/antigravity-harness.md`](../../docs/spikes/antigravity-harness.md),
header and item 2). Nothing launches it yet; the daemon units that do (#3945,
#3952, and the discovery and usage units) build their launches against the
layout below.

Plan §5.7, **Golden Agent and Project Images**, is the canonical shape
contract. This README records this image's pins and the runtime details those
launches rely on. Each measured fact cites the spike report item that measured
it; none was re-measured for this image except what `scripts/check-agy-image.sh`
runs (Checks, below).

Build it for local use, and print its digest reference, with
`scripts/build-agent-agy-image.sh --local-registry-port 5000`; check it with
`scripts/check-agy-image.sh <reference>`. Use `--registry HOST[/PATH]` instead
for a shared image. The image is `linux/arm64` only: Apple `container` on Apple
silicon is the Phase 1A runtime.

## Pinned Inputs

| Input | Pin |
| --- | --- |
| Base | `docker.io/library/debian:trixie-slim@sha256:020c0d20…`, the Codex image's base |
| `agy` | 1.5.22, build `1.5.22-5241614164164608`, the build the spike tested |

The Containerfile fetches
`https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.22-5241614164164608/linux-arm/cli_linux_arm64.tar.gz`,
checks the tarball against sha256
`e30a9c3967d83cbd133db82270f2f594cecf2d69b015d233687c0b9554478df1`, extracts
only its `antigravity` member, and checks that against sha256
`7168f58a1793e4aa793206aef3b5b250b4d0db22f145a631235f71953d4723bf` (spike
report header). It never reads the release manifest's "latest" pointer.

**Bumping the pin is more than new digests.** Google's terms permit running
the unmodified harness, so a new build needs the terms re-read for it, and the
spike's facts that this image and its launches rest on (items 1, 2, 4, 6, and
whatever else the launching units cite) re-proved on it. A build that differs
reopens the fact it changes. The build script takes no version override for
that reason: a bump edits the Containerfile.

`ca-certificates` and `git` come from Debian's archive and are **recorded, not
pinned**: their observed versions are written into
`/usr/local/share/freeside/image-manifest.txt` in the image, with the base
image, the version `agy` reports, and the binary's sha256. An exact apt pin
turns unbuildable once Debian drops the superseded version from its mirror.

"Reproducible" therefore means pinned inputs plus a recorded digest, not a
bit-identical image: Apple container's build metadata varies between otherwise
identical invocations (see
`devlog/2026-07-21-1108-apple-container-exporter-seeding.md`).

## What the Image Carries and Why

- **`/usr/local/bin/agy`**, the released binary as fetched, mode 0755, renamed
  from the tarball's `antigravity`. Nothing patches, wraps, or shims it: the
  plan's invariant reaches the harness only through the unmodified CLI's
  supported interfaces.
- **`git`**, because a review reads the repository's history.
- **CA certificates**, for the provider hosts behind ward's allowlisting proxy.

Nothing else is installed. `curl` fetches the release in the build stage only.

## What the Image Deliberately Omits

- **No D-Bus and no secret-service provider.** Without them the CLI keeps its
  sign-in in a file under `$HOME`,
  `.gemini/antigravity-cli/antigravity-oauth-token`, mode 0600 (spike item 2).
  That file lives on the home volume Freeside owns. A keyring would move the
  sign-in out of that volume and out of the plan's store contract, so the image
  check fails when D-Bus or a keyring provider is present.
- **No ward egress witnesses.** BusyBox `nslookup`, `nc`, and `wget` serve only
  the writer conformance suite (`daemon/internal/ward/suite.go`), and no review
  launch runs it. A writer image for `agy` is later work (#3957).
- **No `ENV`, `WORKDIR`, `ENTRYPOINT`, `CMD`, `USER`, or `VOLUME`.** Ward's
  check 2 (`daemon/internal/ward/conformance.go`, `verifyAgentAllowlist`)
  compares the created container's environment against exactly the fixed PATH
  plus the daemon-supplied list, and Apple `container` 1.1.0 merges image
  environment into that report, so any image variable fails every launch. That
  includes `AGY_CLI_DISABLE_AUTO_UPDATE`: the launch sets it, not the image.
  `scripts/check-agent-image.sh` proves the realized result.

`LABEL` is not inspected by the gate and carries the provenance:
`ai.freeside.agy.version` and `ai.freeside.agy.sha256`.

## Contract for the Daemon

What every launch of this image supplies:

- **`AGY_CLI_DISABLE_AUTO_UPDATE=true`.** With it set, no guest asked for the
  update host in any spike run (item 1). The image can't set it (previous
  section).
- **`HOME`, on a Freeside-owned volume.** The CLI keeps its sign-in, its
  settings, its workspace-trust list, and its plugin registries there (items 2
  and 15). Every run mounts the home read-only, and the CLI still renews an
  expired access token in memory (item 4). Only the sign-in guest mounts it
  writable, alone; `container` 1.1.0 attaches a writable volume to one guest at
  a time (item 4).
- **The re-sign-in path is `agy acp --login`,** run with a terminal in a guest
  on the home volume. The full-screen interface never runs on the home: it
  printed an unusable link, and it can write a trust entry that covers every
  later workspace (item 2).
- **The command is daemon-owned.** The image defines none; the gate
  inspect-verifies the daemon's command before the container starts.
- **Egress never admits the update or telemetry hosts.** The update host is
  `auto-updater-974169037036.us-central1.run.app` (item 1) and the telemetry
  host `play.googleapis.com` (items 4 and 9). The spike refused both on every
  run, and no run failed for it (item 4).

## Checks

`scripts/build-agent-agy-image.sh` asserts, with networking off, that the built
image's `agy --version` reports the pin before it pushes anything.

`scripts/check-agy-image.sh` runs `scripts/check-agent-image.sh` first, then
checks, in the image:

- The binary's sha256 and reported version match the Containerfile's pins.
- No D-Bus daemon or keyring provider is on `PATH` or installed.
- No update host is asked for at start. The CLI runs, signed out, on an
  internal network whose only route is a recording proxy that refuses every
  request. A control request first proves the proxy records. This shows what
  the CLI asks for when signed out; what it asks for when signed in is the
  spike's evidence (item 1), not this check's. It doesn't prove the
  self-update variable works, since signed out the spike saw no update
  request even with it empty (item 1); the check prints every recorded
  authority so a reader can see whether the CLI used the proxy at all.
