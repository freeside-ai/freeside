package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrProductionInputUndeliverable = errors.New("production input cannot be delivered")

var errOperatorInputsUndeliverable = errors.New("operator input files cannot be delivered")

func operatorInputRefusal(err error) bool {
	return errors.Is(err, domain.ErrTaskAttachmentTooLarge) ||
		errors.Is(err, domain.ErrTaskAttachmentsTooLarge) ||
		errors.Is(err, domain.ErrTooManyTaskAttachments) ||
		errors.Is(err, domain.ErrInvalidTaskAttachmentName) ||
		errors.Is(err, domain.ErrTaskAttachmentNameConflict)
}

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

type AdmissionEnvironment struct {
	OperatingMode             domain.OperatingMode
	CredentialMode            domain.CredentialMode
	EgressProfile             domain.EgressProfile
	EnforceableEgressProfiles []domain.EgressProfile
	ImageRef                  domain.ImageRef
	PromptPackageDigest       domain.Digest
	ReviewConfigurationDigest domain.Digest
	VendorInstructions        VendorInstructionConfig
	VendorInstructionsFor     map[domain.AgentVendor]VendorInstructionConfig
	Base                      domain.BaseRevision
	Workspace                 string
	AuthIdentityID            *domain.AuthIdentityID
	Agents                    *AgentSelection
	BackupEncryptionWaiver    *domain.BackupEncryptionWaiver
	InstanceSettingsRevision  int
}

func (e AdmissionEnvironment) clone() AdmissionEnvironment {
	e.EnforceableEgressProfiles = slices.Clone(e.EnforceableEgressProfiles)
	if e.AuthIdentityID != nil {
		identity := *e.AuthIdentityID
		e.AuthIdentityID = &identity
	}
	if e.VendorInstructionsFor != nil {
		cloned := make(map[domain.AgentVendor]VendorInstructionConfig, len(e.VendorInstructionsFor))
		for vendor, cfg := range e.VendorInstructionsFor {
			cfg.ForbiddenHostPaths = slices.Clone(cfg.ForbiddenHostPaths)
			cloned[vendor] = cfg
		}
		e.VendorInstructionsFor = cloned
	}
	if e.Agents != nil {
		agents := *e.Agents
		agents.EffectiveEgress = slices.Clone(agents.EffectiveEgress)
		if agents.VendorEffectiveEgress != nil {
			byVendor := make(map[domain.AgentVendor][]string, len(agents.VendorEffectiveEgress))
			for vendor, endpoints := range agents.VendorEffectiveEgress {
				byVendor[vendor] = slices.Clone(endpoints)
			}
			agents.VendorEffectiveEgress = byVendor
		}
		e.Agents = &agents
	}
	if e.BackupEncryptionWaiver != nil {
		waiver := *e.BackupEncryptionWaiver
		e.BackupEncryptionWaiver = &waiver
	}
	return e
}

func waivedPostureItemID(invocationID domain.InvocationID) domain.ItemID {
	return domain.ItemID("system-health-backup-waiver-" + string(invocationID))
}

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

type admitter struct {
	backend                    exec.RunnerBackend
	backendConfigurationDigest domain.Digest
	floor                      []exec.Capability
	environment                AdmissionEnvironment
	now                        func() time.Time
	cordons                    map[domain.ExecutionHostID]hostCordon
	hostConfiguration          HostConfiguration
	namedHosts                 []domain.ExecutionHostID
}

type hostCordon struct {
	backend             exec.ConfigurationBoundBackend
	configurationDigest domain.Digest
}

var ErrCordonNotConformant = errors.New(
	"the writer class has no current proof on its host")

var ErrWriterClassChanged = errors.New(
	"the class of the run's cordoned writers has changed since its first cordoned writer admission")

const writerClassChangedPrefix = "writer-class-changed-"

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

type HostConfiguration func(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest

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

func (a *admitter) runningConfigurationDigest(
	host domain.ExecutionHostID, class string, image *domain.ImageRef,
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
		if image == nil {
			return ""
		}
		digest, _, _ := bound.ConformanceFor(string(*image))
		return digest
	}
	return a.backendConfigurationDigest
}

