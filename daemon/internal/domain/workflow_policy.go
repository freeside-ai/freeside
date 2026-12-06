package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type WorkflowPolicyKey string

const (
	WorkflowGateFollowUpFiling     WorkflowPolicyKey = "gates.follow_up_filing"
	WorkflowGateIssueComment       WorkflowPolicyKey = "gates.issue_comment"
	WorkflowGateSourceIssueClosure WorkflowPolicyKey = "gates.source_issue_closure"
	WorkflowFollowUpMaxPerDay      WorkflowPolicyKey = "follow_up_filing.max_per_day"
	WorkflowFollowUpMaxPerRun      WorkflowPolicyKey = "follow_up_filing.max_per_run"
	WorkflowFollowUpMaxDepth       WorkflowPolicyKey = "follow_up_filing.max_depth"
)

var AllWorkflowPolicyKeys = []WorkflowPolicyKey{
	WorkflowGateFollowUpFiling, WorkflowGateIssueComment, WorkflowGateSourceIssueClosure,
	WorkflowFollowUpMaxPerDay, WorkflowFollowUpMaxPerRun, WorkflowFollowUpMaxDepth,
}

func (k WorkflowPolicyKey) valid() bool {
	switch k {
	case WorkflowGateFollowUpFiling, WorkflowGateIssueComment, WorkflowGateSourceIssueClosure,
		WorkflowFollowUpMaxPerDay, WorkflowFollowUpMaxPerRun, WorkflowFollowUpMaxDepth:
		return true
	default:
		return false
	}
}

func IsWorkflowPolicyKey(key string) bool { return WorkflowPolicyKey(key).valid() }

func (k WorkflowPolicyKey) Default() string {
	switch k {
	case WorkflowGateFollowUpFiling, WorkflowGateIssueComment, WorkflowGateSourceIssueClosure:
		return "false"
	case WorkflowFollowUpMaxPerDay:
		return "10"
	case WorkflowFollowUpMaxPerRun:
		return "5"
	case WorkflowFollowUpMaxDepth:
		return "2"
	}
	return ""
}

func (k WorkflowPolicyKey) ValidateValue(value string) error {
	switch k {
	case WorkflowGateFollowUpFiling, WorkflowGateIssueComment, WorkflowGateSourceIssueClosure:
		if value != "true" && value != "false" {
			return fmt.Errorf("workflow policy %s: %w", k, ErrInvalidWorkflowPolicyValue)
		}
		return nil
	case WorkflowFollowUpMaxPerDay, WorkflowFollowUpMaxPerRun, WorkflowFollowUpMaxDepth:
		if n, err := strconv.Atoi(value); err != nil || n < 1 || strconv.Itoa(n) != value {
			return fmt.Errorf("workflow policy %s: %w", k, ErrInvalidWorkflowPolicyValue)
		}
		return nil
	}
	return ErrInvalidWorkflowPolicyKey
}

type WorkflowPolicyScope string

const (
	WorkflowPolicyScopeGeneral WorkflowPolicyScope = "general"
	WorkflowPolicyScopeProject WorkflowPolicyScope = "project"
)

var AllWorkflowPolicyScopes = []WorkflowPolicyScope{WorkflowPolicyScopeGeneral, WorkflowPolicyScopeProject}

func (s WorkflowPolicyScope) valid() bool {
	switch s {
	case WorkflowPolicyScopeGeneral, WorkflowPolicyScopeProject:
		return true
	default:
		return false
	}
}

type WorkflowPolicyOrigin string

const (
	WorkflowPolicyOriginProject WorkflowPolicyOrigin = "project"
	WorkflowPolicyOriginGeneral WorkflowPolicyOrigin = "general"
	WorkflowPolicyOriginDefault WorkflowPolicyOrigin = "default"
)

var AllWorkflowPolicyOrigins = []WorkflowPolicyOrigin{
	WorkflowPolicyOriginProject, WorkflowPolicyOriginGeneral, WorkflowPolicyOriginDefault,
}

func (o WorkflowPolicyOrigin) valid() bool {
	switch o {
	case WorkflowPolicyOriginProject, WorkflowPolicyOriginGeneral, WorkflowPolicyOriginDefault:
		return true
	default:
		return false
	}
}

func (o WorkflowPolicyOrigin) provenance() ProvenanceSource {
	switch o {
	case WorkflowPolicyOriginProject:
		return ProvenanceProject
	case WorkflowPolicyOriginGeneral:
		return ProvenanceGeneral
	case WorkflowPolicyOriginDefault:
		return ProvenancePreset
	}
	return ""
}

