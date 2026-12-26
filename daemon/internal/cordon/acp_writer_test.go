package cordon

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type writerInputs struct{}

func (writerInputs) OpenContext(context.Context, domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("png")), nil
}

func writerRequest(runID string) AntigravityWriterRequest {
	prompt := []byte("# Instructions\n\n# Work\n")
	inputs := []runnerio.InputFile{{Name: "task/shot.png", Digest: domain.Digest(contentaddr.Sum([]byte("png"))), SizeBytes: 3}}
	return AntigravityWriterRequest{
		Launch: runnerio.ACPWriterLaunch{
			InvocationID: "inv-1", RunID: runID, WorkflowRunID: "workflow-1",
			AdmissionID: domain.Digest(contentaddr.Sum([]byte("admission"))),
			Base:        domain.BaseRevision{Repo: "owner/repo", RepositoryID: 7, BaseRef: "refs/heads/main", BaseSHA: request(runID).BaseSHA},
			Host:        domain.DaemonHostID, Class: domain.BackendCordonedHostProcess,
			Harness: domain.HarnessClientAntigravityCLI, Model: "gemini-4-neon", Effort: "high",
			PromptDelivery: runnerio.AntigravityACPPromptDelivery, PromptDigest: domain.Digest(contentaddr.Sum(prompt)),
			InputsDigest: runnerio.InputFilesDigest(inputs),
		},
		Prompt: prompt, Home: NewAntigravityHome(), Inputs: inputs, InputBlobs: writerInputs{},
	}
}

func writerEvidence(launch runnerio.ACPWriterLaunch, exitCode int) runnerio.ACPWriterEvidence {
	return runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: launch, End: ACPWriterEnd(EndedByExited, exitCode),
		SignedOut: new(false),
		Relay:     acp.Result{Turns: []acp.TurnResult{{Ordinal: 1, Outcome: acp.OutcomeCompleted, StopReason: "end_turn"}}},
	}
}

func writerExportRequest(launch runnerio.ACPWriterLaunch) ExportRequest {
	req := exportRequest(launch.RunID)
	req.Writer = &launch
	return req
}

func TestAntigravityWriterRefusesABadRequestBeforeItsRun(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b, _, home := antigravityBackend(t, cfg, func(_ processSpec, p *fakeProcess) {
			t.Error("the CLI started")
			p.exit(0)
		})
		for name, edit := range map[string]func(*AntigravityWriterRequest){
			"no launch":             func(r *AntigravityWriterRequest) { r.Launch = runnerio.ACPWriterLaunch{} },
			"a run id path":         func(r *AntigravityWriterRequest) { r.Launch.RunID = "../run-1" },
			"no home":               func(r *AntigravityWriterRequest) { r.Home = AntigravityHome{} },
			"another prompt":        func(r *AntigravityWriterRequest) { r.Prompt = []byte("other work") },
			"no input files":        func(r *AntigravityWriterRequest) { r.Inputs = nil },
			"no input contents":     func(r *AntigravityWriterRequest) { r.InputBlobs = nil },
			"an unreadable pattern": func(r *AntigravityWriterRequest) { r.ProtectedPaths = []string{"["} },
			"an unproved class":     func(r *AntigravityWriterRequest) { r.RequireProof = true },
		} {
			req := governedWriterRequest(t, "run-1", home)
			edit(&req)
			if _, err := b.AntigravityWriter(t.Context(), req); err == nil {
				t.Errorf("%s: no refusal", name)
			}
		}
		if exists(t, layoutFor(cfg.RunsRoot, "run-1").ctl) {
			t.Error("a refused writer created its run")
		}
	})
}

func TestNoACPResultExportsALaunch(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, l layout, launch runnerio.ACPWriterLaunch){
		"proven": func(t *testing.T, l layout, launch runnerio.ACPWriterLaunch) {
			if err := writeRecord(l.acpWriterResult, writerEvidence(launch, 0)); err != nil {
				t.Fatal(err)
			}
		},
		"missing": func(*testing.T, layout, runnerio.ACPWriterLaunch) {},
		"another launch's": func(t *testing.T, l layout, launch runnerio.ACPWriterLaunch) {
			launch.AdmissionID = domain.Digest(contentaddr.Sum([]byte("another admission")))
			if err := writeRecord(l.acpWriterResult, writerEvidence(launch, 0)); err != nil {
				t.Fatal(err)
			}
		},
		"malformed": func(t *testing.T, l layout, _ runnerio.ACPWriterLaunch) {
			if err := os.WriteFile(l.acpWriterResult, []byte(`{"version":`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a read-only session's": func(t *testing.T, l layout, launch runnerio.ACPWriterLaunch) {
			session := acpResultRecord{
				Version: acpResultVersion, RunID: launch.RunID, Relay: writerEvidence(launch, 0).Relay,
			}
			if err := writeRecord(l.acpWriterResult, session); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				const id = "run-writer"
				launch, l := writerRequest(id).Launch, layoutFor(cfg.RunsRoot, id)
				b := launched(t, cfg, id, agentWriting(0, writingAChange(t)))
				plant(t, l, launch)
				want := runnerio.ErrACPWriterUnproven
				if name == "proven" {
					want = ErrNotExportable
				}
				if _, err := b.Export(t.Context(), writerExportRequest(launch)); !errors.Is(err, want) {
					t.Errorf("Export = %v, want %v", err, want)
				}
				if exists(t, l.export) {
					t.Error("a refused export left a directory")
				}
			})
		})
	}
}

