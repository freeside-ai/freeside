package publish

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const reworkLabel = "needs-rework"

func pairedSwap(events []timelineChange, approval domain.AutomationEvent, writer int64, decision domain.Digest) (domain.LandingSwap, string, error) {
	var zero domain.LandingSwap
	hb, rm, add := -1, -1, -1
	var latest timelineChange
	for i, v := range events {
		if v.Type == "LabeledEvent" && v.Label.Name == reworkLabel && (hb < 0 || !v.CreatedAt.Before(latest.CreatedAt)) {
			hb, latest = i, v
		}
	}
	if hb < 0 || latest.Actor.DatabaseID != writer {
		return zero, "", domain.ErrAutomationDenied
	}
	for i, v := range events {
		if v.Type == "UnlabeledEvent" && v.Label.Name == "approved" && v.Actor.DatabaseID == writer && v.CreatedAt.Sub(latest.CreatedAt).Abs() <= time.Minute {
			rm = i
			break
		}
	}
	if rm < 0 {
		return zero, "", domain.ErrAutomationDenied
	}
	for i, v := range events {
		if i > rm && v.Label.Name == "approved" || i > hb && v.Label.Name == reworkLabel || i >= min(hb, rm) && v.Type == "HeadRefForcePushedEvent" {
			return zero, "", domain.ErrAutomationDenied
		}
		if i < rm && v.Type == "LabeledEvent" && v.Label.Name == "approved" {
			add = i
		}
	}
	if add < 0 || approval.Approval == nil || events[add].ID != approval.ID || !events[add].CreatedAt.Equal(approval.At) || events[add].Actor.DatabaseID != approval.Approval.ActorID || events[add].Actor.Login == "" || approval.Approval.ActorID == writer {
		return zero, "", domain.ErrAutomationDenied
	}
	if events[rm].CreatedAt.Sub(events[add].CreatedAt) <= 10*time.Minute {
		for _, v := range events {
			if v.Type == "UnlabeledEvent" && v.Label.Name == reworkLabel && v.Actor.DatabaseID == approval.Approval.ActorID && v.CreatedAt.Sub(approval.At).Abs() <= time.Minute {
				return zero, "", domain.ErrAutomationDenied
			}
		}
	}
	p := domain.LandingSwap{Decision: decision, Approval: approval.ID, Withdrawal: events[rm].ID, Rework: latest.ID, Writer: writer, Removed: events[rm].CreatedAt.UTC(), Added: latest.CreatedAt.UTC()}
	return p, events[add].Actor.Login, p.Validate()
}

type HandBackTarget struct {
	Occurrence domain.AutomationOccurrence
	Decision   domain.LandingHandBack
	Holder     domain.AutomationHolder
	Repo       string
}

func (t HandBackTarget) observe(ctx context.Context, r *AutomationReader, head string) (automationScan, automationPR, []timelineChange, error) {
	repo, err := parseTransportRepo(t.Repo)
	o := t.Occurrence
	id, digestErr := domain.AutomationDigest(o)
	s := automationScan{r.forge, repo, t.Holder.Scope.RepositoryID, t.Holder.OwnerID}
	if err != nil || digestErr != nil || id != t.Decision.Occurrence || t.Decision.Validate() != nil || t.Holder.Validate() != nil || o.Validate() != nil || o.Landing == nil || o.Event.Scope != t.Holder.Scope {
		return s, automationPR{}, nil, domain.ErrAutomationDenied
	}
	if err = s.verifyRepository(ctx); err != nil {
		return s, automationPR{}, nil, err
	}
	p, err := s.detail(ctx, o.Event.PR)
	if err != nil || s.validateRefs(p) != nil || p.State != "open" || p.Head.SHA != head || !s.matches(p.Head.Repo) || "refs/heads/"+p.Base.Ref != o.Landing.BaseRef || "refs/heads/"+p.Head.Ref != o.Landing.HeadRef {
		return s, p, nil, domain.ErrAutomationDenied
	}
	var events []timelineChange
	_, err = s.timeline(ctx, p, &events)
	return s, p, events, err
}

func (p automationPR) rework() bool {
	return slices.ContainsFunc(p.Labels, func(l struct{ Name string }) bool { return l.Name == reworkLabel })
}

