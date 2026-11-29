package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrProductionInputUndeliverable = errors.New("production input cannot be delivered")

// errOperatorInputsUndeliverable marks a writer's operator input files that
// can never be delivered: the combined list breaks a size, count, or name
// rule. It is permanent, like a materializer shape refusal, so each caller
// turns it into its stage's undeliverable error instead of retrying the
// intent forever. A missing blob is not one: it stays an operational fault.
var errOperatorInputsUndeliverable = errors.New("operator input files cannot be delivered")

// operatorInputRefusal reports whether a snapshot error is a refusal of its
// attachment list. Only the list rules return these errors.
func operatorInputRefusal(err error) bool {
	return errors.Is(err, domain.ErrTaskAttachmentTooLarge) ||
		errors.Is(err, domain.ErrTaskAttachmentsTooLarge) ||
		errors.Is(err, domain.ErrTooManyTaskAttachments) ||
		errors.Is(err, domain.ErrInvalidTaskAttachmentName) ||
		errors.Is(err, domain.ErrTaskAttachmentNameConflict)
}

// undeliverableWriterInputs tags an operator-input refusal with the error the
// writer stage's dispatcher records as a terminal outcome, as
// validateProductionDelivery tags a materializer refusal.
func undeliverableWriterInputs(
	run domain.Run, stage domain.Stage, invocationID domain.InvocationID, err error,
) error {
	if !errors.Is(err, errOperatorInputsUndeliverable) {
		return err
	}
	role, _ := wardRole(run, stage, invocationID)
	if role == domain.RoleSpecifier {
		return errors.Join(ErrSpecificationInputUndeliverable, err)
	}
	if _, remediation := remediationRoundForInvocation(run.ID, invocationID); remediation {
		return errors.Join(ErrRemediationInputUndeliverable, ErrProductionInputUndeliverable, err)
	}
	return errors.Join(ErrProductionInputUndeliverable, err)
}

// Admission wiring (plan §5.3, §5.7): before an attempt is dispatched, the
// engine checks the runner backend against the policy floor and records what
// admitted it, in the same transaction that appends the attempt. #39 deferred
// persisting that snapshot to exactly this point.
//
// It is configured, not implicit, and that is deliberate. The 1A.0
// conversation-turn path runs no VM, seeds no workspace, and pins no image, so
// there is nothing truthful for it to record; a default environment would
// forge the audit fact the record exists to make trustworthy. With an admitter
// configured, no attempt is appended without its audited class, because the
// two writes share one transaction.

// AdmissionEnvironment is the per-stage environment a configured admitter
// records: everything about where and how the stage runs that the daemon
// composition knows before dispatch. The per-attempt facts (identities, input
// digest) come from the attempt itself.
type AdmissionEnvironment struct {
	OperatingMode  domain.OperatingMode
	CredentialMode domain.CredentialMode
	EgressProfile  domain.EgressProfile
	// EnforceableEgressProfiles is the closed set this composition can
	// truthfully materialize. Capability retries may select only from it.
	EnforceableEgressProfiles []domain.EgressProfile
	ImageRef                  domain.ImageRef
	// PromptPackageDigest is the trusted default-branch prompt artifact for
	// every stage this environment admits. It is configuration because the
	// prompt package is control-plane authority, not invocation-owned input.
	PromptPackageDigest domain.Digest
	// ReviewConfigurationDigest is the effective Freeside-invoked reviewer
	// configuration. Unattended admission re-gates the active profile against it
	// before recording or starting an attempt.
	ReviewConfigurationDigest domain.Digest
	// VendorInstructions names the host file whose dereferenced regular-file
	// bytes are snapshotted at admission. Missing is an explicit admitted
	// absence; every other source failure refuses admission.
	VendorInstructions VendorInstructionConfig
	Base               domain.BaseRevision
	Workspace          string
	// AuthIdentityID is the provider identity the stage runs under; nil only
	// for a clean-verification stage, which reaches no provider.
	AuthIdentityID *domain.AuthIdentityID
	// Agents, when set, admits every ward stage through the lineup (§5.4):
	// the identity, credential mode, and agent binding come from the role's
	// resolved agent, and AuthIdentityID must be nil. Without it the
	// environment's one identity admits every stage, as before the cutover.
	Agents *AgentSelection
	// BackupEncryptionWaiver records the §5.7 Phase 1A.2 exception when the
	// operator has one; the store re-gates it against their configuration.
	BackupEncryptionWaiver *domain.BackupEncryptionWaiver
	// InstanceSettingsRevision is the stored instance settings revision the
	// daemon was composed from; 0 for a composition from a settings file or
	// flags. Every admission records it with the project settings revision
	// its own project authority read (ProjectAuthority.SettingsRevision).
	// The project's writer class comes from that same read, not from here.
	InstanceSettingsRevision int
}

// clone detaches the environment from the caller's pointers.
func (e AdmissionEnvironment) clone() AdmissionEnvironment {
	e.EnforceableEgressProfiles = slices.Clone(e.EnforceableEgressProfiles)
	if e.AuthIdentityID != nil {
		identity := *e.AuthIdentityID
		e.AuthIdentityID = &identity
	}
	if e.Agents != nil {
		agents := *e.Agents
		agents.EffectiveEgress = slices.Clone(agents.EffectiveEgress)
		e.Agents = &agents
	}
	if e.BackupEncryptionWaiver != nil {
		waiver := *e.BackupEncryptionWaiver
		e.BackupEncryptionWaiver = &waiver
	}
	return e
}

// waivedPostureItemID is the deterministic identity of the degraded-posture
// notice for one waived admission. Deterministic so a replayed dispatch
// converges on the same item instead of raising a second one.
func waivedPostureItemID(invocationID domain.InvocationID) domain.ItemID {
	return domain.ItemID("system-health-backup-waiver-" + string(invocationID))
}

// waivedPostureItem is the §5.7 notice that an admission ran under the Phase
// 1A.2 encryption exception. The plan requires every waived admission to
// surface its degraded posture, not merely record the waiver in the audit
// record: an operator who cannot see that unattended work is proceeding on the
// temporary exception has no way to know the exception is still in use.
//
// It is raised as an ordinary open system_health item carrying the typed §4
// supersession condition: the validated waiver configuration overrides the
// item's blocking state, so the notice stays visible without blocking the
// admissions the waiver exists to permit. The condition names the waived
// repository; whether it holds is re-derived against live policy at every
// admission (store.RequireUnattendedAdmissible), so clearing the waiver makes
// this still-open notice blocking again with no write.
func waivedPostureItem(
	run domain.Run, invocationID domain.InvocationID, waiver domain.BackupEncryptionWaiver,
	createdAt time.Time, names ...*domain.DisplayNames,
) (domain.AttentionItem, error) {
	runID := run.ID
	posture := domain.HealthPostureBlocking
	var displayNames *domain.DisplayNames
	if len(names) != 0 {
		displayNames = names[0]
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: waivedPostureItemID(invocationID), ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason: fmt.Sprintf(
			"Unattended execution admitted under the Phase 1A.2 backup-encryption waiver "+
				"for repository %d (%s). Backup encryption is not verified for this run.",
			waiver.RepositoryID, waiver.Reason),
		// stop_unattended is offered now that accepting it is a durable
		// operating transition the admission gate honours (#319); before
		// that existed, offering an action the system could not honour was
		// judged worse than an absent one.
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionStopUnattended},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "backup_encryption_waived", Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: displayNames,
		ItemVersion:  1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Posture:   &posture,
		BlockingSupersession: &domain.BlockingSupersession{
			Kind:         domain.SupersessionBackupEncryptionWaiver,
			RepositoryID: waiver.RepositoryID,
		},
		Status: domain.StatusOpen,
	}, nil)
}

// admitter holds the configured admission inputs.
type admitter struct {
	backend exec.RunnerBackend
	// backendConfigurationDigest is read once, for a backend whose proved
	// image is fixed; a conformanceIdentityBackend's is read per attempt.
	backendConfigurationDigest domain.Digest
	floor                      []exec.Capability
	environment                AdmissionEnvironment
	now                        func() time.Time
	// cordons are the cordoned writer backends by execution host
	// (WithCordonedWriters), empty when the daemon composed none; a writer
	// attempt resolved to the cordon then holds rather than run in the
	// ward.
	cordons map[domain.ExecutionHostID]hostCordon
	// hostConfiguration yields the configuration a class under the cordon
	// runs under on a named host, "" where it has none
	// (WithHostConfigurations); nil yields none anywhere.
	hostConfiguration HostConfiguration
	// namedHosts are the named hosts this daemon composed a gate for, in id
	// order (WithNamedHosts).
	namedHosts []domain.ExecutionHostID
}

// hostCordon is one host's cordoned writer backend and its configuration
// digest, which is fixed for the backend's life, so it is read once.
type hostCordon struct {
	backend             exec.ConfigurationBoundBackend
	configurationDigest domain.Digest
}

// ErrCordonNotConformant holds a writer attempt resolved to the cordoned
// class while this daemon can't admit it on any host: no cordon and no
// named host is composed, or none of them declares the class's floor under a
// current pass. It holds that one attempt under backend_not_conformant, as
// ErrImageNotProved does, because the cordon's proof says nothing about the
// ward's work behind it in the outbox. The attempt never falls back to the
// ward (plan §5.7, Cordoned Runs). It also holds an uncordoned attempt, and a
// cordoned one on a named host, that its host's proof, configuration, or
// probe refuses (hostRefusal).
var ErrCordonNotConformant = errors.New(
	"the writer class has no current proof on its host")

