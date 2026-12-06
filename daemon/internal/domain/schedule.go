package domain

import (
	"fmt"
	"time"
)

type ScheduleKind string

const (
	SchedulePRChecksDeadline    ScheduleKind = "pr_checks_deadline"
	ScheduleReviewWaitThreshold ScheduleKind = "review_wait_threshold"
	ScheduleInstallationPoll    ScheduleKind = "installation_poll"
	ScheduleDoctor              ScheduleKind = "doctor"
	ScheduleJanitor             ScheduleKind = "janitor"
	ScheduleImageUpkeep         ScheduleKind = "image_upkeep"
	ScheduleAgentBaseBump       ScheduleKind = "agent_base_bump"
)

var AllScheduleKinds = []ScheduleKind{
	SchedulePRChecksDeadline,
	ScheduleReviewWaitThreshold,
	ScheduleInstallationPoll,
	ScheduleDoctor,
	ScheduleJanitor,
	ScheduleImageUpkeep,
	ScheduleAgentBaseBump,
}

func (k ScheduleKind) valid() bool {
	switch k {
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold,
		ScheduleInstallationPoll,
		ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		return true
	default:
		return false
	}
}

func (k ScheduleKind) TrustedConfigJob() bool {
	switch k {
	case ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		return true
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold,
		ScheduleInstallationPoll:
		return false
	}
	return false
}

func (k ScheduleKind) OneShot() bool {
	switch k {
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold:
		return true
	case ScheduleInstallationPoll,
		ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		return false
	}
	return false
}

func (k ScheduleKind) EligibleIn(mode OperatingMode) bool {
	if !mode.valid() {
		return false
	}
	switch k {
	case ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		return true
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold,
		ScheduleInstallationPoll:
		return true
	}
	return false
}

func (k ScheduleKind) subjectType() ScheduleSubjectType {
	switch k {
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold:
		return ScheduleSubjectAttentionItem
	case ScheduleInstallationPoll:
		return ScheduleSubjectInstallationIntent
	case ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		return ScheduleSubjectTrustedConfig
	}
	return ""
}

type ScheduleStatus string

const (
	ScheduleArmed    ScheduleStatus = "armed"
	ScheduleFired    ScheduleStatus = "fired"
	ScheduleResolved ScheduleStatus = "resolved"
	ScheduleExpired  ScheduleStatus = "expired"
)

var AllScheduleStatuses = []ScheduleStatus{
	ScheduleArmed, ScheduleFired, ScheduleResolved, ScheduleExpired,
}

func (s ScheduleStatus) valid() bool {
	switch s {
	case ScheduleArmed, ScheduleFired, ScheduleResolved, ScheduleExpired:
		return true
	default:
		return false
	}
}

func (s ScheduleStatus) Terminal() bool {
	switch s {
	case ScheduleFired, ScheduleResolved, ScheduleExpired:
		return true
	case ScheduleArmed:
		return false
	}
	return false
}

type ScheduleResolutionReason string

const (
	ResolutionDeadlineElapsed    ScheduleResolutionReason = "deadline_elapsed"
	ResolutionConditionSatisfied ScheduleResolutionReason = "condition_satisfied"
	ResolutionSubjectConcluded   ScheduleResolutionReason = "subject_concluded"
	ResolutionIntentExpired      ScheduleResolutionReason = "intent_expired"
)

var AllScheduleResolutionReasons = []ScheduleResolutionReason{
	ResolutionDeadlineElapsed,
	ResolutionConditionSatisfied,
	ResolutionSubjectConcluded,
	ResolutionIntentExpired,
}

func (r ScheduleResolutionReason) valid() bool {
	switch r {
	case ResolutionDeadlineElapsed, ResolutionConditionSatisfied,
		ResolutionSubjectConcluded, ResolutionIntentExpired:
		return true
	default:
		return false
	}
}

func (r ScheduleResolutionReason) allowedFor(status ScheduleStatus) bool {
	switch status {
	case ScheduleFired:
		return r == ResolutionDeadlineElapsed
	case ScheduleResolved:
		return r == ResolutionConditionSatisfied || r == ResolutionSubjectConcluded
	case ScheduleExpired:
		return r == ResolutionIntentExpired
	case ScheduleArmed:
		return false
	}
	return false
}

