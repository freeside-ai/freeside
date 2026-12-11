package ward

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

var requiredCapabilities = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
}

var ErrHandoffCanceled = errors.New("handoff canceled")

var unattendedCapabilities = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
	exec.CapNetworklessExport,
	exec.CapEnforcedProviderEgress,
}

type HandoffResult struct {
	Admission         exec.Admission
	ExportDir         string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	Workspace         WorkspaceObservation
	Egress            EgressObservation
	AuthStore         AuthStoreObservation
}

type AuthStoreObservation struct {
	Leased         bool
	Shared         bool
	AuthIdentityID domain.AuthIdentityID
	Holder         domain.InvocationID
	Fence          int64
	AcquiredAt     time.Time
	ExpiresAt      time.Time
	PreDigest      string
	PostDigest     string
	PostAttested   bool
	Mutated        bool
}

type EgressObservation struct {
	Profile           domain.EgressProfile
	Network           string
	HostOnly          bool
	ProxyAuthority    string
	Allowlist         []string
	RegistrySetDigest domain.Digest
}

type WorkspaceObservation struct {
	Volume          string
	Seeded          bool
	ObservedBaseSHA string
}

type objectClaim struct {
	attempted   bool
	owned       bool
	fingerprint string
}

type runState struct {
	agentLaunch            launchObservation
	prompt                 objectClaim
	promptSeeder           objectClaim
	promptObserver         objectClaim
	inputs                 objectClaim
	inputsSeeder           objectClaim
	inputsObserver         objectClaim
	ownershipLabel         Label
	workspace              objectClaim
	buildCache             objectClaim
	buildCacheSeeder       objectClaim
	liveRead               objectClaim
	liveReadSeeder         objectClaim
	instructions           objectClaim
	configRoot             objectClaim
	continuity             objectClaim
	sessionScratch         objectClaim
	seeder                 objectClaim
	observer               objectClaim
	instructionSeeder      objectClaim
	instructionObserver    objectClaim
	configRootSeeder       objectClaim
	configRootObserver     objectClaim
	continuityObserver     objectClaim
	scratchObserver        objectClaim
	writerObserver         objectClaim
	credObsPre             objectClaim
	credObsPost            objectClaim
	agent                  objectClaim
	exporter               objectClaim
	network                objectClaim
	proxy                  *connectProxy
	stall                  *stallWatch
	archiveDir             string
	seedTreeDigest         string
	seedSnapshotDir        string
	buildCacheTempDir      string
	buildCacheDir          string
	buildCacheDigest       domain.Digest
	buildCacheSeeded       bool
	instructionSnapshotDir string
	baseArchiveDir         string
	instructionArchiveDir  string
	stateArchiveDir        string
	credArchiveDir         string
	writerArchiveDir       string
	exportDir              string
	succeeded              bool
	lease                  domain.AuthStoreMutationLease
	readHold               domain.AuthStoreReadHold
	sharedWindow           bool
	leaseHeld              bool
	leaseSlot              bool
	leaseIdentity          domain.AuthIdentityID
	leaseHolder            domain.InvocationID
	credPreDigest          string
	preparedState          *HandoffJournalState
	preparedInstructions   *HandoffJournalInstructions
	instructionBundleBody  []byte
	journalOpen            bool
	journalRecoverOnly     bool
	leaveJournalOpen       bool
	writerFailureStatus    *int
	cancellationRequested  bool
	preserveForRecovery    bool
}

