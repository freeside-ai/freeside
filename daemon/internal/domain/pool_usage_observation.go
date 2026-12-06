package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

type CollectionAttemptStatus string

const (
	CollectionAttemptSucceeded   CollectionAttemptStatus = "succeeded"
	CollectionAttemptFailed      CollectionAttemptStatus = "failed"
	CollectionAttemptUnsupported CollectionAttemptStatus = "unsupported"
)

var AllCollectionAttemptStatuses = []CollectionAttemptStatus{
	CollectionAttemptSucceeded,
	CollectionAttemptFailed,
	CollectionAttemptUnsupported,
}

func (s CollectionAttemptStatus) valid() bool {
	switch s {
	case CollectionAttemptSucceeded, CollectionAttemptFailed, CollectionAttemptUnsupported:
		return true
	default:
		return false
	}
}

type AvailabilityAnswer string

const (
	AvailabilitySupported   AvailabilityAnswer = "supported"
	AvailabilityUnsupported AvailabilityAnswer = "unsupported"
	AvailabilityFailed      AvailabilityAnswer = "failed"
)

var AllAvailabilityAnswers = []AvailabilityAnswer{
	AvailabilitySupported,
	AvailabilityUnsupported,
	AvailabilityFailed,
}

func (a AvailabilityAnswer) valid() bool {
	switch a {
	case AvailabilitySupported, AvailabilityUnsupported, AvailabilityFailed:
		return true
	default:
		return false
	}
}

type WindowStatus string

const (
	WindowStatusAllowed   WindowStatus = "allowed"
	WindowStatusExhausted WindowStatus = "exhausted"
)

var AllWindowStatuses = []WindowStatus{
	WindowStatusAllowed,
	WindowStatusExhausted,
}

func (s WindowStatus) valid() bool {
	switch s {
	case WindowStatusAllowed, WindowStatusExhausted:
		return true
	default:
		return false
	}
}

type ExhaustedMarkSource string

const (
	ExhaustedMarkProviderRefusal ExhaustedMarkSource = "provider_refusal"
	ExhaustedMarkUsageReading    ExhaustedMarkSource = "usage_reading"
)

var AllExhaustedMarkSources = []ExhaustedMarkSource{
	ExhaustedMarkProviderRefusal,
	ExhaustedMarkUsageReading,
}

func (s ExhaustedMarkSource) valid() bool {
	switch s {
	case ExhaustedMarkProviderRefusal, ExhaustedMarkUsageReading:
		return true
	default:
		return false
	}
}

type PoolUsageObservation struct {
	Pool         UsagePoolID              `json:"pool"`
	Plan         *string                  `json:"plan"`
	Collector    ClientEnrollmentID       `json:"collector"`
	LastAttempt  *CollectionAttempt       `json:"last_attempt"`
	Enrollments  []EnrollmentAvailability `json:"enrollments"`
	ModelWindows []ModelWindow            `json:"model_windows"`
	Windows      []WindowReading          `json:"windows"`
	RefusalMarks []RefusalMark            `json:"refusal_marks"`
}

type CollectionAttempt struct {
	Status CollectionAttemptStatus `json:"status"`
	At     time.Time               `json:"at"`
	Detail string                  `json:"detail"`
}

type EnrollmentAvailability struct {
	EnrollmentID ClientEnrollmentID `json:"enrollment_id"`
	Answer       AvailabilityAnswer `json:"answer"`
	ObservedAt   time.Time          `json:"observed_at"`
}

type ModelWindow struct {
	RouteModelID string `json:"route_model_id"`
	Window       string `json:"window"`
}

type WindowReading struct {
	Window       string             `json:"window"`
	EnrollmentID ClientEnrollmentID `json:"enrollment_id"`
	Generation   int                `json:"generation"`
	Status       WindowStatus       `json:"status"`
	UsedPercent  *int               `json:"used_percent"`
	Quantity     *int64             `json:"quantity"`
	Unit         *string            `json:"unit"`
	ResetsAt     *time.Time         `json:"resets_at"`
	Length       *time.Duration     `json:"length"`
	ObservedAt   time.Time          `json:"observed_at"`
}

type RefusalMark struct {
	Window       string       `json:"window"`
	InvocationID InvocationID `json:"invocation_id"`
	ResetsAt     *time.Time   `json:"resets_at"`
	SetAt        time.Time    `json:"set_at"`
}

type QuotaRefusal struct {
	Window   string     `json:"window"`
	ResetsAt *time.Time `json:"resets_at"`
}

