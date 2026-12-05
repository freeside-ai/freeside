package ward

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

//nolint:paralleltest // Serial: live suite on the shared Apple container runtime; not run in parallel
func TestLiveAntigravityModelDiscovery(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_WARD_LIVE_TEST=1; requires FREESIDE_WARD_AGY_IMAGE (digest-pinned agy image) " +
			"and FREESIDE_WARD_AGY_HOME_VOLUME (a signed-in Antigravity home)")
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
	discovery := AntigravityModelDiscovery{
		Runtime: NewCLIRuntime(bin), Image: image, Gate: &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}},
		Now: func() time.Time { return time.Now().UTC() },
	}
	home := ReviewHome{EnrollmentID: "agy-live/antigravity_cli", Generation: 1, Volume: volume}
	report, err := discovery.Discover(t.Context(), home, "agy-live")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if _, err := report.Catalog(home.EnrollmentID, time.Now()); err != nil {
		t.Fatalf("the report does not form a catalog: %v", err)
	}
	for _, model := range report.Models {
		if domain.LineageGroupOf(domain.HarnessClientAntigravityCLI, model.ID) != domain.LineageGroupGoogle {
			t.Errorf("kept %q, which is not one of Google's models", model.ID)
		}
		t.Logf("%s (%s) efforts %v", model.ID, model.DisplayName, model.EffortLevels)
	}
	t.Logf("build: %s", report.CLIBuild)
}