// ErrWriterClassChanged holds a writer attempt whose resolved class is not
// the class its run's first writer admission recorded. A run's writers
// share one worktree history, export path, and verification image, so the
// class is fixed for the run: admission neither follows the new setting
// nor ignores it, and the operator restores the setting or stops the task.
// It also holds a capability retry whose run now resolves the cordon: the
// retry's manifest names a profile only the ward enforces.
var ErrWriterClassChanged = errors.New("the run's writer class has changed since its first writer admission")

// writerClassChangedPrefix names the notice of a refused class change.
const writerClassChangedPrefix = "writer-class-changed-"

// WithCordonedWriters gives the admitter a cordoned writer backend per
// execution host, so an implementer or remediator attempt whose resolved
// class is the cordon is offered on each host and the store places it on
// one (plan §5.7, Cordoned Runs; store.AdmissionOffers). It applies after
// WithAdmission, whose mode decides whether each cordon's configuration
// digest must be bound. Without it, and with no named host
// (WithNamedHosts), a cordoned writer attempt holds under
// backend_not_conformant.
func WithCordonedWriters(cordons map[domain.ExecutionHostID]exec.ConfigurationBoundBackend) Option {
	return func(e *Engine) error {
		if len(cordons) == 0 {
			return errors.New("with cordoned writers: no backend")
		}
		if e.admission == nil {
			return errors.New("with cordoned writers: admission is not configured")
		}
		configured := make(map[domain.ExecutionHostID]hostCordon, len(cordons))
		for host, cordon := range cordons {
			if host == "" {
				return errors.New("with cordoned writers: empty execution host id")
			}
			if cordon == nil {
				return fmt.Errorf("with cordoned writers: host %s: nil backend", host)
			}
			if cordon.Name() != string(domain.BackendCordonedHostProcess) {
				return fmt.Errorf("with cordoned writers: host %s: backend %q is not %s",
					host, cordon.Name(), domain.BackendCordonedHostProcess)
			}
			digest := cordon.ConfigurationDigest()
			if e.admission.environment.OperatingMode == domain.ModeUnattended &&
				(!contentaddr.Valid(string(digest)) || digest == domain.UnboundBackendConfigurationDigest) {
				return fmt.Errorf("with cordoned writers: host %s: unattended cordon configuration digest %q is not bound",
					host, digest)
			}
			configured[host] = hostCordon{backend: cordon, configurationDigest: digest}
		}
		e.admission.cordons = configured
		return nil
	}
}

// HostConfiguration returns the configuration digest a class under the
// cordon runs under on a named host, "" where this daemon composes none. The
// host names it while the daemon runs, so each call reads it again.
type HostConfiguration func(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest

// WithHostConfigurations gives the admitter the configuration each class
// under the cordon runs under on each named host, so an unattended admission
// there binds it and is gated by that host's proof of it (#3629, #3784). It
// applies after WithAdmission. Without it no named host yields a
// configuration, so under unattended none of them takes a launch.
func WithHostConfigurations(configuration HostConfiguration) Option {
	return func(e *Engine) error {
		if configuration == nil {
			return errors.New("with host configurations: nil function")
		}
		if e.admission == nil {
			return errors.New("with host configurations: admission is not configured")
		}
		e.admission.hostConfiguration = configuration
		return nil
	}
}

// WithNamedHosts gives the admitter the named hosts this daemon composed a
// gate for, so a cordoned writer (#3784) and a cordoned check (#3863) are
// offered on each of them beside the daemon's own host. A named host left out
// is never offered a cordoned launch, because nothing here could start one on
// it. It applies after WithAdmission.
func WithNamedHosts(hosts []domain.ExecutionHostID) Option {
	return func(e *Engine) error {
		if e.admission == nil {
			return errors.New("with named hosts: admission is not configured")
		}
		for _, host := range hosts {
			if host == "" || host == domain.DaemonHostID {
				return fmt.Errorf("with named hosts: %q names no named host", host)
			}
		}
		e.admission.namedHosts = slices.Sorted(slices.Values(hosts))
		return nil
	}
}

// runningConfigurationDigest is the backend configuration digest a fresh
// unattended admission of an attempt of class on host and image binds: the
// digest admitAttemptIn reads for it. It is the function the start authority
// checks a recorded admission against
// (admissionauth.Authority.BackendConfigurationDigestFor). It is fixed for
// the life of the process, except that a named host's digest for a class
// under the cordon is the one its launcher last named, and "" before it names
// one. A cordoned or uncordoned attempt on a host the composition yields no
// configuration for yields "", which matches no recorded admission, and so
// does any other class off the daemon's host, the only host it runs on. A
// class under the cordon never falls through to the ward's digest.
func (a *admitter) runningConfigurationDigest(
	host domain.ExecutionHostID, class string, image domain.ImageRef,
) domain.Digest {
	if runner := domain.RunnerBackendClass(class); runner.RunsUnderCordon() {
		if cordon, ok := a.cordons[host]; ok && !runner.Uncordoned() {
			return cordon.configurationDigest
		}
		return a.configurationOn(host, runner)
	}
	if host != domain.DaemonHostID {
		return ""
	}
	if bound, ok := a.backend.(exec.ImageBoundBackend); ok {
		digest, _, _ := bound.ConformanceFor(string(image))
		return digest
	}
	return a.backendConfigurationDigest
}

// configurationOn is hostConfiguration, "" when the composition gave none.
func (a *admitter) configurationOn(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest {
	if a.hostConfiguration == nil {
		return ""
	}
	return a.hostConfiguration(host, class)
}

// hostProof reads the configuration host runs class under now and what
// host's newest proof of it declares. proved reports whether that proof
// passed and covers floor. A host that names no configuration, and one whose
// newest proof of it failed or declares less, proves nothing, whatever
// another host or another configuration proves.
func (a *admitter) hostProof(
	ctx context.Context, tx *store.ReadTx, host domain.ExecutionHostID,
	class domain.RunnerBackendClass, floor []domain.RunnerCapability,
) (digest domain.Digest, capabilities domain.CapabilitySnapshot, proved bool, err error) {
	digest = a.configurationOn(host, class)
	if digest == "" {
		return "", nil, false, nil
	}
	proof, found, err := tx.LatestConfigurationConformance(ctx, host, class, digest)
	if err != nil {
		return "", nil, false, fmt.Errorf("host %q %s proof: %w", host, class, err)
	}
	proved = found && proof.Outcome == domain.ConformancePassed &&
		len(domain.MissingCapabilities(proof.Capabilities, floor)) == 0
	return digest, proof.Capabilities, proved, nil
}

// namedCordonOffers returns what a cordoned launch under mode binds on each
// named host that can take it (#3784), and adds each that can't to closed.
// It re-checks, in one transaction, what an unattended cordoned launch needs
// on a named host: the configuration its launcher last named, and a passed
// proof of that configuration on that host which declares floor. The store
// checks the proof again when it records the admission
// (store.ReadTx.RequireBackendConformant), and the start authority before the
// driver starts it. Under attended_dev the offer binds neither. A host whose
// record was removed since this daemon started is neither offered nor closed.
func (a *admitter) namedCordonOffers(
	ctx context.Context, st *store.Store, mode domain.OperatingMode, floor []domain.RunnerCapability,
	closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition,
) ([]hostAdmission, error) {
	const class = domain.BackendCordonedHostProcess
	if len(a.namedHosts) == 0 {
		return nil, nil
	}
	var offers []hostAdmission
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		recorded, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		for _, host := range a.namedHosts {
			if !slices.ContainsFunc(recorded, func(record domain.ExecutionHost) bool { return record.ID == host }) {
				continue
			}
			var (
				digest   domain.Digest
				declared exec.CapabilitySet
			)
			if mode == domain.ModeUnattended {
				configuration, capabilities, proved, err := a.hostProof(ctx, tx, host, class, floor)
				if err != nil {
					return err
				}
				if !proved {
					closed[host] = []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
					continue
				}
				digest, declared = configuration, exec.NewCapabilitySet(capabilities...)
			}
			snapshot, err := exec.CheckDeclaredCapabilities(string(class), declared, floor)
			if err != nil {
				return fmt.Errorf("host %s: %w", host, errors.Join(store.ErrBackendNotConformant, err))
			}
			offers = append(offers, hostAdmission{host: host, snapshot: snapshot, configurationDigest: digest})
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("offer the %s launch on named hosts: %w", class, err)
	}
	return offers, nil
}

// writerClass resolves the class an implementer or remediator attempt of
// run runs on: the task's requirement, else the project's writer_class
// setting, else the cordon (domain.ResolveWriterClass), refusing warded when
// the project has a recipe binding, which leaves no image for the warded
// writer. A cordoned result is then mapped through the project's Simulator
// and desktop-control settings to its uncordoned class
// (domain.UncordonedClass), so the settings move only a cordoned writer and
// never a warded one. The run's first writer admission fixes the class: a
// later writer admission whose class differs is refused with
// ErrWriterClassChanged and raises one notice on the run, so a remediation
// never runs on another containment than the candidate it fixes, and
// re-admission never supersedes across classes.
//
// An admission pins its own class when the class runs under the cordon
// (cordoned_host_process or an uncordoned class); every other one was placed
// on the admitter's ward backend.
func (e *Engine) writerClass(
	ctx context.Context, run domain.Run, project ProjectAuthority,
) (domain.RunnerBackendClass, error) {
	var (
		requirement *domain.TaskWriterClass
		admissions  []domain.ExecutionAdmission
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if run.TaskID != "" {
			if requirement, err = tx.TaskWriterClass(ctx, run.TaskID); err != nil {
				return err
			}
		}
		admissions, err = tx.ListRunExecutionAdmissionRecords(ctx, run.ID)
		return err
	}); err != nil {
		return "", fmt.Errorf("read run %s writer class: %w", run.ID, err)
	}
	resolved, err := domain.ResolveWriterClass(project.WriterClass, requirement, project.RecipeBinding == nil)
	if err != nil {
		return "", err
	}
	if resolved == domain.BackendCordonedHostProcess {
		if uncordoned, ok := domain.UncordonedClass(project.Simulator, project.DesktopControl); ok {
			resolved = uncordoned
		}
	}
	writerStages := make(map[domain.StageID]bool, len(run.Stages))
	for _, stage := range run.Stages {
		writerStages[stage.ID] = stage.Name == productionStageName
	}
	for _, admission := range admissions {
		if !writerStages[admission.StageID] {
			continue
		}
		pinned := domain.BackendFreshVMReadOnlyVolumeHandoff
		if class := domain.RunnerBackendClass(admission.Backend); class.RunsUnderCordon() {
			pinned = class
		}
		if pinned == resolved {
			return resolved, nil
		}
		if err := recordProductionQuarantine(ctx, e.store, e.signet, writerClassChangedPrefix,
			run.ID, run.ProjectID, writerClassChangedReason(pinned, resolved),
		); err != nil {
			return "", err
		}
		return "", fmt.Errorf("run %s writers run on %s, its settings now resolve %s: %w",
			run.ID, pinned, resolved, errors.Join(ErrWriterClassChanged, domain.ErrAdmissionConfigurationMismatch))
	}
	return resolved, nil
}

// refuseCordonedManifest refuses a cordoned writer whose run is a
// capability retry: its attempt names a manifest, which only a warded
// writer's egress honors, and the store refuses an admission that drops it.
// The refusal holds the invocation and raises one notice, as a class change
// does.
func (e *Engine) refuseCordonedManifest(ctx context.Context, run domain.Run) error {
	var attempt domain.ProductionAttempt
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		attempt, err = tx.GetProductionAttemptByRun(ctx, run.ID)
		return err
	}); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("production attempt: %w", err)
	}
	if attempt.CapabilityManifestDigest == nil {
		return nil
	}
	if err := recordProductionQuarantine(ctx, e.store, e.signet, writerClassChangedPrefix,
		run.ID, run.ProjectID, cordonedManifestReason(*attempt.CapabilityManifestDigest),
	); err != nil {
		return err
	}
	return fmt.Errorf("run %s retries with capability manifest %s, which a %s writer can't honor: %w",
		run.ID, *attempt.CapabilityManifestDigest, domain.BackendCordonedHostProcess,
		errors.Join(ErrWriterClassChanged, domain.ErrAdmissionConfigurationMismatch))
}

