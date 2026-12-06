package signet

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type AgentCatalog struct {
	LineupRevision *domain.Digest           `json:"lineup_revision"`
	Enrollments    []AgentCatalogEnrollment `json:"enrollments"`
	Lineup         []AgentCatalogLineupLine `json:"lineup"`
}

type AgentCatalogEnrollment struct {
	EnrollmentID  domain.ClientEnrollmentID `json:"enrollment_id"`
	HarnessClient domain.HarnessClientKind  `json:"harness_client"`
	Discovery     *AgentCatalogDiscovery    `json:"discovery"`
}

type AgentCatalogDiscovery struct {
	HarnessBuild string                   `json:"harness_build"`
	ObservedAt   time.Time                `json:"observed_at"`
	Models       []domain.DiscoveredModel `json:"models"`
}

type AgentCatalogLineupLine struct {
	Role      domain.RoleName          `json:"role"`
	Selection domain.TaskLineSelection `json:"selection"`
}

func AgentCatalogOf(tree agenttree.Tree, revision domain.Digest) (AgentCatalog, error) {
	catalog := AgentCatalog{
		LineupRevision: &revision,
		Lineup:         make([]AgentCatalogLineupLine, 0, len(domain.TaskLineRoles)),
	}
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return AgentCatalog{}, fmt.Errorf("agent catalog: %w", err)
	}
	for _, role := range domain.TaskLineRoles {
		bound, ok := lineup.Line(role)
		if !ok {
			continue
		}
		catalog.Lineup = append(catalog.Lineup, AgentCatalogLineupLine{Role: role, Selection: bound.TaskLineSelection()})
	}
	return catalog, nil
}

func agentCatalogSnapshot(ctx context.Context, tx *store.ReadTx, tree *AgentCatalog) (AgentCatalog, error) {
	catalog := AgentCatalog{Lineup: []AgentCatalogLineupLine{}}
	if tree != nil {
		catalog.LineupRevision, catalog.Lineup = tree.LineupRevision, tree.Lineup
	}
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return AgentCatalog{}, err
	}
	catalogs, err := tx.ListDiscoveredModelCatalogs(ctx)
	if err != nil {
		return AgentCatalog{}, err
	}
	discovered := make(map[domain.ClientEnrollmentID]domain.DiscoveredModelCatalog, len(catalogs))
	for _, record := range catalogs {
		discovered[record.EnrollmentID] = record
	}
	catalog.Enrollments = []AgentCatalogEnrollment{}
	for _, identity := range identities {
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return AgentCatalog{}, err
		}
		for _, enrollment := range enrollments {
			entry := AgentCatalogEnrollment{EnrollmentID: enrollment.ID, HarnessClient: enrollment.HarnessClient}
			if record, ok := discovered[enrollment.ID]; ok {
				entry.Discovery = &AgentCatalogDiscovery{
					HarnessBuild: record.HarnessBuild, ObservedAt: record.ObservedAt, Models: record.Models,
				}
			}
			catalog.Enrollments = append(catalog.Enrollments, entry)
		}
	}
	slices.SortFunc(catalog.Enrollments, func(a, b AgentCatalogEnrollment) int {
		return cmp.Compare(a.EnrollmentID, b.EnrollmentID)
	})
	return catalog, nil
}

func (s *Service) agentCatalog() *AgentCatalog {
	if s.agentCatalogFunc == nil {
		return nil
	}
	return s.agentCatalogFunc()
}

func lineupRevision(catalog *AgentCatalog) *domain.Digest {
	if catalog == nil {
		return nil
	}
	return catalog.LineupRevision
}
