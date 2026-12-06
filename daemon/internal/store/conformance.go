package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrBackendNotConformant = errors.New(
	"backend has no current passed conformance record")

var ErrConformanceGenerationSupplied = errors.New(
	"conformance proof generation is store-assigned; a record must arrive with generation zero")

var ErrConformanceHostSupplied = errors.New(
	"conformance host is named by the recorder; a record must arrive with no host")

const (
	recordBackendConformanceSQL = `
INSERT INTO backend_conformance_records
    (host_id, backend, outcome, configuration_digest, capabilities, proved_at)
VALUES (?, ?, ?, ?, ?, ?)`
	latestBackendConformanceSQL = `
SELECT id, outcome, configuration_digest, capabilities, proved_at
FROM backend_conformance_records WHERE host_id = ? AND backend = ? ORDER BY id DESC LIMIT 1`
	latestConfigurationConformanceSQL = `
SELECT id, outcome, configuration_digest, capabilities, proved_at
FROM backend_conformance_records
WHERE host_id = ? AND backend = ? AND configuration_digest = ?
ORDER BY id DESC LIMIT 1`
	latestConfigurationConformanceBeforeSQL = `
SELECT id, outcome, configuration_digest, capabilities, proved_at
FROM backend_conformance_records
WHERE host_id = ? AND backend = ? AND configuration_digest = ? AND id < ?
ORDER BY id DESC LIMIT 1`
)

func (tx *InternalTx) RecordBackendConformance(
	ctx context.Context, host domain.ExecutionHostID, record domain.BackendConformance,
) (uint64, error) {
	if err := record.Validate(); err != nil {
		return 0, fmt.Errorf("record backend conformance: %w", err)
	}
	if record.Generation != 0 {
		return 0, fmt.Errorf("record backend conformance for %q: generation %d: %w",
			record.Backend, record.Generation, ErrConformanceGenerationSupplied)
	}
	if record.Host != "" {
		return 0, fmt.Errorf("record backend conformance for %q: host %q: %w",
			record.Backend, record.Host, ErrConformanceHostSupplied)
	}
	if _, err := tx.ExecutionHost(ctx, host); err != nil {
		return 0, fmt.Errorf("record backend conformance for %q: %w", record.Backend, err)
	}
	if !record.ConfigurationBound() {
		return 0, fmt.Errorf("record backend conformance for %q: %w",
			record.Backend, domain.ErrConformanceConfigurationUnbound)
	}
	capabilities, err := json.Marshal(record.Capabilities)
	if err != nil {
		return 0, fmt.Errorf("record backend conformance for %q: %w", record.Backend, err)
	}
	result, err := tx.tx.ExecContext(ctx, recordBackendConformanceSQL,
		string(host), string(record.Backend), string(record.Outcome), string(record.ConfigurationDigest),
		string(capabilities),
		formatTime(record.ProvedAt))
	if err != nil {
		return 0, fmt.Errorf("record backend conformance for %q: %w", record.Backend, err)
	}
	generation, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("record backend conformance for %q: %w", record.Backend, err)
	}
	if generation <= 0 {
		return 0, fmt.Errorf("record backend conformance for %q: assigned generation %d: %w",
			record.Backend, generation, domain.ErrNonPositive)
	}
	return uint64(generation), nil
}

func (tx *ReadTx) LatestBackendConformance(
	ctx context.Context, host domain.ExecutionHostID, backend domain.RunnerBackendClass,
) (domain.BackendConformance, bool, error) {
	row := tx.tx.QueryRowContext(ctx, latestBackendConformanceSQL, string(host), string(backend))
	return scanBackendConformance(host, backend, row)
}

func (tx *ReadTx) LatestConfigurationConformance(
	ctx context.Context, host domain.ExecutionHostID, backend domain.RunnerBackendClass, digest domain.Digest,
) (domain.BackendConformance, bool, error) {
	row := tx.tx.QueryRowContext(ctx, latestConfigurationConformanceSQL,
		string(host), string(backend), string(digest))
	return scanBackendConformance(host, backend, row)
}

func (tx *ReadTx) latestConfigurationConformanceBefore(
	ctx context.Context, host domain.ExecutionHostID, backend domain.RunnerBackendClass, digest domain.Digest,
	generation uint64,
) (domain.BackendConformance, bool, error) {
	row := tx.tx.QueryRowContext(ctx, latestConfigurationConformanceBeforeSQL,
		string(host), string(backend), string(digest), generation)
	return scanBackendConformance(host, backend, row)
}

