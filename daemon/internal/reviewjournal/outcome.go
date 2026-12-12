package reviewjournal

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type CodexReviewSourceOutcome struct {
	InvocationID       domain.InvocationID            `json:"invocation_id"`
	Result             *exec.ReviewResult             `json:"result"`
	Usage              []exec.UsageMeasurement        `json:"usage,omitempty"`
	CollectionEvidence domain.Digest                  `json:"collection_evidence,omitempty"`
	Collection         *CodexReviewRetainedCollection `json:"collection,omitempty"`
	FailureClass       domain.ReviewFailureClass      `json:"failure_class,omitempty"`
	Failure            string                         `json:"failure,omitempty"`
	AbortRequired      bool                           `json:"abort_required,omitempty"`
}

func (o CodexReviewSourceOutcome) Validate() error {
	if o.InvocationID == "" {
		return domain.ErrEmptyID
	}
	if (o.Collection != nil) != (o.CollectionEvidence != "") {
		return domain.ErrInvalidReviewCompletionEvidence
	}
	if o.Collection != nil {
		if err := o.Collection.Validate(); err != nil {
			return err
		}
	}
	if o.Result != nil {
		if o.Result.InvocationID != o.InvocationID {
			return domain.ErrParentKeyMismatch
		}
		if o.FailureClass != "" || o.Failure != "" || o.AbortRequired || o.Usage != nil {
			return domain.ErrParentKeyMismatch
		}
		if err := o.Result.Validate(); err != nil || !contentaddr.Valid(string(o.CollectionEvidence)) {
			return errors.Join(err, domain.ErrInvalidReviewCompletionEvidence)
		}
		return nil
	}
	if o.FailureClass == "" || o.Failure == "" {
		return domain.ErrParentKeyMismatch
	}
	validClass := false
	for _, class := range domain.AllReviewFailureClasses {
		validClass = validClass || class == o.FailureClass
	}
	if !validClass {
		return domain.ErrInvalidReviewFailureClass
	}
	for i, measurement := range o.Usage {
		if err := measurement.Validate(); err != nil {
			return fmt.Errorf("review failure usage[%d]: %w", i, err)
		}
	}
	return nil
}

func (o CodexReviewSourceOutcome) VerifyCompletionEvidence(provider ReviewReading) error {
	if o.CollectionEvidence != "" {
		if o.Collection == nil ||
			CollectionEvidence(provider, *o.Collection) != o.CollectionEvidence {
			return domain.ErrInvalidReviewCompletionEvidence
		}
	}
	if o.Result == nil {
		return nil
	}
	if provider.SourceLabel() == (CodexReviewReading{}).SourceLabel() && o.Collection != nil {
		_, failed := CodexTerminalFailure(o.Collection.Events)
		if o.Collection.ExitStatus != 0 || failed {
			return domain.ErrInvalidReviewCompletionEvidence
		}
	}
	evidence, err := reviewResultEvidence(provider, *o.Result, o.CollectionEvidence)
	if err != nil || evidence != o.Result.CompletionEvidence {
		return errors.Join(err, domain.ErrInvalidReviewCompletionEvidence)
	}
	return nil
}

func (o CodexReviewSourceOutcome) verifyReturnedAdmission(request exec.ReviewRequest) error {
	if o.Result == nil || o.Result.Admission.Equal(request.Admission) {
		return nil
	}
	return fmt.Errorf("review result %s returned an admission its request does not carry: %w",
		o.InvocationID, domain.ErrReviewAdmissionMismatch)
}

func CollectionEvidence(provider ReviewReading, c CodexReviewRetainedCollection) domain.Digest {
	evidenceBytes := fmt.Appendf(nil, "%s:%d:", provider.CompletionEvidenceVersion(), len(c.Events))
	evidenceBytes = append(evidenceBytes, c.Events...)
	evidenceBytes = fmt.Appendf(evidenceBytes, ":%d:", len(c.Result))
	evidenceBytes = append(evidenceBytes, c.Result...)
	evidenceBytes = fmt.Appendf(evidenceBytes, ":%d", c.ExitStatus)
	return domain.Digest(contentaddr.Sum(evidenceBytes))
}

func CodexReviewResultEvidence(
	result exec.ReviewResult, collectionEvidence domain.Digest,
) (domain.Digest, error) {
	return reviewResultEvidence(CodexReviewReading{}, result, collectionEvidence)
}

func reviewResultEvidence(
	provider ReviewReading, result exec.ReviewResult, collectionEvidence domain.Digest,
) (domain.Digest, error) {
	result.CompletionEvidence = ""
	body, err := json.Marshal(struct {
		Version            string            `json:"version"`
		CollectionEvidence domain.Digest     `json:"collection_evidence"`
		Result             exec.ReviewResult `json:"result"`
	}{provider.ResultEvidenceVersion(), collectionEvidence, result})
	if err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}