// cordonedManifestReason is the notice's operator-facing reason when a
// capability retry resolves the cordon.
func cordonedManifestReason(manifest domain.Digest) string {
	return fmt.Sprintf("This run retries with capability manifest %s, which only a warded writer honors, "+
		"but its task and project settings now resolve %s. Its writer attempt waits under backend_not_conformant. "+
		"Set the writer class to %s to let it continue, or stop the task.",
		manifest, domain.BackendCordonedHostProcess, domain.BackendFreshVMReadOnlyVolumeHandoff)
}

// writerClassChangedReason is the class-change notice's operator-facing
// reason. Its remedy names the settings that resolve the pinned class.
func writerClassChangedReason(pinned, resolved domain.RunnerBackendClass) string {
	return fmt.Sprintf("This run's writers run on %s, but its task and project settings now resolve %s, "+
		"after a setting changed or, for a run admitted before cordoned writers, because the default did. "+
		"A run keeps one writer class, so its next writer attempt waits under backend_not_conformant. "+
		"%s to let it continue, or stop the task.", pinned, resolved, writerClassRemedy(pinned))
}

// writerClassRemedy names the settings under which a writer resolves class.
func writerClassRemedy(class domain.RunnerBackendClass) string {
	simulator, desktop := "off", "off"
	if class.NeedsSimulator() {
		simulator = "on"
	}
	if class.NeedsDesktopControl() {
		desktop = "on"
	}
	if class.RunsUnderCordon() {
		return fmt.Sprintf("Leave the writer class unset or set it to %s, with the project's simulator setting %s "+
			"and its desktop_control setting %s,", domain.BackendCordonedHostProcess, simulator, desktop)
	}
	return fmt.Sprintf("Set the writer class to %s", class)
}

// WithAdmission makes the engine admit every dispatched attempt against
// backend, requiring at least floor, and record the resulting snapshot as the
// attempt's durable admission. A backend below the floor fails the dispatch:
// an unmet minimum is a typed refusal, never a silent downgrade (§5.7), so no
// attempt is appended and nothing is started.
//
// An empty floor is a policy state, not a mistake: WithAdmission itself is
// what says admission is configured, so a mode that requires no minimum
// capability is expressible here exactly as it is at the persistence boundary,
// where a present-but-empty floor differs from a missing one.
//
// now supplies the admission instant, since the engine takes its clock from
// its composition rather than reading one here.
func WithAdmission(backend exec.RunnerBackend, floor []exec.Capability, env AdmissionEnvironment, now func() time.Time) Option {
	return func(e *Engine) error {
		if backend == nil {
			return errors.New("with admission: nil runner backend")
		}
		// Every stage this admitter places is a ward role, which the host
		// verification executor never runs (§5.7); it is admitted only
		// through WithHostVerificationAdmission.
		if backend.Name() == string(domain.BackendCredentialFreeHostVerification) {
			return errors.New("with admission: host verification backend cannot admit ward stages")
		}
		if now == nil {
			return errors.New("with admission: nil clock")
		}
		var backendConfigurationDigest domain.Digest
		if env.OperatingMode == domain.ModeUnattended {
			bound, ok := backend.(exec.ConfigurationBoundBackend)
			if !ok {
				return errors.New("with admission: unattended backend has no configuration digest")
			}
			backendConfigurationDigest = bound.ConfigurationDigest()
			if !contentaddr.Valid(string(backendConfigurationDigest)) ||
				backendConfigurationDigest == domain.UnboundBackendConfigurationDigest {
				return fmt.Errorf("with admission: unattended backend configuration digest %q is not bound",
					backendConfigurationDigest)
			}
			if env.ReviewConfigurationDigest == "" {
				return errors.New("with admission: unattended review configuration digest is empty")
			}
		}
		if !contentaddr.Valid(string(env.PromptPackageDigest)) {
			return fmt.Errorf("with admission: prompt package digest %q is not canonical",
				env.PromptPackageDigest)
		}
		if err := env.VendorInstructions.validate(); err != nil {
			return fmt.Errorf("with admission: %w", err)
		}
		if env.Agents != nil {
			if err := env.Agents.validate(); err != nil {
				return fmt.Errorf("with admission: %w", err)
			}
			// One source of identity: a lineup admission derives it from the
			// agent's enrollment, so a configured one could only disagree.
			if env.AuthIdentityID != nil {
				return errors.New("with admission: agent selection and a configured auth identity are exclusive")
			}
		}
		if len(env.EnforceableEgressProfiles) == 0 &&
			slices.Contains(domain.AllEgressProfiles, env.EgressProfile) {
			env.EnforceableEgressProfiles = []domain.EgressProfile{env.EgressProfile}
		}
		seenEgress := make(map[domain.EgressProfile]struct{}, len(env.EnforceableEgressProfiles))
		for _, profile := range env.EnforceableEgressProfiles {
			if !slices.Contains(domain.AllEgressProfiles, profile) {
				return fmt.Errorf("with admission: enforceable egress profile %q is invalid", profile)
			}
			if _, duplicate := seenEgress[profile]; duplicate {
				return fmt.Errorf("with admission: enforceable egress profile %q is duplicated", profile)
			}
			seenEgress[profile] = struct{}{}
			// A declaration is authority only when this exact composition can
			// construct a valid admission for the profile. Provider-reaching
			// profiles retain the configured identity; clean verification must
			// have none. A single admitter cannot truthfully promise both shapes.
			switch profile {
			case domain.EgressProviderOnly, domain.EgressProviderRegistry, domain.EgressProviderWebRead:
				if env.Agents == nil && (env.AuthIdentityID == nil || *env.AuthIdentityID == "") {
					return fmt.Errorf(
						"with admission: enforceable egress profile %q has no auth identity", profile)
				}
			case domain.EgressCleanVerification:
				if env.AuthIdentityID != nil {
					return fmt.Errorf(
						"with admission: enforceable egress profile %q retains an auth identity", profile)
				}
			case domain.EgressHostOpen:
				// A host profile is a cordoned run's: the ward can't enforce
				// the host's network, and ExecutionAdmission.Validate refuses
				// it on any other class.
				return fmt.Errorf(
					"with admission: enforceable egress profile %q is a host profile the ward cannot enforce", profile)
			}
		}
		if len(env.EnforceableEgressProfiles) != 0 {
			if _, ok := seenEgress[env.EgressProfile]; !ok {
				return fmt.Errorf("with admission: default egress profile %q is not enforceable", env.EgressProfile)
			}
		}
		// Detached from the caller's values before they become live
		// configuration: an environment or floor that followed later edits
		// could weaken the gate, or retarget the credential and waiver
		// bindings a record attests to, long after engine.New returned.
		e.admission = &admitter{
			backend:                    backend,
			backendConfigurationDigest: backendConfigurationDigest,
			floor:                      slices.Clone(floor),
			environment:                env.clone(),
			now:                        now,
		}
		return nil
	}
}