type ScheduleResolution struct {
	Reason     ScheduleResolutionReason `json:"reason"`
	RecordedAt time.Time                `json:"recorded_at"`
}

type ScheduleSubjectType string

const (
	ScheduleSubjectAttentionItem      ScheduleSubjectType = "attention_item"
	ScheduleSubjectInstallationIntent ScheduleSubjectType = "installation_intent"
	ScheduleSubjectTrustedConfig      ScheduleSubjectType = "trusted_config"
)

var AllScheduleSubjectTypes = []ScheduleSubjectType{
	ScheduleSubjectAttentionItem,
	ScheduleSubjectInstallationIntent,
	ScheduleSubjectTrustedConfig,
}

func (t ScheduleSubjectType) valid() bool {
	switch t {
	case ScheduleSubjectAttentionItem, ScheduleSubjectInstallationIntent,
		ScheduleSubjectTrustedConfig:
		return true
	default:
		return false
	}
}

type ScheduleSubject struct {
	Type                  ScheduleSubjectType `json:"type"`
	ItemID                *ItemID             `json:"item_id"`
	ItemVersion           *int                `json:"item_version"`
	RegistrationID        *int64              `json:"registration_id"`
	ActiveEpoch           *int64              `json:"active_epoch"`
	DurableIntentRevision *int64              `json:"durable_intent_revision"`
}

func (s ScheduleSubject) Validate() error {
	requireDetail := func(name string, present, want bool) error {
		if present == want {
			return nil
		}
		if want {
			return fmt.Errorf("schedule subject %s requires %s: %w", s.Type, name, ErrScheduleDetailMismatch)
		}
		return fmt.Errorf("schedule subject %s carries %s: %w", s.Type, name, ErrScheduleDetailMismatch)
	}
	check := func(wantItem, wantIntent bool) error {
		if err := requireDetail("item_id", s.ItemID != nil, wantItem); err != nil {
			return err
		}
		if err := requireDetail("item_version", s.ItemVersion != nil, wantItem); err != nil {
			return err
		}
		if err := requireDetail("registration_id", s.RegistrationID != nil, wantIntent); err != nil {
			return err
		}
		if err := requireDetail("active_epoch", s.ActiveEpoch != nil, wantIntent); err != nil {
			return err
		}
		return requireDetail("durable_intent_revision", s.DurableIntentRevision != nil, wantIntent)
	}
	switch s.Type {
	case ScheduleSubjectAttentionItem:
		if err := check(true, false); err != nil {
			return err
		}
		if *s.ItemID == "" {
			return fmt.Errorf("schedule subject item_id: %w", ErrEmptyID)
		}
		if *s.ItemVersion < 1 {
			return fmt.Errorf("schedule subject item_version %d: %w", *s.ItemVersion, ErrNonPositive)
		}
		return nil
	case ScheduleSubjectInstallationIntent:
		if err := check(false, true); err != nil {
			return err
		}
		for name, v := range map[string]int64{
			"registration_id":         *s.RegistrationID,
			"active_epoch":            *s.ActiveEpoch,
			"durable_intent_revision": *s.DurableIntentRevision,
		} {
			if v <= 0 {
				return fmt.Errorf("schedule subject %s %d: %w", name, v, ErrNonPositive)
			}
		}
		return nil
	case ScheduleSubjectTrustedConfig:
		return check(false, false)
	}
	return fmt.Errorf("schedule subject type %q: %w", s.Type, ErrInvalidScheduleSubjectType)
}

type Schedule struct {
	ID              ScheduleID          `json:"id"`
	ProjectID       ProjectID           `json:"project_id"`
	Kind            ScheduleKind        `json:"kind"`
	Subject         ScheduleSubject     `json:"subject"`
	RunID           *RunID              `json:"run_id"`
	PolicyDigest    *Digest             `json:"policy_digest"`
	Generation      int64               `json:"generation"`
	CreatedAt       time.Time           `json:"created_at"`
	FireAt          *time.Time          `json:"fire_at"`
	IntervalSeconds *int64              `json:"interval_seconds"`
	ExpiresAt       *time.Time          `json:"expires_at"`
	Status          ScheduleStatus      `json:"status"`
	Resolution      *ScheduleResolution `json:"resolution"`
}

