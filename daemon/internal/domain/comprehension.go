package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ClientCapabilityContract struct {
	DeviceID DeviceID `json:"device_id"`
	Actions  []Action `json:"actions"`
	Digest   Digest   `json:"digest"`
}

type clientCapabilityContractPreimage struct {
	Actions []Action `json:"actions"`
}

func NewClientCapabilityContract(deviceID DeviceID, actions []Action) (ClientCapabilityContract, error) {
	c := ClientCapabilityContract{DeviceID: deviceID, Actions: canonicalActions(actions)}
	digest, err := c.ComputeDigest()
	if err != nil {
		return ClientCapabilityContract{}, err
	}
	c.Digest = digest
	if err := c.Validate(); err != nil {
		return ClientCapabilityContract{}, err
	}
	return c, nil
}

func (c ClientCapabilityContract) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(clientCapabilityContractPreimage{Actions: canonicalActions(c.Actions)})
	if err != nil {
		return "", fmt.Errorf("client capability contract canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (c ClientCapabilityContract) Validate() error {
	if c.DeviceID == "" {
		return fmt.Errorf("client capability contract device_id: %w", ErrEmptyID)
	}
	if len(c.Actions) == 0 {
		return fmt.Errorf("client capability contract actions: %w", ErrEmptyField)
	}
	for _, a := range c.Actions {
		if !a.valid() {
			return fmt.Errorf("client capability contract action %q: %w", a, ErrInvalidAction)
		}
	}
	if !slices.Equal(c.Actions, canonicalActions(c.Actions)) {
		return fmt.Errorf("client capability contract actions %v: %w", c.Actions, ErrActionsNotCanonical)
	}
	want, err := c.ComputeDigest()
	if err != nil {
		return err
	}
	if c.Digest != want {
		return fmt.Errorf("client capability contract digest %q, recomputed %q: %w",
			c.Digest, want, ErrCapabilityContractDigestMismatch)
	}
	return nil
}

type DecisionActionSurface struct {
	DeviceID                  DeviceID `json:"device_id"`
	ItemID                    ItemID   `json:"item_id"`
	ItemDecisionSurfaceDigest Digest   `json:"item_decision_surface_digest"`
	ClientCapabilityDigest    Digest   `json:"client_capability_digest"`
	Actions                   []Action `json:"actions"`
	Digest                    Digest   `json:"digest"`
}

type decisionActionSurfacePreimage struct {
	DeviceID                  DeviceID `json:"device_id"`
	ItemDecisionSurfaceDigest Digest   `json:"item_decision_surface_digest"`
	ClientCapabilityDigest    Digest   `json:"client_capability_digest"`
	Actions                   []Action `json:"actions"`
}

func DeriveDecisionActionSurface(deviceID DeviceID, surface DecisionSurface, contract ClientCapabilityContract) (DecisionActionSurface, error) {
	if err := surface.Validate(); err != nil {
		return DecisionActionSurface{}, err
	}
	if err := contract.Validate(); err != nil {
		return DecisionActionSurface{}, err
	}
	if contract.DeviceID != deviceID {
		return DecisionActionSurface{}, fmt.Errorf(
			"decision action surface device %q, contract device %q: %w",
			deviceID, contract.DeviceID, ErrDecisionActionSurfaceInconsistent)
	}
	s := DecisionActionSurface{
		DeviceID:                  deviceID,
		ItemID:                    surface.ItemID,
		ItemDecisionSurfaceDigest: surface.Digest,
		ClientCapabilityDigest:    contract.Digest,
		Actions:                   intersectActions(surface.RequestedDecision, contract.Actions),
	}
	digest, err := s.ComputeDigest()
	if err != nil {
		return DecisionActionSurface{}, err
	}
	s.Digest = digest
	if err := s.Validate(); err != nil {
		return DecisionActionSurface{}, err
	}
	return s, nil
}

func (s DecisionActionSurface) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(decisionActionSurfacePreimage{
		DeviceID:                  s.DeviceID,
		ItemDecisionSurfaceDigest: s.ItemDecisionSurfaceDigest,
		ClientCapabilityDigest:    s.ClientCapabilityDigest,
		Actions:                   canonicalActions(s.Actions),
	})
	if err != nil {
		return "", fmt.Errorf("decision action surface canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (s DecisionActionSurface) Validate() error {
	if s.DeviceID == "" {
		return fmt.Errorf("decision action surface device_id: %w", ErrEmptyID)
	}
	if s.ItemID == "" {
		return fmt.Errorf("decision action surface item_id: %w", ErrEmptyID)
	}
	if !isSHA256Digest(string(s.ItemDecisionSurfaceDigest)) {
		return fmt.Errorf("decision action surface item_decision_surface_digest %q: %w",
			s.ItemDecisionSurfaceDigest, ErrInvalidDigest)
	}
	if !isSHA256Digest(string(s.ClientCapabilityDigest)) {
		return fmt.Errorf("decision action surface client_capability_digest %q: %w",
			s.ClientCapabilityDigest, ErrInvalidDigest)
	}
	for _, a := range s.Actions {
		if !a.valid() {
			return fmt.Errorf("decision action surface action %q: %w", a, ErrInvalidAction)
		}
	}
	if !slices.Equal(s.Actions, canonicalActions(s.Actions)) {
		return fmt.Errorf("decision action surface actions %v: %w", s.Actions, ErrActionsNotCanonical)
	}
	want, err := s.ComputeDigest()
	if err != nil {
		return err
	}
	if s.Digest != want {
		return fmt.Errorf("decision action surface digest %q, recomputed %q: %w",
			s.Digest, want, ErrDecisionActionSurfaceDigestMismatch)
	}
	return nil
}

func (s DecisionActionSurface) Offers(action Action) bool {
	return slices.Contains(s.Actions, action)
}

func intersectActions(a, b []Action) []Action {
	present := make(map[Action]struct{}, len(b))
	for _, x := range b {
		present[x] = struct{}{}
	}
	out := make([]Action, 0, len(a))
	for _, x := range a {
		if _, ok := present[x]; ok {
			out = append(out, x)
		}
	}
	return canonicalActions(out)
}

type ComprehensionEvent struct {
	DeviceID                    DeviceID               `json:"device_id"`
	EventID                     string                 `json:"event_id"`
	ItemID                      ItemID                 `json:"item_id"`
	Kind                        ComprehensionEventKind `json:"kind"`
	ItemDecisionSurfaceDigest   Digest                 `json:"item_decision_surface_digest"`
	DecisionActionSurfaceDigest *Digest                `json:"decision_action_surface_digest"`
	CommandID                   string                 `json:"command_id"`
	OccurredAt                  time.Time              `json:"occurred_at"`
	Sequence                    int                    `json:"sequence"`
	ReceivedAt                  time.Time              `json:"received_at"`
}

type ComprehensionEventInput struct {
	DeviceID                    DeviceID
	EventID                     string
	ItemID                      ItemID
	Kind                        ComprehensionEventKind
	ItemDecisionSurfaceDigest   Digest
	DecisionActionSurfaceDigest *Digest
	CommandID                   string
	OccurredAt                  time.Time
	Sequence                    int
}

func NewComprehensionEvent(in ComprehensionEventInput, receivedAt time.Time) (ComprehensionEvent, error) {
	e := ComprehensionEvent{
		DeviceID:                    in.DeviceID,
		EventID:                     in.EventID,
		ItemID:                      in.ItemID,
		Kind:                        in.Kind,
		ItemDecisionSurfaceDigest:   in.ItemDecisionSurfaceDigest,
		DecisionActionSurfaceDigest: clonePtr(in.DecisionActionSurfaceDigest),
		CommandID:                   in.CommandID,
		OccurredAt:                  in.OccurredAt,
		Sequence:                    in.Sequence,
		ReceivedAt:                  receivedAt,
	}
	if err := e.Validate(); err != nil {
		return ComprehensionEvent{}, err
	}
	return e, nil
}

func (e ComprehensionEvent) Validate() error {
	if e.DeviceID == "" {
		return fmt.Errorf("comprehension event device_id: %w", ErrEmptyID)
	}
	if e.EventID == "" {
		return fmt.Errorf("comprehension event event_id: %w", ErrEmptyID)
	}
	if e.ItemID == "" {
		return fmt.Errorf("comprehension event %s item_id: %w", e.EventID, ErrEmptyID)
	}
	if !e.Kind.valid() {
		return fmt.Errorf("comprehension event %s kind %q: %w", e.EventID, e.Kind, ErrInvalidComprehensionEventKind)
	}
	if !isSHA256Digest(string(e.ItemDecisionSurfaceDigest)) {
		return fmt.Errorf("comprehension event %s item_decision_surface_digest %q: %w",
			e.EventID, e.ItemDecisionSurfaceDigest, ErrInvalidDigest)
	}
	if e.Sequence < 1 {
		return fmt.Errorf("comprehension event %s sequence %d: %w", e.EventID, e.Sequence, ErrNonPositive)
	}
	if err := requireUTC(e.OccurredAt, fmt.Sprintf("comprehension event %s occurred_at", e.EventID)); err != nil {
		return err
	}
	if err := requireUTC(e.ReceivedAt, fmt.Sprintf("comprehension event %s received_at", e.EventID)); err != nil {
		return err
	}
	if e.Kind.requiresDecisionCommand() {
		if e.DecisionActionSurfaceDigest == nil || !isSHA256Digest(string(*e.DecisionActionSurfaceDigest)) {
			return fmt.Errorf("comprehension event %s %s decision_action_surface_digest: %w",
				e.EventID, e.Kind, ErrComprehensionEventInconsistent)
		}
		if e.CommandID == "" {
			return fmt.Errorf("comprehension event %s %s command_id: %w",
				e.EventID, e.Kind, ErrComprehensionEventInconsistent)
		}
		return nil
	}
	if e.DecisionActionSurfaceDigest != nil {
		return fmt.Errorf("comprehension event %s %s carries decision_action_surface_digest: %w",
			e.EventID, e.Kind, ErrComprehensionEventInconsistent)
	}
	if e.CommandID != "" {
		return fmt.Errorf("comprehension event %s %s carries command_id: %w",
			e.EventID, e.Kind, ErrComprehensionEventInconsistent)
	}
	return nil
}

func (k ComprehensionEventKind) requiresDecisionCommand() bool {
	switch k {
	case ComprehensionActionTaken, ComprehensionRecommendationOverride:
		return true
	case ComprehensionCardOpened, ComprehensionDrillDownOpened,
		ComprehensionDetailsOpenedBeforeActing, ComprehensionNotDecidableHereShown:
		return false
	}
	return false
}

type ComprehensionDefect struct {
	ItemID      ItemID    `json:"item_id"`
	ClaimDigest Digest    `json:"claim_digest"`
	RecordedAt  time.Time `json:"recorded_at"`
	Reason      string    `json:"reason"`
}

const maxComprehensionDefectReasonBytes = 1 << 10

func (d ComprehensionDefect) Validate() error {
	if d.ItemID == "" {
		return fmt.Errorf("comprehension defect item_id: %w", ErrEmptyID)
	}
	if !isSHA256Digest(string(d.ClaimDigest)) {
		return fmt.Errorf("comprehension defect claim_digest %q: %w", d.ClaimDigest, ErrInvalidDigest)
	}
	if err := requireUTC(d.RecordedAt, "comprehension defect recorded_at"); err != nil {
		return err
	}
	if d.Reason == "" {
		return fmt.Errorf("comprehension defect reason: %w", ErrEmptyField)
	}
	if len(d.Reason) > maxComprehensionDefectReasonBytes {
		return fmt.Errorf("comprehension defect reason %d bytes: %w", len(d.Reason), ErrComprehensionDefectTooLarge)
	}
	return nil
}

func requireUTC(t time.Time, label string) error {
	if t.IsZero() {
		return fmt.Errorf("%s: %w", label, ErrMissingTimestamp)
	}
	if t.Location() != time.UTC {
		return fmt.Errorf("%s: %w", label, ErrTimestampNotUTC)
	}
	return nil
}
