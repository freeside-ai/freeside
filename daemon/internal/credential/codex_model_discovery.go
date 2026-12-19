package credential

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	CodexModelListInitialize = `{"id":1,"method":"initialize","params":{"clientInfo":` +
		`{"name":"freeside-model-discovery","version":"1"}}}`
	CodexModelListInitialized = `{"method":"initialized"}`
	CodexModelListPageLimit   = 100
	CodexModelListMaxPages    = 8
)

var ErrCodexModelReportIncomplete = errors.New("the CLI's model list is incomplete")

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

func DecodeCodexModelReport(
	stdout, version []byte, exitStatus int, mode runnerio.CodexAuthMode, credential []byte,
) (runnerio.ModelReport, error) {
	secrets, err := CodexCredentialSecrets(mode, credential)
	if err != nil {
		return runnerio.ModelReport{}, err
	}
	if runnerio.CarriesAnySecretRun(stdout, secrets) || runnerio.CarriesAnySecretRun(version, secrets) {
		return runnerio.ModelReport{}, runnerio.ErrModelReportCarriesCredential
	}
	answers := map[int]codexRPCMessage{}
	lineNumber := 0
	for line := range bytes.SplitSeq(stdout, []byte("\n")) {
		lineNumber++
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if strictjson.RejectDuplicateJSONKeys(line) != nil {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d is not one JSON value with unique keys",
				runnerio.ErrModelReportMalformed, lineNumber)
		}
		var message codexRPCMessage
		if json.Unmarshal(line, &message) != nil {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d does not decode", runnerio.ErrModelReportMalformed, lineNumber)
		}
		if message.Method != nil || len(message.ID) == 0 {
			continue
		}
		var id int
		if json.Unmarshal(message.ID, &id) != nil || id < 1 || id > CodexModelListMaxPages+1 {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d answers a request the probe did not send",
				runnerio.ErrModelReportMalformed, lineNumber)
		}
		if _, ok := answers[id]; ok {
			return runnerio.ModelReport{}, fmt.Errorf("%w: request %d answered twice", runnerio.ErrModelReportMalformed, id)
		}
		answers[id] = message
	}
	initialize, ok := answers[1]
	if !ok {
		return runnerio.ModelReport{}, runnerio.ErrNoModelReport
	}
	for id := 1; id <= CodexModelListMaxPages+1; id++ {
		if answer, ok := answers[id]; ok && isJSONPresent(answer.Error) {
			return runnerio.ModelReport{}, fmt.Errorf("%w: request %d's answer is an error", runnerio.ErrModelReportRefused, id)
		}
	}
	switch {
	case !isJSONPresent(initialize.Result):
		return runnerio.ModelReport{}, fmt.Errorf("%w: the initialize answer carries no result", runnerio.ErrModelReportMalformed)
	case exitStatus != 0:
		return runnerio.ModelReport{}, fmt.Errorf("%w: the CLI exited %d", runnerio.ErrModelReportRefused, exitStatus)
	}
	pages := len(answers) - 1
	if pages == 0 {
		return runnerio.ModelReport{}, fmt.Errorf("%w: page 1 is missing", ErrCodexModelReportIncomplete)
	}
	report := runnerio.ModelReport{CLIBuild: runnerio.FirstLine(version), Models: []domain.DiscoveredModel{}}
	for id := 2; id <= pages+1; id++ {
		answer, ok := answers[id]
		if !ok {
			return runnerio.ModelReport{}, fmt.Errorf("%w: page %d is missing", ErrCodexModelReportIncomplete, id-1)
		}
		var page codexModelPage
		if json.Unmarshal(answer.Result, &page) != nil || page.Data == nil {
			return runnerio.ModelReport{}, fmt.Errorf("%w: page %d is not a model list", runnerio.ErrModelReportMalformed, id-1)
		}
		more := page.NextCursor != nil && *page.NextCursor != ""
		switch {
		case id <= pages && !more:
			return runnerio.ModelReport{}, fmt.Errorf("%w: page %d ends the list before page %d", runnerio.ErrModelReportMalformed, id-1, id)
		case id > pages && more:
			return runnerio.ModelReport{}, fmt.Errorf("%w: page %d still carries a cursor", ErrCodexModelReportIncomplete, id-1)
		}
		for _, reported := range *page.Data {
			model, ok := codexDiscoveredModel(reported)
			if !ok {
				return runnerio.ModelReport{}, fmt.Errorf("%w: model %d is not a launchable value",
					runnerio.ErrModelReportMalformed, len(report.Models))
			}
			report.Models = append(report.Models, model)
		}
	}
	if runnerio.ReportCarriesSecret(report, secrets) {
		return runnerio.ModelReport{}, runnerio.ErrModelReportCarriesCredential
	}
	if err := domain.ValidateDiscoveredModels(report.Models); err != nil {
		return runnerio.ModelReport{}, err
	}
	return report, nil
}

func codexDiscoveredModel(reported codexReportedModel) (domain.DiscoveredModel, bool) {
	efforts := make([]string, 0, len(reported.SupportedReasoningEfforts))
	for _, effort := range reported.SupportedReasoningEfforts {
		efforts = append(efforts, effort.ReasoningEffort)
	}
	if !runnerio.LaunchableModelStrings(reported.Model, "", reported.DisplayName, efforts) {
		return domain.DiscoveredModel{}, false
	}
	return domain.DiscoveredModel{ID: reported.Model, DisplayName: reported.DisplayName, EffortLevels: efforts}, true
}

func CodexCredentialSecrets(mode runnerio.CodexAuthMode, credential []byte) ([][]byte, error) {
	var auth runnerio.CodexAuthFile
	if json.Unmarshal(credential, &auth) != nil {
		return nil, errors.New("codex model discovery: the credential is not an auth.json")
	}
	var secrets [][]byte
	switch {
	case mode == runnerio.CodexAuthSubscription && auth.Tokens != nil && auth.Tokens.AccessToken != "":
		secrets = append(secrets, []byte(auth.Tokens.AccessToken))
		if auth.Tokens.IDToken != "" {
			secrets = append(secrets, []byte(auth.Tokens.IDToken))
		}
	case mode == runnerio.CodexAuthAPIKey && auth.OpenAIAPIKey != nil && *auth.OpenAIAPIKey != "":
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
