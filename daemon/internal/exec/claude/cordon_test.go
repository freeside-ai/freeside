package claude

import (
	"bytes"
	"context"
	"errors"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
)

func testCordonInput() stage.ProviderHandoffInput {
	in := testProviderHandoffInput()
	in.Spec.BackendClass = domain.BackendCordonedHostProcess
	in.Spec.EgressProfile = domain.EgressHostOpen
	return in
}

func TestCordonLaunchArgs(t *testing.T) {
	t.Parallel()
	base := testCordonInput()
	session := sessionIDFor(base.InvocationID)
	cli := []string{
		"-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions",
		"--safe-mode", "--session-id", session,
	}
	writerCLI := append(slices.Clone(cli), "--tools", "Bash,Edit,Read,Write,WebFetch,WebSearch,Task")
	for _, tc := range []struct {
		name   string
		edit   func(*stage.ProviderHandoffInput)
		want   []string
		inputs []runnerio.InputFile
	}{
		{name: "plain", edit: func(*stage.ProviderHandoffInput) {}, want: writerCLI},
		{name: "input files", edit: func(in *stage.ProviderHandoffInput) {
			in.Spec.StageInputs = &domain.StageInputSnapshot{Attachments: []domain.StageInputAttachment{
				{Digest: testDigest([]byte("a")), Name: "task/shot.png", MediaType: domain.TaskAttachmentMediaPNG, SizeBytes: 1},
				{Digest: testDigest([]byte("b")), Name: "discussion/4/1.bin", MediaType: domain.TaskAttachmentMediaOctetStream, SizeBytes: 1},
			}}
		}, want: writerCLI, inputs: []runnerio.InputFile{
			{Name: "task/shot.png", Digest: testDigest([]byte("a")), SizeBytes: 1},
			{Name: "discussion/4/1.bin", Digest: testDigest([]byte("b")), SizeBytes: 1},
		}},
		{name: "instructions", edit: func(in *stage.ProviderHandoffInput) {
			in.Instructions.Present, in.Instructions.Body = true, []byte("# Host\nBe terse.\n")
		}, want: writerCLI},
		{name: "specification with model and effort", edit: func(in *stage.ProviderHandoffInput) {
			in.Spec.RunID = "run-provider-spec"
			in.Spec.StageID = domain.SpecificationStageID(in.Spec.RunID)
			in.Spec.RouteModelID, in.Spec.NativeEffort = "claude-opus-5-5", "xhigh"
		}, want: append(slices.Clone(cli),
			"--json-schema", specify.OutputJSONSchema, "--model", "claude-opus-5-5", "--effort", "xhigh",
			"--tools", "Bash,Read,Task")},
		{name: "simulator", edit: func(in *stage.ProviderHandoffInput) {
			in.Spec.BackendClass = domain.BackendUncordonedSimulatorHostProcess
		}, want: writerCLI},
		{name: "simulator with instructions", edit: func(in *stage.ProviderHandoffInput) {
			in.Spec.BackendClass = domain.BackendUncordonedSimulatorHostProcess
			in.Instructions.Present, in.Instructions.Body = true, []byte("# Host\nBe terse.\n")
		}, want: writerCLI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := testCordonInput()
			tc.edit(&in)
			launch, req, err := (claudeProvider{}).CordonLaunch(context.Background(), in)
			if err != nil {
				t.Fatalf("CordonLaunch: %v", err)
			}
			if !slices.Equal(launch.Args, tc.want) {
				t.Fatalf("args = %q\nwant %q", launch.Args, tc.want)
			}
			if launch.InvocationID != in.InvocationID || launch.RunID != in.RunID || req.RunID != in.RunID ||
				launch.Base != in.Spec.Base || !bytes.Equal(launch.Prompt, []byte(in.Prompt)) ||
				!slices.Equal(launch.Inputs, tc.inputs) {
				t.Fatalf("launch = %+v, req run %q; want the input's identity, base, prompt, and input files", launch, req.RunID)
			}
			if !reflect.DeepEqual(launch.Instructions, in.Instructions) {
				t.Fatalf("launch instructions = %+v, want the input's %+v", launch.Instructions, in.Instructions)
			}
			if specification := in.Spec.StageID == domain.SpecificationStageID(in.Spec.RunID); launch.AskUsage == specification {
				t.Fatalf("launch reads usage %t, want it on a writer turn and off for the specifier", launch.AskUsage)
			}
		})
	}
}