// AdmissionDerivation derives the per-attempt half of the admission
// environment: the workspace reference, and the base a run with none
// recorded would start at. project is the run's project authority, read for
// this admission, whose repository and base ref the derived base must name. The static AdmissionEnvironment cannot carry
// either once more than one run flows through a daemon (each handoff owns its
// workspace volume, and the trusted base tip moves while the daemon runs),
// and the composition, not the engine, knows the ward's workspace naming
// scheme and where the project's observed tip is stored (#237, #3203).
//
// The derived base is only a starting point. A run records its base with its
// first admission (domain.Run.Base), and every later admission of the run
// starts there, not at the tip derived for it (runBase). The engine then
// replaces the base commit in three cases: a maintenance task runs at its
// refusal's tip (repairTaskRefusal), a handoff conflict's or hand-back
// cycle's remediation at the base its sealed authority names
// (handoffConflictAdmission), and a later return to the agent or remediation
// at that base when its candidate was written there
// (handoffConflictTipAdmission). Each of those tips is read from an
// immutable record too, so every attempt derives the same base.
type AdmissionDerivation func(
	ctx context.Context, invocationID domain.InvocationID, project ProjectAuthority,
) (workspace string, base domain.BaseRevision, err error)

// WithAdmissionDerivation configures per-attempt workspace and base
// derivation. The derived values replace the environment's Workspace and
// Base for every admission this engine records; everything else stays the
// configured static environment.
func WithAdmissionDerivation(derive AdmissionDerivation) Option {
	return func(e *Engine) error {
		if derive == nil {
			return errors.New("with admission derivation: nil derivation")
		}
		e.derive = derive
		return nil
	}
}

// ImageSelection selects the writer image one attempt runs in. It returns
// the image, or an error that holds the attempt: an ImageUpkeepPendingError
// while upkeep may still make an image serve the base,
// ErrProjectImageUnserved when nothing pending would, or
// ErrBaseInputsPending while the base it must select at is fetched outside
// the pass.
//
// base is the run's base (runBase), which the image must serve. repair is
// the refusal a maintenance task's run repairs, nil for every other run. A
// repair run takes the image the refusal was measured from while the
// admitted-image pointer still names it, instead of an image that serves
// base, and holds as unserved once the pointer moves.
type ImageSelection func(
	ctx context.Context, invocationID domain.InvocationID, base domain.BaseRevision,
	repair *domain.ImageUpkeepRefusal,
) (domain.ImageRef, error)

// WithAdmissionImageSelection makes every admission name the image
// selection returns instead of the environment's static ImageRef.
func WithAdmissionImageSelection(selectImage ImageSelection) Option {
	return func(e *Engine) error {
		if selectImage == nil {
			return errors.New("with admission image selection: nil selection")
		}
		e.selectImage = selectImage
		return nil
	}
}

// ErrImageNotProved holds an unattended attempt whose selected image the
// runner backend holds no published proof for yet. Image selection returns
// it joined with domain.ErrAdmissionConfigurationMismatch, so it holds under
// backend_not_conformant until the backend proves the image.
var ErrImageNotProved = errors.New("the runner backend holds no published proof of the selected image")

// ErrBaseInputsPending holds an attempt while the base its image must be
// selected at is fetched outside the engine's pass. It records no hold
// reason: the fetch is the daemon's own short work, bounded by a deadline,
// and nothing waits on an operator. A later pass selects from the finished
// fetch, and a fetch that failed holds as input_unavailable.
var ErrBaseInputsPending = errors.New("the run's base is being fetched")

// ErrEgressProfileNotEnforceable refuses an attempt whose requested egress
// profile is outside the composition's EnforceableEgressProfiles.
var ErrEgressProfileNotEnforceable = errors.New("egress profile is not enforceable by this composition")

// ErrEgressPolicyRefused refuses an attempt whose run policy does not name an
// egress request the writer can be admitted under: a profile the policy key
// cannot select, or provider_registry without a valid declared registry set.
// It marks the refusal as the run's own policy content, which holds that run
// and no other. The domain error joined to it says which rule refused.
var ErrEgressPolicyRefused = errors.New("run policy egress request is refused")

// writerEgressPolicy reads the resolved policy the writer's egress request
// comes from. A run without a readable policy, or one whose stored policy is
// not the one the run names, has no request to honor and is refused: the
// admission records the run's policy digest as what bound the profile and the
// declared registry set. Both are binding failures, not policy verdicts, so
// they carry no hold sentinel.
func (e *Engine) writerEgressPolicy(ctx context.Context, run domain.Run) (domain.ResolvedPolicy, error) {
	var policy domain.ResolvedPolicy
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		policy, err = runResolvedPolicy(ctx, tx, run)
		return err
	}); err != nil {
		return domain.ResolvedPolicy{}, err
	}
	return policy, nil
}

// runResolvedPolicy reads the policy resolved for run, refusing one whose
// digest is not the run's.
func runResolvedPolicy(ctx context.Context, tx *store.ReadTx, run domain.Run) (domain.ResolvedPolicy, error) {
	policy, err := tx.GetResolvedPolicy(ctx, run.ID)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if policy.Digest != run.PolicyDigest {
		return domain.ResolvedPolicy{}, fmt.Errorf("resolved policy digest %q is not the run's %q: %w",
			policy.Digest, run.PolicyDigest, domain.ErrPolicyDigestMismatch)
	}
	return policy, nil
}

// writerEgressRefusal is the gate on the profile a writer attempt was
// selected to run under, whichever of policy or a capability manifest
// selected it. Recording the profile promises the writer runs under it, so
// one this composition cannot materialize is refused: a policy request alone
// never widens egress. A manifest names a profile, not a set, so the registry
// profile still requires a valid declared set. The driver adds the run's
// repository's adopted hosts at writer start; adoptions alone never opt in.
func writerEgressRefusal(
	enforceable []domain.EgressProfile, policy domain.ResolvedPolicy, profile domain.EgressProfile,
) error {
	if !slices.Contains(enforceable, profile) {
		return fmt.Errorf("egress profile %q: %w", profile, ErrEgressProfileNotEnforceable)
	}
	if profile == domain.EgressProviderRegistry {
		if _, err := domain.DeclaredRegistrySet(policy); err != nil {
			return fmt.Errorf("egress profile %q: %w", profile, errors.Join(ErrEgressPolicyRefused, err))
		}
	}
	return nil
}

// admitAttemptOffers runs the capability gate and builds the durable record
// for one attempt, once per host it may run on, or reports that no admitter
// is configured. The store chooses among the offers in the transaction that
// records one (store.AdmissionOffers). The input digest is the content
// address of the invocation's own binding, so the record names the inputs
// the stage ran against rather than a second notion of them.
//
// It also returns the run's base (runBase) the admission started from,
// before any of the three exceptions replaced its commit. recordAttempt
// records it on a run that has none, and refuses the admission if the run
// recorded a different one in the meantime.
//
// The run's project authority is read once per admission: the derived
// base, the repository check, the writer class, and the recorded project
// settings revision all come from that one read, so the revision an
// admission records names the values that admitted it.
func (e *Engine) admitAttemptOffers(
	ctx context.Context, binding invocationBinding, stage domain.Stage, invocationID domain.InvocationID,
) (store.AdmissionOffers, domain.BaseRevision, bool, error) {
	if e.admission == nil {
		return store.AdmissionOffers{}, domain.BaseRevision{}, false, nil
	}
	env := e.admission.environment
	project, err := e.projectAuthority(ctx, binding.run.ProjectID)
	if err != nil {
		return store.AdmissionOffers{}, domain.BaseRevision{}, false, fmt.Errorf(
			"admit invocation %q: %w", invocationID, err)
	}
	// The run's base comes first: the image is selected for it, so a run
	// admitted before the tip moved keeps an image that serves its own base.
	if e.derive != nil {
		workspace, tip, err := e.derive(ctx, invocationID, project)
		if err != nil {
			return store.AdmissionOffers{}, domain.BaseRevision{}, false, fmt.Errorf(
				"admit invocation %q: derive environment: %w", invocationID, err)
		}
		env.Workspace, env.Base = workspace, tip
	}
	base, err := runBase(ctx, e.store, binding.run, env.Base)
	if err != nil {
		return store.AdmissionOffers{}, domain.BaseRevision{}, false, fmt.Errorf(
			"admit invocation %q: %w", invocationID, err)
	}
	// A run of one project is never admitted against another's repository,
	// and a repository edit holds its in-flight runs here until it is
	// undone or the run is stopped.
	if e.projectAuthoritySource != nil && !project.sameRepository(base) {
		return store.AdmissionOffers{}, domain.BaseRevision{}, false, fmt.Errorf(
			"admit invocation %q: run %s base %s#%d@%s, project %q names %s#%d@%s: %w",
			invocationID, binding.run.ID, base.Repo, base.RepositoryID, base.BaseRef,
			binding.run.ProjectID, project.Repo, project.RepositoryID, project.BaseRef,
			domain.ErrRepositoryIdentityMismatch)
	}
	env.Base = base
	offers, admitted, err := e.admitAttemptIn(ctx, env, project, binding, stage, invocationID)
	return offers, base, admitted, err
}

