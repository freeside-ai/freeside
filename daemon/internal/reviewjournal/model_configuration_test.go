package reviewjournal

import (
	"testing"
)

func TestValidateCodexReviewModelConfiguration(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		model     string
		reasoning string
		wantError bool
	}{
		{"valid", "gpt-5.6-codex", "high", false},
		{"model comma", "gpt-5.6-codex,readonly", "high", true},
		{"reasoning control", "gpt-5.6-codex", "high\nlow", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateCodexReviewModelConfiguration(tt.model, tt.reasoning)
			if (err != nil) != tt.wantError {
				t.Fatalf("ValidateCodexReviewModelConfiguration() error = %v, wantError %t", err, tt.wantError)
			}
		})
	}
}
