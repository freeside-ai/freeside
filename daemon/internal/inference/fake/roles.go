package fake

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

const DefaultAuthorPrompt = "Write the pull request for the reviewer who will merge it.\n"

const AuditedOn = "2026-09-09"

type Roles struct {
	Provider        string
	Model           string
	Effort          domain.EffortLevel
	WriterLineage   map[domain.RoleName]string
	Credential      inference.Secret
	Driver          inference.Driver
	AuthorPrompt    []byte
	MaxCallsPerSite int
	Edit            func(domain.RoleName, *inference.RoleCall) error
}

func (r Roles) Prompt(role domain.RoleName) (inference.RolePrompt, bool) {
	if role == domain.RolePublicationAuthor {
		body := r.AuthorPrompt
		if len(body) == 0 {
			body = []byte(DefaultAuthorPrompt)
		}
		return inference.OperatorRolePrompt(role, body), true
	}
	return inference.CodeOwnedRolePrompt(role)
}

func (r Roles) ResolveRole(_ context.Context, role domain.RoleName) (inference.RoleCall, error) {
	prompt, ok := r.Prompt(role)
	if !ok {
		return inference.RoleCall{}, fmt.Errorf("role %s has no judgment site", role)
	}
	const routeName = "fake_route"
	enrollment := domain.ClientEnrollment{
		ID: "fake-a/claude_code", AuthIdentityID: "fake-a",
		HarnessClient: domain.HarnessClientClaudeCode, Route: routeName,
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: "operator@example.com",
	}
	identity := domain.AuthIdentity{
		ID: "fake-a", Provider: domain.AuthProviderClaude, AuthStoreMutationLease: true,
		Enabled: true, AccountBinding: enrollment.AccountBinding, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "fake-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	route := domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		ServiceOperator: r.Provider, Protocol: "fake_protocol",
		InferenceAuthorities: []string{"inference.invalid:443"},
		BillingMode:          "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: "2026-10-01",
	}
	var err error
	if route.Digest, err = route.ComputeDigest(); err != nil {
		return inference.RoleCall{}, err
	}
	effort := r.Effort
	if effort == "" {
		effort = domain.EffortHarnessDefault
	}
	native, err := domain.TranslateEffort(domain.HarnessClientClaudeCode, effort)
	if err != nil {
		return inference.RoleCall{}, err
	}
	adapter, err := agentbaseline.ClaudeCallAdapter()
	if err != nil {
		return inference.RoleCall{}, err
	}
	names := domain.AgentSelectionNames{Enrollment: string(enrollment.ID), Model: r.Model, Effort: native.Effective()}
	selection, err := domain.ResolveAgentSelection(domain.AgentSelectionInput{
		Names: names, Identity: identity, Enrollment: enrollment, Adapter: adapter,
	})
	if err != nil {
		return inference.RoleCall{}, err
	}
	call := inference.RoleCall{
		Line: domain.LineupSelection{
			Names: names, PromptName: prompt.Name, PromptDigest: prompt.Digest,
		},
		LineupRevision: domain.Digest(contentaddr.Sum([]byte("fake lineup"))),
		Selection:      selection, Route: route, Adapter: adapter,
		Enrollment: enrollment,
		Generation: domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, Ordinal: 1, AuthStoreVolume: "fake-cred",
			StoreManifestDigest: new(domain.Digest(contentaddr.Sum([]byte("fake store")))),
			LeaseFence:          1, AccountBinding: enrollment.AccountBinding,
			RecordedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		},
		LaunchProof: &domain.InterimCallLaunchAudit{
			AdapterDigest: adapter.Digest, HarnessBuild: adapter.HarnessBuild, AuditedOn: AuditedOn,
		},
		Prompt:        prompt,
		WriterLineage: r.WriterLineage,
		Driver:        r.Driver, Credential: r.Credential,
		CredentialSource: inference.CredentialSourceEnrollment,
		UsagePool:        identity.EffectiveUsagePool(), MaxCallsPerSite: max(r.MaxCallsPerSite, 1),
	}
	if r.Edit != nil {
		if err := r.Edit(role, &call); err != nil {
			return inference.RoleCall{}, err
		}
	}
	return call, nil
}
