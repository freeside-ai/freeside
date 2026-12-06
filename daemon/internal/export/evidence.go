package export

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const EvidenceManifestVersion = "freeside.export.evidence/v1"

const EvidenceFilename = "evidence.json"

const EvidenceBlobsDirname = "evidence"

type EvidenceProducerClass string

const EvidenceProducerAgent EvidenceProducerClass = "agent"

var AllEvidenceProducerClasses = []EvidenceProducerClass{EvidenceProducerAgent}

func (c EvidenceProducerClass) valid() bool {
	switch c {
	case EvidenceProducerAgent:
		return true
	default:
		return false
	}
}

type EvidenceHeadBinding string

const (
	EvidenceHeadBound       EvidenceHeadBinding = "head_bound"
	EvidenceHeadIndependent EvidenceHeadBinding = "head_independent"
)

var AllEvidenceHeadBindings = []EvidenceHeadBinding{EvidenceHeadBound, EvidenceHeadIndependent}

func (b EvidenceHeadBinding) valid() bool {
	switch b {
	case EvidenceHeadBound, EvidenceHeadIndependent:
		return true
	default:
		return false
	}
}

type EvidenceSensitivityClass string

const (
	EvidenceSensitivityNormal    EvidenceSensitivityClass = "normal"
	EvidenceSensitivitySensitive EvidenceSensitivityClass = "sensitive"
	EvidenceSensitivityHigh      EvidenceSensitivityClass = "high_sensitivity"
)

var AllEvidenceSensitivityClasses = []EvidenceSensitivityClass{
	EvidenceSensitivityNormal,
	EvidenceSensitivitySensitive,
	EvidenceSensitivityHigh,
}

func (c EvidenceSensitivityClass) valid() bool {
	switch c {
	case EvidenceSensitivityNormal, EvidenceSensitivitySensitive, EvidenceSensitivityHigh:
		return true
	default:
		return false
	}
}

type EvidenceProvenance struct {
	ProducerClass        EvidenceProducerClass    `json:"producer_class"`
	ProducerInvocationID string                   `json:"producer_invocation_id"`
	HeadBinding          EvidenceHeadBinding      `json:"head_binding"`
	SourceHeadSHA        string                   `json:"source_head_sha,omitempty"`
	SensitivityClass     EvidenceSensitivityClass `json:"sensitivity_class"`
}

func (p EvidenceProvenance) Validate() error {
	if !p.ProducerClass.valid() {
		return fmt.Errorf("evidence provenance producer_class %q: %w", p.ProducerClass, ErrInvalidEvidenceProducer)
	}
	if p.ProducerInvocationID == "" {
		return fmt.Errorf("evidence provenance producer_invocation_id: %w", ErrEmptyInvocationID)
	}
	if !p.HeadBinding.valid() {
		return fmt.Errorf("evidence provenance head_binding %q: %w", p.HeadBinding, ErrInvalidHeadBinding)
	}
	switch p.HeadBinding {
	case EvidenceHeadBound:
		if p.SourceHeadSHA == "" {
			return fmt.Errorf("head_bound evidence provenance lacks source_head_sha: %w", ErrProvenanceInconsistent)
		}
	case EvidenceHeadIndependent:
		if p.SourceHeadSHA != "" {
			return fmt.Errorf("head_independent evidence provenance carries source_head_sha %q: %w", p.SourceHeadSHA, ErrProvenanceInconsistent)
		}
	}
	if !p.SensitivityClass.valid() {
		return fmt.Errorf("evidence provenance sensitivity_class %q: %w", p.SensitivityClass, ErrInvalidSensitivityClass)
	}
	return nil
}

type EvidenceEntry struct {
	Label      string             `json:"label"`
	MediaType  string             `json:"media_type"`
	Size       int64              `json:"size"`
	Digest     Digest             `json:"digest"`
	Provenance EvidenceProvenance `json:"provenance"`
}

func validLabel(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func (e EvidenceEntry) Validate() error {
	if !validLabel(e.Label) {
		return fmt.Errorf("evidence entry label %q: %w", e.Label, ErrInvalidLabel)
	}
	if e.MediaType == "" {
		return fmt.Errorf("evidence entry %q media_type: %w", e.Label, ErrInvalidMediaType)
	}
	if e.Size < 0 {
		return fmt.Errorf("evidence entry %q: %w", e.Label, ErrNegativeSize)
	}
	if !e.Digest.valid() {
		return fmt.Errorf("evidence entry %q: %w", e.Label, ErrInvalidDigest)
	}
	if err := e.Provenance.Validate(); err != nil {
		return fmt.Errorf("evidence entry %q: %w", e.Label, err)
	}
	return nil
}

type EvidenceManifest struct {
	Version string          `json:"version"`
	Entries []EvidenceEntry `json:"entries"`
}

func (m EvidenceManifest) Validate() error {
	if m.Version != EvidenceManifestVersion {
		return fmt.Errorf("evidence manifest version %q: %w", m.Version, ErrUnknownEvidenceVersion)
	}
	if m.Entries == nil {
		return fmt.Errorf("evidence manifest entries: %w", ErrNullEntries)
	}
	for i, e := range m.Entries {
		if err := e.Validate(); err != nil {
			return err
		}
		if i > 0 && bytes.Compare([]byte(m.Entries[i-1].Label), []byte(e.Label)) >= 0 {
			return fmt.Errorf("evidence entry %d: %w", i, ErrEvidenceNotCanonical)
		}
	}
	return nil
}

func DecodeEvidenceManifest(data []byte) (EvidenceManifest, error) {
	var m EvidenceManifest
	if err := strictjson.Decode(data, &m, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrInvalidUTF8) {
			return EvidenceManifest{}, fmt.Errorf("decode evidence manifest: %w", ErrInvalidUTF8)
		}
		if errors.Is(err, strictjson.ErrTrailingData) {
			return EvidenceManifest{}, fmt.Errorf("decode evidence manifest: %w", ErrTrailingContent)
		}
		return EvidenceManifest{}, fmt.Errorf("decode evidence manifest: %w", err)
	}
	canonical, err := m.Encode()
	if err != nil {
		return EvidenceManifest{}, err
	}
	if !bytes.Equal(data, canonical) {
		return EvidenceManifest{}, fmt.Errorf("decode evidence manifest: %w", ErrNotCanonicalEncoding)
	}
	return m, nil
}

func (m EvidenceManifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode evidence manifest: %w", err)
	}
	return append(body, '\n'), nil
}
