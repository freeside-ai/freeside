package cordon

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func ReadAntigravityModels(answer AntigravityAnswer) (runnerio.ModelReport, error) {
	switch {
	case answer.ExitCode != 0:
		return runnerio.ModelReport{}, fmt.Errorf("%w: the model list exited %d", runnerio.ErrModelReportRefused, answer.ExitCode)
	case answer.Truncated:
		return runnerio.ModelReport{}, fmt.Errorf("%w: the list is longer than Freeside reads", runnerio.ErrModelReportMalformed)
	}
	return decodeAntigravityModels(answer.Stdout)
}

func decodeAntigravityModels(stdout []byte) (runnerio.ModelReport, error) {
	if !utf8.Valid(stdout) {
		return runnerio.ModelReport{}, fmt.Errorf("%w: the output is not UTF-8", runnerio.ErrModelReportMalformed)
	}
	report := runnerio.ModelReport{CLIBuild: AntigravityCLIVersion, Models: []domain.DiscoveredModel{}}
	seen := map[string]bool{}
	for index, line := range strings.Split(string(stdout), "\n") {
		if line == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		if !ok || id == "" || name == "" || !runnerio.LaunchableModelStrings(id, "", name, nil) {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d is not a launchable id and a display name",
				runnerio.ErrModelReportMalformed, index+1)
		}
		if seen[id] {
			return runnerio.ModelReport{}, fmt.Errorf("%w: line %d repeats an id", runnerio.ErrModelReportMalformed, index+1)
		}
		seen[id] = true
		if domain.LineageGroupOf(domain.HarnessClientAntigravityCLI, id) != domain.LineageGroupGoogle {
			continue
		}
		efforts := []string{}
		if effort, ok := domain.AntigravityModelEffort(id); ok {
			efforts = []string{effort}
		}
		report.Models = append(report.Models, domain.DiscoveredModel{ID: id, DisplayName: name, EffortLevels: efforts})
	}
	if err := domain.ValidateDiscoveredModels(report.Models); err != nil {
		return runnerio.ModelReport{}, err
	}
	return report, nil
}