func (b *Backend) Handoff(ctx context.Context, hs HandoffSpec) (result *HandoffResult, err error) {
	callerCtx := ctx
	hs = clonePromptSpec(hs)
	hs.Agent.Command = slices.Clone(hs.Agent.Command)
	hs.Agent.Env = slices.Clone(hs.Agent.Env)
	hs.Agent.CredentialMounts = slices.Clone(hs.Agent.CredentialMounts)
	hs.Agent.VendorInstructions.Body = slices.Clone(hs.Agent.VendorInstructions.Body)
	hs.Agent.InstructionPolicy.Boundaries = slices.Clone(
		hs.Agent.InstructionPolicy.Boundaries,
	)
	hs.RegistryHosts = slices.Clone(hs.RegistryHosts)
	if err := hs.validate(); err != nil {
		return nil, err
	}
	if len(hs.Agent.Inputs) > 0 && b.cfg.InputBlobs == nil {
		return nil, fmt.Errorf("%w: input files need a configured blob source", ErrInvalidHandoffSpec)
	}
	adm, err := exec.CheckCapabilities(b, requiredCapabilities)
	if err != nil {
		return nil, err
	}
	names := namesFor(hs.RunID)
	ownershipLabel, err := newOwnershipLabel()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, b.cfg.HandoffTimeout,
		fmt.Errorf("handoff passed its HandoffTimeout of %s: %w", b.cfg.HandoffTimeout, context.DeadlineExceeded))
	defer cancel()
	st := &runState{ownershipLabel: ownershipLabel}
	defer func() {
		observed := st.agentLaunch
		observed.memoryLimitKill = observed.memoryLimitKill || errors.Is(err, ErrMemoryLimit)
		recordLaunch(b.cfg.Logger, hs.RunID, hs.Class, hs.Size, err, observed)
	}()
	defer func() {
		var terr error
		if st.journalOpen && callerCtx.Err() != nil {
			jctx, jcancel := context.WithTimeout(
				context.WithoutCancel(ctx), b.cfg.TeardownTimeout,
			)
			if jerr := b.cfg.Journal.MarkCancellationRequested(jctx, hs.RunID); jerr != nil {
				st.leaveJournalOpen = true
				err = errors.Join(err, fmt.Errorf("journal cancellation intent: %w", jerr))
			} else {
				st.cancellationRequested = true
			}
			jcancel()
		}
		if !st.preserveForRecovery {
			terr = b.teardown(ctx, names, st)
		} else {
			b.freeLeaseSlot(st)
		}
		if terr != nil {
			result = nil
			if err == nil {
				err = terr
			} else {
				err = errors.Join(err, terr)
			}
		}
		if st.journalOpen && !st.journalRecoverOnly && !st.leaveJournalOpen && !st.preserveForRecovery {
			jctx, jcancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
			switch {
			case terr == nil && st.cancellationRequested:
				if cerr := b.cfg.Journal.Close(jctx, hs.RunID, HandoffCanceled); cerr != nil {
					err = errors.Join(err, fmt.Errorf("journal close canceled: %w", cerr))
				} else {
					st.journalOpen = false
					err = errors.Join(err, ErrHandoffCanceled)
				}
			case st.succeeded && err == nil:
				if cerr := b.cfg.Journal.Close(jctx, hs.RunID, HandoffCompleted); cerr != nil {
					result = nil
					err = fmt.Errorf("journal close completed: %w", cerr)
				} else {
					st.journalOpen = false
				}
			case terr == nil && st.writerFailureStatus != nil:
				if cerr := b.cfg.Journal.Close(jctx, hs.RunID, HandoffFailed); cerr != nil {
					err = errors.Join(err, fmt.Errorf("journal close failed: %w", cerr))
				} else {
					st.journalOpen = false
				}
			case terr == nil:
				if cerr := b.cfg.Journal.Close(jctx, hs.RunID, HandoffLoss); cerr != nil {
					err = errors.Join(err, fmt.Errorf("journal close loss: %w", cerr))
				} else {
					st.journalOpen = false
				}
			}
			jcancel()
			if !st.journalOpen {
				b.releaseHandoffNamespace(ctx, hs.RunID)
			}
		}
		st.stall.finish()
		if st.archiveDir != "" {
			_ = os.RemoveAll(st.archiveDir)
		}
		if st.baseArchiveDir != "" {
			_ = os.RemoveAll(st.baseArchiveDir)
		}
		if st.credArchiveDir != "" {
			_ = os.RemoveAll(st.credArchiveDir)
		}
		if st.writerArchiveDir != "" {
			_ = os.RemoveAll(st.writerArchiveDir)
		}
		if st.seedSnapshotDir != "" {
			_ = os.RemoveAll(st.seedSnapshotDir)
		}
		if st.buildCacheTempDir != "" {
			_ = os.RemoveAll(st.buildCacheTempDir)
		}
		if st.instructionSnapshotDir != "" {
			_ = os.RemoveAll(st.instructionSnapshotDir)
		}
		if st.instructionArchiveDir != "" {
			_ = os.RemoveAll(st.instructionArchiveDir)
		}
		if st.stateArchiveDir != "" {
			_ = os.RemoveAll(st.stateArchiveDir)
		}
		if st.exportDir != "" && (!st.succeeded || err != nil) {
			_ = os.RemoveAll(st.exportDir)
		}
	}()

	if hs.AuthStoreLease != nil {
		if t := hs.leasedCredentialTarget(); b.cfg.CredProofPath == t ||
			strings.HasPrefix(b.cfg.CredProofPath, t+"/") ||
			strings.HasPrefix(t, b.cfg.CredProofPath+"/") {
			return nil, fmt.Errorf("%w: writable credential target %q overlaps the configured credential proof path",
				ErrInvalidHandoffSpec, t)
		}
		if b.cfg.AuthStoreLeaser == nil {
			return nil, failf(CheckAuthStoreMutationLease,
				"spec claims the auth-store mutation lease for identity %q but no leaser is configured",
				hs.AuthStoreLease.AuthIdentityID)
		}
		boundVolume, verr := b.cfg.AuthStoreLeaser.AuthStoreVolume(
			ctx, hs.AuthStoreLease.AuthIdentityID, hs.AuthStoreLease.Holder)
		if verr != nil {
			return nil, fmt.Errorf("read auth-store volume for identity %q: %w",
				hs.AuthStoreLease.AuthIdentityID, verr)
		}
		if mounted := hs.leasedCredentialVolume(); boundVolume != mounted {
			return nil, failf(CheckAuthStoreMutationLease,
				"identity %q is bound to auth-store volume %q, not credential mount %q",
				hs.AuthStoreLease.AuthIdentityID, boundVolume, mounted)
		}
	}

	preflightAgentSpec := buildAgentSpec(
		b.cfg, hs, names, ownershipLabel, "http://127.0.0.1:1", hs.BuildCache != nil, ownershipLabel.Value,
	)
	if err := validateAgentSpec(
		b.cfg, preflightAgentSpec, names, hs.leasedCredentialTarget(), hs.leasedCredentialWritable(),
		hs.Agent.LaunchState, hs.Agent.PromptFile != nil, len(hs.Agent.Inputs) > 0, hs.BuildCache != nil,
	); err != nil {
		return nil, err
	}
	if err := b.resolveBuildCache(ctx, &hs, st); err != nil {
		return nil, err
	}

	var rec HandoffJournalRecord
	if b.cfg.Journal != nil {
		digest, derr := specDigest(hs)
		if derr != nil {
			return nil, derr
		}
		rec = HandoffJournalRecord{
			RunID:          hs.RunID,
			OwnershipToken: ownershipLabel.Value,
			SpecDigest:     digest,
			OpenedAt:       b.cfg.Now(),
		}
	}
	st.sharedWindow = hs.AuthStoreLease != nil && !hs.leasedCredentialWritable()
	switch {
	case st.sharedWindow && b.cfg.Journal != nil:
		opener, ok := b.cfg.Journal.(ReadHeldHandoffOpener)
		if !ok {
			return nil, failf(CheckAuthStoreMutationLease,
				"journal does not support atomic read-held handoff open")
		}
		if err := b.beginReadHeldHandoff(ctx, opener, rec, *hs.AuthStoreLease, st); err != nil {
			return nil, err
		}
	case st.sharedWindow:
		if err := b.acquireAuthStoreReadHold(ctx, *hs.AuthStoreLease, st); err != nil {
			return nil, err
		}
	case hs.AuthStoreLease != nil && b.cfg.Journal != nil:
		opener, ok := b.cfg.Journal.(LeasedHandoffOpener)
		if !ok {
			return nil, failf(CheckAuthStoreMutationLease,
				"journal does not support atomic leased handoff open")
		}
		if err := b.beginLeasedHandoff(ctx, opener, rec, *hs.AuthStoreLease, st); err != nil {
			return nil, err
		}
	case hs.AuthStoreLease != nil:
		if err := b.acquireAuthStoreLease(ctx, *hs.AuthStoreLease, st); err != nil {
			return nil, err
		}
	case b.cfg.Journal != nil:
		if err := b.cfg.Journal.Begin(ctx, rec); err != nil {
			return nil, fmt.Errorf("journal begin: %w", err)
		}
		st.journalOpen = true
	}

	st.workspace.attempted = true
	volumeLabels := append(runLabels(hs.RunID), ownershipLabel)
	if err := b.rt.CreateVolume(ctx, names.Workspace, hs.WorkspaceSizeMB, slices.Clone(volumeLabels)); err != nil {
		return nil, fmt.Errorf("create workspace volume: %w", err)
	}
	st.workspace.owned = true
	wsView, err := b.rt.InspectVolume(ctx, names.Workspace)
	if err != nil {
		return nil, fmt.Errorf("observe workspace volume identity: %w", err)
	}
	if wsView.Name != names.Workspace {
		return nil, fmt.Errorf("workspace volume observation returned the wrong identity")
	}
	st.workspace.fingerprint, err = ownedFingerprint(wsView.CreationDate, wsView.Labels, wsView.LabelsObserved, ownershipLabel)
	if err != nil {
		return nil, fmt.Errorf("workspace volume %q: %w", names.Workspace, err)
	}
	st.instructions.attempted = true
	instructionLabels := append(runLabels(hs.RunID), ownershipLabel)
	if err := b.rt.CreateVolume(
		ctx, names.Instructions, instructionVolumeSizeMB, slices.Clone(instructionLabels),
	); err != nil {
		return nil, fmt.Errorf("create vendor-instruction volume: %w", err)
	}
	st.instructions.owned = true
	instructionView, err := b.rt.InspectVolume(ctx, names.Instructions)
	if err != nil {
		return nil, fmt.Errorf("observe vendor-instruction volume identity: %w", err)
	}
	if instructionView.Name != names.Instructions {
		return nil, fmt.Errorf("vendor-instruction volume observation returned the wrong identity")
	}
	st.instructions.fingerprint, err = ownedFingerprint(
		instructionView.CreationDate,
		instructionView.Labels,
		instructionView.LabelsObserved,
		ownershipLabel,
	)
	if err != nil {
		return nil, fmt.Errorf("vendor-instruction volume %q: %w", names.Instructions, err)
	}

	if err := b.seedWorkspace(ctx, hs, names, st); err != nil {
		return nil, err
	}
	observedBaseSHA, err := b.observeSeededBase(ctx, hs, names, st)
	if err != nil {
		return nil, err
	}
	if st.journalOpen && observedBaseSHA != "" {
		if err := b.cfg.Journal.MarkSeedObserved(ctx, hs.RunID, observedBaseSHA); err != nil {
			return nil, fmt.Errorf("journal seed observation: %w", err)
		}
	}
	if err := b.seedBuildCache(ctx, hs, names, st); err != nil {
		return nil, err
	}
	if st.buildCacheSeeded && b.cfg.Logger != nil {
		b.cfg.Logger.Info("writer build cache seeded",
			"run", hs.RunID, "build_cache", string(st.buildCacheDigest))
	}
	if err := b.seedVendorInstructions(ctx, hs, names, st); err != nil {
		return nil, err
	}
	if err := b.observeVendorInstructions(ctx, hs, names, st); err != nil {
		return nil, err
	}
	if err := b.prepareLaunchState(ctx, hs, names, st); err != nil {
		return nil, err
	}
	if err := b.seedLiveRead(ctx, hs, names, st); err != nil {
		return nil, err
	}

	if hs.AuthStoreLease != nil {
		st.credPreDigest, err = b.observeCredentialStore(ctx, hs, names.CredObsPre, st, &st.credObsPre)
		if err != nil {
			return nil, err
		}
		if st.journalOpen {
			if err := b.cfg.Journal.MarkCredentialObserved(ctx, hs.RunID, st.credPreDigest); err != nil {
				return nil, fmt.Errorf("journal credential observation: %w", err)
			}
		}
	}

	networkReport, proxyURL, allowlist, err := b.prepareProviderEgress(ctx, hs, names, st)
	if err != nil {
		return nil, err
	}
	registrySetDigest, err := hs.registrySetDigest()
	if err != nil {
		return nil, failw(CheckAgentEgress, err, "digest the declared registry set: %v", err)
	}
	agentSpec := buildAgentSpec(
		b.cfg, hs, names, ownershipLabel, proxyURL, st.buildCacheSeeded, ownershipLabel.Value,
	)
	if err := validateAgentSpec(
		b.cfg, agentSpec, names, hs.leasedCredentialTarget(), hs.leasedCredentialWritable(),
		hs.Agent.LaunchState, hs.Agent.PromptFile != nil, len(hs.Agent.Inputs) > 0, st.buildCacheSeeded,
	); err != nil {
		return nil, err
	}

	st.agent.attempted = true
	if err := b.rt.CreateContainer(ctx, cloneContainerSpec(agentSpec)); err != nil {
		return nil, fmt.Errorf("create agent container from image %s: %w", agentSpec.Image, err)
	}
	st.agent.owned = true
	agentRep, err := b.rt.Inspect(ctx, names.Agent)
	if err != nil {
		return nil, failw(CheckControlPlaneIsolation, err, "inspect agent before execution: %v", err)
	}
	buildCacheVolume := ""
	if st.buildCacheSeeded {
		buildCacheVolume = names.BuildCache
	}
	if err := verifyAgentAllowlist(agentRep, agentSpec, buildCacheVolume); err != nil {
		return nil, err
	}
	currentNetwork, err := b.rt.InspectNetwork(ctx, names.Network)
	if err != nil {
		return nil, failw(CheckAgentEgress, err, "re-inspect provider network before writer execution: %v", err)
	}
	if currentNetwork.Name != networkReport.Name ||
		currentNetwork.Mode != NetworkHostOnly ||
		currentNetwork.IPv4Gateway != networkReport.IPv4Gateway ||
		currentNetwork.IPv4Subnet != networkReport.IPv4Subnet {
		return nil, failf(CheckAgentEgress, "provider network changed before writer execution")
	}
	switch classifyEvidence(
		st.network,
		st.ownershipLabel,
		currentNetwork.CreationDate,
		currentNetwork.Labels,
		currentNetwork.LabelsObserved,
	) {
	case evidenceOurs:
	case evidenceForeign:
		return nil, failf(CheckAgentEgress, "provider network was replaced before writer execution")
	case evidenceUnprovable:
		return nil, failf(CheckAgentEgress, "provider network identity became unprovable before writer execution")
	}
	st.agent.fingerprint, err = ownedFingerprint(agentRep.CreationDate, agentRep.Labels, agentRep.LabelsObserved, ownershipLabel)
	if err != nil {
		return nil, failw(CheckControlPlaneIsolation, err, "agent container %q: %v", names.Agent, err)
	}
	if err := b.verifyPreparedLaunchState(ctx, hs, names, st); err != nil {
		return nil, err
	}
	if st.sharedWindow {
		if err := b.verifyAuthStoreReadHoldLive(ctx, st); err != nil {
			return nil, err
		}
	} else if hs.AuthStoreLease != nil {
		if err := b.verifyAuthStoreLeaseLive(ctx, st); err != nil {
			return nil, err
		}
	}
	st.agentLaunch = launchObservation{bootLogErr: errBootLogNotRead}
	if err := b.rt.StartContainer(ctx, names.Agent); err != nil {
		return nil, fmt.Errorf("start agent container: %w", err)
	}
	unregisterLive := b.live.register(hs.RunID, names.Agent, st.agent, st.ownershipLabel)
	defer unregisterLive()

	st.stall = newStallWatch(ctx, b.cfg, hs, st.proxy.LastProviderByte)
	thrash := newThrashWatch(b.rt, b.cfg, hs, names.Agent)
	err = b.runtimeOps.waitStoppedObserving(
		ctx, names.Agent, st.agent, st.ownershipLabel, b.cfg.WriterStopTimeout,
		func(ctx context.Context) {
			pressure := thrash.poll(ctx)
			st.stall.poll(pressure, thrash.latestCPU())
		},
	)
	unregisterLive()
	if err != nil {
		return nil, failw(CheckWriterTermination, err, "agent: %v", err)
	}
	st.stall.finish()
	st.stall = nil
	st.agentLaunch = b.runtimeOps.memoryLimitKilled(ctx, names.Agent)
	if ended, rate := thrash.endedWriter(); ended {
		st.agentLaunch.memoryLimitKill = true
		st.agentLaunch.thrashReadBytesPerMinute = rate
	}
	if st.agentLaunch.memoryLimitKill && st.journalOpen {
		if err := b.cfg.Journal.MarkWriterMemoryLimitKill(ctx, hs.RunID); err != nil {
			return nil, fmt.Errorf("journal writer memory-limit kill: %w", err)
		}
	}
	if err := b.rt.DeleteContainer(ctx, names.Agent); err != nil {
		return nil, failw(CheckWriterTermination, err, "delete stopped agent: %v", err)
	}
	if err := b.verifyContainerAbsent(ctx, names.Agent, st.agent, st.ownershipLabel, CheckWriterTermination); err != nil {
		return nil, err
	}
	st.agent = objectClaim{}
	if err := st.proxy.Close(); err != nil {
		return nil, failw(CheckAgentEgress, err, "provider proxy failed while the writer ran: %v", err)
	}
	st.proxy = nil
	if hs.Agent.OutcomeMarkerPath != "" {
		status, oerr := b.observeWriterOutcome(ctx, hs, names, st)
		if oerr != nil {
			return nil, st.agentLaunch.nameFailure(hs.Class, hs.Size, oerr)
		}
		if status != 0 {
			return nil, st.agentLaunch.nameFailure(hs.Class, hs.Size, writerFailureError(status))
		}
	}
	if st.journalOpen {
		if err := b.cfg.Journal.MarkWriterComplete(ctx, hs.RunID); err != nil {
			return nil, fmt.Errorf("journal writer completion: %w", err)
		}
	}

	var credPostDigest string
	if hs.AuthStoreLease != nil {
		credPostDigest, err = b.observeCredentialStore(ctx, hs, names.CredObsPost, st, &st.credObsPost)
		if err != nil {
			return nil, err
		}
	}

	out, err := b.runExporter(ctx, hs, names, st)
	if err != nil {
		return nil, err
	}
	if st.journalOpen {
		if err := b.cfg.Journal.MarkExportMaterialized(ctx, hs.RunID, out.Dir); err != nil {
			return nil, fmt.Errorf("journal export location: %w", err)
		}
	}
	st.succeeded = true
	return &HandoffResult{
		Admission:         adm,
		ExportDir:         out.Dir,
		Manifest:          out.Manifest,
		Evidence:          out.Evidence,
		EvidencePresent:   out.EvidencePresent,
		CommitPlanPresent: out.CommitPlanPresent,
		Workspace: WorkspaceObservation{
			Volume:          names.Workspace,
			Seeded:          observedBaseSHA != "",
			ObservedBaseSHA: observedBaseSHA,
		},
		Egress: EgressObservation{
			Profile:           hs.Agent.EgressProfile,
			Network:           networkReport.Name,
			HostOnly:          networkReport.Mode == NetworkHostOnly,
			ProxyAuthority:    mustProxyAddress(proxyURL),
			Allowlist:         allowlist,
			RegistrySetDigest: registrySetDigest,
		},
		AuthStore: authStoreObservation(hs, st, credPostDigest),
	}, nil
}

