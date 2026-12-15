package signet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func WithUsageRefreshAge(age time.Duration) Option {
	return func(s *Service) { s.usageRefreshAge = age }
}

type UsagePoolSnapshot struct {
	AsOfRevision  int64          `json:"as_of_revision"`
	EntityVersion int64          `json:"entity_version"`
	Pool          UsagePoolUsage `json:"pool"`
}

type UsagePoolUsage struct {
	ID                     domain.UsagePoolID         `json:"id"`
	Provider               string                     `json:"provider"`
	MaxParallelExecutions  int                        `json:"max_parallel_executions"`
	MaxCallsPerSite        int                        `json:"max_calls_per_site"`
	AuthIdentityIDs        []domain.AuthIdentityID    `json:"auth_identity_ids"`
	Plan                   *string                    `json:"plan"`
	Collector              *domain.ClientEnrollmentID `json:"collector"`
	LastAttempt            *domain.CollectionAttempt  `json:"last_attempt"`
	Enrollments            []UsagePoolEnrollment      `json:"enrollments"`
	ModelWindows           []domain.ModelWindow       `json:"model_windows"`
	Windows                []UsageWindowReading       `json:"windows"`
	RecordedExhaustedMarks []domain.ExhaustedMark     `json:"recorded_exhausted_marks"`
}

type UsagePoolEnrollment struct {
	EnrollmentID   domain.ClientEnrollmentID `json:"enrollment_id"`
	AuthIdentityID domain.AuthIdentityID     `json:"auth_identity_id"`
	HarnessClient  domain.HarnessClientKind  `json:"harness_client"`
	Availability   *UsageAvailability        `json:"availability"`
}

type UsageAvailability struct {
	Answer     domain.AvailabilityAnswer `json:"answer"`
	ObservedAt time.Time                 `json:"observed_at"`
}

type UsageWindowReading struct {
	Window        string                    `json:"window"`
	EnrollmentID  domain.ClientEnrollmentID `json:"enrollment_id"`
	Generation    int                       `json:"generation"`
	Status        domain.WindowStatus       `json:"status"`
	UsedPercent   *int                      `json:"used_percent"`
	Quantity      *int64                    `json:"quantity"`
	Unit          *string                   `json:"unit"`
	ResetsAt      *time.Time                `json:"resets_at"`
	LengthSeconds *int64                    `json:"length_seconds"`
	ObservedAt    time.Time                 `json:"observed_at"`
	StaleAt       *time.Time                `json:"stale_at"`
}

type RoutingPolicySnapshot struct {
	AsOfRevision  int64             `json:"as_of_revision"`
	EntityVersion int64             `json:"entity_version"`
	Policy        RoutingPolicyWire `json:"policy"`
}

type RoutingPolicyWire struct {
	Revision          int                        `json:"revision"`
	Roles             []RoutingPolicyRoleWire    `json:"roles"`
	Source            domain.RoutingPolicySource `json:"source"`
	SetBy             string                     `json:"set_by"`
	SetAt             time.Time                  `json:"set_at"`
	LineupRevision    domain.Digest              `json:"lineup_revision"`
	DrainFirstAccount *domain.UsagePoolID        `json:"drain_first_account"`
}

type RoutingPolicyRoleWire struct {
	Role        domain.RoleName             `json:"role"`
	Enrollments []domain.ClientEnrollmentID `json:"enrollments"`
	Agents      []string                    `json:"agents"`
}

func renderRoutingPolicy(policy domain.RoutingPolicy) RoutingPolicyWire {
	roles := make([]RoutingPolicyRoleWire, 0, len(policy.Roles))
	for _, role := range policy.Roles {
		wire := RoutingPolicyRoleWire{Role: role.Role}
		if role.AgentsForm() {
			wire.Agents = slices.Clone(role.Agents)
		} else {
			wire.Enrollments = slices.Clone(role.Enrollments)
		}
		roles = append(roles, wire)
	}
	return RoutingPolicyWire{
		Revision: policy.Revision, Roles: roles, Source: policy.Source, SetBy: policy.SetBy, SetAt: policy.SetAt,
		LineupRevision: policy.LineupRevision, DrainFirstAccount: policy.DrainFirstAccount,
	}
}

func usagePoolSnapshots(
	ctx context.Context, tx *store.ReadTx, state store.ServerState, refreshAge time.Duration,
) ([]UsagePoolSnapshot, error) {
	pools, err := tx.ListUsagePools(ctx)
	if err != nil {
		return nil, fmt.Errorf("usage pools: %w", err)
	}
	records, err := tx.ListPoolUsageObservationSnapshots(ctx)
	if err != nil {
		return nil, fmt.Errorf("usage pools: %w", err)
	}
	recorded := make(map[domain.UsagePoolID]store.Snapshotted[domain.PoolUsageObservation], len(records))
	for _, record := range records {
		if err := validateSnapshot(state, record.Snapshot); err != nil {
			return nil, fmt.Errorf("usage pool %q: %w", record.Value.Pool, err)
		}
		recorded[record.Value.Pool] = record
	}
	enrollments, err := poolEnrollments(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("usage pools: %w", err)
	}
	out := make([]UsagePoolSnapshot, 0, len(pools))
	for _, pool := range pools {
		in := usagePoolInput{pool: pool, enrollments: enrollments[pool.ID].enrollments, identities: enrollments[pool.ID].identities}
		if record, ok := recorded[pool.ID]; ok {
			in.record = &record
		} else {
			collector, err := tx.DefaultPoolCollector(ctx, pool.ID)
			switch {
			case err == nil:
				in.defaultCollector = &collector
			case !errors.Is(err, store.ErrNotFound):
				return nil, fmt.Errorf("usage pool %q: %w", pool.ID, err)
			}
		}
		out = append(out, projectUsagePool(in, state.Revision, refreshAge))
	}
	return out, nil
}

