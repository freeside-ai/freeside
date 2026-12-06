package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type AppBotIdentity struct {
	AppSlug   string
	BotUserID int64
}

type GitHubAppBotIdentityResolver struct {
	tokens   TokenSource
	keystore *Keystore
	client   *http.Client
	baseURL  string
	now      func() time.Time

	mu      sync.Mutex
	cache   map[string]appBotIdentityCacheEntry
	looking map[string]chan struct{}
}

type appBotIdentityCacheEntry struct {
	repo           string
	registrationID int64
	installationID int64
	repositoryID   int64
	appSlug        string
	tokenExpiresAt time.Time
	identity       AppBotIdentity
}

func NewGitHubAppBotIdentityResolver(
	tokens TokenSource,
	keystore *Keystore,
	client *http.Client,
	baseURL string,
	now func() time.Time,
) (*GitHubAppBotIdentityResolver, error) {
	if tokens == nil || keystore == nil || client == nil || strings.TrimSpace(baseURL) == "" || now == nil {
		return nil, errors.New("app bot identity resolver: nil or empty dependency")
	}
	return &GitHubAppBotIdentityResolver{
		tokens: tokens, keystore: keystore, client: noRedirect(client),
		baseURL: strings.TrimRight(baseURL, "/"), now: now,
		cache: map[string]appBotIdentityCacheEntry{}, looking: map[string]chan struct{}{},
	}, nil
}

func InspectAppBotIdentity(
	ctx context.Context,
	app AppCredentials,
	client *http.Client,
	baseURL string,
) (AppBotIdentity, error) {
	if client == nil || strings.TrimSpace(baseURL) == "" || app.AppID <= 0 || app.Slug == "" {
		return AppBotIdentity{}, errors.New("inspect App bot identity: invalid dependency or registration")
	}
	return lookupAppBotIdentity(ctx, app, noRedirect(client), strings.TrimRight(baseURL, "/"), "")
}

func (r *GitHubAppBotIdentityResolver) Resolve(
	ctx context.Context,
	repo string,
) (AppBotIdentity, error) {
	if r == nil || r.tokens == nil || r.keystore == nil || r.client == nil || r.now == nil {
		return AppBotIdentity{}, errors.New("app bot identity resolver: nil dependency")
	}
	return r.revalidate(ctx, repo)
}

func (r *GitHubAppBotIdentityResolver) Revalidate(
	ctx context.Context,
	repo string,
) (AppBotIdentity, error) {
	if r == nil || r.tokens == nil || r.keystore == nil || r.client == nil || r.now == nil {
		return AppBotIdentity{}, errors.New("app bot identity resolver: nil dependency")
	}
	return r.revalidate(ctx, repo)
}

func (r *GitHubAppBotIdentityResolver) revalidate(
	ctx context.Context,
	repo string,
) (AppBotIdentity, error) {
	token, err := r.tokens.Token(ctx, repo)
	if err != nil {
		return AppBotIdentity{}, fmt.Errorf("resolve App bot identity: %w", err)
	}
	if token.RegistrationID <= 0 || token.InstallationID <= 0 ||
		token.RepositoryID <= 0 || token.Repo != repo || token.Token.Reveal() == "" {
		return AppBotIdentity{}, fmt.Errorf(
			"resolve App bot identity: selected token has invalid coordinates: %w",
			ErrAppBotIdentityMismatch,
		)
	}
	apps, err := r.keystore.ListApps()
	if err != nil {
		return AppBotIdentity{}, fmt.Errorf("resolve App bot identity: list registrations: %w", err)
	}
	var selected *AppCredentials
	for index := range apps {
		if apps[index].AppID != token.RegistrationID {
			continue
		}
		if selected != nil {
			return AppBotIdentity{}, fmt.Errorf(
				"resolve App bot identity: duplicate selected registration: %w",
				ErrAppBotIdentityMismatch,
			)
		}
		selected = &apps[index]
	}
	if selected == nil {
		return AppBotIdentity{}, fmt.Errorf(
			"resolve App bot identity: selected registration is unavailable: %w",
			ErrAppBotIdentityMismatch,
		)
	}
	for {
		r.mu.Lock()
		cached, ok := r.cache[repo]
		if ok &&
			cached.repo == repo && cached.registrationID == token.RegistrationID &&
			cached.installationID == token.InstallationID &&
			cached.repositoryID == token.RepositoryID && cached.appSlug == selected.Slug &&
			cached.tokenExpiresAt.Equal(token.ExpiresAt) &&
			r.now().Before(cached.tokenExpiresAt.Add(-tokenExpirySkew)) {
			r.mu.Unlock()
			return cached.identity, nil
		}
		running, busy := r.looking[repo]
		if !busy {
			break
		}
		r.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return AppBotIdentity{}, fmt.Errorf("resolve App bot identity: %w", ctx.Err())
		}
	}
	done := make(chan struct{})
	r.looking[repo] = done
	r.mu.Unlock()
	identity, err := lookupAppBotIdentity(
		ctx, *selected, r.client, r.baseURL, token.Token.Reveal(),
	)
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.looking, repo)
	close(done)
	if err != nil {
		return AppBotIdentity{}, fmt.Errorf("resolve App bot identity: %w", err)
	}
	if r.now().Before(token.ExpiresAt.Add(-tokenExpirySkew)) {
		r.cache[repo] = appBotIdentityCacheEntry{
			repo: repo, registrationID: token.RegistrationID,
			installationID: token.InstallationID, repositoryID: token.RepositoryID,
			appSlug: selected.Slug, tokenExpiresAt: token.ExpiresAt, identity: identity,
		}
	} else {
		delete(r.cache, repo)
	}
	return identity, nil
}

func lookupAppBotIdentity(
	ctx context.Context,
	app AppCredentials,
	client *http.Client,
	baseURL, token string,
) (AppBotIdentity, error) {
	login := app.Slug + "[bot]"
	path := "/users/" + url.PathEscape(login)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return AppBotIdentity{}, fmt.Errorf("build request: %w", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return AppBotIdentity{}, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return AppBotIdentity{}, &APIError{Status: resp.StatusCode, RequestPath: path}
	}
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
		Type  string `json:"type"`
	}
	if err := decodeResponse(resp.Body, &user); err != nil {
		return AppBotIdentity{}, errors.New("decode response")
	}
	if user.Login != login || user.ID <= 0 || user.Type != "Bot" {
		return AppBotIdentity{}, fmt.Errorf(
			"canonical account disagrees with selected registration: %w",
			ErrAppBotIdentityMismatch,
		)
	}
	return AppBotIdentity{AppSlug: app.Slug, BotUserID: user.ID}, nil
}