// runBase returns the base run's admissions start from. A run's base is
// recorded with its first admission (recordAttempt), so a retry, a
// remediation round, an operator-feedback turn, or a re-entry starts where
// the run did, however far the tip has moved. A run stored before #3203 that
// was admitted without recording one adopts the base of its earliest recorded
// admission. A run never admitted takes tip, the base derived for this
// attempt, so a run held before its first admission follows the tip.
//
// The run's repository and ref must be tip's: a run recorded under another
// repository would otherwise be seeded and published through this
// composition's.
func runBase(ctx context.Context, st *store.Store, run domain.Run, tip domain.BaseRevision) (domain.BaseRevision, error) {
	base := tip
	switch {
	case run.Base != nil:
		base = *run.Base
	case runHasAttempt(run):
		var admissions []domain.ExecutionAdmission
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			admissions, err = tx.ListRunExecutionAdmissionRecords(ctx, run.ID)
			return err
		}); err != nil {
			return domain.BaseRevision{}, fmt.Errorf("read run %s admissions: %w", run.ID, err)
		}
		if len(admissions) > 0 {
			base = admissions[0].Base
		}
	}
	if base.Repo != tip.Repo || base.RepositoryID != tip.RepositoryID || base.BaseRef != tip.BaseRef {
		return domain.BaseRevision{}, fmt.Errorf("run %s base %s#%d@%s, this daemon admits at %s#%d@%s: %w",
			run.ID, base.Repo, base.RepositoryID, base.BaseRef, tip.Repo, tip.RepositoryID, tip.BaseRef,
			domain.ErrRepositoryIdentityMismatch)
	}
	return base, nil
}

func runHasAttempt(run domain.Run) bool {
	for _, stage := range run.Stages {
		if len(stage.Attempts) > 0 {
			return true
		}
	}
	return false
}

// errRunBaseRecorded refuses a first admission whose run recorded a
// different base after this pass read it. It is joined with
// exec.ErrInputUnavailable, so the attempt holds and the next pass admits it
// at the recorded base.
var errRunBaseRecorded = errors.New("run recorded another base since this admission read it")

