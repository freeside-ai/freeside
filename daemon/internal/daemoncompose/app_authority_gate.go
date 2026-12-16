package daemoncompose

import (
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

type AppAuthority struct {
	Lock *publish.AuthorityWriterLock
	Prod *ProdAuthorityGate
}

type ProdAuthorityGate struct {
	LeaseRoot string
}

type ExecutionState string

const (
	ExecutionConfigured          ExecutionState = "configured"
	ExecutionNotConfigured       ExecutionState = "not_configured"
	ExecutionAuthorityInUse      ExecutionState = "app_authority_in_use"
	ExecutionRigLeasePresent     ExecutionState = "rig_lease_present"
	ExecutionPaused              ExecutionState = "execution_paused"
	ExecutionSettingsRefused     ExecutionState = "settings_refused"
	ExecutionNoEnabledProject    ExecutionState = "no_enabled_project"
	ExecutionCompositionFailed   ExecutionState = "composition_failed"
	ExecutionJanitorMintHeld     ExecutionState = "janitor_mint_held"
	ExecutionHostCheckFailed     ExecutionState = "host_check_failed"
	ExecutionContainerCLIMissing ExecutionState = "container_cli_missing"
)

var AllExecutionStates = []ExecutionState{
	ExecutionConfigured,
	ExecutionNotConfigured,
	ExecutionAuthorityInUse,
	ExecutionRigLeasePresent,
	ExecutionPaused,
	ExecutionSettingsRefused,
	ExecutionNoEnabledProject,
	ExecutionCompositionFailed,
	ExecutionJanitorMintHeld,
	ExecutionHostCheckFailed,
	ExecutionContainerCLIMissing,
}

func (s ExecutionState) valid() bool {
	switch s {
	case ExecutionConfigured, ExecutionNotConfigured, ExecutionAuthorityInUse, ExecutionRigLeasePresent,
		ExecutionPaused, ExecutionSettingsRefused, ExecutionNoEnabledProject,
		ExecutionCompositionFailed, ExecutionJanitorMintHeld, ExecutionHostCheckFailed, ExecutionContainerCLIMissing:
		return true
	default:
		return false
	}
}

func (s ExecutionState) Runs() bool { return s == ExecutionConfigured }

func gateProdAppAuthority(stateDir, leaseRoot string) (ExecutionState, *publish.AuthorityWriterLock, error) {
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		return ExecutionAuthorityInUse, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("take the App authority writer lock: %w", err)
	}
	present, err := daemonlock.RigManifestPresent(leaseRoot)
	if err != nil {
		return "", nil, errors.Join(
			fmt.Errorf("check for a production rig lease under %q: %w", leaseRoot, err), lock.Close())
	}
	if present {
		if err := lock.Close(); err != nil {
			return "", nil, fmt.Errorf("release the App authority writer lock: %w", err)
		}
		return ExecutionRigLeasePresent, nil, nil
	}
	return ExecutionConfigured, lock, nil
}

func prodAuthorityFree(stateDir, leaseRoot string) (bool, error) {
	present, err := daemonlock.RigManifestPresent(leaseRoot)
	if err != nil {
		return false, fmt.Errorf("check for a production rig lease under %q: %w", leaseRoot, err)
	}
	if present {
		return false, nil
	}
	state, lock, err := gateProdAppAuthority(stateDir, leaseRoot)
	if err != nil {
		return false, err
	}
	if lock != nil {
		if err := lock.Close(); err != nil {
			return false, fmt.Errorf("release the App authority writer lock: %w", err)
		}
	}
	return state.Runs(), nil
}