func TestALegacyExportRefusesARunHoldingAWritersResult(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		const id = "run-writer"
		b := launched(t, cfg, id, agentWriting(0, writingAChange(t)))
		if err := writeRecord(layoutFor(cfg.RunsRoot, id).acpWriterResult, writerEvidence(writerRequest(id).Launch, 0)); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Export(t.Context(), exportRequest(id)); !errors.Is(err, runnerio.ErrACPWriterUnproven) {
			t.Fatalf("Export = %v, want ErrACPWriterUnproven", err)
		}
		mixed := writerExportRequest(writerRequest("run-other").Launch)
		mixed.RunID = id
		if _, err := b.Export(t.Context(), mixed); err == nil || errors.Is(err, ErrNotExportable) {
			t.Fatalf("an export naming another run's launch = %v, want a refusal of the request", err)
		}
	})
}

func TestRecoveryCarriesAFailedWritersResult(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		const id = "run-writer"
		host := newFakeHost()
		finished(t, cfg, host, id, 3)
		b := fakeBackend(t, cfg, &fakeLauncher{host: host})
		launch := writerRequest(id).Launch
		evidence := writerEvidence(launch, 3)
		evidence.SignedOut = new(true)
		if err := writeRecord(layoutFor(cfg.RunsRoot, id).acpWriterResult, evidence); err != nil {
			t.Fatal(err)
		}
		res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(launch)})
		if err != nil || res.Outcome != RecoveryFailed || res.Writer == nil || !*res.Writer.SignedOut {
			t.Fatalf("Recover = %+v, %v; want the failed end with its signed-out result", res, err)
		}
		launch.Model = "gemini-4-pro"
		if _, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(launch)}); !errors.Is(err, runnerio.ErrACPWriterUnproven) {
			t.Fatalf("Recover for another model = %v, want ErrACPWriterUnproven", err)
		}
	})
}

func TestAReleasedExportReplaysOnlyForTheWriterItRecords(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		const id = "run-writer"
		l, launch := layoutFor(cfg.RunsRoot, id), writerRequest(id).Launch
		b := launched(t, cfg, id, agentWriting(0, writingAChange(t)))
		if _, err := b.Export(t.Context(), exportRequest(id)); err != nil {
			t.Fatalf("Export: %v", err)
		}
		if err := b.AuthenticateReleasedExport(t.Context(), id, l.export, &launch); !errors.Is(err, ErrExportUnauthenticated) {
			t.Fatalf("a legacy record for a writer = %v, want ErrExportUnauthenticated", err)
		}

		var rec exportRecord
		if err := readRecord(l.exportRecord, &rec); err != nil {
			t.Fatal(err)
		}
		evidence := writerEvidence(launch, 0)
		rec.Writer = &evidence
		if err := os.Remove(l.exportRecord); err != nil {
			t.Fatal(err)
		}
		if err := writeRecord(l.exportRecord, rec); err != nil {
			t.Fatal(err)
		}
		if err := b.AuthenticateReleasedExport(t.Context(), id, l.export, &launch); err != nil {
			t.Fatalf("the recorded writer: %v", err)
		}
		res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(launch)})
		if err != nil || res.Outcome != RecoveryExported || res.Writer == nil || res.Writer.Launch != launch || res.Export.Writer == nil {
			t.Fatalf("Recover = %+v, %v; want the export with its recorded result", res, err)
		}
		changed := launch
		changed.AdmissionID = domain.Digest(contentaddr.Sum([]byte("another admission")))
		for name, writer := range map[string]*runnerio.ACPWriterLaunch{"a changed admission": &changed, "no writer": nil} {
			if err := b.AuthenticateReleasedExport(t.Context(), id, l.export, writer); !errors.Is(err, ErrExportUnauthenticated) {
				t.Errorf("%s = %v, want ErrExportUnauthenticated", name, err)
			}
		}
	})
}