// admitAttemptIn admits one attempt under env, whose Workspace and Base are
// already the attempt's own, and project, the run's project authority. A
// cordoned writer is offered on every host whose cordon clears the class's
// floor, the daemon's and each named host with a composed gate, and an uncordoned one on every host open to it; each names the
// rest as closed, with why. Every other attempt has one offer, on the
// daemon's host.
func (e *Engine) admitAttemptIn(
	ctx context.Context, env AdmissionEnvironment, project ProjectAuthority, binding invocationBinding,
	stage domain.Stage, invocationID domain.InvocationID,
) (store.AdmissionOffers, bool, error) {
	// Only the implementer and the remediator have a writer class; the
	// specifier and clean verification run on the ward. A writer under the
	// cordon, cordoned or uncordoned, is never placed on the ward, and a
	// warded one never under the cordon.
	cordoned := false
	var class domain.RunnerBackendClass
	if role, ok := wardRole(binding.run, stage, invocationID); ok &&
		(role == domain.RoleImplementer || role == domain.RoleRemediator) {
		var err error
		class, err = e.writerClass(ctx, binding.run, project)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		cordoned = class.RunsUnderCordon()
		if class == domain.BackendCordonedHostProcess &&
			len(e.admission.cordons) == 0 && len(e.admission.namedHosts) == 0 {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: no host's %s backend is composed: %w", invocationID,
				domain.BackendCordonedHostProcess, errors.Join(ErrCordonNotConformant, store.ErrBackendNotConformant))
		}
	}
	// The image is decided before the capability gate, so an attempt waiting
	// on upkeep, or on a proof of its image, holds under that cause rather
	// than under the capabilities its image has not earned yet. A maintenance task's
	// exception applies only where images are selected per attempt: with a
	// static image there is no pointer for its refusal to name.
	var repair *domain.ImageUpkeepRefusal
	if e.selectImage != nil {
		var err error
		repair, err = readRepairTaskRefusal(ctx, e.store, binding.run)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: read repair refusal: %w", invocationID, err)
		}
		image, err := e.selectImage(ctx, invocationID, env.Base, repair)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: select image: %w", invocationID, err)
		}
		env.ImageRef = image
	}
	// A backend that holds a proof per writer image (#3211) is read for the
	// attempt's own image: the digest the admission binds to and the
	// capabilities checked against the floor come from one read of that
	// image's proof, never another image's. An unattended attempt on an image
	// with no published proof holds under backend_not_conformant, as image
	// selection holds it, rather than as a capability refusal.
	//
	// A cordoned writer still records the selected image, because
	// verification and rebuild compare the candidate's image with the writer
	// admission's, but its proof is its host's cordon configuration: its floor
	// is the class's own (domain.RequiredCapabilities), not the ward's, and a
	// cordon that declares less closes its host. The daemon's own cordon
	// declares its proof, and a named host's is read from the store
	// (namedCordonOffers).
	//
	// An uncordoned writer is offered on each host open to it
	// (placeUncordoned): its proof is that host's proof of its class, and its
	// floor is the class's.
	var (
		hosts  []hostAdmission
		closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition
	)
	if class.Uncordoned() {
		placements, closedBy, placeErr := e.placeUncordoned(ctx, env.OperatingMode, class)
		if placeErr != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, placeErr)
		}
		floor, floorErr := domain.RequiredCapabilities(env.OperatingMode, class, nil)
		if floorErr != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, floorErr)
		}
		for _, placement := range placements {
			var declared exec.CapabilitySet
			if placement.capabilities != nil {
				declared = exec.NewCapabilitySet(placement.capabilities...)
			}
			snapshot, err := exec.CheckDeclaredCapabilities(string(class), declared, floor)
			if err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: host %s: %w",
					invocationID, placement.host, errors.Join(store.ErrBackendNotConformant, err))
			}
			hosts = append(hosts, hostAdmission{
				host: placement.host, snapshot: snapshot, configurationDigest: placement.digest,
			})
		}
		closed = closedBy
	} else if cordoned {
		floor, floorErr := domain.RequiredCapabilities(env.OperatingMode, domain.BackendCordonedHostProcess, nil)
		if floorErr != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, floorErr)
		}
		var refusals error
		closed = make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition)
		for _, host := range slices.Sorted(maps.Keys(e.admission.cordons)) {
			cordon := e.admission.cordons[host]
			snapshot, err := exec.CheckCapabilities(cordon.backend, floor)
			if err != nil {
				closed[host] = []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
				refusals = errors.Join(refusals, fmt.Errorf("host %s: %w", host, err))
				continue
			}
			var digest domain.Digest
			if env.OperatingMode == domain.ModeUnattended {
				digest = cordon.configurationDigest
			}
			hosts = append(hosts, hostAdmission{host: host, snapshot: snapshot, configurationDigest: digest})
		}
		named, err := e.admission.namedCordonOffers(ctx, e.store, env.OperatingMode, floor, closed)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		hosts = append(hosts, named...)
		if len(hosts) == 0 {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID,
				errors.Join(ErrCordonNotConformant, store.ErrBackendNotConformant, refusals))
		}
	} else {
		backendConfigurationDigest := e.admission.backendConfigurationDigest
		var (
			snapshot exec.Admission
			err      error
		)
		if bound, ok := e.admission.backend.(exec.ImageBoundBackend); ok {
			digest, declared, proved := bound.ConformanceFor(string(env.ImageRef))
			if env.OperatingMode == domain.ModeUnattended {
				if !proved {
					return store.AdmissionOffers{}, false, fmt.Errorf(
						"admit invocation %q: image %s: %w", invocationID, env.ImageRef,
						errors.Join(ErrImageNotProved, domain.ErrAdmissionConfigurationMismatch))
				}
				if !contentaddr.Valid(string(digest)) || digest == domain.UnboundBackendConfigurationDigest {
					return store.AdmissionOffers{}, false, fmt.Errorf(
						"admit invocation %q: backend configuration digest %q: %w",
						invocationID, digest, domain.ErrConformanceConfigurationUnbound)
				}
				backendConfigurationDigest = digest
			}
			snapshot, err = exec.CheckDeclaredCapabilities(e.admission.backend.Name(), declared, e.admission.floor)
		} else {
			snapshot, err = exec.CheckCapabilities(e.admission.backend, e.admission.floor)
		}
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		hosts = []hostAdmission{{
			host: domain.DaemonHostID, snapshot: snapshot, configurationDigest: backendConfigurationDigest,
		}}
	}
	inputDigest, err := binding.invocation.ComputeInputDigest()
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
	}
	// A maintenance task runs at its refusal's tip and starts without
	// hydration: the image's baked manifests disagree with that tip's, so the
	// hydration helper would fail the attempt before the agent starts.
	var hydration domain.WorkspaceHydration
	if repair != nil {
		if env.Base.RepositoryID != repair.RepositoryID {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: base repository %d, repair refusal %s names %d: %w",
				invocationID, env.Base.RepositoryID, repair.ID, repair.RepositoryID,
				domain.ErrRepositoryIdentityMismatch)
		}
		env.Base.BaseSHA = repair.TipSHA
		hydration = domain.WorkspaceHydrationNone
	}
	// A remediation under a handoff conflict's authority runs at the tip that
	// authority sealed (issue #2646), so its writer is seeded there and its
	// export, verification, and review follow that base. A later cycle whose
	// candidate was written on that tip, such as a return to the agent on
	// the item the conflict's cycle published, runs there too (issue #2699).
	tip, atTip, err := handoffConflictAdmission(ctx, e.store, binding.run.ID, invocationID)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf(
			"admit invocation %q: read handoff conflict authority: %w", invocationID, err)
	}
	if !atTip {
		if tip, atTip, err = handoffConflictTipAdmission(ctx, e.store, binding.run.ID, stage, invocationID); err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: read handoff conflict tip: %w", invocationID, err)
		}
	}
	if atTip {
		if env.Base.Repo != tip.Repo || env.Base.RepositoryID != tip.RepositoryID || env.Base.BaseRef != tip.BaseRef {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: base %s#%d@%s, the run was admitted at %s#%d@%s: %w",
				invocationID, env.Base.Repo, env.Base.RepositoryID, env.Base.BaseRef,
				tip.Repo, tip.RepositoryID, tip.BaseRef, domain.ErrRepositoryIdentityMismatch)
		}
		env.Base.BaseSHA = tip.BaseSHA
	}
	promptPackageDigest := e.admission.environment.PromptPackageDigest
	isSpecification := stage.ID == specificationStageID(binding.run.ID) && stage.Name == specificationStageName
	isProduction := invocationID == productionInvocationID(binding.run.ID) &&
		stage.ID == productionStageID(binding.run.ID) && stage.Name == productionStageName
	if isSpecification {
		if e.specification == nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: specification stage has no specification workflow", invocationID)
		}
		promptPackageDigest = e.specification.promptPackage
	}
	if round, ok := remediationRoundForInvocation(binding.run.ID, invocationID); ok {
		if stage.ID != remediationStageID(binding.run.ID, round) || stage.Name != productionStageName ||
			e.productionPublication == nil ||
			!contentaddr.Valid(string(e.productionPublication.remediationPromptPackage)) {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: remediation prompt package is unavailable", invocationID)
		}
		isProduction = true
		promptPackageDigest = e.productionPublication.remediationPromptPackage
	}
	if stage.ID == operatorFeedbackStageID(invocationID) && stage.Name == productionStageName {
		if e.productionPublication == nil ||
			!contentaddr.Valid(string(e.productionPublication.remediationPromptPackage)) {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: operator-feedback prompt package is unavailable", invocationID)
		}
		isProduction = true
		promptPackageDigest = e.productionPublication.remediationPromptPackage
	}
	var capabilityManifestDigest *domain.Digest
	if cordoned {
		// A cordoned writer has the host's network, whatever the run's
		// policy requests: the policy's profiles and a capability manifest
		// describe the ward's proxy, which a cordoned run never passes
		// through (plan §5.4). A project that needs provider_only sets
		// itself warded. A capability retry the operator chose for a warded
		// failure carries a manifest the cordon can't honor, so it holds
		// until the setting is warded again rather than run without it.
		if err := e.refuseCordonedManifest(ctx, binding.run); err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		env.EgressProfile = domain.EgressHostOpen
	} else if stage.Name == productionStageName {
		// Project policy, not the composition, requests the writer's profile
		// (plan §5.4). A capability manifest selected for a retry still wins
		// below, because the operator chose it for this attempt.
		policy, err := e.writerEgressPolicy(ctx, binding.run)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q egress policy: %w", invocationID, err)
		}
		requested, err := domain.EgressProfileFromPolicy(policy)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q egress policy: %w",
				invocationID, errors.Join(ErrEgressPolicyRefused, err))
		}
		env.EgressProfile = requested
		var attempt domain.ProductionAttempt
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			attempt, err = tx.GetProductionAttemptByRun(ctx, binding.run.ID)
			return err
		}); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return store.AdmissionOffers{}, false, fmt.Errorf(
					"admit invocation %q production attempt: %w", invocationID, err)
			}
		} else if attempt.CapabilityManifestDigest != nil {
			manifest, err := e.capabilityManifestForRun(ctx, binding.run, *attempt.CapabilityManifestDigest)
			if err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf(
					"admit invocation %q capability manifest: %w", invocationID, err)
			}
			env.EgressProfile = manifest.EgressProfile
			digest := manifest.Digest
			capabilityManifestDigest = &digest
		}
		if err := writerEgressRefusal(
			e.admission.environment.EnforceableEgressProfiles, policy, env.EgressProfile,
		); err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: %w", invocationID, err)
		}
	}
	_, wardWriter := wardRole(binding.run, stage, invocationID)
	stageInputs, err := e.stageInputSnapshot(
		ctx, binding, inputDigest, promptPackageDigest, isSpecification, wardWriter,
	)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf(
			"admit invocation %q stage inputs: %w", invocationID,
			undeliverableWriterInputs(binding.run, stage, invocationID, err))
	}
	// The cordoned driver can't deliver attachments yet (#3593), so the
	// attempt is refused here, with its reason, before anything is recorded.
	// It never runs without them and never moves to the ward.
	if cordoned && len(stageInputs.Attachments) > 0 {
		refusal := fmt.Errorf("%w: a %s writer can't receive the %d attached files; "+
			"set the task or project writer class to %s before the run's first writer to deliver them",
			errOperatorInputsUndeliverable, class, len(stageInputs.Attachments),
			domain.BackendFreshVMReadOnlyVolumeHandoff)
		return store.AdmissionOffers{}, false, fmt.Errorf(
			"admit invocation %q stage inputs: %w", invocationID,
			undeliverableWriterInputs(binding.run, stage, invocationID, refusal))
	}
	// A mode that must be anchored to an approved trust profile records the
	// exact revision it was admitted under, read here rather than configured:
	// the operator activates revisions at runtime, and a configured digest
	// would name whatever was current when the daemon started. The store
	// re-checks it against the activation on write, so a revision landing
	// between this read and the commit fails closed rather than being
	// recorded stale.
	var profileDigest *domain.Digest
	if env.OperatingMode == domain.ModeUnattended || env.BackupEncryptionWaiver != nil {
		var profile domain.AutomationTrustProfile
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			profile, err = tx.LatestTrustProfile(ctx, env.Base.Repo)
			if err != nil {
				return err
			}
			digest := profile.ProfileDigest
			profileDigest = &digest
			return nil
		}); err != nil {
			return store.AdmissionOffers{}, false,
				fmt.Errorf("admit invocation %q: trusted profile for %q: %w", invocationID, env.Base.Repo, err)
		}
		if env.OperatingMode == domain.ModeUnattended &&
			profile.Review.ConfigDigest != env.ReviewConfigurationDigest {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: review configuration for %q: %w",
				invocationID, env.Base.Repo,
				reviewConfigurationUnapprovedError(
					profile.Review.ConfigDigest, env.ReviewConfigurationDigest,
				),
			)
		}
	}
	var agent *agentAdmission
	// admittedAt is read only after triage, so the lines the router writes
	// and the admission's anchor follow the triage record in time.
	var admittedAt time.Time
	if env.Agents != nil {
		role, ok := wardRole(binding.run, stage, invocationID)
		if !ok {
			// A lineup admitter runs ward stages only; a stage no role runs
			// has no agent to bind and no identity to run under.
			return store.AdmissionOffers{}, false, &AgentAdmissionRefusal{
				Refusal: domain.AdmissionRefusal{Check: domain.AdmissionCheckAgentRole},
				err: fmt.Errorf(
					"admit invocation %q: stage %q has no ward role: %w", invocationID, stage.Name, ErrAgentNotAdmissible),
			}
		}
		if env.Agents.Gate != nil {
			if err := env.Agents.Gate(ctx); err != nil {
				return store.AdmissionOffers{}, false, &AgentAdmissionRefusal{
					Refusal: domain.AdmissionRefusal{Check: domain.AdmissionCheckAgentGate},
					err: fmt.Errorf(
						"admit invocation %q: role %s: %w", invocationID, role, errors.Join(ErrAgentNotAdmissible, err)),
				}
			}
		}
		// The triager chooses the specifier's tier before its first
		// admission and before the router (plan §5.13, Specifier Triage).
		if role == domain.RoleSpecifier {
			if err := e.triageSpecifier(ctx, *env.Agents, binding.run.ID, e.admission.now); err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: triage: %w", invocationID, err)
			}
		}
		admittedAt = e.admission.now()
		// The router writes the task's lines at its first routable
		// admission, and a routed line's marked pool holds the attempt
		// (plan §5.4, routing policy). Admission then reads the line.
		if err := env.Agents.routeBeforeAdmission(ctx, e.store, binding.run.ID, role, admittedAt); err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		resolved, err := resolveAgentAdmission(
			ctx, e.store, *env.Agents, binding.run.ID, role, promptPackageDigest, admittedAt,
		)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		agent = &resolved
		identity := resolved.enrollment.AuthIdentityID
		env.AuthIdentityID, env.CredentialMode = &identity, resolved.enrollment.CredentialMode
	} else {
		admittedAt = e.admission.now()
	}
	var agentBinding *domain.AdmissionAgentBinding
	if agent != nil {
		agentBinding = &agent.binding
	}
	settings, err := admissionSettingsRevisions(env.InstanceSettingsRevision, project.SettingsRevision)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
	}
	offers := store.AdmissionOffers{Closed: closed}
	for _, host := range hosts {
		admission, err := e.buildAdmission(ctx, domain.ExecutionAdmissionInput{
			InvocationID:               invocationID,
			RunID:                      binding.run.ID,
			StageID:                    stage.ID,
			AttemptID:                  attemptIDFor(invocationID),
			Backend:                    host.snapshot.Backend,
			Capabilities:               host.snapshot.Declared.Snapshot(),
			BackendConfigurationDigest: host.configurationDigest,
			OperatingMode:              env.OperatingMode,
			CredentialMode:             env.CredentialMode,
			EgressProfile:              env.EgressProfile,
			CapabilityManifestDigest:   capabilityManifestDigest,
			ImageRef:                   env.ImageRef,
			SpecDigest:                 binding.run.SpecDigest,
			PolicyDigest:               binding.run.PolicyDigest,
			InputDigest:                inputDigest,
			StageInputs:                &stageInputs,
			Base:                       env.Base,
			Workspace:                  env.Workspace,
			AuthIdentityID:             env.AuthIdentityID,
			TrustProfileDigest:         profileDigest,
			BackupEncryptionWaiver:     env.BackupEncryptionWaiver,
			AgentBinding:               agentBinding,
			WorkspaceHydration:         hydration,
			SettingsRevisions:          settings,
			RecipeBinding:              project.RecipeBinding,
			ExecutionHostID:            host.host,
			AdmittedAt:                 admittedAt,
		}, agent, isProduction)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		offers.Admissions = append(offers.Admissions, admission)
	}
	return offers, true, nil
}

