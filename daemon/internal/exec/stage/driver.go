package stage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// Config is the driver's composition. Ports are required unless documented
// otherwise: a nil required port would silently drop a containment or
// durability guarantee.
type Config struct {
	// ErrorPrefix preserves provider-specific error text at this shared boundary.
	ErrorPrefix string
	// DisplayName is the provider name used in terminal summaries.
	DisplayName string
	// Provider renders the provider-specific prompt, handoff, and identities.
	Provider Provider
	// CredentialMount is the immutable capability topology for the provider's
	// sole identity-bound mount. Ward authenticates its dynamic volume.
	CredentialMount CredentialMountPolicy
	// ProviderConfigError preserves provider-specific construction validation
	// without widening the runtime port. Nil means the provider is configured.
	ProviderConfigError error
	// Lifetime is the owning daemon's lifetime, not a reconcile-pass context.
	// Every external writer is canceled when it ends.
	Lifetime context.Context
	// Dir is the driver's private state directory.
	Dir string
	// SeedRoot is where daemon-owned base checkouts are materialized. It must
	// be the same root the ward Config declares, since the gate refuses a
	// seed source outside it.
	SeedRoot string
	// ExportRoot is the daemon-owned durable root the ward Config declares.
	// Returned and replayed export paths must be direct children of this
	// exact root before the driver permits any read or deletion.
	ExportRoot   string
	Gate         Gate
	Seeder       Seeder
	Exports      ExportRecorder
	ImportStarts ImportStartRecorder
	Outcomes     OutcomeRecorder
	Authority    AdmissionAuthority
	// Artifacts persists released evidence before the export directory is
	// removed; a result may name only what it has stored.
	Artifacts Artifacts
	// Cordons holds the port a cordoned start (exec.StartSpec.RunnerClass)
	// runs through on each execution host, keyed by the host the start
	// names (exec.StartSpec.ExecutionHostID). A cordoned start naming a
	// host with no gate is refused, so nil or empty refuses every cordoned
	// start.
	Cordons map[domain.ExecutionHostID]CordonGate
	// CordonRunsRoot is the cordon's runs root. A cordoned run's released
	// export must be exactly <CordonRunsRoot>/<runID>/export, on every
	// host: a host's client receives its exports there. It is required
	// with any cordon gate, and may be set without one so a cordoned
	// intent's history stays readable after the cordon is unconfigured.
	CordonRunsRoot string
	// HostLost reports whether the operator declared an execution host lost.
	// The attempts of a lost host end without asking it, whether or not
	// Cordons has its gate (lost_host.go). Nil means no host is lost.
	HostLost func(context.Context, domain.ExecutionHostID) (bool, error)
	// PreJob is the production backend's lightweight fail-closed probe. It
	// runs after duplicate arbitration and before materialization or intent
	// persistence, so a refused probe starts no work and a duplicate replay
	// does not depend on current runtime health. It receives the
	// authenticated start's image, so the probe runs in the image the
	// attempt was admitted on (#3211).
	PreJob func(context.Context, domain.InvocationID, domain.ImageRef) error
	// Stall, when set, hears the running writer's stall heartbeat for the
	// invocation (ward.HandoffSpec.Stall). It is advisory: it never changes
	// the handoff's result, the writer's budget, or the journaled spec.
	Stall func(ctx context.Context, id domain.InvocationID, stalled bool) error
	// AdoptedRegistryHosts, when set, returns the registry hosts the
	// repository's approved image-policy adoption cards added. A
	// provider_registry start reads it once and records the effective set
	// (declared plus adopted) in its intent; every later handoff rebuild
	// reuses that record and reads the hook again only to re-gate the
	// recorded hosts beyond the declared set. Nil means declared hosts only.
	AdoptedRegistryHosts func(ctx context.Context, repositoryID int64) ([]string, error)
	// Import carries the gauntlet policy the candidate is imported under:
	// the declared path allowlist. Authority widens it with the exact
	// admitted trust profile before every import.
	Import importer.Options
	// Preparation is the project image's workspace-hydration argv (the
	// image-owned freeside-project-prepare helper). When set, the launch
	// command runs it in the root phase so the implementer can execute the
	// admitted verification recipe over hydrated dependencies (#522). It is
	// composition config resolved from the immutable project_images record, not
	// per-attempt state, so recovery re-derives the same command; empty leaves
	// the attended launch command unchanged. An admission whose
	// exec.StartSpec.WorkspaceHydration skips hydration runs without it for
	// that start alone. New re-gates it to empty or the
	// fixed helper (projectimage.PreparationPath): the value reaches root argv,
	// so this exported constructor is a trust boundary that re-runs the policy
	// gate rather than trusting an arbitrary caller-supplied command (AGENTS.md
	// daemon conventions), the same gate composition and onboarding apply.
	Preparation []string
	// Now supplies the pinned instants a replayed pipeline reuses.
	Now func() time.Time
	// RecoveryGrace bounds how long the driver retries recovery of a released
	// export (phaseExported/phaseImportPending) whose import keeps failing
	// retryably before it commits a failed outcome and frees the identity's
	// execution slot (issue #1181). Zero selects defaultRecoveryGrace; the
	// freesided composition leaves it zero.
	RecoveryGrace time.Duration
	// RecoveryStall, when set, hears when recovery of a released export has
	// kept failing retryably, or when a preterminal intent's current-policy
	// re-check has been held retryably, for RecoveryNoticeAfter, and again
	// when that deferral or hold ends for any reason: success, a re-check
	// answer (pass or refusal), a permanent conclusion, abandonment after
	// RecoveryGrace, or loss (#3428, #3654). It is advisory, like Stall: it
	// never changes the recovery's result, the hold, or the grace, and a
	// failed raise is retried on the next failing pass. The driver calls it
	// with no lock held.
	RecoveryStall func(context.Context, RecoveryStall) error
	// RecoveryNoticeAfter is how long recovery of a released export may fail
	// retryably, or a current-policy re-check may be held retryably, before
	// RecoveryStall hears of it. Zero selects defaultRecoveryNoticeAfter; the
	// freesided composition leaves it zero. For export recovery, a bound at
	// or past RecoveryGrace raises no notice: abandonment comes first and its
	// execution-failure card replaces it. A held current-policy re-check has
	// no grace and is never abandoned, so the notice fires once the hold
	// reaches RecoveryNoticeAfter.
	RecoveryNoticeAfter time.Duration
	// Logger reports what the asynchronous pipeline does. The pipeline has
	// no caller to return an error to once a handoff is running, so without
	// it a retained terminal-write failure stays invisible until the next
	// Inspect. Nil discards the records.
	Logger *slog.Logger
}

// Driver is the provider-neutral durable stage driver. It implements
// exec.MaterializedStageDriver; the daemon wraps it in
// exec.MaterializingStageDriver so digest verification always completes
// before an intent is committed.
type Driver struct {
	recoveryLauncher func(context.Context, domain.RunID, func(context.Context) error) error
	recoveryObserver func(context.Context, domain.RunID, func(context.Context) error) error
	errorPrefix      string
	displayName      string
	dir              string
	seedRoot         string
	exportRoot       string
	seedMu           sync.Mutex
	seedFS           *os.Root
	// seedCleanupWarned records, per invocation, the last terminal-seed-cleanup
	// failure already reported (by error identity), so a persistent removal
	// failure logs once rather than on every idempotent Inspect/Collect, yet a
	// change to a different failing target still warns: cleanup stops at the
	// first undeletable name, so once an operator repairs it the sibling
	// becomes the new blocker and must be reported. Guarded by seedMu; a full
	// success clears the entry.
	seedCleanupWarned map[domain.InvocationID]string
	gate              Gate
	cordons           map[domain.ExecutionHostID]CordonGate
	cordonRunsRoot    string
	seeder            Seeder
	exports           ExportRecorder
	importStarts      ImportStartRecorder
	outcomes          OutcomeRecorder
	authority         AdmissionAuthority
	artifacts         Artifacts
	provider          Provider
	credentialMount   CredentialMountPolicy
	preJob            func(context.Context, domain.InvocationID, domain.ImageRef) error
	stall             func(context.Context, domain.InvocationID, bool) error
	recoveryStall     func(context.Context, RecoveryStall) error
	adoptedHosts      func(context.Context, int64) ([]string, error)
	imports           importer.Options
	prepare           []string
	now               func() time.Time
	lifetime          context.Context
	hostLost          func(context.Context, domain.ExecutionHostID) (bool, error)
	logger            *slog.Logger
	// recoveryGrace bounds retryable recovery of a released export before it is
	// abandoned as failed (issue #1181); resolved from Config.RecoveryGrace or
	// defaultRecoveryGrace.
	recoveryGrace time.Duration
	// recoveryNoticeAfter is how long a deferral or current-policy re-check
	// hold runs before recoveryStall hears of it; resolved from
	// Config.RecoveryNoticeAfter or defaultRecoveryNoticeAfter.
	recoveryNoticeAfter time.Duration

	// mu serializes state transitions per invocation. StartWithInputs owns
	// duplicate arbitration (exec.MaterializedStageDriver), and the pipeline
	// commits through the same lock so a concurrent Collect never observes a
	// half-written transition.
	mu         sync.Mutex
	running    map[domain.InvocationID]*session
	recovering map[domain.InvocationID]struct{}
	// deferred tracks, per invocation, how long recovery of a released export
	// has been failing retryably, so the driver can abandon a permanently
	// stranded invocation once the grace elapses rather than retry it forever
	// (issue #1181). Guarded by mu. In memory only: a restart restarts the
	// clock, and a persistent fault re-accumulates within one more grace.
	deferred map[domain.InvocationID]recoveryDeferral
	// recoveryNotices holds the invocations whose stalled-recovery notice
	// may be open: a raise was attempted (for an export deferral or a held
	// current-policy re-check) and no resolve has succeeded since.
	// resolveRecoveryNotices resolves each one whose noticed stall has ended.
	// Guarded by mu. In memory only, like deferred and currentCheckHolds: the
	// daemon's startup sweep resolves whatever notice a restart left open.
	recoveryNotices map[domain.InvocationID]recoveryNotice
	// quarantined holds the intent file names the last Reconcile pass
	// quarantined (#386). Guarded by mu. In memory only: each start
	// re-derives it, so a repaired intent is adopted at the next start.
	quarantined map[string]struct{}
	closed      bool
	// recoveryFailures holds, per invocation, the error a recovery Inspect
	// started returned, for the next Inspect to report once. A refused
	// relaunch is kept in relaunchRefusals instead. Guarded by mu.
	recoveryFailures map[domain.InvocationID]error
	// checkRefusals and relaunchRefusals hold, per invocation, the
	// current-policy refusal Inspect has reported or is about to: the
	// re-check's, and the refused relaunch of a cordoned run that never
	// started. Inspect answers the kept refusal wherever it would answer
	// running and not live, until the refused check passes, so the engine,
	// which clears its hold on running, keeps one hold for the whole refusal
	// (#3894). Each is also dropped once it no longer applies: the phase
	// moved, a session is live, the intent ended, its host is lost, or, for a
	// relaunch, the host shows the run started. They only choose an answer:
	// neither starts, skips, or authorizes a check or a recovery. Guarded by
	// mu. In memory only: after a restart the first check answers running.
	checkRefusals    map[domain.InvocationID]checkRefusal
	relaunchRefusals map[domain.InvocationID]relaunchRefusal
	// currentChecks holds, per invocation, the current-policy re-check
	// Inspect runs off the lock before it recovers a preterminal intent with
	// no live session (#3268). Guarded by mu. A passed check only schedules:
	// it lets one Inspect take the locked reconstruction, which runs the full
	// re-check again before any recovery, so the mark grants nothing on its
	// own. That Inspect consumes the mark when it launches recovery.
	currentChecks map[domain.InvocationID]currentCheck
	// currentCheckHolds tracks, per invocation, how long a preterminal
	// intent's current-policy re-check has been held by retryable failures
	// (#3654). Guarded by mu and kept apart from deferred so a long hold
	// never eats into export recovery's grace clock. In memory only: a
	// restart restarts the clock.
	currentCheckHolds map[domain.InvocationID]currentCheckHold
	// recoveries counts the recoveries and current-policy checks Inspect
	// started; Close waits for them.
	recoveries sync.WaitGroup
	// liveMu guards live, the tailer of each handoff running in this
	// process (live_transcript.go). In memory only: no writer outlives the
	// daemon, so a restart has nothing to tail.
	liveMu sync.Mutex
	live   map[domain.InvocationID]*liveTailer
}

