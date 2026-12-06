package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type AlternateAgentQualification string

const (
	AlternateAgentDifferentPool   AlternateAgentQualification = "different_pool"
	AlternateAgentValidGeneration AlternateAgentQualification = "valid_generation"
	AlternateAgentDifferentRoute  AlternateAgentQualification = "different_route"
)

var AllAlternateAgentQualifications = []AlternateAgentQualification{
	AlternateAgentDifferentPool, AlternateAgentValidGeneration, AlternateAgentDifferentRoute,
}

func (q AlternateAgentQualification) valid() bool {
	switch q {
	case AlternateAgentDifferentPool, AlternateAgentValidGeneration, AlternateAgentDifferentRoute:
		return true
	default:
		return false
	}
}

func QualifyAlternate(cause FailureCause, facts FailureFacts, alt FailureAlternate) (AlternateAgentQualification, bool) {
	switch cause {
	case FailureCauseQuota:
		return AlternateAgentDifferentPool,
			facts.UsagePool != "" && alt.UsagePool != "" && alt.UsagePool != facts.UsagePool
	case FailureCauseCredentialExpired, FailureCauseCredentialRevoked:
		return AlternateAgentValidGeneration, alt.GenerationValid
	case FailureCauseServiceCapacity:
		return AlternateAgentDifferentRoute, facts.Route != "" && alt.Route != "" && alt.Route != facts.Route
	case FailureCauseProviderUnavailable, FailureCauseInvalidConfiguration, FailureCauseContractContradiction,
		FailureCauseMemoryLimit, FailureCauseInvalidEvidence, FailureCauseHandoffCheck,
		FailureCauseExportRejected, FailureCauseBaseLeftBranch, FailureCauseUnknown:
	}
	return "", false
}

type AlternateAgentOffer struct {
	Agent         string                      `json:"agent,omitempty"`
	Enrollment    ClientEnrollmentID          `json:"enrollment,omitempty"`
	Pool          UsagePoolID                 `json:"pool"`
	Harness       HarnessClientKind           `json:"harness"`
	Model         string                      `json:"model"`
	Qualification AlternateAgentQualification `json:"qualification"`
}

func (o AlternateAgentOffer) key() string {
	if o.Agent != "" {
		return o.Agent
	}
	return string(o.Enrollment)
}

func (o AlternateAgentOffer) Validate() error {
	switch {
	case o.Agent != "" && o.Enrollment != "":
		return fmt.Errorf("alternate agent offer names an agent and an enrollment: %w", ErrCardFactInconsistent)
	case o.Agent == "" && (o.Enrollment == "" || !ValidLaunchOptionValue(string(o.Enrollment))):
		return fmt.Errorf("alternate agent offer enrollment: %w", ErrEmptyID)
	case o.Agent != "" && !validAgentName(o.Agent):
		return fmt.Errorf("alternate agent offer agent: %w", ErrInvalidAgentName)
	case o.Pool == "":
		return fmt.Errorf("alternate agent offer %s pool: %w", o.key(), ErrEmptyID)
	case !o.Harness.valid():
		return fmt.Errorf("alternate agent offer %s harness %q: %w", o.key(), o.Harness, ErrInvalidHarnessClientKind)
	case strings.TrimSpace(o.Model) == "":
		return fmt.Errorf("alternate agent offer %s model: %w", o.key(), ErrEmptyField)
	case !o.Qualification.valid():
		return fmt.Errorf("alternate agent offer %s qualification %q: %w",
			o.key(), o.Qualification, ErrInvalidAlternateAgentQualification)
	}
	return nil
}

func ValidateAlternateAgentOffers(offers []AlternateAgentOffer) error {
	if len(offers) == 0 {
		return fmt.Errorf("alternate agent offers: %w", ErrEmptyField)
	}
	for i, offer := range offers {
		if err := offer.Validate(); err != nil {
			return err
		}
		if i == 0 {
			continue
		}
		if (offers[i-1].Agent == "") != (offer.Agent == "") {
			return fmt.Errorf("alternate agent offers mix agents and enrollments: %w", ErrCardFactInconsistent)
		}
		if offers[i-1].key() >= offer.key() {
			return fmt.Errorf("alternate agent offers are not sorted by unique enrollment: %w", ErrCardFactInconsistent)
		}
	}
	return nil
}

func SortAlternateAgentOffers(offers []AlternateAgentOffer) {
	slices.SortFunc(offers, func(a, b AlternateAgentOffer) int { return strings.Compare(a.key(), b.key()) })
}

