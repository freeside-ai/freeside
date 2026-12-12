package credential

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const claudeDefaultModelValue = "default"

func DiscoverClaudeModels(
	ctx context.Context, cli *claudeinference.Driver, token runnerio.SetupToken,
) (runnerio.ModelReport, error) {
	out, err := cli.Initialize(ctx, cliSecret(token))
	if err != nil {
		return runnerio.ModelReport{}, err
	}
	return DecodeClaudeModelReport(out.Stdout, out.Version, out.ExitStatus, token)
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

func DecodeClaudeModelReport(
	stdout, version []byte, exitStatus int, token runnerio.SetupToken,
) (runnerio.ModelReport, error) {
	if carriesSetupToken(stdout, token) || carriesSetupToken(version, token) {
		return runnerio.ModelReport{}, runnerio.ErrModelReportCarriesCredential
	}
	var (
		answer claudeControlResponse
		found  bool
	)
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
		var candidate claudeControlResponse
		if json.Unmarshal(line, &candidate) != nil {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d does not decode", runnerio.ErrModelReportMalformed, lineNumber)
		}
		if candidate.Type != "control_response" || candidate.Response.RequestID != claudeinference.InitializeRequestID {
			continue
		}
		if found {
			return runnerio.ModelReport{}, fmt.Errorf("%w: answered twice", runnerio.ErrModelReportMalformed)
		}
		answer, found = candidate, true
	}
	switch {
	case !found:
		return runnerio.ModelReport{}, runnerio.ErrNoModelReport
	case answer.Response.Subtype != "success":
		return runnerio.ModelReport{}, fmt.Errorf("%w: the answer is not a success", runnerio.ErrModelReportRefused)
	case exitStatus != 0:
		return runnerio.ModelReport{}, fmt.Errorf("%w: the CLI exited %d", runnerio.ErrModelReportRefused, exitStatus)
	}
	report := runnerio.ModelReport{CLIBuild: runnerio.FirstLine(version)}
	for i, reported := range answer.Response.Response.Models {
		if reported.Value == claudeDefaultModelValue {
			continue
		}
		if !runnerio.LaunchableModelStrings(reported.Value, reported.ResolvedModel, reported.DisplayName,
			reported.SupportedEffortLevels) {
			return runnerio.ModelReport{}, fmt.Errorf("%w: model %d is not a launchable value", runnerio.ErrModelReportMalformed, i)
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
	if runnerio.ReportCarriesSecret(report, [][]byte{setupTokenSecret(token)}) {
		return runnerio.ModelReport{}, runnerio.ErrModelReportCarriesCredential
	}
	if err := domain.ValidateDiscoveredModels(report.Models); err != nil {
		return runnerio.ModelReport{}, err
	}
	return report, nil
}