// currentCheck is one invocation's current-policy re-check in this process.
// While a retryable hold is raising its RecoveryStall notice outside mu, the
// entry stays in currentCheckRunning so no second check starts before the
// raise returns and terminal cleanup can signal the raising goroutine.
type currentCheck struct {
	state currentCheckState
	// phase is the durable phase the check was started for. A refusal is
	// reported only while the intent is still in it.
	phase phase
	// err is the refusal a failed check left for the next Inspect, which
	// moves it to checkRefusals.
	err error
}

// checkRefusal is a current-policy re-check's refusal and the durable phase
// the check was for.
type checkRefusal struct {
	phase phase
	err   error
}

// relaunchRefusal is a recovery's errRelaunchRefused. The running phase is
// the only one a relaunch is refused in. reported is set by the Inspect that
// answers it first, which starts nothing, as a read of recoveryFailures does.
type relaunchRefusal struct {
	err      error
	reported bool
}

// currentCheckHold records how long one invocation's current-policy re-check
// has been failing retryably (#3654): when it first failed, the last error
// text so a changed cause warns again, whether its notice has been raised,
// and whether a raise is currently in flight outside mu.
type currentCheckHold struct {
	first     time.Time
	lastError string
	// noticed is set once this hold's stalled-recovery notice was raised, so
	// later failed checks, even with a changed error, raise no second one. A
	// failed raise clears it again for the next failed check to retry.
	noticed bool
	// raising is set while a raise call for this hold is in flight outside mu.
	// While set, terminal cleanup leaves the hold entry in currentCheckHolds
	// so resolveRecoveryNotices cannot resolve and forget the invocation
	// before the raise writes its item.
	raising bool
}

// recoveryNotice records which stall sources (an export deferral, a held
// current-policy re-check, or both) have raised a possibly open notice for
// an invocation.
type recoveryNotice struct {
	deferral     bool
	currentCheck bool
}

type currentCheckState int

const (
	currentCheckRunning currentCheckState = iota + 1
	currentCheckPassed
	currentCheckFailed
)

// recoveryDeferral records the running state of one released export's bounded
// recovery retry (issue #1181): when it first started failing, the durable
// phase it was in, the last error text so a changed cause re-logs, and the
// usage a recovery pass authenticated from the export. The usage is carried
// forward from the authenticated import path (never re-extracted from the
// decoded export at abandonment), so an abandoned outcome reports the cost the
// invocation incurred without trusting unauthenticated evidence.
type recoveryDeferral struct {
	first     time.Time
	phase     phase
	lastError string
	usage     []exec.UsageMeasurement
	// noticed is set once this deferral's stalled-recovery notice was
	// raised, so later passes, even with a changed error, raise no second
	// one. A failed raise clears it again for the next pass to retry.
	noticed bool
}

// RecoveryStall is what Config.RecoveryStall hears about one invocation's
// stalled recovery or held current-policy re-check. With Stalled set, recovery
// or the re-check has failed retryably for Elapsed and every applicable field
// is set; Error is the latest failure, truncated as a failure summary is. When
// CurrentCheck is set, the stall is a held current-policy re-check, Grace is
// zero, and nothing is abandoned; when CurrentCheck is clear, the stall is a
// released export's recovery and Grace is how long after the first failure
// recovery is abandoned. With Stalled clear, the deferral or hold has ended
// and only InvocationID is set.
type RecoveryStall struct {
	InvocationID domain.InvocationID
	// RunID is the ward run id of the invocation's handoff.
	RunID   string
	Phase   string
	Elapsed time.Duration
	// Grace is how long after the first failure export recovery is abandoned;
	// zero when CurrentCheck is set.
	Grace        time.Duration
	Error        string
	Stalled      bool
	CurrentCheck bool
}

// defaultRecoveryGrace bounds retryable recovery of a released export before
// the driver abandons it as failed. Long enough to outlast a transient git,
// disk, or network fault across many reconcile passes; short enough that an
// identity's only execution slot is not lost for a working day (issue #1181).
const defaultRecoveryGrace = 30 * time.Minute

// defaultRecoveryNoticeAfter is how long recovery of a released export fails
// retryably, or a current-policy re-check is held retryably, before the
// operator hears of it (#3428, #3654): long enough that a transient fault
// clears without a notice, well short of the export recovery grace.
const defaultRecoveryNoticeAfter = 5 * time.Minute

// session is one in-flight handoff in this process.
type session struct {
	cancel        context.CancelFunc
	done          chan struct{}
	pendingIntent *intent
	intentErr     error
	pendingResult *exec.StageResult
	commitErr     error
	// preJournalCancellation says pendingResult was authorized by a
	// confirmed absent ward journal even if the durable intent had already
	// advanced to phaseRunning.
	preJournalCancellation bool
}

var _ exec.MaterializedStageDriver = (*Driver)(nil)

// providerRunIDPattern mirrors ward's HandoffSpec RunID contract because this
// driver must refuse an unsafe provider value before it can construct a ward
// request. Keep the two patterns byte-identical.
var providerRunIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func validateRunID(runID string) error {
	if !providerRunIDPattern.MatchString(runID) {
		return fmt.Errorf(
			"%w: run ID %q does not match %s",
			ErrUnsupportedStart, runID, providerRunIDPattern,
		)
	}
	return nil
}

func (d *Driver) validatedProviderRunID(id domain.InvocationID) (string, error) {
	runID := d.provider.RunID(id)
	if err := validateRunID(runID); err != nil {
		return "", fmt.Errorf(
			"provider run ID for invocation %s: %w",
			id, err,
		)
	}
	return runID, nil
}

