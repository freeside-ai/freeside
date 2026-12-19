package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

type placedRoom struct {
	*recordingRoom
	placement Placement
}

func (r placedRoom) Placement() Placement { return r.placement }

const zeroDigest domain.Digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

var cordonedOnDaemonHost = Placement{
	IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
}

func TestVerifyStampsPlacementGolden(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(
		t,
		map[string]string{"main.go": "package main\n"},
		[]importer.Change{{Path: "main.go", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"}},
	)
	opts.Rooms = imageRooms(placedRoom{recordingRoom: room, placement: cordonedOnDaemonHost})
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	for i, step := range res.Steps {
		if step.placement() != cordonedOnDaemonHost {
			t.Errorf("step %d placement = %+v, want %+v", i, step.placement(), cordonedOnDaemonHost)
		}
	}
	golden.Assert(t, "verify_report_placed", res.Evidence[0].Content)
	if _, err := ParseReport(res.Evidence[0].Content); err != nil {
		t.Fatalf("rejected the verifier's own placed report: %v", err)
	}
}

func TestVerifyRefusesInvalidPlacement(t *testing.T) {
	t.Parallel()
	for name, placement := range map[string]Placement{
		"no host":       {IsolationClass: domain.BackendCordonedHostProcess},
		"unknown class": {IsolationClass: "linux_vm", ExecutionHostID: domain.DaemonHostID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
			opts.Rooms = imageRooms(placedRoom{recordingRoom: room, placement: placement})
			if _, err := Verify(context.Background(), checkout, opts); err == nil {
				t.Fatal("verified in a room with an invalid placement")
			}
		})
	}
}

func TestReportsPlacedOnARetiredClassStillParse(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/verify_report_placed.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, retired := range []domain.RunnerBackendClass{
		domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCredentialFreeHostVerification,
	} {
		stored := bytes.ReplaceAll(raw, []byte(domain.BackendCordonedHostProcess), []byte(retired))
		report, err := ParseReport(stored)
		if err != nil {
			t.Fatalf("report placed on %s: %v", retired, err)
		}
		if got := report.Steps[0].placement().IsolationClass; got != retired {
			t.Errorf("step placed on %s, want %s", got, retired)
		}
	}
}

func TestParseReportPlacement(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/verify_report_placed.golden")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseReport(raw); err != nil {
		t.Fatalf("rejected the verifier's own placed report: %v", err)
	}
	for name, mutate := range map[string]func(*Step){
		"class only":    func(s *Step) { s.ExecutionHostID = "" },
		"host only":     func(s *Step) { s.IsolationClass = "" },
		"unknown class": func(s *Step) { s.IsolationClass = "linux_vm" },
		"not applicable": func(s *Step) {
			s.NotApplicable = &NotApplicableProof{RuleDigest: zeroDigest, ChangesDigest: zeroDigest}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rep, err := ParseReport(raw)
			if err != nil {
				t.Fatal(err)
			}
			mutate(&rep.Steps[0])
			if rep.Steps[0].NotApplicable != nil {
				rep.Steps[0].ExitCode, rep.Steps[0].OutputTruncated = 0, false
			}
			encoded, err := json.MarshalIndent(rep, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseReport(append(encoded, '\n')); err == nil {
				t.Fatal("accepted an invalid placement")
			}
		})
	}
}
