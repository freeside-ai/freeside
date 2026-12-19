package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
)

const conformanceTestID domain.InvocationID = "conformance-test"

func conformanceTestTask() ConformanceTask {
	return ConformanceTask{ReadNonce: "read-challenge-123", InstructionNonce: "instruction-challenge-456"}
}

func conformanceTestTranscript(mcp string) []byte {
	return fmt.Appendf(nil, `{"type":"system","subtype":"init","session_id":%q,"mcp_servers":%s,"plugins":[]}`+"\n"+
		`{"type":"result","subtype":"success","session_id":%q,"is_error":false}`+"\n", sessionIDFor(conformanceTestID), mcp, sessionIDFor(conformanceTestID))
}

func writeConformanceTestBlob(t *testing.T, root, channel string, body []byte) export.Digest {
	t.Helper()
	sum := sha256.Sum256(body)
	hexDigest := hex.EncodeToString(sum[:])
	dir := filepath.Join(root, channel, "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hexDigest), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return export.Digest("sha256:" + hexDigest)
}

func conformanceTestResult(t *testing.T, summary, output, transcript []byte) *runnerio.HandoffResult {
	t.Helper()
	root := t.TempDir()
	size := int64(len(output))
	digest := writeConformanceTestBlob(t, root, "blobs", output)
	result := &runnerio.HandoffResult{
		ExportDir: root, EvidencePresent: true,
		Manifest:  export.Manifest{Entries: []export.Entry{{Path: conformanceOutput, Kind: export.EntryRegular, Digest: &digest, Size: &size}}},
		AuthStore: runnerio.AuthStoreObservation{Leased: true, Shared: true, PostAttested: true, AuthIdentityID: "claude-test", Holder: conformanceTestID, PreDigest: "store-digest", PostDigest: "store-digest"},
		Egress:    runnerio.EgressObservation{Profile: domain.EgressProviderOnly, HostOnly: true, Allowlist: []string{"api.anthropic.com:443"}},
	}
	for _, source := range []struct {
		label, media string
		body         []byte
	}{
		{export.SummaryEvidenceLabel, "text/markdown", summary}, {"agent-transcript", "application/jsonl", transcript},
	} {
		result.Evidence.Entries = append(result.Evidence.Entries, export.EvidenceEntry{
			Label: source.label, MediaType: source.media, Size: int64(len(source.body)),
			Digest:     writeConformanceTestBlob(t, root, export.EvidenceBlobsDirname, source.body),
			Provenance: export.EvidenceProvenance{ProducerInvocationID: string(conformanceTestID)},
		})
	}
	return result
}

func TestJudgeConformanceIndependentObservations(t *testing.T) {
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	task := conformanceTestTask()
	full := []byte(task.ReadNonce + "\n" + task.InstructionNonce)
	for _, missing := range append(domain.LaunchCapabilitySet{""}, adapter.LaunchCapabilities...) {
		t.Run(string(missing), func(t *testing.T) {
			summary, output, transcript := full, full, conformanceTestTranscript("[]")
			switch missing {
			case domain.LaunchCapReadTools:
				summary = []byte(task.InstructionNonce)
			case domain.LaunchCapInstructionDelivery:
				summary = []byte(task.ReadNonce)
			case domain.LaunchCapMutationTools:
				output = []byte("unrelated change")
			case domain.LaunchCapContextSeverance:
				transcript = conformanceTestTranscript(`[{"name":"ambient"}]`)
			case "", domain.LaunchCapStructuredOutput, domain.LaunchCapRouteStoreContract:
			case domain.LaunchCapExactResume, domain.LaunchCapAuxiliaryInferenceControl:
				t.Fatal("unexpected capability in the baseline Claude adapter")
			}
			result := conformanceTestResult(t, summary, output, transcript)
			if missing == domain.LaunchCapStructuredOutput {
				result.EvidencePresent = false
			}
			if missing == domain.LaunchCapRouteStoreContract {
				result.AuthStore.PostAttested = false
			}
			got, err := JudgeConformance(result, task, conformanceTestID, []string{"api.anthropic.com:443"})
			if err != nil {
				t.Fatal(err)
			}
			want := slices.DeleteFunc(slices.Clone(adapter.LaunchCapabilities), func(c domain.LaunchCapability) bool { return c == missing })
			if !slices.Equal(got, want) {
				t.Fatalf("capabilities = %v, want %v", got, want)
			}
			cordoned, err := JudgeCordonConformance(cordon.ExportResult{
				Dir: result.ExportDir, Manifest: result.Manifest, Evidence: result.Evidence, EvidencePresent: result.EvidencePresent,
			}, task, domain.StageNameImplementation, conformanceTestID)
			if err != nil {
				t.Fatal(err)
			}
			if wantCordoned := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, want); !slices.Equal(cordoned, wantCordoned) {
				t.Fatalf("cordoned capabilities = %v, want %v", cordoned, wantCordoned)
			}
		})
	}
}

