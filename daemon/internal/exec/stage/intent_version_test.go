package stage

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func goldenIntentForPhase(t *testing.T, ph phase) intent {
	t.Helper()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	spec := cordonSpec(strings.Repeat("a", 40))
	spec.StageInputs = &domain.StageInputSnapshot{
		ID:                  "snap-1",
		InputDigest:         spec.InputDigest,
		SpecificationDigest: spec.SpecDigest,
		PromptPackageDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		PolicyDigest:        spec.PolicyDigest,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
		},
	}
	in := intent{
		InvocationID:   "inv-golden-1",
		RunID:          "run-golden-1",
		Phase:          ph,
		Spec:           spec,
		Seed:           "/seeds/run-golden-1",
		Prompt:         "implement the feature",
		PromptDelivery: PromptFileV8,
		Inputs: durableInputs{
			Specification:           []byte("# Spec\n"),
			PromptPackage:           []byte("You are the writer.\n"),
			Policy:                  []byte(`[{"key":"paths","value":"**"}]`),
			PriorArtifactsPersisted: true,
		},
		Instructions: runnerio.VendorInstructions{
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
		},
		RecordedAt: now,
		CommitDate: now,
	}
	switch ph {
	case phaseRunning:
		in.HandedOver = true
	case phaseExported, phaseImportPending:
		in.HandedOver = true
		in.Export = &releasedExport{
			RecordedAt:      now.Add(time.Minute),
			Dir:             "/runs/run-golden-1/export",
			Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
			Evidence:        export.EvidenceManifest{Version: export.EvidenceManifestVersion, Entries: []export.EvidenceEntry{}},
			ObservedBaseSHA: spec.Base.BaseSHA,
		}
	case phaseCommitted:
		in.HandedOver = true
		in.Result = &exec.StageResult{
			InvocationID: in.InvocationID,
			Status:       exec.StatusFailed,
			Summary:      "writer exited with status 1",
		}
	case phaseLost:
		in.HandedOver = true
	case phaseSeeding:
	}
	return in
}

func TestIntentFormatVersionGoldensAndRefusals(t *testing.T) {
	t.Parallel()
	phases := []phase{
		phaseSeeding,
		phaseRunning,
		phaseExported,
		phaseImportPending,
		phaseCommitted,
		phaseLost,
	}
	for _, ph := range phases {
		t.Run(string(ph), func(t *testing.T) {
			v1Intent := goldenIntentForPhase(t, ph)
			v1Intent.Spec = asStoredIntentClass(v1Intent.Spec)
			v1Bytes, err := json.Marshal(v1Intent)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(v1Bytes, []byte(`"format_version"`)) {
				t.Fatalf("v1 fixture carries format_version: %s", v1Bytes)
			}
			golden.Assert(t, filepath.Join("intent", "v1-"+string(ph)), v1Bytes)

			v2Intent := v1Intent
			v2Intent.FormatVersion = IntentFormatWrite
			v2Bytes, err := json.Marshal(v2Intent)
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, filepath.Join("intent", "v2-"+string(ph)), v2Bytes)

			storedV1, err := os.ReadFile(filepath.Join("testdata", "intent", "v1-"+string(ph)+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			decodedV1, err := decodeIntent(storedV1)
			if err != nil {
				t.Fatalf("decodeIntent(v1-%s): %v", ph, err)
			}
			if decodedV1.FormatVersion != 1 || decodedV1.Phase != ph {
				t.Fatalf("decoded v1 = version %d phase %q, want 1 and %q", decodedV1.FormatVersion, decodedV1.Phase, ph)
			}

			storedV2, err := os.ReadFile(filepath.Join("testdata", "intent", "v2-"+string(ph)+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			decodedV2, err := decodeIntent(storedV2)
			if err != nil {
				t.Fatalf("decodeIntent(v2-%s): %v", ph, err)
			}
			if decodedV2.FormatVersion != IntentFormatWrite || decodedV2.Phase != ph {
				t.Fatalf("decoded v2 = version %d phase %q, want %d and %q", decodedV2.FormatVersion, decodedV2.Phase, IntentFormatWrite, ph)
			}

			d := newTestDriver(t, &stubGate{}, newStubExports())
			if err := d.saveIntent(decodedV1); err != nil {
				t.Fatalf("saveIntent(decoded v1): %v", err)
			}
			written, err := os.ReadFile(d.intentPath(decodedV1.RunID))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(written, storedV2) {
				t.Fatalf("saveIntent upgraded bytes mismatch:\n got: %s\nwant: %s", written, storedV2)
			}
		})
	}

	baseV2, err := os.ReadFile(filepath.Join("testdata", "intent", "v2-running.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for name, mutated := range map[string]struct {
		body    string
		wantSub []string
	}{
		"version zero": {
			body:    strings.Replace(string(baseV2), `"format_version":2`, `"format_version":0`, 1),
			wantSub: []string{"0", "[1, 2]"},
		},
		"negative version": {
			body:    strings.Replace(string(baseV2), `"format_version":2`, `"format_version":-1`, 1),
			wantSub: []string{"-1", "[1, 2]"},
		},
		"future version with unknown field": {
			body:    strings.Replace(string(baseV2), `"format_version":2`, `"format_version":3,"future_field":true`, 1),
			wantSub: []string{"3", "[1, 2]"},
		},
		"null version": {
			body:    strings.Replace(string(baseV2), `"format_version":2`, `"format_version":null`, 1),
			wantSub: []string{"format_version"},
		},
		"string version": {
			body:    strings.Replace(string(baseV2), `"format_version":2`, `"format_version":"2"`, 1),
			wantSub: []string{"format_version"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := decodeIntent([]byte(mutated.body))
			if err == nil {
				t.Fatalf("decodeIntent accepted %s", name)
			}
			for _, sub := range mutated.wantSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("decodeIntent(%s) error = %q, want substring %q", name, err.Error(), sub)
				}
			}
		})
	}
}
