package operations_test

import (
	"testing"
)

func TestOnboardBuildRecordsTheProfileInactiveBesideTheAdvancedImagePointer(t *testing.T) {
	f := newReviewFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || review.Status != "review_required" {
		t.Fatalf("review = %+v, %v", review, err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.builder.afterBuild = func() { f.gate.allowed = false }
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("onboard activated after the grant changed during the build")
	}
	if f.builder.calls != 1 || f.builder.image.ID == "" {
		t.Fatalf("builder calls = %d, image %+v; want one recorded build", f.builder.calls, f.builder.image)
	}
	if got := f.pointerImage(t); got != f.builder.image.ID {
		t.Fatalf("admitted image pointer = %q, want the built image %q", got, f.builder.image.ID)
	}
	if got := f.recordedProfiles(t); got != 1 {
		t.Fatalf("recorded profiles = %d, want the approved profile recorded", got)
	}
	if got := f.activations(t); got != 0 {
		t.Fatalf("activations = %d, want the recorded profile inactive", got)
	}
}

func TestOnboardNoImageReviewOfAnUnchangedBindingGivesTheReasonItAsksAgain(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || review.Status != "review_required" {
		t.Fatalf("review = %+v, %v", review, err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	if complete, err := f.onboard.Run(t.Context(), f.req); err != nil || complete.Status != "complete" {
		t.Fatalf("approval = %+v, %v", complete, err)
	}
	f.req.ApprovalDigest = ""
	again, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || again.Status != "review_required" {
		t.Fatalf("second review = %+v, %v", again, err)
	}
	if len(again.Changes) != 1 || again.Changes[0].Field != "" || again.Changes[0].Reason == "" {
		t.Fatalf("second review changes = %+v, want one reason that no approval is carried", again.Changes)
	}
}
