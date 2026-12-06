package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Permissions struct {
	Actions        string `json:"actions,omitempty"`
	Administration string `json:"administration,omitempty"`
	Contents       string `json:"contents,omitempty"`
	Environments   string `json:"environments,omitempty"`
	Issues         string `json:"issues,omitempty"`
	PullRequests   string `json:"pull_requests,omitempty"`
	Metadata       string `json:"metadata,omitempty"`
	Workflows      string `json:"workflows,omitempty"`
}

var PublishPermissions = Permissions{
	Actions:        "read",
	Administration: "read",
	Contents:       "write",
	Environments:   "read",
	PullRequests:   "write",
	Metadata:       "read",
}

var PublishWorkflowPermissions = func() Permissions {
	permissions := PublishPermissions
	permissions.Workflows = "write"
	return permissions
}()

var publishWorkflowPermissionScopes = func() map[string]string {
	scopes := maps.Clone(publishPermissionScopes)
	scopes["workflows"] = PublishWorkflowPermissions.Workflows
	return scopes
}()

func publicationPermissions(stance domain.AutomationChangePolicy) (Permissions, map[string]string) {
	switch stance {
	case domain.AutomationChangesAdvisory:
		return PublishWorkflowPermissions, publishWorkflowPermissionScopes
	case domain.AutomationChangesBlocked:
		return PublishPermissions, publishPermissionScopes
	}
	return PublishPermissions, publishPermissionScopes
}

var FollowUpFilingPermissions = Permissions{Issues: "write", Metadata: "read"}

var followUpFilingPermissionScopes = map[string]string{
	"issues":   FollowUpFilingPermissions.Issues,
	"metadata": FollowUpFilingPermissions.Metadata,
}

var IssueReadPermissions = Permissions{Issues: "read", PullRequests: "read", Metadata: "read"}

var issueReadPermissionScopes = map[string]string{
	"issues":        IssueReadPermissions.Issues,
	"pull_requests": IssueReadPermissions.PullRequests,
	"metadata":      IssueReadPermissions.Metadata,
}

var IssueInspectionPermissions = Permissions{Issues: "read", Metadata: "read"}

var issueInspectionPermissionScopes = map[string]string{
	"issues":   IssueInspectionPermissions.Issues,
	"metadata": IssueInspectionPermissions.Metadata,
}

var HandBackLabelPermissions = Permissions{PullRequests: "write", Metadata: "read"}

var handBackLabelPermissionScopes = map[string]string{
	"pull_requests": HandBackLabelPermissions.PullRequests,
	"metadata":      HandBackLabelPermissions.Metadata,
}

var CheckRerunPermissions = Permissions{Actions: "write", Metadata: "read"}

var checkRerunPermissionScopes = map[string]string{
	"actions":  CheckRerunPermissions.Actions,
	"metadata": CheckRerunPermissions.Metadata,
}

var RegistrationPermissions = func() Permissions {
	permissions := PublishWorkflowPermissions
	permissions.Issues = "write"
	permissions.Actions = CheckRerunPermissions.Actions
	return permissions
}()

var registrationPermissionScopes = func() map[string]string {
	scopes := maps.Clone(publishWorkflowPermissionScopes)
	scopes["issues"] = RegistrationPermissions.Issues
	scopes["actions"] = RegistrationPermissions.Actions
	return scopes
}()

var WorkflowAuditPermissions = Permissions{
	Actions:        "read",
	Administration: "read",
	Contents:       "read",
	Environments:   "read",
	Metadata:       "read",
}

var publishPermissionScopes = map[string]string{
	"actions":        PublishPermissions.Actions,
	"administration": PublishPermissions.Administration,
	"contents":       PublishPermissions.Contents,
	"environments":   PublishPermissions.Environments,
	"pull_requests":  PublishPermissions.PullRequests,
	"metadata":       PublishPermissions.Metadata,
}

type InstallationToken struct {
	Token          Secret
	ExpiresAt      time.Time
	RegistrationID int64
	InstallationID int64
	RepositoryID   int64
	Repo           string
	Permissions    Permissions
}

type Minter struct {
	keystore *Keystore
	resolver *InstallationResolver
	trust    TrustSource
	client   *http.Client
	baseURL  string
	recorder Recorder
	now      func() time.Time
}

func NewMinter(ks *Keystore, client *http.Client, baseURL string, rec Recorder, trust TrustSource, now func() time.Time) *Minter {
	baseURL = strings.TrimRight(baseURL, "/")
	return &Minter{
		keystore: ks,
		resolver: NewInstallationResolver(ks, client, baseURL, now),
		trust:    trust,
		client:   noRedirect(client),
		baseURL:  baseURL,
		recorder: rec,
		now:      now,
	}
}

func NewMinterWithJanitor(
	ks *Keystore,
	client *http.Client,
	baseURL string,
	rec Recorder,
	trust TrustSource,
	now func() time.Time,
	janitor JanitorStatus,
) *Minter {
	baseURL = strings.TrimRight(baseURL, "/")
	return &Minter{
		keystore: ks,
		resolver: NewInstallationResolverWithJanitor(ks, client, baseURL, now, janitor),
		trust:    trust,
		client:   noRedirect(client),
		baseURL:  baseURL,
		recorder: rec,
		now:      now,
	}
}

