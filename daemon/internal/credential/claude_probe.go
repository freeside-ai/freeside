package credential

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var (
	ErrSetupTokenRejected        = errors.New("the provider rejected the setup token")
	ErrClaudeProviderUnavailable = errors.New("the provider could not confirm the setup token")
)

const claudeConnectionFailurePhrase = "connection error"

var claudeAuthRefusalPhrases = []string{
	"api error: 401", "api error: 403", "authentication_error", "permission_error",
	"invalid api key", "invalid bearer token", "oauth token", "/login",
}

const claudeProbeRefusalWithheld = "[refusal withheld: it carries the setup token]"

func probeSetupToken(ctx context.Context, cli *claudeinference.Driver, token runnerio.SetupToken) error {
	out, err := cli.ProbeCredential(ctx, cliSecret(token))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrClaudeProviderUnavailable, err)
	}
	return classifySetupTokenProbe(out, token)
}

func classifySetupTokenProbe(out claudeinference.ProbeOutput, token runnerio.SetupToken) error {
	passed, refusal, _ := runnerio.JudgeClaudeAnswer("", out.Stdout, out.ExitStatus)
	if passed {
		return nil
	}
	refusal = runnerio.ProbeRefusal(refusal, out.Stdout, out.Stderr, out.ExitStatus)
	quoted := refusal
	if carriesSetupToken([]byte(refusal), token) {
		quoted = claudeProbeRefusalWithheld
	}
	if claudeAuthRefusal(refusal) {
		return fmt.Errorf("%w: %s; mint a new token with claude setup-token and rerun auth add",
			ErrSetupTokenRejected, quoted)
	}
	return fmt.Errorf("%w: the CLI didn't reach the provider, or the provider answered with an error (%s); "+
		"rerun auth add once the network and the provider are back", ErrClaudeProviderUnavailable, quoted)
}

func claudeAuthRefusal(refusal string) bool {
	lower := strings.ToLower(refusal)
	if strings.Contains(lower, claudeConnectionFailurePhrase) {
		return false
	}
	for _, phrase := range claudeAuthRefusalPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func carriesSetupToken(text []byte, token runnerio.SetupToken) bool {
	return runnerio.CarriesSecretRun(text, setupTokenSecret(token))
}

func setupTokenSecret(token runnerio.SetupToken) []byte {
	return bytes.TrimPrefix(token.Reveal(), []byte(runnerio.SetupTokenPrefix))
}
