//go:build darwin && cgo

package cordon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// useDesktop is the live test's agent: it acts on the stand-in with the
// system's own capture and input, as a desktop-control run's tools do, and
// types only once the click has arrived.
func useDesktop(spec []byte) int {
	var d probeDesktop
	if err := json.Unmarshal(spec, &d); err != nil {
		fmt.Println("FAIL spec:", err)
		return 2
	}
	p := &probe{out: os.Stdout, desktop: systemDesktop{}}
	p.check(checkCapture, p.captureWindow(d))
	p.check(checkInput, p.clickAndType(d))
	if p.failed {
		return 1
	}
	return 0
}

// TestLiveDesktopRun captures a window, clicks it, and types into it from
// inside a real launch of the desktop class, and reads each one's effect: the
// captured color, and the log the window keeps outside the launch. It is for
// the owner to run at an extra host's console (daemon/README.md). The window
// it captures and types into is its own.
func TestLiveDesktopRun(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_DESKTOP_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_DESKTOP_LIVE_TEST=1 to capture the screen and post input in a real launch")
	}
	f := liveFixture(t)
	class := domain.BackendUncordonedDesktopHostProcess
	b, err := NewForClass(f.cfg, class, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	// This package's tests read no real approvals (TestMain).
	b.facts = readHostFacts
	if err := b.approvalRefusal(class); err != nil {
		t.Fatal(err)
	}
	stand, err := systemWindow{}.start(b.daemonPath, filepath.Join(t.TempDir(), "stand-in.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stand.stop)

	id := fmt.Sprintf("desktop-live-%d-%d", os.Getpid(), time.Now().Unix())
	d := desktopPass{window: stand, spec: probeDesktop{
		Window: stand.window, X: stand.x, Y: stand.y,
		Clicked: filepath.Join(layoutFor(f.cfg.RunsRoot, id).runRoot, "clicked"), Text: standInText,
	}}
	spec, err := json.Marshal(d.spec)
	if err != nil {
		t.Fatal(err)
	}
	stop := d.tellClicked()
	defer stop()
	req := hostRequest(id, "", "desktop", string(spec))
	req.Class = class
	got, err := b.Launch(t.Context(), req)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	transcript, _ := os.ReadFile(got.TranscriptPath)
	if got.ExitCode != 0 || got.EndedBy != EndedByExited {
		stderr, _ := os.ReadFile(got.StderrPath)
		t.Fatalf("the run ended %s, exit %d:\n%s\n%s", got.EndedBy, got.ExitCode, transcript, stderr)
	}
	var pixel rgb
	if _, err := fmt.Sscanf(string(transcript), "pixel %d %d %d", &pixel[0], &pixel[1], &pixel[2]); err != nil {
		t.Fatalf("read the captured pixel: %v:\n%s", err, transcript)
	}
	if err := d.judge(&pixel); err != nil {
		t.Fatal(err)
	}
}
