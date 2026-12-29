package operations

import (
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

type AutomationCheck struct {
	Operation                  string
	Required                   publish.Permissions
	Observed, Denied, Unproven []string
}

func (c *AutomationCheck) ObserveInstallation(p *publish.AutomationProbe) {
	if c.Required.Metadata == "" {
		return
	}
	if p == nil {
		c.Unproven = append(c.Unproven, "live App installation and permissions")
		return
	}
	c.Observed = append(c.Observed, "live App, bot, owner and installation match")
	missing := p.Missing(c.Required)
	if len(missing) == 0 {
		c.Observed = append(c.Observed, "installation reports minimum permissions")
	}
	for _, right := range missing {
		c.Denied = append(c.Denied, "installation lacks "+right)
	}
	slices.Sort(c.Denied)
}

func AutomationPreflight(h domain.AutomationHolder, base string, p publish.AutomationProbe) []AutomationCheck {
	var checks []AutomationCheck
	add := func(name string, rights publish.Permissions) *AutomationCheck {
		c := AutomationCheck{Operation: name, Required: rights}
		if rights.Metadata != "" {
			if p.InstallationID == 0 {
				c.Unproven = append(c.Unproven, "independent numeric repository and installation identity")
			} else if !p.Matches(h) {
				c.Denied = append(c.Denied, "repository, owner, App, bot or installation mismatch")
			} else {
				c.Observed = append(c.Observed, "independent repository, owner, App, bot and installation match")
			}
			if p.Permissions == nil {
				c.Unproven = append(c.Unproven, "independent permission evidence")
			} else {
				c.Denied = append(c.Denied, p.Missing(rights)...)
				if len(c.Denied) == 0 {
					c.Observed = append(c.Observed, "independent decision confirms minimum permissions")
				}
				slices.Sort(c.Denied)
			}
		}
		checks = append(checks, c)
		return &checks[len(checks)-1]
	}
	add("inspect", publish.Permissions{Metadata: "read", Contents: "read", PullRequests: "read"})
	add("inspect issues", publish.Permissions{Metadata: "read", Issues: "read"})
	add("inspect rules", publish.Permissions{Metadata: "read", Administration: "read"})
	add("inspect CI", publish.Permissions{Metadata: "read", Actions: "read"})
	stack := add("retarget stack", publish.Permissions{Metadata: "read", PullRequests: "write"})
	stack.Denied = append(stack.Denied, "no retarget action")
	for _, a := range domain.AllAutomationActions {
		if a.Role() != h.Scope.Role {
			continue
		}
		rights, err := publish.AutomationPermissions(a)
		c := add(string(a), rights)
		if err != nil {
			c.Denied = append(c.Denied, "unsupported")
		}
		switch a {
		case domain.MergePR:
			if base == "" || p.Target != base || !p.TargetOnly {
				c.Denied = append(c.Denied, "server restriction to exact base")
			}
			if !p.Strict || !p.NoBypass {
				c.Denied = append(c.Denied, "strict up-to-date checks without bypass")
			}
			if !p.RaceAccepted {
				c.Denied = append(c.Denied, "owner acceptance of residual race")
			}
		case domain.UpdatePRRef:
			if !p.Lease {
				c.Denied = append(c.Denied, "expected old head lease")
			}
		case domain.RemoveBranch:
			if !p.ConditionalDelete {
				c.Denied = append(c.Denied, "conditional removal")
			}
		case domain.RemoveCheckout, domain.PruneLocalRef, domain.FastForwardLocalBase:
			c.Unproven = append(c.Unproven, "local checkout and operation consent")
		case domain.EditTracker, domain.RetryCI, domain.MarkRework, domain.ClearRework, domain.ReportHandBack, domain.WithdrawApproval:
		}
		if rights.Metadata != "" {
			c.Unproven = append(c.Unproven, "actual write requires a live operation")
		}
	}
	return checks
}
