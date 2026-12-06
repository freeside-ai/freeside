package domain_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRenderQuestionAnswersFitsTheAnswerBound(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("é", domain.MaxDecisionTextBytes/len("é"))
	answers := make([]domain.QuestionAnswer, domain.MaxDecisionsPerResult)
	for index := range answers {
		answers[index] = domain.QuestionAnswer{DecisionIndex: index, OptionLabel: &label}
	}
	note := strings.Repeat("n", domain.MaxQuestionAnswerNoteBytes)
	rendered, err := domain.RenderQuestionAnswers(answers, note)
	if err != nil {
		t.Fatal(err)
	}
	if len(rendered) > domain.MaxSpecRevisionCommentBytes || !utf8.ValidString(rendered) {
		t.Fatalf("rendered answer is %d bytes, valid UTF-8 %t; want at most %d and valid",
			len(rendered), utf8.ValidString(rendered), domain.MaxSpecRevisionCommentBytes)
	}
	lines, _, _ := strings.Cut(rendered, "\n\n")
	if len(lines) > domain.MaxQuestionAnswerLinesBytes {
		t.Fatalf("rendered lines are %d bytes, want at most %d", len(lines), domain.MaxQuestionAnswerLinesBytes)
	}
	if !strings.HasSuffix(strings.SplitN(lines, "\n", 2)[0], "é…") {
		t.Fatalf("first line %q does not end in a cut label", strings.SplitN(lines, "\n", 2)[0])
	}
}

func TestRenderQuestionAnswersWithoutANote(t *testing.T) {
	t.Parallel()
	second, first := "Postgres", "Current only"
	answers := []domain.QuestionAnswer{{DecisionIndex: 1, OptionLabel: &second}, {DecisionIndex: 0, OptionLabel: &first}}
	rendered, err := domain.RenderQuestionAnswers(answers, " \n")
	if want := "Decision 1: Current only\nDecision 2: Postgres\n"; err != nil || rendered != want {
		t.Fatalf("RenderQuestionAnswers = %q, %v; want %q", rendered, err, want)
	}
}

func TestRenderQuestionAnswersPointsANoteAnswerAtTheNote(t *testing.T) {
	t.Parallel()
	label := "Postgres"
	answers := []domain.QuestionAnswer{{DecisionIndex: 1}, {DecisionIndex: 0, OptionLabel: &label}}
	rendered, err := domain.RenderQuestionAnswers(answers, "Use the warehouse.")
	if want := "Decision 1: Postgres\nDecision 2: Other answer, see the note below\n\nUse the warehouse."; err != nil || rendered != want {
		t.Fatalf("RenderQuestionAnswers = %q, %v; want %q", rendered, err, want)
	}
	if answers[0].DecisionIndex != 1 {
		t.Fatalf("rendering reordered the caller's answers: %+v", answers)
	}
	if _, err := domain.RenderQuestionAnswers(answers, " \n"); !errors.Is(err, domain.ErrQuestionAnswerNoteRequired) {
		t.Fatalf("a note answer without a note = %v, want ErrQuestionAnswerNoteRequired", err)
	}
	if _, err := domain.RenderQuestionAnswers(answers[1:], strings.Repeat("n", domain.MaxQuestionAnswerNoteBytes)); err != nil {
		t.Fatalf("a note at the limit: %v", err)
	}
	if _, err := domain.RenderQuestionAnswers(answers[1:], strings.Repeat("n", domain.MaxQuestionAnswerNoteBytes+1)); !errors.Is(err,
		domain.ErrClaimTextTooLarge) {
		t.Fatalf("a note over the limit = %v, want ErrClaimTextTooLarge", err)
	}
}

func TestRenderQuestionAnswersRefusesAMalformedShape(t *testing.T) {
	t.Parallel()
	label, empty := "Postgres", ""
	for name, tc := range map[string]struct {
		answers []domain.QuestionAnswer
		want    error
	}{
		"no answers":                     {nil, domain.ErrQuestionAnswerInvalid},
		"a negative index":               {[]domain.QuestionAnswer{{DecisionIndex: -1, OptionLabel: &label}}, domain.ErrQuestionAnswerInvalid},
		"an index past the decision cap": {[]domain.QuestionAnswer{{DecisionIndex: domain.MaxDecisionsPerResult, OptionLabel: &label}}, domain.ErrQuestionAnswerInvalid},
		"an index named twice": {[]domain.QuestionAnswer{
			{DecisionIndex: 0, OptionLabel: &label}, {DecisionIndex: 0, OptionLabel: &label},
		}, domain.ErrDuplicate},
		"an empty label": {[]domain.QuestionAnswer{{DecisionIndex: 0, OptionLabel: &empty}}, domain.ErrQuestionAnswerInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.RenderQuestionAnswers(tc.answers, "note"); !errors.Is(err, tc.want) {
				t.Fatalf("RenderQuestionAnswers = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestValidateQuestionAnswersNameEachDecisionByAnExactLabel(t *testing.T) {
	t.Parallel()
	facts := domain.AgentQuestionFacts{Decisions: append(validDecisions(), domain.Decision{
		Question: "Where are exported logs stored?", WhyBlocking: "The target decides the schema.",
		Options: []domain.DecisionOption{
			{Label: "Object storage", Tradeoffs: "Cheap."}, {Label: "Warehouse", Tradeoffs: "Fast."},
		},
		Recommendation: "Object storage",
	})}
	year, storage, unknown := "1 year", "Object storage", "1 Year"
	if err := domain.ValidateQuestionAnswers([]domain.QuestionAnswer{
		{DecisionIndex: 1, OptionLabel: &storage}, {DecisionIndex: 0, OptionLabel: &year},
	}, facts); err != nil {
		t.Fatalf("an answer per decision: %v", err)
	}
	if err := domain.ValidateQuestionAnswers([]domain.QuestionAnswer{
		{DecisionIndex: 0, OptionLabel: &year}, {DecisionIndex: 1},
	}, facts); err != nil {
		t.Fatalf("a decision answered in the note: %v", err)
	}
	for name, tc := range map[string]struct {
		answers []domain.QuestionAnswer
		want    error
	}{
		"a decision left out": {[]domain.QuestionAnswer{{DecisionIndex: 0, OptionLabel: &year}}, domain.ErrQuestionAnswersIncomplete},
		"an index the question lacks": {[]domain.QuestionAnswer{
			{DecisionIndex: 0, OptionLabel: &year}, {DecisionIndex: 2},
		}, domain.ErrQuestionAnswerInvalid},
		"a label the decision lacks": {[]domain.QuestionAnswer{
			{DecisionIndex: 0, OptionLabel: &unknown}, {DecisionIndex: 1, OptionLabel: &storage},
		}, domain.ErrQuestionAnswerOptionUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := domain.ValidateQuestionAnswers(tc.answers, facts); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateQuestionAnswers = %v, want %v", err, tc.want)
			}
		})
	}
}