func (r QuotaRefusal) Validate() error {
	if !validUsageToken(r.Window) {
		return fmt.Errorf("quota refusal window %q: %w", r.Window, ErrEmptyField)
	}
	return validateObservationReset("quota refusal "+r.Window+" resets_at", r.ResetsAt)
}

type ExhaustedMark struct {
	Window            string              `json:"window"`
	Source            ExhaustedMarkSource `json:"source"`
	InvocationID      *InvocationID       `json:"invocation_id"`
	ReadingObservedAt *time.Time          `json:"reading_observed_at"`
	ResetsAt          *time.Time          `json:"resets_at"`
	SetAt             time.Time           `json:"set_at"`
}

func validateObservationTime(field string, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("%s: %w", field, ErrMissingTimestamp)
	}
	if at.Location() != time.UTC {
		return fmt.Errorf("%s: %w", field, ErrTimestampNotUTC)
	}
	return nil
}

func validateObservationReset(field string, at *time.Time) error {
	if at == nil {
		return nil
	}
	return validateObservationTime(field, *at)
}

func (a CollectionAttempt) Validate() error {
	if !a.Status.valid() {
		return fmt.Errorf("collection attempt status %q: %w", a.Status, ErrInvalidCollectionAttemptStatus)
	}
	return validateObservationTime("collection attempt at", a.At)
}

func (a EnrollmentAvailability) Validate() error {
	if a.EnrollmentID == "" {
		return fmt.Errorf("enrollment availability enrollment_id: %w", ErrEmptyID)
	}
	if !a.Answer.valid() {
		return fmt.Errorf("enrollment availability answer %q: %w", a.Answer, ErrInvalidAvailabilityAnswer)
	}
	return validateObservationTime("enrollment availability observed_at", a.ObservedAt)
}

func (m ModelWindow) Validate() error {
	if m.RouteModelID == "" {
		return fmt.Errorf("model window route_model_id: %w", ErrEmptyField)
	}
	if !validUsageToken(m.Window) {
		return fmt.Errorf("model window window %q: %w", m.Window, ErrEmptyField)
	}
	return nil
}

func (r WindowReading) Validate() error {
	if !validUsageToken(r.Window) {
		return fmt.Errorf("window reading window %q: %w", r.Window, ErrEmptyField)
	}
	if r.EnrollmentID == "" {
		return fmt.Errorf("window reading %s enrollment_id: %w", r.Window, ErrEmptyID)
	}
	if r.Generation < 1 {
		return fmt.Errorf("window reading %s generation %d: %w", r.Window, r.Generation, ErrNonPositive)
	}
	if !r.Status.valid() {
		return fmt.Errorf("window reading %s status %q: %w", r.Window, r.Status, ErrInvalidWindowStatus)
	}
	if r.UsedPercent != nil && r.Quantity != nil {
		return fmt.Errorf("window reading %s used_percent and quantity: %w", r.Window, ErrWindowReadingMeasureConflict)
	}
	if (r.Quantity != nil) != (r.Unit != nil) {
		return fmt.Errorf("window reading %s quantity and unit: %w", r.Window, ErrWindowReadingMeasureConflict)
	}
	if r.UsedPercent != nil && *r.UsedPercent < 0 {
		return fmt.Errorf("window reading %s used_percent %d: %w", r.Window, *r.UsedPercent, ErrNonPositive)
	}
	if r.Quantity != nil && *r.Quantity < 0 {
		return fmt.Errorf("window reading %s quantity %d: %w", r.Window, *r.Quantity, ErrNonPositive)
	}
	if r.Unit != nil && !validUsageToken(*r.Unit) {
		return fmt.Errorf("window reading %s unit %q: %w", r.Window, *r.Unit, ErrEmptyField)
	}
	if r.Length != nil && *r.Length <= 0 {
		return fmt.Errorf("window reading %s length %s: %w", r.Window, *r.Length, ErrNonPositive)
	}
	if err := validateObservationReset("window reading "+r.Window+" resets_at", r.ResetsAt); err != nil {
		return err
	}
	return validateObservationTime("window reading "+r.Window+" observed_at", r.ObservedAt)
}

func (m RefusalMark) Validate() error {
	if !validUsageToken(m.Window) {
		return fmt.Errorf("refusal mark window %q: %w", m.Window, ErrEmptyField)
	}
	if m.InvocationID == "" {
		return fmt.Errorf("refusal mark %s invocation_id: %w", m.Window, ErrEmptyID)
	}
	if err := validateObservationReset("refusal mark "+m.Window+" resets_at", m.ResetsAt); err != nil {
		return err
	}
	return validateObservationTime("refusal mark "+m.Window+" set_at", m.SetAt)
}

