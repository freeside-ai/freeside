package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrModelReportIncomplete = errors.New("the CLI's model list is incomplete")

func DiscoverCodexModels(
	ctx context.Context, rt Runtime, image string, credential LineupProbeCredential, authorize RuntimeResourceAuthorizer, scratchParent string,
) (ModelReport, error) {
	out, err := ProbeLineupImage(ctx, rt, LineupProbe{
		Harness: domain.HarnessClientCodexCLI, Image: image, Initialize: true, Shape: LineupProbeWord,
		Credential: credential, ScratchParent: scratchParent,
	}, authorize)
	if err != nil {
		return ModelReport{}, err
	}
	return DecodeCodexModelReport(out, credential)
}

type codexRPCMessage struct {
	ID     json.RawMessage `json:"id"`
	Method *string         `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type codexModelPage struct {
	Data       *[]codexReportedModel `json:"data"`
	NextCursor *string               `json:"nextCursor"`
}

type codexReportedModel struct {
	Model                     string `json:"model"`
	DisplayName               string `json:"displayName"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

func DecodeCodexModelReport(out LineupProbeOutput, credential LineupProbeCredential) (ModelReport, error) {
	secrets, err := codexProbeSecrets(credential)
	if err != nil {
		return ModelReport{}, err
	}
	if carriesAnySecretRun(out.Stdout, secrets) || carriesAnySecretRun(out.Version, secrets) {
		return ModelReport{}, ErrModelReportCarriesCredential
	}
	answers := map[int]codexRPCMessage{}
	lineNumber := 0
	for line := range bytes.SplitSeq(out.Stdout, []byte("\n")) {
		lineNumber++
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if RejectDuplicateJSONKeys(line) != nil {
			return ModelReport{}, fmt.Errorf("%w: line %d is not one JSON value with unique keys",
				ErrModelReportMalformed, lineNumber)
		}
		var message codexRPCMessage
		if json.Unmarshal(line, &message) != nil {
			return ModelReport{}, fmt.Errorf("%w: line %d does not decode", ErrModelReportMalformed, lineNumber)
		}
		if message.Method != nil || len(message.ID) == 0 {
			continue
		}
		var id int
		if json.Unmarshal(message.ID, &id) != nil || id < 1 || id > lineupProbeCodexMaxPages+1 {
			return ModelReport{}, fmt.Errorf("%w: line %d answers a request the probe did not send",
				ErrModelReportMalformed, lineNumber)
		}
		if _, ok := answers[id]; ok {
			return ModelReport{}, fmt.Errorf("%w: request %d answered twice", ErrModelReportMalformed, id)
		}
		answers[id] = message
	}
	initialize, ok := answers[1]
	if !ok {
		return ModelReport{}, ErrNoModelReport
	}
	for id := 1; id <= lineupProbeCodexMaxPages+1; id++ {
		if answer, ok := answers[id]; ok && isJSONPresent(answer.Error) {
			return ModelReport{}, fmt.Errorf("%w: request %d's answer is an error", ErrModelReportRefused, id)
		}
	}
	switch {
	case !isJSONPresent(initialize.Result):
		return ModelReport{}, fmt.Errorf("%w: the initialize answer carries no result", ErrModelReportMalformed)
	case out.ExitStatus != 0:
		return ModelReport{}, fmt.Errorf("%w: the CLI exited %d", ErrModelReportRefused, out.ExitStatus)
	}
	pages := len(answers) - 1
	if pages == 0 {
		return ModelReport{}, fmt.Errorf("%w: page 1 is missing", ErrModelReportIncomplete)
	}
	report := ModelReport{CLIBuild: firstLine(out.Version), Models: []domain.DiscoveredModel{}}
	for id := 2; id <= pages+1; id++ {
		answer, ok := answers[id]
		if !ok {
			return ModelReport{}, fmt.Errorf("%w: page %d is missing", ErrModelReportIncomplete, id-1)
		}
		var page codexModelPage
		if json.Unmarshal(answer.Result, &page) != nil || page.Data == nil {
			return ModelReport{}, fmt.Errorf("%w: page %d is not a model list", ErrModelReportMalformed, id-1)
		}
		more := page.NextCursor != nil && *page.NextCursor != ""
		switch {
		case id <= pages && !more:
			return ModelReport{}, fmt.Errorf("%w: page %d ends the list before page %d", ErrModelReportMalformed, id-1, id)
		case id > pages && more:
			return ModelReport{}, fmt.Errorf("%w: page %d still carries a cursor", ErrModelReportIncomplete, id-1)
		}
		for _, reported := range *page.Data {
			model, ok := codexDiscoveredModel(reported)
			if !ok {
				return ModelReport{}, fmt.Errorf("%w: model %d is not a launchable value",
					ErrModelReportMalformed, len(report.Models))
			}
			report.Models = append(report.Models, model)
		}
	}
	if reportCarriesSecret(report, secrets) {
		return ModelReport{}, ErrModelReportCarriesCredential
	}
	if err := domain.ValidateDiscoveredModels(report.Models); err != nil {
		return ModelReport{}, err
	}
	return report, nil
}

func codexDiscoveredModel(reported codexReportedModel) (domain.DiscoveredModel, bool) {
	efforts := make([]string, 0, len(reported.SupportedReasoningEfforts))
	for _, effort := range reported.SupportedReasoningEfforts {
		efforts = append(efforts, effort.ReasoningEffort)
	}
	if !launchableModelStrings(reported.Model, "", reported.DisplayName, efforts) {
		return domain.DiscoveredModel{}, false
	}
	return domain.DiscoveredModel{ID: reported.Model, DisplayName: reported.DisplayName, EffortLevels: efforts}, true
}

func codexProbeSecrets(credential LineupProbeCredential) ([][]byte, error) {
	var auth codexAuthFile
	if json.Unmarshal(credential.body, &auth) != nil {
		return nil, errors.New("codex model discovery: the credential is not an auth.json")
	}
	var secrets [][]byte
	switch {
	case credential.mode == CodexAuthSubscription && auth.Tokens != nil && auth.Tokens.AccessToken != "":
		secrets = append(secrets, []byte(auth.Tokens.AccessToken))
		if auth.Tokens.IDToken != "" {
			secrets = append(secrets, []byte(auth.Tokens.IDToken))
		}
	case credential.mode == CodexAuthAPIKey && auth.OpenAIAPIKey != nil && *auth.OpenAIAPIKey != "":
	default:
		return nil, errors.New("codex model discovery: the credential carries no Codex secret")
	}
	if auth.OpenAIAPIKey != nil && *auth.OpenAIAPIKey != "" {
		secrets = append(secrets, []byte(*auth.OpenAIAPIKey))
	}
	return secrets, nil
}

func isJSONPresent(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}
