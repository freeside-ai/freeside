package domain

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type DecisionSurface struct {
	ItemID                   ItemID   `json:"item_id"`
	Epoch                    int      `json:"epoch"`
	Subject                  Subject  `json:"subject"`
	RequestedDecision        []Action `json:"requested_decision"`
	PRHeadSHA                string   `json:"pr_head_sha"`
	PresentedArtifactDigests []Digest `json:"presented_artifact_digests"`
	Digest                   Digest   `json:"digest"`
}

type DecisionSurfaceRef struct {
	Epoch  int    `json:"epoch"`
	Digest Digest `json:"digest"`
}

func (r DecisionSurfaceRef) Validate() error {
	if r.Epoch == 0 && r.Digest == "" {
		return nil
	}
	if r.Epoch < 1 {
		return fmt.Errorf("decision surface reference epoch %d: %w", r.Epoch, ErrNonPositive)
	}
	if !isSHA256Digest(string(r.Digest)) {
		return fmt.Errorf("decision surface reference digest %q: %w", r.Digest, ErrInvalidDigest)
	}
	return nil
}

type decisionSubjectPreimage struct {
	Type  SubjectType `json:"subject_type"`
	ID    SubjectID   `json:"subject_id"`
	RunID *RunID      `json:"run_id"`
}

type decisionSurfacePreimage struct {
	ItemID            ItemID                  `json:"item_id"`
	Epoch             int                     `json:"epoch"`
	Subject           decisionSubjectPreimage `json:"subject"`
	RequestedDecision []Action                `json:"requested_decision"`
	PRHeadSHA         string                  `json:"pr_head_sha"`
}

func (s DecisionSurface) preimage() ([]byte, error) {
	body, err := json.Marshal(decisionSurfacePreimage{
		ItemID:            s.ItemID,
		Epoch:             s.Epoch,
		Subject:           decisionSubjectPreimage{Type: s.Subject.Type, ID: s.Subject.ID, RunID: s.Subject.RunID},
		RequestedDecision: canonicalActions(s.RequestedDecision),
		PRHeadSHA:         s.PRHeadSHA,
	})
	if err != nil {
		return nil, fmt.Errorf("decision surface canonical encoding: %w", err)
	}
	return body, nil
}

func (s DecisionSurface) ComputeDigest() (Digest, error) {
	body, err := s.preimage()
	if err != nil {
		return "", err
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (s DecisionSurface) Validate() error {
	if s.ItemID == "" {
		return fmt.Errorf("decision surface item_id: %w", ErrEmptyID)
	}
	if s.Epoch < 1 {
		return fmt.Errorf("decision surface %s epoch %d: %w", s.ItemID, s.Epoch, ErrNonPositive)
	}
	if err := s.Subject.Validate(); err != nil {
		return fmt.Errorf("decision surface %s: %w", s.ItemID, err)
	}
	for _, a := range s.RequestedDecision {
		if !a.valid() {
			return fmt.Errorf("decision surface %s action %q: %w", s.ItemID, a, ErrInvalidAction)
		}
	}
	if !slices.Equal(s.RequestedDecision, canonicalActions(s.RequestedDecision)) {
		return fmt.Errorf("decision surface %s requested_decision %v is not canonical: %w",
			s.ItemID, s.RequestedDecision, ErrDecisionSurfaceNotCanonical)
	}
	for _, d := range s.PresentedArtifactDigests {
		if d == "" {
			return fmt.Errorf("decision surface %s presented artifact digest: %w", s.ItemID, ErrEmptyID)
		}
	}
	if !slices.Equal(s.PresentedArtifactDigests, canonicalDigests(s.PresentedArtifactDigests)) {
		return fmt.Errorf("decision surface %s presented_artifact_digests %v is not canonical: %w",
			s.ItemID, s.PresentedArtifactDigests, ErrDecisionSurfaceNotCanonical)
	}
	want, err := s.ComputeDigest()
	if err != nil {
		return err
	}
	if s.Digest != want {
		return fmt.Errorf("decision surface %s digest %q, recomputed %q: %w",
			s.ItemID, s.Digest, want, ErrDecisionSurfaceMismatch)
	}
	return nil
}

func canonicalActions(in []Action) []Action {
	return canonicalSet(in)
}

func canonicalDigests(in []Digest) []Digest {
	return canonicalSet(in)
}

func canonicalSet[T ~string](in []T) []T {
	out := make([]T, 0, len(in))
	out = append(out, in...)
	slices.Sort(out)
	return slices.Compact(out)
}

func PresentedArtifactDigests(item AttentionItem) []Digest {
	return bindingDigests(item.EvidenceSnapshot, item.AgentClaims, item.FindingAdjudication)
}

func NewDecisionSurface(item AttentionItem) (DecisionSurface, error) {
	return decisionSurfaceAt(item, 1)
}

func NextDecisionSurface(current DecisionSurface, item AttentionItem) (DecisionSurface, bool, error) {
	if current.ItemID != item.ID {
		return DecisionSurface{}, false, fmt.Errorf("decision surface for item %s applied to item %s: %w",
			current.ItemID, item.ID, ErrParentKeyMismatch)
	}
	if current.Matches(item) {
		return current, false, nil
	}
	next, err := decisionSurfaceAt(item, current.Epoch+1)
	if err != nil {
		return DecisionSurface{}, false, err
	}
	return next, true, nil
}

func (s DecisionSurface) Matches(item AttentionItem) bool {
	return s.ItemID == item.ID &&
		sameSubject(s.Subject, item.Subject) &&
		slices.Equal(s.RequestedDecision, canonicalActions(item.RequestedDecision)) &&
		s.PRHeadSHA == item.PRHeadSHA &&
		slices.Equal(s.PresentedArtifactDigests, PresentedArtifactDigests(item))
}

func sameSubject(a, b Subject) bool {
	same, err := jsonEqual(a, b)
	return err == nil && same
}

func decisionSurfaceAt(item AttentionItem, epoch int) (DecisionSurface, error) {
	subject := item.Subject
	subject.RunID = clonePtr(subject.RunID)
	subject.TaskID = clonePtr(subject.TaskID)
	s := DecisionSurface{
		ItemID:                   item.ID,
		Epoch:                    epoch,
		Subject:                  subject,
		RequestedDecision:        canonicalActions(item.RequestedDecision),
		PRHeadSHA:                item.PRHeadSHA,
		PresentedArtifactDigests: PresentedArtifactDigests(item),
	}
	digest, err := s.ComputeDigest()
	if err != nil {
		return DecisionSurface{}, err
	}
	s.Digest = digest
	if err := s.Validate(); err != nil {
		return DecisionSurface{}, err
	}
	return s, nil
}

func VerifyDecisionSurfaceCommitment(current DecisionSurface, committed Digest) error {
	if err := current.Validate(); err != nil {
		return err
	}
	if committed == "" {
		return fmt.Errorf("decision surface %s: committed digest: %w", current.ItemID, ErrEmptyID)
	}
	if committed != current.Digest {
		return fmt.Errorf("decision surface %s epoch %d: committed %q, current %q: %w",
			current.ItemID, current.Epoch, committed, current.Digest, ErrDecisionSurfaceMismatch)
	}
	return nil
}
