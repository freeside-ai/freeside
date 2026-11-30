package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// Cordoned check admissions and verification commands (migration 0156,
// issue #3627). A verification that runs its recipe as check launches is
// admitted once, before any command runs, and the admission holds one place
// in its host's cordoned count, beside the cordoned writers there, until the
// engine records that every check it ran has a proven end. The rows are
// daemon-internal.

const (
	selectCordonedCheckSQL = `
SELECT invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
       operating_mode, commands, admitted_at, ended_at
FROM cordoned_check_admissions`
	putCordonedCheckSQL = `
INSERT INTO cordoned_check_admissions
    (invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
     operating_mode, commands, admitted_at, ended_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, NULL)
ON CONFLICT (invocation_id) DO UPDATE SET
    run_id = excluded.run_id, isolation_class = excluded.isolation_class,
    execution_host_id = excluded.execution_host_id,
    backend_configuration_digest = excluded.backend_configuration_digest,
    operating_mode = excluded.operating_mode, commands = excluded.commands,
    admitted_at = excluded.admitted_at, ended_at = NULL`
	endCordonedCheckSQL = `
UPDATE cordoned_check_admissions SET ended_at = ?2 WHERE invocation_id = ?1 AND ended_at IS NULL`
	putVerificationCommandSQL = `
INSERT INTO verification_commands (invocation_id, ordinal, run_id, room, isolation_class, execution_host_id)
VALUES (?1, ?2, ?3, ?4, ?5, ?6)
ON CONFLICT (invocation_id, ordinal) DO NOTHING`
	listRunVerificationCommandsSQL = `
SELECT invocation_id, ordinal, run_id, room, isolation_class, execution_host_id
FROM verification_commands WHERE run_id = ? ORDER BY rowid`
)

// CordonedCheckOffer is one host a verification's checks can run on: the
// admission built for it, and the live declaration of the backend there.
type CordonedCheckOffer struct {
	Admission    domain.CordonedCheckAdmission
	Capabilities domain.CapabilitySnapshot
}

// CordonedCheckOffers is what a caller hands the admitting write for a
// verification's checks, as AdmissionOffers is for a writer: one offer for
// each host they can run on, which differ only in the host and its
// configuration digest, and the hosts the caller found closed.
type CordonedCheckOffers struct {
	Offers []CordonedCheckOffer
	Closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition
}

func (o CordonedCheckOffers) validate() error {
	if len(o.Offers) == 0 {
		return fmt.Errorf("no admission offered: %w", ErrInvalidAdmissionOffers)
	}
	hosts := make(map[domain.ExecutionHostID]bool, len(o.Offers)+len(o.Closed))
	first := o.Offers[0].Admission
	for _, offer := range o.Offers {
		admission := offer.Admission
		if err := admission.Validate(); err != nil {
			return err
		}
		if admission.EndedAt != nil {
			return fmt.Errorf("%q names an end: %w", admission.InvocationID, domain.ErrInvalidCordonedCheck)
		}
		if admission.InvocationID != first.InvocationID || admission.RunID != first.RunID ||
			admission.IsolationClass != first.IsolationClass || admission.OperatingMode != first.OperatingMode || admission.Commands != first.Commands ||
			!admission.AdmittedAt.Equal(first.AdmittedAt) || hosts[admission.ExecutionHostID] {
			return fmt.Errorf("offer on host %q: %w", admission.ExecutionHostID, ErrInvalidAdmissionOffers)
		}
		hosts[admission.ExecutionHostID] = true
	}
	for host, conditions := range o.Closed {
		if host == "" || hosts[host] || len(conditions) == 0 {
			return fmt.Errorf("closed host %q empty, offered, or closed for no condition: %w",
				host, ErrInvalidAdmissionOffers)
		}
	}
	return nil
}

func (o CordonedCheckOffers) offerOn(host domain.ExecutionHostID) (CordonedCheckOffer, bool) {
	for _, offer := range o.Offers {
		if offer.Admission.ExecutionHostID == host {
			return offer, true
		}
	}
	return CordonedCheckOffer{}, false
}

// ErrCordonedCheckClassChanged refuses a verification whose open check
// admission names another class than the one it now needs. The caller
// releases that admission once its checks have proven ends, then asks again.
var ErrCordonedCheckClassChanged = errors.New("the verification holds its place under another class")

