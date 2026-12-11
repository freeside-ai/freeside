package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestDeliveryStatusVocabulary(t *testing.T) {
	want := map[DeliveryStatus]bool{
		DeliverySubmitted:       true,
		DeliveryChannelAccepted: true,
		DeliveryOpened:          true,
	}
	if len(AllDeliveryStatuses) != len(want) {
		t.Fatalf("AllDeliveryStatuses = %v, want exactly %d honest statuses", AllDeliveryStatuses, len(want))
	}
	for _, s := range AllDeliveryStatuses {
		if !want[s] {
			t.Errorf("unexpected delivery status %q", s)
		}
		if strings.Contains(strings.ToLower(string(s)), "deliver") {
			t.Errorf("delivery status %q implies delivery; channel acceptance is never called delivered", s)
		}
	}
	if DeliveryChannelAccepted == "delivered" {
		t.Error("channel acceptance must not be represented as delivered")
	}
}

func TestSensitivityClassMoreRestrictiveThan(t *testing.T) {
	invalid := SensitivityClass("")
	order := []SensitivityClass{SensitivityNormal, SensitivitySensitive, SensitivityHigh}

	for i, lower := range order {
		for j, higher := range order {
			got := higher.MoreRestrictiveThan(lower)
			want := j > i
			if got != want {
				t.Fatalf("%q.MoreRestrictiveThan(%q) = %v, want %v", higher, lower, got, want)
			}
		}
	}
	for _, c := range order {
		if !invalid.MoreRestrictiveThan(c) {
			t.Fatalf("invalid class should be more restrictive than %q", c)
		}
		if c.MoreRestrictiveThan(invalid) {
			t.Fatalf("%q should not be more restrictive than the invalid class", c)
		}
	}
	if invalid.MoreRestrictiveThan(invalid) {
		t.Fatal("invalid class is not more restrictive than itself")
	}
}

func TestProposedCompatibilityWidensToItsTwinNeverAllowed(t *testing.T) {
	for _, proposed := range AllProposedCompatibilities {
		widened := proposed.compatibility()
		if widened == CompatibilityAllowed || string(widened) != string(proposed) || !widened.valid() {
			t.Errorf("%q.compatibility() = %q, want its valid non-allowed twin", proposed, widened)
		}
	}
}

func TestInvalidAdjudicationConfidenceNeverMeetsAValidThreshold(t *testing.T) {
	for _, threshold := range AllDispatchThresholds {
		for _, confidence := range []AdjudicationConfidence{"", "elevated"} {
			if confidence.meets(threshold) {
				t.Errorf("%q.meets(%q) = true, want false", confidence, threshold)
			}
		}
	}
}

func TestOrderedEnumSlicesKeepTheirOrder(t *testing.T) {
	t.Parallel()
	if want := []FindingSeverity{FindingSeverityP0, FindingSeverityP1, FindingSeverityP2, FindingSeverityP3}; !slices.Equal(AllFindingSeverities, want) {
		t.Errorf("AllFindingSeverities = %v, want severity order %v", AllFindingSeverities, want)
	}
	if want := []AdjudicationConfidence{ConfidenceLow, ConfidenceMedium, ConfidenceHigh}; !slices.Equal(AllAdjudicationConfidences, want) {
		t.Errorf("AllAdjudicationConfidences = %v, want ascending %v", AllAdjudicationConfidences, want)
	}
	if want := []DispatchThreshold{DispatchThresholdMedium, DispatchThresholdHigh}; !slices.Equal(AllDispatchThresholds, want) {
		t.Errorf("AllDispatchThresholds = %v, want ascending %v", AllDispatchThresholds, want)
	}
}

func assertEnumValidPredicate[T interface {
	~string
	valid() bool
}](t *testing.T, all []T) {
	t.Helper()
	if len(all) == 0 {
		t.Errorf("%T: empty registration slice", *new(T))
	}
	for _, member := range all {
		if !member.valid() {
			t.Errorf("%T: valid() rejected declared member %q", member, member)
		}
	}
	if T("").valid() || T("__invalid__").valid() {
		t.Errorf("%T: valid() accepted zero or unknown value", *new(T))
	}
}

func TestUncalledEnumValidPredicates(t *testing.T) {
	t.Parallel()
	assertEnumValidPredicate(t, AllSupersessionKinds)
	assertEnumValidPredicate(t, AllRetryOutlooks)
	assertEnumValidPredicate(t, AllClosureReferences)
	assertEnumValidPredicate(t, AllClosureHolds)
	assertEnumValidPredicate(t, AllClosureItems)
	assertEnumValidPredicate(t, AllScreeningVerdicts)
	assertEnumValidPredicate(t, AllCommandKinds)
	assertEnumValidPredicate(t, AllLaunchShapes)
	assertEnumValidPredicate(t, AllVendorInstructionDeliveries)
	assertEnumValidPredicate(t, AllConnectionModes)
	assertEnumValidPredicate(t, AllDeviceScopes)
	assertEnumValidPredicate(t, AllIssueCommentWorkflowChanges)
	assertEnumValidPredicate(t, AllDaemonFeatures)
	assertEnumValidPredicate(t, AllCommandRequestRejectionReasons)
	assertEnumValidPredicate(t, AllFailureDispositions)
	assertEnumValidPredicate(t, AllInvocationLivenesses)
	assertEnumValidPredicate(t, AllProjectReadinessChecks)
	assertEnumValidPredicate(t, AllReviewProgressStates)
	assertEnumValidPredicate(t, AllReviewSourceKinds)
	assertEnumValidPredicate(t, AllReviewEvidenceAvailabilities)
	assertEnumValidPredicate(t, AllReviewContentKinds)
	assertEnumValidPredicate(t, AllReviewSubjectKinds)
	assertEnumValidPredicate(t, AllRunTimeClasses)
	assertEnumValidPredicate(t, AllTaskLifecycles)
	assertEnumValidPredicate(t, AllTaskRunRoles)
	assertEnumValidPredicate(t, AllUnattendedAdmissions)
	assertEnumValidPredicate(t, AllUnattendedStopKinds)
	assertEnumValidPredicate(t, AllWorkflowPolicyOrigins)
}
