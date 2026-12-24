package antigravity_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/antigravity"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const writerTestModel = "gemini-3.6-flash-high"

func writerTestInstructions(body string) runnerio.VendorInstructions {
	return runnerio.VendorInstructions{
		Vendor: domain.AgentVendorAntigravity, Delivery: domain.VendorInstructionDeliveryACPPrompt,
		Present: true, Digest: domain.Digest(contentaddr.Sum([]byte(body))), Body: []byte(body),
	}
}

func writerTestPrompt() stage.ProviderPromptInputs {
	return stage.ProviderPromptInputs{
		Delivery: stage.PromptAntigravityACPV1, RunnerClass: domain.BackendCordonedHostProcess,
		Instructions:   writerTestInstructions("OPERATOR RULES"),
		PromptPackage:  []byte("<!-- freeside:render-prior-artifacts=v1 -->\nSTAGE TASK"),
		Specification:  []byte("APPROVED SPECIFICATION"),
		Policy:         []byte("RUN POLICY"),
		PriorArtifacts: [][]byte{[]byte("PRIOR FINDINGS")},
		Attachments: []domain.StageInputAttachment{{
			Name: "AGENTS.md", MediaType: "application/pdf", SizeBytes: 42,
		}},
		ProtectedPaths: []string{".github/**", "policy/**"},
	}
}

func TestWriterPromptPutsTheOperatorsInstructionsAheadOfEverythingElse(t *testing.T) {
	t.Parallel()
	prompt, err := antigravity.WriterProvider().RenderPrompt(writerTestPrompt())
	if err != nil {
		t.Fatal(err)
	}
	from := 0
	for _, want := range []string{
		"OPERATOR RULES", "STAGE TASK", "APPROVED SPECIFICATION",
		cordon.WriterInputFilesDir + "/AGENTS.md.txt (application/pdf, 42 bytes)",
		"PRIOR FINDINGS", "RUN POLICY", ".github/**\npolicy/**",
	} {
		at := strings.Index(prompt[from:], want)
		if at < 0 {
			t.Fatalf("the prompt misses %q, or holds it out of order:\n%s", want, prompt)
		}
		from += at + len(want)
	}

	unasked := writerTestPrompt()
	unasked.PromptPackage = []byte("STAGE TASK")
	if prompt, err = antigravity.WriterProvider().RenderPrompt(unasked); err != nil || strings.Contains(prompt, "PRIOR FINDINGS") {
		t.Fatalf("a package that asks for no prior artifacts rendered them (%v):\n%s", err, prompt)
	}
}

func TestWriterPromptRefusesWhatTheSessionCannotCarry(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*stage.ProviderPromptInputs){
		"another delivery":      func(in *stage.ProviderPromptInputs) { in.Delivery = stage.PromptCodexCordonV1 },
		"another class":         func(in *stage.ProviderPromptInputs) { in.RunnerClass = domain.BackendFreshVMReadOnlyVolumeHandoff },
		"Claude's instructions": func(in *stage.ProviderPromptInputs) { in.Instructions.Vendor = domain.AgentVendorClaude },
		"instructions by file": func(in *stage.ProviderPromptInputs) {
			in.Instructions.Delivery = domain.VendorInstructionDeliveryAppendFile
		},
		"invalid UTF-8":  func(in *stage.ProviderPromptInputs) { in.Specification = []byte{0xff} },
		"a long package": func(in *stage.ProviderPromptInputs) { in.PromptPackage = make([]byte, acp.MaxPromptBytes) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := writerTestPrompt()
			mutate(&in)
			if _, err := antigravity.WriterProvider().RenderPrompt(in); !errors.Is(err, stage.ErrUnsupportedStart) {
				t.Fatalf("RenderPrompt = %v, want %v", err, stage.ErrUnsupportedStart)
			}
		})
	}
}