func (a *admitter) configurationOn(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest {
	if a.hostConfiguration == nil {
		return ""
	}
	return a.hostConfiguration(host, class)
}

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

type taskModeAnswer struct {
	mode            domain.ExecutionMode
	movedToCordoned bool
}

func (e *Engine) taskMode(ctx context.Context, run domain.Run, project ProjectAuthority) (taskModeAnswer, error) {
	var answer taskModeAnswer
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		answer, err = readTaskMode(ctx, tx, run, project)
		return err
	})
	return answer, err
}

func readTaskMode(
	ctx context.Context, tx *store.ReadTx, run domain.Run, project ProjectAuthority,
) (taskModeAnswer, error) {
	var (
		setting    *domain.TaskExecutionMode
		admissions []domain.ExecutionAdmission
		err        error
	)
	if run.TaskID == "" {
		admissions, err = tx.ListRunExecutionAdmissionRecords(ctx, run.ID)
	} else if setting, err = tx.TaskExecutionMode(ctx, run.TaskID); err == nil {
		admissions, err = tx.ListTaskExecutionAdmissionRecords(ctx, run.TaskID)
	}
	if err != nil {
		return taskModeAnswer{}, fmt.Errorf("read run %s execution mode: %w", run.ID, err)
	}
	hasImage := project.RecipeBinding == nil
	mode, err := domain.ResolveExecutionMode(project.ExecutionMode, setting, hasImage)
	if err != nil {
		return taskModeAnswer{}, err
	}
	if mode != domain.ExecutionModeWard && slices.ContainsFunc(admissions, admittedInWardMode) {
		if !hasImage {
			return taskModeAnswer{}, fmt.Errorf("run %s: an earlier admission put its task in execution mode %q: %w",
				run.ID, domain.ExecutionModeWard, domain.ErrWardModeWithoutProjectImage)
		}
		mode = domain.ExecutionModeWard
	}
	moved := project.MovedToCordoned && !slices.ContainsFunc(admissions, func(admission domain.ExecutionAdmission) bool {
		return startedUnderTheMix(admission, project.MovedAt)
	})
	return taskModeAnswer{mode: mode, movedToCordoned: moved}, nil
}

func startedUnderTheMix(admission domain.ExecutionAdmission, movedAt time.Time) bool {
	if admission.AdmittedAt.Before(movedAt) {
		return true
	}
	role, ok := wardInvocationRole(admission.RunID, admission.InvocationID)
	return ok && role == domain.RoleSpecifier && !admittedInWardMode(admission) &&
		!domain.RunnerBackendClass(admission.Backend).RunsUnderCordon()
}

func (a taskModeAnswer) cordonsTheSpecifier() bool {
	return a.mode == domain.ExecutionModeCordoned && a.movedToCordoned
}

func admittedInWardMode(admission domain.ExecutionAdmission) bool {
	if admission.ExecutionMode != "" {
		return admission.ExecutionMode == domain.ExecutionModeWard
	}
	role, ok := wardInvocationRole(admission.RunID, admission.InvocationID)
	writer := ok && (role == domain.RoleImplementer || role == domain.RoleRemediator)
	return writer && !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon()
}

func (e *Engine) writerClass(
	ctx context.Context, run domain.Run, project ProjectAuthority, mode domain.ExecutionMode,
) (domain.RunnerBackendClass, error) {
	class := mode.WriterBackend()
	if class != domain.BackendCordonedHostProcess {
		return class, nil
	}
	if uncordoned, ok := domain.UncordonedClass(project.Simulator, project.DesktopControl); ok {
		class = uncordoned
	}
	var admissions []domain.ExecutionAdmission
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admissions, err = tx.ListRunExecutionAdmissionRecords(ctx, run.ID)
		return err
	}); err != nil {
		return "", fmt.Errorf("read run %s cordoned writer class: %w", run.ID, err)
	}
	writerStages := make(map[domain.StageID]bool, len(run.Stages))
	for _, stage := range run.Stages {
		writerStages[stage.ID] = stage.Name == productionStageName
	}
	for _, admission := range admissions {
		pinned := domain.RunnerBackendClass(admission.Backend)
		if !writerStages[admission.StageID] || !pinned.RunsUnderCordon() {
			continue
		}
		if pinned == class {
			return class, nil
		}
		if err := recordProductionQuarantine(ctx, e.store, e.signet, writerClassChangedPrefix,
			run.ID, run.ProjectID, writerClassChangedReason(pinned, class),
		); err != nil {
			return "", err
		}
		return "", fmt.Errorf("run %s cordoned writers run on %s, its project's settings now give %s: %w",
			run.ID, pinned, class, errors.Join(ErrWriterClassChanged, domain.ErrAdmissionConfigurationMismatch))
	}
	return class, nil
}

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

