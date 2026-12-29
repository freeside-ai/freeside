package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type TaskLineEncoding string

const (
	TaskLineEncodingV1 TaskLineEncoding = "freeside.task_line/v1"
	TaskLineEncodingV2 TaskLineEncoding = "freeside.task_line/v2"
)

var AllTaskLineEncodings = []TaskLineEncoding{TaskLineEncodingV1, TaskLineEncodingV2}

func (e TaskLineEncoding) valid() bool {
	switch e {
	case TaskLineEncodingV1, TaskLineEncodingV2:
		return true
	default:
		return false
	}
}

type TaskLineSelection struct {
	EnrollmentID ClientEnrollmentID `json:"enrollment_id"`
	ModelID      string             `json:"model_id"`
	Effort       string             `json:"effort"`
}

func (s TaskLineSelection) Validate() error {
	for _, field := range []struct{ name, value string }{
		{"enrollment_id", string(s.EnrollmentID)}, {"model_id", s.ModelID}, {"effort", s.Effort},
	} {
		if !ValidLaunchOptionValue(field.value) || field.value == "" {
			return fmt.Errorf("task line selection %s: %w", field.name, ErrInvalidTaskLineSelection)
		}
	}
	return nil
}

func (s TaskLineSelection) Text() string {
	return string(s.EnrollmentID) + "/" + s.ModelID + "/" + s.Effort
}

func (s TaskLineSelection) Names() AgentSelectionNames {
	return AgentSelectionNames{Enrollment: string(s.EnrollmentID), Model: s.ModelID, Effort: s.Effort}
}

type TaskLineSource string

const (
	TaskLineSourceSubmitTask         TaskLineSource = "submit_task"
	TaskLineSourceCLISubmit          TaskLineSource = "cli_submit"
	TaskLineSourceProposalStart      TaskLineSource = "proposal_start"
	TaskLineSourceRouter             TaskLineSource = "router"
	TaskLineSourceTriage             TaskLineSource = "triage"
	TaskLineSourceCLILineChange      TaskLineSource = "cli_line_change"
	TaskLineSourceClientLineChange   TaskLineSource = "client_line_change"
	TaskLineSourceAlternateAgentMove TaskLineSource = "alternate_agent_move"
)

var AllTaskLineSources = []TaskLineSource{
	TaskLineSourceSubmitTask, TaskLineSourceCLISubmit, TaskLineSourceProposalStart,
	TaskLineSourceRouter, TaskLineSourceCLILineChange, TaskLineSourceClientLineChange,
	TaskLineSourceTriage, TaskLineSourceAlternateAgentMove,
}

func (s TaskLineSource) valid() bool {
	switch s {
	case TaskLineSourceSubmitTask, TaskLineSourceCLISubmit, TaskLineSourceProposalStart,
		TaskLineSourceRouter, TaskLineSourceCLILineChange, TaskLineSourceClientLineChange,
		TaskLineSourceTriage, TaskLineSourceAlternateAgentMove:
		return true
	default:
		return false
	}
}

func (s TaskLineSource) CarriesProvenance() bool {
	return s == TaskLineSourceRouter || s == TaskLineSourceAlternateAgentMove
}

func (s TaskLineSource) IsLineChange() bool {
	return s == TaskLineSourceCLILineChange || s == TaskLineSourceClientLineChange
}

type TaskLineSelectionTier string

const (
	TaskLineSelectionDrainFirstAccount TaskLineSelectionTier = "drain_first_account"
	TaskLineSelectionSoonestReset      TaskLineSelectionTier = "soonest_reset"
	TaskLineSelectionPolicyOrder       TaskLineSelectionTier = "policy_order"
)

var AllTaskLineSelectionTiers = []TaskLineSelectionTier{
	TaskLineSelectionDrainFirstAccount, TaskLineSelectionSoonestReset, TaskLineSelectionPolicyOrder,
}