func (d *Driver) handoffSpec(ctx context.Context, in intent) (ward.HandoffSpec, error) {
	providerInput := providerHandoffInputFrom(in)
	hs, err := d.provider.HandoffSpec(ctx, providerInput)
	if err != nil {
		return ward.HandoffSpec{}, err
	}
	// Detach before checking so provider-retained references cannot change the
	// policy decision in the gap before ward freezes its own request.
	hs = detachProviderHandoffSpec(hs)
	if hs.Agent.PromptFile == nil ||
		!bytes.Equal(hs.Agent.PromptFile.Body, []byte(in.Prompt)) ||
		hs.Agent.PromptFile.Validate() != nil {
		return ward.HandoffSpec{}, fmt.Errorf("%w: provider prompt file differs from durable input", ErrUnsupportedStart)
	}
	// Input files, which the prompt names, must be exactly the admitted
	// attachments: a provider can neither add, drop, rename, nor reorder one.
	if want := InputFilesFor(in.Spec); !slices.Equal(hs.Agent.Inputs, want) {
		return ward.HandoffSpec{}, fmt.Errorf("%w: provider input files differ from admitted attachments", ErrUnsupportedStart)
	}
	// The provider chooses vendor-specific containment details, but it cannot
	// retarget the durable run, checkout, or admitted security bindings. Ward
	// validates the returned shape; only this boundary can compare it with the
	// authenticated intent.
	switch {
	case hs.RunID != providerInput.RunID:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff run ID differs from the durable input",
			ErrUnsupportedStart,
		)
	case providerInput.Spec.Workspace != ward.WorkspaceRef(hs.RunID):
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff workspace differs from the ward run identity",
			ErrUnsupportedStart,
		)
	case hs.Seed.Mode != ward.SeedBaseCheckout:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff seed mode differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Seed.SourceDir != providerInput.Seed:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff seed source differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Seed.Base != providerInput.Spec.Base:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff base differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Agent.Image != string(providerInput.Spec.ImageRef):
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff image differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.Agent.EgressProfile != providerInput.Spec.EgressProfile:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff egress profile differs from the durable input",
			ErrUnsupportedStart,
		)
	case len(hs.RegistryHosts) != 0:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff chose a registry set; it comes from the run's policy",
			ErrUnsupportedStart,
		)
	case !vendorInstructionsEqual(hs.Agent.VendorInstructions, in.Instructions):
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff vendor instructions differ from the durable input",
			ErrUnsupportedStart,
		)
	case len(hs.Agent.CredentialMounts) != 1:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff must carry exactly one identity-bound credential mount",
			ErrUnsupportedStart,
		)
	case (providerInput.Spec.AuthIdentityID == "") != (hs.AuthStoreLease == nil):
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff auth-store lease presence differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.AuthStoreLease != nil &&
		hs.AuthStoreLease.AuthIdentityID != providerInput.Spec.AuthIdentityID:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff auth identity differs from the durable input",
			ErrUnsupportedStart,
		)
	case hs.AuthStoreLease != nil && hs.AuthStoreLease.Holder != providerInput.InvocationID:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff lease holder differs from the durable input",
			ErrUnsupportedStart,
		)
	}
	mount := hs.Agent.CredentialMounts[0]
	switch {
	case mount.Target != d.credentialMount.Target:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential target differs from the configured topology",
			ErrUnsupportedStart,
		)
	case mount.Manifest != d.credentialMount.Manifest:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential manifest differs from the configured topology",
			ErrUnsupportedStart,
		)
	case mount.Writable != d.credentialMount.Writable:
		return ward.HandoffSpec{}, fmt.Errorf(
			"%w: provider handoff credential writability differs from the configured topology",
			ErrUnsupportedStart,
		)
	}
	// The writer's size comes from the run's durable policy, never from the
	// provider, so recovery rebuilds the same size from the same record.
	var keys []domain.PolicyKey
	if err := json.Unmarshal(in.Inputs.Policy, &keys); err != nil {
		return ward.HandoffSpec{}, fmt.Errorf("%w: decode durable policy: %w", ErrUnsupportedStart, err)
	}
	// No bound: admission reserved this size against the budget, and a start
	// or recovery of an admitted launch is not the place to refuse it.
	sizes, err := ward.ResolveLaunchSizes(keys, ward.LaunchBound{})
	if err != nil {
		return ward.HandoffSpec{}, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	hs.Class, hs.Size = ward.LaunchWriter, sizes.Writer
	if providerInput.Spec.EgressProfile == domain.EgressProviderRegistry {
		hosts, err := d.handoffRegistryHosts(ctx, in, keys)
		if err != nil {
			return ward.HandoffSpec{}, err
		}
		hs.RegistryHosts = hosts
	}
	return hs, nil
}

// handoffRegistryHosts returns the registry set a provider_registry handoff
// carries. The declared set comes from the run's durable policy, read
// strictly: the profile was admitted against this policy, and a set that is
// missing or malformed refuses the start instead of narrowing to
// provider_only.
//
// The handoff carries the set recorded at start, never a live read:
// ward binds RegistryHosts into the journaled spec digest, so a host adopted
// mid-run must not change a recovery's rebuild. The record is decoded from
// the state file, so it is re-gated here: it must hold every declared host,
// and every other host must be adopted for the run's repository now.
// Adoptions are append-only, so a record written at start always passes. A
// failed read of the adoptions is not a refusal, so recovery stays
// retryable.
func (d *Driver) handoffRegistryHosts(
	ctx context.Context, in intent, keys []domain.PolicyKey,
) ([]string, error) {
	declared, err := domain.DeclaredRegistrySet(domain.ResolvedPolicy{Keys: keys})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	// Every launched provider_registry start records its set, so an empty
	// record was written before adopted hosts existed.
	if len(in.RegistryHosts) == 0 {
		return nil, fmt.Errorf("%w: provider_registry intent records no registry set",
			ErrUnsupportedStart)
	}
	for _, host := range declared.Hosts {
		if !slices.Contains(in.RegistryHosts, host) {
			return nil, fmt.Errorf(
				"%w: recorded registry set omits declared host %q",
				ErrUnsupportedStart, host)
		}
	}
	extra := slices.DeleteFunc(slices.Clone(in.RegistryHosts), func(host string) bool {
		return slices.Contains(declared.Hosts, host)
	})
	if len(extra) > 0 {
		if d.adoptedHosts == nil {
			return nil, fmt.Errorf(
				"%w: recorded registry set holds hosts beyond the declared set and no adoption source is configured",
				ErrUnsupportedStart)
		}
		adopted, err := d.adoptedHosts(ctx, in.Spec.Base.RepositoryID)
		if err != nil {
			return nil, fmt.Errorf("read adopted registry hosts: %w", err)
		}
		for _, host := range extra {
			if !slices.Contains(adopted, host) {
				return nil, fmt.Errorf(
					"%w: recorded registry host %q is neither declared nor adopted for repository %d",
					ErrUnsupportedStart, host, in.Spec.Base.RepositoryID)
			}
		}
	}
	return slices.Clone(in.RegistryHosts), nil
}

// startRegistryHosts reads the registry set a provider_registry start
// records: the declared hosts plus the hosts adopted for the run's
// repository now, in canonical order. A failed read of the adoptions stays
// retryable; an unsupported set commits a failed outcome like prompt refusal.
func (d *Driver) startRegistryHosts(ctx context.Context, spec exec.StartSpec, policy []byte) ([]string, error) {
	if spec.EgressProfile != domain.EgressProviderRegistry {
		return nil, nil
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policy, &keys); err != nil {
		return nil, fmt.Errorf("%w: decode durable policy: %w", ErrUnsupportedStart, err)
	}
	resolved := domain.ResolvedPolicy{Keys: keys}
	// An adopted host widens a registry opt-in the operator already made; it
	// never turns registry egress on, so the declared set stays required.
	if _, err := domain.DeclaredRegistrySet(resolved); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	var adopted []string
	if d.adoptedHosts != nil {
		var err error
		adopted, err = d.adoptedHosts(ctx, spec.Base.RepositoryID)
		if err != nil {
			return nil, fmt.Errorf("read adopted registry hosts: %w", err)
		}
	}
	set, _, err := domain.EffectiveRegistrySet(resolved, adopted)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnsupportedStart, err)
	}
	return set.Hosts, nil
}

func detachProviderHandoffSpec(hs ward.HandoffSpec) ward.HandoffSpec {
	hs.Agent.PromptFile = hs.Agent.PromptFile.Clone()
	hs.Agent.Inputs = slices.Clone(hs.Agent.Inputs)
	hs.Agent.Command = slices.Clone(hs.Agent.Command)
	hs.Agent.Env = slices.Clone(hs.Agent.Env)
	hs.Agent.CredentialMounts = slices.Clone(hs.Agent.CredentialMounts)
	hs.Agent.VendorInstructions.Body = slices.Clone(hs.Agent.VendorInstructions.Body)
	hs.Agent.InstructionPolicy.Boundaries = slices.Clone(hs.Agent.InstructionPolicy.Boundaries)
	if hs.AuthStoreLease != nil {
		lease := *hs.AuthStoreLease
		hs.AuthStoreLease = &lease
	}
	return hs
}

func vendorInstructionsEqual(a, b ward.VendorInstructions) bool {
	return a.Vendor == b.Vendor && a.Delivery == b.Delivery &&
		a.Present == b.Present && a.Digest == b.Digest && slices.Equal(a.Body, b.Body)
}

