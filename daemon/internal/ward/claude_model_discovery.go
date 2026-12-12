package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const claudeDefaultModelValue = "default"

func DiscoverClaudeModels(
	ctx context.Context, rt Runtime, image string, token SetupToken, authorize RuntimeResourceAuthorizer, scratchParent string,
) (ModelReport, error) {
	out, err := ProbeLineupImage(ctx, rt, LineupProbe{
		Harness: domain.HarnessClientClaudeCode, Image: image, Initialize: true, Shape: LineupProbeWord,
		Credential: SetupTokenProbeCredential(token), ScratchParent: scratchParent,
	}, authorize)
	if err != nil {
		return ModelReport{}, err
	}
	return DecodeClaudeModelReport(out, token)
}

type claudeControlResponse struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Response  struct {
			Models []claudeReportedModel `json:"models"`
		} `json:"response"`
	} `json:"response"`
}

type claudeReportedModel struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	DisplayName           string   `json:"displayName"`
	SupportsEffort        bool     `json:"supportsEffort"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
}

func DecodeClaudeModelReport(out LineupProbeOutput, token SetupToken) (ModelReport, error) {
	if refusalCarriesToken(string(out.Stdout), token) || refusalCarriesToken(string(out.Version), token) {
		return ModelReport{}, ErrModelReportCarriesCredential
	}
	var (
		answer claudeControlResponse
		found  bool
	)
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
		var candidate claudeControlResponse
		if json.Unmarshal(line, &candidate) != nil {
			return ModelReport{}, fmt.Errorf("%w: line %d does not decode", ErrModelReportMalformed, lineNumber)
		}
		if candidate.Type != "control_response" || candidate.Response.RequestID != lineupProbeInitializeRequestID {
			continue
		}
		if found {
			return ModelReport{}, fmt.Errorf("%w: answered twice", ErrModelReportMalformed)
		}
		answer, found = candidate, true
	}
	switch {
	case !found:
		return ModelReport{}, ErrNoModelReport
	case answer.Response.Subtype != "success":
		return ModelReport{}, fmt.Errorf("%w: the answer is not a success", ErrModelReportRefused)
	case out.ExitStatus != 0:
		return ModelReport{}, fmt.Errorf("%w: the CLI exited %d", ErrModelReportRefused, out.ExitStatus)
	}
	report := ModelReport{CLIBuild: firstLine(out.Version)}
	for i, reported := range answer.Response.Response.Models {
		if reported.Value == claudeDefaultModelValue {
			continue
		}
		if !launchableModelStrings(reported.Value, reported.ResolvedModel, reported.DisplayName,
			reported.SupportedEffortLevels) {
			return ModelReport{}, fmt.Errorf("%w: model %d is not a launchable value", ErrModelReportMalformed, i)
		}
		model := domain.DiscoveredModel{ID: reported.Value, DisplayName: reported.DisplayName, EffortLevels: []string{}}
		if reported.ResolvedModel != "" {
			model.ResolvedModel = new(reported.ResolvedModel)
		}
		if reported.SupportsEffort && reported.SupportedEffortLevels != nil {
			model.EffortLevels = reported.SupportedEffortLevels
		}
		report.Models = append(report.Models, model)
	}
	if reportCarriesSecret(report, [][]byte{bytes.TrimPrefix(token.Reveal(), []byte(setupTokenPrefix))}) {
		return ModelReport{}, ErrModelReportCarriesCredential
	}
	if err := domain.ValidateDiscoveredModels(report.Models); err != nil {
		return ModelReport{}, err
	}
	return report, nil
}
