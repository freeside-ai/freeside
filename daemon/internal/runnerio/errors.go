package runnerio

import (
	"errors"
	"fmt"
)

type Check string

const (
	CheckCredentialSeparation   Check = "credential_separation" //nolint:gosec // a check name, not a credential
	CheckControlPlaneIsolation  Check = "control_plane_isolation"
	CheckWriterTermination      Check = "writer_termination"
	CheckExporterAllowlist      Check = "exporter_allowlist"
	CheckInExporterVerification Check = "in_exporter_verification"
	CheckExportVerification     Check = "export_verification"
	CheckTeardown               Check = "teardown"
)

const (
	CheckWriterVolumeExclusion Check = "writer_volume_exclusion"
	CheckCredentialContainment Check = "credential_containment" //nolint:gosec // a probe name, not a credential
	CheckSameVMRefutation      Check = "same_vm_refutation"
	CheckPreJobProbe           Check = "pre_job_probe"
	CheckNetworklessExport     Check = "networkless_export"
	CheckAgentEgress           Check = "agent_egress"
)

const (
	CheckWorkspaceSeeding       Check = "workspace_seeding"
	CheckObservedBaseIdentity   Check = "observed_base_identity"
	CheckAuthStoreMutationLease Check = "auth_store_mutation_lease"
	CheckRecovery               Check = "recovery"
)

var AllChecks = []Check{
	CheckCredentialSeparation,
	CheckControlPlaneIsolation,
	CheckWriterTermination,
	CheckExporterAllowlist,
	CheckInExporterVerification,
	CheckExportVerification,
	CheckTeardown,
	CheckWriterVolumeExclusion,
	CheckCredentialContainment,
	CheckSameVMRefutation,
	CheckPreJobProbe,
	CheckNetworklessExport,
	CheckAgentEgress,
	CheckWorkspaceSeeding,
	CheckObservedBaseIdentity,
	CheckAuthStoreMutationLease,
	CheckRecovery,
}

func (c Check) valid() bool {
	switch c {
	case CheckCredentialSeparation, CheckControlPlaneIsolation,
		CheckWriterTermination, CheckExporterAllowlist,
		CheckInExporterVerification, CheckExportVerification, CheckTeardown,
		CheckWriterVolumeExclusion, CheckCredentialContainment,
		CheckSameVMRefutation, CheckPreJobProbe, CheckNetworklessExport, CheckAgentEgress,
		CheckWorkspaceSeeding, CheckObservedBaseIdentity, CheckAuthStoreMutationLease,
		CheckRecovery:
		return true
	default:
		return false
	}
}

var ErrConformance = errors.New("workspace-handoff conformance check failed")

type ConformanceFailure struct {
	Backend         string
	Check           Check
	Reason          string
	ContentEvidence bool
	Err             error
}

func (e *ConformanceFailure) Error() string {
	return fmt.Sprintf("backend %q failed handoff check %q: %s",
		e.Backend, e.Check, e.Reason)
}

var ErrContentEvidence = errors.New("content evidence")

func (e *ConformanceFailure) Unwrap() []error {
	if e.ContentEvidence {
		return []error{ErrConformance, ErrContentEvidence}
	}
	return []error{ErrConformance}
}

func Failf(c Check, format string, args ...any) error {
	return &ConformanceFailure{
		Backend: BackendName,
		Check:   c,
		Reason:  fmt.Sprintf(format, args...),
	}
}

func Failw(c Check, cause error, format string, args ...any) error {
	return &ConformanceFailure{
		Backend: BackendName,
		Check:   c,
		Reason:  fmt.Sprintf(format, args...),
		Err:     cause,
	}
}

func Evidencef(c Check, format string, args ...any) error {
	return &ConformanceFailure{
		Backend:         BackendName,
		Check:           c,
		Reason:          fmt.Sprintf(format, args...),
		ContentEvidence: true,
	}
}