// New constructs the driver and claims its state directory.
func New(cfg Config) (*Driver, error) {
	newError := func(message string) error {
		return errors.New("new " + cfg.ErrorPrefix + ": " + message)
	}
	switch {
	case cfg.ErrorPrefix == "":
		return nil, errors.New("new stage driver: error prefix is required")
	case cfg.DisplayName == "":
		return nil, newError("display name is required")
	case cfg.Provider == nil:
		return nil, newError("nil provider")
	case !cliSafeMountField(cfg.CredentialMount.Target):
		return nil, newError("credential mount target carries a CLI delimiter")
	case !cleanAbsoluteRoot(cfg.CredentialMount.Target):
		return nil, newError("credential mount target must be a clean absolute path")
	case !slices.Contains(ward.AllCredentialManifestPolicies, cfg.CredentialMount.Manifest):
		return nil, newError("credential mount manifest is invalid")
	case cfg.CredentialMount.Writable:
		return nil, newError("credential mount must be read-only under subscription_contained")
	case cfg.Lifetime == nil:
		return nil, newError("nil lifetime")
	case cfg.Dir == "":
		return nil, newError("state directory is required")
	case cfg.SeedRoot == "":
		return nil, newError("seed root is required")
	case !cleanAbsoluteRoot(cfg.ExportRoot):
		return nil, newError("clean absolute export root is required")
	case cfg.Gate == nil:
		return nil, newError("nil gate")
	case len(cfg.Cordons) > 0 && !cleanAbsoluteRoot(cfg.CordonRunsRoot):
		return nil, newError("clean absolute cordon runs root is required with a cordon")
	case cfg.Cordons[""] != nil || slices.Contains(slices.Collect(maps.Values(cfg.Cordons)), nil):
		return nil, newError("every cordon gate needs a host and a gate")
	case cfg.CordonRunsRoot != "" && !cleanAbsoluteRoot(cfg.CordonRunsRoot):
		return nil, newError("cordon runs root must be a clean absolute path")
	case cfg.Seeder == nil:
		return nil, newError("nil seeder")
	case cfg.Exports == nil:
		return nil, newError("nil export recorder")
	case cfg.ImportStarts == nil:
		return nil, newError("nil import-start recorder")
	case cfg.Outcomes == nil:
		return nil, newError("nil outcome recorder")
	case cfg.Authority == nil:
		return nil, newError("nil admission authority")
	case cfg.Artifacts == nil:
		return nil, newError("nil artifact store")
	case cfg.ProviderConfigError != nil:
		return nil, fmt.Errorf("new %s: %w", cfg.ErrorPrefix, cfg.ProviderConfigError)
	case cfg.Now == nil:
		return nil, newError("nil clock")
	case len(cfg.Preparation) > 0 &&
		!slices.Equal(cfg.Preparation, []string{projectimage.PreparationPath}):
		// The preparation argv reaches the root launch command; accept only the
		// fixed image-owned helper (or none) so an arbitrary caller-supplied
		// command cannot execute as root beside the credential mount.
		return nil, newError(
			"preparation must be empty or the fixed project-image helper")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("new %s: %w", cfg.ErrorPrefix, err)
	}
	if err := os.MkdirAll(cfg.SeedRoot, 0o700); err != nil {
		return nil, fmt.Errorf("new %s: create seed root: %w", cfg.ErrorPrefix, err)
	}
	seedFS, err := os.OpenRoot(cfg.SeedRoot)
	if err != nil {
		return nil, fmt.Errorf("new %s: open seed root: %w", cfg.ErrorPrefix, err)
	}
	recoveryGrace := cfg.RecoveryGrace
	if recoveryGrace <= 0 {
		recoveryGrace = defaultRecoveryGrace
	}
	recoveryNoticeAfter := cfg.RecoveryNoticeAfter
	if recoveryNoticeAfter <= 0 {
		recoveryNoticeAfter = defaultRecoveryNoticeAfter
	}
	return &Driver{
		errorPrefix: cfg.ErrorPrefix, displayName: cfg.DisplayName,
		dir: cfg.Dir, seedRoot: cfg.SeedRoot, exportRoot: cfg.ExportRoot,
		gate: cfg.Gate, seeder: cfg.Seeder,
		cordons: maps.Clone(cfg.Cordons), cordonRunsRoot: cfg.CordonRunsRoot,
		seedFS:  seedFS,
		exports: cfg.Exports, importStarts: cfg.ImportStarts,
		outcomes: cfg.Outcomes, authority: cfg.Authority,
		artifacts: cfg.Artifacts, provider: cfg.Provider,
		credentialMount: cfg.CredentialMount,
		preJob:          cfg.PreJob,
		stall:           cfg.Stall,
		recoveryStall:   cfg.RecoveryStall,
		adoptedHosts:    cfg.AdoptedRegistryHosts,
		imports:         cfg.Import, prepare: slices.Clone(cfg.Preparation),
		now: cfg.Now, lifetime: cfg.Lifetime, hostLost: cfg.HostLost,
		logger: pipelineLogger(
			cfg.Logger, strings.ReplaceAll(cfg.ErrorPrefix, " ", "-"),
		),
		recoveryGrace:       recoveryGrace,
		recoveryNoticeAfter: recoveryNoticeAfter,
		running:             map[domain.InvocationID]*session{},
		recovering:          map[domain.InvocationID]struct{}{},
		deferred:            map[domain.InvocationID]recoveryDeferral{},
		recoveryNotices:     map[domain.InvocationID]recoveryNotice{},
		recoveryFailures:    map[domain.InvocationID]error{},
		checkRefusals:       map[domain.InvocationID]checkRefusal{},
		relaunchRefusals:    map[domain.InvocationID]relaunchRefusal{},
		currentChecks:       map[domain.InvocationID]currentCheck{},
		currentCheckHolds:   map[domain.InvocationID]currentCheckHold{},
		seedCleanupWarned:   map[domain.InvocationID]string{},
	}, nil
}

// pipelineLogger normalizes the optional logger so the pipeline never has
// to check, and stamps the subsystem here rather than at each record.
func pipelineLogger(logger *slog.Logger, subsystem string) *slog.Logger {
	if logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return logger.With("subsystem", subsystem)
}

func cleanAbsoluteRoot(path string) bool {
	return path != "" && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		path != string(filepath.Separator)
}

func cliSafeMountField(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r == ',' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// AuthenticateStart runs, on its own, the check StartWithInputs runs before it
// takes the driver's lock. For an invocation the driver holds no intent for,
// or one whose intent restart recovery quarantined, which nothing in this
// process will collect, that is the authority's start check. For any other it
// holds, the question is whether the driver can still own it, not whether it
// may launch: the intent must pass the current-policy check its own phase
// needs, the one the lookup under the lock makes before it answers
// ErrDuplicateStart, and the caller's spec must match the recorded admission
// (#3893). Passing it launches nothing.
//
// It calls the authority with no lock held and commits nothing. A caller that
// must not wait on GitHub, the engine's dispatch pass, runs it ahead of Start
// so the network call happens outside that pass and its success warms the
// authority's cache (#3224). It is not the gate: Start runs the same check
// again, and the full re-check under the lock, whatever this call returned.
func (d *Driver) AuthenticateStart(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	d.mu.Lock()
	quarantined := d.quarantinedLocked(id)
	d.mu.Unlock()
	authenticate := d.authority.AuthenticateAdmission
	if quarantined {
		authenticate = d.authority.AuthenticateStart
	} else if _, err := d.loadIntent(ctx, id); errors.Is(err, exec.ErrUnknownInvocation) {
		authenticate = d.authority.AuthenticateStart
	} else if err != nil {
		return err
	}
	if err := authenticate(ctx, id, spec); err != nil {
		return fmt.Errorf("authenticate current intent %s: %w", id, err)
	}
	return nil
}

// StartWithInputs commits one durable intent and runs the handoff pipeline
// asynchronously. The intent lands before any runtime object exists, so a
// crash immediately after leaves recovery a record to adopt from; ward's own
// journal covers the window inside the handoff.
func (d *Driver) StartWithInputs(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, load exec.StageInputLoader,
) error {
	if lost, err := d.onLostHost(ctx, spec); err != nil {
		return err
	} else if lost {
		return d.refuseLostHostStart(ctx, id, spec, load)
	}
	// The invocation's first current-authority check can reach GitHub through
	// its commit-author authentication, so it runs before mu, which every
	// session's commit and every Inspect also takes (#3215). Its success
	// leaves the invocation authenticated in the authority's cache, so the
	// full re-check under mu below makes no network call. The production
	// engine has normally run this check outside its pass already (#3224), so
	// here the cache answers it; it still runs because a start can reach the
	// driver without the engine's check. An invocation the driver holds is
	// checked as its intent's phase needs, so it reaches the lookup under mu
	// and its ErrDuplicateStart after its host's configuration moved (#3893).
	// A new one must pass the start check here and again before its intent is
	// saved.
	if err := d.AuthenticateStart(ctx, id, spec); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrDriverClosed
	}
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return err
	}
	if _, err := d.loadIntentRegatedForRunID(ctx, id, runID, true); err == nil {
		return exec.ErrDuplicateStart
	} else if !errors.Is(err, exec.ErrUnknownInvocation) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A spec whose class or host this driver can't run is refused before
	// anything is probed, bound, or saved.
	cordoned, err := runnerClassOf(spec)
	if err != nil {
		return err
	}
	if err := d.requireStartHost(spec, cordoned); err != nil {
		return err
	}
	// The pre-job hook binds the run's handoff namespace. Only a seeding
	// intent that may exist lets anything create under those names without
	// binding them again: recovery resumes it and never reruns the hook. Every
	// other return leaves no runnable intent, and a later start of this
	// invocation runs the hook again, so the names are released. The release
	// runs before mu unlocks, so no other start of this invocation can bind and
	// create in between.
	// A cordoned start binds no ward names: its pre-job probe is the
	// cordon's, and the cordon claims the run's directory only in Launch.
	seedingMayExist := false
	defer func() {
		if !seedingMayExist && !cordoned {
			d.gate.ReleaseFinishedHandoffs(ctx, []string{runID})
		}
	}()
	preJob := d.preJob
	if cordoned {
		// requireStartHost found the host's gate.
		port, err := d.cordonPort(spec)
		if err != nil {
			return err
		}
		preJob = func(ctx context.Context, id domain.InvocationID, _ domain.ImageRef) error {
			return port.PreJob(ctx, id)
		}
	}
	if preJob != nil {
		if err := preJob(ctx, id, spec.ImageRef); err != nil {
			return fmt.Errorf("pre-job probe: %w",
				errors.Join(exec.ErrPreJobRefused, err))
		}
	}
	if load == nil {
		return fmt.Errorf("%w: nil input loader", ErrUnsupportedStart)
	}
	inputs, err := load(ctx)
	if err != nil {
		// No intent is committed for a failed load, so a contender may still
		// become the winner (the MaterializedStageDriver contract).
		return err
	}
	instructions, err := ward.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		return err
	}
	materialized := durableInputsFrom(inputs)
	// Like a failed load, a failed read commits no intent.
	materialized.ProtectedPaths, err = d.authority.ProtectedPatterns(ctx, id, spec)
	if err != nil {
		return fmt.Errorf("protected paths: %w", err)
	}
	delivery := d.provider.PromptDelivery()
	if !delivery.valid() {
		return fmt.Errorf("%w: provider prompt delivery is invalid", ErrUnsupportedStart)
	}
	promptInputs := providerPromptInputsFrom(materialized, spec)
	promptInputs.Delivery = delivery
	prompt, err := d.provider.RenderPrompt(promptInputs)
	promptErr := err

	// Capture the composition-derived hydration argv into the durable record
	// so recovery rebuilds the launch command from the intent, not from a
	// d.prepare that a later deploy or mode change may have altered. An
	// admission that skips hydration overrides composition: its start records
	// no argv, so neither the launch nor its recovery runs the helper. The
	// switch has no default so the exhaustive linter makes a new mode decide
	// here; unset falls through to composition.
	preparation := slices.Clone(d.prepare)
	switch spec.WorkspaceHydration {
	case domain.WorkspaceHydrationNone:
		preparation = nil
	}
	// The host has no project image to hydrate in, so a cordoned start
	// records no preparation, whatever composition holds.
	if cordoned {
		preparation = nil
	}
	now := d.now().UTC()
	in := intent{
		InvocationID: id, RunID: runID, Phase: phaseSeeding, Spec: spec,
		Seed: filepath.Join(d.seedRoot, runID), Prompt: prompt,
		PromptDelivery: delivery,
		Inputs:         materialized, Instructions: instructions,
		Preparation: preparation,
		RecordedAt:  now, CommitDate: now,
	}
	if err == nil {
		// Authenticate the repository before reading its adopted hosts.
		if err := d.regate(ctx, in, true); err != nil {
			return err
		}
		in.RegistryHosts, err = d.startRegistryHosts(ctx, spec, materialized.Policy)
	}
	if err != nil {
		if !errors.Is(err, ErrUnsupportedStart) {
			return err
		}
		// RenderPrompt includes ProtectedPaths read from the repository's
		// latest trust profile, which an operator can narrow before retrying,
		// so a prompt refusal stays untyped (unknown). A startRegistryHosts
		// refusal reads only the run's immutable policy artifact and
		// append-only adoptions, so a retry repeats it.
		var cause domain.FailureCause
		if promptErr == nil {
			cause = domain.FailureCauseInvalidConfiguration
		}
		in.Phase = phaseCommitted
		in.Result = &exec.StageResult{
			InvocationID: id, Status: exec.StatusFailed,
			Summary: truncateFailureSummary(err.Error()),
			Cause:   cause,
		}
		if promptErr != nil {
			// Prompt refusals have their own reconstruction gate. Registry
			// refusals already authenticated the seeding intent above; their
			// terminal gate requires the outcome we are about to record.
			if err := d.regate(ctx, in, true); err != nil {
				return err
			}
		}
		if err := d.recordOutcome(ctx, in, *in.Result); err != nil {
			return err
		}
		return d.saveIntent(in)
	}
	// The handoff spec is built and rejected before the intent is durable:
	// a refusal must leave no record claiming an invocation this driver
	// cannot run. A cordoned start builds its launch instead.
	if cordoned {
		if _, _, err := d.cordonLaunch(ctx, in); err != nil {
			return err
		}
	} else if _, err := d.handoffSpec(ctx, in); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A failed write may still have landed the file, so the names stay
	// bound from here on; the pipeline or recovery owns them.
	seedingMayExist = true
	if err := d.saveIntent(in); err != nil {
		return err
	}

	// The pipeline outlives this reconcile call but not its owning daemon.
	// Close cancels and awaits this session before the store is closed.
	runCtx, cancel := context.WithCancel(d.lifetime)
	stopTaskCancellation := func() bool { return false }
	if task, ok := ctx.Value(taskCancellationKey{}).(context.Context); ok {
		stopTaskCancellation = context.AfterFunc(task, cancel)
	}
	sess := &session{cancel: cancel, done: make(chan struct{})}
	d.running[id] = sess
	go func() {
		defer close(sess.done)
		defer stopTaskCancellation()
		d.runPipeline(runCtx, in)
		d.mu.Lock()
		if sess.pendingIntent == nil && sess.pendingResult == nil {
			delete(d.running, id)
		}
		d.mu.Unlock()
	}()
	return nil
}

