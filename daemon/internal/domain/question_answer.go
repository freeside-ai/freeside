package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxQuestionAnswerNoteBytes  = 6 << 10
	MaxQuestionAnswerLabelBytes = 200
	MaxQuestionAnswerLinesBytes = 2 << 10
)

const questionAnswerEllipsis = "…"

const questionAnswerOtherText = "Other answer, see the note below"

type QuestionAnswer struct {
	DecisionIndex int     `json:"decision_index"`
	OptionLabel   *string `json:"option_label"`
}

func validateQuestionAnswerShape(answers []QuestionAnswer) error {
	if len(answers) == 0 || len(answers) > MaxDecisionsPerResult {
		return fmt.Errorf("%d question answers, want 1 to %d: %w",
			len(answers), MaxDecisionsPerResult, ErrQuestionAnswerInvalid)
	}
	seen := make(map[int]struct{}, len(answers))
	for position, answer := range answers {
		if answer.DecisionIndex < 0 || answer.DecisionIndex >= MaxDecisionsPerResult {
			return fmt.Errorf("question_answers[%d] decision_index %d: %w",
				position, answer.DecisionIndex, ErrQuestionAnswerInvalid)
		}
		if _, duplicate := seen[answer.DecisionIndex]; duplicate {
			return fmt.Errorf("question_answers[%d] decision_index %d: %w",
				position, answer.DecisionIndex, ErrDuplicate)
		}
		seen[answer.DecisionIndex] = struct{}{}
		if answer.OptionLabel != nil && *answer.OptionLabel == "" {
			return fmt.Errorf("question_answers[%d] option_label: %w", position, ErrQuestionAnswerInvalid)
		}
	}
	return nil
}

func ValidateQuestionAnswers(answers []QuestionAnswer, facts AgentQuestionFacts) error {
	if err := validateQuestionAnswerShape(answers); err != nil {
		return err
	}
	if len(answers) != len(facts.Decisions) {
		return fmt.Errorf("%d question answers for %d decisions: %w",
			len(answers), len(facts.Decisions), ErrQuestionAnswersIncomplete)
	}
	for position, answer := range answers {
		if answer.DecisionIndex >= len(facts.Decisions) {
			return fmt.Errorf("question_answers[%d] decision_index %d for %d decisions: %w",
				position, answer.DecisionIndex, len(facts.Decisions), ErrQuestionAnswerInvalid)
		}
		if answer.OptionLabel == nil {
			continue
		}
		options := facts.Decisions[answer.DecisionIndex].Options
		if !slices.ContainsFunc(options, func(option DecisionOption) bool {
			return option.Label == *answer.OptionLabel
		}) {
			return fmt.Errorf("question_answers[%d] option_label for decision %d: %w",
				position, answer.DecisionIndex, ErrQuestionAnswerOptionUnknown)
		}
	}
	return nil
}

func RenderQuestionAnswers(answers []QuestionAnswer, note string) (string, error) {
	if err := validateQuestionAnswerShape(answers); err != nil {
		return "", err
	}
	if len(note) > MaxQuestionAnswerNoteBytes {
		return "", fmt.Errorf("question answer note is %d bytes, want at most %d: %w",
			len(note), MaxQuestionAnswerNoteBytes, ErrClaimTextTooLarge)
	}
	noteBlank := strings.TrimSpace(note) == ""
	var rendered strings.Builder
	for _, answer := range sortedQuestionAnswers(answers) {
		choice := questionAnswerOtherText
		if answer.OptionLabel != nil {
			choice = cutQuestionAnswerLabel(*answer.OptionLabel)
		} else if noteBlank {
			return "", fmt.Errorf("question answer for decision %d names no option: %w",
				answer.DecisionIndex, ErrQuestionAnswerNoteRequired)
		}
		rendered.WriteString("Decision ")
		rendered.WriteString(strconv.Itoa(answer.DecisionIndex + 1))
		rendered.WriteString(": ")
		rendered.WriteString(choice)
		rendered.WriteString("\n")
	}
	if !noteBlank {
		rendered.WriteString("\n")
		rendered.WriteString(note)
	}
	return rendered.String(), nil
}

func cutQuestionAnswerLabel(label string) string {
	if len(label) <= MaxQuestionAnswerLabelBytes {
		return label
	}
	cut := MaxQuestionAnswerLabelBytes - len(questionAnswerEllipsis)
	for cut > 0 && !utf8.RuneStart(label[cut]) {
		cut--
	}
	return label[:cut] + questionAnswerEllipsis
}

func compareQuestionAnswers(a, b QuestionAnswer) int { return a.DecisionIndex - b.DecisionIndex }

func sortedQuestionAnswers(in []QuestionAnswer) []QuestionAnswer {
	out := cloneQuestionAnswers(in)
	slices.SortFunc(out, compareQuestionAnswers)
	return out
}

func cloneQuestionAnswers(in []QuestionAnswer) []QuestionAnswer {
	if in == nil {
		return nil
	}
	out := make([]QuestionAnswer, len(in))
	for index, answer := range in {
		out[index] = QuestionAnswer{DecisionIndex: answer.DecisionIndex, OptionLabel: clonePtr(answer.OptionLabel)}
	}
	return out
}
