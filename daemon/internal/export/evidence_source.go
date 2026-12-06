package export

import (
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const EvidenceWorkspaceDir = ".freeside-evidence"

const EvidenceDescriptorPath = EvidenceWorkspaceDir + "/evidence.json"

const (
	ScopeConflictEvidenceLabel = "freeside.scope-conflict"
	ScopeConflictEvidencePath  = EvidenceWorkspaceDir + "/scope-conflict.json"
	SummaryEvidenceLabel       = "freeside.summary"
	SummaryEvidencePath        = EvidenceWorkspaceDir + "/summary.md"
)

const (
	BlockedEvidenceLabel = "freeside.blocked"
	BlockedEvidencePath  = EvidenceWorkspaceDir + "/blocked.json"
)

const (
	PublicationEvidenceLabel = "freeside.publication"
	PublicationEvidencePath  = EvidenceWorkspaceDir + "/publication.md"
)

const (
	ReviewGuideEvidenceLabel = "freeside.review-guide"
	ReviewGuideEvidencePath  = EvidenceWorkspaceDir + "/review-guide.json"
)

const EvidenceSourceVersion = "freeside.export.evidence-source/v1"

type EvidenceSource struct {
	Label                string                   `json:"label"`
	MediaType            string                   `json:"media_type"`
	Path                 string                   `json:"path"`
	HeadBinding          EvidenceHeadBinding      `json:"head_binding"`
	SourceHeadSHA        string                   `json:"source_head_sha,omitempty"`
	SensitivityClass     EvidenceSensitivityClass `json:"sensitivity_class"`
	ProducerInvocationID string                   `json:"producer_invocation_id"`
}

func (s EvidenceSource) provenance() EvidenceProvenance {
	return EvidenceProvenance{
		ProducerClass:        EvidenceProducerAgent,
		ProducerInvocationID: s.ProducerInvocationID,
		HeadBinding:          s.HeadBinding,
		SourceHeadSHA:        s.SourceHeadSHA,
		SensitivityClass:     s.SensitivityClass,
	}
}

func validEvidenceSourcePath(p string) bool {
	return validCanonicalPath(p) &&
		strings.HasPrefix(p, EvidenceWorkspaceDir+"/") &&
		p != EvidenceDescriptorPath
}

func (s EvidenceSource) Validate() error {
	if !validLabel(s.Label) {
		return fmt.Errorf("evidence source label %q: %w", s.Label, ErrInvalidLabel)
	}
	if s.MediaType == "" {
		return fmt.Errorf("evidence source %q media_type: %w", s.Label, ErrInvalidMediaType)
	}
	if !validEvidenceSourcePath(s.Path) {
		return fmt.Errorf("evidence source %q path %q: %w", s.Label, s.Path, ErrInvalidEvidenceSourcePath)
	}
	if err := s.provenance().Validate(); err != nil {
		return fmt.Errorf("evidence source %q: %w", s.Label, err)
	}
	return nil
}

type EvidenceSourceManifest struct {
	Version string           `json:"version"`
	Sources []EvidenceSource `json:"sources"`
}

func (m EvidenceSourceManifest) Validate() error {
	if m.Version != EvidenceSourceVersion {
		return fmt.Errorf("evidence source descriptor version %q: %w", m.Version, ErrUnknownEvidenceSourceVersion)
	}
	if len(m.Sources) == 0 {
		return fmt.Errorf("evidence source descriptor: %w", ErrEmptyEvidenceSources)
	}
	seen := make(map[string]bool, len(m.Sources))
	for _, s := range m.Sources {
		if err := s.Validate(); err != nil {
			return err
		}
		if seen[s.Label] {
			return fmt.Errorf("evidence source label %q: %w", s.Label, ErrDuplicateEvidenceLabel)
		}
		seen[s.Label] = true
	}
	return nil
}

func DecodeEvidenceSourceManifest(data []byte) (EvidenceSourceManifest, error) {
	var m EvidenceSourceManifest
	if err := strictjson.Decode(data, &m, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrInvalidUTF8) {
			return EvidenceSourceManifest{}, fmt.Errorf("decode evidence source descriptor: %w", ErrInvalidUTF8)
		}
		if errors.Is(err, strictjson.ErrTrailingData) {
			return EvidenceSourceManifest{}, fmt.Errorf("decode evidence source descriptor: %w", ErrTrailingContent)
		}
		return EvidenceSourceManifest{}, fmt.Errorf("decode evidence source descriptor: %w", err)
	}
	if err := m.Validate(); err != nil {
		return EvidenceSourceManifest{}, err
	}
	return m, nil
}