func authStoreObservation(hs HandoffSpec, st *runState, postDigest string) AuthStoreObservation {
	if hs.AuthStoreLease == nil {
		return AuthStoreObservation{}
	}
	if st.sharedWindow {
		return AuthStoreObservation{
			Leased:         true,
			Shared:         true,
			AuthIdentityID: st.readHold.AuthIdentityID,
			Holder:         st.readHold.Holder,
			AcquiredAt:     st.readHold.AcquiredAt,
			ExpiresAt:      st.readHold.ExpiresAt,
			PreDigest:      st.credPreDigest,
			PostDigest:     postDigest,
			PostAttested:   true,
			Mutated:        st.credPreDigest != postDigest,
		}
	}
	return AuthStoreObservation{
		Leased:         true,
		AuthIdentityID: st.lease.AuthIdentityID,
		Holder:         st.lease.Holder,
		Fence:          st.lease.Fence,
		AcquiredAt:     st.lease.AcquiredAt,
		ExpiresAt:      st.lease.ExpiresAt,
		PreDigest:      st.credPreDigest,
		PostDigest:     postDigest,
		PostAttested:   true,
		Mutated:        st.credPreDigest != postDigest,
	}
}

func (b *Backend) observeCredentialStore(ctx context.Context, hs HandoffSpec, name string, st *runState, claim *objectClaim) (string, error) {
	proof, _, err := b.observeCredentialProof(ctx, hs, name, st, claim, credObserverGate)
	return proof.tree, err
}