type usagePoolInput struct {
	pool             domain.UsagePool
	record           *store.Snapshotted[domain.PoolUsageObservation]
	defaultCollector *domain.ClientEnrollmentID
	identities       []domain.AuthIdentityID
	enrollments      []domain.ClientEnrollment
}

func projectUsagePool(in usagePoolInput, revision int64, refreshAge time.Duration) UsagePoolSnapshot {
	snapshot := UsagePoolSnapshot{
		AsOfRevision: revision,
		Pool: UsagePoolUsage{
			ID: in.pool.ID, Provider: string(in.pool.Provider), MaxParallelExecutions: in.pool.MaxParallelExecutions,
			MaxCallsPerSite: in.pool.MaxCallsPerSite, AuthIdentityIDs: append([]domain.AuthIdentityID{}, in.identities...),
			Collector:   in.defaultCollector,
			Enrollments: []UsagePoolEnrollment{}, ModelWindows: []domain.ModelWindow{},
			Windows: []UsageWindowReading{}, RecordedExhaustedMarks: []domain.ExhaustedMark{},
		},
	}
	var answers []domain.EnrollmentAvailability
	if record := in.record; record != nil {
		snapshot.AsOfRevision, snapshot.EntityVersion = record.Snapshot.AsOfRevision, record.Snapshot.EntityVersion
		observation := record.Value
		snapshot.Pool.Plan, snapshot.Pool.Collector = observation.Plan, &observation.Collector
		snapshot.Pool.LastAttempt = observation.LastAttempt
		snapshot.Pool.ModelWindows = nonNilSlice(observation.ModelWindows)
		for _, reading := range observation.Windows {
			snapshot.Pool.Windows = append(snapshot.Pool.Windows, usageWindowReading(reading, refreshAge))
		}
		snapshot.Pool.RecordedExhaustedMarks = nonNilSlice(observation.RecordedExhaustedMarks())
		answers = observation.Enrollments
	}
	for _, enrollment := range in.enrollments {
		entry := UsagePoolEnrollment{
			EnrollmentID: enrollment.ID, AuthIdentityID: enrollment.AuthIdentityID,
			HarnessClient: enrollment.HarnessClient,
		}
		for _, answer := range answers {
			if answer.EnrollmentID == enrollment.ID {
				entry.Availability = &UsageAvailability{Answer: answer.Answer, ObservedAt: answer.ObservedAt}
			}
		}
		snapshot.Pool.Enrollments = append(snapshot.Pool.Enrollments, entry)
	}
	return snapshot
}

type poolMembers struct {
	identities  []domain.AuthIdentityID
	enrollments []domain.ClientEnrollment
}

func poolEnrollments(
	ctx context.Context, tx *store.ReadTx,
) (map[domain.UsagePoolID]poolMembers, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	byPool := make(map[domain.UsagePoolID]poolMembers)
	for _, identity := range identities {
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return nil, err
		}
		pool := identity.EffectiveUsagePool()
		members := byPool[pool]
		members.identities = append(members.identities, identity.ID)
		members.enrollments = append(members.enrollments, enrollments...)
		byPool[pool] = members
	}
	for _, members := range byPool {
		slices.Sort(members.identities)
		slices.SortFunc(members.enrollments, func(left, right domain.ClientEnrollment) int {
			return cmp.Compare(left.ID, right.ID)
		})
	}
	return byPool, nil
}

func usageWindowReading(reading domain.WindowReading, refreshAge time.Duration) UsageWindowReading {
	wire := UsageWindowReading{
		Window: reading.Window, EnrollmentID: reading.EnrollmentID, Generation: reading.Generation,
		Status: reading.Status, UsedPercent: reading.UsedPercent, Quantity: reading.Quantity,
		Unit: reading.Unit, ResetsAt: reading.ResetsAt, ObservedAt: reading.ObservedAt,
		StaleAt: reading.ResetsAt,
	}
	if reading.Length != nil {
		wire.LengthSeconds = new(int64(*reading.Length / time.Second))
	}
	if refreshAge > 0 {
		if aged := reading.ObservedAt.Add(refreshAge); wire.StaleAt == nil || aged.Before(*wire.StaleAt) {
			wire.StaleAt = &aged
		}
	}
	return wire
}

func currentRoutingPolicySnapshot(
	ctx context.Context, tx *store.ReadTx, state store.ServerState,
) (*RoutingPolicySnapshot, error) {
	policy, err := tx.CurrentRoutingPolicy(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("routing policy: %w", err)
	}
	return &RoutingPolicySnapshot{
		AsOfRevision: state.Revision, EntityVersion: int64(policy.Revision),
		Policy: renderRoutingPolicy(policy),
	}, nil
}
