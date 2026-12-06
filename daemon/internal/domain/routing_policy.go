package domain

import (
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type RoutingPolicySource string

const (
	RoutingPolicySourceCLISet    RoutingPolicySource = "cli_routing_set"
	RoutingPolicySourceClientSet RoutingPolicySource = "client_routing_set"
)

var AllRoutingPolicySources = []RoutingPolicySource{RoutingPolicySourceCLISet, RoutingPolicySourceClientSet}

func (s RoutingPolicySource) valid() bool {
	switch s {
	case RoutingPolicySourceCLISet, RoutingPolicySourceClientSet:
		return true
	default:
		return false
	}
}

type RoutingPolicyRole struct {
	Role        RoleName             `json:"role"`
	Enrollments []ClientEnrollmentID `json:"enrollments,omitempty"`
	Agents      []string             `json:"agents,omitempty"`
}

func (r RoutingPolicyRole) AgentsForm() bool { return len(r.Agents) > 0 }

func CanonicalRoutingPolicyRoles(roles []RoutingPolicyRole) ([]RoutingPolicyRole, error) {
	if len(roles) == 0 {
		return nil, ErrRoutingPolicyNoRoles
	}
	byRole := make(map[RoleName]RoutingPolicyRole, len(roles))
	for i, role := range roles {
		if !role.Role.TaskLineEligible() {
			return nil, fmt.Errorf("routing policy role %d: %w", i+1, ErrTaskLineRoleIneligible)
		}
		if _, seen := byRole[role.Role]; seen {
			return nil, fmt.Errorf("routing policy role %d (%s): %w", i+1, role.Role, ErrRoutingPolicyRoleRepeated)
		}
		if err := validateRoutingPolicyOrder(role); err != nil {
			return nil, fmt.Errorf("routing policy role %d (%s): %w", i+1, role.Role, err)
		}
		byRole[role.Role] = role
	}
	canonical := make([]RoutingPolicyRole, 0, len(roles))
	for _, name := range TaskLineRoles {
		if role, ok := byRole[name]; ok {
			canonical = append(canonical, RoutingPolicyRole{
				Role: name, Enrollments: slices.Clone(role.Enrollments), Agents: slices.Clone(role.Agents),
			})
		}
	}
	return canonical, nil
}

func validateRoutingPolicyOrder(role RoutingPolicyRole) error {
	switch {
	case len(role.Enrollments) == 0 && len(role.Agents) == 0:
		return ErrRoutingPolicyOrderEmpty
	case len(role.Enrollments) > 0 && len(role.Agents) > 0:
		return ErrRoutingPolicyFormMixed
	}
	for j, enrollment := range role.Enrollments {
		if enrollment == "" || !ValidLaunchOptionValue(string(enrollment)) {
			return fmt.Errorf("enrollment %d: %w", j+1, ErrInvalidRoutingPolicyEnrollment)
		}
		if slices.Contains(role.Enrollments[:j], enrollment) {
			return fmt.Errorf("enrollment %d: %w", j+1, ErrRoutingPolicyEnrollmentRepeated)
		}
	}
	for j, agent := range role.Agents {
		if !validAgentName(agent) {
			return fmt.Errorf("agent %d: %w", j+1, ErrInvalidAgentName)
		}
		if slices.Contains(role.Agents[:j], agent) {
			return fmt.Errorf("agent %d: %w", j+1, ErrRoutingPolicyAgentRepeated)
		}
	}
	return nil
}

func sameRoutingPolicyRoles(a, b []RoutingPolicyRole) bool {
	return slices.EqualFunc(a, b, func(x, y RoutingPolicyRole) bool {
		return x.Role == y.Role && slices.Equal(x.Enrollments, y.Enrollments) && slices.Equal(x.Agents, y.Agents)
	})
}

type RoutingPolicyInput struct {
	Roles             []RoutingPolicyRole
	Source            RoutingPolicySource
	SetBy             string
	LineupRevision    Digest
	DrainFirstAccount *UsagePoolID
}

type RoutingPolicy struct {
	Revision          int                 `json:"revision"`
	Roles             []RoutingPolicyRole `json:"roles"`
	Source            RoutingPolicySource `json:"source"`
	SetBy             string              `json:"set_by"`
	SetAt             time.Time           `json:"set_at"`
	LineupRevision    Digest              `json:"lineup_revision"`
	DrainFirstAccount *UsagePoolID        `json:"drain_first_account"`
}

func NewRoutingPolicy(in RoutingPolicyInput, revision int, setAt time.Time) (RoutingPolicy, error) {
	roles, err := CanonicalRoutingPolicyRoles(in.Roles)
	if err != nil {
		return RoutingPolicy{}, err
	}
	if i := slices.IndexFunc(roles, RoutingPolicyRole.AgentsForm); i >= 0 {
		return RoutingPolicy{}, fmt.Errorf("routing policy role %s: %w", roles[i].Role, ErrRoutingPolicyAgentsForm)
	}
	policy := RoutingPolicy{
		Revision: revision, Roles: roles, Source: in.Source, SetBy: in.SetBy,
		SetAt: setAt.UTC(), LineupRevision: in.LineupRevision,
		DrainFirstAccount: clonePtr(in.DrainFirstAccount),
	}
	if err := policy.Validate(); err != nil {
		return RoutingPolicy{}, err
	}
	return policy, nil
}

func (p RoutingPolicy) SameRule(roles []RoutingPolicyRole, drainFirst *UsagePoolID) bool {
	sameAccount := (p.DrainFirstAccount == nil) == (drainFirst == nil) &&
		(drainFirst == nil || *p.DrainFirstAccount == *drainFirst)
	return sameAccount && sameRoutingPolicyRoles(p.Roles, roles)
}

func (p RoutingPolicy) Validate() error {
	if p.Revision < 1 {
		return fmt.Errorf("routing policy revision %d: %w", p.Revision, ErrNonPositive)
	}
	canonical, err := CanonicalRoutingPolicyRoles(p.Roles)
	if err != nil {
		return fmt.Errorf("routing policy revision %d: %w", p.Revision, err)
	}
	if !sameRoutingPolicyRoles(canonical, p.Roles) {
		return fmt.Errorf("routing policy revision %d: %w", p.Revision, ErrRoutingPolicyNotCanonical)
	}
	if !p.Source.valid() {
		return fmt.Errorf("routing policy revision %d source %q: %w", p.Revision, p.Source, ErrInvalidRoutingPolicySource)
	}
	if p.SetBy == "" {
		return fmt.Errorf("routing policy revision %d set_by: %w", p.Revision, ErrEmptyField)
	}
	if p.SetAt.IsZero() {
		return fmt.Errorf("routing policy revision %d set_at: %w", p.Revision, ErrMissingTimestamp)
	}
	if p.SetAt.Location() != time.UTC {
		return fmt.Errorf("routing policy revision %d set_at: %w", p.Revision, ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(p.LineupRevision)) {
		return fmt.Errorf("routing policy revision %d lineup_revision %q: %w", p.Revision, p.LineupRevision, ErrInvalidDigest)
	}
	if p.DrainFirstAccount != nil && *p.DrainFirstAccount == "" {
		return fmt.Errorf("routing policy revision %d drain_first_account: %w", p.Revision, ErrEmptyID)
	}
	return nil
}