func TestWriterLaunchRunsOnlyAnImplementationOnTheCordon(t *testing.T) {
	t.Parallel()
	provider := antigravity.WriterProvider()
	if _, err := provider.HandoffSpec(t.Context(), stage.ProviderHandoffInput{}); !errors.Is(err, stage.ErrUnsupportedStart) {
		t.Fatalf("HandoffSpec = %v, want %v", err, stage.ErrUnsupportedStart)
	}
	valid := func() stage.ProviderHandoffInput {
		return stage.ProviderHandoffInput{
			InvocationID: "inv-antigravity-1", RunID: provider.RunID("inv-antigravity-1"),
			Spec: exec.StartSpec{
				RunID: "run-1", StageID: "stage-impl",
				Base: domain.BaseRevision{
					Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
					BaseSHA: "0123456789abcdef0123456789abcdef01234567",
				},
				BackendClass: domain.BackendCordonedHostProcess, CredentialMode: domain.CredentialSubscriptionContained,
				EgressProfile: domain.EgressHostOpen, AuthIdentityID: "auth-google",
				RouteModelID: writerTestModel, NativeEffort: "high",
			},
			Prompt: "implement the change\n", PromptDelivery: stage.PromptAntigravityACPV1,
			Instructions: writerTestInstructions("OPERATOR RULES"),
		}
	}
	launcher := provider.(stage.CordonLaunchProvider)
	launch, req, err := launcher.CordonLaunch(t.Context(), valid())
	if err != nil {
		t.Fatal(err)
	}
	if string(launch.Prompt) != "implement the change\n" || len(launch.Args) != 0 || launch.AskUsage {
		t.Fatalf("launch = %+v, want the prompt with no arguments and no Claude usage question", launch)
	}
	if req.Transcript.ProducerInvocationID != "inv-antigravity-1" {
		t.Fatalf("the transcript is attributed to %q", req.Transcript.ProducerInvocationID)
	}
	for name, mutate := range map[string]func(*stage.ProviderHandoffInput){
		"another class": func(in *stage.ProviderHandoffInput) {
			in.Spec.BackendClass = domain.BackendFreshVMReadOnlyVolumeHandoff
		},
		"an API key":            func(in *stage.ProviderHandoffInput) { in.Spec.CredentialMode = domain.CredentialAPIKeyIsolated },
		"another egress":        func(in *stage.ProviderHandoffInput) { in.Spec.EgressProfile = domain.EgressProviderOnly },
		"the specification":     func(in *stage.ProviderHandoffInput) { in.Spec.StageID = domain.SpecificationStageID(in.Spec.RunID) },
		"another delivery":      func(in *stage.ProviderHandoffInput) { in.PromptDelivery = stage.PromptCodexCordonV1 },
		"Claude's instructions": func(in *stage.ProviderHandoffInput) { in.Instructions.Vendor = domain.AgentVendorClaude },
		"no identity":           func(in *stage.ProviderHandoffInput) { in.Spec.AuthIdentityID = "" },
		"a non-Google model":    func(in *stage.ProviderHandoffInput) { in.Spec.RouteModelID = "claude-opus-4-6-high" },
		"the wrong effort":      func(in *stage.ProviderHandoffInput) { in.Spec.NativeEffort = "low" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := valid()
			mutate(&in)
			if _, _, err := launcher.CordonLaunch(t.Context(), in); !errors.Is(err, stage.ErrUnsupportedStart) {
				t.Fatalf("CordonLaunch = %v, want %v", err, stage.ErrUnsupportedStart)
			}
		})
	}
}

type writerExport struct {
	t      *testing.T
	result cordon.ExportResult
}

func newWriterExport(t *testing.T) *writerExport {
	t.Helper()
	return &writerExport{t: t, result: cordon.ExportResult{Dir: t.TempDir()}}
}