type taskCancellationKey struct{}

var ErrTaskCancelled = errors.New("task cancellation forbids invocation recovery")

// ErrWorkflowClosed forbids restarting an unstarted pipeline without claiming
// that a provider failed or stopped. Its retained intent remains history.
var ErrWorkflowClosed = errors.New("workflow closure forbids invocation restart")

// SetRecoveryLauncher installs the same task launch boundary the engine uses
// for Start. Composition calls it before startup recovery or serving requests.
func (d *Driver) SetRecoveryLauncher(launch func(context.Context, domain.RunID, func(context.Context) error) error) {
	d.recoveryLauncher = launch
}

// SetRecoveryObserver registers recovery of an already-started handoff with
// task Stop while allowing administrative workflow closure. It never guards
// resumePipeline: the launcher alone owns permission to start new work.
func (d *Driver) SetRecoveryObserver(observe func(context.Context, domain.RunID, func(context.Context) error) error) {
	d.recoveryObserver = observe
}

// WithTaskCancellation binds an invocation to a task's cancellation signal
// without changing Start's rule that ordinary request contexts do not own the
// asynchronous pipeline's lifetime.
func WithTaskCancellation(ctx, task context.Context) context.Context {
	return context.WithValue(ctx, taskCancellationKey{}, task)
}

// Close prevents new starts, cancels every in-process session, and waits for
// each pipeline to finish ward teardown and for each recovery and
// current-policy check Inspect started to return. Durable preterminal intent
// remains recoverable if terminal persistence cannot complete during shutdown.
func (d *Driver) Close(ctx context.Context) error {
	type sessionRef struct {
		id       domain.InvocationID
		runID    string
		phase    phase
		cordoned bool
		sess     *session
	}
	d.mu.Lock()
	d.closed = true
	sessions := make([]sessionRef, 0, len(d.running))
	for id, sess := range d.running {
		sessions = append(sessions, sessionRef{id: id, sess: sess})
	}
	d.mu.Unlock()

	var closeErrs []error
	for i := range sessions {
		ref := &sessions[i]
		in, err := d.loadIntent(ctx, ref.id)
		if err != nil {
			closeErrs = append(closeErrs, fmt.Errorf(
				"close %s: load invocation %s: %w", d.errorPrefix, ref.id, err,
			))
			continue
		}
		ref.runID = in.RunID
		ref.phase = in.Phase
		ref.cordoned, _ = runnerClassOf(in.Spec)
	}
	for _, ref := range sessions {
		// A cordoned run is left to its supervisor: the daemon's shutdown
		// detached the cordon before this, so its Launch has returned or
		// will without canceling it, and the next daemon recovers it.
		if ref.phase == phaseRunning && !ref.cordoned {
			if err := d.gate.RequestCancellation(ctx, ref.runID); err != nil &&
				!errors.Is(err, ward.ErrJournalRecordNotFound) {
				closeErrs = append(closeErrs, fmt.Errorf(
					"close %s: cancellation intent for %s: %w",
					d.errorPrefix, ref.runID, err,
				))
			}
		}
		// A failed durable amendment is a shutdown error, not permission to
		// leave this or any later credential-bearing process alive.
		ref.sess.cancel()
	}
	for _, ref := range sessions {
		select {
		case <-ref.sess.done:
		case <-ctx.Done():
			closeErrs = append(closeErrs, fmt.Errorf("close %s: %w", d.errorPrefix, ctx.Err()))
			return errors.Join(closeErrs...)
		}
	}
	// A recovery Inspect started may still be fetching or importing; closed
	// keeps it from starting a session, and Close waits for it to return.
	recovered := make(chan struct{})
	go func() {
		d.recoveries.Wait()
		close(recovered)
	}()
	select {
	case <-recovered:
	case <-ctx.Done():
		closeErrs = append(closeErrs, fmt.Errorf("close %s: recoveries: %w", d.errorPrefix, ctx.Err()))
		return errors.Join(closeErrs...)
	}
	d.seedMu.Lock()
	defer d.seedMu.Unlock()
	if d.seedFS != nil {
		if err := d.seedFS.Close(); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("close %s seed root: %w", d.errorPrefix, err))
		}
		d.seedFS = nil
	}
	return errors.Join(closeErrs...)
}

// Inspect reports one invocation's inspection from durable state, so a
// restarted daemon answers the same way the process that started it would
// have. Liveness is the in-process pipeline observation: true only while
// this daemon process is actively driving the invocation, so a restarted
// daemon reports live=false until recovery re-observes the runtime — never
// a synthesized liveness bit (issue #394). Inspection reads no writer
// output: status derives from the durable intent and the driver's own
// pipeline state, per the §5.6 containment guarantee. The live view
// (LiveTranscript) reads the writer for display only and never feeds it.
//
// Once Inspect has answered a current-policy refusal, of the re-check or of a
// relaunch, it answers it again in place of running and not live until the
// refused check passes or the refusal no longer applies (checkRefusals). A
// check or recovery in flight, or one that can't reach its authority, is
// therefore not mistaken for a policy that passed.
func (d *Driver) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	// A deferral or current-policy re-check hold can end outside a recovery
	// pass (a passed or refused check, a Cancel, or a terminal reconstructed
	// below), and the engine keeps inspecting a running invocation, so each
	// Inspect resolves the notices such an end left open. It runs after every
	// return, with mu released.
	defer d.resolveRecoveryNotices(ctx)
	// A quarantined intent is neither reconstructed nor adopted: answering
	// running keeps its invocation open, as for a window recovery owns,
	// without an error that would abort every engine pass (#386).
	d.mu.Lock()
	quarantined := d.quarantinedLocked(id)
	d.mu.Unlock()
	if quarantined {
		return exec.Inspection{Status: exec.StatusRunning}, nil
	}
	d.mu.Lock()
	recoveryErr, failed := d.recoveryFailures[id]
	delete(d.recoveryFailures, id)
	d.mu.Unlock()
	if failed {
		return exec.Inspection{}, fmt.Errorf("reconcile invocation %s: %w", id, recoveryErr)
	}
	in, live, checking, err := d.inspectIntent(ctx, id)
	if err != nil {
		if errors.Is(err, ErrRecoveryRetryable) {
			d.logger.Debug("inspect maps retryable recovery to running",
				"invocation", string(id), "error", err.Error())
			return d.runningUnlessRefused(id)
		}
		return exec.Inspection{}, err
	}
	if checking != nil {
		// Recovery waits for the current-policy check, which runs outside
		// this pass as recovery does; a later Inspect reads its answer.
		return checking.got, checking.err
	}
	switch in.Phase {
	case phaseCommitted:
		return exec.Inspection{Status: in.Result.Status}, nil
	case phaseLost:
		return exec.Inspection{Status: exec.StatusGone}, nil
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		if live {
			return exec.Inspection{Status: exec.StatusRunning, Live: true}, nil
		}
	}

	// A live Handoff can fail without proving its writer was reaped. The
	// pipeline then deliberately leaves phaseRunning for ward, but waiting for
	// the next daemon start to call Reconcile would make the current engine see
	// a gone invocation with no collectable result and stop. Adopt the orphan
	// here so every later reconcile pass can retry recovery safely.
	//
	// Recovery fetches and imports, so it runs outside the caller's pass
	// (#3215) and Inspect reports running while it does: recovery can
	// restart a pre-handoff pipeline or leave a running handoff pending
	// another ward observation, and both are live workflow states, not proof
	// that the invocation was lost. A kept relaunch refusal stands meanwhile.
	// A later Inspect reads the phase recovery left, or reports the error it
	// returned.
	switch in.Phase {
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		// A hold the passed check ended is resolved before recovery can begin a deferral.
		d.resolveRecoveryNotices(ctx)
		return d.startRecovery(ctx, in)
	case phaseCommitted, phaseLost:
	}
	return exec.Inspection{}, fmt.Errorf("invocation %s: phase %q: %w", id, in.Phase, exec.ErrInvalidStatus)
}

