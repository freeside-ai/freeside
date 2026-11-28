# Uncordoned Runs Get a Class Per Setting and Never the Daemon Owner's Account

#3629 lands the contract for writers that use the iOS Simulator or control
the desktop. Plan revision 137 replaced per-run grants with two standing
project settings, `simulator` and `desktop_control`, honored only on a host
whose run account isn't the daemon owner's (`docs/plan.md` §5.7 Cordoned
Runs). This note records how the settings became classes, and the rules
that keep such a run off the daemon's host. Source:
`devlog/2026-11-25-0151-cordoned-runs-on-hosts.md`.

## One Class Per Combination of Settings

Chose three runner classes, `uncordoned_simulator_host_process`,
`uncordoned_desktop_host_process`, and
`uncordoned_simulator_desktop_host_process`, over keeping
`cordoned_host_process` and recording the settings as fields on the
admission. A class is what a proof is keyed by, what `ProvableCapabilities`
bounds, and what `RequiredCapabilities` sets the unattended minimum for. A
class per combination keeps each of those exact for what the run may do. A
proof of the cordon can never stand in for an uncordoned run, and a stored
cordoned admission or proof reads as before. Fields on the admission would
have needed a ceiling and a floor that vary with them, plus a new admission
encoding, which this unit mustn't change. Rejected as well: one uncordoned
class with the settings as fields, which has the same problem one level
down.

Each uncordoned class runs under the cordon's rules where the two share a
path (`RunnerBackendClass.RunsUnderCordon`): the host's network, no memory
reservation, the cordoned launch cap, the stage driver's cordon port, and
the first-writer pin. The few sites that stay cordoned-only say so in a
comment, such as the cordon gate's token read.

## A New Capability, Not a Split One

Chose a new capability, `supports_cordoned_launch_denial_outside_simulator`,
over splitting `supports_cordoned_launch_denial` into parts. The Simulator
lifts the launch denial only for its own devices. The new capability says a
run can't start anything outside the cordon through launchd or Launch
Services, and says nothing about a device. The Simulator classes declare it
in place of the full denial. The desktop class declares the cordon's four,
because no capability names screen capture or input yet (#3602). Splitting
the existing capability would have changed `CordonedCapabilities()` and so
every stored cordoned proof's meaning.

## The Settings Move Only a Cordoned Writer

Chose to map a writer through the settings only after it resolves to the
cordon (`domain.UncordonedClass` in `Engine.writerClass`), over letting the
settings pick a class on their own. A warded writer, whether from
`writer_class` or a task's requirement, is unchanged, and `writer_class`
can't name an uncordoned class. A setting changed mid-run holds the next
writer with the class-change notice, as a `writer_class` change does. That
notice's remedy names the settings that restore the pinned class.

## Never the Daemon Owner's Account, Checked at Every Layer

An uncordoned run is refused on the daemon's host, or on any host whose run
account is the daemon owner's, at five layers:

- Engine placement (`engine.placeUncordoned`).
- `ExecutionAdmission.Validate`, which checks the host id only.
- The store's write gate (`store.ReadTx.RequireUncordonedHost`), which
  refuses a host with no record or the owner's account.
- The start authority, which runs the same gate again.
- The stage driver, on the daemon's host.

Chose to re-check the account at the start authority, over trusting the
write gate. A host can be removed and added again under another account
between admission and start.

## The Cordoned Launch Hold, Reused

Chose to hold a launch no host can take under `cordoned_launch_cap`, with
its fact naming each host and what closes it, over a new hold reason. The
hold's fact was built for a reason to wait that a later unit adds "becomes
a condition on a host" (#3641). The daemon owner's host lists the setting's
own condition, `no_desktop_control` or the new `no_simulator`. A host that
can't run the Simulator is a condition for the same reason. The launch
joins no cordoned launch order (`errUncordonedHostsClosed` in
`recordLaunchOrder`): it waits on a host, not on the cap, so it holds back
no cordoned launch. Placement takes the open host with the lowest id;
choosing by worktree or by load is #2166's.

## The Running Configuration Has a Host

Chose to give the running-configuration digest the admission's host
(`admissionauth.Authority.BackendConfigurationDigestFor`, the engine's
`runningConfigurationDigest`) over a per-class digest. An uncordoned class
has no configuration on the daemon's host and one per host elsewhere, so a
digest without a host can't be right for both. The composed daemon yields
none for any uncordoned class until #3630 and #3631 add the rule files.
Until then every unattended uncordoned launch holds on `proof_not_current`.

## The Class Travels to the Backend

`cordon.LaunchRequest` and the host launcher's launch frame carry the
class. The frame omits it for the cordoned class, so a cordoned launch's
bytes don't change, and a launcher that predates the field refuses a frame
that carries it, because launch frames decode strictly. The backend refuses
an uncordoned class before its probe starts a process
(`cordon.ErrUncordonedClass`), and it refuses a request with no class
rather than read it as cordoned.

Revisit when #3630 or #3631 adds a rule file: the backend's refusal, the
gate's cordoned-only token read, and the composed daemon's empty
configuration are the three places that open.

## Refute-First Pass

The steps that touch the backend, the host launcher, and admission were each
checked inline for a way an uncordoned launch could run cordoned or on the
daemon owner's account, and none was found. One fresh-context reviewer then
read the whole change and found no blocker. Its five findings, all
unreachable while no code outside tests adds an execution host:

- **Confirmed, fixed:** placement opened a host on any passed proof, so a
  lower-id host whose proof lacked a floor capability shadowed a fully
  proven one, and the admission's floor check then ended the whole dispatch
  pass. Placement now requires the proof to declare the class's unattended
  floor, which also closes the pass-ending path.
- **Confirmed, deferred (#3774):** a run-account refusal at record or start,
  after a host is re-added under the owner's account, has no hold class and
  ends the pass; and the cap's hold fact names the remote host for an
  instance-wide count.
- **Allowed:** a capability-retry or attachment run with a setting holds on
  the closed hosts first and gets its notice on the pass a host opens. It
  can't run either way, and its hold says why.
