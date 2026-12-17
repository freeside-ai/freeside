package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const selectExecutionHostSQL = `
SELECT id, name, run_account_name, run_account_daemon_owner, reach_address, reach_host_key, cordoned_count_override
FROM execution_hosts`

func (tx *ReadTx) ExecutionHost(ctx context.Context, id domain.ExecutionHostID) (domain.ExecutionHost, error) {
	host, err := tx.scanExecutionHost(ctx, tx.tx.QueryRowContext(ctx, selectExecutionHostSQL+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ExecutionHost{}, fmt.Errorf("execution host %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return domain.ExecutionHost{}, fmt.Errorf("get execution host %q: %w", id, err)
	}
	return host, nil
}

func (tx *ReadTx) ListExecutionHosts(ctx context.Context) ([]domain.ExecutionHost, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT id FROM execution_hosts ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list execution hosts: %w", err)
	}
	var ids []domain.ExecutionHostID
	for rows.Next() {
		var id domain.ExecutionHostID
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list execution hosts: %w", err)
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list execution hosts: %w", err)
	}
	hosts := make([]domain.ExecutionHost, 0, len(ids))
	for _, id := range ids {
		host, err := tx.ExecutionHost(ctx, id)
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

func (tx *ReadTx) scanExecutionHost(ctx context.Context, row *sql.Row) (domain.ExecutionHost, error) {
	var (
		host             domain.ExecutionHost
		accountName      sql.NullString
		daemonOwner      bool
		address, hostKey sql.NullString
		override         sql.NullInt64
	)
	if err := row.Scan(&host.ID, &host.Name, &accountName, &daemonOwner, &address, &hostKey, &override); err != nil {
		return domain.ExecutionHost{}, err
	}
	host.RunAccount = domain.HostRunAccount{DaemonOwner: daemonOwner}
	if accountName.Valid {
		host.RunAccount.Name = &accountName.String
	}
	if address.Valid || hostKey.Valid {
		host.Reach = &domain.HostReach{Address: address.String, HostKey: hostKey.String}
	}
	if override.Valid {
		count := int(override.Int64)
		host.CordonedCountOverride = &count
	}
	conditions, err := tx.executionHostConditions(ctx, host.ID)
	if err != nil {
		return domain.ExecutionHost{}, err
	}
	host.Conditions = conditions
	if err := host.Validate(); err != nil {
		return domain.ExecutionHost{}, err
	}
	return host, nil
}

func (tx *ReadTx) executionHostConditions(
	ctx context.Context, id domain.ExecutionHostID,
) ([]domain.HostObservedCondition, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT condition, since FROM execution_host_conditions WHERE host_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("execution host %q conditions: %w", id, err)
	}
	conditions := []domain.HostObservedCondition{}
	for rows.Next() {
		var condition, since string
		if err := rows.Scan(&condition, &since); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("execution host %q conditions: %w", id, err)
		}
		at, err := parseTime(since)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("execution host %q condition %q since: %w", id, condition, err)
		}
		conditions = append(conditions, domain.HostObservedCondition{
			Condition: domain.ExecutionHostCondition(condition), Since: at,
		})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("execution host %q conditions: %w", id, err)
	}
	sortExecutionHostConditions(conditions)
	return conditions, nil
}

func sortExecutionHostConditions(conditions []domain.HostObservedCondition) {
	slices.SortFunc(conditions, func(a, b domain.HostObservedCondition) int {
		return cmp.Compare(
			slices.Index(domain.AllExecutionHostConditions, a.Condition),
			slices.Index(domain.AllExecutionHostConditions, b.Condition))
	})
}

func (tx *WriteTx) AddExecutionHost(ctx context.Context, host domain.ExecutionHost) error {
	if err := host.Validate(); err != nil {
		return fmt.Errorf("add execution host: %w", err)
	}
	var taken bool
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM execution_hosts WHERE id = ? OR name = ?)`, host.ID, host.Name).
		Scan(&taken); err != nil {
		return fmt.Errorf("add execution host %q: %w", host.ID, err)
	}
	if taken {
		return fmt.Errorf("add execution host %q named %q: %w", host.ID, host.Name, domain.ErrExecutionHostExists)
	}
	var address, hostKey any
	if host.Reach != nil {
		address, hostKey = host.Reach.Address, host.Reach.HostKey
	}
	if _, err := tx.tx.ExecContext(ctx, `
INSERT INTO execution_hosts (id, name, run_account_name, run_account_daemon_owner, reach_address, reach_host_key, cordoned_count_override)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		host.ID, host.Name, host.RunAccount.Name, host.RunAccount.DaemonOwner, address, hostKey,
		host.CordonedCountOverride); err != nil {
		return fmt.Errorf("add execution host %q: %w", host.ID, err)
	}
	for _, observed := range host.Conditions {
		if err := tx.insertExecutionHostCondition(ctx, host.ID, observed); err != nil {
			return fmt.Errorf("add execution host %q: %w", host.ID, err)
		}
	}
	return nil
}

var ErrExecutionHostHoldsLaunch = errors.New("execution host holds a launch")