func (t TaskLineSelectionTier) valid() bool {
	switch t {
	case TaskLineSelectionDrainFirstAccount, TaskLineSelectionSoonestReset, TaskLineSelectionPolicyOrder:
		return true
	default:
		return false
	}
}

type TaskLineRankingReading struct {
	Pool       UsagePoolID `json:"pool"`
	Window     string      `json:"window"`
	ResetsAt   time.Time   `json:"resets_at"`
	ObservedAt time.Time   `json:"observed_at"`
}

type TaskLinePassedOverMark struct {
	Agent      string              `json:"agent,omitempty"`
	Enrollment ClientEnrollmentID  `json:"enrollment,omitempty"`
	Pool       UsagePoolID         `json:"pool"`
	Window     string              `json:"window"`
	Source     ExhaustedMarkSource `json:"source"`
	MarkedAt   time.Time           `json:"marked_at"`
	ResetsAt   *time.Time          `json:"resets_at"`
}

type TaskLineProvenance struct {
	PolicyRevision int                      `json:"policy_revision"`
	Tier           TaskLineSelectionTier    `json:"tier"`
	Pool           UsagePoolID              `json:"pool"`
	RankedBy       []TaskLineRankingReading `json:"ranked_by"`
	PassedOver     *TaskLinePassedOverMark  `json:"passed_over"`
}

type TaskLineProvenanceWire struct {
	PolicyRevision int                         `json:"policy_revision"`
	Tier           TaskLineSelectionTier       `json:"tier"`
	Pool           UsagePoolID                 `json:"pool"`
	RankedBy       []TaskLineRankingReading    `json:"ranked_by"`
	PassedOver     *TaskLinePassedOverMarkWire `json:"passed_over"`
}

type TaskLinePassedOverMarkWire struct {
	Agent      *string             `json:"agent"`
	Enrollment *ClientEnrollmentID `json:"enrollment"`
	Pool       UsagePoolID         `json:"pool"`
	Window     string              `json:"window"`
	Source     ExhaustedMarkSource `json:"source"`
	MarkedAt   time.Time           `json:"marked_at"`
	ResetsAt   *time.Time          `json:"resets_at"`
}

func (p *TaskLineProvenance) Wire() *TaskLineProvenanceWire {
	if p == nil {
		return nil
	}
	wire := &TaskLineProvenanceWire{
		PolicyRevision: p.PolicyRevision, Tier: p.Tier, Pool: p.Pool, RankedBy: p.RankedBy,
	}
	if mark := p.PassedOver; mark != nil {
		wire.PassedOver = &TaskLinePassedOverMarkWire{
			Pool: mark.Pool, Window: mark.Window, Source: mark.Source,
			MarkedAt: mark.MarkedAt, ResetsAt: mark.ResetsAt,
		}
		if mark.Agent != "" {
			agent := mark.Agent
			wire.PassedOver.Agent = &agent
		} else {
			enrollment := mark.Enrollment
			wire.PassedOver.Enrollment = &enrollment
		}
	}
	return wire
}