// hostAdmission is what one host's backend contributes to an attempt's
// offer on that host: the capabilities it declared and the configuration
// digest the admission binds.
type hostAdmission struct {
	host                domain.ExecutionHostID
	snapshot            exec.Admission
	configurationDigest domain.Digest
}

// buildAdmission builds one offer and rechecks it before it can be stored:
// against the agent closure it names, so a resolver bug cannot persist a
// binding reconstruction would refuse, and, for a production writer,
// against what its driver can deliver.
func (e *Engine) buildAdmission(
	ctx context.Context, input domain.ExecutionAdmissionInput, agent *agentAdmission, isProduction bool,
) (domain.ExecutionAdmission, error) {
	admission, err := domain.NewExecutionAdmission(input)
	if err != nil {
		return domain.ExecutionAdmission{}, err
	}
	if agent != nil {
		if err := domain.ValidateAdmissionSelectionDerivations(
			admission, agent.selection, agent.adapter, agent.route,
			agent.launch, agent.stage, agent.enrollment, agent.generation, agent.identity,
		); err != nil {
			return domain.ExecutionAdmission{}, err
		}
	}
	if isProduction {
		if err := e.validateProductionDelivery(ctx, input.InvocationID, admission); err != nil {
			return domain.ExecutionAdmission{}, fmt.Errorf("production delivery: %w", err)
		}
	}
	return admission, nil
}

func (e *Engine) validateProductionDelivery(
	ctx context.Context,
	invocationID domain.InvocationID,
	admission domain.ExecutionAdmission,
) error {
	production, remediation := productionDeliveryInvocation(invocationID, admission)
	if !production && !remediation {
		return nil
	}
	if e.productionDeliveryValidator == nil {
		return nil
	}
	err := e.productionDeliveryValidator(
		ctx, exec.StartSpecFromAdmission(admission),
	)
	if err == nil {
		return nil
	}
	// The materializer owns the distinction between a permanent shape refusal
	// and an operational failure. Only the former is safe to turn into a
	// terminal outcome; an unavailable blob or other transient fault must stay
	// retryable instead of being laundered into a deterministic refusal here.
	if !errors.Is(err, ErrProductionInputUndeliverable) {
		return err
	}
	if remediation {
		err = errors.Join(ErrRemediationInputUndeliverable, err)
	}
	return err
}

func productionDeliveryInvocation(
	invocationID domain.InvocationID,
	admission domain.ExecutionAdmission,
) (production, remediation bool) {
	production = invocationID == productionInvocationID(admission.RunID) &&
		admission.StageID == productionStageID(admission.RunID)
	production = production || (domain.HasOperatorFeedbackInvocationPrefix(invocationID) &&
		admission.StageID == operatorFeedbackStageID(invocationID))
	round, remediation := remediationRoundForInvocation(admission.RunID, invocationID)
	remediation = remediation && admission.StageID == remediationStageID(admission.RunID, round)
	return production, remediation
}

func (e *Engine) validateProductionReplayDelivery(
	ctx context.Context,
	invocationID domain.InvocationID,
	admission domain.ExecutionAdmission,
) error {
	production, remediation := productionDeliveryInvocation(invocationID, admission)
	if !production && !remediation {
		return nil
	}
	inspection, err := e.driver.Inspect(ctx, invocationID)
	if errors.Is(err, exec.ErrUnknownInvocation) {
		return e.validateProductionDelivery(ctx, invocationID, admission)
	}
	if err != nil {
		return fmt.Errorf("inspect admitted invocation: %w", err)
	}
	if err := inspection.Validate(); err != nil {
		return fmt.Errorf("inspect admitted invocation: %w", err)
	}
	return nil
}

// taskInputFiles maps a task's attachments, in submitted order, to the stage
// inputs every agent that receives them sees as task/<name>. Writers and the
// review agents share it, so both read the same names. Task attachments are
// written once with the task, so the list is stable for the task's life.
func taskInputFiles(
	ctx context.Context, tx *store.ReadTx, taskID domain.TaskID,
) ([]domain.StageInputAttachment, error) {
	task, err := tx.TaskAttachments(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("read task attachments: %w", err)
	}
	files := make([]domain.StageInputAttachment, 0, len(task))
	for _, a := range task {
		files = append(files, domain.StageInputAttachment{
			Digest: a.Digest, Name: "task/" + a.Name, MediaType: a.MediaType, SizeBytes: a.SizeBytes,
		})
	}
	return files, nil
}

// operatorInputFiles lists the files a Ward writer receives, in order: the
// task's attachments as task/<name>, then each user-authored message's
// attachments in the bound conversation prefix as
// discussion/<sequence>/<index>.<ext>, its media type sniffed from the stored
// bytes. Agent- and daemon-authored attachments are never delivered. The
// snapshot enforces names, counts, and byte budgets, so a breach fails
// admission; a missing blob fails here.
func (e *Engine) operatorInputFiles(
	ctx context.Context, binding invocationBinding,
) ([]domain.StageInputAttachment, error) {
	// Every stored run is bound to a task, and a prospective run carries the
	// task the store will bind it to, so an empty TaskID is a caller bug;
	// skipping would silently drop the task's files.
	if binding.run.TaskID == "" {
		return nil, fmt.Errorf("run %q names no task: %w", binding.run.ID, domain.ErrEmptyID)
	}
	var files []domain.StageInputAttachment
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		files, err = taskInputFiles(ctx, tx, binding.run.TaskID)
		return err
	}); err != nil {
		return nil, err
	}
	if binding.invocation.ConversationID == nil {
		return files, nil
	}
	for _, message := range binding.conversation.Messages[:binding.invocation.ThroughSequence] {
		if message.Author != domain.AuthorUser {
			continue
		}
		for index, digest := range message.Attachments {
			size, head, err := e.signet.DescribeAttachment(ctx, digest)
			if err != nil {
				return nil, fmt.Errorf("describe message %d attachment %d: %w", message.Sequence, index+1, err)
			}
			mediaType := domain.SniffTaskAttachmentMediaType(head)
			files = append(files, domain.StageInputAttachment{
				Digest: digest, MediaType: mediaType, SizeBytes: size,
				Name: domain.TaskAttachmentName(fmt.Sprintf(
					"discussion/%d/%d.%s", message.Sequence, index+1, discussionExtension(mediaType))),
			})
		}
	}
	return files, nil
}

// discussionExtension names a discussion file by its sniffed type, so the
// writer's tools recognize an image without a client-chosen name.
func discussionExtension(mediaType domain.TaskAttachmentMediaType) string {
	switch mediaType {
	case domain.TaskAttachmentMediaPNG:
		return "png"
	case domain.TaskAttachmentMediaJPEG:
		return "jpg"
	case domain.TaskAttachmentMediaGIF:
		return "gif"
	case domain.TaskAttachmentMediaWebP:
		return "webp"
	case domain.TaskAttachmentMediaOctetStream:
		return "bin"
	}
	return "bin"
}

// imageInputArtifactType is the Phase 1 artifact vocabulary already used for
// agent-produced image inputs. Other artifact types are prior artifacts.
const imageInputArtifactType = domain.ArtifactKindImage

func (e *Engine) stageInputSnapshot(
	ctx context.Context, binding invocationBinding, inputDigest, promptPackageDigest domain.Digest,
	isSpecification, wardWriter bool,
) (domain.StageInputSnapshot, error) {
	return e.stageInputSnapshotWithArtifacts(
		ctx, binding, inputDigest, promptPackageDigest, isSpecification, wardWriter, nil)
}

