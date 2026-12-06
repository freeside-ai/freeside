package domain

import (
	"fmt"
	"time"
)

type EvidenceMetadata struct {
	MediaType    EvidenceMediaType    `json:"media_type"`
	SizeBytes    int64                `json:"size_bytes"`
	CreatedAt    time.Time            `json:"created_at"`
	Source       EvidenceSource       `json:"source"`
	Availability EvidenceAvailability `json:"availability"`
}

func (m EvidenceMetadata) Validate() error {
	if !m.MediaType.valid() {
		return fmt.Errorf("evidence metadata media_type %q: %w", m.MediaType, ErrInvalidEvidenceMediaType)
	}
	if m.SizeBytes < 0 {
		return fmt.Errorf("evidence metadata size_bytes %d: %w", m.SizeBytes, ErrNegativeSize)
	}
	if !m.Source.valid() {
		return fmt.Errorf("evidence metadata source %q: %w", m.Source, ErrInvalidEvidenceSource)
	}
	if !m.Availability.valid() {
		return fmt.Errorf("evidence metadata availability %q: %w", m.Availability, ErrInvalidEvidenceAvailability)
	}
	if m.CreatedAt.IsZero() {
		return fmt.Errorf("evidence metadata created_at: %w", ErrMissingTimestamp)
	}
	if m.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("evidence metadata created_at: %w", ErrTimestampNotUTC)
	}
	return nil
}