func OfferedEnrollment(offers []AlternateAgentOffer, enrollment ClientEnrollmentID) (AlternateAgentOffer, bool) {
	i := slices.IndexFunc(offers, func(offer AlternateAgentOffer) bool {
		return offer.Agent == "" && offer.Enrollment == enrollment
	})
	if i < 0 {
		return AlternateAgentOffer{}, false
	}
	return offers[i], true
}

type AlternateAgentChoice struct {
	EnrollmentID ClientEnrollmentID `json:"enrollment_id"`
	ModelID      string             `json:"model_id"`
	Effort       string             `json:"effort"`
}

func (c AlternateAgentChoice) Validate() error {
	for _, field := range []struct {
		name, value string
		required    bool
	}{
		{"enrollment_id", string(c.EnrollmentID), true}, {"model_id", c.ModelID, false}, {"effort", c.Effort, false},
	} {
		if (field.required || field.value != "") && (field.value == "" || !ValidLaunchOptionValue(field.value)) {
			return fmt.Errorf("alternate agent choice %s: %w", field.name, ErrInvalidTaskLineSelection)
		}
	}
	return nil
}

func (c AlternateAgentChoice) Message() string {
	body, err := json.Marshal(c)
	if err != nil {
		panic(fmt.Sprintf("alternate agent choice: %v", err))
	}
	return string(body)
}

func ParseAlternateAgentChoice(message string) (AlternateAgentChoice, error) {
	var choice AlternateAgentChoice
	if err := json.Unmarshal([]byte(message), &choice); err != nil {
		return AlternateAgentChoice{}, fmt.Errorf("alternate agent choice: %w", ErrInvalidTaskLineSelection)
	}
	if err := choice.Validate(); err != nil {
		return AlternateAgentChoice{}, err
	}
	if choice.Message() != message {
		return AlternateAgentChoice{}, fmt.Errorf("alternate agent choice is not canonical: %w",
			ErrInvalidTaskLineSelection)
	}
	return choice, nil
}

func (c AlternateAgentChoice) Chose(selection TaskLineSelection) bool {
	return selection.EnrollmentID == c.EnrollmentID &&
		(c.ModelID == "" || c.ModelID == selection.ModelID) && (c.Effort == "" || c.Effort == selection.Effort)
}

const (
	alternateAgentRetryEncodingV1 = "freeside.alternate_agent_retry/v1"
	alternateAgentRetryEncodingV2 = "freeside.alternate_agent_retry/v2"
)

type AlternateAgentRetry struct {
	ID                 Digest                      `json:"id"`
	TaskID             TaskID                      `json:"task_id"`
	Role               RoleName                    `json:"role"`
	FailedInvocationID InvocationID                `json:"failed_invocation_id"`
	ItemID             ItemID                      `json:"item_id"`
	CommandID          string                      `json:"command_id"`
	Agent              string                      `json:"agent,omitempty"`
	Selection          *TaskLineSelection          `json:"selection,omitempty"`
	Pool               UsagePoolID                 `json:"pool"`
	Qualification      AlternateAgentQualification `json:"qualification"`
	RecordedAt         time.Time                   `json:"recorded_at"`
}

func NewAlternateAgentRetry(record AlternateAgentRetry) (AlternateAgentRetry, error) {
	if record.Agent != "" || record.Selection == nil {
		return AlternateAgentRetry{}, fmt.Errorf("alternate agent retry selection: %w", ErrInvalidTaskLineSelection)
	}
	record.Selection = clonePtr(record.Selection)
	record.RecordedAt = record.RecordedAt.UTC()
	id, err := record.ComputeID()
	if err != nil {
		return AlternateAgentRetry{}, err
	}
	record.ID = id
	if err := record.Validate(); err != nil {
		return AlternateAgentRetry{}, err
	}
	return record, nil
}

type canonicalAlternateAgentRetry struct {
	Version            string                      `json:"version"`
	TaskID             TaskID                      `json:"task_id"`
	Role               RoleName                    `json:"role"`
	FailedInvocationID InvocationID                `json:"failed_invocation_id"`
	ItemID             ItemID                      `json:"item_id"`
	CommandID          string                      `json:"command_id"`
	Agent              string                      `json:"agent"`
	Pool               UsagePoolID                 `json:"pool"`
	Qualification      AlternateAgentQualification `json:"qualification"`
	RecordedAt         time.Time                   `json:"recorded_at"`
}