func noRedirect(c *http.Client) *http.Client {
	if c == nil {
		return nil
	}
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &nc
}

type mintRequest struct {
	RepositoryIDs []int64     `json:"repository_ids"`
	Permissions   Permissions `json:"permissions"`
}

type mintResponse struct {
	Token               Secret            `json:"token"`
	ExpiresAt           Secret            `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"repositories"`
}

func (m *Minter) MintInstallationToken(ctx context.Context, repo string) (InstallationToken, error) {
	binding, parsed, repositoryID, stance, err := m.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	permissions, scopes := publicationPermissions(stance)
	return m.mintResolved(ctx, binding, parsed, repositoryID, permissions, scopes)
}

func (m *Minter) resolveTrusted(
	ctx context.Context, repo string,
) (InstallationBinding, repoRef, int64, domain.AutomationChangePolicy, error) {
	parsed, err := parseRepo(repo)
	if err != nil {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: %w", err)
	}
	if m == nil || m.keystore == nil || m.resolver == nil || m.trust == nil ||
		m.client == nil || m.recorder == nil || m.now == nil {
		return InstallationBinding{}, repoRef{}, 0, "", errors.New("mint: nil or invalid dependency")
	}
	current, err := m.trust.CurrentTrust(ctx, repo)
	if err != nil {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: read current trust: %w", err)
	}
	if current.Profile == nil {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: no current trust profile for %s: %w",
			repo, ErrTrustProfileDrift)
	}
	if err := current.Profile.Validate(); err != nil {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: current trust profile for %s: %w", repo, err)
	}
	if current.Profile.Repo != repo {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: current trust profile names a different repository: %w",
			ErrTrustProfileDrift)
	}
	binding, err := m.resolver.Resolve(ctx, parsed.owner)
	if err != nil {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf("mint: %w", err)
	}
	if !m.resolver.allowsRepository(binding.RegistrationID, binding.InstallationID, current.Profile.RepositoryID) {
		return InstallationBinding{}, repoRef{}, 0, "", fmt.Errorf(
			"mint: registration %d installation %d repository %d: %w",
			binding.RegistrationID,
			binding.InstallationID,
			current.Profile.RepositoryID,
			ErrInstallationGrantUntrusted,
		)
	}
	return binding, parsed, current.Profile.RepositoryID, current.Profile.CandidateAutomationChanges, nil
}

func (m *Minter) mintResolved(
	ctx context.Context,
	binding InstallationBinding,
	repo repoRef,
	repositoryID int64,
	permissions Permissions,
	permissionScopes map[string]string,
) (InstallationToken, error) {
	creds, err := m.keystore.LoadApp(binding.RegistrationOwnerID)
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: load registration: %w", err)
	}
	if creds.AppID != binding.RegistrationID ||
		!strings.EqualFold(binding.Account, repo.owner) ||
		binding.InstallationID <= 0 || binding.AccountID <= 0 || repositoryID <= 0 {
		return InstallationToken{}, fmt.Errorf("mint: resolved installation binding changed: %w", ErrInstallationResolution)
	}
	jwt, err := AppJWT(creds.Key, creds.AppID, m.now())
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}

	body, err := json.Marshal(mintRequest{
		RepositoryIDs: []int64{repositoryID},
		Permissions:   permissions,
	})
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: encode request: %w", err)
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", binding.InstallationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode != http.StatusCreated {
		return InstallationToken{}, fmt.Errorf("mint: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	var minted mintResponse
	if err := decodeResponse(resp.Body, &minted); err != nil {
		return InstallationToken{}, fmt.Errorf("mint: decode response: %w", err)
	}
	if !maps.Equal(minted.Permissions, permissionScopes) {
		return InstallationToken{}, fmt.Errorf("mint: granted permissions differ from the request: %w", ErrGrantMismatch)
	}
	if minted.RepositorySelection != "selected" || len(minted.Repositories) != 1 ||
		minted.Repositories[0].ID != repositoryID || minted.Repositories[0].Name != repo.name {
		return InstallationToken{}, fmt.Errorf("mint: granted repository scope differs from the request: %w", ErrGrantMismatch)
	}
	if minted.Token.Reveal() == "" {
		return InstallationToken{}, errors.New("mint: response carries no token")
	}
	mintedAt := m.now()
	expiresAt, err := checkInstallationTokenExpiry(minted.ExpiresAt, mintedAt)
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}

	if err := m.recorder.RecordMint(MintRecord{
		MintedAt:       mintedAt.UTC(),
		RegistrationID: binding.RegistrationID,
		InstallationID: binding.InstallationID,
		RepositoryID:   repositoryID,
		Repo:           repo.path(),
		Requested:      permissions,
		Granted:        permissions,
		ExpiresAt:      expiresAt,
	}); err != nil {
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}

	return InstallationToken{
		Token:          minted.Token,
		ExpiresAt:      expiresAt,
		RegistrationID: binding.RegistrationID,
		InstallationID: binding.InstallationID,
		RepositoryID:   repositoryID,
		Repo:           repo.path(),
		Permissions:    permissions,
	}, nil
}

func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4096))
	_ = body.Close()
}