func validateWorkflowPolicyLayerChange(
	scope WorkflowPolicyScope, project *ProjectID, key WorkflowPolicyKey, value *string,
) error {
	if !scope.valid() {
		return ErrInvalidWorkflowPolicyScope
	}
	if (scope == WorkflowPolicyScopeProject) != (project != nil) || project != nil && *project == "" {
		return fmt.Errorf("workflow policy %s scope: %w", scope, ErrWorkflowPolicyProjectMismatch)
	}
	if !key.valid() {
		return ErrInvalidWorkflowPolicyKey
	}
	if value != nil {
		return key.ValidateValue(*value)
	}
	return nil
}

type WorkflowPolicyInput struct {
	Scope     WorkflowPolicyScope
	ProjectID *ProjectID
	Key       WorkflowPolicyKey
	Value     *string
	SetBy     string
}

type WorkflowPolicyRevision struct {
	Revision  int                 `json:"revision"`
	Scope     WorkflowPolicyScope `json:"scope"`
	ProjectID *ProjectID          `json:"project_id"`
	Key       WorkflowPolicyKey   `json:"key"`
	Value     *string             `json:"value"`
	SetBy     string              `json:"set_by"`
	SetAt     time.Time           `json:"set_at"`
}

func NewWorkflowPolicyRevision(in WorkflowPolicyInput, revision int, setAt time.Time) (WorkflowPolicyRevision, error) {
	r := WorkflowPolicyRevision{
		Revision: revision, Scope: in.Scope, ProjectID: clonePtr(in.ProjectID), Key: in.Key,
		Value: clonePtr(in.Value), SetBy: in.SetBy, SetAt: setAt.UTC(),
	}
	if err := r.Validate(); err != nil {
		return WorkflowPolicyRevision{}, err
	}
	return r, nil
}

func (r WorkflowPolicyRevision) Validate() error {
	if r.Revision < 1 {
		return fmt.Errorf("workflow policy revision %d: %w", r.Revision, ErrNonPositive)
	}
	if err := validateWorkflowPolicyLayerChange(r.Scope, r.ProjectID, r.Key, r.Value); err != nil {
		return fmt.Errorf("workflow policy revision %d: %w", r.Revision, err)
	}
	if r.SetBy == "" {
		return fmt.Errorf("workflow policy revision %d set_by: %w", r.Revision, ErrEmptyField)
	}
	if r.SetAt.IsZero() {
		return fmt.Errorf("workflow policy revision %d set_at: %w", r.Revision, ErrMissingTimestamp)
	}
	if r.SetAt.Location() != time.UTC {
		return fmt.Errorf("workflow policy revision %d set_at: %w", r.Revision, ErrTimestampNotUTC)
	}
	return nil
}

func (r WorkflowPolicyRevision) Digest() Digest {
	body, err := json.Marshal(r)
	if err != nil {
		panic(fmt.Sprintf("workflow policy revision digest: %v", err))
	}
	return Digest(contentaddr.Sum(body))
}

type WorkflowPolicySetting struct {
	Key      WorkflowPolicyKey
	Value    string
	Origin   WorkflowPolicyOrigin
	Revision *WorkflowPolicyRevision
}

type workflowPolicyLayer struct {
	scope   WorkflowPolicyScope
	project ProjectID
	key     WorkflowPolicyKey
}

func layerOf(scope WorkflowPolicyScope, project *ProjectID, key WorkflowPolicyKey) workflowPolicyLayer {
	layer := workflowPolicyLayer{scope: scope, key: key}
	if project != nil {
		layer.project = *project
	}
	return layer
}

type WorkflowPolicyLayers struct {
	revision int
	held     map[workflowPolicyLayer]WorkflowPolicyRevision
}

func NewWorkflowPolicyLayers(revisions []WorkflowPolicyRevision) (WorkflowPolicyLayers, error) {
	layers := WorkflowPolicyLayers{held: make(map[workflowPolicyLayer]WorkflowPolicyRevision)}
	for _, r := range revisions {
		if r.Revision <= layers.revision {
			return WorkflowPolicyLayers{}, fmt.Errorf("workflow policy revision %d after %d: %w",
				r.Revision, layers.revision, ErrKeysNotCanonical)
		}
		layers.revision = r.Revision
		layer := layerOf(r.Scope, r.ProjectID, r.Key)
		if r.Value == nil {
			delete(layers.held, layer)
		} else {
			layers.held[layer] = r
		}
	}
	return layers, nil
}

func (l WorkflowPolicyLayers) Revision() int { return l.revision }

func (l WorkflowPolicyLayers) Layer(
	scope WorkflowPolicyScope, project *ProjectID, key WorkflowPolicyKey,
) (WorkflowPolicyRevision, bool) {
	r, ok := l.held[layerOf(scope, project, key)]
	return r, ok
}

