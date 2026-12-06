package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
)

type WardCheck string

const (
	WardCheckCredentialSeparation   WardCheck = "credential_separation" //nolint:gosec // G101 false positive: a check name, not a credential.
	WardCheckControlPlaneIsolation  WardCheck = "control_plane_isolation"
	WardCheckWriterTermination      WardCheck = "writer_termination"
	WardCheckExporterAllowlist      WardCheck = "exporter_allowlist"
	WardCheckInExporterVerification WardCheck = "in_exporter_verification"
	WardCheckExportVerification     WardCheck = "export_verification"
	WardCheckTeardown               WardCheck = "teardown"
	WardCheckWriterVolumeExclusion  WardCheck = "writer_volume_exclusion"
	WardCheckCredentialContainment  WardCheck = "credential_containment" //nolint:gosec // G101 false positive: a check name, not a credential.
	WardCheckSameVMRefutation       WardCheck = "same_vm_refutation"
	WardCheckPreJobProbe            WardCheck = "pre_job_probe"
	WardCheckNetworklessExport      WardCheck = "networkless_export"
	WardCheckAgentEgress            WardCheck = "agent_egress"
	WardCheckWorkspaceSeeding       WardCheck = "workspace_seeding"
	WardCheckObservedBaseIdentity   WardCheck = "observed_base_identity"
	WardCheckAuthStoreMutationLease WardCheck = "auth_store_mutation_lease"
	WardCheckRecovery               WardCheck = "recovery"
)

var AllWardChecks = []WardCheck{
	WardCheckCredentialSeparation,
	WardCheckControlPlaneIsolation,
	WardCheckWriterTermination,
	WardCheckExporterAllowlist,
	WardCheckInExporterVerification,
	WardCheckExportVerification,
	WardCheckTeardown,
	WardCheckWriterVolumeExclusion,
	WardCheckCredentialContainment,
	WardCheckSameVMRefutation,
	WardCheckPreJobProbe,
	WardCheckNetworklessExport,
	WardCheckAgentEgress,
	WardCheckWorkspaceSeeding,
	WardCheckObservedBaseIdentity,
	WardCheckAuthStoreMutationLease,
	WardCheckRecovery,
}

func (c WardCheck) valid() bool {
	switch c {
	case WardCheckCredentialSeparation, WardCheckControlPlaneIsolation,
		WardCheckWriterTermination, WardCheckExporterAllowlist,
		WardCheckInExporterVerification, WardCheckExportVerification, WardCheckTeardown,
		WardCheckWriterVolumeExclusion, WardCheckCredentialContainment,
		WardCheckSameVMRefutation, WardCheckPreJobProbe, WardCheckNetworklessExport,
		WardCheckAgentEgress, WardCheckWorkspaceSeeding, WardCheckObservedBaseIdentity,
		WardCheckAuthStoreMutationLease, WardCheckRecovery:
		return true
	default:
		return false
	}
}

const MaxHandoffEvidenceBytes = 512

type HandoffCheckFailure struct {
	Check           WardCheck `json:"check"`
	Evidence        string    `json:"evidence"`
	ContentEvidence bool      `json:"content_evidence"`
}

func (f HandoffCheckFailure) Validate() error {
	if !f.Check.valid() {
		return fmt.Errorf("handoff check %q: %w", f.Check, ErrOutcomeInconsistent)
	}
	if f.Evidence == "" || len(f.Evidence) > MaxHandoffEvidenceBytes || !utf8.ValidString(f.Evidence) {
		return fmt.Errorf("handoff check %q evidence of %d bytes: %w", f.Check, len(f.Evidence), ErrOutcomeInconsistent)
	}
	if matchesCredentialRule(f.Evidence) {
		return fmt.Errorf("handoff check %q evidence is unscreened: %w", f.Check, ErrOutcomeInconsistent)
	}
	return nil
}

func (f *HandoffCheckFailure) Equal(other *HandoffCheckFailure) bool {
	if f == nil || other == nil {
		return f == other
	}
	return *f == *other
}

const redactedEvidence = "[redacted]"

const evidenceElision = " … "

func ScreenFailureEvidence(reason string, withheld ...string) string {
	s := strings.ToValidUTF8(reason, "�")
	for _, text := range withheld {
		if text != "" {
			s = strings.ReplaceAll(s, strings.ToValidUTF8(text, "�"), redactedEvidence)
		}
	}
	s = redactCredentials(s)
	if len(s) > MaxHandoffEvidenceBytes {
		s = redactCredentials(cutHeadAndTail(s, MaxHandoffEvidenceBytes))
	}
	if strings.TrimSpace(s) == "" || len(s) > MaxHandoffEvidenceBytes || matchesCredentialRule(s) {
		return redactedEvidence
	}
	return s
}

func cutHeadAndTail(s string, limit int) string {
	budget := limit - len(evidenceElision)
	head := budget / 2
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (budget - head)
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + evidenceElision + s[tail:]
}

func redactCredentials(s string) string {
	for _, rule := range credentialpattern.All() {
		s = rule.Pattern.ReplaceAllLiteralString(s, redactedEvidence)
	}
	return s
}

func matchesCredentialRule(s string) bool {
	for _, rule := range credentialpattern.All() {
		if rule.Pattern.MatchString(s) {
			return true
		}
	}
	return false
}

func RedactedName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "path:" + hex.EncodeToString(sum[:])[:16]
}

func ScreenedName(name string) string {
	if matchesCredentialRule(name) {
		return RedactedName(name)
	}
	return name
}