func (p TaskLineProvenance) validate() error {
	if p.PolicyRevision < 1 {
		return fmt.Errorf("policy_revision %d: %w", p.PolicyRevision, ErrNonPositive)
	}
	if !p.Tier.valid() {
		return fmt.Errorf("tier %q: %w", p.Tier, ErrInvalidTaskLineSelectionTier)
	}
	if err := validateProvenanceName("pool", string(p.Pool)); err != nil {
		return err
	}
	if p.RankedBy == nil {
		return fmt.Errorf("ranked_by is null: %w", ErrTaskLineProvenanceInconsistent)
	}
	for i, reading := range p.RankedBy {
		if err := reading.validate(); err != nil {
			return fmt.Errorf("ranked_by %d %w", i+1, err)
		}
		if i == 0 {
			continue
		}
		if slices.ContainsFunc(p.RankedBy[:i], func(r TaskLineRankingReading) bool { return r.Pool == reading.Pool }) {
			return fmt.Errorf("ranked_by %d repeats a pool: %w", i+1, ErrTaskLineProvenanceInconsistent)
		}
		if reading.ResetsAt.Before(p.RankedBy[i-1].ResetsAt) {
			return fmt.Errorf("ranked_by %d resets before %d: %w", i+1, i, ErrTaskLineProvenanceInconsistent)
		}
	}
	chosen := slices.IndexFunc(p.RankedBy, func(r TaskLineRankingReading) bool { return r.Pool == p.Pool })
	switch p.Tier {
	case TaskLineSelectionDrainFirstAccount:
		if p.PassedOver != nil {
			return fmt.Errorf("tier %s passed_over: %w", p.Tier, ErrTaskLineProvenanceInconsistent)
		}
	case TaskLineSelectionSoonestReset:
		if chosen < 0 {
			return fmt.Errorf("tier %s chose a pool ranked_by lacks: %w", p.Tier, ErrTaskLineProvenanceInconsistent)
		}
		if chosen > 0 && p.PassedOver == nil {
			return fmt.Errorf("tier %s passed over ranked pools with no mark: %w",
				p.Tier, ErrTaskLineProvenanceInconsistent)
		}
	case TaskLineSelectionPolicyOrder:
		if chosen >= 0 {
			return fmt.Errorf("tier %s chose a pool with a known reset: %w", p.Tier, ErrTaskLineProvenanceInconsistent)
		}
		if len(p.RankedBy) > 0 && p.PassedOver == nil {
			return fmt.Errorf("tier %s passed over ranked pools with no mark: %w",
				p.Tier, ErrTaskLineProvenanceInconsistent)
		}
	}
	if p.PassedOver != nil {
		if err := p.PassedOver.validate(); err != nil {
			return fmt.Errorf("passed_over %w", err)
		}
	}
	return nil
}

func (r TaskLineRankingReading) validate() error {
	if err := validateProvenanceName("pool", string(r.Pool)); err != nil {
		return err
	}
	if err := validateProvenanceName("window", r.Window); err != nil {
		return err
	}
	if err := validateProvenanceInstant("resets_at", r.ResetsAt); err != nil {
		return err
	}
	return validateProvenanceInstant("observed_at", r.ObservedAt)
}

func (m TaskLinePassedOverMark) validate() error {
	switch {
	case (m.Agent == "") == (m.Enrollment == ""):
		return fmt.Errorf("names neither or both of an agent and an enrollment: %w", ErrTaskLineProvenanceInconsistent)
	case m.Agent != "" && !validAgentName(m.Agent):
		return fmt.Errorf("agent %q: %w", m.Agent, ErrInvalidAgentName)
	case m.Enrollment != "" && !ValidLaunchOptionValue(string(m.Enrollment)):
		return fmt.Errorf("enrollment: %w", ErrInvalidTaskLineSelection)
	}
	if err := validateProvenanceName("pool", string(m.Pool)); err != nil {
		return err
	}
	if err := validateProvenanceName("window", m.Window); err != nil {
		return err
	}
	if !m.Source.valid() {
		return fmt.Errorf("source %q: %w", m.Source, ErrInvalidExhaustedMarkSource)
	}
	if err := validateProvenanceInstant("marked_at", m.MarkedAt); err != nil {
		return err
	}
	if m.ResetsAt != nil {
		return validateProvenanceInstant("resets_at", *m.ResetsAt)
	}
	return nil
}

func validateProvenanceName(field, name string) error {
	if name == "" {
		return fmt.Errorf("%s: %w", field, ErrEmptyField)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%s: %w", field, ErrTaskLineReadingNotUTF8)
	}
	return nil
}

func validateProvenanceInstant(field string, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("%s: %w", field, ErrMissingTimestamp)
	}
	if at.Location() != time.UTC {
		return fmt.Errorf("%s: %w", field, ErrTimestampNotUTC)
	}
	return nil
}

