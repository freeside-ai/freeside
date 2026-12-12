package runnerio

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

type RecoveryOutcome string

const (
	RecoveryExported RecoveryOutcome = "exported"
	RecoveryFailed   RecoveryOutcome = "failed"
	RecoveryCanceled RecoveryOutcome = "canceled"
	RecoveryLoss     RecoveryOutcome = "loss"
)

var AllRecoveryOutcomes = []RecoveryOutcome{
	RecoveryExported, RecoveryCanceled, RecoveryFailed, RecoveryLoss,
}

func (o RecoveryOutcome) valid() bool {
	switch o {
	case RecoveryExported, RecoveryCanceled, RecoveryFailed, RecoveryLoss:
		return true
	default:
		return false
	}
}

type RecoveryResult struct {
	Outcome           RecoveryOutcome
	Admission         exec.Admission
	LossCause         string
	LossCheck         *domain.HandoffCheckFailure
	FailureStatus     int
	MemoryLimitKill   bool
	FailureEvidence   *FailureEvidence
	ExportDir         string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	Workspace         WorkspaceObservation
	AuthStore         AuthStoreObservation
}