// runningUnlessRefused is Inspect's answer for a preterminal intent with no
// live session: running, or the refusal kept for it.
func (d *Driver) runningUnlessRefused(id domain.InvocationID) (exec.Inspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runningUnlessRefusedLocked(id)
}

// runningUnlessRefusedLocked is runningUnlessRefused for a caller that holds
// mu. A call that starts a check or recovery answers with it in the hold that
// starts the goroutine, so nothing the goroutine writes can change that
// call's answer: it is running or the refusal kept before the start, and a
// later Inspect reads what the goroutine found. Callers hold mu.
func (d *Driver) runningUnlessRefusedLocked(id domain.InvocationID) (exec.Inspection, error) {
	if refusal, kept := d.checkRefusals[id]; kept {
		return exec.Inspection{}, refusal.err
	}
	if refusal, kept := d.relaunchRefusals[id]; kept {
		return exec.Inspection{}, relaunchRefusalError(id, refusal.err)
	}
	return exec.Inspection{Status: exec.StatusRunning}, nil
}

// relaunchRefusalError is how Inspect reports a refused relaunch, each time.
func relaunchRefusalError(id domain.InvocationID, err error) error {
	return fmt.Errorf("reconcile invocation %s: %w", id, err)
}

// dropRefusalsLocked forgets both refusals kept for id. Callers hold mu.
func (d *Driver) dropRefusalsLocked(id domain.InvocationID) {
	delete(d.checkRefusals, id)
	delete(d.relaunchRefusals, id)
}

// dropMovedRefusalsLocked forgets the refusals kept for id that a durable
// phase of ph ends: the re-check's when it was for another phase, a relaunch's
// outside the running phase, and so both for a terminal one. Callers hold mu.
func (d *Driver) dropMovedRefusalsLocked(id domain.InvocationID, ph phase) {
	if d.checkRefusals[id].phase != ph {
		delete(d.checkRefusals, id)
	}
	if ph != phaseRunning {
		delete(d.relaunchRefusals, id)
	}
}

// dropRelaunchRefusal forgets the refused relaunch kept for id: recoverIntent
// found the relaunch allowed, or the run started after all.
func (d *Driver) dropRelaunchRefusal(id domain.InvocationID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.relaunchRefusals, id)
}

// startRecovery runs reconcileIntent for in outside the caller, under a
// context that keeps the caller's values and ends with the caller's or the
// driver's lifetime. reconcileIntent skips an invocation already running or
// recovering, so a second start while one runs does nothing, and its nil says
// nothing about a relaunch refusal: recoverIntent drops that one itself. A
// retryable error changes no inspection. A refused relaunch is kept in
// relaunchRefusals, replacing an earlier one; any other error is kept for the
// next Inspect, which returns it once, as the inline recovery did.
//
// It returns the calling Inspect's answer, chosen in the hold that starts the
// recovery (runningUnlessRefusedLocked), so the recovery can't change it.
func (d *Driver) startRecovery(ctx context.Context, in intent) (exec.Inspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return d.runningUnlessRefusedLocked(in.InvocationID)
	}
	// Recovery can drop the authority's cached commit-author answer (import
	// forgets it), so the next recovery waits for another check off the
	// lock rather than re-checking under it on a cache miss (#3268).
	delete(d.currentChecks, in.InvocationID)
	recoverCtx, cancel := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(d.lifetime, cancel)
	d.recoveries.Go(func() {
		defer cancel()
		defer stopLifetime()
		err := d.reconcileIntent(recoverCtx, in)
		switch {
		case err == nil, recoverCtx.Err() != nil:
		case errors.Is(err, ErrRecoveryRetryable):
			d.logger.Debug("inspect maps retryable reconcile to running",
				"invocation", string(in.InvocationID), "error", err.Error())
		case errors.Is(err, errRelaunchRefused):
			d.mu.Lock()
			d.relaunchRefusals[in.InvocationID] = relaunchRefusal{err: err}
			d.mu.Unlock()
		default:
			d.mu.Lock()
			d.recoveryFailures[in.InvocationID] = err
			d.mu.Unlock()
		}
	})
	return d.runningUnlessRefusedLocked(in.InvocationID)
}

// startCurrentCheckLocked runs the full current-policy reconstruction of in
// (loadIntent) outside mu and outside the caller, under a context that keeps
// the caller's values and ends with the caller's or the driver's lifetime.
// After a restart its commit-author check can reach GitHub, which must hold
// neither the driver's lock nor the engine's pass (#3268, as #3215 did for
// recovery). It only reads, and its success warms the authority's cache. A
// pass clears any hold and any kept refusal and marks the invocation checked,
// so the next Inspect takes the locked path, which runs the same re-check
// again before any recovery; a refusal clears any hold and is kept for the
// next Inspect to return, and an earlier refusal stands unless the check
// passes; a check whose context ended leaves the hold untouched and drops the
// running check; a retryable failure records the hold, warns when the hold
// begins or its error text changes, and once the hold lasts
// recoveryNoticeAfter raises one advisory RecoveryStall notice with
// CurrentCheck set (#3654) while keeping the check running until the raise
// returns so no second check or early resolve can race it. Callers hold mu.
func (d *Driver) startCurrentCheckLocked(ctx context.Context, in intent) {
	if d.closed {
		return
	}
	id, ph := in.InvocationID, in.Phase
	d.currentChecks[id] = currentCheck{state: currentCheckRunning, phase: ph}
	checkCtx, cancel := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(d.lifetime, cancel)
	d.recoveries.Go(func() {
		defer cancel()
		defer stopLifetime()
		_, err := d.loadIntent(checkCtx, id)

		var (
			retryable bool
			warnHold  bool
			notify    bool
			elapsed   time.Duration
		)
		d.mu.Lock()
		if d.currentChecks[id].state != currentCheckRunning {
			// Terminal cleanup dropped the entry; a terminal needs no check.
			d.mu.Unlock()
			return
		}
		switch {
		case checkCtx.Err() != nil:
			// Checked before err == nil: an ended context proves nothing about
			// the hold, so even a nil error neither passes nor ends it.
			delete(d.currentChecks, id)
		case err == nil:
			delete(d.currentCheckHolds, id)
			delete(d.checkRefusals, id)
			d.currentChecks[id] = currentCheck{state: currentCheckPassed, phase: ph}
		case errors.Is(err, ErrRecoveryRetryable):
			retryable = true
			now := d.now()
			hold, existed := d.currentCheckHolds[id]
			if !existed {
				hold.first = now
			}
			warnHold = !existed || hold.lastError != err.Error()
			hold.lastError = err.Error()
			elapsed = now.Sub(hold.first)
			notify = d.recoveryStall != nil && !hold.noticed && elapsed >= d.recoveryNoticeAfter
			if notify {
				hold.noticed = true
				hold.raising = true
				notice := d.recoveryNotices[id]
				notice.currentCheck = true
				d.recoveryNotices[id] = notice
			} else {
				delete(d.currentChecks, id)
			}
			d.currentCheckHolds[id] = hold
		default:
			delete(d.currentCheckHolds, id)
			d.currentChecks[id] = currentCheck{state: currentCheckFailed, phase: ph, err: err}
		}
		d.mu.Unlock()

		if warnHold {
			d.logger.Warn("stage current-policy check held",
				"invocation", string(id), "run", in.RunID,
				"phase", string(ph), "elapsed", elapsed.String(),
				"error", err.Error())
		} else if retryable {
			d.logger.Debug("inspect maps retryable current check to running",
				"invocation", string(id), "error", err.Error())
		}
		if notify {
			d.raiseCurrentCheckNotice(checkCtx, in, elapsed, err)
		}
	})
}

// raiseCurrentCheckNotice tells recoveryStall that in's current-policy
// re-check has been held for elapsed. The notice is advisory, so a failure
// only logs and clears the hold's noticed mark for the next failed check to
// retry; the invocation stays in recoveryNotices, so the hold's end still
// resolves whatever the failed raise may have filed. Because the raise runs
// outside mu, startCurrentCheckLocked leaves currentChecks[id] running and
// hold.raising set until this returns: if terminal cleanup dropped
// currentChecks[id] in the meantime, this drops the hold and resolves once
// the raise has landed.
func (d *Driver) raiseCurrentCheckNotice(
	ctx context.Context, in intent, elapsed time.Duration, cause error,
) {
	id := in.InvocationID
	err := d.recoveryStall(ctx, RecoveryStall{
		InvocationID: id, RunID: in.RunID, Phase: string(in.Phase),
		Elapsed: elapsed, Error: truncateFailureSummary(cause.Error()),
		Stalled: true, CurrentCheck: true,
	})
	if err != nil {
		d.logger.Warn("stage recovery notice failed",
			"invocation", string(id), "run", in.RunID, "error", err.Error())
	}
	var resolve bool
	d.mu.Lock()
	if d.currentChecks[id].state != currentCheckRunning {
		delete(d.currentCheckHolds, id)
		resolve = true
	} else {
		delete(d.currentChecks, id)
		if hold, held := d.currentCheckHolds[id]; held {
			hold.raising = false
			if err != nil {
				hold.noticed = false
			}
			d.currentCheckHolds[id] = hold
		}
	}
	d.mu.Unlock()
	if resolve {
		d.resolveRecoveryNotices(ctx)
	}
}

