package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/intake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const issueClaimReadLimit = 30 * time.Second

type issueClaimSource interface {
	ReadIssueClaims(ctx context.Context, repo string, repositoryID int64, number int) (publish.IssueClaimEvidence, error)
	CanWrite(ctx context.Context, repo string, author publish.EvidenceAuthor) (bool, error)
}

type issueClaimCheck struct {
	claims      issueClaimSource
	botIdentity appBotIdentitySource
	now         func() time.Time
}

func (c issueClaimCheck) refuseClaimed(ctx context.Context, issue domain.IssueSubjectRef) error {
	ctx, cancel := context.WithTimeout(ctx, issueClaimReadLimit)
	defer cancel()
	url := issueURL(issue)
	claim, err := c.activeClaim(ctx, issue)
	if err != nil {
		return &signet.IssueClaimUncheckedError{Issue: url, Cause: err}
	}
	if claim == nil {
		return nil
	}
	return &signet.IssueClaimedError{
		Issue: url, Holder: claim.Holder, ExpiresAt: claim.ExpiresAt,
		ExpiryUnreadable: claim.ExpiryUnreadable, Link: claim.Link,
	}
}

func (c issueClaimCheck) activeClaim(ctx context.Context, issue domain.IssueSubjectRef) (*intake.Claim, error) {
	if c.claims == nil {
		return nil, errors.New("no issue claim reader is composed")
	}
	read, err := c.claims.ReadIssueClaims(ctx, issue.Repo, issue.RepositoryID, issue.IssueNumber)
	if err != nil {
		return nil, err
	}
	evidence, botWrote := claimEvidence(issue, read)
	var botUserID int64
	if botWrote {
		if botUserID, err = c.appBotUserID(ctx, issue.Repo); err != nil {
			return nil, err
		}
	}
	return intake.ActiveClaim(evidence, intake.CountedAuthors{
		AppBotUserID: botUserID, CanWrite: c.canWrite(ctx, issue.Repo),
	}, c.now())
}

func (c issueClaimCheck) canWrite(ctx context.Context, repo string) func(intake.ClaimAuthor) (bool, error) {
	known := map[int64]bool{}
	return func(author intake.ClaimAuthor) (bool, error) {
		if can, ok := known[author.ID]; ok {
			return can, nil
		}
		can, err := c.claims.CanWrite(ctx, repo, publish.EvidenceAuthor(author))
		if err == nil {
			known[author.ID] = can
		}
		return can, err
	}
}

func (c issueClaimCheck) appBotUserID(ctx context.Context, repo string) (int64, error) {
	if c.botIdentity == nil {
		return 0, errors.New("resolve App bot identity: no identity source is composed")
	}
	identity, err := c.botIdentity.Resolve(ctx, repo)
	if err != nil {
		return 0, fmt.Errorf("resolve App bot identity: %w", err)
	}
	if identity.BotUserID <= 0 {
		return 0, errors.New("resolve App bot identity: no bot account")
	}
	return identity.BotUserID, nil
}

func claimEvidence(
	issue domain.IssueSubjectRef, read publish.IssueClaimEvidence,
) (evidence intake.ClaimEvidence, botWrote bool) {
	author := func(a publish.EvidenceAuthor) intake.ClaimAuthor {
		botWrote = botWrote || a.Bot
		return intake.ClaimAuthor(a)
	}
	pull := func(p publish.IssueClosingPull) intake.ClaimPull {
		return intake.ClaimPull{Number: p.Number, Author: author(p.Author)}
	}
	evidence = intake.ClaimEvidence{Repo: issue.Repo, IssueNumber: issue.IssueNumber, Open: read.Open}
	for _, c := range read.Comments {
		evidence.Comments = append(evidence.Comments,
			intake.ClaimComment{ID: c.ID, Author: author(c.Author), Body: c.Body})
	}
	for _, p := range read.ClosingPulls {
		evidence.ClosingPulls = append(evidence.ClosingPulls, pull(p))
	}
	for _, p := range read.MentioningPulls {
		evidence.MentioningPulls = append(evidence.MentioningPulls,
			intake.MentioningPull{ClaimPull: pull(p.IssueClosingPull), Body: p.Body})
	}
	return evidence, botWrote
}

func issueURL(issue domain.IssueSubjectRef) string {
	return fmt.Sprintf("https://github.com/%s/issues/%d", issue.Repo, issue.IssueNumber)
}

func projectIssue(url string, project engine.ProjectAuthority) (domain.IssueSubjectRef, bool) {
	repo, number, ok := strings.Cut(strings.TrimPrefix(url, "https://github.com/"), "/issues/")
	if !ok || !strings.EqualFold(repo, project.Repo) {
		return domain.IssueSubjectRef{}, false
	}
	issueNumber, err := strconv.Atoi(number)
	if err != nil {
		return domain.IssueSubjectRef{}, false
	}
	return domain.IssueSubjectRef{Repo: project.Repo, RepositoryID: project.RepositoryID, IssueNumber: issueNumber}, true
}

func (b *StartupBindings) submissionCheck(st *store.Store) signet.SubmissionCheck {
	return func(ctx context.Context, in signet.PendingSubmission) error {
		url := engine.TaskSourceIssue(in.Source)
		if url == "" {
			return nil
		}
		claude, project, err := b.submissionProject(ctx, st, in.ProjectID, url)
		if err != nil || claude == nil {
			return err
		}
		issue, ok := projectIssue(url, project)
		if !ok {
			return nil
		}
		return claude.refuseClaimedIssue(ctx, issue)
	}
}

func (b *StartupBindings) clientSubmissionCheck(
	st *store.Store, initiator func(domain.ProjectID) (engine.ManualInitiator, bool),
) signet.SubmissionCheck {
	check := b.submissionCheck(st)
	return func(ctx context.Context, in signet.PendingSubmission) error {
		if in.RefuseUnfinishedDuplicate {
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				return engine.RefuseUnfinishedDuplicate(ctx, tx, in.ProjectID, in.Source)
			}); err != nil {
				return err
			}
		}
		if initiator == nil {
			return nil
		}
		if _, configured := initiator(in.ProjectID); !configured {
			return nil
		}
		return check(ctx, in)
	}
}

func (b *StartupBindings) submissionProject(
	ctx context.Context, st *store.Store, projectID domain.ProjectID, issueURL string,
) (claude *ClaudeComposition, project engine.ProjectAuthority, _ error) {
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := b.ProjectReadinessGate(ctx, tx, projectID); err != nil {
			return err
		}
		if claude = b.claude.Load(); claude == nil {
			return nil
		}
		var err error
		if project, err = claude.projectAuthority(ctx, tx, projectID); err != nil {
			return &signet.IssueClaimUncheckedError{Issue: issueURL, Cause: err}
		}
		return nil
	})
	return claude, project, err
}

func (c *ClaudeComposition) refuseClaimedIssue(ctx context.Context, issue domain.IssueSubjectRef) error {
	return issueClaimCheck{
		claims: c.issueClaims, botIdentity: c.appBotIdentity, now: time.Now,
	}.refuseClaimed(ctx, issue)
}