func TestCordonLaunchDeclaresTheWardedSources(t *testing.T) {
	t.Parallel()
	in := testCordonInput()
	_, req, err := (claudeProvider{}).CordonLaunch(context.Background(), in)
	if err != nil {
		t.Fatalf("CordonLaunch: %v", err)
	}
	if path.Dir(req.Transcript.Path) != export.EvidenceWorkspaceDir ||
		req.Transcript.SensitivityClass != export.EvidenceSensitivitySensitive {
		t.Fatalf("transcript = %+v, want a sensitive source directly under %s", req.Transcript, export.EvidenceWorkspaceDir)
	}
	warded := testProviderHandoffInput()
	hs, err := (claudeProvider{volumes: testAuthStoreVolumes{volume: "provider-volume"}}).
		HandoffSpec(context.Background(), warded)
	if err != nil {
		t.Fatalf("HandoffSpec: %v", err)
	}
	command := strings.Join(hs.Agent.Command, " ")
	labels := []string{req.Transcript.Label}
	for _, s := range append([]export.EvidenceSource{req.Transcript}, req.Sources...) {
		if s.ProducerInvocationID != string(in.InvocationID) {
			t.Errorf("source %s names producer %q", s.Label, s.ProducerInvocationID)
		}
		if !strings.Contains(command, shellQuote(evidenceSourceFragment(s.Label, s))) {
			t.Errorf("source %s isn't one the warded launcher declares", s.Label)
		}
		labels = append(labels, s.Label)
	}
	for _, want := range []string{
		export.PublicationEvidenceLabel, export.SummaryEvidenceLabel, export.BlockedEvidenceLabel,
		export.ScopeConflictEvidenceLabel, export.ReviewGuideEvidenceLabel,
	} {
		if !slices.Contains(labels, want) {
			t.Errorf("cordoned sources %v omit %s", labels, want)
		}
	}
}

func TestCordonLaunchRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*stage.ProviderHandoffInput)
	}{
		{"api key isolated", func(in *stage.ProviderHandoffInput) {
			in.Spec.CredentialMode = domain.CredentialAPIKeyIsolated
		}},
		{"ward egress", func(in *stage.ProviderHandoffInput) { in.Spec.EgressProfile = domain.EgressProviderOnly }},
		{"no auth identity", func(in *stage.ProviderHandoffInput) { in.Spec.AuthIdentityID = "" }},
		{"model delimiter", func(in *stage.ProviderHandoffInput) { in.Spec.RouteModelID = "claude,x" }},
		{"effort control character", func(in *stage.ProviderHandoffInput) { in.Spec.NativeEffort = "high\n" }},
		{"unknown delivery", func(in *stage.ProviderHandoffInput) { in.PromptDelivery = "file_v1" }},
		{"another vendor's instructions", func(in *stage.ProviderHandoffInput) {
			in.Instructions = instructions(domain.AgentVendorCodex, []byte("x"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := testCordonInput()
			tc.edit(&in)
			if _, _, err := (claudeProvider{}).CordonLaunch(context.Background(), in); !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("CordonLaunch = %v, want ErrUnsupportedStart", err)
			}
		})
	}
}

func instructions(vendor domain.AgentVendor, body []byte) runnerio.VendorInstructions {
	return runnerio.VendorInstructions{Vendor: vendor, Present: true, Body: body}
}

func TestCordonReviewArgsKeepTheWardedReviewFlags(t *testing.T) {
	t.Parallel()
	args, err := CordonReviewArgs("claude-opus-4-7", "high")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-p", "--output-format", "stream-json", "--verbose",
		"--json-schema", reviewjournal.ReviewFindingsJSONSchema,
		"--model", "claude-opus-4-7", "--effort", "high",
		"--no-session-persistence", "--safe-mode", "--dangerously-skip-permissions",
		"--allowedTools", "Read", "Grep", "Glob",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("CordonReviewArgs = %q, want %q", args, want)
	}
	for _, tc := range [][2]string{{"", "high"}, {"claude-opus-4-7", ""}, {"a,b", "high"}, {"claude-opus-4-7", "high\n"}} {
		if _, err := CordonReviewArgs(tc[0], tc[1]); !errors.Is(err, ErrUnsupportedStart) {
			t.Errorf("CordonReviewArgs(%q, %q) = %v, want %v", tc[0], tc[1], err, ErrUnsupportedStart)
		}
	}
}