// ErrCordonedCheckProofLost refuses a verification whose open check admission
// names a configuration that no longer passes its host's proof, joined to the
// proof's own refusal. That configuration may never be proven again, so
// waiting may not help. The caller releases that admission once its checks
// have proven ends, then asks again.
var ErrCordonedCheckProofLost = errors.New("the configuration the verification holds its place under lost its proof")

// AdmitCordonedCheck admits a verification's checks on the one host that
// admission names. AdmitCheckOffers is the gate.
func (tx *WriteTx) AdmitCordonedCheck(
	ctx context.Context, admission domain.CordonedCheckAdmission, capabilities domain.CapabilitySnapshot,
) (domain.CordonedCheckAdmission, error) {
	return tx.AdmitCheckOffers(ctx, CordonedCheckOffers{
		Offers: []CordonedCheckOffer{{Admission: admission, Capabilities: capabilities}},
	})
}

// AdmitCheckOffers admits a verification's checks on one of the hosts offers
// names, or returns the admission that already holds the verification's
// place. Tier A: it is where a check is granted its class and host. What it
// re-checks, in the admitting transaction, of the admission it returns:
//
//   - each offer validates, names no end, and is of one class that runs under
//     the cordon;
//   - for an uncordoned class, the host's current record names a run account
//     that isn't the daemon owner's (requireUncordonedHost);
//   - under unattended operation, the host's current durable proof of the
//     class passes for the admission's configuration digest and
//     covers capabilities, the backend's live declaration (the mint gate a
//     writer's admission passes). A held place meets it when either its
//     stored mode or the offer for its host is unattended, so a place
//     admitted under attended_dev doesn't escape the proof once the daemon
//     runs unattended;
//   - for a new admission, or one whose earlier place has ended, the host is
//     open, under no memory pressure, and has room in its cordoned count, and
//     no older cordoned launch waits ahead (chooseLaunchHost, the writer's
//     rule), or it returns *domain.CordonedLaunchCapError;
//   - for a new admission of a class that needs the Simulator or the desktop,
//     no other run holds it there (RequireSimulatorFree,
//     RequireDesktopControlFree).
//
// An open admission for the verification is the restart case: it keeps its
// place, its recorded host, and its class whatever the count and the memory
// pressure are now, as a writer's held place does, and the stored record is
// returned in place of an offer. One of another class than offers names is
// refused with ErrCordonedCheckClassChanged, and one whose host isn't offered
// waits for that host. One whose own configuration the proof refuses is
// refused with ErrCordonedCheckProofLost too, and no offer's proof stands in
// for it. A refusal never changes an open admission. An ended one is reopened
// under the new admission's fields. A grant ends the verification's
// cordoned_launch wait.
func (tx *WriteTx) AdmitCheckOffers(
	ctx context.Context, offers CordonedCheckOffers,
) (domain.CordonedCheckAdmission, error) {
	if err := offers.validate(); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admit cordoned check: %w", err)
	}
	asked := offers.Offers[0].Admission
	fail := func(err error) (domain.CordonedCheckAdmission, error) {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admit cordoned check %q: %w", asked.InvocationID, err)
	}
	stored, found, err := tx.CordonedCheckAdmission(ctx, asked.InvocationID)
	if err != nil {
		return fail(err)
	}
	if found && stored.RunID != asked.RunID {
		return fail(fmt.Errorf("it is run %q's, not %q: %w", stored.RunID, asked.RunID, domain.ErrParentKeyMismatch))
	}
	held := found && stored.EndedAt == nil
	if held && stored.IsolationClass != asked.IsolationClass {
		return fail(fmt.Errorf("held as %q, asked as %q: %w",
			stored.IsolationClass, asked.IsolationClass, ErrCordonedCheckClassChanged))
	}
	if held {
		if _, offered := offers.offerOn(stored.ExecutionHostID); !offered {
			closed := offers.Closed[stored.ExecutionHostID]
			if len(closed) == 0 {
				closed = []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable}
			}
			return fail(errors.Join(ErrUncordonedUnplaced, &domain.CordonedLaunchCapError{
				Hold: domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{{
					HostID: stored.ExecutionHostID, Conditions: closed,
				}}},
			}))
		}
	}
	admission := stored
	var refusal error
	if !held {
		if admission, refusal, err = tx.placeCheck(ctx, offers); err != nil {
			return fail(err)
		}
	}
	offer, _ := offers.offerOn(admission.ExecutionHostID)
	if err := tx.requireUncordonedHost(
		ctx, admission.InvocationID, admission.IsolationClass, admission.ExecutionHostID); err != nil {
		return fail(err)
	}
	if err := tx.requireCordonedCheckConformant(ctx, admission, offer.Capabilities); err != nil {
		if held && ConformanceRefusal(err) {
			err = errors.Join(ErrCordonedCheckProofLost, err)
		}
		return fail(err)
	}
	if held {
		// The stored row names no proved configuration when it was admitted
		// attended, so an unattended caller's own offer is what must pass.
		if stored.OperatingMode != domain.ModeUnattended {
			if err := tx.requireCordonedCheckConformant(ctx, offer.Admission, offer.Capabilities); err != nil {
				return fail(err)
			}
		}
		return stored, nil
	}
	if refusal != nil {
		return fail(refusal)
	}
	if err := tx.RequireSimulatorFree(
		ctx, admission.IsolationClass, admission.ExecutionHostID, admission.InvocationID); err != nil {
		return fail(err)
	}
	if err := tx.RequireDesktopControlFree(
		ctx, admission.IsolationClass, admission.ExecutionHostID, admission.InvocationID); err != nil {
		return fail(err)
	}
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, admission.InvocationID); err != nil {
		return fail(fmt.Errorf("end its wait: %w", err))
	}
	if _, err := tx.tx.ExecContext(ctx, putCordonedCheckSQL,
		admission.InvocationID, admission.RunID, admission.IsolationClass, admission.ExecutionHostID,
		admission.BackendConfigurationDigest, admission.OperatingMode, admission.Commands,
		formatTime(admission.AdmittedAt),
	); err != nil {
		return fail(err)
	}
	return admission, nil
}