func scanBackendConformance(
	host domain.ExecutionHostID, backend domain.RunnerBackendClass, row *sql.Row,
) (domain.BackendConformance, bool, error) {
	var (
		id                  int64
		outcome             string
		configurationDigest string
		capabilities        string
		provedAt            string
	)
	err := row.Scan(&id, &outcome, &configurationDigest, &capabilities, &provedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.BackendConformance{}, false, nil
	case err != nil:
		return domain.BackendConformance{}, false,
			fmt.Errorf("backend conformance for %q: %w", backend, err)
	}
	if id <= 0 {
		return domain.BackendConformance{}, false,
			fmt.Errorf("backend conformance for %q: row id %d: %w",
				backend, id, domain.ErrNonPositive)
	}
	var caps domain.CapabilitySnapshot
	if err := json.Unmarshal([]byte(capabilities), &caps); err != nil {
		return domain.BackendConformance{}, false,
			fmt.Errorf("backend conformance for %q capabilities: %w", backend, err)
	}
	at, err := parseTime(provedAt)
	if err != nil {
		return domain.BackendConformance{}, false,
			fmt.Errorf("backend conformance for %q proved_at %q: %w", backend, provedAt, err)
	}
	record := domain.BackendConformance{
		Backend:             backend,
		Outcome:             domain.ConformanceOutcome(outcome),
		ConfigurationDigest: domain.Digest(configurationDigest),
		Capabilities:        caps,
		Host:                host,
		Generation:          uint64(id),
		ProvedAt:            at,
	}
	if err := record.Validate(); err != nil {
		return domain.BackendConformance{}, false,
			fmt.Errorf("backend conformance for %q: %w", backend, err)
	}
	return record, true, nil
}

func (tx *ReadTx) RequireBackendConformant(
	ctx context.Context, admission domain.ExecutionAdmission,
) error {
	return tx.requireBackendConformant(ctx, admission, backendConformanceMint)
}

func (tx *ReadTx) AuthenticateBackendConformant(
	ctx context.Context, admission domain.ExecutionAdmission,
) error {
	return tx.requireBackendConformant(ctx, admission, backendConformanceAuthenticate)
}

func (tx *ReadTx) RequireCollectingConfigurationConformant(
	ctx context.Context, admission domain.ExecutionAdmission, current domain.Digest,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	if current == "" {
		return fmt.Errorf("collect admission %q: host %q names no %q configuration: %w",
			admission.InvocationID, admissionHost(admission), admission.Backend,
			domain.ErrAdmissionConfigurationMismatch)
	}
	return tx.requireConformantDeclaration(ctx, conformanceSubject{
		label:            fmt.Sprintf("collect admission %q", admission.InvocationID),
		host:             admissionHost(admission),
		class:            domain.RunnerBackendClass(admission.Backend),
		digest:           current,
		capabilities:     admission.Capabilities,
		perConfiguration: true,
	}, backendConformanceMint)
}

type backendConformanceGate int

const (
	backendConformanceMint backendConformanceGate = iota
	backendConformanceAuthenticate
)

func (tx *ReadTx) requireBackendConformant(
	ctx context.Context, admission domain.ExecutionAdmission, gate backendConformanceGate,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	if admission.BackendConfigurationDigest == "" {
		return fmt.Errorf("admission %q backend %q names no configuration: %w",
			admission.InvocationID, admission.Backend, domain.ErrAdmissionConfigurationMismatch)
	}
	return tx.requireConformantDeclaration(ctx, conformanceSubject{
		label:            fmt.Sprintf("admission %q", admission.InvocationID),
		host:             admissionHost(admission),
		class:            domain.RunnerBackendClass(admission.Backend),
		digest:           admission.BackendConfigurationDigest,
		capabilities:     admission.Capabilities,
		perConfiguration: true,
	}, gate)
}

func (tx *ReadTx) RequireHostVerificationConformant(
	ctx context.Context, digest domain.Digest, capabilities domain.CapabilitySnapshot,
) error {
	return tx.requireConformantDeclaration(ctx, conformanceSubject{
		label:        "host verification",
		host:         domain.DaemonHostID,
		class:        domain.BackendCredentialFreeHostVerification,
		digest:       digest,
		capabilities: capabilities,
	}, backendConformanceMint)
}

func (tx *ReadTx) requireCordonedCheckConformant(
	ctx context.Context, admission domain.CordonedCheckAdmission, capabilities domain.CapabilitySnapshot,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	return tx.requireConformantDeclaration(ctx, conformanceSubject{
		label:            fmt.Sprintf("cordoned check %q", admission.InvocationID),
		host:             admission.ExecutionHostID,
		class:            admission.IsolationClass,
		digest:           admission.BackendConfigurationDigest,
		capabilities:     capabilities,
		perConfiguration: true,
	}, backendConformanceMint)
}

