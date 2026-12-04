package ward

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveAntigravityUsage(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_WARD_LIVE_TEST=1; requires FREESIDE_WARD_AGY_IMAGE (digest-pinned agy image) " +
			"and FREESIDE_WARD_AGY_HOME_VOLUME (a signed-in Antigravity home); see daemon/README.md")
	}
	image := os.Getenv("FREESIDE_WARD_AGY_IMAGE")
	if !strings.Contains(image, "@sha256:") {
		t.Fatal("FREESIDE_WARD_AGY_IMAGE must be digest pinned")
	}
	volume := os.Getenv("FREESIDE_WARD_AGY_HOME_VOLUME")
	if volume == "" {
		t.Fatal("FREESIDE_WARD_AGY_HOME_VOLUME is required")
	}
	bin, err := exec.LookPath("container")
	if err != nil {
		t.Fatal(err)
	}
	request := UsageCollectionRequest{
		Enrollment: domain.ClientEnrollment{
			ID: "agy-live/antigravity_cli", AuthIdentityID: "agy-live",
			HarnessClient: domain.HarnessClientAntigravityCLI,
		},
		Generation: 1,
	}
	collector := AntigravityUsageCollector{
		Runtime: NewCLIRuntime(bin), Image: image, Gate: &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}},
		HomeVolume: func(_ context.Context, _ domain.ClientEnrollmentID, _ int) (string, error) {
			return volume, nil
		},
		Now: func() time.Time { return time.Now().UTC() },
	}
	got, err := collector.CollectUsage(t.Context(), request)
	if err != nil {
		t.Fatalf("CollectUsage: %v", err)
	}
	if got.Availability != domain.AvailabilitySupported || len(got.Windows) == 0 {
		t.Fatalf("collection = %+v, want supported with at least one Gemini window", got)
	}
	for _, reading := range got.Windows {
		if err := reading.Validate(); err != nil {
			t.Errorf("%s does not validate: %v", reading.Window, err)
		}
		t.Logf("%s used %d%%, resets %v", reading.Window, *reading.UsedPercent, reading.ResetsAt)
	}
	t.Logf("detail: %s", got.Detail)
}