func (t HandBackTarget) Confirm(ctx context.Context, r *AutomationReader) (domain.LandingSwap, error) {
	var zero domain.LandingSwap
	s, p, events, err := t.observe(ctx, r, t.Decision.Head)
	if err != nil || p.approved() || !p.rework() {
		return zero, domain.ErrAutomationDenied
	}
	id, err := domain.AutomationDigest(t.Decision)
	if err != nil {
		return zero, err
	}
	swap, login, err := pairedSwap(events, t.Occurrence.Event, t.Holder.BotID, id)
	if err != nil {
		return zero, err
	}
	return swap, s.checkApprover(ctx, login, t.Occurrence.Event.Approval.ActorID)
}

func (t HandBackTarget) ConfirmRetirement(ctx context.Context, reader *AutomationReader, rework string, next domain.AutomationEvent) error {
	if next.Approval == nil || next.PR != t.Occurrence.Event.PR || next.Scope != t.Occurrence.Event.Scope || next.Approval.ActorID == t.Holder.BotID {
		return domain.ErrAutomationDenied
	}
	s, p, events, err := t.observe(ctx, reader, next.Approval.Head)
	if err != nil || p.rework() || !p.approved() {
		return domain.ErrAutomationDenied
	}
	retired, err := reworkRetired(events, rework, false)
	if err != nil || !retired || len(events) == 0 {
		return domain.ErrAutomationDenied
	}
	return s.checkApprover(ctx, approvalLogin(events, next, false), next.Approval.ActorID)
}

func approvalLogin(events []timelineChange, expected domain.AutomationEvent, allowPush bool) string {
	removed := false
	for _, v := range slices.Backward(events) {
		if v.Type == "HeadRefForcePushedEvent" && !allowPush {
			return ""
		}
		if v.Label.Name == reworkLabel {
			if removed || v.Type != "UnlabeledEvent" || v.Actor.DatabaseID != expected.Approval.ActorID || v.CreatedAt.Sub(expected.At).Abs() > time.Minute {
				return ""
			}
			removed = true
		}
		if v.Label.Name == "approved" {
			if v.ID != expected.ID || v.Type != "LabeledEvent" || v.Actor.DatabaseID != expected.Approval.ActorID || !v.CreatedAt.Equal(expected.At) {
				return ""
			}
			return v.Actor.Login
		}
	}
	return ""
}

func (s automationScan) checkApprover(ctx context.Context, login string, actor int64) error {
	if login == "" || strings.ContainsAny(login, "/?#") || login == "." || login == ".." {
		return domain.ErrAutomationDenied
	}
	var access struct {
		Permission string
		User       struct {
			ID    int64
			Login string
		}
	}
	if _, _, err := s.read(ctx, "/repos/"+s.repo.path()+"/collaborators/"+url.PathEscape(login)+"/permission", "", nil, &access); err != nil {
		return err
	}
	if !slices.Contains([]string{"write", "maintain", "admin"}, access.Permission) || access.User.ID != actor || !strings.EqualFold(access.User.Login, login) {
		return domain.ErrAutomationDenied
	}
	return nil
}

type handBackToken struct{ token InstallationToken }

func (t handBackToken) Token(_ context.Context, repo string) (InstallationToken, error) {
	if t.token.Repo != repo {
		return InstallationToken{}, domain.ErrAutomationDenied
	}
	return t.token, nil
}

const swapLabels = `mutation($pr:ID!, $approval:ID!, $rework:ID!) {
 withdraw:removeLabelsFromLabelable(input:{labelableId:$pr,labelIds:[$approval]}){labelable{... on PullRequest{id}}}
 mark:addLabelsToLabelable(input:{labelableId:$pr,labelIds:[$rework]}){labelable{... on PullRequest{id}}}
}`

func (s automationScan) labelID(ctx context.Context, name string) (string, error) {
	var label struct {
		Name string
		ID   string `json:"node_id"`
	}
	_, _, err := s.read(ctx, "/repos/"+s.repo.path()+"/labels/"+name, "", nil, &label)
	if err != nil || label.Name != name || label.ID == "" {
		return "", domain.ErrAutomationDenied
	}
	return label.ID, nil
}

func (t HandBackTarget) ReworkRetired(ctx context.Context, r *AutomationReader, head, reworkID string) (bool, error) {
	_, p, events, err := t.observe(ctx, r, head)
	if err != nil {
		return false, err
	}
	retired, err := reworkRetired(events, reworkID, p.rework())
	if !retired && p.approved() {
		return false, domain.ErrAutomationDenied
	}
	return retired, err
}

func reworkRetired(events []timelineChange, reworkID string, present bool) (bool, error) {
	seen, retired, applied := false, false, false
	for _, e := range events {
		if e.Label.Name != reworkLabel {
			continue
		}
		applied = e.Type == "LabeledEvent"
		if e.ID == reworkID && applied {
			seen = true
		} else if seen && e.Type == "UnlabeledEvent" {
			retired = true
		}
	}
	if !seen || applied != present {
		return false, domain.ErrAutomationDenied
	}
	return retired, nil
}