func (b *Backend) observeCredentialProof(
	ctx context.Context, hs HandoffSpec, name string, st *runState, claim *objectClaim, observer credObserver,
) (credProof, SetupToken, error) {
	fail := func(err error) (credProof, SetupToken, error) { return credProof{}, SetupToken{}, err }
	if !observer.valid() {
		return fail(failf(CheckAuthStoreMutationLease, "unknown credential observer"))
	}
	spec := buildCredentialObserverSpec(b.cfg, hs, name, st.ownershipLabel)
	switch observer {
	case credObserverGate:
	case credObserverIntegrity:
		spec.Command = credIntegrityObserverCommand(b.cfg, st.ownershipLabel.Value, hs.leasedCredentialTarget())
	case credObserverTokenRead:
		spec.Command = credTokenReadObserverCommand(b.cfg, st.ownershipLabel.Value, hs.leasedCredentialTarget())
	}
	var proof credProof
	var token SetupToken
	err := b.runtimeOps.runHelperRole(ctx, helperRole{
		spec: spec, label: "credential observer container from image " + spec.Image, claim: claim,
		owner: st.ownershipLabel, check: CheckAuthStoreMutationLease, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifyCredentialObserverAllowlist(rep, spec)
		},
		readProof: func(ctx context.Context) ([]byte, error) {
			var err error
			proof, token, err = b.readCredProof(
				ctx,
				hs.RunID,
				name,
				st,
				hs.leasedCredentialManifest(),
				observer,
			)
			return nil, err
		},
	})
	if err != nil {
		return fail(err)
	}
	return proof, token, nil
}

func (b *Backend) readCredProof(
	ctx context.Context,
	runID, id string,
	st *runState,
	manifest CredentialManifestPolicy,
	observer credObserver,
) (proof credProof, token SetupToken, err error) {
	fail := func(err error) (credProof, SetupToken, error) { return credProof{}, SetupToken{}, err }
	dir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+runID+"-cred-")
	if err != nil {
		return fail(failw(CheckAuthStoreMutationLease, err, "create credential proof directory: %v", err))
	}
	st.credArchiveDir = dir
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil && observer == credObserverTokenRead {
			proof, token = credProof{}, SetupToken{}
			err = errors.Join(err, failw(CheckAuthStoreMutationLease, rmErr, "remove credential archive directory: %v", rmErr))
		}
		st.credArchiveDir = ""
	}()
	tarPath := filepath.Join(dir, "observer.tar")
	exportCtx := ctx
	if observer == credObserverTokenRead {
		if err := ctx.Err(); err != nil {
			return fail(failw(CheckAuthStoreMutationLease, err, "export stopped container rootfs: %v", err))
		}
		var cancel context.CancelFunc
		exportCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), credTokenExportTimeout)
		defer cancel()
	}
	if err := b.materializeRootFS(exportCtx, id, tarPath, CheckAuthStoreMutationLease); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(failw(CheckAuthStoreMutationLease, err, "read credential proof: %v", err))
	}
	f, err := os.Open(tarPath) //nolint:gosec // gate-owned path under a fresh temp directory
	if err != nil {
		return fail(failw(CheckAuthStoreMutationLease, err, "open credential proof archive: %v", err))
	}
	defer f.Close() //nolint:errcheck // read-only handle on a temp file removed above
	data, found, err := extractArchiveRegularFile(f, b.cfg.CredProofPath, maxBaseProofBytes)
	if err != nil {
		return fail(failw(CheckAuthStoreMutationLease, err, "read credential proof from observer rootfs: %v", err))
	}
	if !found {
		return fail(failf(CheckAuthStoreMutationLease, "credential observer produced no proof"))
	}
	proof, err = parseCredProof(
		data,
		st.ownershipLabel.Value,
		manifest,
		observer != credObserverGate,
	)
	if err != nil || observer != credObserverTokenRead || proof.tokenDigest == "" {
		return proof, SetupToken{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(failw(CheckAuthStoreMutationLease, err, "reread credential proof archive: %v", err))
	}
	token, err = readCredTokenCopy(f, credTokenCopyPath(b.cfg), proof.tokenDigest)
	if err != nil {
		return fail(err)
	}
	return proof, token, nil
}

func (b *Backend) runExporter(ctx context.Context, hs HandoffSpec, names handoffNames, st *runState) (*exportOutput, error) {
	tarPath, err := b.materializeExport(ctx, hs, names, st)
	if err != nil {
		return nil, err
	}
	return b.verifyExport(ctx, tarPath, st.exportDir)
}

