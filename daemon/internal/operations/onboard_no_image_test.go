package operations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const noImageProject = domain.ProjectID("project-no-image")

// pinnedImageApproval is newReviewFixture's image approval digest. It proves
// that no-image onboarding leaves the image-review digest format unchanged and
// distinct from a no-image review. Moved for #3198 because the proposed trust
// profile now carries the issues workflow keys.
const pinnedImageApproval = domain.Digest("sha256:8c6441b412b14bfcd830bcf096d74c30f82f13bbded0ff4227f057c4a5e26898")

var noImageSetAt = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// newNoImageFixture is newReviewFixture's repository asking for no project
// image. It has no builder and reads no baked inputs, so a run that needed
// either would fail.
func newNoImageFixture(t *testing.T) *carryFixture {
	t.Helper()
	f := newReviewFixture(t)
	recipe, err := recipeAtAnyCommit(t.Context(), carryCommitA)
	if err != nil {
		t.Fatal(err)
	}
	f.req.Image = projectimage.Request{}
	f.req.NoImage = &operations.NoImageRequest{ProjectID: noImageProject, CommitSHA: carryCommitA, Recipe: recipe}
	f.onboard.Builder, f.onboard.BaseInputs = nil, nil
	f.onboard.Bindings = appendBinding
	return f
}

func appendBinding(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID, binding domain.RecipeBinding,
) error {
	value, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	_, err = tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
		ProjectID: project, Section: domain.ProjectSectionRecipeBinding, Value: value, SetBy: "cli:test",
	}, noImageSetAt)
	return err
}

// settings are the project's stored settings revisions, oldest first.
func (f *carryFixture) settings(t *testing.T) []domain.ProjectSettingsRevision {
	t.Helper()
	var revisions []domain.ProjectSettingsRevision
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		revisions, err = tx.ProjectSettingsRevisions(t.Context(), noImageProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return revisions
}

func (f *carryFixture) setSection(t *testing.T, section domain.ProjectSettingsSection, value string) {
	t.Helper()
	if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
			ProjectID: noImageProject, Section: section, Value: json.RawMessage(value), SetBy: "cli:test",
		}, noImageSetAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *carryFixture) requireNothingWritten(t *testing.T, after string) {
	t.Helper()
	if got := f.settings(t); len(got) != 0 {
		t.Fatalf("%s wrote settings %+v", after, got)
	}
	if got := f.activations(t); got != 0 {
		t.Fatalf("%s left %d activation(s)", after, got)
	}
}

// requireBound fails unless the project's whole settings record is one
// recipe_binding revision naming commit.
func (f *carryFixture) requireBound(t *testing.T, commit string) {
	t.Helper()
	revisions := f.settings(t)
	if len(revisions) != 1 || revisions[0].Section != domain.ProjectSectionRecipeBinding {
		t.Fatalf("settings = %+v, want one recipe_binding revision", revisions)
	}
	var binding domain.RecipeBinding
	if err := json.Unmarshal(revisions[0].Value, &binding); err != nil {
		t.Fatal(err)
	}
	if err := binding.Validate(); err != nil || binding.CommitSHA != commit || binding.RepositoryID != f.req.RepositoryID ||
		binding.Repository != f.req.Repository {
		t.Fatalf("binding = %+v (%v), want commit %s", binding, err, commit)
	}
}