func admissionHost(admission domain.ExecutionAdmission) domain.ExecutionHostID {
	return admission.Host()
}

func (tx *ReadTx) RequireUncordonedHost(ctx context.Context, admission domain.ExecutionAdmission) error {
	return tx.requireUncordonedHost(
		ctx, admission.InvocationID, domain.RunnerBackendClass(admission.Backend), admission.Host())
}

func (tx *ReadTx) requireUncordonedHost(
	ctx context.Context, invocation domain.InvocationID, class domain.RunnerBackendClass, id domain.ExecutionHostID,
) error {
	if !class.Uncordoned() {
		return nil
	}
	host, err := tx.ExecutionHost(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("admission %q on host %q, which has no record: %w",
			invocation, id, domain.ErrUncordonedOnDaemonOwnerHost)
	}
	if err != nil {
		return err
	}
	if host.RunAccount.DaemonOwner {
		return fmt.Errorf("admission %q on host %q: %w",
			invocation, host.ID, domain.ErrUncordonedOnDaemonOwnerHost)
	}
	return nil
}

type conformanceSubject struct {
	label            string
	host             domain.ExecutionHostID
	class            domain.RunnerBackendClass
	digest           domain.Digest
	capabilities     domain.CapabilitySnapshot
	perConfiguration bool
}

func (tx *ReadTx) requireConformantDeclaration(
	ctx context.Context, subject conformanceSubject, gate backendConformanceGate,
) error {
	var (
		record domain.BackendConformance
		found  bool
		err    error
	)
	if subject.perConfiguration {
		record, found, err = tx.LatestConfigurationConformance(ctx, subject.host, subject.class, subject.digest)
	} else {
		record, found, err = tx.LatestBackendConformance(ctx, subject.host, subject.class)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", subject.label, err)
	}
	if !found {
		return fmt.Errorf("%s backend %q host %q configuration %s: %w",
			subject.label, subject.class, subject.host, subject.digest, ErrBackendNotConformant)
	}
	if record.Outcome != domain.ConformancePassed {
		passed, recovered, err := tx.supersededSameConfigurationProof(ctx, subject, record, gate)
		if err != nil {
			return fmt.Errorf("%s: %w", subject.label, err)
		}
		if !recovered {
			return fmt.Errorf("%s backend %q conformance generation %d records %q: %w",
				subject.label, subject.class, record.Generation,
				record.Outcome, ErrBackendNotConformant)
		}
		record = passed
	}
	if !record.ConfigurationBound() {
		return fmt.Errorf("%s backend %q conformance generation %d: %w",
			subject.label, subject.class, record.Generation,
			domain.ErrConformanceConfigurationUnbound)
	}
	if subject.digest != record.ConfigurationDigest {
		return fmt.Errorf(
			"%s backend %q configuration %s differs from conformance generation %d configuration %s: %w",
			subject.label, subject.class, subject.digest,
			record.Generation, record.ConfigurationDigest,
			domain.ErrAdmissionConfigurationMismatch)
	}
	if excess := domain.ExcessCapabilities(subject.capabilities, record.Capabilities); len(excess) > 0 {
		return fmt.Errorf("%s backend %q claims %v beyond conformance generation %d: %w",
			subject.label, subject.class, excess, record.Generation,
			domain.ErrAdmissionExceedsConformance)
	}
	return nil
}

func (tx *ReadTx) supersededSameConfigurationProof(
	ctx context.Context,
	subject conformanceSubject,
	latest domain.BackendConformance,
	gate backendConformanceGate,
) (domain.BackendConformance, bool, error) {
	if gate != backendConformanceAuthenticate || !subject.perConfiguration {
		return domain.BackendConformance{}, false, nil
	}
	if latest.Outcome != domain.ConformanceSuperseded {
		return domain.BackendConformance{}, false, nil
	}
	if !latest.ConfigurationBound() ||
		latest.ConfigurationDigest != subject.digest {
		return domain.BackendConformance{}, false, nil
	}
	superseded, found, err := tx.latestConfigurationConformanceBefore(
		ctx, subject.host, subject.class, subject.digest, latest.Generation)
	if err != nil {
		return domain.BackendConformance{}, false, err
	}
	if !found || superseded.Outcome != domain.ConformancePassed ||
		superseded.ConfigurationDigest != subject.digest {
		return domain.BackendConformance{}, false, nil
	}
	return superseded, true, nil
}
