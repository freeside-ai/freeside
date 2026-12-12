package reviewjournal

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

var codexReviewEpoch = time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

type fixedReviewSource struct {
	provider            ReviewReading
	configurationDigest domain.Digest
}

func newFixedReviewSource() fixedReviewSource {
	return fixedReviewSource{
		provider:            CodexReviewReading{},
		configurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
	}
}

func testClaudeReviewSourceForCollection() fixedReviewSource {
	return fixedReviewSource{
		provider:            ClaudeReviewReading{},
		configurationDigest: domain.Digest(contentaddr.Sum([]byte("claude-config"))),
	}
}

func (s fixedReviewSource) normalizeCollection(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection,
) CodexReviewSourceOutcome {
	return NormalizeCollection(
		s.provider, func() time.Time { return codexReviewEpoch }, id, req, collection,
	)
}

func testRecordedReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	return fake.ReviewAdmission(domain.RoleReviewer, runID, "review-fixture")
}

func testReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	admission := testRecordedReviewAdmission(runID)
	admission.AuthIdentityID = "codex-reviewer"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gpt-5.2-codex", "high"
	return admission
}

func testClaudeReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	admission := testRecordedReviewAdmission(runID)
	admission.AuthIdentityID = "claude-reviewer"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "claude-opus-4-8", "high"
	return admission
}

func testReviewVerificationEvidence() exec.ReviewVerificationEvidence {
	return exec.ReviewVerificationEvidence{
		Outcome:                domain.VerificationPassed,
		RecipeDigest:           domain.Digest("sha256:" + strings.Repeat("c", 64)),
		EvidenceSnapshotDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
	}
}

func testReviewInstructionBinding() exec.ReviewInstructionBinding {
	_, binding, _ := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	return binding
}

type testReviewInstructionArtifacts map[domain.Digest][]byte

var errTestReviewInstructionArtifactNotFound = errors.New("review instruction artifact not found")

func (a testReviewInstructionArtifacts) Open(digest domain.Digest) (io.ReadCloser, error) {
	body, ok := a[digest]
	if !ok {
		return nil, errTestReviewInstructionArtifactNotFound
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

type testReviewInstructionArtifactsFunc func(domain.Digest) (io.ReadCloser, error)

func (f testReviewInstructionArtifactsFunc) Open(digest domain.Digest) (io.ReadCloser, error) {
	return f(digest)
}

type testReviewInstructionReadCloser struct {
	io.Reader
	closeErr error
}

func (r testReviewInstructionReadCloser) Close() error {
	return r.closeErr
}

func digestBody(body []byte) domain.Digest {
	return domain.Digest(contentaddr.Sum(body))
}