func cordonedManifestReason(manifest domain.Digest) string {
	return fmt.Sprintf("This run retries with capability manifest %s, which only a warded writer honored, "+
		"and the ward is retired. Its writer attempt waits under backend_not_conformant and can't start. "+
		"Stop the task, then submit the work again without that retry.", manifest)
}

func writerClassChangedReason(pinned, resolved domain.RunnerBackendClass) string {
	return fmt.Sprintf("This run's cordoned writers run on %s, but the project's simulator and desktop_control "+
		"settings now give %s. A run keeps one class for its cordoned writers, so its next writer attempt waits "+
		"under backend_not_conformant. %s to let it continue, or stop the task.",
		pinned, resolved, writerClassRemedy(pinned))
}

func writerClassRemedy(class domain.RunnerBackendClass) string {
	simulator, desktop := "off", "off"
	if class.NeedsSimulator() {
		simulator = "on"
	}
	if class.NeedsDesktopControl() {
		desktop = "on"
	}
	return fmt.Sprintf("Set the project's simulator setting %s and its desktop_control setting %s", simulator, desktop)
}

func WithAdmission(backend exec.RunnerBackend, floor []exec.Capability, env AdmissionEnvironment, now func() time.Time) Option {
	return func(e *Engine) error {
		if backend == nil {
			return errors.New("with admission: nil runner backend")
		}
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
		for vendor, cfg := range env.VendorInstructionsFor {
			if cfg.Vendor != vendor {
				return fmt.Errorf("with admission: vendor instruction config for %q declares vendor %q", vendor, cfg.Vendor)
			}
			if err := cfg.validate(); err != nil {
				return fmt.Errorf("with admission: vendor %s: %w", vendor, err)
			}
		}
		if env.Agents != nil {
			if err := env.Agents.validate(); err != nil {
				return fmt.Errorf("with admission: %w", err)
			}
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
				return fmt.Errorf(
					"with admission: enforceable egress profile %q is a host profile the ward cannot enforce", profile)
			}
		}
		if len(env.EnforceableEgressProfiles) != 0 {
			if _, ok := seenEgress[env.EgressProfile]; !ok {
				return fmt.Errorf("with admission: default egress profile %q is not enforceable", env.EgressProfile)
			}
		}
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

type AdmissionDerivation func(
	ctx context.Context, invocationID domain.InvocationID, project ProjectAuthority,
) (workspace string, base domain.BaseRevision, err error)

func WithAdmissionDerivation(derive AdmissionDerivation) Option {
	return func(e *Engine) error {
		if derive == nil {
			return errors.New("with admission derivation: nil derivation")
		}
		e.derive = derive
		return nil
	}
}

type ImageSelection func(
	ctx context.Context, invocationID domain.InvocationID, base domain.BaseRevision,
	repair *domain.ImageUpkeepRefusal,
) (domain.ImageRef, error)

func WithAdmissionImageSelection(selectImage ImageSelection) Option {
	return func(e *Engine) error {
		if selectImage == nil {
			return errors.New("with admission image selection: nil selection")
		}
		e.selectImage = selectImage
		return nil
	}
}

var ErrImageNotProved = errors.New("the runner backend holds no published proof of the selected image")

var ErrBaseInputsPending = errors.New("the run's base is being fetched")

var ErrEgressProfileNotEnforceable = errors.New("egress profile is not enforceable by this composition")

var ErrEgressPolicyRefused = errors.New("run policy egress request is refused")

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

var errRunBaseRecorded = errors.New("run recorded another base since this admission read it")

func (e *Engine) admitAttemptIn(
	ctx context.Context, env AdmissionEnvironment, project ProjectAuthority, binding invocationBinding,
	stage domain.Stage, invocationID domain.InvocationID,
) (store.AdmissionOffers, bool, error) {
	answer, err := e.taskMode(ctx, binding.run, project)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID,
			nameWardRetirement(err, e.simulatesWard))
	}
	cordoned, daemonHostOnly := false, false
	var class domain.RunnerBackendClass
	role, hasRole := wardRole(binding.run, stage, invocationID)
	if hasRole && role == domain.RoleSpecifier && answer.cordonsTheSpecifier() {
		class, cordoned, daemonHostOnly = domain.BackendCordonedHostProcess, true, true
	} else if hasRole && (role == domain.RoleImplementer || role == domain.RoleRemediator) {
		class, err = e.writerClass(ctx, binding.run, project, answer.mode)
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
	if err := refuseRetiredClass(class, e.simulatesWard); err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
	}
	withoutImage := domain.LaunchesWithoutImage(class, project.RecipeBinding)
	var repair *domain.ImageUpkeepRefusal
	if e.selectImage != nil {
		var err error
		repair, err = readRepairTaskRefusal(ctx, e.store, binding.run)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf(
				"admit invocation %q: read repair refusal: %w", invocationID, err)
		}
	}
	var imageRef *domain.ImageRef
	if !withoutImage {
		if e.selectImage != nil {
			image, err := e.selectImage(ctx, invocationID, env.Base, repair)
			if err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf(
					"admit invocation %q: select image: %w", invocationID, err)
			}
			env.ImageRef = image
		}
		imageRef = &env.ImageRef
	}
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
			if daemonHostOnly && host != domain.DaemonHostID {
				continue
			}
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
		if !daemonHostOnly {
			named, err := e.admission.namedCordonOffers(ctx, e.store, env.OperatingMode, floor, closed)
			if err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
			}
			hosts = append(hosts, named...)
		}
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
		if role != domain.RoleSpecifier {
			if err := e.refuseCordonedManifest(ctx, binding.run); err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
			}
		}
		env.EgressProfile = domain.EgressHostOpen
	} else if stage.Name == productionStageName {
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
	var admittedAt time.Time
	if env.Agents != nil {
		role, ok := wardRole(binding.run, stage, invocationID)
		if !ok {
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
		if role == domain.RoleSpecifier {
			if err := e.triageSpecifier(ctx, *env.Agents, binding.run.ID, e.admission.now); err != nil {
				return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: triage: %w", invocationID, err)
			}
		}
		admittedAt = e.admission.now()
		if err := env.Agents.routeBeforeAdmission(ctx, e.store, binding.run.ID, role, admittedAt); err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		launchClass := class
		if launchClass == "" {
			launchClass = domain.BackendFreshVMReadOnlyVolumeHandoff
		}
		hosts, closed, err = signedInHosts(hosts, closed, func(host domain.ExecutionHostID) (agentAdmission, error) {
			return resolveAgentAdmissionOn(ctx, e.store, *env.Agents, binding.run.ID, role,
				launchClass, promptPackageDigest, admittedAt, host)
		})
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
	} else {
		admittedAt = e.admission.now()
	}
	var (
		admittedVendor domain.AgentVendor
		extraForbidden []string
	)
	if len(hosts) > 0 && hosts[0].agent != nil {
		admittedVendor = hosts[0].agent.adapter.Vendor
		if admittedVendor == domain.AgentVendorCodex &&
			filepath.IsAbs(hosts[0].agent.generation.AuthStoreVolume) {
			extraForbidden = append(extraForbidden, hosts[0].agent.generation.AuthStoreVolume)
		}
	}
	stageInputs, err := e.stageInputSnapshotForVendor(
		ctx, binding, inputDigest, promptPackageDigest, isSpecification, hasRole, admittedVendor, extraForbidden...,
	)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf(
			"admit invocation %q stage inputs: %w", invocationID,
			undeliverableWriterInputs(binding.run, stage, invocationID, err))
	}
	settings, err := admissionSettingsRevisions(env.InstanceSettingsRevision, project.SettingsRevision)
	if err != nil {
		return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
	}
	offers := store.AdmissionOffers{Closed: closed}
	for _, host := range hosts {
		identity, credentialMode := env.AuthIdentityID, env.CredentialMode
		var agentBinding *domain.AdmissionAgentBinding
		if agent := host.agent; agent != nil {
			identity, credentialMode = &agent.enrollment.AuthIdentityID, agent.enrollment.CredentialMode
			agentBinding = &agent.binding
		}
		admission, err := e.buildAdmission(ctx, domain.ExecutionAdmissionInput{
			InvocationID:               invocationID,
			RunID:                      binding.run.ID,
			StageID:                    stage.ID,
			AttemptID:                  attemptIDFor(invocationID),
			Backend:                    host.snapshot.Backend,
			Capabilities:               host.snapshot.Declared.Snapshot(),
			BackendConfigurationDigest: host.configurationDigest,
			OperatingMode:              env.OperatingMode,
			CredentialMode:             credentialMode,
			EgressProfile:              env.EgressProfile,
			CapabilityManifestDigest:   capabilityManifestDigest,
			ImageRef:                   imageRef,
			SpecDigest:                 binding.run.SpecDigest,
			PolicyDigest:               binding.run.PolicyDigest,
			InputDigest:                inputDigest,
			StageInputs:                &stageInputs,
			Base:                       env.Base,
			Workspace:                  env.Workspace,
			AuthIdentityID:             identity,
			TrustProfileDigest:         profileDigest,
			BackupEncryptionWaiver:     env.BackupEncryptionWaiver,
			AgentBinding:               agentBinding,
			WorkspaceHydration:         hydration,
			SettingsRevisions:          settings,
			RecipeBinding:              project.RecipeBinding,
			ExecutionMode:              answer.mode,
			ExecutionHostID:            host.host,
			AdmittedAt:                 admittedAt,
		}, host.agent, isProduction)
		if err != nil {
			return store.AdmissionOffers{}, false, fmt.Errorf("admit invocation %q: %w", invocationID, err)
		}
		offers.Admissions = append(offers.Admissions, admission)
	}
	return offers, true, nil
}