// placeCheck chooses the host a new check admission runs on, by the writer's
// rule (chooseLaunchHost). When no offer passes its host's proof it is the
// first offer, which the conformance gate then refuses as not proven.
func (tx *WriteTx) placeCheck(
	ctx context.Context, offers CordonedCheckOffers,
) (domain.CordonedCheckAdmission, error, error) {
	first := offers.Offers[0].Admission
	hosts := make([]domain.ExecutionHostID, 0, len(offers.Offers))
	for _, offer := range offers.Offers {
		hosts = append(hosts, offer.Admission.ExecutionHostID)
	}
	choice, err := tx.chooseLaunchHost(ctx, hostCandidates{
		invocation: first.InvocationID, run: first.RunID, class: first.IsolationClass, admittedAt: first.AdmittedAt,
		hosts: hosts, closed: offers.Closed,
		proof: func(host domain.ExecutionHostID) error {
			offer, _ := offers.offerOn(host)
			return tx.requireCordonedCheckConformant(ctx, offer.Admission, offer.Capabilities)
		},
	})
	if err != nil {
		return domain.CordonedCheckAdmission{}, nil, err
	}
	if choice.host == "" {
		return first, nil, nil
	}
	offer, _ := offers.offerOn(choice.host)
	return offer.Admission, choice.refusal, nil
}

// EndCordonedCheck ends the verification's admission, so its place frees.
// The caller records it only once every check the verification ran has a
// proven end. Ending an admission that has none, or one already ended, is
// a no-op.
func (tx *WriteTx) EndCordonedCheck(ctx context.Context, invocation domain.InvocationID, at time.Time) error {
	if _, err := tx.tx.ExecContext(ctx, endCordonedCheckSQL, invocation, formatTime(at)); err != nil {
		return fmt.Errorf("end cordoned check %q: %w", invocation, err)
	}
	return nil
}

// CordonedCheckAdmission returns the verification's admission, if any. A
// stored row that fails validation fails the read.
func (tx *ReadTx) CordonedCheckAdmission(
	ctx context.Context, invocation domain.InvocationID,
) (domain.CordonedCheckAdmission, bool, error) {
	admission, err := scanCordonedCheck(tx.tx.QueryRowContext(ctx, selectCordonedCheckSQL+` WHERE invocation_id = ?`, invocation))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CordonedCheckAdmission{}, false, nil
	}
	if err != nil {
		return domain.CordonedCheckAdmission{}, false, fmt.Errorf("read cordoned check %q: %w", invocation, err)
	}
	return admission, true, nil
}

