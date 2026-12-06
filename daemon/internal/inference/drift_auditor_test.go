package inference_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

func driftAuditorInput() inference.DriftAuditorInput {
	return inference.DriftAuditorInput{
		RunID: "run-1", Round: 6, BaseSHA: "base", HeadSHA: "head-6",
		ApprovedSpecDigest:        "sha256:" + domain.Digest(strings.Repeat("a", 64)),
		ApprovedSpecification:     "approved token-value specification",
		InstructionSnapshotDigest: "sha256:" + domain.Digest(strings.Repeat("b", 64)),
		InstructionSnapshot:       "repository token-value instructions",
		ResolvedPolicyDigest:      "sha256:" + domain.Digest(strings.Repeat("c", 64)),
		DeclaredPaths:             []string{"daemon/**"},
		RoundOneDiff:              "diff --git a/main.go b/main.go\n+token-value round one\n",
		CurrentDiff:               "diff --git a/main.go b/main.go\n+token-value current\n",
		Dispositions: []domain.ReviewDispositionRecord{{
			FindingID: fake.DriftAuditFindingID, RunID: "run-1", Round: 2,
			Disposition: domain.ReviewDispositionFixed, Reason: "wrapped the read in a retry",
			CreatedAt: time.Unix(50, 0).UTC(),
		}},
	}
}

func scriptDriftAudit(driver *fake.Driver, bodies ...string) {
	scripts := make([]fake.Script, 0, len(bodies))
	for _, body := range bodies {
		scripts = append(scripts, fake.Script{Response: inference.Response{Output: []byte(body), ComputeUnits: 1}})
	}
	driver.Script(inference.DriftAuditorSiteID, scripts...)
}

func TestDriftAuditorAllowlistSendsExactlyTheDeclaredFields(t *testing.T) {
	driver := fake.New()
	scriptDriftAudit(driver, fake.DriftAuditConverged)
	client, _, _ := testClient(t, driver, 10)
	input := driftAuditorInput()
	input.DiffMetrics = &domain.ReviewRoundDiffMetrics{
		Cumulative: domain.DiffStats{
			FilesChanged: 4, Additions: 120, Deletions: 7, BaseSHA: "base", HeadSHA: "head-6",
		},
		Round: domain.DiffStats{
			FilesChanged: 1, Additions: 20, Deletions: 2, BaseSHA: "head-5", HeadSHA: "head-6",
		},
	}
	if _, err := client.AuditDrift(context.Background(), "project-1", "run-1", input); err != nil {
		t.Fatal(err)
	}
	requests := driver.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %#v", requests)
	}
	fields := requests[0].Fields
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{
		"adjudication_entries", "approved_spec", "approved_spec_digest", "current_diff",
		"declared_paths", "diff_metrics", "disposition_history", "instruction_snapshot",
		"instruction_snapshot_digest", "resolved_policy_digest", "round", "round_one_diff", "run_id",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("sent fields = %v, want %v", names, want)
	}
	if fields["run_id"] != "run-1" || fields["round"] != "6" ||
		fields["approved_spec"] != "approved [REDACTED] specification" ||
		fields["instruction_snapshot"] != "repository [REDACTED] instructions" ||
		!strings.Contains(fields["round_one_diff"], "[REDACTED] round one") ||
		!strings.Contains(fields["current_diff"], "[REDACTED] current") ||
		fields["disposition_history"] != string(mustJSON(t, input.Dispositions)) ||
		fields["adjudication_entries"] != "null" ||
		fields["diff_metrics"] != string(mustJSON(t, input.DiffMetrics)) {
		t.Fatalf("fields = %#v", fields)
	}
	if requests[0].InputDigest != contentaddr.Sum(mustJSON(t, fields)) {
		t.Fatal("input digest does not bind drift auditor fields")
	}
}