func (b *Backend) materializeExport(ctx context.Context, hs HandoffSpec, names handoffNames, st *runState) (string, error) {
	exporterSpec := buildExporterSpec(b.cfg, hs, names, st.ownershipLabel)
	st.exporter.attempted = true
	if err := b.rt.CreateContainer(ctx, cloneContainerSpec(exporterSpec)); err != nil {
		return "", fmt.Errorf("create exporter container from image %s: %w", exporterSpec.Image, err)
	}
	st.exporter.owned = true
	rep, err := b.rt.Inspect(ctx, names.Exporter)
	if err != nil {
		return "", failw(CheckExporterAllowlist, err, "inspect exporter before execution: %v", err)
	}
	if err := verifyExporterAllowlist(b.cfg, rep, names.Exporter, names.Workspace); err != nil {
		return "", err
	}
	st.exporter.fingerprint, err = ownedFingerprint(rep.CreationDate, rep.Labels, rep.LabelsObserved, st.ownershipLabel)
	if err != nil {
		return "", failw(CheckExporterAllowlist, err, "exporter container %q: %v", names.Exporter, err)
	}
	if err := b.rt.StartContainer(ctx, names.Exporter); err != nil {
		return "", fmt.Errorf("start exporter container: %w", err)
	}
	if err := b.waitStopped(ctx, names.Exporter, st.exporter, st.ownershipLabel, b.cfg.ExporterTimeout); err != nil {
		return "", failw(CheckExportVerification, err, "exporter: %v", err)
	}
	if err := b.helperStopped(ctx, hs.Class, hs.Size, names.Exporter); err != nil {
		return "", err
	}

	st.archiveDir, err = os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-tar-")
	if err != nil {
		return "", fmt.Errorf("create export archive dir: %w", err)
	}
	if err := prepareExportRoot(b.cfg.ExportRoot); err != nil {
		return "", err
	}
	st.exportDir, err = os.MkdirTemp(
		b.cfg.ExportRoot, "freeside-handoff-"+hs.RunID+"-out-",
	)
	if err != nil {
		return "", fmt.Errorf("create export output dir: %w", err)
	}
	if err := atomicfile.SyncDir(b.cfg.ExportRoot); err != nil {
		return "", fmt.Errorf("sync export root after output creation: %w", err)
	}
	tarPath := filepath.Join(st.archiveDir, "export.tar")
	if err := b.materializeRootFS(ctx, names.Exporter, tarPath, CheckExportVerification); err != nil {
		return "", err
	}
	return tarPath, nil
}

func mustProxyAddress(proxyURL string) string {
	address, _ := proxyAddress(proxyURL)
	return address
}

var errArchiveByteCap = errors.New("archive byte cap exceeded")

type archiveCapWriter struct {
	dest      io.Writer
	remaining int64
	overflow  bool
}

func (w *archiveCapWriter) Write(p []byte) (int, error) {
	limit := len(p)
	if int64(limit) > w.remaining {
		limit = int(w.remaining)
		w.overflow = true
	}
	n, err := w.dest.Write(p[:limit])
	w.remaining -= int64(n)
	if err != nil {
		return n, err
	}
	if n != limit {
		return n, io.ErrShortWrite
	}
	if w.overflow {
		return n, errArchiveByteCap
	}
	return n, nil
}

