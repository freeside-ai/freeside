package engine

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestProductionPublicationRouteEnum(t *testing.T) {
	t.Parallel()
	seen := map[productionPublicationRoute]bool{}
	for _, route := range allProductionPublicationRoutes {
		if !route.valid() {
			t.Errorf("route %q is listed but not valid", route)
		}
		if seen[route] {
			t.Errorf("route %q is listed twice", route)
		}
		seen[route] = true
	}
	if productionPublicationRoute("").valid() {
		t.Error("zero route is valid")
	}
}

func TestProductionPublicationTaskRoute(t *testing.T) {
	t.Parallel()
	const producer = domain.InvocationID("inv-producer")
	reentry := &domain.PublicationSuccessorReentry{BaseSHA: "base", HeadSHA: "head"}
	successor := func(version string, origin domain.PublicationSuccessorOrigin, reentry *domain.PublicationSuccessorReentry) *domain.PublicationSuccessor {
		return &domain.PublicationSuccessor{Version: version, Origin: origin, Reentry: reentry}
	}
	readinessInvalidation := func() *domain.PublicationSuccessor {
		return successor(domain.PublicationReentryVersion, domain.PublicationSuccessorReadinessInvalidation, reentry)
	}
	continuation := &domain.PublicationContinuationIntent{}

	for _, tc := range []struct {
		name string
		task productionPublicationTask
		want productionPublicationRoute
	}{
		{
			name: "no successor or continuation",
			task: productionPublicationTask{ProducingInvocationID: producer},
			want: productionPublicationRouteForward,
		},
		{
			name: "feedback successor",
			task: productionPublicationTask{
				ProducingInvocationID: producer,
				Successor:             successor(domain.PublicationSuccessorVersion, "", nil),
			},
			want: productionPublicationRouteForward,
		},
		{
			name: "remediation continuation successor (v2) without continuation intent",
			task: productionPublicationTask{
				ProducingInvocationID: producer,
				Successor: successor(domain.PublicationContinuationVersion,
					domain.PublicationSuccessorRemediation, nil),
			},
			want: productionPublicationRouteForward,
		},
		{
			name: "handoff conflict successor",
			task: productionPublicationTask{
				ProducingInvocationID: producer,
				Successor: successor(domain.PublicationHandoffConflictVersion,
					domain.PublicationSuccessorHandoffConflict, reentry),
			},
			want: productionPublicationRouteForward,
		},
		{
			name: "readiness invalidation successor without producer",
			task: productionPublicationTask{Successor: readinessInvalidation()},
			want: productionPublicationRouteReentryInPlace,
		},
		{
			name: "external review successor without producer",
			task: productionPublicationTask{
				Successor: successor(domain.PublicationExternalReviewVersion,
					domain.PublicationSuccessorExternalReview, reentry),
			},
			want: productionPublicationRouteReentryInPlace,
		},
		{
			name: "continuation without successor",
			task: productionPublicationTask{ProducingInvocationID: producer, continuation: continuation},
			want: productionPublicationRouteContinuation,
		},
		{
			name: "continuation on in-place re-entry",
			task: productionPublicationTask{Successor: readinessInvalidation(), continuation: continuation},
			want: productionPublicationRouteReentryInPlace,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.task.route()
			if got != tc.want {
				t.Errorf("route() = %q, want %q", got, tc.want)
			}
			if !slices.Contains(allProductionPublicationRoutes, got) {
				t.Errorf("route() = %q, not in allProductionPublicationRoutes", got)
			}
		})
	}
}

func TestProductionRunIDFromPublicationTaskKeyReadsOnlyKeysThisLaneFiles(t *testing.T) {
	t.Parallel()
	if runID, ok := productionRunIDFromPublicationTaskKey(productionPublicationTaskKey("run-1")); !ok || runID != "run-1" {
		t.Fatalf("round trip = %q, %t; want run-1", runID, ok)
	}
	for _, key := range []string{productionPublicationTaskKey(""), "production-publication-reentry/run-1/x", "run-1"} {
		if runID, ok := productionRunIDFromPublicationTaskKey(key); ok {
			t.Errorf("productionRunIDFromPublicationTaskKey(%q) = %q, want no run", key, runID)
		}
	}
}

func TestWaitingReevaluationRunWaitsOnlyForAReevaluationIntent(t *testing.T) {
	t.Parallel()
	pending := fmt.Errorf("reconstruct: %w", errReevaluationPredecessorPending)
	intent := store.QueueEntry{
		Kind:           signet.PublicationReevaluationRequestedKind,
		IdempotencyKey: signet.PublicationReevaluationKey("run-1", "command-1"),
	}
	if runID, waiting := waitingReevaluationRun(intent, pending); !waiting || runID != "run-1" {
		t.Fatalf("reevaluation intent = %q, %t; want it to wait on run-1", runID, waiting)
	}
	continuation := intent
	continuation.Kind = KindProductionPublicationRequested
	if runID, waiting := waitingReevaluationRun(continuation, pending); waiting {
		t.Fatalf("an entry of another kind waits on %q", runID)
	}
}