func (p *TaskLineProvenance) clone() *TaskLineProvenance {
	if p == nil {
		return nil
	}
	out := *p
	out.RankedBy = make([]TaskLineRankingReading, len(p.RankedBy))
	for i, reading := range p.RankedBy {
		reading.ResetsAt = reading.ResetsAt.UTC()
		reading.ObservedAt = reading.ObservedAt.UTC()
		out.RankedBy[i] = reading
	}
	if p.PassedOver != nil {
		mark := *p.PassedOver
		mark.MarkedAt = mark.MarkedAt.UTC()
		if mark.ResetsAt != nil {
			mark.ResetsAt = new(mark.ResetsAt.UTC())
		}
		out.PassedOver = &mark
	}
	return &out
}

var TaskLineRoles = []RoleName{RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer}

func (r RoleName) TaskLineEligible() bool {
	switch r {
	case RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer:
		return true
	case RoleShadowReviewer, RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor,
		RoleFindingClassifier, RoleFindingAdjudicator, RoleDriftAuditor,
		RoleAttentionDiscussion, RoleBriefer, RoleTriager, RoleAutomationAdvisor:
		return false
	}
	return false
}

type TaskLineChoice struct {
	Role      RoleName           `json:"role"`
	Agent     string             `json:"agent,omitempty"`
	Selection *TaskLineSelection `json:"selection,omitempty"`
}

func ValidateTaskLineChoices(choices []TaskLineChoice) error {
	seen := make(map[RoleName]bool, len(choices))
	for i, choice := range choices {
		if !choice.Role.TaskLineEligible() {
			return fmt.Errorf("task line %d role: %w", i+1, ErrTaskLineRoleIneligible)
		}
		if seen[choice.Role] {
			return fmt.Errorf("task line %d role %s: %w", i+1, choice.Role, ErrDuplicateTaskLineRole)
		}
		seen[choice.Role] = true
		if choice.Selection != nil {
			if choice.Agent != "" {
				return fmt.Errorf("task line %d (%s) names an agent and a selection: %w",
					i+1, choice.Role, ErrInvalidTaskLineSelection)
			}
			if err := choice.Selection.Validate(); err != nil {
				return fmt.Errorf("task line %d (%s): %w", i+1, choice.Role, err)
			}
		} else if !validAgentName(choice.Agent) {
			return fmt.Errorf("task line %d (%s) agent: %w", i+1, choice.Role, ErrInvalidAgentName)
		}
	}
	return nil
}

func CanonicalTaskLineChoices(choices []TaskLineChoice) ([]TaskLineChoice, error) {
	if err := ValidateTaskLineChoices(choices); err != nil {
		return nil, err
	}
	if len(choices) == 0 {
		return nil, nil
	}
	byRole := make(map[RoleName]TaskLineChoice, len(choices))
	for _, choice := range choices {
		choice.Selection = clonePtr(choice.Selection)
		byRole[choice.Role] = choice
	}
	canonical := make([]TaskLineChoice, 0, len(choices))
	for _, role := range TaskLineRoles {
		if choice, ok := byRole[role]; ok {
			canonical = append(canonical, choice)
		}
	}
	return canonical, nil
}

func ValidateRecordedTaskLines(lines []TaskLineChoice) error {
	if lines == nil {
		return nil
	}
	canonical, err := CanonicalTaskLineChoices(lines)
	if err != nil {
		return err
	}
	if len(lines) == 0 || !slices.EqualFunc(lines, canonical, TaskLineChoice.Same) {
		return ErrTaskLinesNotCanonical
	}
	return nil
}

func (c TaskLineChoice) Same(other TaskLineChoice) bool {
	if (c.Selection == nil) != (other.Selection == nil) {
		return false
	}
	return c.Role == other.Role && c.Agent == other.Agent && (c.Selection == nil || *c.Selection == *other.Selection)
}

func (l TaskLine) Choice() TaskLineChoice {
	return TaskLineChoice{Role: l.Role, Agent: l.Agent, Selection: l.Selection}
}

