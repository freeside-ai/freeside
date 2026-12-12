package runnerio

import (
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func HandoffCheckFailureOf(err error) *domain.HandoffCheckFailure {
	var cf *ConformanceFailure
	if !errors.As(err, &cf) {
		return nil
	}
	var withheld []string
	if cf.Err != nil {
		withheld = append(withheld, cf.Err.Error())
	}
	return &domain.HandoffCheckFailure{
		Check:           domain.WardCheck(cf.Check),
		Evidence:        domain.ScreenFailureEvidence(cf.Reason, withheld...),
		ContentEvidence: cf.ContentEvidence,
	}
}