type hostAdmission struct {
	host                domain.ExecutionHostID
	snapshot            exec.Admission
	configurationDigest domain.Digest
	agent               *agentAdmission
}

func signedInHosts(
	hosts []hostAdmission, closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition,
	resolve func(domain.ExecutionHostID) (agentAdmission, error),
) ([]hostAdmission, map[domain.ExecutionHostID][]domain.ExecutionHostCondition, error) {
	var signedIn []hostAdmission
	var hostRefusal error
	closedBy := make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition, len(hosts)+len(closed))
	for _, host := range hosts {
		agent, err := resolve(host.host)
		if errors.Is(err, domain.ErrNoAntigravitySignIn) {
			closedBy[host.host] = []domain.ExecutionHostCondition{domain.ExecutionHostNoAntigravitySignIn}
			continue
		}
		if errors.Is(err, errCodexWriterHostRefused) {
			hostRefusal = err
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if agent.launch.Writer && agent.adapter.Vendor == domain.AgentVendorCodex {
			host.agent = &agent
			return []hostAdmission{host}, closed, nil
		}
		if !agent.enrollment.AuthMethod.SignsInPerHost() {
			for i := range hosts {
				hosts[i].agent = &agent
			}
			return hosts, closed, nil
		}
		host.agent = &agent
		signedIn = append(signedIn, host)
	}
	if hostRefusal != nil && len(signedIn) == 0 {
		if conditions, ok := closed[domain.DaemonHostID]; ok {
			hold := domain.CordonedLaunchHold{
				Hosts: []domain.CordonedLaunchHost{{HostID: domain.DaemonHostID, Conditions: slices.Clone(conditions)}},
			}
			return nil, nil, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold})
		}
		return nil, nil, hostRefusal
	}
	for host, conditions := range closed {
		if _, err := resolve(host); errors.Is(err, domain.ErrNoAntigravitySignIn) {
			closedBy[host] = append(slices.Clone(conditions), domain.ExecutionHostNoAntigravitySignIn)
		} else if errors.Is(err, errCodexWriterHostRefused) {
			if hostRefusal == nil {
				hostRefusal = err
			}
		} else if err != nil {
			return nil, nil, err
		} else {
			closedBy[host] = slices.Clone(conditions)
		}
	}
	if len(signedIn) > 0 {
		return signedIn, closedBy, nil
	}
	if len(closedBy) == 0 && hostRefusal != nil {
		return nil, nil, hostRefusal
	}
	var hold domain.CordonedLaunchHold
	for _, host := range slices.Sorted(maps.Keys(closedBy)) {
		hold.Hosts = append(hold.Hosts, domain.CordonedLaunchHost{HostID: host, Conditions: closedBy[host]})
	}
	return nil, nil, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold})
}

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

