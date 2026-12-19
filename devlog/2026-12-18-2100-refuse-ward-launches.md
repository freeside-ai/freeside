# Refuse Ward Launches at Admission

Chose to refuse each launch that resolves to the retired Ward class, and to
keep every record, class, and interface that a later VM backend would need,
over deleting the Ward code first or converting Ward work to the cordon
(#4624, tracker #4634). It carries out decisions 1 and 3 of
`devlog/2026-12-11-0129-retire-ward-and-images.md`. `daemon/README.md` (The
Retired Ward) lists the six seams and the tests that hold them open.

## Decisions

- **The refusal sits at admission, not in decoding.** Chose one check on the
  class a launch resolved to over making `ward` an invalid mode or the VM
  classes unknown ones. A general decode refusal would break the history,
  cancellation, and collection of work that already ran.
- **A stored Ward admission that never started is refused for good.** Chose
  this over admitting it again as a cordoned launch. The stored record is
  what was authorized, and the cordon's egress and credential rules differ
  from the ones it names. The engine reads "never started" from the driver,
  so a run that did start is still followed to its end.
- **An omitted runner class has two readings, kept apart by origin.** A new
  start that names none is cordoned. A stored intent that names none is the
  Ward's, because every older build wrote it that way. The stored reading is
  applied while the file is decoded, before the comparison with the durable
  admission. One shared default would have launched an old Ward intent on
  the host.
- **`StartSpec.RunnerClass` became `BackendClass`.** The meaning of the empty
  value changed, so the name did too, as Contract Changes asks. The stored
  JSON key and the Ward's omitted-class encoding stay as they were, so
  stored intents and older builds still read.
- **A missing image is a new admission encoding; a present one is not.** Only
  an admission with a `null` image is hashed under the new version, so each
  stored admission keeps its ID. `null` is accepted only for a host launch
  with a bound recipe.
- **Scenario fakes may still run a simulated Ward.** The stored-corpus
  fixtures resume old Ward work through publication, which needs a launch.
  The option refuses a stage driver that lacks the simulator's marker
  method, so a driver that starts real runners can't turn it on. Pruning
  those fixtures instead would have dropped the proof that old work resumes.
- **Review launches are refused in two places.** The Ward review source
  starts a review that was requested but never launched when it is only
  inspected. The engine's check alone would reach that path too late, so the
  daemon's composition also refuses in the source's admit hook. One
  constructor builds both the routed and the shadow source and sets the hook
  on each.
- **The client API gains no new refusal code.** The hold reads
  `admission_policy_refused`; the daemon's error names the retirement. A new
  code would change the client contract for a state that should not occur
  after the move to cordoned mode.

## Consequences

- A project not yet moved to cordoned mode starts no specifier or review,
  because both resolved to the Ward until the move.
- `freesided task-execution-mode -mode ward` now only stops a task.

## Refute-First Record

Each claim below was tested against the change.

- **Disproved: the nullable image moves stored admission IDs.** IDs computed
  by the build before this change are pinned in a test, for a Ward and a
  recipe-bound host admission. The corpus set that build wrote still
  resumes.
- **Disproved: an old intent that names no class can start on the host.** It
  decodes as the Ward's, so it differs from a cordoned admission and finds no
  Ward launcher, whether its launch had begun or not.
- **Confirmed and fixed: inspecting a requested Ward review starts it.** The
  composition's admit hook now refuses, as Decisions says.
- **Confirmed and fixed: a refused stored review kept its place.** A primary
  review admitted before the retirement and refused on replay held its
  usage-pool slot and its memory while its run stayed open. The refusal now
  releases both. A refused shadow review already released its own.
- **Confirmed and fixed: an Antigravity reviewer hid the retirement.** Its
  Ward source refused to inspect any review, so a stored review that never
  launched ended its run on a configuration failure that didn't name the
  retirement. The source now names it when no launch was recorded, and in
  every refusal that stops a launch, so a failed journal read can't hide it.
- **Confirmed and covered: some gates had no test.** The review found six:
  the admit hook, the abort of a refused shadow review, the retirement's name
  on a review of a project with no image, the release of a dispatch
  reservation that a stop left behind, the refusal of the review default
  used when no project authority is composed, and the check that lets a Ward
  attempt finish when a stop hid its recorded start. Removing each gate in turn
  found four more: the switch that tells reviews whether the Ward is
  simulated, the host limit of a Ward start, the class an unnamed start is
  authenticated under, and the version that hashes an admission with no
  image. Removing any of the ten now fails a test.
- **Declined: a failed journal read makes an unstarted review look started.**
  The engine reads an unexpected inspection error as "started" so that it
  keeps following real work. The review still can't launch, because each
  Ward source refuses. Its run ends on a failure that names the retirement
  instead of a hold that does, and neither resumes by itself.
- **Disproved: startup review recovery can launch a Ward review.** It only
  cleans up and records the review lost.
- **Allowed: daemon start can still start Ward VMs for conformance probes
  while a project uses the Ward.** They run no task's work. #4625 removes
  them.

Revisit when a workload needs a VM wall that the cordon, repository CI, and
the owner's merge gate don't cover. A new backend then needs a runner class,
a stage port, a conformance suite, and a change to this refusal.