func (l WorkflowPolicyLayers) GeneralSetting(key WorkflowPolicyKey) WorkflowPolicySetting {
	if r, ok := l.Layer(WorkflowPolicyScopeGeneral, nil, key); ok {
		return WorkflowPolicySetting{Key: key, Value: *r.Value, Origin: WorkflowPolicyOriginGeneral, Revision: &r}
	}
	return WorkflowPolicySetting{Key: key, Value: key.Default(), Origin: WorkflowPolicyOriginDefault}
}

func (l WorkflowPolicyLayers) ProjectSetting(project ProjectID, key WorkflowPolicyKey) WorkflowPolicySetting {
	if r, ok := l.Layer(WorkflowPolicyScopeProject, &project, key); ok {
		return WorkflowPolicySetting{Key: key, Value: *r.Value, Origin: WorkflowPolicyOriginProject, Revision: &r}
	}
	return l.GeneralSetting(key)
}

func (l WorkflowPolicyLayers) PolicyKeys(project ProjectID) []PolicyKey {
	keys := make([]PolicyKey, 0, len(AllWorkflowPolicyKeys))
	for _, key := range AllWorkflowPolicyKeys {
		setting := l.ProjectSetting(project, key)
		var digest Digest
		if setting.Revision != nil {
			digest = setting.Revision.Digest()
		} else {
			digest = workflowPolicyDefaultDigest(key, setting.Value)
		}
		keys = append(keys, PolicyKey{
			Key: string(key), Value: setting.Value,
			Provenance: KeyProvenance{Source: setting.Origin.provenance(), Digest: digest},
		})
	}
	return keys
}

func (l WorkflowPolicyLayers) Overlay(project ProjectID, base []PolicyKey) []PolicyKey {
	return append(WithoutWorkflowPolicyKeys(base), l.PolicyKeys(project)...)
}

func WithoutWorkflowPolicyKeys(keys []PolicyKey) []PolicyKey {
	return slices.DeleteFunc(slices.Clone(keys), func(k PolicyKey) bool { return IsWorkflowPolicyKey(k.Key) })
}

func workflowPolicyDefaultDigest(key WorkflowPolicyKey, value string) Digest {
	body, err := json.Marshal(struct {
		Key   WorkflowPolicyKey `json:"key"`
		Value string            `json:"value"`
	}{key, value})
	if err != nil {
		panic(fmt.Sprintf("workflow policy default digest: %v", err))
	}
	return Digest(contentaddr.Sum(body))
}

type WorkflowPolicyChangeRequest struct {
	CommandIdentity
	Scope            WorkflowPolicyScope `json:"scope"`
	ProjectID        *ProjectID          `json:"project_id"`
	Key              WorkflowPolicyKey   `json:"key"`
	Value            *string             `json:"value"`
	ExpectedRevision *int                `json:"expected_revision"`
}

func (r WorkflowPolicyChangeRequest) Validate() error {
	if err := r.validate(); err != nil {
		return err
	}
	if err := validateWorkflowPolicyLayerChange(r.Scope, r.ProjectID, r.Key, r.Value); err != nil {
		return err
	}
	if r.ExpectedRevision != nil && *r.ExpectedRevision < 1 {
		return fmt.Errorf("workflow policy expected revision: %w", ErrNonPositive)
	}
	return nil
}

func (r WorkflowPolicyChangeRequest) Same(other WorkflowPolicyChangeRequest) bool {
	return r.CommandIdentity == other.CommandIdentity && r.Scope == other.Scope && r.Key == other.Key &&
		samePtr(r.ProjectID, other.ProjectID) && samePtr(r.Value, other.Value) &&
		samePtr(r.ExpectedRevision, other.ExpectedRevision)
}

type WorkflowPolicyChangeReceipt struct {
	WorkflowPolicyChangeRequest
	Recorded bool `json:"recorded"`
	Revision int  `json:"revision"`
}

func (r WorkflowPolicyChangeReceipt) Validate() error {
	if err := r.WorkflowPolicyChangeRequest.Validate(); err != nil {
		return fmt.Errorf("workflow policy change receipt: %w", err)
	}
	expected := 0
	if r.ExpectedRevision != nil {
		expected = *r.ExpectedRevision
	}
	if r.Recorded && r.Revision != expected+1 || !r.Recorded && r.Revision != expected {
		return fmt.Errorf("workflow policy change receipt %q revision %d after %d: %w",
			r.CommandID, r.Revision, expected, ErrParentKeyMismatch)
	}
	return nil
}
