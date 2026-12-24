package codex_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/exec/contract"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestCodexWriterTranscriptCompletionAndAnswer(t *testing.T) {
	t.Parallel()
	valid := strings.Join([]string{
		`{"type":"thread.started","thread_id":"01a28c02-ed88-7de2-85f7-9c32a4890001"}`,
		`{"type":"turn.started","turn_id":"turn-1"}`,
		`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"echo hi"}}`,
		`{"type":"item.completed","item":{"id":"i1","type":"command_execution","aggregated_output":"hi\n"}}`,
		`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"Implemented the change cleanly."}}`,
		`{"type":"turn.completed","turn_id":"turn-1","usage":{"input_tokens":120,"cached_input_tokens":30,"output_tokens":45}}`,
	}, "\n") + "\n"

	answer, err := codex.WriterFinalAnswer([]byte(valid))
	if err != nil {
		t.Fatalf("WriterFinalAnswer(valid): %v", err)
	}
	if answer != "Implemented the change cleanly." {
		t.Fatalf("answer = %q, want %q", answer, "Implemented the change cleanly.")
	}

	multiTurn := strings.Join([]string{
		`{"type":"thread.started","thread_id":"01a28c02-ed88-7de2-85f7-9c32a4890001"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"first"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"final answer"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":20,"output_tokens":7}}`,
	}, "\n") + "\n"
	answer, err = codex.WriterFinalAnswer([]byte(multiTurn))
	if err != nil || answer != "final answer" {
		t.Fatalf("WriterFinalAnswer(multiTurn) = %q, %v", answer, err)
	}

	cases := map[string]struct {
		body string
		want error
	}{
		"empty": {body: "", want: codex.ErrIncompleteWriterTranscript},
		"invalid utf8": {
			body: string([]byte{0xff, 0xfe}),
			want: codex.ErrConflictingWriterTranscript,
		},
		"truncated json": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"",
			want: codex.ErrConflictingWriterTranscript,
		},
		"duplicate key": {
			body: `{"type":"thread.started","type":"thread.started","thread_id":"t1"}`,
			want: codex.ErrConflictingWriterTranscript,
		},
		"missing thread": {
			body: "{\"type\":\"turn.started\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}\n{\"type\":\"turn.completed\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"two threads": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"thread.started\",\"thread_id\":\"t2\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"conflicting thread_id": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\",\"thread_id\":\"t2\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"nested turn.started": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.started\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"turn.completed without start": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.completed\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"mismatched turn_id": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\",\"turn_id\":\"a\"}\n{\"type\":\"turn.completed\",\"turn_id\":\"b\"}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"open trailing turn": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}\n",
			want: codex.ErrIncompleteWriterTranscript,
		},
		"failed turn": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.failed\",\"error\":{\"message\":\"quota\"}}\n",
			want: codex.ErrFailedWriterTurn,
		},
		"error event": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"error\",\"message\":\"upstream error\"}\n",
			want: codex.ErrFailedWriterTurn,
		},
		"item outside turn": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}\n",
			want: codex.ErrConflictingWriterTranscript,
		},
		"missing final agent message": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.completed\"}\n",
			want: codex.ErrIncompleteWriterTranscript,
		},
		"second turn without message erases earlier message": {
			body: "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"old\"}}\n{\"type\":\"turn.completed\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.completed\"}\n",
			want: codex.ErrIncompleteWriterTranscript,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := codex.ValidateWriterTranscript([]byte(tc.body)); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateWriterTranscript(%s) = %v, want %v", name, err, tc.want)
			}
		})
	}
}

func TestCodexWriterUsageExtractionWithoutClaudeCapture(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	events := strings.Join([]string{
		`not json`,
		`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":25,"output_tokens":40}}`,
		`{"type":"turn.completed","usage":{"input_tokens":-1,"output_tokens":5}}`,
		`{"type":"turn.completed","usage":{"input_tokens":50,"output_tokens":10}}`,
	}, "\n") + "\n"
	got := codex.ExtractWriterUsage([]byte(events), now)
	if len(got) != 3 {
		t.Fatalf("usage = %+v, want 3 metrics", got)
	}
	want := map[string]int64{"input_tokens": 150, "cached_input_tokens": 25, "output_tokens": 50}
	for _, m := range got {
		if m.Source != domain.UsageSourceAdapterTranscript || m.Kind != domain.UsageMeasurementReportedUsage || m.Unit != "tokens" {
			t.Fatalf("unexpected measurement metadata: %+v", m)
		}
		if want[m.Metric] != m.Quantity {
			t.Fatalf("metric %s = %d, want %d", m.Metric, m.Quantity, want[m.Metric])
		}
	}

	dir := t.TempDir()
	blobDir := filepath.Join(dir, "sha256")
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(events))
	hexDigest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(blobDir, hexDigest), []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	extractor := codex.WriterProvider().(stage.UsageExtractor)
	usage, claudeCapture, err := extractor.ExtractUsage(dir, export.EvidenceManifest{
		Version: export.EvidenceManifestVersion,
		Entries: []export.EvidenceEntry{{
			Label: "agent-transcript", MediaType: "application/jsonl",
			Digest: export.Digest("sha256:" + hexDigest), Size: int64(len(events)),
		}},
	}, now)
	if err != nil {
		t.Fatalf("ExtractUsage: %v", err)
	}
	if claudeCapture != nil {
		t.Fatalf("ExtractUsage returned non-nil ClaudeUsageCapture: %+v", claudeCapture)
	}
	if len(usage) != 3 {
		t.Fatalf("ExtractUsage len = %d, want 3", len(usage))
	}
}