type ScheduleInput struct {
	ID              ScheduleID
	ProjectID       ProjectID
	Kind            ScheduleKind
	Subject         ScheduleSubject
	RunID           *RunID
	PolicyDigest    *Digest
	CreatedAt       time.Time
	FireAt          *time.Time
	IntervalSeconds *int64
	ExpiresAt       *time.Time
}

func NewSchedule(in ScheduleInput) (Schedule, error) {
	s := Schedule{
		ID:              in.ID,
		ProjectID:       in.ProjectID,
		Kind:            in.Kind,
		Subject:         cloneSubject(in.Subject),
		RunID:           clonePtr(in.RunID),
		PolicyDigest:    clonePtr(in.PolicyDigest),
		Generation:      1,
		CreatedAt:       in.CreatedAt.UTC(),
		FireAt:          cloneUTC(in.FireAt),
		IntervalSeconds: clonePtr(in.IntervalSeconds),
		ExpiresAt:       cloneUTC(in.ExpiresAt),
		Status:          ScheduleArmed,
	}
	if err := s.Validate(); err != nil {
		return Schedule{}, err
	}
	return s, nil
}

func (s Schedule) Concluded(
	status ScheduleStatus, reason ScheduleResolutionReason, recordedAt time.Time,
) (Schedule, error) {
	if s.Status.Terminal() {
		return Schedule{}, fmt.Errorf("schedule %s is already terminal: %w", s.ID, ErrImmutableTransition)
	}
	out := s
	out.Status = status
	out.Resolution = &ScheduleResolution{Reason: reason, RecordedAt: recordedAt.UTC()}
	if err := out.Validate(); err != nil {
		return Schedule{}, err
	}
	return out, nil
}

func (s Schedule) ReArmed(
	subject ScheduleSubject, fireAt *time.Time, armedAt time.Time,
) (Schedule, error) {
	out := s
	out.Generation = s.Generation + 1
	out.Subject = cloneSubject(subject)
	out.FireAt = cloneUTC(fireAt)
	out.CreatedAt = armedAt.UTC()
	out.Status = ScheduleArmed
	out.Resolution = nil
	if err := out.Validate(); err != nil {
		return Schedule{}, err
	}
	return out, nil
}

