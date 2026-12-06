package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestEvidenceMetadataValidate(t *testing.T) {
	t.Parallel()
	empty := runMeta()
	empty.SizeBytes = 0
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty evidence: %v", err)
	}
	for name, test := range map[string]struct {
		mutate  func(*domain.EvidenceMetadata)
		wantErr error
	}{
		"unknown media type":   {func(m *domain.EvidenceMetadata) { m.MediaType = "image/heic" }, domain.ErrInvalidEvidenceMediaType},
		"negative size":        {func(m *domain.EvidenceMetadata) { m.SizeBytes = -1 }, domain.ErrNegativeSize},
		"unknown source":       {func(m *domain.EvidenceMetadata) { m.Source = "" }, domain.ErrInvalidEvidenceSource},
		"unknown availability": {func(m *domain.EvidenceMetadata) { m.Availability = "oversized" }, domain.ErrInvalidEvidenceAvailability},
		"no created_at":        {func(m *domain.EvidenceMetadata) { m.CreatedAt = time.Time{} }, domain.ErrMissingTimestamp},
		"non-UTC created_at":   {func(m *domain.EvidenceMetadata) { m.CreatedAt = m.CreatedAt.In(time.FixedZone("x", 3600)) }, domain.ErrTimestampNotUTC},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			metadata := runMeta()
			test.mutate(&metadata)
			if err := metadata.Validate(); !errors.Is(err, test.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, test.wantErr)
			}
		})
	}
}
