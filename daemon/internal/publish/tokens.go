package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type TokenSource interface {
	Token(ctx context.Context, repo string) (InstallationToken, error)
}

const tokenExpirySkew = 2 * time.Minute

type CachedTokenSource struct {
	minter *Minter
	now    func() time.Time
	cache  *tokenCache
}

type tokenCacheKey struct {
	registrationID int64
	installationID int64
	repositoryID   int64
	stance         domain.AutomationChangePolicy
}

type AuthorityInspectionTokenSource struct {
	minter         *Minter
	authority      InstallationAuthoritySource
	registrationID int64
	repositoryID   int64
}

var authorityInspectionPermissions = Permissions{Contents: "read", Metadata: "read"}

var authorityInspectionPermissionScopes = map[string]string{
	"contents": authorityInspectionPermissions.Contents,
	"metadata": authorityInspectionPermissions.Metadata,
}

func NewAuthorityInspectionTokenSource(
	minter *Minter,
	authority InstallationAuthoritySource,
	registrationID, repositoryID int64,
) *AuthorityInspectionTokenSource {
	return &AuthorityInspectionTokenSource{
		minter: minter, authority: authority,
		registrationID: registrationID, repositoryID: repositoryID,
	}
}

func (s *AuthorityInspectionTokenSource) Token(
	ctx context.Context,
	repo string,
) (InstallationToken, error) {
	if s == nil {
		return InstallationToken{}, errors.New("authority inspection token: nil or invalid dependency")
	}
	binding, parsed, err := resolveDurableBinding(
		ctx, "authority inspection token", s.minter, s.authority, s.registrationID, s.repositoryID, repo,
	)
	if err != nil {
		return InstallationToken{}, err
	}
	return s.minter.mintResolved(
		ctx, binding, parsed, s.repositoryID,
		authorityInspectionPermissions, authorityInspectionPermissionScopes,
	)
}

func resolveDurableBinding(
	ctx context.Context,
	label string,
	minter *Minter,
	authority InstallationAuthoritySource,
	registrationID, repositoryID int64,
	repo string,
) (InstallationBinding, repoRef, error) {
	if minter == nil || minter.keystore == nil || minter.client == nil ||
		minter.baseURL == "" || minter.recorder == nil || minter.now == nil ||
		authority == nil || registrationID <= 0 || repositoryID <= 0 {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: nil or invalid dependency", label)
	}
	parsed, err := parseRepo(repo)
	if err != nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: %w", label, err)
	}
	apps, err := minter.keystore.ListApps()
	if err != nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: list registrations: %w", label, err)
	}
	var selected *AppCredentials
	for index := range apps {
		if apps[index].AppID != registrationID {
			continue
		}
		if selected != nil {
			return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: selected registration is duplicated", label)
		}
		selected = &apps[index]
	}
	if selected == nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: selected registration is unavailable", label)
	}
	snapshot, err := authority.InstallationAuthority(ctx, registrationID)
	if err != nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: read authority: %w", label, err)
	}
	validated, err := validateInstallationAuthority(*selected, snapshot, minter.now().UTC())
	if err != nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: validate authority: %w", label, err)
	}
	var binding *InstallationBinding
	for installationID, candidate := range validated.trusted {
		if !slices.Contains(candidate.repositoryIDs, repositoryID) {
			continue
		}
		if candidate.account != strings.ToLower(parsed.owner) {
			return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: repository owner differs from trusted installation", label)
		}
		if binding != nil {
			return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: repository authority is ambiguous", label)
		}
		binding = &InstallationBinding{
			RegistrationID: registrationID, RegistrationOwner: selected.Owner,
			RegistrationOwnerID: selected.OwnerID, InstallationID: installationID,
			Account: candidate.account, AccountID: candidate.accountID,
		}
	}
	if binding == nil {
		return InstallationBinding{}, repoRef{}, fmt.Errorf("%s: repository has no durable trusted installation", label)
	}
	return *binding, parsed, nil
}

func NewCachedTokenSource(m *Minter, now func() time.Time) *CachedTokenSource {
	return &CachedTokenSource{
		minter: m,
		now:    now,
		cache:  newTokenCache(now),
	}
}