type canonicalAlternateAgentRetryV2 struct {
	Version            string                      `json:"version"`
	TaskID             TaskID                      `json:"task_id"`
	Role               RoleName                    `json:"role"`
	FailedInvocationID InvocationID                `json:"failed_invocation_id"`
	ItemID             ItemID                      `json:"item_id"`
	CommandID          string                      `json:"command_id"`
	Selection          *TaskLineSelection          `json:"selection"`
	Pool               UsagePoolID                 `json:"pool"`
	Qualification      AlternateAgentQualification `json:"qualification"`
	RecordedAt         time.Time                   `json:"recorded_at"`
}

func (r AlternateAgentRetry) ComputeID() (Digest, error) {
	var canonical any = canonicalAlternateAgentRetry{
		Version: alternateAgentRetryEncodingV1, TaskID: r.TaskID, Role: r.Role,
		FailedInvocationID: r.FailedInvocationID, ItemID: r.ItemID, CommandID: r.CommandID,
		Agent: r.Agent, Pool: r.Pool, Qualification: r.Qualification, RecordedAt: r.RecordedAt,
	}
	if r.Selection != nil {
		canonical = canonicalAlternateAgentRetryV2{
			Version: alternateAgentRetryEncodingV2, TaskID: r.TaskID, Role: r.Role,
			FailedInvocationID: r.FailedInvocationID, ItemID: r.ItemID, CommandID: r.CommandID,
			Selection: r.Selection, Pool: r.Pool, Qualification: r.Qualification, RecordedAt: r.RecordedAt,
		}
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("alternate agent retry id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (r AlternateAgentRetry) Validate() error {
	switch {
	case r.TaskID == "":
		return fmt.Errorf("alternate agent retry task_id: %w", ErrEmptyID)
	case !r.Role.TaskLineEligible():
		return fmt.Errorf("alternate agent retry role %q: %w", r.Role, ErrTaskLineRoleIneligible)
	case r.FailedInvocationID == "":
		return fmt.Errorf("alternate agent retry failed_invocation_id: %w", ErrEmptyID)
	case r.CommandID == "":
		return fmt.Errorf("alternate agent retry command_id: %w", ErrEmptyID)
	case r.Agent != "" && r.Selection != nil:
		return fmt.Errorf("alternate agent retry names an agent and a selection: %w",
			ErrAlternateAgentRetryInconsistent)
	case r.Selection != nil && r.Selection.Validate() != nil:
		return fmt.Errorf("alternate agent retry: %w", r.Selection.Validate())
	case r.Selection == nil && !validAgentName(r.Agent):
		return fmt.Errorf("alternate agent retry agent: %w", ErrInvalidAgentName)
	case r.Pool == "":
		return fmt.Errorf("alternate agent retry pool: %w", ErrEmptyID)
	case !r.Qualification.valid():
		return fmt.Errorf("alternate agent retry qualification %q: %w",
			r.Qualification, ErrInvalidAlternateAgentQualification)
	case r.RecordedAt.IsZero():
		return fmt.Errorf("alternate agent retry recorded_at: %w", ErrMissingTimestamp)
	case r.RecordedAt.Location() != time.UTC:
		return fmt.Errorf("alternate agent retry recorded_at: %w", ErrTimestampNotUTC)
	}
	computed, err := r.ComputeID()
	if err != nil {
		return err
	}
	if r.ID != computed {
		return fmt.Errorf("alternate agent retry %s, content resolves to %s: %w",
			r.ID, computed, ErrAlternateAgentRetryInconsistent)
	}
	return nil
}

func (r AlternateAgentRetry) ParkedMove() bool { return r.ItemID == "" }

func (f ExecutionFailureFacts) OffersSameAgentRetry() bool {
	if f.RetryOutlook != RetryOutlookMaySucceed {
		return false
	}
	switch f.Stage {
	case StageNameSpecification:
		return f.repeatCanClear()
	case StageNameImplementation:
		return f.Admitted != nil && f.Admitted.Role != nil && *f.Admitted.Role == RoleImplementer &&
			f.repeatCanClear()
	case StageNameReview, StageNameVerification:
		return false
	}
	return false
}

func (f ExecutionFailureFacts) repeatCanClear() bool {
	switch f.Outcome {
	case ExecutionOutcomeLost, ExecutionOutcomeCanceled:
		return true
	case ExecutionOutcomeFailed:
		return f.Cause == FailureCauseProviderUnavailable || f.Cause == FailureCauseBaseLeftBranch ||
			f.Cause == FailureCauseUnknown
	case ExecutionOutcomeBlocked:
		return false
	}
	return false
}