func (m ExhaustedMark) Validate() error {
	if !validUsageToken(m.Window) {
		return fmt.Errorf("exhausted mark window %q: %w", m.Window, ErrEmptyField)
	}
	if !m.Source.valid() {
		return fmt.Errorf("exhausted mark source %q: %w", m.Source, ErrInvalidExhaustedMarkSource)
	}
	var consistent bool
	switch m.Source {
	case ExhaustedMarkProviderRefusal:
		consistent = m.InvocationID != nil && *m.InvocationID != "" && m.ReadingObservedAt == nil
	case ExhaustedMarkUsageReading:
		consistent = m.InvocationID == nil && m.ReadingObservedAt != nil
	}
	if !consistent {
		return fmt.Errorf("exhausted mark %s source %s: %w", m.Window, m.Source, ErrExhaustedMarkInconsistent)
	}
	if err := validateObservationReset("exhausted mark "+m.Window+" reading_observed_at", m.ReadingObservedAt); err != nil {
		return err
	}
	if err := validateObservationReset("exhausted mark "+m.Window+" resets_at", m.ResetsAt); err != nil {
		return err
	}
	return validateObservationTime("exhausted mark "+m.Window+" set_at", m.SetAt)
}

func (o PoolUsageObservation) Validate() error {
	if o.Pool == "" {
		return fmt.Errorf("pool usage observation pool: %w", ErrEmptyID)
	}
	if o.Collector == "" {
		return fmt.Errorf("pool usage observation %s collector: %w", o.Pool, ErrEmptyID)
	}
	if o.Plan != nil && *o.Plan == "" {
		return fmt.Errorf("pool usage observation %s plan: %w", o.Pool, ErrEmptyField)
	}
	if o.LastAttempt != nil {
		if err := o.LastAttempt.Validate(); err != nil {
			return fmt.Errorf("pool usage observation %s: %w", o.Pool, err)
		}
	}
	if err := validateCanonical(o.Enrollments, func(left, right EnrollmentAvailability) int {
		return cmp.Compare(left.EnrollmentID, right.EnrollmentID)
	}); err != nil {
		return fmt.Errorf("pool usage observation %s enrollments: %w", o.Pool, err)
	}
	if err := validateCanonical(o.ModelWindows, func(left, right ModelWindow) int {
		return cmp.Or(cmp.Compare(left.RouteModelID, right.RouteModelID), cmp.Compare(left.Window, right.Window))
	}); err != nil {
		return fmt.Errorf("pool usage observation %s model_windows: %w", o.Pool, err)
	}
	if err := validateCanonical(o.Windows, func(left, right WindowReading) int {
		return cmp.Compare(left.Window, right.Window)
	}); err != nil {
		return fmt.Errorf("pool usage observation %s windows: %w", o.Pool, err)
	}
	if err := validateCanonical(o.RefusalMarks, func(left, right RefusalMark) int {
		return cmp.Compare(left.Window, right.Window)
	}); err != nil {
		return fmt.Errorf("pool usage observation %s refusal_marks: %w", o.Pool, err)
	}
	for _, reading := range o.Windows {
		if reading.EnrollmentID != o.Collector {
			return fmt.Errorf("pool usage observation %s window %s from %s: %w",
				o.Pool, reading.Window, reading.EnrollmentID, ErrReadingNotFromCollector)
		}
	}
	if len(o.Windows) > 0 && (o.LastAttempt == nil || o.LastAttempt.Status == CollectionAttemptUnsupported) {
		return fmt.Errorf("pool usage observation %s: %w", o.Pool, ErrSyntheticWindow)
	}
	return nil
}

func validateCanonical[T interface{ Validate() error }](entries []T, compare func(left, right T) int) error {
	for i, entry := range entries {
		if err := entry.Validate(); err != nil {
			return err
		}
		if i > 0 && compare(entries[i-1], entry) >= 0 {
			return ErrKeysNotCanonical
		}
	}
	return nil
}

func (o PoolUsageObservation) WindowsForModel(routeModelID string) []string {
	windows := make([]string, 0, len(o.ModelWindows)+len(o.Windows)+len(o.RefusalMarks))
	for _, entry := range o.ModelWindows {
		windows = append(windows, entry.Window)
	}
	windows = append(windows, o.observedWindows()...)
	slices.Sort(windows)
	return slices.DeleteFunc(slices.Compact(windows), func(window string) bool {
		return !o.windowApplies(window, routeModelID)
	})
}

func (o PoolUsageObservation) windowApplies(window, routeModelID string) bool {
	mapped := false
	for _, entry := range o.ModelWindows {
		if entry.Window != window {
			continue
		}
		if entry.RouteModelID == routeModelID {
			return true
		}
		mapped = true
	}
	return !mapped
}