func (e *Engine) operatorInputFiles(
	ctx context.Context, binding invocationBinding,
) ([]domain.StageInputAttachment, error) {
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

const imageInputArtifactType = domain.ArtifactKindImage

func (e AdmissionEnvironment) vendorInstructionsFor(vendor domain.AgentVendor) (VendorInstructionConfig, error) {
	if vendor == "" {
		return e.VendorInstructions, nil
	}
	if cfg, ok := e.VendorInstructionsFor[vendor]; ok {
		return cfg, nil
	}
	if e.VendorInstructions.Vendor == vendor {
		return e.VendorInstructions, nil
	}
	return VendorInstructionConfig{}, fmt.Errorf("no vendor instruction configuration for %s", vendor)
}

func (e *Engine) stageInputSnapshotForVendor(
	ctx context.Context, binding invocationBinding, inputDigest, promptPackageDigest domain.Digest,
	isSpecification, wardWriter bool, vendor domain.AgentVendor, extraForbidden ...string,
) (domain.StageInputSnapshot, error) {
	return e.stageInputSnapshotWithArtifactsForVendor(
		ctx, binding, inputDigest, promptPackageDigest, isSpecification, wardWriter, nil, vendor, extraForbidden...)
}

func (e *Engine) stageInputSnapshotWithArtifacts(
	ctx context.Context, binding invocationBinding, inputDigest, promptPackageDigest domain.Digest,
	isSpecification, wardWriter bool, prospective map[domain.ArtifactID]domain.Artifact,
) (domain.StageInputSnapshot, error) {
	return e.stageInputSnapshotWithArtifactsForVendor(
		ctx, binding, inputDigest, promptPackageDigest, isSpecification, wardWriter, prospective, "")
}

func (e *Engine) stageInputSnapshotWithArtifactsForVendor(
	ctx context.Context, binding invocationBinding, inputDigest, promptPackageDigest domain.Digest,
	isSpecification, wardWriter bool, prospective map[domain.ArtifactID]domain.Artifact, vendor domain.AgentVendor,
	extraForbidden ...string,
) (domain.StageInputSnapshot, error) {
	instructionConfig, err := e.admission.environment.vendorInstructionsFor(vendor)
	if err != nil {
		return domain.StageInputSnapshot{}, err
	}
	if len(extraForbidden) > 0 {
		instructionConfig.ForbiddenHostPaths = append(slices.Clone(instructionConfig.ForbiddenHostPaths), extraForbidden...)
	}
	vendorInstructions, vendorBody, err := snapshotVendorInstructions(ctx, instructionConfig)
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

func handoffConflictTipAdmission(
	ctx context.Context, st *store.Store, runID domain.RunID, stage domain.Stage, invocationID domain.InvocationID,
) (domain.BaseRevision, bool, error) {
	_, remediation := remediationRoundForInvocation(runID, invocationID)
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
			if _, err := tx.GetOutbox(ctx, string(invocationID)); errors.Is(err, store.ErrNotFound) {
				return nil
			} else if err != nil {
				return err
			}
			returned, _, found, err := tx.FeedbackPublicationParent(ctx, invocationID)
			if err != nil || !found {
				return err
			}
			if returned.RunID != runID {
				return domain.ErrParentKeyMismatch
			}
			requested = returned.BaseSHA
		} else {
			entry, err := tx.GetOutbox(ctx, string(invocationID))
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