func (*CachedTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.CachedTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *CachedTokenSource) Token(ctx context.Context, repo string) (InstallationToken, error) {
	if s == nil || s.minter == nil || s.now == nil {
		return InstallationToken{}, errors.New("token: nil dependency")
	}
	binding, parsed, repositoryID, stance, err := s.minter.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	key := tokenCacheKey{
		registrationID: binding.RegistrationID,
		installationID: binding.InstallationID,
		repositoryID:   repositoryID,
		stance:         stance,
	}
	permissions, scopes := publicationPermissions(stance)
	return s.cache.get(ctx, key, func() (InstallationToken, error) {
		return s.minter.mintResolved(ctx, binding, parsed, repositoryID, permissions, scopes)
	})
}

type FollowUpFilingTokenSource struct {
	minter *Minter
	now    func() time.Time
	cache  *tokenCache
}

func NewFollowUpFilingTokenSource(m *Minter, now func() time.Time) *FollowUpFilingTokenSource {
	return &FollowUpFilingTokenSource{minter: m, now: now, cache: newTokenCache(now)}
}

func (*FollowUpFilingTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.FollowUpFilingTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *FollowUpFilingTokenSource) Token(ctx context.Context, repo string) (InstallationToken, error) {
	if s == nil || s.minter == nil || s.now == nil {
		return InstallationToken{}, errors.New("filing token: nil dependency")
	}
	binding, parsed, repositoryID, _, err := s.minter.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	key := tokenCacheKey{
		registrationID: binding.RegistrationID,
		installationID: binding.InstallationID,
		repositoryID:   repositoryID,
	}
	return s.cache.get(ctx, key, func() (InstallationToken, error) {
		return s.minter.mintResolved(ctx, binding, parsed, repositoryID,
			FollowUpFilingPermissions, followUpFilingPermissionScopes)
	})
}

type IssueReadTokenSource struct {
	minter *Minter
	now    func() time.Time
	cache  *tokenCache
}

func NewIssueReadTokenSource(m *Minter, now func() time.Time) *IssueReadTokenSource {
	return &IssueReadTokenSource{minter: m, now: now, cache: newTokenCache(now)}
}

func (*IssueReadTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.IssueReadTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *IssueReadTokenSource) Token(ctx context.Context, repo string) (InstallationToken, error) {
	if s == nil || s.minter == nil || s.now == nil {
		return InstallationToken{}, errors.New("issue read token: nil dependency")
	}
	binding, parsed, repositoryID, _, err := s.minter.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	key := tokenCacheKey{
		registrationID: binding.RegistrationID,
		installationID: binding.InstallationID,
		repositoryID:   repositoryID,
	}
	return s.cache.get(ctx, key, func() (InstallationToken, error) {
		return s.minter.mintResolved(ctx, binding, parsed, repositoryID,
			IssueReadPermissions, issueReadPermissionScopes)
	})
}

type OnboardingGate interface {
	AllowsRepository(registrationID, installationID, repositoryID int64) bool
	PendingReady(PendingInstallationEnvelope) (int64, bool)
}

type OnboardingTokenSource struct {
	minter         *Minter
	authority      InstallationAuthoritySource
	gate           OnboardingGate
	registrationID int64
	repositoryID   int64
	now            func() time.Time

	mu sync.Mutex

	tokens map[tokenCacheKey]*InstallationToken
}

func NewOnboardingTokenSource(
	minter *Minter,
	authority InstallationAuthoritySource,
	gate OnboardingGate,
	registrationID, repositoryID int64,
	now func() time.Time,
) *OnboardingTokenSource {
	return &OnboardingTokenSource{
		minter: minter, authority: authority, gate: gate,
		registrationID: registrationID, repositoryID: repositoryID, now: now,
		tokens: map[tokenCacheKey]*InstallationToken{},
	}
}