func (b runtimeOps) materializeRootFS(ctx context.Context, id, tarPath string, c Check) error {
	f, err := os.OpenFile(tarPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // gate-owned path under a fresh temp directory
	if err != nil {
		return failw(c, err, "create bounded rootfs archive: %v", err)
	}
	w := &archiveCapWriter{dest: f, remaining: b.cfg.MaxArchiveBytes}
	exportErr := b.rt.ExportRootFS(ctx, id, w, b.cfg.MaxArchiveBytes)
	closeErr := f.Close()
	if w.overflow {
		return failf(c, "exported rootfs archive exceeds the byte cap")
	}
	if exportErr != nil {
		return failw(c, exportErr, "export stopped container rootfs: %v", exportErr)
	}
	if closeErr != nil {
		return failw(c, closeErr, "close bounded rootfs archive: %v", closeErr)
	}
	return nil
}

const leaseWindowMargin = time.Minute

func (b *Backend) beginLeasedHandoff(
	ctx context.Context,
	opener LeasedHandoffOpener,
	rec HandoffJournalRecord,
	claim AuthStoreLeaseClaim,
	st *runState,
) error {
	if err := b.reserveAuthStoreLeaseSlot(claim, st); err != nil {
		return err
	}
	now, wantExpiry := b.authStoreLeaseWindow()
	rec.OpenedAt = now
	lease, err := opener.BeginLeased(ctx, rec, claim, now, wantExpiry)
	if err != nil {
		return fmt.Errorf("begin leased handoff journal for identity %q: %w", claim.AuthIdentityID, err)
	}
	st.journalOpen = true
	st.journalRecoverOnly = true
	if err := b.acceptAuthStoreLease(ctx, claim, now, wantExpiry, lease, st); err != nil {
		return err
	}
	st.journalRecoverOnly = false
	return nil
}

func (b *Backend) acquireAuthStoreLease(ctx context.Context, claim AuthStoreLeaseClaim, st *runState) error {
	if b.cfg.AuthStoreLeaser == nil {
		return failf(CheckAuthStoreMutationLease,
			"spec claims the auth-store mutation lease for identity %q but no leaser is configured", claim.AuthIdentityID)
	}
	if err := b.reserveAuthStoreLeaseSlot(claim, st); err != nil {
		return err
	}
	now, wantExpiry := b.authStoreLeaseWindow()
	lease, err := b.cfg.AuthStoreLeaser.Acquire(ctx, claim.AuthIdentityID, claim.Holder, now, wantExpiry)
	if err != nil {
		return fmt.Errorf("acquire auth store mutation lease for identity %q: %w", claim.AuthIdentityID, err)
	}
	return b.acceptAuthStoreLease(ctx, claim, now, wantExpiry, lease, st)
}

func (b *Backend) reserveAuthStoreLeaseSlot(claim AuthStoreLeaseClaim, st *runState) error {
	id := claim.AuthIdentityID
	b.leaseMu.Lock()
	defer b.leaseMu.Unlock()
	if b.activeLeases[id] {
		return failf(CheckAuthStoreMutationLease,
			"identity %q already has a live leased handoff in this process", id)
	}
	if st.sharedWindow {
		if b.activeReads[id][claim.Holder] {
			return failf(CheckAuthStoreMutationLease,
				"identity %q already has a live read-held handoff for holder %q in this process", id, claim.Holder)
		}
		if b.activeReads[id] == nil {
			b.activeReads[id] = map[domain.InvocationID]bool{}
		}
		b.activeReads[id][claim.Holder] = true
	} else {
		if len(b.activeReads[id]) > 0 {
			return failf(CheckAuthStoreMutationLease,
				"identity %q already has a live read-held handoff in this process", id)
		}
		b.activeLeases[id] = true
	}
	st.leaseSlot = true
	st.leaseIdentity = id
	st.leaseHolder = claim.Holder
	return nil
}

func (b *Backend) authStoreLeaseWindow() (time.Time, time.Time) {
	now := b.cfg.Now()
	wantExpiry := now.Add(b.cfg.HandoffTimeout + b.cfg.TeardownTimeout + leaseWindowMargin)
	return now, wantExpiry
}

func (b *Backend) acceptAuthStoreLease(
	ctx context.Context,
	claim AuthStoreLeaseClaim,
	now, wantExpiry time.Time,
	lease domain.AuthStoreMutationLease,
	st *runState,
) error {
	if err := lease.Validate(); err != nil {
		return failw(CheckAuthStoreMutationLease, err, "acquired lease for identity %q is malformed: %v", claim.AuthIdentityID, err)
	}
	if lease.AuthIdentityID != claim.AuthIdentityID || lease.Holder != claim.Holder {
		return failf(CheckAuthStoreMutationLease,
			"acquired lease does not name the claimed identity %q and holder", claim.AuthIdentityID)
	}
	if !lease.HeldAt(now) {
		return failf(CheckAuthStoreMutationLease, "acquired lease for identity %q is not live at acquisition", claim.AuthIdentityID)
	}
	if !lease.AcquiredAt.Equal(now) {
		return failf(CheckAuthStoreMutationLease,
			"identity %q already holds a mutation window from an earlier acquisition", claim.AuthIdentityID)
	}
	if lease.ExpiresAt.Before(wantExpiry) {
		st.lease, st.leaseHeld = lease, true
		reason := fmt.Sprintf("acquired lease for identity %q ends at %s, before the run's budget needs it",
			claim.AuthIdentityID, lease.ExpiresAt)
		if problems := b.releaseAuthStoreLease(ctx, st); len(problems) > 0 {
			reason += "; " + strings.Join(problems, "; ")
		}
		if !st.leaseHeld {
			st.journalRecoverOnly = false
		}
		return failf(CheckAuthStoreMutationLease, "%s", reason)
	}
	st.lease = lease
	st.leaseHeld = true
	return nil
}

func (b *Backend) verifyAuthStoreLeaseLive(ctx context.Context, st *runState) error {
	current, err := b.cfg.AuthStoreLeaser.Get(ctx, st.lease.AuthIdentityID)
	if err != nil {
		return fmt.Errorf("re-verify auth store mutation lease for identity %q: %w", st.lease.AuthIdentityID, err)
	}
	if verr := current.Validate(); verr != nil {
		return failw(CheckAuthStoreMutationLease, verr,
			"re-read lease for identity %q is malformed: %v", st.lease.AuthIdentityID, verr)
	}
	if current.AuthIdentityID != st.lease.AuthIdentityID {
		return failf(CheckAuthStoreMutationLease,
			"re-read lease names identity %q, not the acquired %q", current.AuthIdentityID, st.lease.AuthIdentityID)
	}
	if current.Holder != st.lease.Holder || current.Fence != st.lease.Fence ||
		!current.AcquiredAt.Equal(st.lease.AcquiredAt) || !current.ExpiresAt.Equal(st.lease.ExpiresAt) {
		return failf(CheckAuthStoreMutationLease,
			"lease for identity %q was taken over before the writer started", st.lease.AuthIdentityID)
	}
	if !current.HeldAt(b.cfg.Now()) {
		return failf(CheckAuthStoreMutationLease,
			"lease for identity %q is no longer live before the writer started", st.lease.AuthIdentityID)
	}
	return nil
}

func (b *Backend) releaseAuthStoreLease(ctx context.Context, st *runState) []string {
	if !st.leaseHeld {
		return nil
	}
	if st.sharedWindow {
		return b.releaseAuthStoreReadHold(ctx, st)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
	defer cancel()
	if err := b.cfg.AuthStoreLeaser.Release(ctx, st.lease.AuthIdentityID, st.lease.Holder, st.lease.Fence, b.cfg.Now()); err != nil {
		if errors.Is(err, ErrLeaseWindowEnded) {
			st.leaseHeld = false
			return nil
		}
		return []string{fmt.Sprintf("release auth store mutation lease for identity %q: %v", st.lease.AuthIdentityID, err)}
	}
	st.leaseHeld = false
	return nil
}

func (b *Backend) freeLeaseSlot(st *runState) {
	if !st.leaseSlot {
		return
	}
	b.leaseMu.Lock()
	if st.sharedWindow {
		delete(b.activeReads[st.leaseIdentity], st.leaseHolder)
		if len(b.activeReads[st.leaseIdentity]) == 0 {
			delete(b.activeReads, st.leaseIdentity)
		}
	} else {
		delete(b.activeLeases, st.leaseIdentity)
	}
	b.leaseMu.Unlock()
	st.leaseSlot = false
}

func newOwnershipLabel() (Label, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return Label{}, fmt.Errorf("generate runtime ownership token: %w", err)
	}
	return Label{Key: ownershipLabelKey, Value: hex.EncodeToString(token[:])}, nil
}

func ownedFingerprint(creationDate string, labels []Label, labelsObserved bool, ownershipLabel Label) (string, error) {
	if !labelsObserved {
		return "", errors.New("post-create observation omitted labels")
	}
	if !slices.Contains(labels, ownershipLabel) {
		return "", errors.New("post-create observation does not carry this invocation's ownership label")
	}
	return creationDate, nil
}

func (b runtimeOps) waitStopped(ctx context.Context, id string, claim objectClaim, ownershipLabel Label, timeout time.Duration) error {
	return b.waitStoppedObserving(ctx, id, claim, ownershipLabel, timeout, nil)
}

func (b runtimeOps) waitStoppedObserving(
	ctx context.Context, id string, claim objectClaim, ownershipLabel Label, timeout time.Duration,
	running func(context.Context),
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	attempts := int((timeout + b.cfg.PollInterval - 1) / b.cfg.PollInterval)
	if attempts < 1 {
		attempts = 1
	}
	last := ContainerState("never inspected")
	for i := 0; i < attempts; i++ {
		rep, err := b.rt.Inspect(ctx, id)
		if err != nil {
			return fmt.Errorf("inspect: %w", err)
		}
		if rep.ID != id {
			return fmt.Errorf("inspect returned a report for the wrong container")
		}
		switch classifyEvidence(claim, ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved) {
		case evidenceOurs:
		case evidenceForeign:
			return fmt.Errorf("inspect returned a same-name container with a different creation identity")
		case evidenceUnprovable:
			return fmt.Errorf("inspect could not prove the container is the one this run created")
		}
		if rep.State == StateStopped {
			return nil
		}
		last = rep.State
		if running != nil {
			running(ctx)
		}
		if i+1 < attempts {
			if err := b.cfg.Sleep(ctx, b.cfg.PollInterval); err != nil {
				return fmt.Errorf("wait interrupted: %w", err)
			}
		}
	}
	return fmt.Errorf("state %q after %s, never observed %q", last, timeout, StateStopped)
}

func (b runtimeOps) verifyContainerAbsent(ctx context.Context, id string, claim objectClaim, ownershipLabel Label, c Check) error {
	ctrs, err := b.rt.ListContainers(ctx)
	if err != nil {
		return failw(c, err, "list containers to verify %q absent: %v", id, err)
	}
	candidate, found, ferr := uniqueContainer(ctrs, id)
	if ferr != nil {
		return failw(c, ferr, "verify %q absent: %v", id, ferr)
	}
	if !found {
		return nil
	}
	ev, eerr := b.containerEvidence(ctx, candidate, claim, ownershipLabel)
	if eerr != nil {
		return failw(c, eerr, "verify %q absent: %v", id, eerr)
	}
	switch ev {
	case evidenceOurs:
		return failf(c, "container %q still listed after delete", id)
	case evidenceForeign:
		return nil
	case evidenceUnprovable:
		return failf(c, "container %q absence unprovable after delete", id)
	}
	return failf(c, "container %q absence evidence invalid", id)
}

func (b runtimeOps) teardown(
	ctx context.Context, names handoffNames, st *runState, hooks runtimeTeardownHooks,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
	defer cancel()
	defer hooks.free(st)
	if !st.workspace.attempted {
		if problems := hooks.release(ctx, st); len(problems) > 0 {
			return failf(CheckTeardown, "%s", strings.Join(problems, "; "))
		}
		return nil
	}
	var problems []string
	if st.proxy != nil {
		if err := st.proxy.Close(); err != nil {
			problems = append(problems, fmt.Sprintf("close provider proxy: %v", err))
		}
		st.proxy = nil
	}

	type containerClaim struct {
		id    string
		claim objectClaim
	}
	var containerClaims []containerClaim
	for _, r := range handoffRolesOfKind(handoffContainer) {
		containerClaims = append(containerClaims, containerClaim{id: *r.name(&names), claim: *r.claim(st)})
	}
	anyContainerAttempted := slices.ContainsFunc(containerClaims, func(c containerClaim) bool {
		return c.claim.attempted
	})
	if anyContainerAttempted {
		if ctrs, err := b.rt.ListContainers(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("list containers: %v", err))
			for _, c := range containerClaims {
				if !c.claim.attempted {
					continue
				}
				if rerr := hooks.reapUnlisted(ctx, b, c.id, c.claim, st.ownershipLabel); rerr != nil {
					problems = append(problems, fmt.Sprintf("remove %q after list failure: %v", c.id, rerr))
				}
			}
		} else {
			for _, c := range containerClaims {
				if !c.claim.attempted {
					continue
				}
				candidate, found, ferr := uniqueContainer(ctrs, c.id)
				if ferr != nil {
					problems = append(problems, ferr.Error())
					continue
				}
				if !found {
					continue
				}
				ev, eerr := b.containerEvidence(ctx, candidate, c.claim, st.ownershipLabel)
				if eerr != nil {
					problems = append(problems, eerr.Error())
					continue
				}
				switch ev {
				case evidenceOurs:
					if rerr := b.reapContainer(ctx, candidate); rerr != nil {
						problems = append(problems, fmt.Sprintf("remove %q: %v", c.id, rerr))
					}
				case evidenceForeign:
				case evidenceUnprovable:
					problems = append(problems, fmt.Sprintf("container %q ownership unprovable; not deleting", c.id))
				}
			}
		}
	}
	type volumeClaim struct {
		name  string
		claim objectClaim
	}
	var volumeClaims []volumeClaim
	for _, r := range handoffRolesOfKind(handoffVolume) {
		volumeClaims = append(volumeClaims, volumeClaim{name: *r.name(&names), claim: *r.claim(st)})
	}
	if vols, err := b.rt.ListVolumes(ctx); err != nil {
		problems = append(problems, fmt.Sprintf("list volumes: %v", err))
		for _, vc := range volumeClaims {
			if !vc.claim.attempted {
				continue
			}
			v, verr := b.rt.InspectVolume(ctx, vc.name)
			switch {
			case verr != nil:
				problems = append(problems, fmt.Sprintf(
					"inspect volume %q after list failure: %v", vc.name, verr))
			case v.Name != vc.name:
				problems = append(problems, fmt.Sprintf(
					"inspect volume %q after list failure returned the wrong identity", vc.name))
			default:
				switch classifyEvidence(
					vc.claim, st.ownershipLabel, v.CreationDate, v.Labels, v.LabelsObserved,
				) {
				case evidenceOurs:
					if derr := b.rt.DeleteVolume(ctx, vc.name); derr != nil {
						problems = append(problems, fmt.Sprintf(
							"delete volume %q after list failure: %v", vc.name, derr))
					}
				case evidenceForeign:
				case evidenceUnprovable:
					problems = append(problems, fmt.Sprintf(
						"volume %q ownership unprovable after list failure; not deleting", vc.name))
				}
			}
		}
	} else {
		for _, vc := range volumeClaims {
			if !vc.claim.attempted {
				continue
			}
			v, found, ferr := uniqueVolume(vols, vc.name)
			if ferr != nil {
				problems = append(problems, ferr.Error())
			} else if found {
				ev, eerr := b.volumeEvidence(ctx, v, vc.claim, st.ownershipLabel)
				switch {
				case eerr != nil:
					problems = append(problems, eerr.Error())
				case ev == evidenceOurs:
					if derr := b.rt.DeleteVolume(ctx, v.Name); derr != nil {
						problems = append(problems, fmt.Sprintf(
							"delete volume %q: %v", v.Name, derr))
					}
				case ev == evidenceForeign:
				case ev == evidenceUnprovable:
					problems = append(problems, fmt.Sprintf(
						"volume %q ownership unprovable; not deleting", v.Name))
				}
			}
		}
	}
	for _, r := range handoffRolesOfKind(handoffNetwork) {
		claim := *r.claim(st)
		if !claim.attempted {
			continue
		}
		if err := hooks.teardownNet(ctx, b, *r.name(&names), claim, st.ownershipLabel); err != nil {
			problems = append(problems, err.Error())
		}
	}

	writerGone := !st.agent.attempted
	if anyContainerAttempted {
		if ctrs, err := b.rt.ListContainers(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("re-list containers: %v", err))
		} else {
			for _, c := range containerClaims {
				if !c.claim.attempted {
					continue
				}
				candidate, found, ferr := uniqueContainer(ctrs, c.id)
				if ferr != nil {
					problems = append(problems, "re-list "+ferr.Error())
					continue
				}
				if !found {
					if c.id == names.Agent {
						writerGone = true
					}
					continue
				}
				ev, eerr := b.containerEvidence(ctx, candidate, c.claim, st.ownershipLabel)
				if eerr != nil {
					problems = append(problems, "re-list "+eerr.Error())
					continue
				}
				switch ev {
				case evidenceOurs:
					problems = append(problems, fmt.Sprintf("container %q survived teardown", c.id))
				case evidenceForeign:
					if c.id == names.Agent {
						writerGone = true
					}
				case evidenceUnprovable:
					problems = append(problems, fmt.Sprintf("container %q survival unprovable after teardown", c.id))
				}
			}
		}
	}
	if vols, err := b.rt.ListVolumes(ctx); err != nil {
		problems = append(problems, fmt.Sprintf("re-list volumes: %v", err))
	} else {
		for _, vc := range volumeClaims {
			if !vc.claim.attempted {
				continue
			}
			v, found, ferr := uniqueVolume(vols, vc.name)
			if ferr != nil {
				problems = append(problems, "re-list "+ferr.Error())
			} else if found {
				ev, eerr := b.volumeEvidence(ctx, v, vc.claim, st.ownershipLabel)
				switch {
				case eerr != nil:
					problems = append(problems, "re-list "+eerr.Error())
				case ev == evidenceOurs:
					problems = append(problems, fmt.Sprintf(
						"volume %q survived teardown", v.Name))
				case ev == evidenceForeign:
				case ev == evidenceUnprovable:
					problems = append(problems, fmt.Sprintf(
						"volume %q survival unprovable after teardown", v.Name))
				}
			}
		}
	}

	if writerGone {
		problems = append(problems, hooks.release(ctx, st)...)
	} else if st.leaseHeld {
		problems = append(problems, fmt.Sprintf(
			"auth store %s for identity %q kept held: writer absence unproven", st.windowKind(), st.windowIdentity()))
	}

	if len(problems) > 0 {
		return failf(CheckTeardown, "%s", strings.Join(problems, "; "))
	}
	return nil
}