// stageInputSnapshotWithArtifacts freezes one start's inputs. wardWriter says
// the stage runs a Ward writer (specifier, implementer, or remediator), the
// only stages that receive operator input files: the task's attachments and
// the attachments on user-authored discussion messages.
func (e *Engine) stageInputSnapshotWithArtifacts(
	ctx context.Context, binding invocationBinding, inputDigest, promptPackageDigest domain.Digest,
	isSpecification, wardWriter bool, prospective map[domain.ArtifactID]domain.Artifact,
) (domain.StageInputSnapshot, error) {
	vendorInstructions, vendorBody, err := snapshotVendorInstructions(
		ctx, e.admission.environment.VendorInstructions,
	)
	if err != nil {
		return domain.StageInputSnapshot{}, err
	}
	if isSpecification {
		separator := ""
		if len(vendorBody) > 0 && vendorBody[len(vendorBody)-1] != '\n' {
			separator = "\n"
		}
		vendorBody = append(vendorBody, separator+"\n"+specificationSystemContract...)
		if int64(len(vendorBody)) > domain.MaxVendorInstructionBytes {
			return domain.StageInputSnapshot{}, fmt.Errorf(
				"%w: specification vendor instructions exceed %d bytes",
				ErrSpecificationInputUndeliverable, domain.MaxVendorInstructionBytes)
		}
		digest := domain.Digest(contentaddr.Sum(vendorBody))
		vendorInstructions.Digest = &digest
	}
	priorArtifacts := make([]domain.Digest, 0, len(binding.invocation.InputIDs))
	priorArtifactRecords := make([]domain.Artifact, 0, len(binding.invocation.InputIDs))
	imageInputs := make([]domain.Digest, 0, len(binding.invocation.InputIDs))
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		for index, id := range binding.invocation.InputIDs {
			artifact, ok := prospective[id]
			if !ok {
				var err error
				artifact, err = tx.GetArtifact(ctx, id)
				if err != nil {
					return fmt.Errorf("resolve input artifact %q: %w", id, err)
				}
			}
			if artifact.Type == imageInputArtifactType {
				imageInputs = append(imageInputs, artifact.Digest)
				continue
			}
			// The primary specification already has its own prompt role. An
			// invocation commonly names that artifact in InputIDs as part of its
			// immutable input binding; repeating it as a prior artifact changes
			// provider semantics and consumes the prompt budget twice.
			if index == 0 && artifact.Digest == binding.run.SpecDigest {
				continue
			}
			priorArtifacts = append(priorArtifacts, artifact.Digest)
			priorArtifactRecords = append(priorArtifactRecords, artifact)
		}
		return nil
	}); err != nil {
		return domain.StageInputSnapshot{}, err
	}
	if isSpecification && len(priorArtifactRecords) > 0 {
		priorArtifacts = make([]domain.Digest, 0, len(priorArtifactRecords))
		for _, artifact := range priorArtifactRecords {
			envelope, err := e.encodeSpecificationPriorArtifact(ctx, artifact)
			if err != nil {
				return domain.StageInputSnapshot{}, err
			}
			digest := domain.Digest(contentaddr.Sum(envelope))
			if err := e.signet.PutStageInput(ctx, digest, envelope); err != nil {
				return domain.StageInputSnapshot{}, fmt.Errorf(
					"store specification prior artifact envelope %s: %w", digest, err)
			}
			priorArtifacts = append(priorArtifacts, digest)
		}
	}
	var conversationDigest *domain.Digest
	var conversationBody []byte
	if binding.invocation.ConversationID != nil {
		if binding.conversation.ID != *binding.invocation.ConversationID {
			return domain.StageInputSnapshot{}, fmt.Errorf(
				"conversation %q, invocation binds %q: %w",
				binding.conversation.ID, *binding.invocation.ConversationID,
				domain.ErrParentKeyMismatch)
		}
		digest, body, err := binding.conversation.PrefixContent(
			binding.invocation.ThroughSequence)
		if err != nil {
			return domain.StageInputSnapshot{}, err
		}
		conversationDigest, conversationBody = &digest, body
	}
	var attachments []domain.StageInputAttachment
	if wardWriter {
		attachments, err = e.operatorInputFiles(ctx, binding)
		if err != nil {
			return domain.StageInputSnapshot{}, err
		}
	}
	snapshot, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:          inputDigest,
		SpecificationDigest:  binding.run.SpecDigest,
		PromptPackageDigest:  promptPackageDigest,
		PolicyDigest:         binding.run.PolicyDigest,
		VendorInstructions:   &vendorInstructions,
		ConversationDigest:   conversationDigest,
		PriorArtifactDigests: priorArtifacts,
		ImageInputDigests:    imageInputs,
		Attachments:          attachments,
	})
	if err != nil {
		if len(attachments) > 0 && operatorInputRefusal(err) {
			return domain.StageInputSnapshot{}, fmt.Errorf("%w: %w", errOperatorInputsUndeliverable, err)
		}
		return domain.StageInputSnapshot{}, err
	}
	if vendorInstructions.Digest != nil {
		if err := e.signet.PutStageInput(ctx, *vendorInstructions.Digest, vendorBody); err != nil {
			return domain.StageInputSnapshot{}, fmt.Errorf(
				"store vendor instructions %s: %w", *vendorInstructions.Digest, err)
		}
	}
	if conversationDigest != nil {
		if err := e.signet.PutStageInput(ctx, *conversationDigest, conversationBody); err != nil {
			return domain.StageInputSnapshot{}, fmt.Errorf(
				"store conversation prefix %s: %w", *conversationDigest, err)
		}
	}
	return snapshot, nil
}

// handoffConflictAdmission returns the base a remediation under a handoff
// conflict's authority is admitted at, and false for every other invocation.
// The commit is the tip the authority sealed, read through the authority's
// gate, which proved it against the predecessor's sealed handoff check; the
// request's own base is never the source.
//
// A remediation under a hand_back authority is admitted at that authority's
// base too (issue #3160): the adopted head's merge base with the target, which
// the cycle proved reachable from the target branch, with the head descending
// from it, before its review routed a finding to a fix. The repository coordinates are the
// run's production admission's, the ones the handoff audited, so the caller
// refuses a derived base of another repository or branch.
//
// A remediation under a check_failure authority (issue #3598) is admitted at
// that authority's base, the one the cycle's clean review used, which its
// input names as the exact base.
func handoffConflictAdmission(
	ctx context.Context, st *store.Store, runID domain.RunID, invocationID domain.InvocationID,
) (domain.BaseRevision, bool, error) {
	if _, ok := remediationRoundForInvocation(runID, invocationID); !ok {
		return domain.BaseRevision{}, false, nil
	}
	var (
		base     domain.BaseRevision
		conflict bool
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(invocationID))
		// The dispatch lane admits a remediation only from its intent, so one
		// without an intent is under no handoff conflict authority.
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		request, err := decodeRemediationRequest(entry)
		if err != nil || request.SuccessorPublicationID == "" {
			return err
		}
		successor, err := tx.GetPublicationSuccessor(ctx, runID, request.SuccessorPublicationID)
		if err != nil || (!successor.RemediatesHandoffConflict() && !successor.HandsBack() &&
			!successor.ReworksCheckFailure()) {
			return err
		}
		if !successor.AllowsRemediation(domain.RemediationInvocationIntent(request)) {
			return domain.ErrParentKeyMismatch
		}
		production, err := tx.GetExecutionAdmissionRecord(ctx, productionInvocationID(runID))
		if err != nil {
			return err
		}
		base = production.Base
		base.BaseSHA = successor.Reentry.BaseSHA
		conflict = true
		return nil
	})
	return base, conflict, err
}

// handoffConflictTipAdmission returns the base an operator-feedback
// invocation or a remediation not under a handoff conflict's authority is
// admitted at when its candidate was written on a tip such an authority
// sealed, and false for every other invocation (issue #2699). The commit is
// the one the invocation's request names: for feedback, the returned
// published candidate's base, read through FeedbackPublicationParent's
// retry and answer ancestry; for a remediation, its request's base. The
// request only selects the tip. What admits it is a handoff_conflict
// authority in the run's successor chain that names that same tip, read
// through the store's gate (PublicationSuccessorChain), which re-proves each
// authority against its sealed handoff check. A request naming any other
// commit keeps the derived base. The repository coordinates are the run's
// production admission's, as for handoffConflictAdmission. A hand_back
// authority in the chain admits its base the same way (issue #3160).
//
// Every attempt derives the same base: the request is immutable, and a
// candidate is written on a sealed tip only after the authority naming it
// sealed, so the chain already holds that authority when the request is
// written and keeps it.
func handoffConflictTipAdmission(
	ctx context.Context, st *store.Store, runID domain.RunID, stage domain.Stage, invocationID domain.InvocationID,
) (domain.BaseRevision, bool, error) {
	_, remediation := remediationRoundForInvocation(runID, invocationID)
	// The stage, not the prefix alone, makes an operator-feedback writer: a
	// specification discussion's ID can carry the same prefix.
	feedback := domain.HasOperatorFeedbackInvocationPrefix(invocationID) &&
		stage.ID == operatorFeedbackStageID(invocationID) && stage.Name == productionStageName
	if !remediation && !feedback {
		return domain.BaseRevision{}, false, nil
	}
	var (
		base  domain.BaseRevision
		atTip bool
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var requested string
		if feedback {
			// As for a remediation below, a feedback without an intent names
			// no candidate.
			if _, err := tx.GetOutbox(ctx, string(invocationID)); errors.Is(err, store.ErrNotFound) {
				return nil
			} else if err != nil {
				return err
			}
			returned, _, found, err := tx.FeedbackPublicationParent(ctx, invocationID)
			// A question answered before publication returns no candidate.
			if err != nil || !found {
				return err
			}
			if returned.RunID != runID {
				return domain.ErrParentKeyMismatch
			}
			requested = returned.BaseSHA
		} else {
			entry, err := tx.GetOutbox(ctx, string(invocationID))
			// The dispatch lane admits a remediation only from its intent,
			// so, as in handoffConflictAdmission, one without an intent
			// names no candidate.
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			request, err := decodeRemediationRequest(entry)
			if err != nil {
				return err
			}
			requested = request.BaseSHA
		}
		if requested == "" {
			return nil
		}
		chain, err := tx.PublicationSuccessorChain(ctx, runID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(chain, func(s domain.PublicationSuccessor) bool {
			return (s.RemediatesHandoffConflict() || s.HandsBack() || s.ReworksCheckFailure()) &&
				s.Reentry.BaseSHA == requested
		}) {
			return nil
		}
		production, err := tx.GetExecutionAdmissionRecord(ctx, productionInvocationID(runID))
		if err != nil {
			return err
		}
		base = production.Base
		base.BaseSHA = requested
		atTip = true
		return nil
	})
	return base, atTip, err
}

// admissionSettingsRevisions is the settings revisions an admission records:
// nil when both are 0, for a composition from a settings file or flags.
// Any other pair must be whole; a half-set one names settings no store ever
// held together and refuses the admission.
func admissionSettingsRevisions(instance, project int) (*domain.SettingsRevisions, error) {
	if instance == 0 && project == 0 {
		return nil, nil
	}
	revisions := domain.SettingsRevisions{Instance: instance, Project: project}
	if err := revisions.Validate(); err != nil {
		return nil, err
	}
	return &revisions, nil
}
