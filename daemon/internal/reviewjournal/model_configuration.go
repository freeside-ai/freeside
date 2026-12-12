package reviewjournal

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func ValidateCodexReviewModelConfiguration(model, reasoningEffort string) error {
	if model == "" || !runnerio.CLISafe(model) || reasoningEffort == "" || !runnerio.CLISafe(reasoningEffort) {
		return fmt.Errorf("%w: model configuration is invalid", runnerio.ErrInvalidCodexReviewSpec)
	}
	return nil
}