func (tx *WriteTx) RemoveExecutionHost(ctx context.Context, id domain.ExecutionHostID, now time.Time) error {
	if id == domain.DaemonHostID {
		return fmt.Errorf("remove execution host %q: %w", id, domain.ErrDaemonHostRemoval)
	}
	held, err := tx.ExecutionHostLaunches(ctx, id)
	if err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	if len(held) > 0 {
		return fmt.Errorf("remove execution host %q: %w: %s", id, ErrExecutionHostHoldsLaunch, held[0].InvocationID)
	}
	checks, err := tx.openCordonedChecks(ctx)
	if err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	for _, check := range checks {
		if check.ExecutionHostID == id {
			return fmt.Errorf("remove execution host %q: %w: %s", id, ErrExecutionHostHoldsLaunch, check.InvocationID)
		}
	}
	if err := tx.endHostSignIns(ctx, id, now); err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `DELETE FROM execution_host_conditions WHERE host_id = ?`, id); err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	result, err := tx.tx.ExecContext(ctx, `DELETE FROM execution_hosts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("remove execution host %q: %w", id, err)
	}
	if removed == 0 {
		return fmt.Errorf("remove execution host %q: %w", id, ErrNotFound)
	}
	return nil
}

const hostLaunchCandidatesSQL = `
SELECT admission.invocation_id
FROM execution_admissions AS admission
JOIN outbox AS dispatch
    ON dispatch.idempotency_key = admission.invocation_id
WHERE admission.execution_host_id = ?
  AND dispatch.status IN ('pending', 'dispatching', 'dispatched')`

func (tx *ReadTx) ExecutionHostLaunches(
	ctx context.Context, id domain.ExecutionHostID,
) ([]domain.ExecutionAdmission, error) {
	candidates, err := queryIDs[domain.InvocationID](ctx, tx, hostLaunchCandidatesSQL, id)
	if err != nil {
		return nil, fmt.Errorf("list the host's launches: %w", err)
	}
	var held []domain.ExecutionAdmission
	for _, invocation := range candidates {
		terminal, err := tx.executionTerminal(ctx, invocation)
		if err != nil {
			return nil, err
		}
		if terminal {
			continue
		}
		admission, err := tx.GetExecutionAdmissionRecord(ctx, invocation)
		if err != nil {
			return nil, err
		}
		if admission.Host() == id {
			held = append(held, admission)
		}
	}
	slices.SortFunc(held, func(a, b domain.ExecutionAdmission) int {
		return cmp.Compare(a.InvocationID, b.InvocationID)
	})
	return held, nil
}

func (tx *WriteTx) SetExecutionHostCondition(
	ctx context.Context, id domain.ExecutionHostID, condition domain.ExecutionHostCondition, since time.Time,
) (bool, error) {
	host, err := tx.ExecutionHost(ctx, id)
	if err != nil {
		return false, fmt.Errorf("set execution host condition: %w", err)
	}
	if slices.ContainsFunc(host.Conditions, func(o domain.HostObservedCondition) bool { return o.Condition == condition }) {
		return false, nil
	}
	observed := domain.HostObservedCondition{Condition: condition, Since: since}
	host.Conditions = append(host.Conditions, observed)
	sortExecutionHostConditions(host.Conditions)
	if err := host.Validate(); err != nil {
		return false, fmt.Errorf("set execution host condition: %w", err)
	}
	if err := tx.insertExecutionHostCondition(ctx, id, observed); err != nil {
		return false, fmt.Errorf("set execution host condition: %w", err)
	}
	return true, nil
}

func (tx *WriteTx) ClearExecutionHostCondition(
	ctx context.Context, id domain.ExecutionHostID, condition domain.ExecutionHostCondition,
) (bool, error) {
	if err := condition.Validate(); err != nil {
		return false, fmt.Errorf("clear execution host condition: %w", err)
	}
	if _, err := tx.ExecutionHost(ctx, id); err != nil {
		return false, fmt.Errorf("clear execution host condition: %w", err)
	}
	result, err := tx.tx.ExecContext(ctx,
		`DELETE FROM execution_host_conditions WHERE host_id = ? AND condition = ?`, id, condition)
	if err != nil {
		return false, fmt.Errorf("clear execution host %q condition %q: %w", id, condition, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear execution host %q condition %q: %w", id, condition, err)
	}
	return removed > 0, nil
}

func (tx *WriteTx) SetExecutionHostCordonedCountOverride(
	ctx context.Context, id domain.ExecutionHostID, override *int,
) (bool, error) {
	host, err := tx.ExecutionHost(ctx, id)
	if err != nil {
		return false, fmt.Errorf("set execution host cordoned count override: %w", err)
	}
	unchanged := (host.CordonedCountOverride == nil) == (override == nil) &&
		(override == nil || *host.CordonedCountOverride == *override)
	host.CordonedCountOverride = override
	if err := host.Validate(); err != nil {
		return false, fmt.Errorf("set execution host cordoned count override: %w", err)
	}
	if unchanged {
		return false, nil
	}
	if _, err := tx.tx.ExecContext(ctx,
		`UPDATE execution_hosts SET cordoned_count_override = ? WHERE id = ?`, override, id); err != nil {
		return false, fmt.Errorf("set execution host %q cordoned count override: %w", id, err)
	}
	return true, nil
}

func (tx *WriteTx) insertExecutionHostCondition(
	ctx context.Context, id domain.ExecutionHostID, observed domain.HostObservedCondition,
) error {
	if _, err := tx.tx.ExecContext(ctx,
		`INSERT INTO execution_host_conditions (host_id, condition, since) VALUES (?, ?, ?)`,
		id, observed.Condition, formatTime(observed.Since)); err != nil {
		return fmt.Errorf("execution host %q condition %q: %w", id, observed.Condition, err)
	}
	return nil
}