func (b runtimeOps) teardownNetwork(ctx context.Context, name string, claim objectClaim, ownershipLabel Label) error {
	networks, err := b.rt.ListNetworks(ctx)
	if err != nil {
		report, inspectErr := b.rt.InspectNetwork(ctx, name)
		if inspectErr != nil {
			return errors.Join(
				fmt.Errorf("list networks: %w", err),
				fmt.Errorf("inspect network %q: %w", name, inspectErr),
			)
		}
		if report.Name != name {
			return fmt.Errorf("inspect network %q returned the wrong identity", name)
		}
		switch classifyEvidence(claim, ownershipLabel, report.CreationDate, report.Labels, report.LabelsObserved) {
		case evidenceOurs:
			if deleteErr := b.rt.DeleteNetwork(ctx, name); deleteErr != nil {
				return fmt.Errorf("delete network %q after list failure: %w", name, deleteErr)
			}
			remaining, relistErr := b.rt.ListNetworks(ctx)
			if relistErr != nil {
				return fmt.Errorf("re-list networks after direct delete: %w", relistErr)
			}
			return verifyNetworkAbsent(remaining, name, claim, ownershipLabel)
		case evidenceForeign:
			return nil
		case evidenceUnprovable:
			return fmt.Errorf("network %q ownership unprovable; not deleting", name)
		}
	}
	candidate, found, err := uniqueNetwork(networks, name)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	switch classifyEvidence(claim, ownershipLabel, candidate.CreationDate, candidate.Labels, candidate.LabelsObserved) {
	case evidenceOurs:
		if err := b.rt.DeleteNetwork(ctx, name); err != nil {
			return fmt.Errorf("delete network %q: %w", name, err)
		}
	case evidenceForeign:
		return nil
	case evidenceUnprovable:
		return fmt.Errorf("network %q ownership unprovable; not deleting", name)
	}
	remaining, err := b.rt.ListNetworks(ctx)
	if err != nil {
		return fmt.Errorf("re-list networks: %w", err)
	}
	return verifyNetworkAbsent(remaining, name, claim, ownershipLabel)
}