func (s Schedule) Validate() error {
	if s.ID == "" {
		return fmt.Errorf("schedule id: %w", ErrEmptyID)
	}
	if s.ProjectID == "" {
		return fmt.Errorf("schedule %s project_id: %w", s.ID, ErrEmptyID)
	}
	if !s.Kind.valid() {
		return fmt.Errorf("schedule %s kind %q: %w", s.ID, s.Kind, ErrInvalidScheduleKind)
	}
	if err := s.Subject.Validate(); err != nil {
		return fmt.Errorf("schedule %s: %w", s.ID, err)
	}
	if s.Subject.Type != s.Kind.subjectType() {
		return fmt.Errorf("schedule %s kind %s binds subject %s, want %s: %w",
			s.ID, s.Kind, s.Subject.Type, s.Kind.subjectType(), ErrScheduleDetailMismatch)
	}
	requiresPolicy := false
	switch s.Kind {
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold:
		requiresPolicy = true
	case ScheduleInstallationPoll, ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		requiresPolicy = false
	}
	if err := requireOptionalBinding("run_id", s.RunID != nil, requiresPolicy); err != nil {
		return fmt.Errorf("schedule %s kind %s: %w", s.ID, s.Kind, err)
	}
	if err := requireOptionalBinding("policy_digest", s.PolicyDigest != nil, requiresPolicy); err != nil {
		return fmt.Errorf("schedule %s kind %s: %w", s.ID, s.Kind, err)
	}
	if s.RunID != nil && *s.RunID == "" {
		return fmt.Errorf("schedule %s run_id: %w", s.ID, ErrEmptyID)
	}
	if s.PolicyDigest != nil && *s.PolicyDigest == "" {
		return fmt.Errorf("schedule %s policy_digest: %w", s.ID, ErrEmptyField)
	}
	if s.Generation < 1 {
		return fmt.Errorf("schedule %s generation %d: %w", s.ID, s.Generation, ErrNonPositive)
	}
	if !s.Status.valid() {
		return fmt.Errorf("schedule %s status %q: %w", s.ID, s.Status, ErrInvalidScheduleStatus)
	}
	for name, ts := range map[string]*time.Time{
		"created_at": &s.CreatedAt, "fire_at": s.FireAt, "expires_at": s.ExpiresAt,
	} {
		if ts == nil {
			continue
		}
		if ts.IsZero() {
			return fmt.Errorf("schedule %s %s: %w", s.ID, name, ErrMissingTimestamp)
		}
		if ts.Location() != time.UTC {
			return fmt.Errorf("schedule %s %s: %w", s.ID, name, ErrTimestampNotUTC)
		}
	}
	requireDetail := func(name string, present, want bool) error {
		if present == want {
			return nil
		}
		if want {
			return fmt.Errorf("schedule %s kind %s requires %s: %w", s.ID, s.Kind, name, ErrScheduleDetailMismatch)
		}
		return fmt.Errorf("schedule %s kind %s carries %s: %w", s.ID, s.Kind, name, ErrScheduleDetailMismatch)
	}
	if err := requireDetail("fire_at", s.FireAt != nil, s.Kind.OneShot()); err != nil {
		return err
	}
	if err := requireDetail("interval_seconds", s.IntervalSeconds != nil, !s.Kind.OneShot()); err != nil {
		return err
	}
	if s.IntervalSeconds != nil && *s.IntervalSeconds <= 0 {
		return fmt.Errorf("schedule %s interval_seconds %d: %w", s.ID, *s.IntervalSeconds, ErrNonPositive)
	}
	switch s.Kind {
	case ScheduleInstallationPoll:
		if s.ExpiresAt == nil {
			return fmt.Errorf("schedule %s kind %s requires expires_at: %w", s.ID, s.Kind, ErrScheduleDetailMismatch)
		}
	case SchedulePRChecksDeadline, ScheduleReviewWaitThreshold:
		if s.ExpiresAt != nil {
			return fmt.Errorf("schedule %s one-shot kind %s carries expires_at: %w",
				s.ID, s.Kind, ErrScheduleDetailMismatch)
		}
	case ScheduleDoctor, ScheduleJanitor, ScheduleImageUpkeep, ScheduleAgentBaseBump:
		if s.ExpiresAt != nil {
			return fmt.Errorf("schedule %s permanent trusted-config job carries expires_at: %w",
				s.ID, ErrScheduleDetailMismatch)
		}
	}
	if s.Status.Terminal() != (s.Resolution != nil) {
		return fmt.Errorf("schedule %s status %s resolution presence: %w",
			s.ID, s.Status, ErrScheduleDetailMismatch)
	}
	if s.Resolution != nil {
		if !s.Resolution.Reason.valid() {
			return fmt.Errorf("schedule %s resolution reason %q: %w",
				s.ID, s.Resolution.Reason, ErrInvalidScheduleResolution)
		}
		if !s.Resolution.Reason.allowedFor(s.Status) {
			return fmt.Errorf("schedule %s status %s cannot carry reason %s: %w",
				s.ID, s.Status, s.Resolution.Reason, ErrInvalidScheduleResolution)
		}
		if s.Resolution.RecordedAt.IsZero() {
			return fmt.Errorf("schedule %s resolution recorded_at: %w", s.ID, ErrMissingTimestamp)
		}
		if s.Resolution.RecordedAt.Location() != time.UTC {
			return fmt.Errorf("schedule %s resolution recorded_at: %w", s.ID, ErrTimestampNotUTC)
		}
	}
	if s.Status == ScheduleFired && !s.Kind.OneShot() {
		return fmt.Errorf("schedule %s recurring kind %s cannot terminate fired: %w",
			s.ID, s.Kind, ErrInvalidScheduleStatus)
	}
	if s.Status == ScheduleExpired && s.Kind.OneShot() {
		return fmt.Errorf("schedule %s one-shot kind %s cannot terminate expired: %w",
			s.ID, s.Kind, ErrInvalidScheduleStatus)
	}
	if s.Status.Terminal() && s.Kind.TrustedConfigJob() {
		return fmt.Errorf("schedule %s permanent trusted-config job cannot terminate: %w",
			s.ID, ErrInvalidScheduleStatus)
	}
	return nil
}