// inspectIntent reconstructs id under mu for Inspect. A preterminal intent
// with no live session is first reconstructed against its admission only,
// which reaches no network. Unless a current-policy check passed for its
// present phase since Inspect last launched its recovery, as after a
// restart, inspectIntent then starts that check in the background
// (startCurrentCheckLocked), or returns the refusal it left for the same
// phase, and reports checking while it runs, so Inspect starts no recovery
// (#3268). The refusal it returns, and one the locked reconstruction makes,
// is kept in checkRefusals; the next call still starts the next check. A
// relaunch refusal a recovery left is returned here first, without starting
// anything. A live session needs no detour: Start or recovery ran the full
// check before creating it.
//
// While the check runs, checking carries Inspect's answer, chosen in the hold
// that found or started the check (runningUnlessRefusedLocked), so the check
// can't change it; checking is nil otherwise.
func (d *Driver) inspectIntent(
	ctx context.Context, id domain.InvocationID,
) (in intent, live bool, checking *checkAnswer, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Dropped before the retries below: a session that can't save what it
	// holds is still no refusal.
	if _, registered := d.running[id]; registered {
		d.dropRefusalsLocked(id)
	}
	if err := d.retryPendingIntentLocked(id); err != nil {
		return intent{}, false, nil, err
	}
	if err := d.retryPendingResultLocked(id); err != nil {
		return intent{}, false, nil, fmt.Errorf("invocation %s terminal commit: %w", id, err)
	}
	_, live = d.running[id]
	var checkedPhase phase
	if !live {
		admitted, err := d.loadIntentAdmission(ctx, id)
		if err != nil {
			// An intent that moved or ended may be one that can't be
			// authenticated just now, such as a released export.
			if recorded, readErr := d.recordedPhase(id); readErr == nil {
				d.dropMovedRefusalsLocked(id, recorded)
			}
			return intent{}, false, nil, err
		}
		// Before anything below can fail for an intent that moved or ended.
		d.dropMovedRefusalsLocked(id, admitted.Phase)
		// Current policy has no say in how an attempt of a lost host ends,
		// and recovery ends it without loading it against that policy.
		if lost, err := d.lostHostEnds(ctx, admitted); lost || err != nil {
			if lost {
				d.dropRefusalsLocked(id)
			}
			return admitted, false, nil, err
		}
		switch admitted.Phase {
		case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
			if refusal, kept := d.relaunchRefusals[id]; kept && !refusal.reported {
				refusal.reported = true
				d.relaunchRefusals[id] = refusal
				return intent{}, false, nil, relaunchRefusalError(id, refusal.err)
			}
			check, found := d.currentChecks[id]
			switch {
			case !found:
				d.startCurrentCheckLocked(ctx, admitted)
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.state == currentCheckRunning:
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.phase != admitted.Phase:
				// The phase moved since the check (a cancellation, say), so
				// its answer covers another gate: check the intent as it is.
				d.startCurrentCheckLocked(ctx, admitted)
				return admitted, false, d.checkAnswerLocked(id), nil
			case check.state == currentCheckFailed:
				delete(d.currentChecks, id)
				d.checkRefusals[id] = checkRefusal{phase: check.phase, err: check.err}
				return intent{}, false, nil, check.err
			}
			// A check passed for this phase: take the locked path below.
			checkedPhase = admitted.Phase
		case phaseCommitted, phaseLost:
		}
	}
	in, err = d.loadIntent(ctx, id)
	if err != nil {
		// The locked re-check can refuse what the earlier one passed. An
		// ended context or an unreachable authority refuses nothing.
		if checkedPhase != "" && ctx.Err() == nil && !errors.Is(err, ErrRecoveryRetryable) {
			d.checkRefusals[id] = checkRefusal{phase: checkedPhase, err: err}
		}
		return intent{}, false, nil, err
	}
	// This re-check passed too, or the intent is terminal or live.
	delete(d.checkRefusals, id)
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		// A terminal reconstructed here from a durable outcome (for example when
		// an abandoned recovery's outcome write landed but its intent-file write
		// failed) never re-enters reconcileIntent, so drop any lingering recovery
		// deferral, current-policy check, and hold at the same terminal-cleanup
		// point rather than leaking the map entries for the daemon's lifetime. A
		// hold whose raise is in flight stays in currentCheckHolds until the
		// raise returns so Inspect's deferred resolve cannot forget the
		// invocation before the raise writes its item; dropping currentChecks
		// signals the raising goroutine to drop the hold and resolve once done.
		delete(d.deferred, in.InvocationID)
		delete(d.currentChecks, in.InvocationID)
		if !d.currentCheckHolds[in.InvocationID].raising {
			delete(d.currentCheckHolds, in.InvocationID)
		}
		d.reportTerminalSeedCleanup(in)
	}
	return in, live, nil, nil
}

// checkAnswer is Inspect's answer while a current-policy check runs.
type checkAnswer struct {
	got exec.Inspection
	err error
}

// checkAnswerLocked chooses the checkAnswer for id. Callers hold mu.
func (d *Driver) checkAnswerLocked(id domain.InvocationID) *checkAnswer {
	got, err := d.runningUnlessRefusedLocked(id)
	return &checkAnswer{got: got, err: err}
}

// Stream returns an empty transcript for a known invocation. The writer's
// output leaves the VM to be kept only through the §5.6 evidence channel,
// which the gate releases after the writer is proven absent, so there is no
// stream to follow here. The operator's display-only live view reads the
// running writer through LiveTranscript instead, and stays out of Stream
// because the specification engine reads outcome from Stream.
func (d *Driver) Stream(ctx context.Context, id domain.InvocationID) (io.ReadCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.loadIntent(ctx, id); err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader("")), nil
}

// Cancel stops an in-flight handoff. The gate's own teardown reaps the
// runtime objects. A live warded handoff that unwinds canceled closes its
// ward journal canceled but leaves the intent phaseRunning, so Cancel
// recovers that closed journal before it returns: the intent ends terminal,
// or Cancel returns an error (wrapping ErrRecoveryRetryable when a later
// pass can finish it). Cancelling a terminal invocation is a no-op. A stop of an invocation restart recovery
// quarantined is refused, so it writes nothing for that intent (#386).
func (d *Driver) Cancel(ctx context.Context, id domain.InvocationID) error {
	return d.cancel(ctx, id, true)
}

// cancel is Cancel. commitLive false leaves a live handoff's phaseRunning
// intent uncommitted for CancelAndConfirm, which proves ward quiescence
// before any terminal commit.
func (d *Driver) cancel(ctx context.Context, id domain.InvocationID, commitLive bool) error {
	d.mu.Lock()
	if d.quarantinedLocked(id) {
		d.mu.Unlock()
		return fmt.Errorf("invocation %s: %w", id, errIntentQuarantined)
	}
	in, err := d.loadIntentAdmission(ctx, id)
	if err != nil {
		d.mu.Unlock()
		return err
	}
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		d.mu.Unlock()
		return nil
	}
	sess, live := d.running[id]
	if !live {
		if _, recovering := d.recovering[id]; recovering {
			d.mu.Unlock()
			return fmt.Errorf("%w: invocation %s is being recovered", ErrRecoveryRetryable, id)
		}
		d.recovering[id] = struct{}{}
	}
	d.mu.Unlock()
	if !live {
		defer func() {
			d.mu.Lock()
			delete(d.recovering, id)
			d.mu.Unlock()
		}()
		// A released export already proved ward teardown. Finish retaining its
		// evidence without starting a new writer or replacing that outcome.
		if in.Phase == phaseExported || in.Phase == phaseImportPending {
			return d.recoverIntent(ctx, in)
		}
		// A lost host is asked nothing, so recovery ends the attempt without
		// a cancellation.
		if lost, err := d.lostHostEnds(ctx, in); err != nil {
			return err
		} else if lost {
			return d.recoverIntent(ctx, in)
		}
	}
	cancelErr := d.requestCancellation(ctx, in)
	// A cordoned run with no directory started nothing, as a ward handoff
	// with no journal did.
	preJournal := errors.Is(cancelErr, ward.ErrJournalRecordNotFound) || errors.Is(cancelErr, ErrCordonNoRun)
	if cancelErr != nil && !preJournal {
		return fmt.Errorf("invocation %s cancellation intent: %w", id, cancelErr)
	}
	if !live {
		if preJournal {
			// Journal absence excludes a ward launch, but an old host seeder
			// may still be alive. Preserve cancellation without claiming that
			// the orphan is quiescent. Do not resume its seed.
			settled := &session{cancel: func() {}, done: make(chan struct{})}
			close(settled.done)
			return d.commitPreJournalCancellation(id, settled)
		}
		if in.Phase == phaseSeeding {
			return fmt.Errorf("%w: seeding invocation %s already has a handoff journal", ErrRecoveryRetryable, id)
		}
		return d.recoverIntent(ctx, in)
	}
	sess.cancel()
	select {
	case <-sess.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if preJournal {
		if err := d.commitPreJournalCancellation(id, sess); err != nil {
			return fmt.Errorf("invocation %s pre-journal cancellation: %w", id, err)
		}
	}
	if !commitLive {
		return nil
	}
	// A cordoned run's recovery doesn't go through ward and may wait on its
	// host's run-end proof, so its live cancel keeps the pipeline's own
	// disposition (#385 non-goal).
	if cordoned, err := runnerClassOf(in.Spec); err != nil {
		return err
	} else if cordoned {
		return nil
	}
	return d.commitLiveCancellation(ctx, id)
}

// commitLiveCancellation makes a canceled live warded handoff's intent
// terminal once its session has ended. commitResultLocked won't terminalize phaseRunning
// without ward's teardown proof, and ward's canceled journal is that proof,
// so the closed journal is recovered here as restart recovery would.
func (d *Driver) commitLiveCancellation(ctx context.Context, id domain.InvocationID) error {
	in, live, err := d.cancellationIntent(ctx, id)
	if err != nil {
		return err
	}
	if !live && in.Phase != phaseCommitted && in.Phase != phaseLost {
		if err := d.reconcileIntent(ctx, in); err != nil {
			return fmt.Errorf("invocation %s canceled result recovery: %w", id, err)
		}
		in, live, err = d.cancellationIntent(ctx, id)
		if err != nil {
			return err
		}
	}
	if live || (in.Phase != phaseCommitted && in.Phase != phaseLost) {
		return fmt.Errorf("%w: invocation %s has no durable canceled result", ErrRecoveryRetryable, id)
	}
	return nil
}

