package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validCommandInput() domain.CommandInput {
	return domain.CommandInput{
		CommandID:       "cmd-1",
		DeviceID:        "device-1",
		ItemID:          "item-1",
		ItemVersion:     1,
		PRHeadSHA:       "cafebabe",
		ArtifactDigests: []domain.Digest{"sha256:log"},
		Action:          domain.ActionApprove,
	}
}

func TestNewCommandCanonicalizes(t *testing.T) {
	in := validCommandInput()
	in.ArtifactDigests = []domain.Digest{"sha256:c", "sha256:a", "sha256:c", "sha256:b"}
	c, err := domain.NewCommand(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.Digest{"sha256:a", "sha256:b", "sha256:c"}
	if !slices.Equal(c.ArtifactDigests, want) {
		t.Errorf("ArtifactDigests = %v, want %v", c.ArtifactDigests, want)
	}
}

func TestNewCommandEmptyDigestsIsArray(t *testing.T) {
	in := validCommandInput()
	in.ArtifactDigests = nil
	c, err := domain.NewCommand(in)
	if err != nil {
		t.Fatal(err)
	}
	if c.ArtifactDigests == nil || len(c.ArtifactDigests) != 0 {
		t.Fatalf("ArtifactDigests = %v, want non-nil empty slice", c.ArtifactDigests)
	}
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"artifact_digests":[]`) {
		t.Errorf("serialized command = %s, want artifact_digests:[]", body)
	}
}

func TestNewCommandRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*domain.CommandInput)
		wantErr error
	}{
		{"empty command_id", func(in *domain.CommandInput) { in.CommandID = "" }, domain.ErrEmptyID},
		{"empty device_id", func(in *domain.CommandInput) { in.DeviceID = "" }, domain.ErrEmptyID},
		{"empty item_id", func(in *domain.CommandInput) { in.ItemID = "" }, domain.ErrEmptyID},
		{"non-positive item_version", func(in *domain.CommandInput) { in.ItemVersion = 0 }, domain.ErrNonPositive},
		{"invalid action", func(in *domain.CommandInput) { in.Action = "teleport" }, domain.ErrInvalidAction},
		{"empty digest entry", func(in *domain.CommandInput) { in.ArtifactDigests = []domain.Digest{"sha256:a", ""} }, domain.ErrEmptyField},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validCommandInput()
			tt.mutate(&in)
			if _, err := domain.NewCommand(in); !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestCommandValidateBackstop(t *testing.T) {
	base := func() domain.Command {
		c, err := domain.NewCommand(validCommandInput())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, tc := range []struct {
		name    string
		digests []domain.Digest
		wantErr error
	}{
		{"unsorted", []domain.Digest{"sha256:b", "sha256:a"}, domain.ErrDigestsNotCanonical},
		{"duplicate", []domain.Digest{"sha256:a", "sha256:a"}, domain.ErrDuplicate},
		{"empty entry", []domain.Digest{""}, domain.ErrEmptyField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base()
			c.ArtifactDigests = tc.digests
			if err := c.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCommandBindsSameAs(t *testing.T) {
	recipe := approvedRecipe
	in := validItemInput(domain.AttentionReadyForFinalReview)
	in.PRHeadSHA = "abc123"
	in.EvidenceSnapshot = []domain.Artifact{{ID: "e1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log", Provenance: provenance(domain.ProducerVerifier, &recipe), Metadata: runMeta()}}
	item, err := domain.NewAttentionItem(in, approvedRecipes())
	if err != nil {
		t.Fatal(err)
	}

	cmd, err := domain.NewCommand(domain.CommandInput{
		CommandID: "cmd-1", DeviceID: "device-1", ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: domain.ActionOpenPR,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cmd.BindsSameAs(item) {
		t.Fatal("BindsSameAs = false for a matching command")
	}

	for _, tc := range []struct {
		name  string
		drift func(*domain.AttentionItem)
	}{
		{"version advanced", func(i *domain.AttentionItem) { i.ItemVersion = 2 }},
		{"head changed", func(i *domain.AttentionItem) { i.PRHeadSHA = "def456" }},
		{"digest set changed", func(i *domain.AttentionItem) { i.ArtifactDigests = []domain.Digest{"sha256:other"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drifted := item
			tc.drift(&drifted)
			if cmd.BindsSameAs(drifted) {
				t.Errorf("BindsSameAs = true after %s", tc.name)
			}
		})
	}
}

func TestCommandAnswerRoute(t *testing.T) {
	base := domain.CommandInput{
		CommandID: "cmd-route", DeviceID: "device-1", ItemID: "item-1", ItemVersion: 1,
		Action: domain.ActionAnswerAndRetry, Message: "Target both versions.",
	}
	for _, route := range domain.AllAnswerRoutes {
		in := base
		in.AnswerRoute = &route
		command, err := domain.NewCommand(in)
		if err != nil {
			t.Fatalf("NewCommand(%s) = %v", route, err)
		}
		if command.AnswerRoute == nil || *command.AnswerRoute != route {
			t.Fatalf("answer route = %v, want %s", command.AnswerRoute, route)
		}
		route = "mutated"
		if *command.AnswerRoute == "mutated" {
			t.Fatal("answer route remained caller-owned")
		}
	}
	invalid := domain.AnswerRoute("elsewhere")
	in := base
	in.AnswerRoute = &invalid
	if _, err := domain.NewCommand(in); !errors.Is(err, domain.ErrInvalidAnswerRoute) {
		t.Fatalf("invalid answer route error = %v, want ErrInvalidAnswerRoute", err)
	}
}

func TestCommandDecisionEvidenceValidate(t *testing.T) {
	action := domain.ActionOpenPR
	source := domain.RecommendationDaemonPolicy
	unknownAction := domain.Action("teleport")
	unknownSource := domain.RecommendationSource("horoscope")
	surface := domain.Digest("sha256:" + strings.Repeat("ab", 32))
	for _, tc := range []struct {
		name     string
		evidence domain.CommandDecisionEvidence
		wantErr  error
	}{
		{"unclassified", domain.CommandDecisionEvidence{}, nil},
		{"classified", domain.CommandDecisionEvidence{ActionSurfaceDigest: surface, RecommendedAction: &action, RecommendationSource: &source}, nil},
		{"surface not a content address", domain.CommandDecisionEvidence{ActionSurfaceDigest: "surface-1"}, domain.ErrInvalidDigest},
		{"action without source", domain.CommandDecisionEvidence{RecommendedAction: &action}, domain.ErrCommandDecisionEvidenceInconsistent},
		{"source without action", domain.CommandDecisionEvidence{RecommendationSource: &source}, domain.ErrCommandDecisionEvidenceInconsistent},
		{"unknown action", domain.CommandDecisionEvidence{RecommendedAction: &unknownAction, RecommendationSource: &source}, domain.ErrInvalidAction},
		{"unknown source", domain.CommandDecisionEvidence{RecommendedAction: &action, RecommendationSource: &unknownSource}, domain.ErrInvalidRecommendationSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.evidence.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCommandWithDecisionEvidence(t *testing.T) {
	base, err := domain.NewCommand(validCommandInput())
	if err != nil {
		t.Fatal(err)
	}
	action := domain.ActionOpenPR
	source := domain.RecommendationDaemonPolicy
	evidence := domain.CommandDecisionEvidence{
		ActionSurfaceDigest:  domain.Digest("sha256:" + strings.Repeat("ab", 32)),
		RecommendedAction:    &action,
		RecommendationSource: &source,
	}
	stamped, err := base.WithDecisionEvidence(evidence)
	if err != nil {
		t.Fatalf("WithDecisionEvidence: %v", err)
	}
	if stamped.DecisionEvidence == nil || stamped.DecisionEvidence.ActionSurfaceDigest != evidence.ActionSurfaceDigest {
		t.Fatalf("DecisionEvidence = %+v, want stamped evidence", stamped.DecisionEvidence)
	}
	if _, err := base.WithDecisionEvidence(domain.CommandDecisionEvidence{RecommendedAction: &action}); !errors.Is(err, domain.ErrCommandDecisionEvidenceInconsistent) {
		t.Fatalf("invalid evidence error = %v, want ErrCommandDecisionEvidenceInconsistent", err)
	}
	invalidCmd := base
	invalidCmd.CommandID = ""
	if _, err := invalidCmd.WithDecisionEvidence(evidence); !errors.Is(err, domain.ErrEmptyID) {
		t.Fatalf("invalid command error = %v, want ErrEmptyID", err)
	}
}

func TestNewCommandLeavesTheCallerDigestsInPlace(t *testing.T) {
	in := validCommandInput()
	in.ArtifactDigests = []domain.Digest{"sha256:c", "sha256:a"}
	if _, err := domain.NewCommand(in); err != nil {
		t.Fatal(err)
	}
	if want := []domain.Digest{"sha256:c", "sha256:a"}; !slices.Equal(in.ArtifactDigests, want) {
		t.Fatalf("caller digests = %v, want %v", in.ArtifactDigests, want)
	}
}

func TestCommandValidateRefusesAnEmptyAnswerSet(t *testing.T) {
	c, err := domain.NewCommand(validCommandInput())
	if err != nil {
		t.Fatal(err)
	}
	c.QuestionAnswers = []domain.QuestionAnswer{}
	if err := c.Validate(); !errors.Is(err, domain.ErrQuestionAnswerInvalid) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrQuestionAnswerInvalid)
	}
}

func TestCommandAttachmentsKeepAuthoredOrder(t *testing.T) {
	for _, tc := range []struct {
		name        string
		attachments []domain.Digest
		wantErr     error
	}{
		{"authored order", []domain.Digest{"sha256:b", "sha256:a"}, nil},
		{"empty entry", []domain.Digest{""}, domain.ErrEmptyField},
		{"repeat", []domain.Digest{"sha256:a", "sha256:a"}, domain.ErrDuplicate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validCommandInput()
			in.Attachments = tc.attachments
			if _, err := domain.NewCommand(in); !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewCommand() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
