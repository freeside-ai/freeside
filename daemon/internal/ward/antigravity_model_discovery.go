package ward

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	antigravityModelsHoldWindow = 10 * time.Minute
	antigravityModelsMarker     = "freeside-agy-models-list"
)

var antigravityModelsScript = fmt.Sprintf("%s --version || exit\necho %s\nexec %s models\n",
	antigravityBinary, antigravityModelsMarker, antigravityBinary)

var antigravityModelsGuest = antigravityGuest{
	role: wardname.AgyModels, label: "Antigravity model discovery guest",
	command:   []string{"/bin/sh", "-c", antigravityModelsScript},
	networked: true, timeout: antigravityGuestTimeout,
}

var ErrAntigravityModelListNotApproved = fmt.Errorf(
	"no standing approval on this Antigravity sign-in names a model list (%s); approve one to discover its models",
	domain.AntigravityCallModelList)

type AntigravityModelDiscovery struct {
	Runtime   AttachedRuntime
	Image     string
	Gate      CLIHeldHomeGate
	Authorize RuntimeResourceAuthorizer
	Release   RuntimeResourceReleaser
	Now       func() time.Time
	Logger    *slog.Logger
	config    Config
}

func (d AntigravityModelDiscovery) Discover(
	ctx context.Context, home ReviewHome, identity domain.AuthIdentityID,
) (ModelReport, error) {
	if err := d.validate(home, identity); err != nil {
		return ModelReport{}, err
	}
	out, err := runHeldAntigravityGuest(ctx, antigravityHeldGuestCall{
		runtime: d.Runtime, image: d.Image, gate: d.Gate, authorize: d.Authorize, release: d.Release,
		now: d.Now, logger: d.Logger, config: d.config,
		home: home, identity: identity, kind: domain.AntigravityCallModelList,
		notApproved: ErrAntigravityModelListNotApproved, holder: "model-discovery", window: antigravityModelsHoldWindow,
		purpose: "a model list", guest: antigravityModelsGuest,
	})
	if err != nil {
		return ModelReport{}, err
	}
	stdout, stderr := out.stdout.Bytes(), out.stderr.Bytes()
	switch {
	case out.status == 1 && (bytes.Contains(stdout, []byte(antigravitySignedOutPhrase)) ||
		bytes.Contains(stderr, []byte(antigravitySignedOutPhrase))):
		return ModelReport{}, errAntigravityHomeSignedOut
	case out.status != 0:
		return ModelReport{}, fmt.Errorf("%w: the model list guest exited %d", ErrModelReportRefused, out.status)
	case out.stdout.Truncated():
		return ModelReport{}, fmt.Errorf("%w: the list is longer than Freeside reads", ErrModelReportMalformed)
	}
	return DecodeAntigravityModelReport(stdout)
}

func (d AntigravityModelDiscovery) validate(home ReviewHome, identity domain.AuthIdentityID) error {
	switch {
	case d.Runtime == nil || d.Gate == nil || d.Now == nil:
		return fmt.Errorf("%w: Antigravity model discovery needs its runtime, home gate, and clock", ErrInvalidConfig)
	case !digestPinnedImagePattern.MatchString(d.Image) || !cliSafe(d.Image):
		return fmt.Errorf("%w: the agy image must be a digest-pinned reference", ErrInvalidConfig)
	case identity == "":
		return fmt.Errorf("%w: Antigravity enrollment %s names no identity", ErrInvalidConfig, home.EnrollmentID)
	}
	return home.validate()
}

func DecodeAntigravityModelReport(stdout []byte) (ModelReport, error) {
	if !utf8.Valid(stdout) {
		return ModelReport{}, fmt.Errorf("%w: the output is not UTF-8", ErrModelReportMalformed)
	}
	lines := strings.Split(string(stdout), "\n")
	at := slices.Index(lines, antigravityModelsMarker)
	if at < 0 {
		return ModelReport{}, fmt.Errorf("%w: the output carries no model list", ErrModelReportMalformed)
	}
	report := ModelReport{
		CLIBuild: firstLine([]byte(strings.Join(lines[:at], "\n"))),
		Models:   []domain.DiscoveredModel{},
	}
	if report.CLIBuild == "" {
		return ModelReport{}, fmt.Errorf("%w: the CLI printed no version", ErrModelReportMalformed)
	}
	seen := map[string]bool{}
	for index, line := range lines[at+1:] {
		if line == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		if !ok || id == "" || name == "" || !launchableModelStrings(id, "", name, nil) {
			return ModelReport{}, fmt.Errorf("%w: line %d is not a launchable id and a display name",
				ErrModelReportMalformed, index+1)
		}
		if seen[id] {
			return ModelReport{}, fmt.Errorf("%w: line %d repeats an id", ErrModelReportMalformed, index+1)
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
		return ModelReport{}, err
	}
	return report, nil
}
