package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type Message struct {
	ID             MessageID      `json:"id"`
	ConversationID ConversationID `json:"conversation_id"`
	Sequence       int            `json:"sequence"`
	Author         Author         `json:"author"`
	Body           string         `json:"body"`
	Attachments    []Digest       `json:"attachments"`
	CreatedAt      time.Time      `json:"created_at"`
}

func NewMessage(id MessageID, conv ConversationID, author Author, body string, attachments []Digest, createdAt time.Time) (Message, error) {
	m := Message{
		ID:             id,
		ConversationID: conv,
		Author:         author,
		Body:           body,
		Attachments:    append([]Digest{}, attachments...),
		CreatedAt:      createdAt,
	}
	if err := m.validateUnsequenced(); err != nil {
		return Message{}, err
	}
	return m, nil
}

func (m Message) validateUnsequenced() error {
	if m.ID == "" {
		return fmt.Errorf("message id: %w", ErrEmptyID)
	}
	if m.ConversationID == "" {
		return fmt.Errorf("message conversation_id: %w", ErrEmptyID)
	}
	if !m.Author.valid() {
		return fmt.Errorf("message author %q: %w", m.Author, ErrInvalidAuthor)
	}
	seen := make(map[Digest]struct{}, len(m.Attachments))
	for idx, d := range m.Attachments {
		if d == "" {
			return fmt.Errorf("message %s attachments[%d]: %w", m.ID, idx, ErrEmptyField)
		}
		if _, dup := seen[d]; dup {
			return fmt.Errorf("message %s attachments[%d] %q: %w", m.ID, idx, d, ErrDuplicate)
		}
		seen[d] = struct{}{}
	}
	if m.CreatedAt.IsZero() {
		return fmt.Errorf("message %s created_at: %w", m.ID, ErrMissingTimestamp)
	}
	return nil
}

func (m Message) Validate() error {
	if err := m.validateUnsequenced(); err != nil {
		return err
	}
	if m.Sequence < 1 {
		return fmt.Errorf("message %s sequence %d: %w", m.ID, m.Sequence, ErrNonPositiveSeq)
	}
	return nil
}

type Conversation struct {
	ID       ConversationID     `json:"id"`
	Status   ConversationStatus `json:"status"`
	Messages []Message          `json:"messages"`
}

func (c Conversation) Append(m Message) (Conversation, Message) {
	m.ConversationID = c.ID
	m.Sequence = c.nextSequence()
	m.Attachments = append([]Digest{}, m.Attachments...)
	stored := m
	stored.Attachments = append([]Digest{}, m.Attachments...)
	messages := make([]Message, 0, len(c.Messages)+1)
	for _, prev := range c.Messages {
		prev.Attachments = slices.Clone(prev.Attachments)
		messages = append(messages, prev)
	}
	next := Conversation{
		ID:       c.ID,
		Status:   c.Status,
		Messages: append(messages, stored),
	}
	return next, m
}

func (c Conversation) nextSequence() int {
	if len(c.Messages) == 0 {
		return 1
	}
	return c.Messages[len(c.Messages)-1].Sequence + 1
}

func (c Conversation) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("conversation id: %w", ErrEmptyID)
	}
	if !c.Status.valid() {
		return fmt.Errorf("conversation %s status %q: %w", c.ID, c.Status, ErrInvalidConversationStatus)
	}
	seen := make(map[MessageID]struct{}, len(c.Messages))
	for idx, m := range c.Messages {
		if err := m.Validate(); err != nil {
			return err
		}
		if m.ConversationID != c.ID {
			return fmt.Errorf("message %s conversation_id: %w", m.ID, ErrEmptyID)
		}
		if want := idx + 1; m.Sequence != want {
			return fmt.Errorf("message %s sequence %d, want %d: %w", m.ID, m.Sequence, want, ErrNonPositiveSeq)
		}
		if _, dup := seen[m.ID]; dup {
			return fmt.Errorf("message id %s: %w", m.ID, ErrDuplicate)
		}
		seen[m.ID] = struct{}{}
	}
	return nil
}

