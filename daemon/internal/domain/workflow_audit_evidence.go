package domain

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const (
	MaxWorkflowAuditEvidenceBytes = 16 << 20

	redactedWorkflowAuditEvidence = "[REDACTED WORKFLOW AUDIT EVIDENCE]"
)

type WorkflowAuditEvidence struct {
	body string
}

func NewWorkflowAuditEvidence(body []byte) (WorkflowAuditEvidence, error) {
	if len(body) == 0 {
		return WorkflowAuditEvidence{}, fmt.Errorf("workflow audit evidence: %w", ErrWorkflowAuditEvidenceInvalid)
	}
	if len(body) > MaxWorkflowAuditEvidenceBytes {
		return WorkflowAuditEvidence{}, fmt.Errorf(
			"workflow audit evidence size %d exceeds %d: %w",
			len(body), MaxWorkflowAuditEvidenceBytes, ErrWorkflowAuditEvidenceTooLarge,
		)
	}
	var envelope struct {
		Version string `json:"version"`
		Repo    string `json:"repo"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return WorkflowAuditEvidence{}, fmt.Errorf("workflow audit evidence JSON: %w: %w", err, ErrWorkflowAuditEvidenceInvalid)
	}
	if envelope.Version == "" || envelope.Repo == "" {
		return WorkflowAuditEvidence{}, fmt.Errorf("workflow audit evidence envelope: %w", ErrWorkflowAuditEvidenceInvalid)
	}
	return WorkflowAuditEvidence{body: string(body)}, nil
}

func (e WorkflowAuditEvidence) ValidateBinding(repo string, digest Digest) error {
	if e.body == "" {
		return fmt.Errorf("workflow audit evidence: %w", ErrWorkflowAuditEvidenceInvalid)
	}
	var envelope struct {
		Version string `json:"version"`
		Repo    string `json:"repo"`
	}
	if err := json.Unmarshal([]byte(e.body), &envelope); err != nil {
		return fmt.Errorf("workflow audit evidence JSON: %w: %w", err, ErrWorkflowAuditEvidenceInvalid)
	}
	if envelope.Version == "" || envelope.Repo != repo || e.Digest() != digest {
		return fmt.Errorf("workflow audit evidence for %q: %w", repo, ErrWorkflowAuditEvidenceMismatch)
	}
	return nil
}

func (e WorkflowAuditEvidence) Digest() Digest {
	return Digest(contentaddr.Sum([]byte(e.body)))
}

func (e WorkflowAuditEvidence) Bytes() []byte {
	return []byte(e.body)
}

func (e WorkflowAuditEvidence) MarshalJSON() ([]byte, error) {
	if e.body == "" {
		return nil, fmt.Errorf("marshal workflow audit evidence: %w", ErrWorkflowAuditEvidenceInvalid)
	}
	return e.Bytes(), nil
}

func (WorkflowAuditEvidence) String() string   { return redactedWorkflowAuditEvidence }
func (WorkflowAuditEvidence) GoString() string { return redactedWorkflowAuditEvidence }

func (WorkflowAuditEvidence) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, redactedWorkflowAuditEvidence)
}