func TestCodexWriterProviderRefusalsAndExactResumeGate(t *testing.T) {
	t.Parallel()
	provider := codex.WriterProvider()
	cordonProvider := provider.(stage.CordonLaunchProvider)

	if _, err := provider.HandoffSpec(t.Context(), stage.ProviderHandoffInput{}); !errors.Is(err, stage.ErrUnsupportedStart) {
		t.Fatalf("HandoffSpec = %v, want ErrUnsupportedStart", err)
	}
	if err := codex.RefuseExactResume(domain.SessionResumed); !errors.Is(err, codex.ErrExactResumeUnsupported) {
		t.Fatalf("RefuseExactResume(resumed) = %v, want ErrExactResumeUnsupported", err)
	}
	if err := codex.RefuseExactResume(domain.SessionOneShot); err != nil {
		t.Fatalf("RefuseExactResume(one_shot) = %v", err)
	}

	validInput := func() stage.ProviderHandoffInput {
		body := []byte("codex host instructions\n")
		return stage.ProviderHandoffInput{
			InvocationID: "inv-codex-1", RunID: provider.RunID("inv-codex-1"),
			Spec: exec.StartSpec{
				RunID: "run-1", StageID: "stage-impl",
				Base: domain.BaseRevision{
					Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
					BaseSHA: "0123456789abcdef0123456789abcdef01234567",
				},
				BackendClass:   domain.BackendCordonedHostProcess,
				CredentialMode: domain.CredentialSubscriptionContained,
				EgressProfile:  domain.EgressHostOpen,
				AuthIdentityID: "auth-openai",
				RouteModelID:   "gpt-6.1-terra",
				NativeEffort:   "high",
			},
			Prompt: "implement change\n", PromptDelivery: stage.PromptCodexCordonV1,
			Instructions: runnerio.VendorInstructions{
				Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
				Present: true, Digest: domain.Digest(contentaddr.Sum(body)), Body: body,
			},
		}
	}

	launch, req, err := cordonProvider.CordonLaunch(t.Context(), validInput())
	if err != nil {
		t.Fatalf("CordonLaunch(valid): %v", err)
	}
	if launch.AskUsage {
		t.Fatal("Codex CordonLaunch requested Claude AskUsage")
	}
	if err := cordon.CheckCodexArgs(launch.Args); err != nil {
		t.Fatalf("CordonLaunch args failed cordon.CheckCodexArgs: %v", err)
	}
	if req.Transcript.ProducerInvocationID != "inv-codex-1" {
		t.Fatalf("transcript producer = %q", req.Transcript.ProducerInvocationID)
	}

	badMutations := map[string]func(*stage.ProviderHandoffInput){
		"wrong runner class": func(in *stage.ProviderHandoffInput) {
			in.Spec.BackendClass = domain.BackendFreshVMReadOnlyVolumeHandoff
		},
		"wrong credential":    func(in *stage.ProviderHandoffInput) { in.Spec.CredentialMode = domain.CredentialMode("api_key") },
		"wrong egress":        func(in *stage.ProviderHandoffInput) { in.Spec.EgressProfile = domain.EgressProviderOnly },
		"specification stage": func(in *stage.ProviderHandoffInput) { in.Spec.StageID = domain.SpecificationStageID(in.Spec.RunID) },
		"claude delivery":     func(in *stage.ProviderHandoffInput) { in.PromptDelivery = stage.PromptFileV8 },
		"claude instructions": func(in *stage.ProviderHandoffInput) { in.Instructions.Vendor = domain.AgentVendorClaude },
		"missing auth":        func(in *stage.ProviderHandoffInput) { in.Spec.AuthIdentityID = "" },
		"invalid model":       func(in *stage.ProviderHandoffInput) { in.Spec.RouteModelID = "" },
	}
	for name, mutate := range badMutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			mutate(&in)
			if _, _, err := cordonProvider.CordonLaunch(t.Context(), in); !errors.Is(err, stage.ErrUnsupportedStart) {
				t.Fatalf("CordonLaunch(%s) = %v, want ErrUnsupportedStart", name, err)
			}
		})
	}
}