func (t HandBackTarget) Send(ctx context.Context, r *AutomationReader, token InstallationToken, action domain.AutomationAction, head, reworkID string, dispatch func(func() error) error) (domain.Digest, error) {
	s, p, events, err := t.observe(ctx, r, head)
	if err != nil {
		return "", err
	}
	write := automationScan{newForge(handBackToken{token}, r.forge.client, r.forge.baseURL), s.repo, s.repositoryID, s.ownerID}
	if action == domain.ClearRework {
		if head == t.Decision.Head || p.approved() || !p.rework() || reworkID == "" {
			return "", domain.ErrAutomationDenied
		}
		last := ""
		for _, v := range events {
			if v.Label.Name == reworkLabel {
				last = v.ID
			}
		}
		if last != reworkID {
			return "", domain.ErrAutomationDenied
		}
		if err = dispatch(func() error { return write.removeLabel(ctx, s.repo, p.Number, reworkLabel) }); err != nil {
			return "", err
		}
		_, after, history, err := t.observe(ctx, r, head)
		if err != nil || after.rework() || after.approved() || len(history) != len(events)+1 || !slices.Equal(history[:len(events)], events) {
			return "", domain.ErrAutomationDenied
		}
		removal := history[len(history)-1]
		if removal.Label.Name != reworkLabel || removal.Type != "UnlabeledEvent" || removal.Actor.DatabaseID != t.Holder.BotID {
			return "", domain.ErrAutomationDenied
		}
		return domain.AutomationDigest(removal)
	}
	if head != t.Decision.Head || !p.approved() || p.rework() {
		return "", domain.ErrAutomationDenied
	}
	expected := t.Occurrence.Event
	if err = s.checkApprover(ctx, approvalLogin(events, expected, true), expected.Approval.ActorID); err != nil {
		return "", err
	}
	if action == domain.ReportHandBack {
		id, err := domain.AutomationDigest(t.Decision)
		if err != nil {
			return "", err
		}
		body := fmt.Sprintf("Freeside handed back #%d at %s. Fresh approval is required after repair.\n\n> %s\n\n<!-- freeside-hand-back:%s -->", p.Number, head, t.Decision.Reason, id)
		var result struct {
			Errors []any
			Data   struct {
				AddComment struct {
					Subject     struct{ ID string }
					CommentEdge struct {
						Node struct {
							ID, Body string
							Author   struct{ DatabaseID int64 }
						}
					}
				}
			}
		}
		request := map[string]any{"query": `mutation($pr:ID!,$body:String!){addComment(input:{subjectId:$pr,body:$body}){subject{id} commentEdge{node{id body author{... on Bot{databaseId}}}}}}`, "variables": map[string]string{"pr": p.NodeID, "body": body}}
		err = dispatch(func() error { _, _, sendErr := write.read(ctx, "/graphql", "", request, &result); return sendErr })
		node := result.Data.AddComment.CommentEdge.Node
		if err != nil || len(result.Errors) > 0 || node.ID == "" || node.Body != body || node.Author.DatabaseID != t.Holder.BotID || result.Data.AddComment.Subject.ID != p.NodeID {
			return "", domain.ErrAutomationDenied
		}
		return domain.AutomationDigest(node)
	}
	if action != domain.WithdrawApproval {
		return "", domain.ErrAutomationDenied
	}
	approval, err := s.labelID(ctx, "approved")
	if err != nil {
		return "", err
	}
	rework, err := s.labelID(ctx, reworkLabel)
	if err != nil || approval == rework {
		return "", domain.ErrAutomationDenied
	}
	current, err := s.detail(ctx, p.Number)
	if err != nil || current.NodeID != p.NodeID || current.Head != p.Head || current.Base != p.Base || current.State != "open" || !current.Updated.Equal(p.Updated) || !current.approved() || current.rework() {
		return "", domain.ErrAutomationDenied
	}
	request := map[string]any{"query": swapLabels, "variables": map[string]string{"pr": p.NodeID, "approval": approval, "rework": rework}}
	var result struct{ Errors []any }
	if err = dispatch(func() error { _, _, sendErr := write.read(ctx, "/graphql", "", request, &result); return sendErr }); err != nil || len(result.Errors) != 0 {
		return "", domain.ErrAutomationDenied
	}
	pair, err := t.Confirm(ctx, r)
	if err != nil {
		return "", err
	}
	return domain.AutomationDigest(pair)
}
