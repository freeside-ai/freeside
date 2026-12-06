package daemoncompose

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func ValidReviewLaunchModel(model string) bool {
	return inference.ValidLaunchValue(model) &&
		ward.ValidateCodexReviewModelConfiguration(model, string(domain.EffortHigh)) == nil
}