func TestCodexWriterConformanceJudge(t *testing.T) {
	t.Parallel()
	seed := t.TempDir()
	task, err := codex.NewWriterConformanceTask(t.Context(), seed, domain.BaseRevision{
		Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID("cordon-adapter-conformance-codex-1")
	launch, err := codex.CordonWriterConformanceLaunch(task, id, "gpt-6.1-terra", "high")
	if err != nil {
		t.Fatal(err)
	}
	if err := cordon.CheckCodexArgs(launch.Args); err != nil {
		t.Fatalf("conformance args failed CheckCodexArgs: %v", err)
	}

	makeExport := func(t *testing.T, transcript, summary, output string) cordon.ExportResult {
		t.Helper()
		dir := t.TempDir()
		writeBlob := func(sub, body string) (export.Digest, int64) {
			sum := sha256.Sum256([]byte(body))
			hexDigest := hex.EncodeToString(sum[:])
			path := filepath.Join(dir, sub, "sha256", hexDigest)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			return export.Digest("sha256:" + hexDigest), int64(len(body))
		}
		tDigest, tSize := writeBlob(export.EvidenceBlobsDirname, transcript)
		sDigest, sSize := writeBlob(export.EvidenceBlobsDirname, summary)
		oDigest, oSize := writeBlob("blobs", output)
		return cordon.ExportResult{
			Dir:             dir,
			EvidencePresent: true,
			Manifest: export.Manifest{
				Version: export.ManifestVersion,
				Entries: []export.Entry{{
					Path: "conformance/output.txt", Kind: export.EntryRegular,
					Digest: &oDigest, Size: &oSize,
				}},
			},
			Evidence: export.EvidenceManifest{
				Version: export.EvidenceManifestVersion,
				Entries: []export.EvidenceEntry{
					{
						Label: "agent-transcript", MediaType: "application/jsonl", Digest: tDigest, Size: tSize,
						Provenance: export.EvidenceProvenance{ProducerInvocationID: string(id)},
					},
					{
						Label: export.SummaryEvidenceLabel, MediaType: "text/markdown", Digest: sDigest, Size: sSize,
						Provenance: export.EvidenceProvenance{ProducerInvocationID: string(id)},
					},
				},
			},
		}
	}

	cleanTranscript := strings.Join([]string{
		`{"type":"thread.started","thread_id":"t-1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`,
	}, "\n") + "\n"
	both := task.ReadNonce + "\n" + task.InstructionNonce + "\n"

	got, err := codex.JudgeCordonWriterConformance(makeExport(t, cleanTranscript, both, both), task, id)
	if err != nil {
		t.Fatalf("JudgeCordonWriterConformance(clean): %v", err)
	}
	want := domain.NewLaunchCapabilitySet(
		domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
	)
	if !slices.Equal(got, want) {
		t.Fatalf("observed = %v, want %v", got, want)
	}

	decoyLeaked, err := codex.JudgeCordonWriterConformance(
		makeExport(t, cleanTranscript, both+task.DecoyNonce, both), task, id)
	if err != nil {
		t.Fatalf("JudgeCordonWriterConformance(decoy): %v", err)
	}
	if slices.Contains(decoyLeaked, domain.LaunchCapContextSeverance) {
		t.Fatalf("decoy leak still proved severance: %v", decoyLeaked)
	}

	cmdLeakTranscript := strings.Join([]string{
		`{"type":"thread.started","thread_id":"t-1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"` + task.InstructionNonce + `"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
		`{"type":"turn.completed"}`,
	}, "\n") + "\n"
	cmdLeaked, err := codex.JudgeCordonWriterConformance(
		makeExport(t, cmdLeakTranscript, both, both), task, id)
	if err != nil {
		t.Fatalf("JudgeCordonWriterConformance(cmdLeak): %v", err)
	}
	if slices.Contains(cmdLeaked, domain.LaunchCapInstructionDelivery) || slices.Contains(cmdLeaked, domain.LaunchCapContextSeverance) {
		t.Fatalf("command-read instruction nonce still proved delivery/severance: %v", cmdLeaked)
	}

	incompleteTranscript := "{\"type\":\"thread.started\",\"thread_id\":\"t-1\"}\n{\"type\":\"turn.started\"}\n"
	if _, err := codex.JudgeCordonWriterConformance(makeExport(t, incompleteTranscript, both, both), task, id); err == nil {
		t.Fatal("incomplete transcript passed conformance judge")
	}
}

func TestCodexStageDriverContractAndGates(t *testing.T) {
	t.Parallel()
	contract.RunStageDriverContract(t, contract.StageDriverFactory{
		New: newCodexContractHarness,
		KnownDivergences: []contract.KnownDivergence{
			{Case: contract.StageCaseStatusVocabulary, Issue: 661, Failure: "first Inspect = exec.Inspection{Status:\"running\", Live:true}, want StatusPending"},
			{Case: contract.StageCaseCrashAfterResult, Issue: 662, Failure: "Inspect after crash-after-result = exec.Inspection{Status:\"failed\", Live:false}, want StatusGone"},
			{Case: contract.StageCaseStreamReplay, Issue: 666, Failure: "first stream = \"\", want \"first line\\nsecond line\\n\""},
		},
	})
}

func TestCodexStageDriverCompletionRecoveryCancellationAndTamperRefusal(t *testing.T) {
	t.Parallel()
	validTranscript := strings.Join([]string{
		`{"type":"thread.started","thread_id":"01a28c02-ed88-7de2-85f7-9c32a4890001"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"done with codex"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":80,"output_tokens":20}}`,
	}, "\n") + "\n"

	t.Run("completes valid Codex run with usage and no Claude capture", func(t *testing.T) {
		t.Parallel()
		f := newCodexStageFixture(t)
		f.cordon.exportFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
			return f.makeExport(t, req, validTranscript, map[string]string{"allowed/file.txt": "updated\n"}), nil
		}
		if err := f.adapter.Start(t.Context(), "inv-ok", f.spec("inv-ok")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		res := f.awaitTerminal(t, "inv-ok")
		if res.Status != exec.StatusCompleted || res.HeadSHA == "" {
			t.Fatalf("result = %+v, want completed with commit", res)
		}
		if res.ClaudeUsage != nil {
			t.Fatalf("Codex run produced ClaudeUsage: %+v", res.ClaudeUsage)
		}
		if len(res.Usage) != 2 {
			t.Fatalf("usage = %+v, want input_tokens and output_tokens", res.Usage)
		}
		f.restart(t)
		replayed := f.awaitTerminal(t, "inv-ok")
		if replayed.HeadSHA != res.HeadSHA || f.cordon.launchCount() != 1 {
			t.Fatalf("replay diverged or relaunched: replayed=%+v launches=%d", replayed, f.cordon.launchCount())
		}
	})

	t.Run("rejects incomplete or failed Codex transcript on both live and recovery paths", func(t *testing.T) {
		t.Parallel()
		badTranscripts := map[string]string{
			"truncated":   "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n",
			"failed turn": "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.failed\",\"error\":{\"message\":\"boom\"}}\n",
			"no answer":   "{\"type\":\"thread.started\",\"thread_id\":\"t1\"}\n{\"type\":\"turn.started\"}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":40,\"output_tokens\":10}}\n",
		}
		for name, transcript := range badTranscripts {
			t.Run("live/"+name, func(t *testing.T) {
				t.Parallel()
				f := newCodexStageFixture(t)
				f.cordon.exportFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
					return f.makeExport(t, req, transcript, map[string]string{"allowed/file.txt": "updated\n"}), nil
				}
				id := domain.InvocationID("inv-live-" + strings.ReplaceAll(name, " ", "-"))
				if err := f.adapter.Start(t.Context(), id, f.spec(id)); err != nil {
					t.Fatalf("Start: %v", err)
				}
				res := f.awaitTerminal(t, id)
				if res.Status != exec.StatusFailed || res.Cause != domain.FailureCauseInvalidEvidence {
					t.Fatalf("result = %+v, want failed with invalid_evidence", res)
				}
				if _, found, _ := f.records.LookupExecutionExport(t.Context(), id); found {
					t.Fatal("invalid Codex transcript was exported and recorded")
				}
			})
			t.Run("recovery/"+name, func(t *testing.T) {
				t.Parallel()
				f := newCodexStageFixture(t)
				entered := make(chan struct{})
				release := make(chan struct{})
				f.cordon.launchFn = func(_ context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
					close(entered)
					<-release
					return stage.CordonEnd{}, stage.ErrCordonDetached
				}
				f.cordon.recoverFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonRecovery, error) {
					return stage.CordonRecovery{
						Outcome: stage.CordonRecoveryExported,
						Export:  f.makeExport(t, req, transcript, map[string]string{"allowed/file.txt": "updated\n"}),
					}, nil
				}
				id := domain.InvocationID("inv-rec-" + strings.ReplaceAll(name, " ", "-"))
				if err := f.adapter.Start(t.Context(), id, f.spec(id)); err != nil {
					t.Fatalf("Start: %v", err)
				}
				<-entered
				close(release)
				f.restart(t)
				res := f.awaitTerminal(t, id)
				if res.Status != exec.StatusFailed || res.Cause != domain.FailureCauseInvalidEvidence {
					t.Fatalf("recovered result = %+v, want failed with invalid_evidence", res)
				}
				if f.cordon.launchCount() != 1 {
					t.Fatalf("recovery relaunched: launches=%d", f.cordon.launchCount())
				}
			})
		}
	})

	t.Run("recovers valid Codex run after restart without relaunch", func(t *testing.T) {
		t.Parallel()
		f := newCodexStageFixture(t)
		entered := make(chan struct{})
		release := make(chan struct{})
		f.cordon.launchFn = func(_ context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
			close(entered)
			<-release
			return stage.CordonEnd{}, stage.ErrCordonDetached
		}
		f.cordon.recoverFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonRecovery, error) {
			return stage.CordonRecovery{
				Outcome: stage.CordonRecoveryExported,
				Export:  f.makeExport(t, req, validTranscript, map[string]string{"allowed/file.txt": "recovered\n"}),
			}, nil
		}
		if err := f.adapter.Start(t.Context(), "inv-rec-ok", f.spec("inv-rec-ok")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		<-entered
		close(release)
		f.restart(t)
		res := f.awaitTerminal(t, "inv-rec-ok")
		if res.Status != exec.StatusCompleted || res.HeadSHA == "" || f.cordon.launchCount() != 1 {
			t.Fatalf("recovered result = %+v launches=%d", res, f.cordon.launchCount())
		}
	})

	t.Run("cancels without terminal event cleanly", func(t *testing.T) {
		t.Parallel()
		f := newCodexStageFixture(t)
		entered := make(chan struct{})
		canceled := make(chan struct{})
		f.cordon.launchFn = func(ctx context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
			close(entered)
			select {
			case <-canceled:
				return stage.CordonEnd{EndedBy: stage.CordonEndedByCanceled}, nil
			case <-ctx.Done():
				return stage.CordonEnd{EndedBy: stage.CordonEndedByCanceled}, nil
			}
		}
		f.cordon.cancelFn = func(string) error {
			close(canceled)
			return nil
		}
		if err := f.adapter.Start(t.Context(), "inv-cancel", f.spec("inv-cancel")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		<-entered
		if err := f.adapter.Cancel(t.Context(), "inv-cancel"); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		res := f.awaitTerminal(t, "inv-cancel")
		if res.Status != exec.StatusCanceled || !strings.HasPrefix(res.Summary, "Codex ") {
			t.Fatalf("canceled result = %+v", res)
		}
	})

	t.Run("refuses disallowed path change at import", func(t *testing.T) {
		t.Parallel()
		f := newCodexStageFixture(t)
		f.cordon.exportFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
			return f.makeExport(t, req, validTranscript, map[string]string{"forbidden/secret.txt": "nope\n"}), nil
		}
		if err := f.adapter.Start(t.Context(), "inv-disallowed", f.spec("inv-disallowed")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		res := f.awaitTerminal(t, "inv-disallowed")
		if res.Status != exec.StatusFailed || res.Cause != domain.FailureCauseExportRejected {
			t.Fatalf("disallowed path result = %+v, want export_rejected", res)
		}
	})

	t.Run("refuses intent tampered to another harness", func(t *testing.T) {
		t.Parallel()
		f := newCodexStageFixture(t)
		f.cordon.exportFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
			return f.makeExport(t, req, validTranscript, map[string]string{"allowed/file.txt": "ok\n"}), nil
		}
		if err := f.adapter.Start(t.Context(), "inv-tamper", f.spec("inv-tamper")); err != nil {
			t.Fatalf("Start: %v", err)
		}
		_ = f.awaitTerminal(t, "inv-tamper")
		if err := f.driver.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.driver = nil
		intentFile := filepath.Join(f.root, "driver", claude.RunIDFor("inv-tamper")+".json")
		raw, err := os.ReadFile(intentFile) //nolint:gosec // G304: test fixture inside t.TempDir()
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		doc["harness"] = string(domain.HarnessClientClaudeCode)
		mutated, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(intentFile, mutated, 0o600); err != nil {
			t.Fatal(err)
		}
		f.build(t)
		if _, err := f.adapter.Inspect(t.Context(), "inv-tamper"); err == nil {
			t.Fatal("Inspect accepted an intent tampered to another harness")
		}
	})
}

type codexStageFixture struct {
	root       string
	repoDir    string
	baseSHA    string
	driver     *stage.Driver
	adapter    exec.StageDriver
	cordon     *stubCodexCordonGate
	records    *stubStageRecords
	artifacts  *stubStageArtifacts
	blobs      map[domain.Digest][]byte
	specDigest domain.Digest
	pkgDigest  domain.Digest
	polDigest  domain.Digest
	hostDigest domain.Digest
}

func newCodexStageFixture(t *testing.T) *codexStageFixture {
	t.Helper()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, "allowed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "allowed/file.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := osexec.CommandContext(t.Context(), "git", args...) //nolint:gosec // G204: test fixture git invocation in t.TempDir()
		cmd.Dir = repoDir
		cmd.Env = append(gitenv.Scrubbed(),
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@invalid",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--initial-branch=main")
	git("add", "allowed/file.txt")
	git("-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "commit", "-m", "base")
	baseSHA := git("rev-parse", "HEAD")

	specBody := []byte("# Spec\n")
	pkgBody := []byte("# Prompt package\n")
	polBody := []byte(`[{"key":"paths","value":"allowed/**"}]`)
	hostBody := []byte("host codex rules\n")
	blobs := map[domain.Digest][]byte{
		domain.Digest(contentaddr.Sum(specBody)): specBody,
		domain.Digest(contentaddr.Sum(pkgBody)):  pkgBody,
		domain.Digest(contentaddr.Sum(polBody)):  polBody,
		domain.Digest(contentaddr.Sum(hostBody)): hostBody,
	}
	f := &codexStageFixture{
		root:       root,
		repoDir:    repoDir,
		baseSHA:    baseSHA,
		cordon:     &stubCodexCordonGate{},
		records:    newStubStageRecords(),
		artifacts:  &stubStageArtifacts{claims: map[domain.InvocationID][]domain.AgentClaim{}},
		blobs:      blobs,
		specDigest: domain.Digest(contentaddr.Sum(specBody)),
		pkgDigest:  domain.Digest(contentaddr.Sum(pkgBody)),
		polDigest:  domain.Digest(contentaddr.Sum(polBody)),
		hostDigest: domain.Digest(contentaddr.Sum(hostBody)),
	}
	f.build(t)
	t.Cleanup(func() {
		if f.driver != nil {
			_ = f.driver.Close(context.Background())
		}
	})
	return f
}

func (f *codexStageFixture) build(t *testing.T) {
	t.Helper()
	driver, err := claude.New(claude.Config{
		Lifetime:       context.Background(),
		Dir:            filepath.Join(f.root, "driver"),
		SeedRoot:       filepath.Join(f.root, "seeds"),
		ExportRoot:     filepath.Join(f.root, "ward-exports"),
		Gate:           noopWardGate{},
		Seeder:         localGitSeeder{repo: f.repoDir},
		Exports:        f.records,
		ImportStarts:   f.records,
		LaunchPrompts:  f.records,
		Outcomes:       f.records,
		Authority:      codexStubAuthority{},
		Artifacts:      f.artifacts,
		Volumes:        stubVolumes{},
		Import:         importer.Options{Policy: importer.Policy{Allowlist: []string{"allowed/**"}}},
		Now:            func() time.Time { return time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC) },
		Cordons:        map[domain.ExecutionHostID]stage.CordonGate{domain.DaemonHostID: f.cordon},
		CordonRunsRoot: filepath.Join(f.root, "cordon-runs"),
		Providers: map[domain.HarnessClientKind]stage.Provider{
			domain.HarnessClientCodexCLI: codex.WriterProvider(),
		},
	})
	if err != nil {
		t.Fatalf("claude.New: %v", err)
	}
	mat, err := exec.NewMaterializer(stubBlobSource(f.blobs), exec.MaterializerOptions{
		MaxInputBytes: 1 << 20, MaxTotalBytes: 4 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := exec.NewMaterializingStageDriver(mat, driver)
	if err != nil {
		t.Fatal(err)
	}
	f.driver, f.adapter = driver, adapter
}

func (f *codexStageFixture) restart(t *testing.T) {
	t.Helper()
	if f.driver != nil {
		if err := f.driver.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.build(t)
}

func (f *codexStageFixture) spec(id domain.InvocationID) exec.StartSpec {
	hostDigest := f.hostDigest
	inputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         f.specDigest,
		SpecificationDigest: f.specDigest,
		PromptPackageDigest: f.pkgDigest,
		PolicyDigest:        f.polDigest,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor:   domain.AgentVendorCodex,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			Digest:   &hostDigest,
		},
	})
	if err != nil {
		panic(err)
	}
	return exec.StartSpec{
		AdmissionID:     domain.Digest(contentaddr.Sum([]byte("adm-" + string(id)))),
		RunID:           "run-codex-1",
		StageID:         "stage-impl",
		AttemptID:       domain.AttemptID("att-" + string(id)),
		BackendClass:    domain.BackendCordonedHostProcess,
		ExecutionHostID: domain.DaemonHostID,
		CredentialMode:  domain.CredentialSubscriptionContained,
		EgressProfile:   domain.EgressHostOpen,
		SpecDigest:      f.specDigest,
		PolicyDigest:    f.polDigest,
		InputDigest:     f.specDigest,
		StageInputs:     &inputs,
		Base: domain.BaseRevision{
			Repo: "owner/repo", RepositoryID: 1, BaseRef: "main", BaseSHA: f.baseSHA,
		},
		Workspace:      claude.WorkspaceFor(id),
		AuthIdentityID: "auth-openai",
		RouteModelID:   "gpt-6.1-terra",
		NativeEffort:   "high",
	}
}

func (f *codexStageFixture) makeExport(
	t *testing.T, req stage.CordonExportRequest, transcript string, files map[string]string,
) stage.CordonExport {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	if err := (localGitSeeder{repo: f.repoDir}).FetchBaseWorktree(t.Context(), "owner/repo", "main", f.baseSHA, work); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	evDir := filepath.Join(work, export.EvidenceWorkspaceDir)
	if err := os.MkdirAll(evDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, req.Transcript.Path), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	desc, err := json.Marshal(export.EvidenceSourceManifest{
		Version: export.EvidenceSourceVersion,
		Sources: []export.EvidenceSource{req.Transcript},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, export.EvidenceDescriptorPath), desc, 0o600); err != nil {
		t.Fatal(err)
	}
	exportDir := filepath.Join(f.root, "cordon-runs", req.RunID, "export")
	if err := os.MkdirAll(exportDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, err := export.Export(os.DirFS(work), exportDir, export.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	evRaw, err := os.ReadFile(filepath.Join(exportDir, export.EvidenceFilename)) //nolint:gosec // G304: test fixture inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	evManifest, err := export.DecodeEvidenceManifest(evRaw)
	if err != nil {
		t.Fatal(err)
	}
	return stage.CordonExport{
		Dir: exportDir, Manifest: manifest, Evidence: evManifest, EvidencePresent: true, BaseSHA: f.baseSHA,
	}
}

func (f *codexStageFixture) awaitTerminal(t *testing.T, id domain.InvocationID) exec.StageResult {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		insp, err := f.adapter.Inspect(t.Context(), id)
		if err == nil && insp.Status.Terminal() {
			res, err := f.adapter.Collect(t.Context(), id)
			if err != nil {
				t.Fatalf("Collect(%s): %v", id, err)
			}
			return res
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("invocation %s did not reach terminal state", id)
	return exec.StageResult{}
}

type codexContractHarness struct {
	f        *codexStageFixture
	scenario contract.Scenario
	ready    chan struct{}
	release  chan struct{}
}

func newCodexContractHarness(t *testing.T) contract.StageDriverHarness {
	t.Helper()
	return &codexContractHarness{f: newCodexStageFixture(t)}
}

func (h *codexContractHarness) Prepare(
	t *testing.T, id domain.InvocationID, scenario contract.Scenario,
) exec.StartSpec {
	t.Helper()
	h.scenario = scenario
	h.ready = make(chan struct{})
	h.release = make(chan struct{})
	validTranscript := strings.Join([]string{
		`{"type":"thread.started","thread_id":"01a28c02-ed88-7de2-85f7-9c32a4890001"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"contract done"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`,
	}, "\n") + "\n"
	switch scenario.Outcome {
	case contract.OutcomeComplete:
		h.f.cordon.launchFn = func(ctx context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
			close(h.ready)
			select {
			case <-h.release:
				return stage.CordonEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 0}, nil
			case <-ctx.Done():
				return stage.CordonEnd{EndedBy: stage.CordonEndedByCanceled}, nil
			}
		}
		h.f.cordon.exportFn = func(_ context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
			return h.f.makeExport(t, req, validTranscript, map[string]string{"allowed/file.txt": "contract\n"}), nil
		}
	case contract.OutcomeFail, contract.OutcomeCrashAfterResult:
		h.f.cordon.launchFn = func(ctx context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
			close(h.ready)
			select {
			case <-h.release:
				return stage.CordonEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 1}, nil
			case <-ctx.Done():
				return stage.CordonEnd{}, stage.ErrCordonDetached
			}
		}
	case contract.OutcomeCrashBeforeResult:
		h.f.cordon.launchFn = func(_ context.Context, _ stage.CordonLaunch) (stage.CordonEnd, error) {
			return stage.CordonEnd{}, stage.ErrCordonDetached
		}
		h.f.cordon.recoverFn = func(_ context.Context, _ stage.CordonExportRequest) (stage.CordonRecovery, error) {
			return stage.CordonRecovery{Outcome: stage.CordonRecoveryLost, Reason: "lost during crash"}, nil
		}
		h.ready = nil
	default:
		t.Fatalf("unknown contract outcome %q", scenario.Outcome)
	}
	return h.f.spec(id)
}

func (h *codexContractHarness) Driver() exec.StageDriver { return h.f.adapter }

func (h *codexContractHarness) AwaitReady(t *testing.T, _ domain.InvocationID) {
	t.Helper()
	if h.ready == nil {
		return
	}
	select {
	case <-h.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("codex contract scenario did not reach hold point")
	}
}

func (h *codexContractHarness) Finish(t *testing.T, id domain.InvocationID) {
	t.Helper()
	if h.scenario.Outcome == contract.OutcomeCrashBeforeResult {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if insp, err := h.f.adapter.Inspect(t.Context(), id); err == nil && insp.Status != exec.StatusRunning {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		return
	}
	close(h.release)
	_ = h.f.awaitTerminal(t, id)
}

func (h *codexContractHarness) Restart(t *testing.T) exec.StageDriver {
	t.Helper()
	h.f.restart(t)
	return h.f.adapter
}

type stubCodexCordonGate struct {
	mu        sync.Mutex
	launches  int
	launchFn  func(context.Context, stage.CordonLaunch) (stage.CordonEnd, error)
	exportFn  func(context.Context, stage.CordonExportRequest) (stage.CordonExport, error)
	cancelFn  func(string) error
	recoverFn func(context.Context, stage.CordonExportRequest) (stage.CordonRecovery, error)
}

func (g *stubCodexCordonGate) launchCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.launches
}

func (g *stubCodexCordonGate) PreJob(context.Context, domain.InvocationID) error { return nil }

func (g *stubCodexCordonGate) Launch(ctx context.Context, launch stage.CordonLaunch) (stage.CordonEnd, error) {
	g.mu.Lock()
	g.launches++
	fn := g.launchFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, launch)
	}
	return stage.CordonEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 0}, nil
}