const conversationPrefixEncodingVersion = "freeside.conversation.prefix/v1"

type canonicalConversationPrefix struct {
	Version         string         `json:"version"`
	ConversationID  ConversationID `json:"conversation_id"`
	ThroughSequence int            `json:"through_sequence"`
	Messages        []Message      `json:"messages"`
}

func (c Conversation) PrefixContent(through int) (Digest, []byte, error) {
	if err := c.Validate(); err != nil {
		return "", nil, err
	}
	if through < 1 || through > len(c.Messages) {
		return "", nil, fmt.Errorf(
			"conversation %s prefix through_sequence %d outside 1..%d: %w",
			c.ID, through, len(c.Messages), ErrNonPositiveSeq)
	}
	body, err := json.Marshal(canonicalConversationPrefix{
		Version:         conversationPrefixEncodingVersion,
		ConversationID:  c.ID,
		ThroughSequence: through,
		Messages:        c.Messages[:through],
	})
	if err != nil {
		return "", nil, fmt.Errorf("conversation %s prefix: %w", c.ID, err)
	}
	return Digest(contentaddr.Sum(body)), body, nil
}

type AgentInvocation struct {
	ID              InvocationID    `json:"id"`
	InputIDs        []ArtifactID    `json:"input_ids"`
	ConversationID  *ConversationID `json:"conversation_id"`
	ThroughSequence int             `json:"through_sequence"`
}

func NewAgentInvocation(id InvocationID, inputIDs []ArtifactID, conversationID *ConversationID, throughSequence int) (AgentInvocation, error) {
	inv := AgentInvocation{
		ID:              id,
		InputIDs:        append([]ArtifactID{}, inputIDs...),
		ConversationID:  clonePtr(conversationID),
		ThroughSequence: throughSequence,
	}
	if err := inv.Validate(); err != nil {
		return AgentInvocation{}, err
	}
	return inv, nil
}

const invocationInputEncodingVersion = "freeside.agent.invocation.inputs/v1"

type canonicalInvocationInputs struct {
	Version         string          `json:"version"`
	InputIDs        []ArtifactID    `json:"input_ids"`
	ConversationID  *ConversationID `json:"conversation_id"`
	ThroughSequence int             `json:"through_sequence"`
}

func (a AgentInvocation) ComputeInputDigest() (Digest, error) {
	body, err := json.Marshal(canonicalInvocationInputs{
		Version:         invocationInputEncodingVersion,
		InputIDs:        a.InputIDs,
		ConversationID:  a.ConversationID,
		ThroughSequence: a.ThroughSequence,
	})
	if err != nil {
		return "", fmt.Errorf("agent invocation %s input digest: %w", a.ID, err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a AgentInvocation) Validate() error {
	if a.ID == "" {
		return fmt.Errorf("agent invocation id: %w", ErrEmptyID)
	}
	if len(a.InputIDs) == 0 && a.ConversationID == nil {
		return fmt.Errorf("agent invocation %s: %w", a.ID, ErrUnboundInvocation)
	}
	for idx, in := range a.InputIDs {
		if in == "" {
			return fmt.Errorf("agent invocation %s input_ids[%d]: %w", a.ID, idx, ErrEmptyID)
		}
	}
	if a.ConversationID != nil {
		if *a.ConversationID == "" {
			return fmt.Errorf("agent invocation %s conversation_id: %w", a.ID, ErrEmptyID)
		}
		if a.ThroughSequence < 1 {
			return fmt.Errorf("agent invocation %s through_sequence %d: %w", a.ID, a.ThroughSequence, ErrNonPositiveSeq)
		}
	} else if a.ThroughSequence != 0 {
		return fmt.Errorf("agent invocation %s through_sequence %d without conversation_id: %w", a.ID, a.ThroughSequence, ErrInvocationInconsistent)
	}
	return nil
}
