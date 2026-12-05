package publish_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func fixtureOutcome() publish.Outcome {
	return publish.Outcome{
		Identity:         "sha256:01c663f9a986e10d214b2c31c75fa5088e2995674a8e8f2ba959111e06a23fb8",
		Repo:             "freeside-ai/evidence-repo",
		BaseRef:          "main",
		HeadSHA:          "6dcb09b5b57875f334f61aebed695e2e4193db5e",
		Branch:           "freeside/publish/01c663f9a986e10d",
		PRNumber:         101,
		EvidenceEligible: true,
	}
}

// TestOutcomeGolden pins the encoded inbox payload: the outcome row
// outlives any single daemon build, so a later read must decode what an
// older build recorded.
func TestOutcomeGolden(t *testing.T) {
	t.Parallel()
	payload, err := fixtureOutcome().Encode()
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "publication-outcome", append(payload, '\n'))
}

// TestOutcomeRoundTrip: Encode then DecodeOutcome returns the same
// outcome.
func TestOutcomeRoundTrip(t *testing.T) {
	t.Parallel()
	payload, err := fixtureOutcome().Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := publish.DecodeOutcome(payload)
	if err != nil {
		t.Fatal(err)
	}
	if got != fixtureOutcome() {
		t.Errorf("round trip = %+v, want %+v", got, fixtureOutcome())
	}
}

// TestOutcomeValidation: a malformed outcome neither encodes nor
// decodes; a decoded inbox row is a reconstructed value, so decode
// re-validates rather than trusting it.
func TestOutcomeValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*publish.Outcome){
		"empty identity":      func(o *publish.Outcome) { o.Identity = "" },
		"non-digest identity": func(o *publish.Outcome) { o.Identity = "freeside/publish/abcd" },
		"truncated identity":  func(o *publish.Outcome) { o.Identity = "sha256:abcd" },
		"empty repo":          func(o *publish.Outcome) { o.Repo = "" },
		"empty base ref":      func(o *publish.Outcome) { o.BaseRef = "" },
		"empty head sha":      func(o *publish.Outcome) { o.HeadSHA = "" },
		"empty branch":        func(o *publish.Outcome) { o.Branch = "" },
		"mismatched branch":   func(o *publish.Outcome) { o.Branch = "freeside/publish/ffffffffffffffff" },
		"zero pr number":      func(o *publish.Outcome) { o.PRNumber = 0 },
		"negative pr number":  func(o *publish.Outcome) { o.PRNumber = -1 },
		"ineligible evidence": func(o *publish.Outcome) { o.EvidenceEligible = false },
	}
	for name, mutate := range cases {
		o := fixtureOutcome()
		mutate(&o)
		if _, err := o.Encode(); err == nil {
			t.Errorf("%s: Encode accepted, want error", name)
		}
	}

	if _, err := publish.DecodeOutcome([]byte(`not json`)); err == nil {
		t.Error("DecodeOutcome accepted non-JSON, want error")
	}
	// Unknown fields fail closed: a payload this build cannot fully
	// interpret must not be trusted as a recorded result.
	payload, err := fixtureOutcome().Encode()
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(string(payload), "{", `{"force":true,`, 1)
	if _, err := publish.DecodeOutcome([]byte(widened)); err == nil {
		t.Error("DecodeOutcome accepted an unknown field, want error")
	}
	// Trailing data fails closed the same way.
	for name, trailer := range map[string]string{
		"second JSON value": ` {"other":true}`,
		"garbage":           `garbage`,
	} {
		if _, err := publish.DecodeOutcome([]byte(string(payload) + trailer)); err == nil {
			t.Errorf("DecodeOutcome accepted trailing %s, want error", name)
		}
	}
}

// TestOutcomeKeyIsKindNamespacedFullDigest: the inbox key is the kind
// prefix plus the full identity digest — namespaced so it cannot collide
// with another inbox kind, and carrying the full digest (not the 16-hex
// branch prefix) so two identities sharing a branch-name prefix cannot
// alias one outcome row.
func TestOutcomeKeyIsKindNamespacedFullDigest(t *testing.T) {
	t.Parallel()
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatal(err)
	}
	key := publish.OutcomeKey(id)
	want := publish.IntentKindOutcome + "/" + string(id.Digest())
	if key != want {
		t.Errorf("OutcomeKey = %q, want %q", key, want)
	}
	// The full digest must be present, not merely the branch's 16-hex
	// prefix.
	if !strings.Contains(key, string(id.Digest())) {
		t.Errorf("OutcomeKey %q must carry the full digest %q", key, id.Digest())
	}
	if strings.Contains(id.BranchName(), key) {
		t.Errorf("OutcomeKey %q must be wider than the branch prefix %q", key, id.BranchName())
	}
}

func TestLoadOutcomeReconstructsDurableResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := publish.Outcome{
		Identity: id.Digest(), Repo: "freeside-ai/evidence-repo", BaseRef: "main",
		HeadSHA: testHeadSHA, Branch: id.BranchName(), PRNumber: 101,
		EvidenceEligible: true,
	}
	payload, err := want.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(
			ctx, publish.OutcomeKey(id), publish.IntentKindOutcome, payload,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	candidate := testCandidate(t)
	verify := func(
		_ context.Context,
		_ publish.Candidate,
		_ publish.Identity,
		outcome publish.Outcome,
	) error {
		if outcome.PRNumber != want.PRNumber {
			return errors.New("live pull request number disagrees")
		}
		return nil
	}
	got, found, err := publish.LoadOutcome(
		ctx, st, candidate, testApprovedRecipes(), verify,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !found || got != want {
		t.Fatalf("loaded outcome = %+v, found %t", got, found)
	}
	if _, _, err := publish.LoadOutcome(
		ctx, st, candidate, map[domain.Digest]bool{}, verify,
	); err == nil {
		t.Fatal("LoadOutcome trusted persisted eligibility after recipe revocation")
	}
}

func TestLoadOutcomeRejectsForeignCoordinates(t *testing.T) {
	t.Parallel()
	candidate := testCandidate(t)
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo: candidate.Repo, BaseRef: candidate.BaseRef,
		SourceHeadSHA:   candidate.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*publish.Outcome){
		"repository": func(outcome *publish.Outcome) { outcome.Repo = "foreign/repo" },
		"base ref":   func(outcome *publish.Outcome) { outcome.BaseRef = "release" },
		"head":       func(outcome *publish.Outcome) { outcome.HeadSHA = testOtherSHA },
		"pr number":  func(outcome *publish.Outcome) { outcome.PRNumber = 202 },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			outcome := fixtureOutcome()
			mutate(&outcome)
			payload, err := outcome.Encode()
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.RecordInbox(
					ctx, publish.OutcomeKey(id), publish.IntentKindOutcome, payload,
				)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := publish.LoadOutcome(
				ctx, st, candidate, testApprovedRecipes(),
				func(
					_ context.Context,
					_ publish.Candidate,
					_ publish.Identity,
					outcome publish.Outcome,
				) error {
					if outcome.PRNumber != 101 {
						return errors.New("live pull request number disagrees")
					}
					return nil
				},
			); err == nil {
				t.Fatal("LoadOutcome trusted foreign outcome coordinates")
			}
		})
	}
}

func TestLoadOutcomeMissesAnAbsentRowAndRefusesAForeignOrMalformedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	candidate := testCandidate(t)
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo: candidate.Repo, BaseRef: candidate.BaseRef,
		SourceHeadSHA:   candidate.HeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatal(err)
	}
	accept := func(context.Context, publish.Candidate, publish.Identity, publish.Outcome) error { return nil }
	empty := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if _, found, err := publish.LoadOutcome(ctx, empty, candidate, testApprovedRecipes(), accept); err != nil || found {
		t.Fatalf("absent outcome: found=%t err=%v, want a miss", found, err)
	}
	valid, err := publish.Outcome{
		Identity: id.Digest(), Repo: candidate.Repo, BaseRef: candidate.BaseRef,
		HeadSHA: candidate.HeadSHA, Branch: id.BranchName(), PRNumber: 101,
		EvidenceEligible: true,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for name, row := range map[string]struct {
		kind    string
		payload []byte
	}{
		"foreign kind":      {publish.IntentKindPublication, valid},
		"malformed payload": {publish.IntentKindOutcome, []byte(`{"identity":`)},
	} {
		st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, _, err := tx.RecordInbox(ctx, publish.OutcomeKey(id), row.kind, row.payload)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, found, err := publish.LoadOutcome(ctx, st, candidate, testApprovedRecipes(), accept); err == nil || found {
			t.Errorf("%s: found=%t err=%v, want a refusal", name, found, err)
		}
	}
}
