package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const (
	stageInputEncodingVersion                  = "freeside.stage.inputs/v1"
	boundVendorStageInputEncodingVersion       = "freeside.stage.inputs/v3"
	MaxVendorInstructionBytes            int64 = 1 << 20
)

type VendorInstructionSnapshot struct {
	Vendor   AgentVendor               `json:"vendor"`
	Delivery VendorInstructionDelivery `json:"delivery,omitempty"`
	Digest   *Digest                   `json:"digest"`
}

func (s VendorInstructionSnapshot) validate() error {
	if err := ValidateVendorInstructionBinding(s.Vendor, s.Delivery); err != nil {
		return fmt.Errorf("vendor instruction snapshot: %w",
			errors.Join(ErrStageInputsNotCanonical, err))
	}
	if s.Digest != nil && !contentaddr.Valid(string(*s.Digest)) {
		return fmt.Errorf("vendor instruction snapshot digest %q: %w",
			*s.Digest, ErrStageInputsNotCanonical)
	}
	return nil
}

func ValidateVendorInstructionBinding(
	vendor AgentVendor, delivery VendorInstructionDelivery,
) error {
	switch vendor {
	case AgentVendorClaude, AgentVendorCodex:
		if delivery == VendorInstructionDeliveryAppendFile {
			return nil
		}
	case AgentVendorAntigravity:
		if delivery == VendorInstructionDeliveryAppendFile || delivery == VendorInstructionDeliveryACPPrompt {
			return nil
		}
	}
	return fmt.Errorf("vendor %q with delivery %q: %w",
		vendor, delivery, ErrUnsupportedVendorInstructionBinding)
}

func (s VendorInstructionSnapshot) clone() VendorInstructionSnapshot {
	s.Digest = clonePtr(s.Digest)
	return s
}

type StageInputSnapshot struct {
	ID                   Digest                     `json:"id"`
	InputDigest          Digest                     `json:"input_digest"`
	SpecificationDigest  Digest                     `json:"specification_digest"`
	PromptPackageDigest  Digest                     `json:"prompt_package_digest"`
	PolicyDigest         Digest                     `json:"policy_digest"`
	VendorInstructions   *VendorInstructionSnapshot `json:"vendor_instructions,omitempty"`
	ConversationDigest   *Digest                    `json:"conversation_digest,omitempty"`
	PriorArtifactDigests []Digest                   `json:"prior_artifact_digests"`
	ImageInputDigests    []Digest                   `json:"image_input_digests"`
	Attachments          []StageInputAttachment     `json:"attachments,omitempty"`
}

type StageInputSnapshotInput struct {
	InputDigest          Digest
	SpecificationDigest  Digest
	PromptPackageDigest  Digest
	PolicyDigest         Digest
	VendorInstructions   *VendorInstructionSnapshot
	ConversationDigest   *Digest
	PriorArtifactDigests []Digest
	ImageInputDigests    []Digest
	Attachments          []StageInputAttachment
}

type StageInputAttachment struct {
	Digest    Digest                  `json:"digest"`
	Name      TaskAttachmentName      `json:"name"`
	MediaType TaskAttachmentMediaType `json:"media_type"`
	SizeBytes int64                   `json:"size_bytes"`
}

func (a StageInputAttachment) Validate() error {
	if !contentaddr.Valid(string(a.Digest)) {
		return fmt.Errorf("digest: %w", ErrInvalidTaskAttachmentDigest)
	}
	if err := a.Name.Validate(); err != nil {
		return err
	}
	if !a.MediaType.valid() {
		return fmt.Errorf("media type: %w", ErrInvalidTaskAttachmentMediaType)
	}
	return validateTaskAttachmentSize(a.MediaType, a.SizeBytes)
}

func validateStageInputAttachments(list []StageInputAttachment) error {
	err := validateAttachmentList(len(list), func(i int) (TaskAttachmentName, int64, error) {
		return list[i].Name, list[i].SizeBytes, list[i].Validate()
	})
	if err != nil {
		return fmt.Errorf("stage input snapshot attachments: %w", err)
	}
	return nil
}

type canonicalStageInputSnapshot struct {
	Version              string                 `json:"version"`
	InputDigest          Digest                 `json:"input_digest"`
	SpecificationDigest  Digest                 `json:"specification_digest"`
	PromptPackageDigest  Digest                 `json:"prompt_package_digest"`
	PolicyDigest         Digest                 `json:"policy_digest"`
	ConversationDigest   *Digest                `json:"conversation_digest,omitempty"`
	PriorArtifactDigests []Digest               `json:"prior_artifact_digests"`
	ImageInputDigests    []Digest               `json:"image_input_digests"`
	Attachments          []StageInputAttachment `json:"attachments,omitempty"`
}

type canonicalBoundVendorStageInputSnapshot struct {
	Version              string                    `json:"version"`
	InputDigest          Digest                    `json:"input_digest"`
	SpecificationDigest  Digest                    `json:"specification_digest"`
	PromptPackageDigest  Digest                    `json:"prompt_package_digest"`
	PolicyDigest         Digest                    `json:"policy_digest"`
	VendorInstructions   VendorInstructionSnapshot `json:"vendor_instructions"`
	ConversationDigest   *Digest                   `json:"conversation_digest,omitempty"`
	PriorArtifactDigests []Digest                  `json:"prior_artifact_digests"`
	ImageInputDigests    []Digest                  `json:"image_input_digests"`
	Attachments          []StageInputAttachment    `json:"attachments,omitempty"`
}

