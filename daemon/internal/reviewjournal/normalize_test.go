package reviewjournal

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/diffscope"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestCodexReviewSourceNormalizesStructuredFindings(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Workspace: "/seed/candidate", Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(),
		RequestedAt: now.Add(-time.Minute),
	}
	collection := CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P2","location":{"path":"daemon/main.go","start_line":12,"end_line":12},"explanation":"unchecked error"}]}`),
		Events:              []byte("terminal event\n"),
		ConfigurationDigest: source.configurationDigest,
	}
	first := source.normalizeCollection("review-run-1-1", request, collection)
	second := source.normalizeCollection("review-run-1-1", request, collection)
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
	if first.Result == nil || len(first.Result.Findings) != 1 {
		t.Fatalf("normalized outcome = %#v", first)
	}
	finding := first.Result.Findings[0]
	if finding.ID != second.Result.Findings[0].ID || finding.RunID != request.RunID ||
		finding.Source != "codex_local" || finding.Severity != "P2" ||
		first.Result.BaseSHA != request.BaseSHA || first.Result.HeadSHA != request.HeadSHA ||
		!first.Result.Admission.Equal(request.Admission) ||
		first.Result.CompletionEvidence == "" {
		t.Fatalf("normalized result = %#v", first.Result)
	}
	if finding.Location == nil || finding.Location.Path != "daemon/main.go" ||
		finding.Location.StartLine != 12 || finding.Location.EndLine != 12 {
		t.Fatalf("normalized location = %#v", finding.Location)
	}
}

func TestCodexReviewSourceAcceptsWholeFileLocation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Workspace: "/seed/candidate", Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(),
		RequestedAt: now.Add(-time.Minute),
	}
	collection := CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P1","location":{"path":"daemon/old.go","whole_file":true},"explanation":"deletes the only caller of gone()"}]}`),
		Events:              []byte("terminal event\n"),
		ConfigurationDigest: source.configurationDigest,
	}
	outcome := source.normalizeCollection("review-run-1-1", request, collection)
	if err := outcome.Validate(); err != nil {
		t.Fatalf("whole-file outcome failed shape validation: %v", err)
	}
	if outcome.Result == nil || len(outcome.Result.Findings) != 1 {
		t.Fatalf("normalized outcome = %#v", outcome)
	}
	loc := outcome.Result.Findings[0].Location
	if loc == nil || loc.Path != "daemon/old.go" || loc.StartLine != 0 || loc.EndLine != 0 {
		t.Fatalf("whole-file location = %#v, want {daemon/old.go 0 0}", loc)
	}

	diff, err := diffscope.Parse(
		"diff --git a/daemon/old.go b/daemon/old.go\n" +
			"deleted file mode 100644\n" +
			"index 3333333..0000000 100644\n" +
			"--- a/daemon/old.go\n" +
			"+++ /dev/null\n" +
			"@@ -1,3 +0,0 @@\n" +
			"-package old\n" +
			"-\n" +
			"-func gone() {}\n",
	)
	if err != nil {
		t.Fatalf("parse deletion diff: %v", err)
	}
	if !diff.Overlaps(loc) {
		t.Errorf("Overlaps(%+v) = false, want true for a whole-file location on the deleted path", loc)
	}
	if diff.Overlaps(&domain.FindingLocation{Path: "daemon/old.go", StartLine: 2, EndLine: 2}) {
		t.Error("a concrete line range on the deleted path must not overlap")
	}
}

func TestCodexReviewSourceRejectsInvalidFindingsEnvelope(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Workspace: "/seed/candidate", Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(),
		RequestedAt: now.Add(-time.Minute),
	}
	for _, tc := range []struct {
		name, result, failure string
	}{
		{"missing", `{}`, "required findings array"},
		{"null", `{"findings":null}`, "required findings array"},
		{
			"duplicate",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","start_line":1,"end_line":1},"explanation":"unsafe"}],"findings":[]}`,
			"malformed structured output",
		},
		{
			"out-of-domain severity",
			`{"findings":[{"severity":"P9","location":{"path":"main.go","start_line":1,"end_line":1},"explanation":"x"}]}`,
			"out-of-domain finding severity",
		},
		{
			"string location (schema escape)",
			`{"findings":[{"severity":"P1","location":"main.go:1","explanation":"x"}]}`,
			"malformed structured output",
		},
		{
			"omitted location",
			`{"findings":[{"severity":"P1","explanation":"x"}]}`,
			"omitted a required finding location",
		},
		{
			"null location",
			`{"findings":[{"severity":"P1","location":null,"explanation":"x"}]}`,
			"omitted a required finding location",
		},
		{
			"empty location path",
			`{"findings":[{"severity":"P1","location":{"path":"","start_line":1,"end_line":1},"explanation":"x"}]}`,
			"invalid finding location",
		},
		{
			"non-positive line",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","start_line":0,"end_line":1},"explanation":"x"}]}`,
			"invalid finding location",
		},
		{
			"unmarked whole-file (0,0) rejected",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","start_line":0,"end_line":0},"explanation":"x"}]}`,
			"invalid finding location",
		},
		{
			"whole-file marker paired with a line range rejected",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","whole_file":true,"start_line":5,"end_line":5},"explanation":"x"}]}`,
			"whole-file finding location with a line range",
		},
		{
			"false whole-file marker rejected",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","whole_file":false,"start_line":1,"end_line":1},"explanation":"x"}]}`,
			"non-true whole-file marker",
		},
		{
			"explicit null whole-file marker rejected",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","whole_file":null,"start_line":1,"end_line":1},"explanation":"x"}]}`,
			"non-true whole-file marker",
		},
		{
			"non-boolean whole-file marker rejected",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","whole_file":1,"start_line":1,"end_line":1},"explanation":"x"}]}`,
			"non-true whole-file marker",
		},
		{
			"inverted range",
			`{"findings":[{"severity":"P1","location":{"path":"main.go","start_line":5,"end_line":2},"explanation":"x"}]}`,
			"invalid finding location",
		},
		{
			"trailing bytes",
			`{"findings":[]}extra`,
			"malformed structured output",
		},
		{
			"unknown top-level key",
			`{"findings":[],"nope":1}`,
			"malformed structured output",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome := source.normalizeCollection("review-run-1-1", request, CodexReviewCollection{
				Result: []byte(tc.result), Events: []byte("terminal event\n"),
			})
			if outcome.Result != nil || outcome.FailureClass != domain.ReviewFailureContradiction ||
				!strings.Contains(outcome.Failure, tc.failure) {
				t.Fatalf("result %s normalized as %#v", tc.result, outcome)
			}
		})
	}
	clean := source.normalizeCollection("review-run-1-1", request, CodexReviewCollection{
		Result: []byte(`{"findings":[]}`), Events: []byte("terminal event\n"),
		ConfigurationDigest: source.configurationDigest,
	})
	if clean.Result == nil || len(clean.Result.Findings) != 0 || clean.FailureClass != "" {
		t.Fatalf("empty findings array = %#v", clean)
	}
}