// TestOnboardNoImageBindsTheReviewedRecipe: nothing is written until the
// owner's digest matches the review; then the project's settings hold the
// binding and its profile is active, with no image built or recorded.
func TestOnboardNoImageBindsTheReviewedRecipe(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || review.Status != "review_required" {
		t.Fatalf("review = %+v, %v", review, err)
	}
	if review.RecipeBinding == nil || review.RecipeBinding.CommitSHA != carryCommitA ||
		review.RecipeBinding.ProjectID != noImageProject {
		t.Fatalf("review shows binding %+v, want the project's at the reviewed commit", review.RecipeBinding)
	}
	f.requireNothingWritten(t, "the review")
	f.req.ApprovalDigest = domain.Digest("sha256:" + strings.Repeat("0", 64))
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an approval of another digest applied")
	}
	f.requireNothingWritten(t, "an approval of another digest")

	beforeApprove, err := f.st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	complete, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || complete.Status != "complete" || complete.ProjectImage != nil {
		t.Fatalf("approval = %+v, %v", complete, err)
	}
	afterApprove, err := f.st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if afterApprove.Revision <= beforeApprove.Revision {
		t.Fatalf("server revision after no-image approval = %d, want > %d", afterApprove.Revision, beforeApprove.Revision)
	}
	f.requireBound(t, carryCommitA)
	if got := f.activeDigest(t); got != review.Profile.ProfileDigest {
		t.Fatalf("active profile = %s, want the approved %s", got, review.Profile.ProfileDigest)
	}
	var images []domain.ProjectImage
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		images, err = tx.ListProjectImages(t.Context(), f.req.RepositoryID)
		return err
	}); err != nil || len(images) != 0 {
		t.Fatalf("recorded images %+v (%v), want none", images, err)
	}
	body, err := json.Marshal(complete)
	if err != nil || strings.Contains(string(body), `"image_request"`) {
		t.Fatalf("result %s (%v) names an image request", body, err)
	}

	// A review never carries: the same request with no digest asks again,
	// though its profile is already active.
	f.req.ApprovalDigest = ""
	again, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || again.Status != "review_required" || again.Carried {
		t.Fatalf("second review = %+v, %v; want another approval asked for", again, err)
	}
	// A changed recipe shows its old and new digests.
	f.req.NoImage.Recipe = []byte(`{"commands":[["changed"]],"capture":"none"}`)
	changed, err := f.onboard.Run(t.Context(), f.req)
	if err != nil || !slices.ContainsFunc(changed.Changes, func(change operations.OnboardChange) bool {
		return change.Field == "recipe_binding.recipe_digest" &&
			string(change.Approved) == `"`+string(review.RecipeBinding.RecipeDigest)+`"` &&
			string(change.Proposed) == `"`+string(changed.RecipeBinding.RecipeDigest)+`"`
	}) {
		t.Fatalf("review of a changed recipe = %+v, %v; want the recipe digest's change", changed.Changes, err)
	}
}

// TestOnboardApprovalDigestKinds: an image review's digest matches its pinned
// value (updated for #3198 when the proposed profile gained the issues keys),
// and no approval of one kind is an approval of the other.
func TestOnboardApprovalDigestKinds(t *testing.T) {
	image := newReviewFixture(t)
	imageReview, err := image.onboard.Run(t.Context(), image.req)
	if err != nil {
		t.Fatal(err)
	}
	if imageReview.ApprovalDigest != pinnedImageApproval {
		t.Fatalf("image approval digest = %s, want the pinned %s", imageReview.ApprovalDigest, pinnedImageApproval)
	}
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if review.ApprovalDigest == imageReview.ApprovalDigest {
		t.Fatal("a no-image review has the image review's digest")
	}
	f.req.ApprovalDigest = imageReview.ApprovalDigest
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an image approval applied to a no-image request")
	}
	f.requireNothingWritten(t, "an image approval")
	// The digest binds the project whose settings the approval writes.
	f.req.ApprovalDigest = review.ApprovalDigest
	f.req.NoImage.ProjectID = "project-another"
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an approval applied to another project")
	}
}