func TestDriftAuditorVerdictFixturesReturnBoundArtifacts(t *testing.T) {
	cases := map[string]struct {
		body       string
		verdict    domain.DriftVerdict
		confidence domain.AdjudicationConfidence
		reversals  []domain.FindingID
	}{
		"converged": {fake.DriftAuditConverged, domain.DriftVerdictConverged, domain.ConfidenceHigh, nil},
		"over hardened": {
			fake.DriftAuditOverHardened, domain.DriftVerdictOverHardened, domain.ConfidenceHigh,
			[]domain.FindingID{fake.DriftAuditFindingID},
		},
		"stuck": {fake.DriftAuditStuck, domain.DriftVerdictStuck, domain.ConfidenceMedium, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			driver := fake.New()
			scriptDriftAudit(driver, tc.body)
			client, _, _ := testClient(t, driver, 10)
			input := driftAuditorInput()
			audit, err := client.AuditDrift(context.Background(), "project-1", "run-1", input)
			if err != nil {
				t.Fatal(err)
			}
			if audit.RunID != input.RunID || audit.Round != input.Round ||
				audit.BaseSHA != input.BaseSHA || audit.HeadSHA != input.HeadSHA ||
				audit.ApprovedSpecDigest != input.ApprovedSpecDigest ||
				audit.ResolvedPolicyDigest != input.ResolvedPolicyDigest ||
				!audit.CreatedAt.Equal(time.Unix(100, 0)) {
				t.Fatalf("artifact binding = %#v", audit)
			}
			var cited []domain.FindingID
			for _, reversal := range audit.Reversals {
				cited = append(cited, reversal.FindingID)
			}
			if audit.Verdict != tc.verdict || audit.Confidence != tc.confidence ||
				!slices.Equal(cited, tc.reversals) {
				t.Fatalf("artifact verdict = %#v", audit)
			}
			if err := audit.Validate(); err != nil {
				t.Fatal(err)
			}
			encoded, err := audit.Encode()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := domain.DecodeDriftAudit(encoded)
			if err != nil || !reflect.DeepEqual(decoded, audit) {
				t.Fatalf("round trip = %#v, %v, want %#v", decoded, err, audit)
			}
		})
	}
}

func TestDriftAuditorCallFailuresReturnTypedUnavailable(t *testing.T) {
	overLimit := driftAuditorInput()
	overLimit.CurrentDiff = strings.Repeat("x", 2<<20)
	binaryDiff := driftAuditorInput()
	binaryDiff.RoundOneDiff = "GIT binary patch\n\xff\xfe"
	unboundRound := driftAuditorInput()
	unboundRound.Round = 0
	cases := map[string]struct {
		driver inference.Driver
		input  inference.DriftAuditorInput
		calls  int
	}{
		"inference down": {nil, driftAuditorInput(), 0},
		"driver error": {func() inference.Driver {
			driver := fake.New()
			driver.Script(inference.DriftAuditorSiteID, fake.Script{Err: errors.New("provider refused")})
			return driver
		}(), driftAuditorInput(), 1},
		"over compute bound": {func() inference.Driver {
			driver := fake.New()
			driver.Script(inference.DriftAuditorSiteID, fake.Script{Response: inference.Response{
				Output: []byte(fake.DriftAuditConverged), ComputeUnits: 10_001,
			}})
			return driver
		}(), driftAuditorInput(), 1},
		"input over limit": {fake.New(), overLimit, 0},
		"diff not utf8":    {fake.New(), binaryDiff, 0},
		"unbound round": {func() inference.Driver {
			driver := fake.New()
			scriptDriftAudit(driver, fake.DriftAuditConverged)
			return driver
		}(), unboundRound, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client, _, _ := testClient(t, tc.driver, 10)
			audit, err := client.AuditDrift(context.Background(), "project-1", "run-1", tc.input)
			if !errors.Is(err, inference.ErrDriftAuditNotAvailable) || !reflect.DeepEqual(audit, domain.DriftAudit{}) {
				t.Fatalf("AuditDrift = %#v, %v", audit, err)
			}
			if driver, ok := tc.driver.(*fake.Driver); ok && len(driver.Requests()) != tc.calls {
				t.Fatalf("provider calls = %d, want %d", len(driver.Requests()), tc.calls)
			}
		})
	}
}