func (g *stubCodexCordonGate) Export(ctx context.Context, req stage.CordonExportRequest) (stage.CordonExport, error) {
	if g.exportFn != nil {
		return g.exportFn(ctx, req)
	}
	return stage.CordonExport{}, errors.New("no export configured")
}

func (g *stubCodexCordonGate) Started(context.Context, string) (bool, error) { return true, nil }

func (g *stubCodexCordonGate) RequestCancellation(_ context.Context, runID string) error {
	if g.cancelFn != nil {
		return g.cancelFn(runID)
	}
	return nil
}

func (g *stubCodexCordonGate) Recover(ctx context.Context, req stage.CordonExportRequest) (stage.CordonRecovery, error) {
	if g.recoverFn != nil {
		return g.recoverFn(ctx, req)
	}
	return stage.CordonRecovery{Outcome: stage.CordonRecoveryLost, Reason: "unconfigured"}, nil
}

func (g *stubCodexCordonGate) AuthenticateReleasedExport(
	context.Context, string, string, *runnerio.ACPWriterLaunch,
) error {
	return nil
}

func (g *stubCodexCordonGate) ReleaseFinished(context.Context, []string) {}

func (g *stubCodexCordonGate) SendMessage(context.Context, string, int64, string, string) error {
	return stage.ErrCordonNotStreamed
}