type TaskLineInput struct {
	TaskID     TaskID
	Role       RoleName
	Agent      string
	Selection  *TaskLineSelection
	Source     TaskLineSource
	SetBy      string
	Provenance *TaskLineProvenance
	Cleared    bool
}

type TaskLine struct {
	ID            Digest
	Encoding      TaskLineEncoding
	TaskID        TaskID
	Role          RoleName
	Agent         string
	Selection     *TaskLineSelection
	Version       int
	PredecessorID *Digest
	Source        TaskLineSource
	SetBy         string
	SetAt         time.Time
	Provenance    *TaskLineProvenance
	Cleared       bool
}

func NewTaskLine(in TaskLineInput, version int, predecessor *Digest, setAt time.Time) (TaskLine, error) {
	encoding := TaskLineEncodingV2
	if in.Agent != "" {
		encoding = TaskLineEncodingV1
	}
	line := TaskLine{
		Encoding:      encoding,
		TaskID:        in.TaskID,
		Role:          in.Role,
		Agent:         in.Agent,
		Selection:     clonePtr(in.Selection),
		Version:       version,
		PredecessorID: clonePtr(predecessor),
		Source:        in.Source,
		SetBy:         in.SetBy,
		SetAt:         setAt.UTC(),
		Provenance:    in.Provenance.clone(),
		Cleared:       in.Cleared,
	}
	id, err := line.ComputeID()
	if err != nil {
		return TaskLine{}, err
	}
	line.ID = id
	if err := line.Validate(); err != nil {
		return TaskLine{}, err
	}
	return line, nil
}

type canonicalTaskLineV1 struct {
	Version       TaskLineEncoding    `json:"version"`
	TaskID        TaskID              `json:"task_id"`
	Role          RoleName            `json:"role"`
	Agent         string              `json:"agent"`
	LineVersion   int                 `json:"line_version"`
	PredecessorID *Digest             `json:"predecessor_id"`
	Source        TaskLineSource      `json:"source"`
	SetBy         string              `json:"set_by"`
	SetAt         time.Time           `json:"set_at"`
	Provenance    *TaskLineProvenance `json:"provenance,omitempty"`
	Cleared       bool                `json:"cleared,omitempty"`
}

type canonicalTaskLineV2 struct {
	Version       TaskLineEncoding    `json:"version"`
	TaskID        TaskID              `json:"task_id"`
	Role          RoleName            `json:"role"`
	Selection     *TaskLineSelection  `json:"selection"`
	LineVersion   int                 `json:"line_version"`
	PredecessorID *Digest             `json:"predecessor_id"`
	Source        TaskLineSource      `json:"source"`
	SetBy         string              `json:"set_by"`
	SetAt         time.Time           `json:"set_at"`
	Provenance    *TaskLineProvenance `json:"provenance"`
	Cleared       bool                `json:"cleared"`
}

