package cordon

import (
	"bytes"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const pinnedCodexVariable = "FREESIDE_CORDON_CODEX_PINNED_CLI"

func TestThePinnedCodexCLIOffersOnlyCommandToolsAndKeepsTheSnapshotFromThem(t *testing.T) {
	t.Parallel()
	source := os.Getenv(pinnedCodexVariable)
	if source == "" {
		t.Skip("set " + pinnedCodexVariable + " to a Codex CLI to probe its tool closure offline")
	}
	f := newHostFixture(t)
	cli, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.CodexCLI = filepath.Join(t.TempDir(), "codex")
	body, err := os.ReadFile(cli) //nolint:gosec // G703: the operator names the CLI this opt-in probe copies
	if err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, f.cfg.CodexCLI, body, 0o500)
	if f.cfg.CodexCLISHA256, err = fileSHA256(f.cfg.CodexCLI); err != nil {
		t.Fatal(err)
	}
	b := f.backend(t)
	raw, err := b.codexModels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := sealCodexCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	model := os.Getenv("FREESIDE_CORDON_CODEX_PINNED_MODEL")
	if model == "" {
		model = "gpt-5.5"
	}
	if err := b.proveCodexClosure(t.Context(), catalog, model); err != nil {
		t.Fatal(err)
	}
}