func ValidateScheduleTransition(old, new Schedule) error {
	if old.ID != new.ID || old.Kind != new.Kind || old.ProjectID != new.ProjectID ||
		old.Subject.Type != new.Subject.Type || !ptrEqual(old.RunID, new.RunID) ||
		!ptrEqual(old.PolicyDigest, new.PolicyDigest) {
		return fmt.Errorf("schedule %s identity would change: %w", old.ID, ErrImmutableTransition)
	}
	switch new.Generation {
	case old.Generation:
		if schedulesEqual(old, new) {
			return nil
		}
		if old.Status.Terminal() {
			return fmt.Errorf("schedule %s generation %d is terminal: %w",
				old.ID, old.Generation, ErrImmutableTransition)
		}
		if !new.Status.Terminal() {
			return fmt.Errorf("schedule %s same-generation update must conclude it: %w",
				old.ID, ErrStaleTransition)
		}
		armed := new
		armed.Status = old.Status
		armed.Resolution = old.Resolution
		if !schedulesEqual(old, armed) {
			return fmt.Errorf("schedule %s conclusion would rewrite armed fields: %w",
				old.ID, ErrImmutableTransition)
		}
		return nil
	case old.Generation + 1:
		if new.Status != ScheduleArmed {
			return fmt.Errorf("schedule %s re-arm must be armed: %w", old.ID, ErrStaleTransition)
		}
		return nil
	default:
		return fmt.Errorf("schedule %s generation %d -> %d: %w",
			old.ID, old.Generation, new.Generation, ErrStaleTransition)
	}
}

func schedulesEqual(a, b Schedule) bool {
	return a.ID == b.ID && a.ProjectID == b.ProjectID && a.Kind == b.Kind &&
		subjectsEqual(a.Subject, b.Subject) && ptrEqual(a.RunID, b.RunID) &&
		ptrEqual(a.PolicyDigest, b.PolicyDigest) && a.Generation == b.Generation &&
		a.CreatedAt.Equal(b.CreatedAt) &&
		timePtrEqual(a.FireAt, b.FireAt) &&
		int64PtrEqual(a.IntervalSeconds, b.IntervalSeconds) &&
		timePtrEqual(a.ExpiresAt, b.ExpiresAt) &&
		a.Status == b.Status && resolutionEqual(a.Resolution, b.Resolution)
}

func subjectsEqual(a, b ScheduleSubject) bool {
	return a.Type == b.Type &&
		ptrEqual(a.ItemID, b.ItemID) && ptrEqual(a.ItemVersion, b.ItemVersion) &&
		ptrEqual(a.RegistrationID, b.RegistrationID) &&
		ptrEqual(a.ActiveEpoch, b.ActiveEpoch) &&
		ptrEqual(a.DurableIntentRevision, b.DurableIntentRevision)
}

func ptrEqual[T comparable](a, b *T) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || *a == *b
}

func int64PtrEqual(a, b *int64) bool { return ptrEqual(a, b) }

func timePtrEqual(a, b *time.Time) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || a.Equal(*b)
}

func resolutionEqual(a, b *ScheduleResolution) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || (a.Reason == b.Reason && a.RecordedAt.Equal(b.RecordedAt))
}

func cloneSubject(s ScheduleSubject) ScheduleSubject {
	s.ItemID = clonePtr(s.ItemID)
	s.ItemVersion = clonePtr(s.ItemVersion)
	s.RegistrationID = clonePtr(s.RegistrationID)
	s.ActiveEpoch = clonePtr(s.ActiveEpoch)
	s.DurableIntentRevision = clonePtr(s.DurableIntentRevision)
	return s
}

func requireOptionalBinding(name string, present, want bool) error {
	if present == want {
		return nil
	}
	if want {
		return fmt.Errorf("requires %s: %w", name, ErrScheduleDetailMismatch)
	}
	return fmt.Errorf("carries %s: %w", name, ErrScheduleDetailMismatch)
}

func cloneUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

type ScheduleFireGap struct {
	MissedOccurrences int64     `json:"missed_occurrences"`
	EarliestMissedAt  time.Time `json:"earliest_missed_at"`
}

