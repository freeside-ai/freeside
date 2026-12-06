package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var ErrAdmittedImagePointerInvalid = errors.New("admitted image pointer is invalid")

type AdmittedImagePointer struct {
	RepositoryID int64             `json:"repository_id"`
	Repository   string            `json:"repository"`
	Harness      HarnessClientKind `json:"harness"`
	ImageID      Digest            `json:"image_id"`
	ImageRef     ImageRef          `json:"image_ref"`
	AdvancedAt   time.Time         `json:"advanced_at"`
}

func (p AdmittedImagePointer) Validate() error {
	if p.RepositoryID <= 0 {
		return fmt.Errorf("admitted image pointer repository_id %d: %w", p.RepositoryID, ErrNonPositive)
	}
	if !projectRepositoryPattern.MatchString(p.Repository) ||
		strings.Contains(p.Repository, "..") {
		return fmt.Errorf("admitted image pointer repository %q: %w",
			p.Repository, ErrAdmittedImagePointerInvalid)
	}
	if !p.Harness.valid() {
		return fmt.Errorf("admitted image pointer harness %q: %w", p.Harness, ErrInvalidHarnessClientKind)
	}
	if !contentaddr.Valid(string(p.ImageID)) {
		return fmt.Errorf("admitted image pointer image_id %q: %w",
			p.ImageID, ErrAdmittedImagePointerInvalid)
	}
	if err := p.ImageRef.Validate(); err != nil {
		return fmt.Errorf("admitted image pointer image_ref: %w", err)
	}
	if p.AdvancedAt.IsZero() {
		return fmt.Errorf("admitted image pointer advanced_at: %w", ErrMissingTimestamp)
	}
	if p.AdvancedAt.Location() != time.UTC {
		return fmt.Errorf("admitted image pointer advanced_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

func (p AdmittedImagePointer) Names(image ProjectImage) bool {
	return p.ImageID == image.ID && p.ImageRef == image.ImageRef &&
		p.RepositoryID == image.RepositoryID && p.Repository == image.Repository
}