func TestGitPublicationTransportRefusesACheckoutItDidNotIssue(t *testing.T) {
	t.Parallel()
	adapter, err := NewGitPublicationTransport(&publish.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewGitPublicationTransport(&publish.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	foreign := map[string]PublicationCheckout{
		"a checkout no adapter issued":      stubPublicationCheckout{dir: t.TempDir(), baseSHA: head},
		"another adapter's sealed checkout": gitPublicationCheckout{owner: other},
	}
	for name, checkout := range foreign {
		ctx := t.Context()
		_, pushErr := adapter.PushHead(ctx, checkout, publish.GatedHead{})
		_, fetchErr := adapter.FetchHead(ctx, checkout, "feat/x", head)
		_, mergeErr := adapter.ProspectiveMerge(ctx, checkout, head)
		_, ontoErr := adapter.ProspectiveMergeOnto(ctx, checkout, head, head)
		_, proveErr := adapter.ProveRebase(ctx, checkout, head, head, head)
		_, updateErr := adapter.UpdateHead(ctx, checkout, publish.GatedUpdate{})
		calls := map[string]error{
			"RetainWorktree":       adapter.RetainWorktree(ctx, checkout, t.TempDir(), head),
			"PushHead":             pushErr,
			"FetchHead":            fetchErr,
			"ProspectiveMerge":     mergeErr,
			"ProspectiveMergeOnto": ontoErr,
			"FetchPullHead":        adapter.FetchPullHead(ctx, checkout, 1, head, head),
			"ProveRebase":          proveErr,
			"UpdateHead":           updateErr,
		}
		for method, err := range calls {
			if !errors.Is(err, ErrForeignPublicationCheckout) {
				t.Errorf("%s with %s = %v, want %v", method, name, err, ErrForeignPublicationCheckout)
			}
		}
	}
}

func TestPublishCandidateRefusesASuccessorUpdateOnACreateOnlyTransport(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{transport: fetchBaseTransport{}}
	task := productionPublicationTask{RunID: "run-1", Successor: &domain.PublicationSuccessor{}}
	_, err := w.publishCandidate(t.Context(), task, false, publish.Candidate{}, stubPublicationCheckout{})
	if err == nil || !strings.Contains(err.Error(), "does not support authenticated successor updates") {
		t.Fatalf("publishCandidate() error = %v, want the create-only refusal", err)
	}
}

func TestCompatibleTerminalItemAdoptsTheStoredTaskOnlyWhenTheRebuiltItemNamesNone(t *testing.T) {
	t.Parallel()
	st := watchTestStore(t)
	expected := watchTestItem(t, st, domain.StatusOpen)
	stored := domain.TaskID("task-stored")
	current := expected
	current.Subject.TaskID = &stored
	if !compatibleTerminalItem(expected, current) {
		t.Fatal("stored item carrying its authenticated task rejected against a rebuilt item without one")
	}
	other := domain.TaskID("task-other")
	expected.Subject.TaskID = &other
	if compatibleTerminalItem(expected, current) {
		t.Fatal("stored item naming a different task accepted")
	}
}

func TestCompatibleTerminalItemIgnoresARequiredCheckReading(t *testing.T) {
	t.Parallel()
	st := watchTestStore(t)
	expected := watchTestItem(t, st, domain.StatusOpen)
	expected.PRHeadSHA = strings.Repeat("b", 40)
	current := expected
	current.ItemVersion = expected.ItemVersion + 1
	current.RequiredCheck = &domain.RequiredCheck{
		State: domain.RequiredCheckPending, HeadSHA: expected.PRHeadSHA,
		ObservedAt: time.Date(2026, 11, 24, 17, 24, 1, 0, time.UTC),
	}
	if err := current.Validate(); err != nil {
		t.Fatal(err)
	}
	if !compatibleTerminalItem(expected, current) {
		t.Fatal("open ready item carrying a required-check reading rejected during recovery compatibility")
	}
	foreign := current
	foreign.Reason = "a different item"
	if compatibleTerminalItem(expected, foreign) {
		t.Fatal("genuinely different item accepted")
	}
}

func TestCandidateFindingsTakesTheStanceFromTheBoundProfileAndBlocksVerification(t *testing.T) {
	t.Parallel()
	got := candidateFindings(
		[]importer.Finding{{Kind: importer.FindingAutomationControlPath, Path: ".github/workflows/ci.yml", Detail: "added"}},
		[]verify.Finding{{Kind: verify.FindingVerificationControlPath, Path: "README.md"}},
		domain.AutomationChangesAdvisory,
	)
	if len(got) != 2 {
		t.Fatalf("candidateFindings() = %d findings, want 2", len(got))
	}
	if got[0].Disposition != domain.DispositionAdvisory {
		t.Fatalf("automation-control finding under the advisory stance = %q, want advisory", got[0].Disposition)
	}
	if got[1].Disposition != domain.DispositionBlocking || got[1].Origin != domain.FindingOriginVerification {
		t.Fatalf("verification finding under the advisory stance = %+v, want a blocking verification finding", got[1])
	}
}

func TestVerificationCandidateFindingsAddNothingBeyondTheVerifierFields(t *testing.T) {
	t.Parallel()
	in := []verify.Finding{
		{Path: "ci/verify.sh", Kind: verify.FindingRecipeDivergence, Detail: "recipe differs from the approved one"},
		{PathHex: "ff2e796d6c", Kind: verify.FindingVerificationControlPath, Detail: "verification_control_path"},
	}
	category := domain.ControlPlaneVerificationRecipes
	want := make([]domain.CandidateFinding, 0, len(in))
	for _, finding := range in {
		want = append(want, domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: &category,
			Origin: domain.FindingOriginVerification, Kind: string(finding.Kind),
			Path: finding.Path, PathHex: finding.PathHex, Detail: finding.Detail,
			Disposition: domain.DispositionBlocking,
		})
	}
	got := verificationCandidateFindings(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projection = %#v, want each verifier finding's path, kind, and detail and nothing more: %#v", got, want)
	}
	for _, finding := range got {
		if err := finding.Validate(); err != nil {
			t.Fatalf("projected finding %#v invalid: %v", finding, err)
		}
	}
}