// ListOpenCordonedChecks returns every check admission that holds a place,
// for the end-of-task release.
func (tx *ReadTx) ListOpenCordonedChecks(ctx context.Context) ([]domain.CordonedCheckAdmission, error) {
	return tx.openCordonedChecks(ctx)
}

// openCordonedChecks returns every check admission that holds a place.
func (tx *ReadTx) openCordonedChecks(ctx context.Context) ([]domain.CordonedCheckAdmission, error) {
	rows, err := tx.tx.QueryContext(ctx, selectCordonedCheckSQL+` WHERE ended_at IS NULL ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("list open cordoned checks: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var open []domain.CordonedCheckAdmission
	for rows.Next() {
		admission, err := scanCordonedCheck(rows)
		if err != nil {
			return nil, fmt.Errorf("list open cordoned checks: %w", err)
		}
		open = append(open, admission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open cordoned checks: %w", err)
	}
	return open, nil
}

func scanCordonedCheck(row interface{ Scan(...any) error }) (domain.CordonedCheckAdmission, error) {
	var (
		admission         domain.CordonedCheckAdmission
		admittedAt        string
		endedAt           sql.NullString
		class, host, mode string
	)
	if err := row.Scan(&admission.InvocationID, &admission.RunID, &class, &host,
		&admission.BackendConfigurationDigest, &mode, &admission.Commands, &admittedAt, &endedAt); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	admission.IsolationClass = domain.RunnerBackendClass(class)
	admission.ExecutionHostID = domain.ExecutionHostID(host)
	admission.OperatingMode = domain.OperatingMode(mode)
	var err error
	if admission.AdmittedAt, err = parseTime(admittedAt); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admitted_at: %w", err)
	}
	if endedAt.Valid {
		ended, err := parseTime(endedAt.String)
		if err != nil {
			return domain.CordonedCheckAdmission{}, fmt.Errorf("ended_at: %w", err)
		}
		admission.EndedAt = &ended
	}
	if err := admission.Validate(); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	return admission, nil
}

// RecordVerificationCommands records where each command of a verification
// ran. The engine derives commands from the verifier's report in the
// transaction that stores the report's verdict. A verification's rows are
// written once: a replay of the same verdict writes nothing new.
func (tx *WriteTx) RecordVerificationCommands(ctx context.Context, commands []domain.VerificationCommand) error {
	for _, command := range commands {
		if err := command.Validate(); err != nil {
			return fmt.Errorf("record verification command: %w", err)
		}
		if _, err := tx.tx.ExecContext(ctx, putVerificationCommandSQL,
			command.InvocationID, command.Ordinal, command.RunID, command.Room,
			command.IsolationClass, command.ExecutionHostID,
		); err != nil {
			return fmt.Errorf("record verification %q command %d: %w", command.InvocationID, command.Ordinal, err)
		}
	}
	return nil
}

// ListRunVerificationCommands returns the commands of every verification of
// run, in the order they were recorded. A stored row that fails validation
// fails the read.
func (tx *ReadTx) ListRunVerificationCommands(
	ctx context.Context, run domain.RunID,
) ([]domain.VerificationCommand, error) {
	rows, err := tx.tx.QueryContext(ctx, listRunVerificationCommandsSQL, run)
	if err != nil {
		return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var commands []domain.VerificationCommand
	for rows.Next() {
		var (
			command     domain.VerificationCommand
			class, host sql.NullString
		)
		if err := rows.Scan(&command.InvocationID, &command.Ordinal, &command.RunID, &command.Room, &class, &host); err != nil {
			return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
		}
		if class.Valid {
			command.IsolationClass = new(domain.RunnerBackendClass(class.String))
		}
		if host.Valid {
			command.ExecutionHostID = new(domain.ExecutionHostID(host.String))
		}
		if err := command.Validate(); err != nil {
			return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
		}
		commands = append(commands, command)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
	}
	return commands, nil
}