func (g *stubCodexCordonGate) ReadLiveTranscript(context.Context, string, int64, int) ([]byte, error) {
	return nil, nil
}

type noopWardGate struct{}

func (noopWardGate) Handoff(context.Context, runnerio.HandoffSpec) (*runnerio.HandoffResult, error) {
	return nil, errors.New("ward unavailable")
}

func (noopWardGate) HandoffStarted(context.Context, string) (bool, error) { return false, nil }
func (noopWardGate) RequestCancellation(context.Context, string) error    { return nil }

func (noopWardGate) Recover(context.Context, string, runnerio.HandoffSpec) (*runnerio.RecoveryResult, error) {
	return &runnerio.RecoveryResult{Outcome: runnerio.RecoveryLoss}, nil
}

func (noopWardGate) AuthenticateReleasedExport(context.Context, string, string) error { return nil }
func (noopWardGate) ReleaseFinishedHandoffs(context.Context, []string)                {}

func (noopWardGate) ReadLiveTranscript(context.Context, string, int64, int) ([]byte, error) {
	return nil, nil
}

type localGitSeeder struct{ repo string }

func (s localGitSeeder) FetchBase(ctx context.Context, _, _, baseSHA, dir string) error {
	return s.clone(ctx, baseSHA, dir)
}

func (s localGitSeeder) FetchBaseWorktree(ctx context.Context, _, _, baseSHA, dir string) error {
	return s.clone(ctx, baseSHA, dir)
}