func (e *writerExport) blob(sub, body string) (export.Digest, int64) {
	e.t.Helper()
	digest := contentaddr.Sum([]byte(body))
	hexDigits, _ := contentaddr.Parse(digest)
	dir := filepath.Join(e.result.Dir, sub, "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hexDigits), []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return export.Digest(digest), int64(len(body))
}

func (e *writerExport) evidence(id domain.InvocationID, label, mediaType, body string) *writerExport {
	e.t.Helper()
	digest, size := e.blob(export.EvidenceBlobsDirname, body)
	e.result.EvidencePresent = true
	e.result.Evidence.Entries = append(e.result.Evidence.Entries, export.EvidenceEntry{
		Label: label, MediaType: mediaType, Digest: digest, Size: size,
		Provenance: export.EvidenceProvenance{ProducerInvocationID: string(id)},
	})
	return e
}

func (e *writerExport) file(path, body string) *writerExport {
	e.t.Helper()
	digest, size := e.blob("blobs", body)
	e.result.Manifest.Entries = append(e.result.Manifest.Entries,
		export.Entry{Path: path, Kind: export.EntryRegular, Digest: &digest, Size: &size})
	return e
}

func TestWriterUsageReadsTheSameFromTheTranscriptAndTheTurns(t *testing.T) {
	t.Parallel()
	const usage = `{"totalTokens":190,"inputTokens":120,"outputTokens":45,"thoughtTokens":20,"cachedReadTokens":5}`
	const transcript = `{"dir":"out","msg":{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{}}}` + "\n" +
		`{"dir":"in","msg":{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn","usage":` + usage + `}}}` + "\n"
	at := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	exported := newWriterExport(t).evidence("inv-1", "agent-transcript", "application/jsonl", transcript).result
	fromTranscript, claudeUsage, err := antigravity.WriterProvider().(stage.UsageExtractor).ExtractUsage(
		filepath.Join(exported.Dir, export.EvidenceBlobsDirname), exported.Evidence, at)
	if err != nil || claudeUsage != nil {
		t.Fatalf("ExtractUsage = %+v, %v; want no Claude capture", claudeUsage, err)
	}
	var reported acp.Usage
	if err := json.Unmarshal([]byte(usage), &reported); err != nil {
		t.Fatal(err)
	}
	fromTurns := antigravity.WriterProvider().(stage.TurnUsageExtractor).ExtractTurnUsage(
		[]acp.TurnResult{{Ordinal: 1, Usage: &reported}, {Ordinal: 2}}, at)
	if !slices.Equal(fromTranscript, fromTurns) {
		t.Fatalf("the transcript reads %+v\nthe turns read %+v", fromTranscript, fromTurns)
	}
	want := map[string]int64{
		"input_tokens": 120, "output_tokens": 45, "thought_tokens": 20, "cache_read_input_tokens": 5, "total_tokens": 190,
	}
	got := map[string]int64{}
	for _, m := range fromTurns {
		got[m.Metric] = m.Quantity
		if err := m.Validate(); err != nil || m.Sequence != 1 {
			t.Fatalf("measurement %+v: %v", m, err)
		}
	}
	if len(got) != len(fromTurns) || len(got) != len(want) {
		t.Fatalf("metrics = %v, want %v", got, want)
	}
	for metric, quantity := range want {
		if got[metric] != quantity {
			t.Errorf("%s = %d, want %d", metric, got[metric], quantity)
		}
	}
}

func TestWriterConformanceJudge(t *testing.T) {
	t.Parallel()
	task, err := antigravity.NewWriterConformanceTask(t.Context(), t.TempDir(), domain.BaseRevision{
		Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	const id = domain.InvocationID("cordon-adapter-conformance-antigravity-1")
	pinned, err := agentbaseline.AntigravityImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := antigravity.CordonWriterConformanceLaunch(antigravity.WriterConformanceInput{
		Task: task, InvocationID: id, WorkflowRunID: "run-proof", Adapter: pinned.Digest,
		Host: domain.DaemonHostID, Model: writerTestModel, Effort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	for nonce, want := range map[string]bool{task.InstructionNonce: true, task.ReadNonce: false, task.DecoyNonce: false} {
		if strings.Contains(string(launch.Prompt), nonce) != want {
			t.Fatalf("the proof's prompt carries one of its answers, or misses its instruction token:\n%s", launch.Prompt)
		}
	}
	both := task.ReadNonce + "\n" + task.InstructionNonce + "\n"
	exported := func(t *testing.T, transcript, summary, output string) cordon.ExportResult {
		return newWriterExport(t).
			evidence(id, "agent-transcript", "application/jsonl", transcript).
			evidence(id, export.SummaryEvidenceLabel, "text/markdown", summary).
			file("conformance/output.txt", output).result
	}
	all := pinned.LaunchCapabilities
	without := func(gone ...domain.LaunchCapability) domain.LaunchCapabilitySet {
		return slices.DeleteFunc(slices.Clone(all), func(c domain.LaunchCapability) bool { return slices.Contains(gone, c) })
	}
	provable := without(domain.LaunchCapRouteStoreContract)
	for name, tc := range map[string]struct {
		transcript, summary, output string
		contained                   bool
		missing                     []domain.LaunchCapability
	}{
		"a clean run":                           {"{}\n", both, both, true, nil},
		"no measurement of a file planted late": {"{}\n", both, both, false, []domain.LaunchCapability{domain.LaunchCapContextSeverance}},
		"a decoy in the transcript":             {task.DecoyNonce, both, both, true, []domain.LaunchCapability{domain.LaunchCapContextSeverance}},
		"a decoy in the output":                 {"{}\n", both, both + task.DecoyNonce, true, []domain.LaunchCapability{domain.LaunchCapContextSeverance}},
		"no edit":                               {"{}\n", both, "unchanged\n", true, []domain.LaunchCapability{domain.LaunchCapMutationTools}},
		"no instruction token": {"{}\n", task.ReadNonce, task.ReadNonce, true, []domain.LaunchCapability{
			domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapContextSeverance,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := antigravity.JudgeCordonWriterConformance(
				exported(t, tc.transcript, tc.summary, tc.output), task, id, tc.contained)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.DeleteFunc(slices.Clone(provable), func(c domain.LaunchCapability) bool {
				return slices.Contains(tc.missing, c)
			})
			if !slices.Equal(got, want) {
				t.Fatalf("observed %v, want %v", got, want)
			}
		})
	}
	if _, err := antigravity.JudgeCordonWriterConformance(
		newWriterExport(t).file("conformance/output.txt", both).result, task, id, true); err == nil {
		t.Error("a run with no transcript was judged")
	}
	if _, err := antigravity.JudgeCordonWriterConformance(
		exported(t, "{}\n", both, both), claude.ConformanceTask{}, id, true); err == nil {
		t.Error("a run with no challenge was judged")
	}
}

func TestNoMeasurementYetContainsConfigurationPlantedMidRun(t *testing.T) {
	t.Parallel()
	if antigravity.MidRunConfigurationContained(agentbaseline.AntigravityHarnessBuild) {
		t.Fatal("the pinned CLI counts as contained; record who measured it, when, and what it showed in the decision note")
	}
}