func (g ScheduleFireGap) Validate() error {
	if g.MissedOccurrences < 1 {
		return fmt.Errorf("schedule fire gap missed_occurrences %d: %w",
			g.MissedOccurrences, ErrNonPositive)
	}
	if g.EarliestMissedAt.IsZero() {
		return fmt.Errorf("schedule fire gap earliest_missed_at: %w", ErrMissingTimestamp)
	}
	if g.EarliestMissedAt.Location() != time.UTC {
		return fmt.Errorf("schedule fire gap earliest_missed_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type ScheduleOccurrenceStatus string

const (
	OccurrencePending  ScheduleOccurrenceStatus = "pending"
	OccurrenceConsumed ScheduleOccurrenceStatus = "consumed"
)

var AllScheduleOccurrenceStatuses = []ScheduleOccurrenceStatus{
	OccurrencePending, OccurrenceConsumed,
}

func (s ScheduleOccurrenceStatus) valid() bool {
	switch s {
	case OccurrencePending, OccurrenceConsumed:
		return true
	default:
		return false
	}
}

type ScheduleOccurrenceOutcome string

const (
	OutcomeHandled                  ScheduleOccurrenceOutcome = "handled"
	OutcomeConditionNoLongerApplies ScheduleOccurrenceOutcome = "condition_no_longer_applies"
	OutcomeReArmed                  ScheduleOccurrenceOutcome = "re_armed"
	OutcomeCoalesced                ScheduleOccurrenceOutcome = "coalesced"
	OutcomeStaleGeneration          ScheduleOccurrenceOutcome = "stale_generation"
	OutcomeObserveFailed            ScheduleOccurrenceOutcome = "observe_failed"
)

var AllScheduleOccurrenceOutcomes = []ScheduleOccurrenceOutcome{
	OutcomeHandled,
	OutcomeConditionNoLongerApplies,
	OutcomeReArmed,
	OutcomeCoalesced,
	OutcomeStaleGeneration,
	OutcomeObserveFailed,
}

func (o ScheduleOccurrenceOutcome) valid() bool {
	switch o {
	case OutcomeHandled, OutcomeConditionNoLongerApplies, OutcomeReArmed,
		OutcomeCoalesced, OutcomeStaleGeneration, OutcomeObserveFailed:
		return true
	default:
		return false
	}
}

type ScheduleOccurrence struct {
	ScheduleID    ScheduleID                 `json:"schedule_id"`
	Generation    int64                      `json:"generation"`
	NominalFireAt time.Time                  `json:"nominal_fire_at"`
	Gap           *ScheduleFireGap           `json:"gap"`
	Status        ScheduleOccurrenceStatus   `json:"status"`
	CreatedAt     time.Time                  `json:"created_at"`
	ConsumedAt    *time.Time                 `json:"consumed_at"`
	Outcome       *ScheduleOccurrenceOutcome `json:"outcome"`
}

func (o ScheduleOccurrence) Validate() error {
	if o.ScheduleID == "" {
		return fmt.Errorf("schedule occurrence schedule_id: %w", ErrEmptyID)
	}
	if o.Generation < 1 {
		return fmt.Errorf("schedule occurrence %s generation %d: %w",
			o.ScheduleID, o.Generation, ErrNonPositive)
	}
	if !o.Status.valid() {
		return fmt.Errorf("schedule occurrence %s status %q: %w",
			o.ScheduleID, o.Status, ErrInvalidScheduleOccurrenceStatus)
	}
	for name, ts := range map[string]*time.Time{
		"nominal_fire_at": &o.NominalFireAt, "created_at": &o.CreatedAt, "consumed_at": o.ConsumedAt,
	} {
		if ts == nil {
			continue
		}
		if ts.IsZero() {
			return fmt.Errorf("schedule occurrence %s %s: %w", o.ScheduleID, name, ErrMissingTimestamp)
		}
		if ts.Location() != time.UTC {
			return fmt.Errorf("schedule occurrence %s %s: %w", o.ScheduleID, name, ErrTimestampNotUTC)
		}
	}
	if o.Gap != nil {
		if err := o.Gap.Validate(); err != nil {
			return fmt.Errorf("schedule occurrence %s: %w", o.ScheduleID, err)
		}
		if !o.Gap.EarliestMissedAt.Before(o.NominalFireAt) {
			return fmt.Errorf("schedule occurrence %s gap reads forwards: %w",
				o.ScheduleID, ErrTimestampOutOfOrder)
		}
	}
	consumed := o.Status == OccurrenceConsumed
	if (o.ConsumedAt != nil) != consumed || (o.Outcome != nil) != consumed {
		return fmt.Errorf("schedule occurrence %s status %s consumption fields: %w",
			o.ScheduleID, o.Status, ErrScheduleDetailMismatch)
	}
	if o.Outcome != nil && !o.Outcome.valid() {
		return fmt.Errorf("schedule occurrence %s outcome %q: %w",
			o.ScheduleID, *o.Outcome, ErrInvalidScheduleOccurrenceOutcome)
	}
	return nil
}

type ScheduleEvent struct {
	ScheduleID    ScheduleID       `json:"schedule_id"`
	ProjectID     ProjectID        `json:"project_id"`
	Kind          ScheduleKind     `json:"kind"`
	Generation    int64            `json:"generation"`
	Subject       ScheduleSubject  `json:"subject"`
	NominalFireAt time.Time        `json:"nominal_fire_at"`
	FiredAt       time.Time        `json:"fired_at"`
	Gap           *ScheduleFireGap `json:"gap"`
}

func NewScheduleEvent(s Schedule, o ScheduleOccurrence, firedAt time.Time) (ScheduleEvent, error) {
	if err := s.Validate(); err != nil {
		return ScheduleEvent{}, err
	}
	if err := o.Validate(); err != nil {
		return ScheduleEvent{}, err
	}
	if s.Status != ScheduleArmed {
		return ScheduleEvent{}, fmt.Errorf("schedule event for %s status %s: %w",
			s.ID, s.Status, ErrInvalidScheduleStatus)
	}
	if o.ScheduleID != s.ID || o.Generation != s.Generation {
		return ScheduleEvent{}, fmt.Errorf("schedule event occurrence %s/%d against %s/%d: %w",
			o.ScheduleID, o.Generation, s.ID, s.Generation, ErrParentKeyMismatch)
	}
	if o.Status != OccurrencePending {
		return ScheduleEvent{}, fmt.Errorf("schedule event for consumed occurrence: %w",
			ErrInvalidScheduleOccurrenceStatus)
	}
	ev := ScheduleEvent{
		ScheduleID:    s.ID,
		ProjectID:     s.ProjectID,
		Kind:          s.Kind,
		Generation:    s.Generation,
		Subject:       cloneSubject(s.Subject),
		NominalFireAt: o.NominalFireAt,
		FiredAt:       firedAt.UTC(),
		Gap:           clonePtr(o.Gap),
	}
	if err := ev.Validate(); err != nil {
		return ScheduleEvent{}, err
	}
	return ev, nil
}

func (e ScheduleEvent) Validate() error {
	if e.ScheduleID == "" {
		return fmt.Errorf("schedule event schedule_id: %w", ErrEmptyID)
	}
	if e.ProjectID == "" {
		return fmt.Errorf("schedule event %s project_id: %w", e.ScheduleID, ErrEmptyID)
	}
	if !e.Kind.valid() {
		return fmt.Errorf("schedule event %s kind %q: %w", e.ScheduleID, e.Kind, ErrInvalidScheduleKind)
	}
	if e.Generation < 1 {
		return fmt.Errorf("schedule event %s generation %d: %w",
			e.ScheduleID, e.Generation, ErrNonPositive)
	}
	if err := e.Subject.Validate(); err != nil {
		return fmt.Errorf("schedule event %s: %w", e.ScheduleID, err)
	}
	if e.Subject.Type != e.Kind.subjectType() {
		return fmt.Errorf("schedule event %s kind %s binds subject %s, want %s: %w",
			e.ScheduleID, e.Kind, e.Subject.Type, e.Kind.subjectType(), ErrScheduleDetailMismatch)
	}
	for name, ts := range map[string]time.Time{
		"nominal_fire_at": e.NominalFireAt, "fired_at": e.FiredAt,
	} {
		if ts.IsZero() {
			return fmt.Errorf("schedule event %s %s: %w", e.ScheduleID, name, ErrMissingTimestamp)
		}
		if ts.Location() != time.UTC {
			return fmt.Errorf("schedule event %s %s: %w", e.ScheduleID, name, ErrTimestampNotUTC)
		}
	}
	if e.Gap != nil {
		if err := e.Gap.Validate(); err != nil {
			return fmt.Errorf("schedule event %s: %w", e.ScheduleID, err)
		}
	}
	return nil
}
