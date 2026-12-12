package runnerio

import (
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrNoModelReport                = errors.New("the CLI did not answer the initialize request")
	ErrModelReportRefused           = errors.New("the CLI refused the model discovery request")
	ErrModelReportMalformed         = errors.New("the CLI's model discovery answer is malformed")
	ErrModelReportCarriesCredential = errors.New("the CLI's model discovery output carries the credential")
)

type ModelReport struct {
	CLIBuild string
	Models   []domain.DiscoveredModel
}

func (r ModelReport) Catalog(
	enrollment domain.ClientEnrollmentID, observedAt time.Time,
) (domain.DiscoveredModelCatalog, error) {
	catalog := domain.DiscoveredModelCatalog{
		EnrollmentID: enrollment, HarnessBuild: r.CLIBuild, ObservedAt: observedAt.UTC(), Models: r.Models,
	}
	if err := catalog.Validate(); err != nil {
		return domain.DiscoveredModelCatalog{}, err
	}
	return catalog, nil
}

func ReportCarriesSecret(report ModelReport, secrets [][]byte) bool {
	fields := []string{report.CLIBuild}
	for _, model := range report.Models {
		fields = append(fields, model.ID, model.DisplayName)
		if model.ResolvedModel != nil {
			fields = append(fields, *model.ResolvedModel)
		}
		fields = append(fields, model.EffortLevels...)
	}
	for _, field := range fields {
		if CarriesAnySecretRun([]byte(field), secrets) {
			return true
		}
	}
	return false
}

func LaunchableModelStrings(id, resolvedModel, displayName string, efforts []string) bool {
	if !LaunchOptionValue(id) || !LaunchOptionValue(resolvedModel) {
		return false
	}
	for _, level := range efforts {
		if !LaunchOptionValue(level) {
			return false
		}
	}
	return len(displayName) <= 256 && !strings.ContainsFunc(displayName, func(r rune) bool { return !unicode.IsGraphic(r) })
}

func LaunchOptionValue(v string) bool {
	return len(v) <= 256 && !strings.HasPrefix(v, "-") &&
		!strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}