func (l TaskLine) ComputeID() (Digest, error) {
	var canonical any
	switch l.Encoding {
	case TaskLineEncodingV1:
		canonical = canonicalTaskLineV1{
			Version: l.Encoding, TaskID: l.TaskID, Role: l.Role, Agent: l.Agent,
			LineVersion: l.Version, PredecessorID: l.PredecessorID, Source: l.Source,
			SetBy: l.SetBy, SetAt: l.SetAt, Provenance: l.Provenance, Cleared: l.Cleared,
		}
	case TaskLineEncodingV2:
		canonical = canonicalTaskLineV2{
			Version: l.Encoding, TaskID: l.TaskID, Role: l.Role, Selection: l.Selection,
			LineVersion: l.Version, PredecessorID: l.PredecessorID, Source: l.Source,
			SetBy: l.SetBy, SetAt: l.SetAt, Provenance: l.Provenance, Cleared: l.Cleared,
		}
	default:
		return "", fmt.Errorf("task line id: encoding %q: %w", l.Encoding, ErrInvalidTaskLineEncoding)
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("task line id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (l TaskLine) Validate() error {
	if l.TaskID == "" {
		return fmt.Errorf("task line task_id: %w", ErrEmptyID)
	}
	if !l.Role.TaskLineEligible() {
		return fmt.Errorf("task line %s role %q: %w", l.TaskID, l.Role, ErrTaskLineRoleIneligible)
	}
	if !l.Encoding.valid() {
		return fmt.Errorf("task line %s %s encoding %q: %w", l.TaskID, l.Role, l.Encoding, ErrInvalidTaskLineEncoding)
	}
	if (l.Encoding == TaskLineEncodingV1 && l.Selection != nil) || (l.Encoding == TaskLineEncodingV2 && l.Agent != "") {
		return fmt.Errorf("task line %s %s %s: %w", l.TaskID, l.Role, l.Encoding, ErrInvalidTaskLineEncoding)
	}
	switch {
	case l.Cleared:
		if l.Agent != "" || l.Selection != nil || !l.Source.IsLineChange() || l.Version == 1 {
			return fmt.Errorf("task line %s %s version %d clear: %w", l.TaskID, l.Role, l.Version, ErrTaskLineInconsistent)
		}
	case l.Encoding == TaskLineEncodingV2:
		if l.Selection == nil {
			return fmt.Errorf("task line %s %s selects nothing: %w", l.TaskID, l.Role, ErrInvalidTaskLineSelection)
		}
		if err := l.Selection.Validate(); err != nil {
			return fmt.Errorf("task line %s %s: %w", l.TaskID, l.Role, err)
		}
	case !validAgentName(l.Agent):
		return fmt.Errorf("task line %s %s agent %q: %w", l.TaskID, l.Role, l.Agent, ErrInvalidAgentName)
	}
	if l.Version < 1 {
		return fmt.Errorf("task line %s %s version %d: %w", l.TaskID, l.Role, l.Version, ErrNonPositive)
	}
	if (l.Version == 1) != (l.PredecessorID == nil) {
		return fmt.Errorf("task line %s %s version %d predecessor: %w",
			l.TaskID, l.Role, l.Version, ErrTaskLineInconsistent)
	}
	if l.PredecessorID != nil && !contentaddr.Valid(string(*l.PredecessorID)) {
		return fmt.Errorf("task line %s %s predecessor_id %q: %w",
			l.TaskID, l.Role, *l.PredecessorID, ErrInvalidDigest)
	}
	if !l.Source.valid() {
		return fmt.Errorf("task line %s %s source %q: %w", l.TaskID, l.Role, l.Source, ErrInvalidTaskLineSource)
	}
	if l.SetBy == "" {
		return fmt.Errorf("task line %s %s set_by: %w", l.TaskID, l.Role, ErrEmptyField)
	}
	if (l.Provenance != nil) != l.Source.CarriesProvenance() {
		return fmt.Errorf("task line %s %s source %s provenance: %w",
			l.TaskID, l.Role, l.Source, ErrTaskLineProvenanceInconsistent)
	}
	if l.Provenance != nil {
		if err := l.Provenance.validate(); err != nil {
			return fmt.Errorf("task line %s %s provenance %w", l.TaskID, l.Role, err)
		}
	}
	if l.SetAt.IsZero() {
		return fmt.Errorf("task line %s %s set_at: %w", l.TaskID, l.Role, ErrMissingTimestamp)
	}
	if l.SetAt.Location() != time.UTC {
		return fmt.Errorf("task line %s %s set_at: %w", l.TaskID, l.Role, ErrTimestampNotUTC)
	}
	if l.ID == "" {
		return fmt.Errorf("task line %s %s id: %w", l.TaskID, l.Role, ErrEmptyID)
	}
	computed, err := l.ComputeID()
	if err != nil {
		return err
	}
	if l.ID != computed {
		return fmt.Errorf("task line %s, content resolves to %s: %w", l.ID, computed, ErrTaskLineInconsistent)
	}
	return nil
}

type taskLineV1JSON struct {
	ID            Digest              `json:"id"`
	TaskID        TaskID              `json:"task_id"`
	Role          RoleName            `json:"role"`
	Agent         string              `json:"agent"`
	Version       int                 `json:"version"`
	PredecessorID *Digest             `json:"predecessor_id"`
	Source        TaskLineSource      `json:"source"`
	SetBy         string              `json:"set_by"`
	SetAt         time.Time           `json:"set_at"`
	Provenance    *TaskLineProvenance `json:"provenance"`
	Cleared       bool                `json:"cleared,omitempty"`
}

type taskLineV2JSON struct {
	ID            Digest              `json:"id"`
	Encoding      TaskLineEncoding    `json:"encoding"`
	TaskID        TaskID              `json:"task_id"`
	Role          RoleName            `json:"role"`
	Selection     *TaskLineSelection  `json:"selection"`
	Version       int                 `json:"version"`
	PredecessorID *Digest             `json:"predecessor_id"`
	Source        TaskLineSource      `json:"source"`
	SetBy         string              `json:"set_by"`
	SetAt         time.Time           `json:"set_at"`
	Provenance    *TaskLineProvenance `json:"provenance"`
	Cleared       bool                `json:"cleared,omitempty"`
}

func (l TaskLine) MarshalJSON() ([]byte, error) {
	switch l.Encoding {
	case TaskLineEncodingV1:
		return json.Marshal(taskLineV1JSON{
			ID: l.ID, TaskID: l.TaskID, Role: l.Role, Agent: l.Agent, Version: l.Version,
			PredecessorID: l.PredecessorID, Source: l.Source, SetBy: l.SetBy, SetAt: l.SetAt,
			Provenance: l.Provenance, Cleared: l.Cleared,
		})
	case TaskLineEncodingV2:
		return json.Marshal(taskLineV2JSON{
			ID: l.ID, Encoding: l.Encoding, TaskID: l.TaskID, Role: l.Role, Selection: l.Selection,
			Version: l.Version, PredecessorID: l.PredecessorID, Source: l.Source, SetBy: l.SetBy,
			SetAt: l.SetAt, Provenance: l.Provenance, Cleared: l.Cleared,
		})
	}
	return nil, fmt.Errorf("task line %s encoding %q: %w", l.ID, l.Encoding, ErrInvalidTaskLineEncoding)
}

func (l *TaskLine) UnmarshalJSON(data []byte) error {
	var probe struct {
		Encoding *TaskLineEncoding `json:"encoding"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Encoding == nil {
		var v1 taskLineV1JSON
		if err := json.Unmarshal(data, &v1); err != nil {
			return err
		}
		*l = TaskLine{
			ID: v1.ID, Encoding: TaskLineEncodingV1, TaskID: v1.TaskID, Role: v1.Role, Agent: v1.Agent,
			Version: v1.Version, PredecessorID: v1.PredecessorID, Source: v1.Source, SetBy: v1.SetBy,
			SetAt: v1.SetAt, Provenance: v1.Provenance, Cleared: v1.Cleared,
		}
		return nil
	}
	if *probe.Encoding != TaskLineEncodingV2 {
		return fmt.Errorf("task line encoding %q: %w", *probe.Encoding, ErrInvalidTaskLineEncoding)
	}
	var v2 taskLineV2JSON
	if err := json.Unmarshal(data, &v2); err != nil {
		return err
	}
	*l = TaskLine{
		ID: v2.ID, Encoding: v2.Encoding, TaskID: v2.TaskID, Role: v2.Role, Selection: v2.Selection,
		Version: v2.Version, PredecessorID: v2.PredecessorID, Source: v2.Source, SetBy: v2.SetBy,
		SetAt: v2.SetAt, Provenance: v2.Provenance, Cleared: v2.Cleared,
	}
	return nil
}
