package domain

import (
	"fmt"
	"slices"
)

type Command struct {
	CommandID        string                   `json:"command_id"`
	DeviceID         DeviceID                 `json:"device_id"`
	ItemID           ItemID                   `json:"item_id"`
	ItemVersion      int                      `json:"item_version"`
	PRHeadSHA        string                   `json:"pr_head_sha"`
	ArtifactDigests  []Digest                 `json:"artifact_digests"`
	Action           Action                   `json:"action"`
	Message          string                   `json:"message"`
	Attachments      []Digest                 `json:"attachments"`
	AnswerRoute      *AnswerRoute             `json:"answer_route"`
	QuestionAnswers  []QuestionAnswer         `json:"question_answers,omitempty"`
	DecisionEvidence *CommandDecisionEvidence `json:"decision_evidence"`
}

type CommandDecisionEvidence struct {
	ActionSurfaceDigest  Digest                `json:"action_surface_digest"`
	RecommendedAction    *Action               `json:"recommended_action"`
	RecommendationSource *RecommendationSource `json:"recommendation_source"`
}

func (e CommandDecisionEvidence) Validate() error {
	if e.ActionSurfaceDigest != "" && !isSHA256Digest(string(e.ActionSurfaceDigest)) {
		return fmt.Errorf("command decision evidence action_surface_digest %q: %w", e.ActionSurfaceDigest, ErrInvalidDigest)
	}
	if e.RecommendedAction != nil && !e.RecommendedAction.valid() {
		return fmt.Errorf("command decision evidence recommended_action %q: %w", *e.RecommendedAction, ErrInvalidAction)
	}
	if e.RecommendationSource != nil && !e.RecommendationSource.valid() {
		return fmt.Errorf("command decision evidence recommendation_source %q: %w", *e.RecommendationSource, ErrInvalidRecommendationSource)
	}
	if (e.RecommendedAction == nil) != (e.RecommendationSource == nil) {
		return fmt.Errorf("command %w", ErrCommandDecisionEvidenceInconsistent)
	}
	return nil
}

func (c Command) WithDecisionEvidence(evidence CommandDecisionEvidence) (Command, error) {
	if err := evidence.Validate(); err != nil {
		return Command{}, err
	}
	stamped := CommandDecisionEvidence{
		ActionSurfaceDigest:  evidence.ActionSurfaceDigest,
		RecommendedAction:    clonePtr(evidence.RecommendedAction),
		RecommendationSource: clonePtr(evidence.RecommendationSource),
	}
	c.ArtifactDigests = append([]Digest{}, c.ArtifactDigests...)
	c.Attachments = append([]Digest{}, c.Attachments...)
	c.AnswerRoute = clonePtr(c.AnswerRoute)
	c.QuestionAnswers = cloneQuestionAnswers(c.QuestionAnswers)
	c.DecisionEvidence = &stamped
	if err := c.Validate(); err != nil {
		return Command{}, err
	}
	return c, nil
}

type CommandInput struct {
	CommandID       string
	DeviceID        DeviceID
	ItemID          ItemID
	ItemVersion     int
	PRHeadSHA       string
	ArtifactDigests []Digest
	Action          Action
	Message         string
	Attachments     []Digest
	AnswerRoute     *AnswerRoute
	QuestionAnswers []QuestionAnswer
}

func NewCommand(in CommandInput) (Command, error) {
	digests := append([]Digest{}, in.ArtifactDigests...)
	slices.Sort(digests)
	digests = slices.Compact(digests)
	c := Command{
		CommandID:       in.CommandID,
		DeviceID:        in.DeviceID,
		ItemID:          in.ItemID,
		ItemVersion:     in.ItemVersion,
		PRHeadSHA:       in.PRHeadSHA,
		ArtifactDigests: digests,
		Action:          in.Action,
		Message:         in.Message,
		Attachments:     append([]Digest{}, in.Attachments...),
		AnswerRoute:     clonePtr(in.AnswerRoute),
		QuestionAnswers: sortedQuestionAnswers(in.QuestionAnswers),
	}
	if err := c.Validate(); err != nil {
		return Command{}, err
	}
	return c, nil
}

func (c Command) Validate() error {
	if c.CommandID == "" {
		return fmt.Errorf("command command_id: %w", ErrEmptyID)
	}
	if c.DeviceID == "" {
		return fmt.Errorf("command %s device_id: %w", c.CommandID, ErrEmptyID)
	}
	if c.ItemID == "" {
		return fmt.Errorf("command %s item_id: %w", c.CommandID, ErrEmptyID)
	}
	if c.ItemVersion < 1 {
		return fmt.Errorf("command %s item_version %d: %w", c.CommandID, c.ItemVersion, ErrNonPositive)
	}
	if !c.Action.valid() {
		return fmt.Errorf("command %s action %q: %w", c.CommandID, c.Action, ErrInvalidAction)
	}
	if c.AnswerRoute != nil && !c.AnswerRoute.valid() {
		return fmt.Errorf("command %s answer_route %q: %w", c.CommandID, *c.AnswerRoute, ErrInvalidAnswerRoute)
	}
	if c.QuestionAnswers != nil {
		if err := validateQuestionAnswerShape(c.QuestionAnswers); err != nil {
			return fmt.Errorf("command %s: %w", c.CommandID, err)
		}
		if !slices.IsSortedFunc(c.QuestionAnswers, compareQuestionAnswers) {
			return fmt.Errorf("command %s question_answers out of decision order: %w",
				c.CommandID, ErrQuestionAnswerInvalid)
		}
	}
	seen := make(map[Digest]struct{}, len(c.ArtifactDigests))
	prev := Digest("")
	for idx, d := range c.ArtifactDigests {
		if d == "" {
			return fmt.Errorf("command %s artifact_digests[%d]: %w", c.CommandID, idx, ErrEmptyField)
		}
		if _, dup := seen[d]; dup {
			return fmt.Errorf("command %s artifact_digests[%d] %q: %w", c.CommandID, idx, d, ErrDuplicate)
		}
		if idx > 0 && d < prev {
			return fmt.Errorf("command %s artifact_digests[%d] %q after %q: %w", c.CommandID, idx, d, prev, ErrDigestsNotCanonical)
		}
		seen[d] = struct{}{}
		prev = d
	}
	seenAtt := make(map[Digest]struct{}, len(c.Attachments))
	for idx, d := range c.Attachments {
		if d == "" {
			return fmt.Errorf("command %s attachments[%d]: %w", c.CommandID, idx, ErrEmptyField)
		}
		if _, dup := seenAtt[d]; dup {
			return fmt.Errorf("command %s attachments[%d] %q: %w", c.CommandID, idx, d, ErrDuplicate)
		}
		seenAtt[d] = struct{}{}
	}
	if c.DecisionEvidence != nil {
		if err := c.DecisionEvidence.Validate(); err != nil {
			return fmt.Errorf("command %s: %w", c.CommandID, err)
		}
	}
	return nil
}

func (c Command) BindsSameAs(item AttentionItem) bool {
	return c.ItemVersion == item.ItemVersion &&
		c.PRHeadSHA == item.PRHeadSHA &&
		slices.Equal(c.ArtifactDigests, item.ArtifactDigests)
}