func TestCodexReviewSourceFindingIdentityIsInvocationScoped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/candidate",
		Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: now,
	}
	collection := CodexReviewCollection{Result: []byte(
		`{"findings":[{"severity":"P2","location":{"path":"daemon/main.go","start_line":12,"end_line":12},"explanation":"unchecked error"}]}`,
	), ConfigurationDigest: source.configurationDigest}
	first := source.normalizeCollection("review-invocation-1", request, collection)
	request.RunID = "run-2"
	second := source.normalizeCollection("review-invocation-2", request, collection)
	if first.Result.Findings[0].ID == second.Result.Findings[0].ID {
		t.Fatalf("finding identity crossed invocations: %q", first.Result.Findings[0].ID)
	}
}

func TestCodexReviewSourceFindingsAreCrossRoundFingerprintable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	round1Req := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/candidate",
		Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: now,
	}
	round1 := CodexReviewCollection{Result: []byte(
		`{"findings":[` +
			`{"severity":"P1","location":{"path":"daemon/main.go","start_line":10,"end_line":12},"explanation":"unchecked error from Close"},` +
			`{"severity":"P2","location":{"path":"daemon/store.go","start_line":5,"end_line":5},"explanation":"nil map write"}` +
			`]}`), ConfigurationDigest: source.configurationDigest}
	round2Req := round1Req
	round2Req.RunID = "run-2"
	round2Req.HeadSHA = strings.Repeat("d", 40)
	round2 := CodexReviewCollection{Result: []byte(
		`{"findings":[` +
			`{"severity":"P2","location":{"path":"daemon/main.go","start_line":30,"end_line":33},"explanation":"unchecked error from Close"},` +
			`{"severity":"P3","location":{"path":"daemon/store.go","start_line":9,"end_line":9},"explanation":"nil map write"}` +
			`]}`), ConfigurationDigest: source.configurationDigest}

	first := source.normalizeCollection("review-invocation-A", round1Req, round1)
	second := source.normalizeCollection("review-invocation-B", round2Req, round2)
	if first.Result == nil || second.Result == nil {
		t.Fatalf("normalization failed: first=%#v second=%#v", first, second)
	}
	if len(first.Result.Findings) != len(second.Result.Findings) {
		t.Fatalf("round finding counts differ: %d vs %d", len(first.Result.Findings), len(second.Result.Findings))
	}

	fingerprints := func(o CodexReviewSourceOutcome) []domain.FindingFingerprint {
		out := make([]domain.FindingFingerprint, len(o.Result.Findings))
		for i, f := range o.Result.Findings {
			fp, err := f.Fingerprint()
			if err != nil {
				t.Fatalf("surviving finding %d has no computable fingerprint: %v", i, err)
			}
			out[i] = fp
		}
		return out
	}
	fp1, fp2 := fingerprints(first), fingerprints(second)
	for i := range fp1 {
		if fp1[i] != fp2[i] {
			t.Errorf("finding %d fingerprint changed across rounds: %q != %q", i, fp1[i], fp2[i])
		}
		if first.Result.Findings[i].ID == second.Result.Findings[i].ID {
			t.Errorf("finding %d FindingID stable across rounds; per-invocation IDs must differ", i)
		}
	}
}

func TestCodexReviewSourceEmptyExplanationRejectedBySource(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/candidate",
		Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: now,
	}
	outcome := source.normalizeCollection("review-invocation-1", request, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":1,"end_line":1},"explanation":""}]}`),
		ConfigurationDigest: source.configurationDigest,
	})
	err := outcome.Validate()
	if !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("empty-explanation outcome.Validate() = %v, want ErrEmptyField (empty-message rejection)", err)
	}
}
