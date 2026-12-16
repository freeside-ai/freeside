package publish

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type LocalRemoteFixture struct {
	Transport *Transport
	Repo      string
	Bare      string
	BaseSHA   string
}

func NewLocalRemoteFixture(t *testing.T, repo string) LocalRemoteFixture {
	t.Helper()
	remote := newLocalRemoteForRepo(t, repo)
	return LocalRemoteFixture{
		Transport: remote.transport,
		Repo:      remote.repo,
		Bare:      remote.bare,
		BaseSHA:   remote.baseSHA,
	}
}

func CandidateHeadForTest(t *testing.T, co Checkout) string {
	t.Helper()
	return candidateHead(t, co)
}

func GateHeadForTest(t *testing.T, owner *Transport, in IdentityInput) GatedHead {
	t.Helper()
	return testGatedHead(t, owner, in)
}

func ValidateTrustCandidateForTest(
	c Candidate, profile domain.AutomationTrustProfile, audit domain.WorkflowAudit,
	lookup func(domain.Digest) (domain.AutomationTrustProfile, bool, error),
	adoption func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error),
) error {
	reviewed := func(digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error) {
		if audit.Evidence == nil || digest != audit.WorkflowAuditDigest {
			return domain.WorkflowAuditEvidence{}, false, nil
		}
		return *audit.Evidence, true, nil
	}
	return validateTrustCandidate(c, profile, publicationAudits{tip: audit}, lookup, adoption, reviewed)
}

func ValidateTrustLimitsForTest(
	c Candidate, profile domain.AutomationTrustProfile, fresh domain.WorkflowAudit, reviewed domain.WorkflowAudit,
) error {
	lookup := func(digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error) {
		if reviewed.Evidence == nil || digest != reviewed.WorkflowAuditDigest {
			return domain.WorkflowAuditEvidence{}, false, nil
		}
		return *reviewed.Evidence, true, nil
	}
	return validateTrustCandidate(c, profile, publicationAudits{tip: fresh}, nil, nil, lookup)
}

func (p *Publisher) ConvergePRForTest(
	ctx context.Context, repoPath string, identity Identity, c Candidate,
	title, body string, wantDraft *bool, allowCreate bool, expectedPRNumber int,
) (int, bool, error) {
	repo, err := parseRepo(repoPath)
	if err != nil {
		return 0, false, err
	}
	return p.convergePR(ctx, repo, identity, c, title, body, wantDraft, allowCreate, expectedPRNumber, nil)
}

var ErrJanitorUnsafeForTest = errJanitorUnsafe

func (r *Reconciler) AllowJobLogHost(host string) {
	r.testLogHostAllowed = func(h string) bool { return h == host }
}

var (
	PublicLogHost = publicLogHost
	ReadTail      = readTail
)