// TestOnboardNoImageAtAMovedTip: an approval at a moved tip binds the tip
// when its recipe is the reviewed one, and otherwise refuses, naming the
// recipe.
func TestOnboardNoImageAtAMovedTip(t *testing.T) {
	for name, tc := range map[string]struct {
		recipe string
		bound  bool
	}{
		"unchanged recipe": {bound: true},
		"changed recipe":   {recipe: `{"commands":[["npm","run","check"]],"capture":"none"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNoImageFixture(t)
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			f.req.ApprovalDigest = review.ApprovalDigest
			f.moveTip(carryCommitB)
			if tc.recipe != "" {
				f.onboard.Recipe = func(context.Context, string) ([]byte, error) { return []byte(tc.recipe), nil }
			}
			complete, err := f.onboard.Run(t.Context(), f.req)
			if tc.bound {
				if err != nil || complete.ReviewedCommitSHA != carryCommitA ||
					complete.RecipeBinding.CommitSHA != carryCommitB {
					t.Fatalf("approval at a moved tip = %+v, %v", complete, err)
				}
				f.requireBound(t, carryCommitB)
				return
			}
			var moved *operations.MovedTipError
			if !errors.As(err, &moved) || !slices.ContainsFunc(moved.Changes, func(c operations.OnboardChange) bool {
				return c.Field == "recipe_binding.recipe_digest"
			}) {
				t.Fatalf("approval at a changed tip: err = %v, changes %+v", err, changesOf(moved))
			}
			f.requireNothingWritten(t, "a refused approval")
		})
	}
}

// TestOnboardNoImageRefusesBeforeReview: settings the binding cannot join
// refuse the request before it audits or promotes anything, even with the
// digest of an earlier review in hand.
func TestOnboardNoImageRefusesBeforeReview(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(*testing.T, *carryFixture)
		want    error
	}{
		"agent image": {func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionAgentImage, `"ghcr.io/example/project@sha256:`+strings.Repeat("a", 64)+`"`)
		}, domain.ErrProjectRecipeSourceAmbiguous},
		"repository section of another repository": {func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionRepository, `{"repo":"example/other","repository_id":45,"base_ref":"main"}`)
		}, store.ErrProjectRepositoryMismatch},
		"repository section of another base ref": {func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionRepository,
				fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":"dev"}`, f.req.Repository, f.req.RepositoryID))
		}, store.ErrProjectRepositoryMismatch},
		"projects row of another repository": {func(t *testing.T, f *carryFixture) {
			bound, err := domain.NewProject(noImageProject, "example/other", 45)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				return tx.RegisterProject(t.Context(), bound)
			}); err != nil {
				t.Fatal(err)
			}
		}, store.ErrProjectRepositoryMismatch},
		"warded writers": {func(t *testing.T, f *carryFixture) {
			f.setSection(t, domain.ProjectSectionWriterClass, `"`+string(domain.BackendFreshVMReadOnlyVolumeHandoff)+`"`)
		}, domain.ErrWardedWithoutProjectImage},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNoImageFixture(t)
			review, err := f.onboard.Run(t.Context(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			tc.arrange(t, f)
			f.onboard.Auditor = hookedAuditor{audit: f.audit, during: func() { t.Error("a refused request audited the repository") }}
			for _, digest := range []domain.Digest{"", review.ApprovalDigest} {
				f.req.ApprovalDigest = digest
				if _, err := f.onboard.Run(t.Context(), f.req); !errors.Is(err, tc.want) {
					t.Fatalf("Run with digest %q = %v, want %v", digest, err, tc.want)
				}
			}
			if got := f.activations(t); got != 0 {
				t.Fatalf("a refused request left %d activation(s)", got)
			}
		})
	}
}

// TestOnboardNoImageRerunAfterFailedActivation: an approval whose binding
// was written but whose activation failed completes on a rerun and appends
// no second revision.
func TestOnboardNoImageRerunAfterFailedActivation(t *testing.T) {
	f := newNoImageFixture(t)
	review, err := f.onboard.Run(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.req.ApprovalDigest = review.ApprovalDigest
	f.onboard.Bindings = func(
		ctx context.Context, tx *store.WriteTx, project domain.ProjectID, binding domain.RecipeBinding,
	) error {
		f.gate.allowed = false
		return appendBinding(ctx, tx, project, binding)
	}
	if _, err := f.onboard.Run(t.Context(), f.req); err == nil {
		t.Fatal("an approval whose authority was revoked before activation completed")
	}
	f.requireBound(t, carryCommitA)
	if got := f.activations(t); got != 0 {
		t.Fatalf("the failed activation left %d activation(s)", got)
	}
	// With no active profile, a re-review still shows a recipe the binding
	// doesn't name.
	changedReq := f.req
	changedReq.ApprovalDigest = ""
	changedNoImage := *f.req.NoImage
	changedNoImage.Recipe = []byte(`{"commands":[["changed"]],"capture":"none"}`)
	changedReq.NoImage = &changedNoImage
	f.gate.allowed = true
	if changed, err := f.onboard.Run(t.Context(), changedReq); err != nil ||
		len(changed.Changes) != 1 || changed.Changes[0].Field != "recipe_binding.recipe_digest" {
		t.Fatalf("review of a changed recipe = %+v, %v; want only its change", changed.Changes, err)
	}
	f.gate.allowed = false
	f.gate.allowed = true
	if complete, err := f.onboard.Run(t.Context(), f.req); err != nil || complete.Status != "complete" {
		t.Fatalf("rerun = %+v, %v", complete, err)
	}
	f.requireBound(t, carryCommitA)
	if got := f.activeDigest(t); got != review.Profile.ProfileDigest {
		t.Fatalf("active profile = %s, want the approved %s", got, review.Profile.ProfileDigest)
	}
}