func verifyNetworkAbsent(networks []NetworkSummary, name string, claim objectClaim, ownershipLabel Label) error {
	candidate, found, err := uniqueNetwork(networks, name)
	if err != nil {
		return err
	}
	if found && classifyEvidence(claim, ownershipLabel, candidate.CreationDate, candidate.Labels, candidate.LabelsObserved) != evidenceForeign {
		return fmt.Errorf("network %q survived teardown or has unprovable ownership", name)
	}
	return nil
}

type objectEvidence string

const (
	evidenceOurs       objectEvidence = "ours"
	evidenceForeign    objectEvidence = "foreign"
	evidenceUnprovable objectEvidence = "unprovable"
)

var AllObjectEvidence = []objectEvidence{evidenceOurs, evidenceForeign, evidenceUnprovable}

func (e objectEvidence) valid() bool {
	switch e {
	case evidenceOurs, evidenceForeign, evidenceUnprovable:
		return true
	default:
		return false
	}
}

func classifyEvidence(claim objectClaim, ownershipLabel Label, observedDate string, labels []Label, labelsObserved bool) objectEvidence {
	if claim.fingerprint != "" && observedDate != "" && observedDate != claim.fingerprint {
		return evidenceForeign
	}
	if !labelsObserved {
		return evidenceUnprovable
	}
	if slices.Contains(labels, ownershipLabel) {
		return evidenceOurs
	}
	if claim.fingerprint != "" && observedDate == claim.fingerprint {
		return evidenceUnprovable
	}
	return evidenceForeign
}

func underObserved(observedDate string, labelsObserved bool, claim objectClaim) bool {
	return !labelsObserved || (claim.fingerprint != "" && observedDate == "")
}

func (b runtimeOps) containerEvidence(ctx context.Context, candidate ContainerSummary, claim objectClaim, ownershipLabel Label) (objectEvidence, error) {
	ev := classifyEvidence(claim, ownershipLabel, candidate.CreationDate, candidate.Labels, candidate.LabelsObserved)
	if ev != evidenceUnprovable || !underObserved(candidate.CreationDate, candidate.LabelsObserved, claim) {
		return ev, nil
	}
	rep, err := b.rt.Inspect(ctx, candidate.ID)
	if err != nil {
		return evidenceUnprovable, fmt.Errorf("inspect container %q ownership: %w", candidate.ID, err)
	}
	if rep.ID != candidate.ID {
		return evidenceUnprovable, fmt.Errorf("inspect container %q ownership returned the wrong identity", candidate.ID)
	}
	return classifyEvidence(claim, ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved), nil
}

func (b runtimeOps) volumeEvidence(ctx context.Context, candidate VolumeSummary, claim objectClaim, ownershipLabel Label) (objectEvidence, error) {
	ev := classifyEvidence(claim, ownershipLabel, candidate.CreationDate, candidate.Labels, candidate.LabelsObserved)
	if ev != evidenceUnprovable || !underObserved(candidate.CreationDate, candidate.LabelsObserved, claim) {
		return ev, nil
	}
	v, err := b.rt.InspectVolume(ctx, candidate.Name)
	if err != nil {
		return evidenceUnprovable, fmt.Errorf("inspect volume %q ownership: %w", candidate.Name, err)
	}
	if v.Name != candidate.Name {
		return evidenceUnprovable, fmt.Errorf("inspect volume %q ownership returned the wrong identity", candidate.Name)
	}
	return classifyEvidence(claim, ownershipLabel, v.CreationDate, v.Labels, v.LabelsObserved), nil
}

func (b runtimeOps) reapUnlistedContainer(ctx context.Context, id string, claim objectClaim, ownershipLabel Label) error {
	rep, err := b.rt.Inspect(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect: %w", err)
	}
	if rep.ID != id {
		return fmt.Errorf("inspect returned the wrong identity")
	}
	switch classifyEvidence(claim, ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved) {
	case evidenceOurs:
		return b.reapContainer(ctx, ContainerSummary{ID: id, State: rep.State})
	case evidenceForeign:
		return nil
	case evidenceUnprovable:
		return errors.New("ownership unprovable from inspect; not deleting")
	}
	return errors.New("invalid ownership evidence")
}

func uniqueContainer(ctrs []ContainerSummary, id string) (ContainerSummary, bool, error) {
	var found ContainerSummary
	seen := false
	for _, cs := range ctrs {
		if cs.ID != id {
			continue
		}
		if seen {
			return ContainerSummary{}, false, fmt.Errorf("container %q appeared more than once in runtime listing", id)
		}
		found, seen = cs, true
	}
	return found, seen, nil
}

func uniqueVolume(vols []VolumeSummary, name string) (VolumeSummary, bool, error) {
	var found VolumeSummary
	seen := false
	for _, v := range vols {
		if v.Name != name {
			continue
		}
		if seen {
			return VolumeSummary{}, false, fmt.Errorf("volume %q appeared more than once in runtime listing", name)
		}
		found, seen = v, true
	}
	return found, seen, nil
}

func uniqueNetwork(networks []NetworkSummary, name string) (NetworkSummary, bool, error) {
	var found NetworkSummary
	seen := false
	for _, network := range networks {
		if network.Name != name {
			continue
		}
		if seen {
			return NetworkSummary{}, false, fmt.Errorf("network %q appeared more than once in runtime listing", name)
		}
		found, seen = network, true
	}
	return found, seen, nil
}

func (b runtimeOps) reapContainer(ctx context.Context, cs ContainerSummary) error {
	var stopErr error
	if cs.State != StateStopped {
		if err := b.rt.StopContainer(ctx, cs.ID); err != nil {
			stopErr = fmt.Errorf("stop: %w", err)
		}
	}
	deleteErr := b.rt.DeleteContainer(ctx, cs.ID)
	return errors.Join(stopErr, deleteErr)
}
