package domain_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func pubDigest(seed string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(seed)))
}

func validPublicationAuthoringInput() domain.PublicationAuthoringInput {
	notes := "Reviewer confirmed the diff touches only docs."
	return domain.PublicationAuthoringInput{
		RunID:          "run-1",
		Title:          "Publish the closure summary",
		Body:           "The run closed issue #42 with an evidence-backed pull request.",
		ReviewerNotes:  &notes,
		OutcomeSummary: "All required checks green; independent review clean.",
		EvidenceRefs: []domain.PublicationEvidenceReference{
			{ArtifactID: "art-1", Digest: pubDigest("art-1")},
			{ArtifactID: "art-2", Digest: pubDigest("art-2")},
		},
		Producer: domain.PublicationProducer{
			Site: "explain", Producer: "claude-opus/high", InputDigest: pubDigest("inputs"),
		},
		SensitivityClass: domain.SensitivityNormal,
		CreatedAt:        time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func mustPublicationAuthoring(t *testing.T, in domain.PublicationAuthoringInput) domain.PublicationAuthoring {
	t.Helper()
	artifact, err := domain.NewPublicationAuthoring(in)
	if err != nil {
		t.Fatalf("NewPublicationAuthoring: %v", err)
	}
	return artifact
}

func TestPublicationAuthoringGolden(t *testing.T) {
	t.Parallel()

	withoutNotes := validPublicationAuthoringInput()
	withoutNotes.ReviewerNotes = nil
	body, err := json.MarshalIndent(mustPublicationAuthoring(t, withoutNotes), "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	golden.Assert(t, "publication_authoring", append(body, '\n'))

	withNotes := validPublicationAuthoringInput()
	withNotesBody, err := json.MarshalIndent(mustPublicationAuthoring(t, withNotes), "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	golden.Assert(t, "publication_authoring_with_notes", append(withNotesBody, '\n'))

	if strings.Contains(string(withNotesBody), "publish_eligible") {
		t.Fatalf("golden unexpectedly contains publish_eligible: %s", withNotesBody)
	}
}

func TestPublicationAuthoringConstructorRejects(t *testing.T) {
	t.Parallel()
	oversize := func(n int) string { return strings.Repeat("a", n) }
	longNotes := oversize(domain.MaxPublicationAuthoringReviewerNotesBytes + 1)
	manyRefs := make([]domain.PublicationEvidenceReference, domain.MaxPublicationEvidenceRefs+1)
	for i := range manyRefs {
		id := domain.ArtifactID("art-" + strings.Repeat("x", i+1))
		manyRefs[i] = domain.PublicationEvidenceReference{ArtifactID: id, Digest: pubDigest(string(id))}
	}

	for _, tc := range []struct {
		name    string
		mutate  func(*domain.PublicationAuthoringInput)
		wantErr error
	}{
		{"empty run_id", func(in *domain.PublicationAuthoringInput) { in.RunID = "" }, domain.ErrEmptyID},
		{"empty title", func(in *domain.PublicationAuthoringInput) { in.Title = "" }, domain.ErrEmptyField},
		{"empty body", func(in *domain.PublicationAuthoringInput) { in.Body = "" }, domain.ErrEmptyField},
		{"empty summary", func(in *domain.PublicationAuthoringInput) { in.OutcomeSummary = "" }, domain.ErrEmptyField},
		{"title over bound", func(in *domain.PublicationAuthoringInput) {
			in.Title = oversize(domain.MaxPublicationAuthoringTitleBytes + 1)
		}, domain.ErrPublicationAuthoringInconsistent},
		{"body over bound", func(in *domain.PublicationAuthoringInput) {
			in.Body = oversize(domain.MaxPublicationAuthoringBodyBytes + 1)
		}, domain.ErrPublicationAuthoringInconsistent},
		{"summary over bound", func(in *domain.PublicationAuthoringInput) {
			in.OutcomeSummary = oversize(domain.MaxPublicationAuthoringOutcomeSummaryBytes + 1)
		}, domain.ErrPublicationAuthoringInconsistent},
		{"reviewer_notes over bound", func(in *domain.PublicationAuthoringInput) {
			in.ReviewerNotes = &longNotes
		}, domain.ErrPublicationAuthoringInconsistent},
		{"invalid utf8 body", func(in *domain.PublicationAuthoringInput) {
			in.Body = "bad\xff"
		}, domain.ErrPublicationAuthoringInconsistent},
		{"too many references", func(in *domain.PublicationAuthoringInput) {
			in.EvidenceRefs = manyRefs
		}, domain.ErrPublicationAuthoringInconsistent},
		{"duplicate reference", func(in *domain.PublicationAuthoringInput) {
			in.EvidenceRefs = []domain.PublicationEvidenceReference{
				{ArtifactID: "art-1", Digest: pubDigest("art-1")},
				{ArtifactID: "art-1", Digest: pubDigest("art-1")},
			}
		}, domain.ErrDuplicate},
		{"reference empty id", func(in *domain.PublicationAuthoringInput) {
			in.EvidenceRefs = []domain.PublicationEvidenceReference{{ArtifactID: "", Digest: pubDigest("x")}}
		}, domain.ErrEmptyID},
		{"reference empty digest", func(in *domain.PublicationAuthoringInput) {
			in.EvidenceRefs = []domain.PublicationEvidenceReference{{ArtifactID: "art-1", Digest: ""}}
		}, domain.ErrEmptyField},
		{"invalid utf8 reviewer_notes", func(in *domain.PublicationAuthoringInput) {
			bad := "bad\xff"
			in.ReviewerNotes = &bad
		}, domain.ErrPublicationAuthoringInconsistent},
		{"empty site", func(in *domain.PublicationAuthoringInput) { in.Producer.Site = "" }, domain.ErrEmptyField},
		{"site over bound", func(in *domain.PublicationAuthoringInput) {
			in.Producer.Site = oversize(domain.MaxPublicationProducerFieldBytes + 1)
		}, domain.ErrPublicationAuthoringInconsistent},
		{"invalid utf8 producer", func(in *domain.PublicationAuthoringInput) {
			in.Producer.Producer = "bad\xff"
		}, domain.ErrPublicationAuthoringInconsistent},
		{"empty producer", func(in *domain.PublicationAuthoringInput) { in.Producer.Producer = "" }, domain.ErrEmptyField},
		{"malformed input digest", func(in *domain.PublicationAuthoringInput) {
			in.Producer.InputDigest = "nope"
		}, domain.ErrPublicationAuthoringInconsistent},
		{"invalid sensitivity class", func(in *domain.PublicationAuthoringInput) {
			in.SensitivityClass = domain.SensitivityClass("secret")
		}, domain.ErrInvalidSensitivityClass},
		{"zero created_at", func(in *domain.PublicationAuthoringInput) {
			in.CreatedAt = time.Time{}
		}, domain.ErrMissingTimestamp},
		{"non-UTC created_at", func(in *domain.PublicationAuthoringInput) {
			in.CreatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
		}, domain.ErrTimestampNotUTC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validPublicationAuthoringInput()
			tc.mutate(&in)
			_, err := domain.NewPublicationAuthoring(in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewPublicationAuthoring err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestPublicationAuthoringValidateBackstops(t *testing.T) {
	t.Parallel()

	wrongVersion := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	wrongVersion.EncodingVersion = 2
	if err := wrongVersion.Validate(); !errors.Is(err, domain.ErrPublicationAuthoringInconsistent) {
		t.Fatalf("wrong encoding version err = %v, want inconsistent", err)
	}

	tampered := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	tampered.Title = "A different title that the digest does not cover"
	if err := tampered.Validate(); !errors.Is(err, domain.ErrPublicationAuthoringDigestMismatch) {
		t.Fatalf("tampered content err = %v, want digest mismatch", err)
	}

	badDigest := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	badDigest.Digest = "not-a-digest"
	if err := badDigest.Validate(); !errors.Is(err, domain.ErrPublicationAuthoringDigestMismatch) {
		t.Fatalf("malformed digest err = %v, want digest mismatch", err)
	}
}

func TestPublicationAuthoringDecodeRejects(t *testing.T) {
	t.Parallel()

	valid := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	body, err := valid.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if _, err := domain.DecodePublicationAuthoring(body); err != nil {
		t.Fatalf("decode of valid body: %v", err)
	}

	unknown := strings.Replace(string(body), `"title":`, `"unexpected":"x","title":`, 1)
	if _, err := domain.DecodePublicationAuthoring([]byte(unknown)); err == nil {
		t.Fatal("decode with unknown field: want error")
	}

	if _, err := domain.DecodePublicationAuthoring(append(append([]byte{}, body...), '{')); err == nil {
		t.Fatal("decode with trailing data: want error")
	}

	oversize := make([]byte, domain.MaxPublicationAuthoringBytes+1)
	for i := range oversize {
		oversize[i] = ' '
	}
	if _, err := domain.DecodePublicationAuthoring(oversize); err == nil {
		t.Fatal("decode over byte cap: want error")
	}
}

func TestPublicationAuthoringConstructorClonesInputs(t *testing.T) {
	t.Parallel()
	notes := "original note"
	refs := []domain.PublicationEvidenceReference{{ArtifactID: "art-1", Digest: pubDigest("art-1")}}
	in := validPublicationAuthoringInput()
	in.ReviewerNotes = &notes
	in.EvidenceRefs = refs

	artifact := mustPublicationAuthoring(t, in)

	notes = "mutated note"
	refs[0].Digest = pubDigest("tampered")

	if artifact.ReviewerNotes == nil || *artifact.ReviewerNotes != "original note" {
		t.Fatalf("reviewer_notes reflected caller mutation: %v", artifact.ReviewerNotes)
	}
	if artifact.EvidenceRefs[0].Digest != pubDigest("art-1") {
		t.Fatalf("evidence ref reflected caller mutation: %q", artifact.EvidenceRefs[0].Digest)
	}
	if err := artifact.Validate(); err != nil {
		t.Fatalf("artifact invalid after caller mutated its inputs: %v", err)
	}
}

func TestPublicationAuthoringEncodeCapsEncodedSize(t *testing.T) {
	t.Parallel()
	in := validPublicationAuthoringInput()
	in.Body = strings.Repeat("\x01", domain.MaxPublicationAuthoringBodyBytes)
	artifact, err := domain.NewPublicationAuthoring(in)
	if err != nil {
		t.Fatalf("constructor rejected a within-bound control-byte body: %v", err)
	}
	if _, err := artifact.Encode(); !errors.Is(err, domain.ErrPublicationAuthoringInconsistent) {
		t.Fatalf("Encode err = %v, want ErrPublicationAuthoringInconsistent", err)
	}
}

func TestPublicationAuthoringDigestStable(t *testing.T) {
	t.Parallel()

	base := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	again := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	if base.Digest != again.Digest {
		t.Fatalf("same inputs gave different digests: %q vs %q", base.Digest, again.Digest)
	}

	nilRefs := validPublicationAuthoringInput()
	nilRefs.EvidenceRefs = nil
	emptyRefs := validPublicationAuthoringInput()
	emptyRefs.EvidenceRefs = []domain.PublicationEvidenceReference{}
	if got, want := mustPublicationAuthoring(t, nilRefs).Digest, mustPublicationAuthoring(t, emptyRefs).Digest; got != want {
		t.Fatalf("nil and empty reference lists gave different digests: %q vs %q", got, want)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*domain.PublicationAuthoringInput)
	}{
		{"run_id", func(in *domain.PublicationAuthoringInput) { in.RunID = "run-2" }},
		{"title", func(in *domain.PublicationAuthoringInput) { in.Title = "Other title" }},
		{"body", func(in *domain.PublicationAuthoringInput) { in.Body = "Other body prose." }},
		{"reviewer_notes", func(in *domain.PublicationAuthoringInput) { in.ReviewerNotes = nil }},
		{"outcome_summary", func(in *domain.PublicationAuthoringInput) { in.OutcomeSummary = "Other summary." }},
		{"evidence_refs", func(in *domain.PublicationAuthoringInput) {
			in.EvidenceRefs = []domain.PublicationEvidenceReference{{ArtifactID: "art-9", Digest: pubDigest("art-9")}}
		}},
		{"producer.site", func(in *domain.PublicationAuthoringInput) { in.Producer.Site = "other-site" }},
		{"producer.producer", func(in *domain.PublicationAuthoringInput) { in.Producer.Producer = "other-model" }},
		{"producer.input_digest", func(in *domain.PublicationAuthoringInput) { in.Producer.InputDigest = pubDigest("other-inputs") }},
		{"sensitivity_class", func(in *domain.PublicationAuthoringInput) { in.SensitivityClass = domain.SensitivityHigh }},
		{"created_at", func(in *domain.PublicationAuthoringInput) {
			in.CreatedAt = time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validPublicationAuthoringInput()
			tc.mutate(&in)
			if mustPublicationAuthoring(t, in).Digest == base.Digest {
				t.Fatalf("changing %s did not change the digest", tc.name)
			}
		})
	}
}

func TestPublicationAuthoringValidateRejectsANilReferenceList(t *testing.T) {
	t.Parallel()
	artifact := mustPublicationAuthoring(t, validPublicationAuthoringInput())
	artifact.EvidenceRefs = nil
	if err := artifact.Validate(); !errors.Is(err, domain.ErrPublicationAuthoringInconsistent) {
		t.Fatalf("nil evidence_refs err = %v, want inconsistent", err)
	}
}

func TestPublicationAuthoringReferenceDigestKeepsTheReferencedArtifactsSpelling(t *testing.T) {
	t.Parallel()
	in := validPublicationAuthoringInput()
	in.EvidenceRefs = []domain.PublicationEvidenceReference{{ArtifactID: "art-1", Digest: "sha256:log"}}
	if _, err := domain.NewPublicationAuthoring(in); err != nil {
		t.Fatalf("NewPublicationAuthoring with a non-canonical reference digest: %v", err)
	}
}

func TestDecodePublicationAuthoringRejectsInvalidUTF8ThatWouldDecodeToTheStoredContent(t *testing.T) {
	t.Parallel()
	in := validPublicationAuthoringInput()
	in.Title = "Publish � summary"
	body, err := mustPublicationAuthoring(t, in).Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	invalid := strings.Replace(string(body), "�", "\xff", 1)
	if _, err := domain.DecodePublicationAuthoring([]byte(invalid)); err == nil {
		t.Fatal("decode with invalid UTF-8: want error")
	}
}

func TestDecodePublicationAuthoringReadsTheVersion1Golden(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("testdata", "publication_authoring_with_notes.golden"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	decoded, err := domain.DecodePublicationAuthoring(body)
	if err != nil {
		t.Fatalf("decode version 1 golden: %v", err)
	}
	if decoded.EncodingVersion != 1 {
		t.Fatalf("encoding_version = %d, want 1", decoded.EncodingVersion)
	}
}