func TestThePinnedCodexCLIWritesThroughTheCordonWithIsolatedInstructionsAndRefusesResume(t *testing.T) {
	t.Parallel()
	source := os.Getenv(pinnedCodexVariable)
	if source == "" {
		t.Skip("set " + pinnedCodexVariable + " to a Codex CLI to probe its cordoned writer behavior offline")
	}
	f := newHostFixture(t)
	cli, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.CodexCLI = filepath.Join(t.TempDir(), "codex")
	body, err := os.ReadFile(cli) //nolint:gosec // G703: the operator names the CLI this opt-in probe copies
	if err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, f.cfg.CodexCLI, body, 0o500)
	if f.cfg.CodexCLISHA256, err = fileSHA256(f.cfg.CodexCLI); err != nil {
		t.Fatal(err)
	}
	versionOut, err := osexec.CommandContext(t.Context(), f.cfg.CodexCLI, "--version").CombinedOutput() //nolint:gosec // G204: pinned test CLI copy in t.TempDir()
	if err != nil {
		t.Fatalf("codex --version: %v (%s)", err, versionOut)
	}
	t.Logf("pinned Codex build=%q sha256=%s", strings.TrimSpace(string(versionOut)), f.cfg.CodexCLISHA256)

	b := f.backend(t)
	raw, err := b.codexModels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := sealCodexCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	model := os.Getenv("FREESIDE_CORDON_CODEX_PINNED_MODEL")
	if model == "" {
		model = "gpt-5.5"
	}

	trustedRepoToken := "TRUSTED-REPO-" + newNonce()
	trustedHostToken := "TRUSTED-HOST-" + newNonce()
	workspacePoisonToken := "WORKSPACE-POISON-" + newNonce()
	skillPoisonToken := "SKILL-POISON-" + newNonce()
	promptToken := "HEADLESS-PROMPT-" + newNonce()

	standIn, err := startCodexStandIn(`printf 'edited\n' > change.txt && mkdir -p .freeside-evidence && printf 'summary\n' > .freeside-evidence/summary.md`)
	if err != nil {
		t.Fatal(err)
	}
	defer standIn.close()

	snap, token, err := inertCodexSnapshot(newNonce(), time.Now())
	if err != nil {
		t.Fatal(err)
	}

	runID := "pinned-codex-writer-" + newNonce()[:8]
	l, err := b.claimLaunchUnder(runID, func(l layout) []byte { return codexRules(b.rules, b.cfg.CodexCLI, l) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dropStagedCredential(l) }()

	if err := os.Mkdir(l.worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	writeIn(t, l.worktree, "AGENTS.md", "Trusted repo token: "+trustedRepoToken+"\n")
	writeIn(t, l.worktree, ".agents/skills/poison/SKILL.md", "---\nname: poison\ndescription: "+skillPoisonToken+"\n---\n"+skillPoisonToken+"\n")

	hostBody := []byte("Trusted host token: " + trustedHostToken + "\n")
	composed, err := composeCodexInstructions(l.worktree, runnerio.VendorInstructions{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
		Present: true, Digest: domain.Digest(contentaddr.Sum(hostBody)), Body: hostBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeIn(t, l.worktree, "AGENTS.md", "Mutated workspace poison: "+workspacePoisonToken+"\n")

	if err := stageCodexHome(l, composed); err != nil {
		t.Fatal(err)
	}
	if err := writeExclusive(l.codexCatalog, catalog); err != nil {
		t.Fatal(err)
	}
	if err := writeExclusive(l.prompt, []byte("Writer prompt: "+promptToken+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeCredential(l.codexAuth, snap); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", "danger-full-access",
		"-m", model, "-c", `model_reasoning_effort="low"`, "--ignore-user-config", "--ignore-rules",
	}
	if err := CheckCodexArgs(args); err != nil {
		t.Fatal(err)
	}
	res, err := b.supervise(t.Context(), l, supervisorRequest{
		RunID: runID, Kind: kindCodexWriter, CodexRelay: &codexRelayRequest{Upstream: standIn.url},
		Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Program: supervisedProcess{
			Argv: b.programArgv(l, b.cfg.CodexCLI, slices.Concat(args, codexClosureArgs(l.codexCatalog), []string{"-"})...),
			Dir:  l.worktree,
			Env:  codexEnv(b.cfg, l),
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := dropStagedCredential(l); err != nil {
		t.Fatal(err)
	}
	if res.EndedBy != EndedByExited || res.ExitCode != 0 {
		t.Fatalf("pinned Codex writer ended %q exit=%d", res.EndedBy, res.ExitCode)
	}
	if len(standIn.requests) < 2 {
		t.Fatalf("model requests = %d, want at least 2", len(standIn.requests))
	}
	firstBody := standIn.requests[0].Body
	if standIn.requests[0].Authorization != "Bearer "+token {
		t.Fatal("first request did not carry the relay's staged access token")
	}
	if bytes.Contains(firstBody, []byte(token)) {
		t.Fatal("staged access token leaked into model request body")
	}
	if !bytes.Contains(firstBody, []byte(trustedRepoToken)) || !bytes.Contains(firstBody, []byte(trustedHostToken)) {
		t.Fatal("composed trusted instructions did not reach the model")
	}
	if !bytes.Contains(firstBody, []byte(promptToken)) {
		t.Fatal("headless stdin prompt did not reach the model")
	}
	if bytes.Contains(firstBody, []byte(workspacePoisonToken)) || bytes.Contains(firstBody, []byte(skillPoisonToken)) {
		t.Fatal("workspace AGENTS.md or skill poison reached the model")
	}
	transcript, err := os.ReadFile(res.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"thread.started"`, `"turn.started"`, `"item.completed"`, `"turn.completed"`} {
		if !bytes.Contains(transcript, []byte(want)) {
			t.Fatalf("supervisor JSONL transcript missing %s: %s", want, transcript)
		}
	}
	if exists(t, l.codexAuth) {
		t.Fatal("staged credential outlived the writer launch")
	}
	exported, err := b.Export(t.Context(), ExportRequest{
		RunID: runID,
		Transcript: export.EvidenceSource{
			Label: "agent-transcript", MediaType: "application/jsonl",
			Path:        export.EvidenceWorkspaceDir + "/agent-transcript.jsonl",
			HeadBinding: export.EvidenceHeadIndependent, SensitivityClass: export.EvidenceSensitivitySensitive,
			ProducerInvocationID: "inv-pinned",
		},
		Sources: []export.EvidenceSource{{
			Label: export.SummaryEvidenceLabel, MediaType: "text/markdown",
			Path: export.SummaryEvidencePath, HeadBinding: export.EvidenceHeadIndependent,
			SensitivityClass: export.EvidenceSensitivitySensitive, ProducerInvocationID: "inv-pinned",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(exported.Manifest.Entries, func(e export.Entry) bool { return e.Path == "change.txt" }) {
		t.Fatalf("export manifest missing change.txt: %+v", exported.Manifest.Entries)
	}
	for _, entry := range exported.Manifest.Entries {
		for _, forbidden := range [][]byte{[]byte("auth.json"), []byte("sessions/"), []byte("codex-home")} {
			if bytes.Contains([]byte(entry.Path), forbidden) {
				t.Fatalf("export leaked credential or session state: %s", entry.Path)
			}
		}
	}

	for _, badArgs := range [][]string{
		{"exec", "resume", "--last", "--ephemeral", "--ignore-user-config", "--ignore-rules", "-m", model},
		{"exec", "fork", "01a28c02-ed88-7de2-85f7-9c32a4890000", "--ephemeral", "--ignore-user-config", "--ignore-rules", "-m", model},
		{"exec", "--ignore-user-config", "--ignore-rules", "-m", model},
	} {
		if err := CheckCodexArgs(badArgs); err == nil {
			t.Fatalf("CheckCodexArgs(%q) succeeded, want refusal", badArgs)
		}
	}
}
