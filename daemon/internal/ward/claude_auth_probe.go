package ward

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrSetupTokenRejected        = errors.New("the provider rejected the setup token")
	ErrClaudeProviderUnavailable = errors.New("the provider could not confirm the setup token")
)

var claudeAuthRefusalPhrases = []string{
	"api error: 401", "api error: 403", "authentication_error", "permission_error",
	"invalid api key", "invalid bearer token", "oauth token", "/login",
}

const claudeProbeRefusalWithheld = "[refusal withheld: it carries the setup token]"

const claudeProbeTokenWindow = 12

func classifyEnrollmentProbe(out LineupProbeOutput, token SetupToken) error {
	verdict := JudgeLineupProbe(domain.HarnessClientClaudeCode, "", out)
	if verdict.Passed {
		return nil
	}
	refusal := verdict.Refusal
	if refusalCarriesToken(refusal, token) {
		refusal = claudeProbeRefusalWithheld
	}
	switch {
	case !out.ProviderReached:
		return fmt.Errorf("%w: the probe never reached the provider (%s); rerun auth add once the network is back",
			ErrClaudeProviderUnavailable, refusal)
	case claudeAuthRefusal(verdict.Refusal):
		return fmt.Errorf("%w: %s; mint a new token with claude setup-token and rerun auth add",
			ErrSetupTokenRejected, refusal)
	default:
		return fmt.Errorf("%w: the provider answered with an error (%s); rerun auth add once it recovers",
			ErrClaudeProviderUnavailable, refusal)
	}
}

func claudeAuthRefusal(refusal string) bool {
	lower := strings.ToLower(refusal)
	for _, phrase := range claudeAuthRefusalPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func refusalCarriesToken(refusal string, token SetupToken) bool {
	return carriesSecretRun([]byte(refusal), bytes.TrimPrefix(token.Reveal(), []byte(setupTokenPrefix)))
}

func carriesSecretRun(text, secret []byte) bool {
	for i := 0; i+claudeProbeTokenWindow <= len(secret); i++ {
		if bytes.Contains(text, secret[i:i+claudeProbeTokenWindow]) {
			return true
		}
	}
	return false
}

func carriesAnySecretRun(text []byte, secrets [][]byte) bool {
	for _, secret := range secrets {
		if carriesSecretRun(text, secret) {
			return true
		}
	}
	return false
}
