package publish

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// This file exposes in-package test fixtures to the external
// publish_test package. Its symbols are compiled into the test binary
// only, so nothing here widens the package's production surface: the
// file scheme stays unreachable through NewTransport (validRemoteBase),
// and GatedHead stays unmintable outside a real publication gate.

// LocalRemoteFixture is a bare managed repository reachable over the
// file scheme, with one commit on main, plus the Transport bound to it.
// The composed gate test needs a Transport that really pushes and a ref
// namespace it can inspect afterwards; the production option surface
// cannot select the file scheme, which is exactly the point.
type LocalRemoteFixture struct {
	Transport *Transport
	Repo      string
	Bare      string
	BaseSHA   string
}

// NewLocalRemoteFixture builds the local remote and its transport under
// the given owner/name, so the caller's other fixtures (forge fake,
// trust profile, authorization) can name that same repository.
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

// CandidateHeadForTest writes a daemon-style plumbing commit onto the
// base in a fetched checkout and returns its SHA, standing in for the
// candidate head the importer would have authored.
func CandidateHeadForTest(t *testing.T, co Checkout) string {
	t.Helper()
	return candidateHead(t, co)
}

// GateHeadForTest mints the publication gate capability that owner will
// accept, outside a real Publisher, for tests that drive the transport
// directly rather than through Publish. Tests of the composition itself
// must take the capability from Publisher's callback, which is the only
// production mint site.
func GateHeadForTest(t *testing.T, owner *Transport, in IdentityInput) GatedHead {
	t.Helper()
	return testGatedHead(t, owner, in)
}

// ValidateTrustCandidateForTest exposes the drift-gate core so external
// tests can pin the adoption arm's claim re-derivation directly: the
// Publish path refuses a RunID-claiming candidate at the reservation
// gate on a memory ledger before trust is ever evaluated.
func ValidateTrustCandidateForTest(
	c Candidate, profile domain.AutomationTrustProfile, audit domain.WorkflowAudit,
	lookup func(domain.Digest) (domain.AutomationTrustProfile, bool, error),
	adoption func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error),
) error {
	return validateTrustCandidate(c, profile, audit, lookup, adoption)
}

// ConvergePRForTest drives the unexported convergePR with a caller-supplied
// draft intent, so an external test can exercise the managed draft path that
// Part C production keeps dormant (desiredDraftState returns nil). It is the
// only way to reach the setPRDraft-after-content-PATCH cancellation-fence
// re-check without Part D wiring. Test-only; beforeRepair is nil.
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

// ErrJanitorUnsafeForTest is the janitor's pass-stopping marker, so an
// external test can assert that a failed hold write is the daemon's own
// safety failure rather than one registration's fault.
var ErrJanitorUnsafeForTest = errJanitorUnsafe

// AllowJobLogHost lets a job log download reach a test server's host, which
// is a loopback address publicLogHost refuses.
func (r *Reconciler) AllowJobLogHost(host string) {
	r.testLogHostAllowed = func(h string) bool { return h == host }
}

// PublicLogHost and ReadTail expose the job log read's host rule and tail
// reader for their own tests.
var (
	PublicLogHost = publicLogHost
	ReadTail      = readTail
)