// CancelAndConfirm is the concrete task-stop adapter. It joins the local
// pipeline and requires ward's fresh owned-resource absence proof. The shared
// StageDriver.Cancel result and Inspection.Live are deliberately insufficient.
func (d *Driver) CancelAndConfirm(ctx context.Context, id domain.InvocationID) error {
	if err := d.cancel(ctx, id, false); err != nil {
		return err
	}
	d.mu.Lock()
	in, err := d.loadIntentAdmission(ctx, id)
	sess := d.running[id]
	_, recovering := d.recovering[id]
	d.mu.Unlock()
	if err != nil {
		return err
	}
	if recovering {
		return fmt.Errorf("%w: recovery is still active", ErrRecoveryRetryable)
	}
	if sess != nil {
		select {
		case <-sess.done:
		default:
			return fmt.Errorf("%w: pipeline is still active", ErrRecoveryRetryable)
		}
	}
	// A cordoned run needs no separate quiescence proof: the stage seeds
	// nothing on the host for it, and the cordon gives a run an end only
	// after its run-end proof, so the terminal disposition required below
	// already proves nothing from it is alive. The exception is a run on a
	// host declared lost, where the operator's word stands in for that proof
	// (lost_host.go): its Stop confirms though the run may still be alive
	// there, and the host takes no launch until its report names nothing.
	if cordoned, err := runnerClassOf(in.Spec); err != nil {
		return err
	} else if !cordoned {
		if err := d.confirmWardQuiescence(ctx, id, in.RunID); err != nil {
			return err
		}
	}
	// A canceled live handoff can close its ward journal while the generic
	// pipeline deliberately leaves phaseRunning unchanged. Recover that closed
	// disposition before confirming Stop, so the stage result is collectable
	// and a failed terminal write keeps the task's WIP held for retry.
	in, live, err := d.cancellationIntent(ctx, id)
	if err != nil {
		return err
	}
	if live {
		return fmt.Errorf("%w: invocation %s still has a registered session", ErrRecoveryRetryable, id)
	}
	if in.Phase != phaseCommitted && in.Phase != phaseLost {
		if err := d.reconcileIntent(ctx, in); err != nil {
			return fmt.Errorf("invocation %s terminal cancellation recovery: %w", id, err)
		}
		in, live, err = d.cancellationIntent(ctx, id)
		if err != nil {
			return err
		}
	}
	if live || (in.Phase != phaseCommitted && in.Phase != phaseLost) {
		return fmt.Errorf("%w: invocation %s has no durable terminal disposition", ErrRecoveryRetryable, id)
	}
	return nil
}

// ProveNeverLaunched proves that a warded invocation CancelAndConfirm doesn't
// know launched nothing. It is evidence that confirms a task Stop, so it is a
// Tier A gate, and anything it can't establish is a refusal. It checks:
//
//   - Under mu, the invocation is not quarantined, running, or recovering,
//     and it has no intent. Start holds mu from its first context check
//     through its pre-job probe to the saved intent, so a Start in progress
//     is waited for and then found.
//   - The gate proves the ward has no handoff record and no runtime object of
//     the invocation, its pre-job probe's container included. The missing
//     intent alone is no proof: a Start that failed after entering that probe
//     leaves none.
//
// The caller's precondition makes the absence final: the task's execution
// context is canceled and the store refuses new registrations for it, before
// this call. A Start still off the lock in AuthenticateStart is then refused
// by the context check it makes under mu, before any probe. The caller also
// vouches that the invocation's recorded backend class is the warded one; the
// gate's answer says nothing about a host process.
func (d *Driver) ProveNeverLaunched(ctx context.Context, id domain.InvocationID) error {
	runID, err := d.requireNoIntent(ctx, id)
	if err != nil {
		return fmt.Errorf("invocation %s never-launched proof: %w", id, err)
	}
	proof, ok := d.gate.(interface {
		NeverLaunched(context.Context, string, domain.InvocationID) error
	})
	if !ok {
		return fmt.Errorf("invocation %s: handoff runtime cannot prove it never launched", id)
	}
	if err := proof.NeverLaunched(ctx, runID, id); err != nil {
		return fmt.Errorf("invocation %s never-launched proof: %w", id, err)
	}
	return nil
}

// requireNoIntent is ProveNeverLaunched's read under mu. It returns the ward
// run ID a handoff of id would use.
func (d *Driver) requireNoIntent(ctx context.Context, id domain.InvocationID) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	runID, err := d.validatedProviderRunID(id)
	if err != nil {
		return "", err
	}
	if d.quarantinedLocked(id) {
		return "", errIntentQuarantined
	}
	if _, running := d.running[id]; running {
		return "", fmt.Errorf("%w: pipeline is still registered", ErrRecoveryRetryable)
	}
	if _, recovering := d.recovering[id]; recovering {
		return "", fmt.Errorf("%w: recovery is still active", ErrRecoveryRetryable)
	}
	switch _, err := d.loadIntentAdmission(ctx, id); {
	case errors.Is(err, exec.ErrUnknownInvocation):
		return runID, nil
	case err != nil:
		return "", err
	}
	return "", errors.New("the invocation has a stage intent")
}

// confirmWardQuiescence requires ward's fresh owned-resource absence proof
// for a canceled warded handoff.
func (d *Driver) confirmWardQuiescence(ctx context.Context, id domain.InvocationID, runID string) error {
	started, err := d.gate.HandoffStarted(ctx, runID)
	if err != nil {
		return err
	}
	if !started {
		return fmt.Errorf("%w: pre-journal host-process quiescence is unproven", ErrRecoveryRetryable)
	}
	proof, ok := d.gate.(interface {
		HandoffQuiescent(context.Context, string) error
	})
	if !ok {
		return errors.New("handoff runtime cannot prove task cancellation quiescence")
	}
	if err := proof.HandoffQuiescent(ctx, runID); err != nil {
		return fmt.Errorf("invocation %s owned-runtime absence: %w", id, err)
	}
	return nil
}

// cancellationIntent retries retained terminal writes under the immutable
// admission. A policy change may block new work, but it must not prevent Stop
// from committing an already-admitted invocation's terminal result.
func (d *Driver) cancellationIntent(ctx context.Context, id domain.InvocationID) (intent, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.retryPendingIntentLocked(id); err != nil {
		return intent{}, false, err
	}
	if err := d.retryPendingResultLocked(id); err != nil {
		return intent{}, false, err
	}
	in, err := d.loadIntentAdmission(ctx, id)
	_, live := d.running[id]
	return in, live, err
}

// commitPreJournalCancellation makes a successful user cancellation terminal
// when no ward journal ever acquired authority. Close deliberately does not
// call this: daemon shutdown preserves a seed that the next process may
// resume, while Cancel is an explicit instruction not to resume this work.
func (d *Driver) commitPreJournalCancellation(
	id domain.InvocationID,
	sess *session,
) error {
	result := exec.StageResult{
		InvocationID: id,
		Status:       exec.StatusCanceled,
		Summary:      d.displayName + " invocation canceled by daemon request.",
	}
	d.mu.Lock()
	committed, err := d.commitPreJournalCancellationLocked(id, result)
	if err != nil {
		pending := result
		sess.pendingResult = &pending
		sess.commitErr = err
		sess.preJournalCancellation = true
		d.running[id] = sess
	}
	d.mu.Unlock()
	if committed {
		// The intent is terminal, so its run's handoff never starts.
		d.releaseTerminalHandoff(id)
	}
	return err
}

func (d *Driver) commitPreJournalCancellationLocked(
	id domain.InvocationID,
	result exec.StageResult,
) (bool, error) {
	in, err := d.loadIntentAdmission(context.Background(), id)
	if err != nil {
		return false, err
	}
	switch in.Phase {
	case phaseCommitted, phaseLost:
		return true, nil
	case phaseExported, phaseImportPending:
		// A returned export outraced the cancellation request. Its durable
		// evidence, rather than an earlier journal miss, owns disposition.
		return false, nil
	case phaseRunning:
		started, err := d.handoffStarted(context.Background(), in)
		if err != nil {
			return false, fmt.Errorf("confirm absent handoff journal: %w", err)
		}
		if started {
			// Ward owns a handoff once its journal exists. Inspect/Recover
			// will converge its durable cancellation outcome.
			return false, nil
		}
	case phaseSeeding:
	}
	if err := d.recordOutcome(context.Background(), in, result); err != nil {
		return false, err
	}
	in.Phase = phaseCommitted
	in.Result = &result
	if err := d.saveIntent(in); err != nil {
		return false, err
	}
	d.reportTerminalSeedCleanup(in)
	return true, nil
}

// Collect returns the committed terminal result.
func (d *Driver) Collect(ctx context.Context, id domain.InvocationID) (exec.StageResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.retryPendingResultLocked(id); err != nil {
		return exec.StageResult{}, fmt.Errorf("invocation %s terminal commit: %w", id, err)
	}
	in, err := d.loadIntent(ctx, id)
	if err != nil {
		return exec.StageResult{}, err
	}
	if in.Phase == phaseCommitted || in.Phase == phaseLost {
		d.reportTerminalSeedCleanup(in)
	}
	switch in.Phase {
	case phaseCommitted:
		return *in.Result, nil
	case phaseLost:
		return exec.StageResult{}, fmt.Errorf("invocation %s: %w", id, exec.ErrNoResult)
	case phaseSeeding, phaseRunning, phaseExported, phaseImportPending:
		return exec.StageResult{}, fmt.Errorf("invocation %s: %w", id, exec.ErrResultNotReady)
	}
	return exec.StageResult{}, fmt.Errorf("invocation %s: phase %q: %w", id, in.Phase, exec.ErrInvalidStatus)
}