func NewStageInputSnapshot(in StageInputSnapshotInput) (StageInputSnapshot, error) {
	s := StageInputSnapshot{
		InputDigest:          in.InputDigest,
		SpecificationDigest:  in.SpecificationDigest,
		PromptPackageDigest:  in.PromptPackageDigest,
		PolicyDigest:         in.PolicyDigest,
		VendorInstructions:   cloneVendorInstructionSnapshot(in.VendorInstructions),
		ConversationDigest:   clonePtr(in.ConversationDigest),
		PriorArtifactDigests: append([]Digest{}, in.PriorArtifactDigests...),
		ImageInputDigests:    append([]Digest{}, in.ImageInputDigests...),
	}
	if len(in.Attachments) > 0 {
		s.Attachments = slices.Clone(in.Attachments)
	}
	id, err := s.ComputeID()
	if err != nil {
		return StageInputSnapshot{}, err
	}
	s.ID = id
	if err := s.Validate(); err != nil {
		return StageInputSnapshot{}, err
	}
	return s, nil
}

func (s StageInputSnapshot) ComputeID() (Digest, error) {
	var canonical any
	if s.VendorInstructions == nil {
		canonical = canonicalStageInputSnapshot{
			Version:              stageInputEncodingVersion,
			InputDigest:          s.InputDigest,
			SpecificationDigest:  s.SpecificationDigest,
			PromptPackageDigest:  s.PromptPackageDigest,
			PolicyDigest:         s.PolicyDigest,
			ConversationDigest:   clonePtr(s.ConversationDigest),
			PriorArtifactDigests: s.PriorArtifactDigests,
			ImageInputDigests:    s.ImageInputDigests,
			Attachments:          s.Attachments,
		}
	} else {
		canonical = canonicalBoundVendorStageInputSnapshot{
			Version:              boundVendorStageInputEncodingVersion,
			InputDigest:          s.InputDigest,
			SpecificationDigest:  s.SpecificationDigest,
			PromptPackageDigest:  s.PromptPackageDigest,
			PolicyDigest:         s.PolicyDigest,
			VendorInstructions:   s.VendorInstructions.clone(),
			ConversationDigest:   clonePtr(s.ConversationDigest),
			PriorArtifactDigests: s.PriorArtifactDigests,
			ImageInputDigests:    s.ImageInputDigests,
			Attachments:          s.Attachments,
		}
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("stage input snapshot id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (s StageInputSnapshot) Validate() error {
	required := []struct {
		name   string
		digest Digest
	}{
		{"input_digest", s.InputDigest},
		{"specification_digest", s.SpecificationDigest},
		{"prompt_package_digest", s.PromptPackageDigest},
		{"policy_digest", s.PolicyDigest},
	}
	for _, field := range required {
		if field.digest == "" {
			return fmt.Errorf("stage input snapshot %s: %w", field.name, ErrEmptyField)
		}
		if !contentaddr.Valid(string(field.digest)) {
			return fmt.Errorf("stage input snapshot %s %q: %w",
				field.name, field.digest, ErrStageInputsNotCanonical)
		}
	}
	if s.ConversationDigest != nil &&
		!contentaddr.Valid(string(*s.ConversationDigest)) {
		return fmt.Errorf("stage input snapshot conversation_digest %q: %w",
			*s.ConversationDigest, ErrStageInputsNotCanonical)
	}
	if s.VendorInstructions != nil {
		if err := s.VendorInstructions.validate(); err != nil {
			return err
		}
	}
	if s.PriorArtifactDigests == nil || s.ImageInputDigests == nil {
		return fmt.Errorf("stage input snapshot collections: %w", ErrStageInputsNotCanonical)
	}
	if err := validateStageInputDigests("prior_artifact_digests", s.PriorArtifactDigests); err != nil {
		return err
	}
	if err := validateStageInputDigests("image_input_digests", s.ImageInputDigests); err != nil {
		return err
	}
	if err := validateStageInputAttachments(s.Attachments); err != nil {
		return err
	}
	if s.ID == "" {
		return fmt.Errorf("stage input snapshot id: %w", ErrEmptyID)
	}
	computed, err := s.ComputeID()
	if err != nil {
		return err
	}
	if s.ID != computed {
		return fmt.Errorf("stage input snapshot %s, content resolves to %s: %w",
			s.ID, computed, ErrStageInputDigestMismatch)
	}
	return nil
}

func validateStageInputDigests(name string, digests []Digest) error {
	for i, digest := range digests {
		if digest == "" {
			return fmt.Errorf("stage input snapshot %s[%d]: %w", name, i, ErrEmptyField)
		}
		if !contentaddr.Valid(string(digest)) {
			return fmt.Errorf("stage input snapshot %s[%d] %q: %w",
				name, i, digest, ErrStageInputsNotCanonical)
		}
	}
	return nil
}

func (s StageInputSnapshot) clone() StageInputSnapshot {
	s.VendorInstructions = cloneVendorInstructionSnapshot(s.VendorInstructions)
	s.ConversationDigest = clonePtr(s.ConversationDigest)
	s.PriorArtifactDigests = append([]Digest{}, s.PriorArtifactDigests...)
	s.ImageInputDigests = append([]Digest{}, s.ImageInputDigests...)
	s.Attachments = slices.Clone(s.Attachments)
	return s
}

func cloneVendorInstructionSnapshot(
	in *VendorInstructionSnapshot,
) *VendorInstructionSnapshot {
	if in == nil {
		return nil
	}
	cloned := in.clone()
	return &cloned
}