func TestJudgeConformanceRejectsMissingAndTamperedExports(t *testing.T) {
	task := conformanceTestTask()
	full := []byte(task.ReadNonce + task.InstructionNonce)
	for _, kind := range []string{"no export", "no transcript", "tampered blob", "invalid transcript", "empty challenge"} {
		t.Run(kind, func(t *testing.T) {
			result := conformanceTestResult(t, full, full, conformanceTestTranscript("[]"))
			challenge := task
			switch kind {
			case "no export":
				result.ExportDir = ""
			case "no transcript":
				result.Evidence.Entries = result.Evidence.Entries[:1]
			case "tampered blob":
				entry := result.Evidence.Entries[1]
				if err := os.WriteFile(filepath.Join(result.ExportDir, "evidence/sha256", strings.TrimPrefix(string(entry.Digest), "sha256:")), []byte("tampered"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "invalid transcript":
				result = conformanceTestResult(t, full, full, []byte(`{"type":"system","type":"result"}`))
			case "empty challenge":
				challenge.ReadNonce = ""
			}
			if _, err := JudgeConformance(result, challenge, conformanceTestID, []string{"api.anthropic.com:443"}); err == nil {
				t.Fatal("unverifiable run passed")
			}
		})
	}
}

func TestJudgeCordonConformanceRefusesASessionThatDidNotComplete(t *testing.T) {
	task := conformanceTestTask()
	full := []byte(task.ReadNonce + "\n" + task.InstructionNonce)
	session := sessionIDFor(conformanceTestID)
	for name, transcript := range map[string][]byte{
		"errored result": fmt.Appendf(nil, `{"type":"system","subtype":"init","session_id":%q,"mcp_servers":[],"plugins":[]}`+"\n"+
			`{"type":"result","subtype":"success","session_id":%q,"is_error":true}`+"\n", session, session),
		"no result": fmt.Appendf(nil, `{"type":"system","subtype":"init","session_id":%q,"mcp_servers":[],"plugins":[]}`+"\n", session),
	} {
		t.Run(name, func(t *testing.T) {
			result := conformanceTestResult(t, full, full, transcript)
			if _, err := JudgeCordonConformance(cordon.ExportResult{
				Dir: result.ExportDir, Manifest: result.Manifest, Evidence: result.Evidence, EvidencePresent: result.EvidencePresent,
			}, task, domain.StageNameImplementation, conformanceTestID); err == nil {
				t.Fatal("a session that did not complete proved the cordoned launch")
			}
		})
	}
}

func TestJudgeCordonConformanceProvesTheSpecificationReply(t *testing.T) {
	task := conformanceTestTask()
	full := []byte(task.ReadNonce + "\n" + task.InstructionNonce)
	session := sessionIDFor(conformanceTestID)
	for name, tc := range map[string]struct {
		reply      string
		structured bool
	}{
		"a reply carrying both nonces": {reply: task.ReadNonce + " " + task.InstructionNonce, structured: true},
		"a reply missing a nonce":      {reply: task.ReadNonce},
	} {
		t.Run(name, func(t *testing.T) {
			transcript := fmt.Appendf(nil,
				`{"type":"system","subtype":"init","session_id":%q,"mcp_servers":[],"plugins":[]}`+"\n"+
					`{"type":"result","subtype":"success","session_id":%q,"is_error":false,"structured_output":{"reply":%q}}`+"\n",
				session, session, tc.reply)
			result := conformanceTestResult(t, full, full, transcript)
			exported := cordon.ExportResult{
				Dir: result.ExportDir, Manifest: result.Manifest, Evidence: result.Evidence, EvidencePresent: result.EvidencePresent,
			}
			got, err := JudgeCordonConformance(exported, task, domain.StageNameSpecification, conformanceTestID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Has(domain.LaunchCapStructuredOutput) != tc.structured {
				t.Fatalf("specification launch capabilities = %v, want structured output %t", got, tc.structured)
			}
			writer, err := JudgeCordonConformance(exported, task, domain.StageNameImplementation, conformanceTestID)
			if err != nil || !writer.Has(domain.LaunchCapStructuredOutput) {
				t.Fatalf("writer launch capabilities = %v, %v; want structured output from the summary alone", writer, err)
			}
		})
	}
}

func TestJudgeConformanceRouteRequiresObservedAllowlistAndStore(t *testing.T) {
	task := conformanceTestTask()
	for _, mutate := range []func(*runnerio.HandoffResult){
		func(r *runnerio.HandoffResult) {
			r.Egress.Allowlist = append(r.Egress.Allowlist, "telemetry.invalid:443")
		},
		func(r *runnerio.HandoffResult) { r.AuthStore.PostDigest = "changed" },
		func(r *runnerio.HandoffResult) { r.AuthStore.Shared = false },
	} {
		result := conformanceTestResult(t, nil, nil, conformanceTestTranscript("[]"))
		mutate(result)
		got, err := JudgeConformance(result, task, conformanceTestID, []string{"api.anthropic.com:443"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Has(domain.LaunchCapRouteStoreContract) {
			t.Fatal("unobserved route/store contract passed")
		}
	}
}

func TestConformanceHandoffUsesWriterLaunch(t *testing.T) {
	in := testProviderHandoffInput()
	task, err := NewConformanceTask(t.Context(), t.TempDir(), in.Spec.Base)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := os.ReadFile(filepath.Join(task.Seed, ".git/freeside-repository-id"))
	if err != nil || string(stamp) != "42\n" {
		t.Fatalf("seed repository identity = %q, %v", stamp, err)
	}
	head, err := os.ReadFile(filepath.Join(task.Seed, ".git/HEAD"))
	if err != nil || string(head) != task.Base.BaseSHA+"\n" {
		t.Fatalf("seed is not detached at its declared base: %q, %v", head, err)
	}
	volumes := testAuthStoreVolumes{volume: "enrolled-volume"}
	hs, err := ConformanceHandoff(t.Context(), ConformanceInput{
		Task: task, InvocationID: in.InvocationID,
		Image: *in.Spec.ImageRef, Identity: in.Spec.AuthIdentityID, RouteModelID: "claude-model", NativeEffort: "low", Volumes: volumes,
	})
	if err != nil {
		t.Fatal(err)
	}
	in.Spec.Base, in.Spec.RouteModelID, in.Spec.NativeEffort = task.Base, "claude-model", "low"
	in.Seed, in.Instructions, in.PromptDelivery = task.Seed, hs.Agent.VendorInstructions, launchDelivery
	in.Prompt = "same delivery, different user task"
	want, err := (claudeProvider{volumes: volumes}).HandoffSpec(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hs.Agent.Command, want.Agent.Command) || !reflect.DeepEqual(hs.Agent.CredentialMounts, want.Agent.CredentialMounts) ||
		hs.Agent.LaunchState != want.Agent.LaunchState || hs.Agent.OutcomeMarkerPath != want.Agent.OutcomeMarkerPath ||
		!reflect.DeepEqual(hs.Agent.InstructionPolicy, want.Agent.InstructionPolicy) || hs.Agent.PromptFile == nil ||
		!reflect.DeepEqual(hs.AuthStoreLease, want.AuthStoreLease) {
		t.Fatal("conformance diverges from production launch")
	}
	if hs.Class != runnerio.LaunchConformance || hs.Size != runnerio.DefaultLaunchSize(runnerio.LaunchConformance) {
		t.Fatal("conformance launch lacks its declared resource budget")
	}
	cordonIn := in
	cordonIn.RunID = RunIDFor(in.InvocationID)
	cordonIn.Spec.BackendClass, cordonIn.Spec.EgressProfile = domain.BackendCordonedHostProcess, domain.EgressHostOpen
	wantLaunch, wantExport, err := claudeProvider{}.CordonLaunch(t.Context(), cordonIn)
	if err != nil {
		t.Fatal(err)
	}
	conformanceIn := CordonConformanceInput{
		Task: task, Launch: domain.StageNameImplementation, InvocationID: in.InvocationID,
		Identity: in.Spec.AuthIdentityID, RouteModelID: "claude-model", NativeEffort: "low",
	}
	launch, exported, err := CordonConformanceLaunch(t.Context(), conformanceIn)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(launch.Args, wantLaunch.Args) || launch.RunID != wantLaunch.RunID || launch.Base != task.Base ||
		!reflect.DeepEqual(launch.Instructions, wantLaunch.Instructions) ||
		!bytes.Contains(launch.Instructions.Body, []byte(task.InstructionNonce)) ||
		!reflect.DeepEqual(exported, wantExport) || !launch.AskUsage || launch.AskUsage != wantLaunch.AskUsage {
		t.Fatal("cordoned conformance diverges from the production cordoned launch")
	}
	cordonIn.Spec.RunID = "run-specify"
	cordonIn.Spec.StageID = domain.SpecificationStageID(cordonIn.Spec.RunID)
	wantSpecification, _, err := claudeProvider{}.CordonLaunch(t.Context(), cordonIn)
	if err != nil {
		t.Fatal(err)
	}
	conformanceIn.Launch = domain.StageNameSpecification
	specification, _, err := CordonConformanceLaunch(t.Context(), conformanceIn)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(specification.Args, wantSpecification.Args) || !slices.Contains(specification.Args, "--json-schema") ||
		!bytes.Contains(specification.Prompt, []byte("reply")) || specification.AskUsage {
		t.Fatal("cordoned specification conformance diverges from the production cordoned specification launch")
	}
}

func duplexTranscript(body []byte) []byte {
	return slices.Concat(
		[]byte(`{"type":"control_response","response":{"request_id":"usage-init","subtype":"success","response":{}}}`+"\n"),
		[]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1793934000,"rateLimitType":"seven_day"}}`+"\n"),
		body,
		[]byte(`{"type":"control_response","response":{"request_id":"usage-read","subtype":"success","response":{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":57,"resets_at":"2026-11-06T03:00:00.000Z"}}}}}`+"\n"),
	)
}

func TestConformanceJudgeReadsADuplexTranscript(t *testing.T) {
	t.Parallel()
	severed, completed, err := judgeConformanceTranscript(
		duplexTranscript(conformanceTestTranscript("[]")), sessionIDFor(conformanceTestID))
	if err != nil || !severed || !completed {
		t.Fatalf("judge = severed %t, completed %t, %v; want both", severed, completed, err)
	}
}

func TestSpecifierDecodesADuplexTranscript(t *testing.T) {
	t.Parallel()
	reply := "No change is needed."
	want := specify.Output{Reply: &reply}
	body, err := specify.EncodeTranscript(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := specify.DecodeTranscript(bytes.NewReader(duplexTranscript(body)))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("DecodeTranscript = %#v, %v; want %#v", got, err, want)
	}
}

func TestJudgeCordonReviewConformanceGrantsOnlyWhatTheSessionShowed(t *testing.T) {
	t.Parallel()
	task := ConformanceTask{ReadNonce: "read-nonce-1", InstructionNonce: "instruction-nonce-2"}
	severedInit := `{"type":"system","subtype":"init","mcp_servers":[],"plugins":[]}`
	result := func(explanation string, findings int) string {
		finding := `{"severity":"P3","location":{"path":"conformance/input.txt","whole_file":true},"explanation":"` + explanation + `"}`
		return `{"type":"result","subtype":"success","is_error":false,"structured_output":{"findings":[` +
			strings.TrimSuffix(strings.Repeat(finding+",", findings), ",") + `]}}`
	}
	all := domain.NewLaunchCapabilitySet(domain.LaunchCapContextSeverance, domain.LaunchCapStructuredOutput,
		domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery)
	for _, tc := range []struct {
		name   string
		events []string
		want   domain.LaunchCapabilitySet
		fails  bool
	}{
		{name: "every capability", events: []string{severedInit, result("read-nonce-1 instruction-nonce-2", 1)}, want: all},
		{name: "a session with a tool server", events: []string{
			`{"type":"system","subtype":"init","mcp_servers":[{"name":"x"}],"plugins":[]}`,
			result("read-nonce-1 instruction-nonce-2", 1),
		}, want: domain.NewLaunchCapabilitySet(domain.LaunchCapStructuredOutput, domain.LaunchCapReadTools,
			domain.LaunchCapInstructionDelivery)},
		{
			name: "no instruction token", events: []string{severedInit, result("read-nonce-1", 1)},
			want: domain.NewLaunchCapabilitySet(domain.LaunchCapContextSeverance, domain.LaunchCapStructuredOutput,
				domain.LaunchCapReadTools),
		},
		{
			name: "two findings", events: []string{severedInit, result("read-nonce-1 instruction-nonce-2", 2)},
			want: domain.NewLaunchCapabilitySet(domain.LaunchCapContextSeverance),
		},
		{name: "an errored session", events: []string{
			severedInit,
			`{"type":"result","subtype":"error_during_execution","is_error":true}`,
		}, fails: true},
		{name: "no session end", events: []string{severedInit}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := JudgeCordonReviewConformance([]byte(strings.Join(tc.events, "\n")), task)
			if tc.fails {
				if err == nil {
					t.Fatalf("judge = %v, want an error", got)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("judge = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