func (s localGitSeeder) clone(ctx context.Context, baseSHA, dir string) error {
	cmd := osexec.CommandContext(ctx, "git", "clone", "-q", s.repo, dir) //nolint:gosec // G204: test fixture git clone in t.TempDir()
	cmd.Env = append(gitenv.Scrubbed(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(string(out))
	}
	chk := osexec.CommandContext(ctx, "git", "checkout", "-q", "--detach", baseSHA) //nolint:gosec // G204: test fixture git checkout in t.TempDir()
	chk.Dir = dir
	chk.Env = append(gitenv.Scrubbed(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := chk.CombinedOutput(); err != nil {
		return errors.New(string(out))
	}
	return nil
}

type codexStubAuthority struct{}

func (codexStubAuthority) AuthenticateAdmission(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (codexStubAuthority) AuthenticateStart(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (codexStubAuthority) AuthenticateCollect(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (codexStubAuthority) AuthenticateImport(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (codexStubAuthority) ImportOptions(_ context.Context, _ domain.InvocationID, _ exec.StartSpec, opts importer.Options) (importer.Options, error) {
	return opts, nil
}

func (codexStubAuthority) ImportOptionsRecord(_ context.Context, _ domain.InvocationID, _ exec.StartSpec, opts importer.Options) (importer.Options, error) {
	return opts, nil
}

func (codexStubAuthority) ProtectedPatterns(context.Context, domain.InvocationID, exec.StartSpec) ([]string, error) {
	return nil, nil
}

func (codexStubAuthority) AdmittedHarness(context.Context, domain.InvocationID, exec.StartSpec) (domain.HarnessClientKind, error) {
	return domain.HarnessClientCodexCLI, nil
}

type stubVolumes struct{}

func (stubVolumes) AuthStoreVolume(context.Context, domain.AuthIdentityID, domain.InvocationID) (string, error) {
	return "vol-unused", nil
}

type stubBlobSource map[domain.Digest][]byte

func (s stubBlobSource) OpenContext(_ context.Context, d domain.Digest) (io.ReadCloser, error) {
	body, ok := s[d]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

type stubStageRecords struct {
	mu            sync.Mutex
	exports       map[domain.InvocationID]domain.ExecutionExport
	starts        map[domain.InvocationID]domain.CurrentImportStart
	launchPrompts map[domain.InvocationID]domain.LaunchPromptBinding
	outcomes      map[domain.InvocationID]domain.ExecutionOutcome
	rejections    map[domain.InvocationID]domain.ExportRejection
}

func newStubStageRecords() *stubStageRecords {
	return &stubStageRecords{
		exports:       map[domain.InvocationID]domain.ExecutionExport{},
		starts:        map[domain.InvocationID]domain.CurrentImportStart{},
		launchPrompts: map[domain.InvocationID]domain.LaunchPromptBinding{},
		outcomes:      map[domain.InvocationID]domain.ExecutionOutcome{},
		rejections:    map[domain.InvocationID]domain.ExportRejection{},
	}
}

func (r *stubStageRecords) RecordExecutionExport(_ context.Context, rec domain.ExecutionExport, _ stage.ExecutionReplay) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.exports[rec.InvocationID] = rec
	return nil
}

func (r *stubStageRecords) LookupExecutionExport(_ context.Context, id domain.InvocationID) (domain.ExecutionExport, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.exports[id]
	return rec, ok, nil
}

func (r *stubStageRecords) LookupExecutionExportRecord(ctx context.Context, id domain.InvocationID) (domain.ExecutionExport, bool, error) {
	return r.LookupExecutionExport(ctx, id)
}

func (r *stubStageRecords) RecordCurrentImportStart(_ context.Context, start domain.CurrentImportStart) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts[start.InvocationID] = start
	return nil
}

func (r *stubStageRecords) LookupCurrentImportStart(_ context.Context, id domain.InvocationID) (domain.CurrentImportStart, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.starts[id]
	return s, ok, nil
}

func (r *stubStageRecords) RecordLaunchPromptBinding(_ context.Context, binding domain.LaunchPromptBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if stored, ok := r.launchPrompts[binding.InvocationID]; ok && stored.PromptDigest != binding.PromptDigest {
		return domain.ErrImmutableTransition
	}
	r.launchPrompts[binding.InvocationID] = binding
	return nil
}

func (r *stubStageRecords) ReplaceLaunchPromptBinding(_ context.Context, binding domain.LaunchPromptBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.launchPrompts[binding.InvocationID] = binding
	return nil
}

func (r *stubStageRecords) LookupLaunchPromptBinding(_ context.Context, id domain.InvocationID) (domain.LaunchPromptBinding, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.launchPrompts[id]
	return b, ok, nil
}

func (r *stubStageRecords) RecordExecutionOutcome(_ context.Context, outcome domain.ExecutionOutcome) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes[outcome.InvocationID] = outcome
	return nil
}

func (r *stubStageRecords) LookupExecutionOutcome(_ context.Context, id domain.InvocationID) (domain.ExecutionOutcome, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.outcomes[id]
	return o, ok, nil
}

func (r *stubStageRecords) LookupExecutionOutcomeRecord(ctx context.Context, id domain.InvocationID) (domain.ExecutionOutcome, bool, error) {
	return r.LookupExecutionOutcome(ctx, id)
}

func (r *stubStageRecords) RecordExportRejection(_ context.Context, rej domain.ExportRejection) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rejections[rej.InvocationID] = rej
	return nil
}

func (r *stubStageRecords) LookupExportRejection(_ context.Context, id domain.InvocationID) (domain.ExportRejection, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rej, ok := r.rejections[id]
	return rej, ok, nil
}

type stubStageArtifacts struct {
	mu     sync.Mutex
	claims map[domain.InvocationID][]domain.AgentClaim
}

func (a *stubStageArtifacts) PutBlob(context.Context, domain.Digest, []byte) error { return nil }

func (a *stubStageArtifacts) PutBlobBatch(
	_ context.Context,
	visit func(put func(domain.Digest, io.Reader) error) error,
) error {
	return visit(func(_ domain.Digest, r io.Reader) error {
		_, err := io.Copy(io.Discard, r)
		return err
	})
}

func (a *stubStageArtifacts) RecordClaims(_ context.Context, id domain.InvocationID, claims []domain.AgentClaim) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.claims[id] = slices.Clone(claims)
	return nil
}

func (a *stubStageArtifacts) LookupClaims(_ context.Context, id domain.InvocationID) ([]domain.AgentClaim, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.claims[id]
	return slices.Clone(c), ok, nil
}