func (o PoolUsageObservation) observedWindows() []string {
	windows := make([]string, 0, len(o.Windows)+len(o.RefusalMarks))
	for _, reading := range o.Windows {
		windows = append(windows, reading.Window)
	}
	for _, mark := range o.RefusalMarks {
		windows = append(windows, mark.Window)
	}
	slices.Sort(windows)
	return slices.Compact(windows)
}

func (o PoolUsageObservation) RecordedExhaustedMarks() []ExhaustedMark {
	var marks []ExhaustedMark
	for _, window := range o.observedWindows() {
		if refusal := o.refusal(window); refusal != nil && !o.refusalCleared(*refusal) {
			marks = append(marks, ExhaustedMark{
				Window: window, Source: ExhaustedMarkProviderRefusal,
				InvocationID: new(refusal.InvocationID),
				ResetsAt:     refusal.ResetsAt, SetAt: refusal.SetAt,
			})
		}
		if reading := o.reading(window); reading != nil && reading.Status == WindowStatusExhausted {
			marks = append(marks, ExhaustedMark{
				Window: window, Source: ExhaustedMarkUsageReading,
				ReadingObservedAt: new(reading.ObservedAt),
				ResetsAt:          reading.ResetsAt, SetAt: reading.ObservedAt,
			})
		}
	}
	return marks
}

func (o PoolUsageObservation) ExhaustedMarks(now time.Time) []ExhaustedMark {
	var marks []ExhaustedMark
	for _, mark := range o.RecordedExhaustedMarks() {
		if resetReached(mark.ResetsAt, now) ||
			(mark.Source == ExhaustedMarkProviderRefusal && mark.SetAt.After(now)) {
			continue
		}
		if last := len(marks) - 1; last >= 0 && marks[last].Window == mark.Window {
			if mark.SetAt.After(marks[last].SetAt) {
				marks[last] = mark
			}
			continue
		}
		marks = append(marks, mark)
	}
	return marks
}

func (o PoolUsageObservation) ExhaustedMarksForModel(routeModelID string, now time.Time) []ExhaustedMark {
	return slices.DeleteFunc(o.ExhaustedMarks(now), func(mark ExhaustedMark) bool {
		return !o.windowApplies(mark.Window, routeModelID)
	})
}

func (o PoolUsageObservation) ExhaustedWindowMark(window string, now time.Time) (ExhaustedMark, bool) {
	for _, mark := range o.ExhaustedMarks(now) {
		if mark.Window == window {
			return mark, true
		}
	}
	return ExhaustedMark{}, false
}

func (o PoolUsageObservation) ReadingReset(window string, now time.Time) *time.Time {
	reading := o.reading(window)
	if reading == nil || reading.ResetsAt == nil || !reading.ResetsAt.After(now) {
		return nil
	}
	return new(*reading.ResetsAt)
}

func (o PoolUsageObservation) WithoutClearedMarks() PoolUsageObservation {
	o.RefusalMarks = slices.DeleteFunc(slices.Clone(o.RefusalMarks), o.refusalCleared)
	return o
}

func (o PoolUsageObservation) WithRefusalMark(mark RefusalMark) PoolUsageObservation {
	if held := o.refusal(mark.Window); held != nil && held.SetAt.After(mark.SetAt) {
		return o
	}
	marks := slices.DeleteFunc(slices.Clone(o.RefusalMarks), func(held RefusalMark) bool {
		return held.Window == mark.Window
	})
	marks = append(marks, mark)
	slices.SortFunc(marks, func(left, right RefusalMark) int {
		return cmp.Compare(left.Window, right.Window)
	})
	o.RefusalMarks = marks
	return o.WithoutClearedMarks()
}

func (o PoolUsageObservation) refusalCleared(mark RefusalMark) bool {
	reading := o.reading(mark.Window)
	return reading != nil && reading.Status == WindowStatusAllowed && reading.ObservedAt.After(mark.SetAt)
}

func (o PoolUsageObservation) reading(window string) *WindowReading {
	for i := range o.Windows {
		if o.Windows[i].Window == window {
			return &o.Windows[i]
		}
	}
	return nil
}

func (o PoolUsageObservation) refusal(window string) *RefusalMark {
	for i := range o.RefusalMarks {
		if o.RefusalMarks[i].Window == window {
			return &o.RefusalMarks[i]
		}
	}
	return nil
}

func resetReached(resetsAt *time.Time, now time.Time) bool {
	return resetsAt != nil && !resetsAt.After(now)
}
