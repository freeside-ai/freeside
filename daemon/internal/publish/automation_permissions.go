package publish

import (
	"context"
	"net/http"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func AutomationPermissions(action domain.AutomationAction) (Permissions, error) {
	p := Permissions{Metadata: "read"}
	switch action {
	case domain.RetryCI:
		p.Actions = "write"
	case domain.MergePR, domain.UpdatePRRef, domain.RemoveBranch:
		p.Contents = "write"
	case domain.MarkRework, domain.ReportHandBack, domain.WithdrawApproval, domain.ClearRework, domain.RetargetPR:
		p.PullRequests = "write"
	case domain.EditTracker:
		p.Issues = "write"
	case domain.PruneLocalRef, domain.RemoveCheckout, domain.FastForwardLocalBase:
		return Permissions{}, nil
	}
	if p == (Permissions{Metadata: "read"}) {
		return Permissions{}, domain.ErrAutomationUnsupported
	}
	return p, nil
}

func (m *Minter) ProbeAutomation(ctx context.Context, repo string, h domain.AutomationHolder) (AutomationProbe, error) {
	var p AutomationProbe
	if h.Validate() != nil {
		return p, domain.ErrAutomationDenied
	}
	b, r, id, _, err := m.resolveTrusted(ctx, repo)
	if err != nil {
		return p, err
	}
	p.RepositoryID, p.OwnerID, p.AppID, p.InstallationID = id, b.AccountID, b.RegistrationID, b.InstallationID
	app, err := m.keystore.LoadApp(b.RegistrationOwnerID)
	if err != nil || app.AppID != h.AppID {
		return p, domain.ErrAutomationDenied
	}
	bot, err := lookupAppBotIdentity(ctx, app, m.client, m.baseURL, "")
	if err != nil {
		return p, err
	}
	p.BotID = bot.BotUserID
	if !p.Matches(h) {
		return p, domain.ErrAutomationDenied
	}
	jwt, err := AppJWT(app.Key, h.AppID, m.now())
	if err != nil {
		return p, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/repos/"+r.path()+"/installation", nil)
	if err != nil {
		return p, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	res, err := m.client.Do(req)
	if err != nil {
		return p, err
	}
	defer drainAndClose(res.Body)
	var got struct {
		installationResponse
		Permissions map[string]string `json:"permissions"`
		SuspendedAt *string           `json:"suspended_at"`
	}
	if res.StatusCode != http.StatusOK || decodeResponse(res.Body, &got) != nil || got.ID != p.InstallationID ||
		got.AppID != p.AppID || got.TargetID != p.OwnerID || got.Account.ID != p.OwnerID || !strings.EqualFold(got.Account.Login, r.owner) ||
		got.RepositorySelection != "selected" || got.SuspendedAt != nil || got.Permissions == nil {
		return p, domain.ErrAutomationDenied
	}
	p.Permissions = got.Permissions
	return p, nil
}

func (p Permissions) automationScopes() map[string]string {
	scopes := map[string]string{}
	for k, v := range map[string]string{"metadata": p.Metadata, "actions": p.Actions, "contents": p.Contents, "issues": p.Issues, "pull_requests": p.PullRequests, "administration": p.Administration} {
		if v != "" {
			scopes[k] = v
		}
	}
	return scopes
}

func (m *Minter) MintAutomation(ctx context.Context, repo string, h domain.AutomationHolder, a domain.AutomationAction) (InstallationToken, error) {
	p, err := AutomationPermissions(a)
	if err != nil || p.Metadata == "" || a.Role() != h.Scope.Role || h.Validate() != nil {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	b, r, id, _, err := m.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	if id != h.Scope.RepositoryID || b.AccountID != h.OwnerID || b.RegistrationID != h.AppID || b.InstallationID != h.AppInstallationID {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	app, err := m.keystore.LoadApp(b.RegistrationOwnerID)
	if err != nil || app.AppID != h.AppID {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	bot, err := lookupAppBotIdentity(ctx, app, m.client, m.baseURL, "")
	if err != nil || bot.BotUserID != h.BotID {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	return m.mintResolved(ctx, b, r, id, p, p.automationScopes())
}

type AutomationProbe struct {
	RepositoryID, OwnerID, AppID, BotID, InstallationID                  int64
	Permissions                                                          map[string]string
	Target                                                               string
	TargetOnly, Strict, NoBypass, RaceAccepted, Lease, ConditionalDelete bool
}

func (p AutomationProbe) Matches(h domain.AutomationHolder) bool {
	return h.Validate() == nil && p.RepositoryID == h.Scope.RepositoryID && p.OwnerID == h.OwnerID && p.AppID == h.AppID && p.BotID == h.BotID && p.InstallationID == h.AppInstallationID
}

func (p AutomationProbe) Missing(required Permissions) []string {
	var missing []string
	for key, level := range required.automationScopes() {
		have := p.Permissions[key]
		if have != level && (level != "read" || have != "write") {
			missing = append(missing, key+" "+level)
		}
	}
	return missing
}