func (*OnboardingTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.OnboardingTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *OnboardingTokenSource) Token(
	ctx context.Context,
	repo string,
) (InstallationToken, error) {
	if s == nil || s.minter == nil || s.minter.keystore == nil ||
		s.authority == nil || s.gate == nil || s.now == nil ||
		s.registrationID <= 0 || s.repositoryID <= 0 {
		return InstallationToken{}, errors.New("onboarding token: nil or invalid dependency")
	}
	parsed, err := parseRepo(repo)
	if err != nil {
		return InstallationToken{}, fmt.Errorf("onboarding token: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	binding, err := s.resolve(ctx, parsed)
	if err != nil {
		return InstallationToken{}, err
	}
	key := tokenCacheKey{
		registrationID: binding.RegistrationID,
		installationID: binding.InstallationID,
		repositoryID:   s.repositoryID,
	}
	if tok, ok := s.tokens[key]; ok &&
		tok.ExpiresAt.After(s.now().Add(tokenExpirySkew)) {
		return *tok, nil
	}
	tok, err := s.minter.mintResolved(
		ctx, binding, parsed, s.repositoryID,
		WorkflowAuditPermissions, map[string]string{
			"actions":        WorkflowAuditPermissions.Actions,
			"administration": WorkflowAuditPermissions.Administration,
			"contents":       WorkflowAuditPermissions.Contents,
			"environments":   WorkflowAuditPermissions.Environments,
			"metadata":       WorkflowAuditPermissions.Metadata,
		},
	)
	if err != nil {
		return InstallationToken{}, err
	}
	s.tokens[key] = &tok
	return tok, nil
}

func (s *OnboardingTokenSource) resolve(
	ctx context.Context,
	repo repoRef,
) (InstallationBinding, error) {
	apps, err := s.minter.keystore.ListApps()
	if err != nil {
		return InstallationBinding{}, fmt.Errorf("onboarding token: list registrations: %w", err)
	}
	var matches []AppCredentials
	for _, app := range apps {
		if app.AppID == s.registrationID {
			matches = append(matches, app)
		}
	}
	if len(matches) != 1 {
		return InstallationBinding{}, fmt.Errorf(
			"onboarding token: registration %d resolves to %d credentials",
			s.registrationID, len(matches),
		)
	}
	app := matches[0]
	authority, err := s.authority.InstallationAuthority(ctx, s.registrationID)
	if err != nil {
		return InstallationBinding{}, fmt.Errorf("onboarding token: read authority: %w", err)
	}
	validated, err := validateInstallationAuthority(app, authority, s.now().UTC())
	if err != nil {
		return InstallationBinding{}, fmt.Errorf("onboarding token: validate authority: %w", err)
	}
	for installationID, candidate := range validated.trusted {
		if !slices.Contains(candidate.repositoryIDs, s.repositoryID) {
			continue
		}
		if candidate.account != strings.ToLower(repo.owner) ||
			!s.gate.AllowsRepository(s.registrationID, installationID, s.repositoryID) {
			return InstallationBinding{}, errors.New(
				"onboarding token: trusted installation is not currently reconciled")
		}
		return InstallationBinding{
			RegistrationID: s.registrationID, RegistrationOwner: app.Owner,
			RegistrationOwnerID: app.OwnerID, InstallationID: installationID,
			Account: candidate.account, AccountID: candidate.accountID,
		}, nil
	}
	if validated.pending == nil || authority.Pending == nil ||
		validated.pending.account != strings.ToLower(repo.owner) ||
		!slices.Contains(validated.pending.repositoryIDs, s.repositoryID) ||
		slices.Contains(validated.pending.allowedRepositoryIDs, s.repositoryID) {
		return InstallationBinding{}, errors.New(
			"onboarding token: repository has no current exact onboarding authority")
	}
	installationID, ready := s.gate.PendingReady(*authority.Pending)
	if _, withdrawn := validated.quarantined[installationID]; withdrawn {
		return InstallationBinding{}, errors.New("onboarding token: reconciled installation is quarantined")
	}
	if !ready || installationID <= 0 ||
		(validated.pending.installationID > 0 &&
			validated.pending.installationID != installationID) {
		return InstallationBinding{}, errors.New(
			"onboarding token: pending installation is not currently reconciled")
	}
	return InstallationBinding{
		RegistrationID: s.registrationID, RegistrationOwner: app.Owner,
		RegistrationOwnerID: app.OwnerID, InstallationID: installationID,
		Account: validated.pending.account, AccountID: validated.pending.accountID,
	}, nil
}
