package ward

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrModelReportIncomplete = credential.ErrCodexModelReportIncomplete

func DiscoverCodexModels(
	ctx context.Context, rt Runtime, image string, probe LineupProbeCredential, authorize RuntimeResourceAuthorizer, scratchParent string,
) (ModelReport, error) {
	out, err := ProbeLineupImage(ctx, rt, LineupProbe{
		Harness: domain.HarnessClientCodexCLI, Image: image, Initialize: true, Shape: LineupProbeWord,
		Credential: probe, ScratchParent: scratchParent,
	}, authorize)
	if err != nil {
		return ModelReport{}, err
	}
	return DecodeCodexModelReport(out, probe)
}

func DecodeCodexModelReport(out LineupProbeOutput, probe LineupProbeCredential) (ModelReport, error) {
	return credential.DecodeCodexModelReport(out.Stdout, out.Version, out.ExitStatus, probe.mode, probe.body)
}
