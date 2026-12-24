package stage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

func writeEvidenceBlob(t *testing.T, dir string, body []byte) domain.Digest {
	t.Helper()
	sum := sha256.Sum256(body)
	hexDigits := hex.EncodeToString(sum[:])
	blobDir := filepath.Join(dir, export.EvidenceBlobsDirname, "sha256")
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		t.Fatalf("stage evidence dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, hexDigits), body, 0o600); err != nil {
		t.Fatalf("stage evidence blob: %v", err)
	}
	return domain.Digest("sha256:" + hexDigits)
}

func TestTruncateFailureSummaryPreservesUTF8WithinTheByteCap(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("a", maxSummaryBytes-4) + "€-tail"
	got := truncateFailureSummary(input)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated summary is not valid UTF-8: %q", got)
	}
	if len(got) > maxSummaryBytes {
		t.Fatalf("truncated summary is %d bytes, cap is %d", len(got), maxSummaryBytes)
	}
	if !strings.Contains(got, "…") {
		t.Fatalf("truncated summary %q has no elision marker", got)
	}
	if !strings.HasSuffix(got, "€-tail") {
		t.Fatalf("truncated summary %q lost the tail of the failure", got)
	}

	invalid := strings.Repeat("a", maxSummaryBytes) + string([]byte{0xff})
	if got := truncateFailureSummary(invalid); !utf8.ValidString(got) || len(got) > maxSummaryBytes {
		t.Fatalf("normalized summary = %q (%d bytes), want valid UTF-8 within cap", got, len(got))
	}
}

func TestEvidenceIsPersistedBeforeTheExportIsRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	artifacts := newStubArtifacts()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.artifacts = artifacts

	dir := t.TempDir()
	transcript := []byte(`{"type":"result","subtype":"success"}` + "\n")
	digest := writeEvidenceBlob(t, dir, transcript)
	out := exportOutcome{
		dir: dir, evidencePresent: true,
		evidence: export.EvidenceManifest{
			Version: export.EvidenceManifestVersion,
			Entries: []export.EvidenceEntry{{
				Label: "agent-transcript", MediaType: "application/jsonl",
				Size: int64(len(transcript)), Digest: export.Digest(digest),
			}},
		},
	}
	in := intent{InvocationID: testInvoke}

	digests, err := d.persistEvidence(ctx, in, out, nil, nil)
	if err != nil {
		t.Fatalf("persistEvidence: %v", err)
	}
	if len(digests) != 1 || digests[0] != digest {
		t.Fatalf("returned digests = %v, want [%s]", digests, digest)
	}
	stored, ok := artifacts.blobs[digest]
	if !ok {
		t.Fatal("evidence blob was never stored; the result would name unresolvable content")
	}
	if string(stored) != string(transcript) {
		t.Fatalf("stored bytes = %q, want the released transcript", stored)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove export dir: %v", err)
	}
	if _, ok := artifacts.blobs[digest]; !ok {
		t.Fatal("evidence did not survive removal of the export directory")
	}
}

func TestUsageExtractorReceivesAuthenticatedEvidence(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	dir := t.TempDir()
	evidence := export.EvidenceManifest{Version: export.EvidenceManifestVersion, Entries: []export.EvidenceEntry{}}
	want := []exec.UsageMeasurement{{
		Source: domain.UsageSourceAdapterTranscript,
		Kind:   domain.UsageMeasurementReportedUsage,
		Metric: "input_tokens", Unit: "tokens", Quantity: 12,
		Sequence: 1, ObservedAt: fixedNow,
	}}
	d.provider = testProvider{usageExtractor: func(
		evidenceDir string, got export.EvidenceManifest, observedAt time.Time,
	) ([]exec.UsageMeasurement, error) {
		if evidenceDir != filepath.Join(dir, export.EvidenceBlobsDirname) {
			t.Fatalf("evidence dir = %q", evidenceDir)
		}
		if !reflect.DeepEqual(got, evidence) || !observedAt.Equal(fixedNow) {
			t.Fatalf("extractor got evidence=%#v observed_at=%v", got, observedAt)
		}
		return want, nil
	}}
	got, _ := d.extractUsage(intent{InvocationID: testInvoke}, exportOutcome{
		dir: dir, evidence: evidence, evidencePresent: true,
	}, fixedNow)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %#v, want %#v", got, want)
	}
}

func testClaudeUsage() *exec.ClaudeUsageCapture {
	resets := time.Date(2026, 11, 6, 3, 0, 0, 0, time.UTC)
	return &exec.ClaudeUsageCapture{
		ObservedAt: fixedNow,
		Windows:    []exec.ClaudeUsageWindow{{Window: "seven_day", UsedPercent: 57, ResetsAt: &resets}},
		Events:     []exec.ClaudeRateLimitEvent{{Window: "seven_day", Status: "allowed", ResetsAt: &resets}},
	}
}

func TestStoredIntentKeepsTheClaudeUsage(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	for name, capture := range map[string]*exec.ClaudeUsageCapture{
		"without a capture": nil,
		"with a capture":    testClaudeUsage(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := testHandoffIntent(t, d)
			in.Phase = phaseCommitted
			in.Result = &exec.StageResult{
				InvocationID: in.InvocationID, Status: exec.StatusCompleted, ClaudeUsage: capture,
			}
			body, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			if capture == nil && strings.Contains(string(body), "claude_usage") {
				t.Fatalf("a result without a capture encodes the field: %s", body)
			}
			restored, err := decodeIntent(body)
			if err != nil {
				t.Fatalf("decodeIntent: %v", err)
			}
			if !reflect.DeepEqual(restored.Result, in.Result) {
				t.Fatalf("restored result = %#v, want %#v", restored.Result, in.Result)
			}
		})
	}
	t.Run("out-of-range share", func(t *testing.T) {
		t.Parallel()
		in := testHandoffIntent(t, d)
		in.Phase = phaseCommitted
		capture := testClaudeUsage()
		capture.Windows[0].UsedPercent = 140
		in.Result = &exec.StageResult{
			InvocationID: in.InvocationID, Status: exec.StatusCompleted, ClaudeUsage: capture,
		}
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeIntent(body); !errors.Is(err, exec.ErrInvalidClaudeUsage) {
			t.Fatalf("decodeIntent = %v, want ErrInvalidClaudeUsage", err)
		}
	})
}

func TestUsageExtractorFailureDoesNotFailTheStage(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.provider = testProvider{usageExtractor: func(
		string, export.EvidenceManifest, time.Time,
	) ([]exec.UsageMeasurement, error) {
		return nil, errors.New("telemetry unreadable")
	}}
	if got, capture := d.extractUsage(intent{InvocationID: testInvoke}, exportOutcome{
		dir: t.TempDir(), evidencePresent: true,
	}, fixedNow); got != nil || capture != nil {
		t.Fatalf("usage = %#v, capture = %#v; want nil after optional extraction failure", got, capture)
	}
}

func TestCompletedExportHandsItsUsageToTheRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, base := emptyBaseRepo(t)
	released := timestampTestExport(t, base)
	evidence := export.EvidenceManifest{Version: export.EvidenceManifestVersion, Entries: []export.EvidenceEntry{}}
	body, err := evidence.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(released.Dir, export.EvidenceFilename), body, 0o600); err != nil {
		t.Fatal(err)
	}
	released.Evidence, released.EvidencePresent = evidence, true
	pinned := fixedNow.Add(5 * time.Minute)
	released.RecordedAt = pinned
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.seeder = recoveryGitSeeder{repo: repo}
	d.provider = testProvider{usageExtractor: func(
		_ string, _ export.EvidenceManifest, observedAt time.Time,
	) ([]exec.UsageMeasurement, error) {
		return []exec.UsageMeasurement{{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "input_tokens", Unit: "tokens", Quantity: 12, Sequence: 1, ObservedAt: observedAt,
		}}, nil
	}, usageCapture: testClaudeUsage()}
	want := []exec.UsageMeasurement{{
		Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
		Metric: "input_tokens", Unit: "tokens", Quantity: 12, Sequence: 1, ObservedAt: pinned,
	}}
	spec := testStartSpec()
	spec.Base.BaseSHA = base
	orphanWithSpec(t, d, phaseExported, released, spec)
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "export")
	if err := os.CopyFS(backup, os.DirFS(released.Dir)); err != nil {
		t.Fatal(err)
	}
	now := fixedNow.Add(time.Hour)
	d.now = func() time.Time { return now }
	var result exec.StageResult
	for attempt := range 2 {
		if attempt > 0 {
			if err := os.CopyFS(released.Dir, os.DirFS(backup)); err != nil {
				t.Fatal(err)
			}
		}
		result, err = d.completeReleasedExportWithOptions(
			ctx, in, in.Export.outcome(), d.authority.ImportOptionsRecord)
		if err != nil || result.Status != exec.StatusCompleted {
			t.Fatalf("attempt %d = %+v, %v; want completed", attempt, result, err)
		}
		if !reflect.DeepEqual(result.Usage, want) {
			t.Fatalf("attempt %d result usage = %#v, want %#v", attempt, result.Usage, want)
		}
		if !reflect.DeepEqual(result.ClaudeUsage, testClaudeUsage()) {
			t.Fatalf("attempt %d result capture = %#v, want the extracted capture", attempt, result.ClaudeUsage)
		}
		if got := exports.replays[testInvoke].Usage; !reflect.DeepEqual(got, want) {
			t.Fatalf("attempt %d recorded usage = %#v, want %#v", attempt, got, want)
		}
		if got := exports.replays[testInvoke].ClaudeUsage; !reflect.DeepEqual(got, testClaudeUsage()) {
			t.Fatalf("attempt %d recorded capture = %#v, want the extracted capture", attempt, got)
		}
		now = now.Add(time.Hour)
	}
	if err := d.commitResult(testInvoke, result); err != nil {
		t.Fatal(err)
	}
	loaded, err := d.LoadExecutionReplay(ctx, testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Usage != nil || loaded.ClaudeUsage != nil {
		t.Fatalf("loaded replay usage = %#v, capture = %#v; want none", loaded.Usage, loaded.ClaudeUsage)
	}
}

func TestExportWithoutUsageIsLogged(t *testing.T) {
	t.Parallel()
	in := intent{InvocationID: testInvoke, RunID: testRunIDFor(testInvoke)}
	for name, out := range map[string]exportOutcome{
		"no evidence":    {dir: t.TempDir()},
		"empty evidence": {dir: t.TempDir(), evidencePresent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newTestDriver(t, &stubGate{}, newStubExports())
			handler := &captureHandler{}
			d.logger = slog.New(handler)
			if got, capture := d.extractUsage(in, out, fixedNow); got != nil || capture != nil {
				t.Fatalf("usage = %#v, capture = %#v; want none", got, capture)
			}
			records := handler.snapshot()
			if len(records) != 1 || records[0].level != slog.LevelWarn ||
				records[0].attrs["invocation"] != string(testInvoke) ||
				records[0].attrs["run"] != in.RunID {
				t.Fatalf("log records = %#v, want one warning naming the invocation", records)
			}
		})
	}
}

func TestEvidenceBlobMissingFromTheExportFailsTheStage(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	out := exportOutcome{
		dir: t.TempDir(), evidencePresent: true,
		evidence: export.EvidenceManifest{
			Version: export.EvidenceManifestVersion,
			Entries: []export.EvidenceEntry{{
				Label: "agent-transcript", MediaType: "application/jsonl", Size: 1,
				Digest: export.Digest("sha256:" + strings.Repeat("ab", 32)),
			}},
		},
	}
	if _, err := d.persistEvidence(context.Background(), intent{InvocationID: testInvoke}, out, nil, nil); err == nil {
		t.Fatal("a missing evidence blob was accepted")
	}
}

func TestProductionReplayBytesOutliveTheReleasedDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	artifacts := newStubArtifacts()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.artifacts = artifacts
	dir := t.TempDir()
	body := []byte("candidate bytes\n")
	sum := sha256.Sum256(body)
	hexDigits := hex.EncodeToString(sum[:])
	digest := domain.Digest("sha256:" + hexDigits)
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, hexDigits), body, 0o600); err != nil {
		t.Fatal(err)
	}
	mode := "100644"
	size := int64(len(body))
	exportDigest := export.Digest(digest)
	out := exportOutcome{
		dir: dir,
		manifest: export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{{
			Path: "README.md", Kind: export.EntryRegular,
			Mode: &mode, Size: &size, Digest: &exportDigest,
		}}},
		commitPlanPresent: true,
	}
	plan := []byte(`{"commits":[{"message":"Keep replay exact","paths":["README.md"]}]}`)
	if err := os.WriteFile(filepath.Join(dir, export.CommitPlanFilename), plan, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.persistRepositoryBlobs(ctx, out); err != nil {
		t.Fatalf("persistRepositoryBlobs: %v", err)
	}
	planDigest, err := d.persistCommitPlan(ctx, out)
	if err != nil {
		t.Fatalf("persistCommitPlan: %v", err)
	}
	if planDigest == nil {
		t.Fatal("commit plan digest was not retained")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := artifacts.blobs[digest]; !bytes.Equal(got, body) {
		t.Fatalf("stored repository blob = %q", got)
	}
	if got := artifacts.blobs[*planDigest]; !bytes.Equal(got, plan) {
		t.Fatalf("stored commit plan = %q", got)
	}
}

func TestPersistRepositoryBlobsSkipsWithheldBlobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	artifacts := newStubArtifacts()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.artifacts = artifacts
	dir := t.TempDir()
	body := []byte("candidate bytes\n")
	sum := sha256.Sum256(body)
	hexDigits := hex.EncodeToString(sum[:])
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, hexDigits), body, 0o600); err != nil {
		t.Fatal(err)
	}
	mode := "100644"
	size := int64(len(body))
	stored := export.Digest("sha256:" + hexDigits)
	withheld := export.Digest("sha256:" + strings.Repeat("ab", 32))
	withheldSize := int64(200 << 20)
	entries := []export.Entry{
		{Path: "README.md", Kind: export.EntryRegular, Mode: &mode, Size: &size, Digest: &stored},
		{
			Path: "app/.build/debug/Tests.xctest", Kind: export.EntryRegular,
			Mode: &mode, Size: &withheldSize, Digest: &withheld, BlobOmitted: true,
		},
	}
	out := exportOutcome{dir: dir, manifest: export.Manifest{Version: export.ManifestVersion, Entries: entries}}
	if err := d.persistRepositoryBlobs(ctx, out); err != nil {
		t.Fatalf("persistRepositoryBlobs with a withheld blob: %v", err)
	}
	if got := artifacts.blobs[domain.Digest(stored)]; !bytes.Equal(got, body) {
		t.Fatalf("stored repository blob = %q", got)
	}
	if _, ok := artifacts.blobs[domain.Digest(withheld)]; ok {
		t.Fatal("a withheld blob reached durable storage")
	}
}

func TestEvidenceFailureLeavesNoExecutionExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	dir := t.TempDir()
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	evidence := export.EvidenceManifest{
		Version: export.EvidenceManifestVersion,
		Entries: []export.EvidenceEntry{{
			Label: "missing", MediaType: "text/plain", Size: 1,
			Digest: export.Digest("sha256:" + strings.Repeat("ab", 32)),
			Provenance: export.EvidenceProvenance{
				ProducerClass:        export.EvidenceProducerAgent,
				ProducerInvocationID: string(testInvoke),
				HeadBinding:          export.EvidenceHeadIndependent,
				SensitivityClass:     export.EvidenceSensitivityNormal,
			},
		}},
	}
	evidenceBody, err := evidence.Encode()
	if err != nil {
		t.Fatalf("encode evidence: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), manifestBody, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, export.EvidenceFilename), evidenceBody, 0o600); err != nil {
		t.Fatalf("write evidence: %v", err)
	}
	manifestDigest := digestOf(manifestBody)
	evidenceDigest := digestOf(evidenceBody)
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID:           testInvoke,
		AdmissionID:            domain.Digest("sha256:" + strings.Repeat("44", 32)),
		ObservedBaseSHA:        testBase.BaseSHA,
		HeadSHA:                strings.Repeat("c", 40),
		ManifestDigest:         manifestDigest,
		EvidenceManifestDigest: &evidenceDigest,
		RecordedAt:             fixedNow,
	})
	if err != nil {
		t.Fatalf("new export: %v", err)
	}
	out := exportOutcome{dir: dir, manifest: manifest, evidence: evidence, evidencePresent: true}
	if _, _, err := d.persistReleasedMaterial(ctx, intent{InvocationID: testInvoke}, out, record, nil, true); err == nil {
		t.Fatal("missing evidence was accepted")
	}
	if len(exports.records) != 0 {
		t.Fatal("ExecutionExport was recorded before its evidence became durable")
	}
}

func TestRecoveryRefusesUnownedExportPathWithoutDeletingIt(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	dir := t.TempDir()
	marker := filepath.Join(dir, "keep")
	if err := os.WriteFile(marker, []byte("owned by test"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	in := intent{
		InvocationID: testInvoke,
		RunID:        testRunIDFor(testInvoke),
		Spec:         testStartSpec(),
		Export:       &releasedExport{Dir: dir},
	}
	if err := d.recoverExported(context.Background(), in); !errors.Is(err, ErrUnsupportedStart) {
		t.Fatalf("recover unowned path error = %v, want ErrUnsupportedStart", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("unowned path was modified: %v", err)
	}
}

func TestRecoveryRefusesSamePrefixExportNotIssuedByTheWard(t *testing.T) {
	t.Parallel()
	refused := errors.New("fixture: export directory not journal-bound")
	gate := &stubGate{authenticateFn: func(runID, exportDir string) error {
		if runID != testRunIDFor(testInvoke) || exportDir == "" {
			t.Fatalf("authenticate args = %q/%q", runID, exportDir)
		}
		return refused
	}}
	d := newTestDriver(t, gate, newStubExports())
	dir, err := os.MkdirTemp("", "freeside-handoff-"+testRunIDFor(testInvoke)+"-out-")
	if err != nil {
		t.Fatalf("create counterfeit export: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	marker := filepath.Join(dir, "keep")
	if err := os.WriteFile(marker, []byte("counterfeit"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	in := intent{
		InvocationID: testInvoke,
		RunID:        testRunIDFor(testInvoke),
		Spec:         testStartSpec(),
		Export:       &releasedExport{Dir: dir},
	}
	if err := d.recoverExported(context.Background(), in); !errors.Is(err, refused) {
		t.Fatalf("recover counterfeit export = %v, want journal refusal", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("counterfeit export was modified: %v", err)
	}
}

func TestPartitionFindingsByProfile(t *testing.T) {
	t.Parallel()
	findings := []importer.Finding{
		{Kind: importer.FindingAllowlistViolation, Path: "dist/bundle.js"},
		{Kind: importer.FindingSizeViolation, Path: "dist/big.bin"},
		{Kind: importer.FindingSecret, Path: "config.yaml"},
	}
	fatalStrict, tolStrict := partitionFindings(findings, nil, "")
	if len(fatalStrict) != 3 || len(tolStrict) != 0 {
		t.Fatalf("publish-strict partition = %d fatal, %d tolerated; want 3, 0",
			len(fatalStrict), len(tolStrict))
	}
	advisory := importer.Finding{Kind: importer.FindingReviewerInstructionPath, Path: "AGENTS.md"}
	fatalAdvisory, tolAdvisory := partitionFindings(append(findings, advisory), nil, "")
	if len(fatalAdvisory) != 3 || len(tolAdvisory) != 1 || tolAdvisory[0].Path != "AGENTS.md" {
		t.Fatalf("publish-strict partition with advisory = %d fatal, %+v tolerated; want 3 fatal and the instruction path",
			len(fatalAdvisory), tolAdvisory)
	}
	spec := importer.FindingProfileSpecification
	fatalSpec, tolSpec := partitionFindings(findings, &spec, "")
	if len(fatalSpec) != 1 || fatalSpec[0].Kind != importer.FindingSecret {
		t.Fatalf("specification fatal = %+v, want only the secret", fatalSpec)
	}
	if len(tolSpec) != 2 {
		t.Fatalf("specification tolerated = %d, want 2 debris findings", len(tolSpec))
	}
}

func TestImportFailureClassificationDefaultsToRetryable(t *testing.T) {
	t.Parallel()
	definitive := []error{
		importer.ErrManifestInvalid,
		importer.ErrManifestTooLarge,
		importer.ErrEvidenceInvalid,
		importer.ErrEvidenceMediaMismatch,
		importer.ErrCommitPlanCollision,
		importer.ErrGitPathInjection,
		importer.ErrPathConflict,
		importer.ErrOrphanBlob,
		importer.ErrDigestMismatch,
		importer.ErrSizeMismatch,
		importer.ErrBlobTooLarge,
	}
	for _, err := range definitive {
		if !isDefinitiveImportRejection(fmt.Errorf("wrapped: %w", err)) {
			t.Errorf("%v was not classified as a definitive export rejection", err)
		}
	}
	operational := []error{
		importer.ErrManifestUnreadable,
		importer.ErrEvidenceUnreadable,
		importer.ErrCommitPlanUnreadable,
		importer.ErrHandoffUnreadable,
		importer.ErrMissingBlob,
		importer.ErrGitPlumbing,
		importer.ErrInvalidOptions,
		errors.New("ambiguous export-store failure"),
		context.Canceled,
	}
	for _, err := range operational {
		if isDefinitiveImportRejection(fmt.Errorf("wrapped: %w", err)) {
			t.Errorf("%v was classified as a definitive export rejection", err)
		}
	}
}

func TestAmbiguousExportCompletionPreservesReleasedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(marker, []byte("released"), 0o600); err != nil {
		t.Fatalf("write released marker: %v", err)
	}
	ambiguous := errors.New("execution export write returned an ambiguous error")

	if _, err := classifyExportCompletion(dir, exec.StageResult{}, ambiguous); !errors.Is(err, ErrRecoveryRetryable) ||
		!errors.Is(err, ambiguous) {
		t.Fatalf("completion error = %v, want retryable ambiguous failure", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("released directory was not preserved: %v", err)
	}
}

func TestDefinitiveExportRejectionConsumesReleasedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rejected := fmt.Errorf("%w: malformed manifest", errDefinitiveExportRejection)
	wantUsage := []exec.UsageMeasurement{{
		Source: domain.UsageSourceAdapterTranscript,
		Kind:   domain.UsageMeasurementReportedUsage,
		Metric: "input_tokens", Unit: "tokens", Quantity: 12,
		Sequence: 1, ObservedAt: fixedNow,
	}}

	result, err := classifyExportCompletion(dir, exec.StageResult{Usage: wantUsage}, rejected)
	if !errors.Is(err, rejected) {
		t.Fatalf("completion error = %v, want definitive rejection", err)
	}
	if !reflect.DeepEqual(result.Usage, wantUsage) {
		t.Fatalf("rejected result usage = %#v, want %#v", result.Usage, wantUsage)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("definitively rejected directory still exists: %v", err)
	}
}

func TestDurableExportConflictPreservesReleasedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(marker, []byte("released"), 0o600); err != nil {
		t.Fatalf("write released marker: %v", err)
	}
	conflict := fmt.Errorf("%w: stored head differs", errExportAuthorityConflict)

	if _, err := classifyExportCompletion(dir, exec.StageResult{}, conflict); !errors.Is(err, conflict) ||
		errors.Is(err, ErrRecoveryRetryable) {
		t.Fatalf("completion error = %v, want non-retryable authority conflict", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("conflicting released directory was not preserved: %v", err)
	}
}

func TestReleasedExportPathUsesConfiguredDurableRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.exportRoot = root
	in := intent{RunID: testRunIDFor(testInvoke), Spec: testStartSpec()}
	valid := filepath.Join(root, "freeside-handoff-"+in.RunID+"-out-valid")
	if err := d.validateReleasedExportPath(in, valid); err != nil {
		t.Fatalf("configured durable export path: %v", err)
	}
	for _, path := range []string{
		filepath.Join(os.TempDir(), filepath.Base(valid)),
		filepath.Join(root, "freeside-handoff-"+in.RunID+"-out-"),
		filepath.Join(root, "freeside-handoff-foreign-out-valid"),
	} {
		if err := d.validateReleasedExportPath(in, path); err == nil {
			t.Errorf("accepted released export outside the exact run root: %q", path)
		}
	}
}

func TestReleasedExportBoundaryRejectsTamperedFields(t *testing.T) {
	t.Parallel()
	exportRoot := t.TempDir()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	d.exportRoot = exportRoot
	makeExport := func(t *testing.T) (intent, exportOutcome) {
		t.Helper()
		in := intent{
			InvocationID: testInvoke,
			RunID:        testRunIDFor(testInvoke),
			Spec:         testStartSpec(),
		}
		dir, err := os.MkdirTemp(exportRoot, "freeside-handoff-"+in.RunID+"-out-")
		if err != nil {
			t.Fatalf("create export: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}}
		body, err := manifest.Encode()
		if err != nil {
			t.Fatalf("encode manifest: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), body, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		return in, exportOutcome{
			dir: dir, manifest: manifest,
			observedBaseSHA: in.Spec.Base.BaseSHA,
		}
	}
	tests := []struct {
		name   string
		mutate func(t *testing.T, out *exportOutcome)
	}{
		{"observed base", func(_ *testing.T, out *exportOutcome) {
			out.observedBaseSHA = strings.Repeat("b", 40)
		}},
		{"manifest value", func(_ *testing.T, out *exportOutcome) {
			out.manifest.Version = "foreign"
		}},
		{"manifest bytes", func(t *testing.T, out *exportOutcome) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(out.dir, export.ManifestFilename), []byte("{}"), 0o600); err != nil {
				t.Fatalf("tamper manifest: %v", err)
			}
		}},
		{"unreported evidence", func(t *testing.T, out *exportOutcome) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(out.dir, export.EvidenceFilename), []byte("{}"), 0o600); err != nil {
				t.Fatalf("stage hidden evidence: %v", err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in, out := makeExport(t)
			tc.mutate(t, &out)
			if err := d.validateReleasedExport(in, out); err == nil {
				t.Fatal("tampered gate return was accepted")
			}
		})
	}
}

func rejectionIntent() intent {
	return intent{InvocationID: testInvoke, Spec: testStartSpec(), RecordedAt: fixedNow}
}

func specProfile() *importer.FindingProfile {
	p := importer.FindingProfileSpecification
	return &p
}

func TestSpecificationProfileToleratesWorkspaceDebris(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	imported := importer.Result{
		CommitSHA: strings.Repeat("c", 40),
		Findings: []importer.Finding{
			{Kind: importer.FindingAllowlistViolation, Path: "dist/bundle.js"},
			{Kind: importer.FindingSizeViolation, Path: "dist/big.bin"},
			{Kind: importer.FindingSecretScanSkipped, Path: "dist/big.bin"},
		},
	}
	if err := d.validateImportFindings(rejectionIntent(), imported, specProfile(), "", true); err != nil {
		t.Fatalf("specification profile rejected pure debris: %v", err)
	}
	if _, found, err := exports.LookupExportRejection(context.Background(), testInvoke); err != nil || found {
		t.Fatalf("tolerated debris recorded a rejection (found=%t, err=%v)", found, err)
	}
}

func TestValidateImportFindingsRejectsWithoutWriting(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	imported := importer.Result{
		CommitSHA: strings.Repeat("c", 40),
		Findings: []importer.Finding{
			{Kind: importer.FindingAllowlistViolation, Path: "dist/bundle.js"},
			{Kind: importer.FindingSecret, Path: "config.yaml", Rule: "aws_key", Line: 12},
		},
	}
	err := d.validateImportFindings(rejectionIntent(), imported, specProfile(), "", true)
	if !errors.Is(err, errDefinitiveExportRejection) {
		t.Fatalf("secret under specification = %v, want definitive rejection", err)
	}
	if strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("rejection summary %q leaked a finding path onto the synced surface", err.Error())
	}
	if !strings.Contains(err.Error(), "1 publish-blocking of 2 findings") {
		t.Fatalf("rejection summary %q must report 1 blocking of 2 reported", err.Error())
	}
	if _, found, _ := exports.LookupExportRejection(context.Background(), testInvoke); found {
		t.Fatal("validateImportFindings wrote the rejection before the outcome committed")
	}
	var rej *definitiveRejection
	if !errors.As(err, &rej) {
		t.Fatal("rejection does not carry the diagnostic sample")
	}
	if rej.total != 2 || len(rej.findings) != 2 || rej.findings[0].Path != "config.yaml" {
		t.Fatalf("carried rejection total=%d findings=%+v, want total 2 with the secret first",
			rej.total, rej.findings)
	}
}

func TestRecordRejectionDetailPersistsSample(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	rej := newDefinitiveRejection(
		[]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml", Rule: "aws_key", Line: 12}},
		[]importer.Finding{{Kind: importer.FindingAllowlistViolation, Path: "dist/bundle.js"}},
	)
	d.recordRejectionDetail(context.Background(), rejectionIntent(), rej)
	rejection, found, err := exports.LookupExportRejection(context.Background(), testInvoke)
	if err != nil || !found {
		t.Fatalf("rejection not persisted (found=%t, err=%v)", found, err)
	}
	if rejection.TotalFindings != 2 || len(rejection.Findings) != 2 {
		t.Fatalf("persisted %+v, want 2 findings / total 2", rejection)
	}
	secret := rejection.Findings[0]
	if secret.Kind != "secret" || secret.Path != "config.yaml" || secret.Rule != "aws_key" || secret.Line != 12 {
		t.Fatalf("fatal detail not preserved: %+v", secret)
	}
}

func TestRecordRejectionDetailIsBestEffort(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	exports.rejectErr = errors.New("rejection store unavailable")
	d := newTestDriver(t, &stubGate{}, exports)
	rej := newDefinitiveRejection([]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml"}}, nil)
	d.recordRejectionDetail(context.Background(), rejectionIntent(), rej)
	if _, found, _ := exports.LookupExportRejection(context.Background(), testInvoke); found {
		t.Fatal("a failed best-effort write must persist nothing")
	}
}

func TestPublishStrictRejectsAnyFinding(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	imported := importer.Result{
		CommitSHA: strings.Repeat("c", 40),
		Findings:  []importer.Finding{{Kind: importer.FindingAllowlistViolation, Path: "outside-scope.txt"}},
	}
	if err := d.validateImportFindings(rejectionIntent(), imported, nil, "", true); !errors.Is(err, errDefinitiveExportRejection) {
		t.Fatalf("publish-strict finding = %v, want definitive rejection", err)
	}
}

func TestPublishStrictToleratesAdvisoryFinding(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	advisory := importer.Finding{Kind: importer.FindingReviewerInstructionPath, Path: "AGENTS.md"}
	imported := importer.Result{CommitSHA: strings.Repeat("c", 40), Findings: []importer.Finding{advisory}}
	if err := d.validateImportFindings(rejectionIntent(), imported, nil, "", true); err != nil {
		t.Fatalf("advisory-only findings = %v, want tolerated", err)
	}
	imported.Findings = append(imported.Findings,
		importer.Finding{Kind: importer.FindingAutomationControlPath, Path: ".github/workflows/ci.yml"})
	if err := d.validateImportFindings(rejectionIntent(), imported, nil, "", true); !errors.Is(err, errDefinitiveExportRejection) {
		t.Fatalf("advisory with fatal sibling = %v, want definitive rejection", err)
	}
}

func TestAdvisoryStanceToleratesAutomationControlFinding(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	imported := importer.Result{CommitSHA: strings.Repeat("c", 40), Findings: []importer.Finding{
		{Kind: importer.FindingAutomationControlPath, Path: ".github/workflows/ci.yml"},
		{Kind: importer.FindingReviewerInstructionPath, Path: "AGENTS.md"},
	}}
	if err := d.validateImportFindings(
		rejectionIntent(), imported, nil, domain.AutomationChangesAdvisory, true,
	); err != nil {
		t.Fatalf("advisory stance workflow edit = %v, want tolerated", err)
	}
	for _, stance := range []domain.AutomationChangePolicy{domain.AutomationChangesBlocked, ""} {
		if err := d.validateImportFindings(
			rejectionIntent(), imported, nil, stance, true,
		); !errors.Is(err, errDefinitiveExportRejection) {
			t.Fatalf("stance %q workflow edit = %v, want definitive rejection", stance, err)
		}
	}
	spec := importer.FindingProfileSpecification
	fatal, _ := partitionFindings(imported.Findings, &spec, domain.AutomationChangesAdvisory)
	if len(fatal) != 2 {
		t.Fatalf("specification fatal under advisory = %+v, want both control-plane findings", fatal)
	}
}

func TestCommitRejectionWritesDetailThenOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-commit"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	rej := newDefinitiveRejection([]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml"}}, nil)
	wantUsage := []exec.UsageMeasurement{{
		Source: domain.UsageSourceAdapterTranscript,
		Kind:   domain.UsageMeasurementReportedUsage,
		Metric: "input_tokens", Unit: "tokens", Quantity: 12,
		Sequence: 1, ObservedAt: fixedNow,
	}}
	wantCapture := testClaudeUsage()
	detailFirst := false
	exports.afterOutcome = func() { _, detailFirst = exports.rejections[testInvoke] }
	if err := d.commitRejection(ctx, d.logger, in, exec.StatusFailed, rej, wantUsage, wantCapture); err != nil {
		t.Fatalf("commitRejection: %v", err)
	}

	outcome, ok := exports.outcomes[testInvoke]
	if !ok || outcome.Status != domain.ExecutionOutcomeFailed || outcome.Cause != domain.FailureCauseExportRejected {
		t.Fatalf("outcome = %+v (present=%t), want failed export_rejected", outcome, ok)
	}
	if strings.Contains(outcome.Summary, "config.yaml") ||
		!strings.Contains(outcome.Summary, "publish-blocking findings") {
		t.Fatalf("outcome summary %q must be count-only", outcome.Summary)
	}
	if _, found, _ := exports.LookupExportRejection(ctx, testInvoke); !found || !detailFirst {
		t.Fatalf("detail recorded = %t, before the outcome = %t; want both", found, detailFirst)
	}
	collected, err := d.Collect(ctx, testInvoke)
	if err != nil {
		t.Fatalf("Collect rejected result: %v", err)
	}
	if !reflect.DeepEqual(collected.Usage, wantUsage) {
		t.Fatalf("collected rejected usage = %#v, want %#v", collected.Usage, wantUsage)
	}
	if !reflect.DeepEqual(collected.ClaudeUsage, wantCapture) {
		t.Fatalf("collected rejected capture = %#v, want %#v", collected.ClaudeUsage, wantCapture)
	}
}

func TestCommitRejectionOutcomeSurvivesDetailFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	exports.rejectErr = errors.New("rejection store unavailable")
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-detailfail"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	rej := newDefinitiveRejection([]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml"}}, nil)
	if err := d.commitRejection(ctx, d.logger, in, exec.StatusFailed, rej, nil, nil); err != nil {
		t.Fatalf("commitRejection: %v", err)
	}

	if outcome, ok := exports.outcomes[testInvoke]; !ok || outcome.Status != domain.ExecutionOutcomeFailed {
		t.Fatalf("outcome = %+v (present=%t), want failed despite the detail-write failure", outcome, ok)
	}
	if _, found, _ := exports.LookupExportRejection(ctx, testInvoke); found {
		t.Fatal("a failed best-effort detail write must persist nothing")
	}
}

func TestCommitRejectionDetailSurvivesCanceledRunContext(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-cancelctx"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	runCtx, cancel := context.WithCancel(context.Background())
	cancel()
	rej := newDefinitiveRejection([]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml"}}, nil)

	if err := d.commitRejection(runCtx, d.logger, in, exec.StatusCanceled, rej, nil, nil); err != nil {
		t.Fatalf("commitRejection: %v", err)
	}

	if outcome, ok := exports.outcomes[testInvoke]; !ok || outcome.Status != domain.ExecutionOutcomeCanceled {
		t.Fatalf("outcome = %+v (present=%t), want canceled", outcome, ok)
	}
	if _, found, err := exports.LookupExportRejection(context.Background(), testInvoke); err != nil || !found {
		t.Fatalf("diagnostic detail lost under a canceled run context (found=%t, err=%v)", found, err)
	}
}

func TestRecoverExportedAdoptsWrittenFailedOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)

	if err := exports.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		Status:     domain.ExecutionOutcomeFailed,
		Cause:      domain.FailureCauseUnknown,
		Summary:    "released export was definitively rejected: gauntlet containment reported 3 publish-blocking findings",
		RecordedAt: fixedNow,
	}); err != nil {
		t.Fatalf("seed prior failed outcome: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-adopt"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	reconcileClean(t, ctx, d)
	if got := exports.outcomes[testInvoke].Status; got != domain.ExecutionOutcomeFailed {
		t.Fatalf("recovered outcome = %q, want failed (adopted)", got)
	}
	reconcileClean(t, ctx, d)
}

func TestRecoverExportedHonorsCanceledOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)

	if err := exports.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		Status:     domain.ExecutionOutcomeCanceled,
		Summary:    "Test invocation canceled by daemon request.",
		RecordedAt: fixedNow,
	}); err != nil {
		t.Fatalf("seed prior canceled outcome: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-canceled"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	reconcileClean(t, ctx, d)
	if got := exports.outcomes[testInvoke].Status; got != domain.ExecutionOutcomeCanceled {
		t.Fatalf("recovered outcome = %q, want canceled (adopted, not resynthesized as failed)", got)
	}
}

func TestNewDefinitiveRejectionPrioritizesFatalAndBounds(t *testing.T) {
	t.Parallel()
	tolerated := make([]importer.Finding, maxPersistedRejectionFindings+50)
	for i := range tolerated {
		tolerated[i] = importer.Finding{Kind: importer.FindingAllowlistViolation, Path: fmt.Sprintf("dist/f%d.js", i)}
	}
	fatal := []importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml", Rule: "aws_key", Line: 12}}

	rej := newDefinitiveRejection(fatal, tolerated)
	if rej.total != len(fatal)+len(tolerated) {
		t.Fatalf("total = %d, want %d", rej.total, len(fatal)+len(tolerated))
	}
	if len(rej.findings) != maxPersistedRejectionFindings {
		t.Fatalf("sample size = %d, want cap %d", len(rej.findings), maxPersistedRejectionFindings)
	}
	if rej.findings[0].Kind != "secret" || rej.findings[0].Path != "config.yaml" {
		t.Fatalf("sample[0] = %+v, want the fatal cause first, not crowded out by debris", rej.findings[0])
	}
}

func TestPersistsRepositoryChannel(t *testing.T) {
	t.Parallel()
	strict := importer.FindingProfilePublishStrict
	spec := importer.FindingProfileSpecification
	if !persistsRepositoryChannel(nil) {
		t.Error("nil (default publish-strict) must persist the repo channel")
	}
	if !persistsRepositoryChannel(&strict) {
		t.Error("publish-strict must persist the repo channel")
	}
	if persistsRepositoryChannel(&spec) {
		t.Error("specification must skip the repo channel")
	}
}

func TestSpecificationSkipsRepositoryBlobPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	body := []byte("oversized unscanned debris\n")
	sum := sha256.Sum256(body)
	hexDigits := hex.EncodeToString(sum[:])
	entryDigest := domain.Digest("sha256:" + hexDigits)
	mode := "0644"
	size := int64(len(body))
	exportDigest := export.Digest(entryDigest)
	manifest := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{{
		Path: "dist/bundle.js", Kind: export.EntryRegular,
		Mode: &mode, Size: &size, Digest: &exportDigest,
	}}}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		ObservedBaseSHA: testBase.BaseSHA, HeadSHA: strings.Repeat("c", 40),
		ManifestDigest: digestOf(manifestBody), RecordedAt: fixedNow,
	})
	if err != nil {
		t.Fatalf("new execution export: %v", err)
	}

	setup := func() (*Driver, *stubArtifacts, exportOutcome) {
		artifacts := newStubArtifacts()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		d.artifacts = artifacts
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), manifestBody, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		blobDir := filepath.Join(dir, "blobs", "sha256")
		if err := os.MkdirAll(blobDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blobDir, hexDigits), body, 0o600); err != nil {
			t.Fatal(err)
		}
		return d, artifacts, exportOutcome{dir: dir, manifest: manifest}
	}

	d, artifacts, out := setup()
	if _, _, err := d.persistReleasedMaterial(ctx, intent{InvocationID: testInvoke}, out, record, nil, false); err != nil {
		t.Fatalf("persistReleasedMaterial(skip): %v", err)
	}
	if _, ok := artifacts.blobs[entryDigest]; ok {
		t.Fatal("specification persisted a repo-channel blob into the CAS")
	}
	if _, ok := artifacts.blobs[record.ManifestDigest]; !ok {
		t.Fatal("manifest bytes were not persisted")
	}

	d, artifacts, out = setup()
	if _, _, err := d.persistReleasedMaterial(ctx, intent{InvocationID: testInvoke}, out, record, nil, true); err != nil {
		t.Fatalf("persistReleasedMaterial(persist): %v", err)
	}
	if _, ok := artifacts.blobs[entryDigest]; !ok {
		t.Fatal("publishing profile did not persist the repo-channel blob")
	}
}

func TestReleasedEvidenceBlobReadsRefuseBytesThatMissTheirDigest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := []byte("released transcript\n")
	digest := writeEvidenceBlob(t, dir, body)
	limit := int64(len(body))
	if got, err := readEvidenceBlob(dir, digest); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("readEvidenceBlob = %q, %v; want the released bytes", got, err)
	}
	if got, err := readBoundedEvidenceBlob(dir, digest, limit); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("readBoundedEvidenceBlob = %q, %v; want the released bytes", got, err)
	}
	if _, err := readBoundedEvidenceBlob(dir, digest, limit-1); err == nil {
		t.Fatal("readBoundedEvidenceBlob accepted a blob past its limit")
	}
	path := filepath.Join(dir, export.EvidenceBlobsDirname, "sha256", strings.TrimPrefix(string(digest), "sha256:"))
	if err := os.WriteFile(path, []byte("swapped transcript\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readEvidenceBlob(dir, digest); err == nil {
		t.Fatal("readEvidenceBlob accepted bytes that miss their digest")
	}
	if _, err := readBoundedEvidenceBlob(dir, digest, 2*limit); err == nil {
		t.Fatal("readBoundedEvidenceBlob accepted bytes that miss their digest")
	}
}

func TestCanceledRejectionRecordsNoCause(t *testing.T) {
	t.Parallel()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-canceledcause"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	rej := newDefinitiveRejection([]importer.Finding{{Kind: importer.FindingSecret, Path: "config.yaml"}}, nil)
	if err := d.commitRejection(context.Background(), d.logger, in, exec.StatusCanceled, rej, nil, nil); err != nil {
		t.Fatalf("commitRejection: %v", err)
	}
	outcome, ok := exports.outcomes[testInvoke]
	if !ok || outcome.Status != domain.ExecutionOutcomeCanceled || outcome.Cause != "" {
		t.Fatalf("outcome = %+v (present=%t), want canceled with no cause", outcome, ok)
	}
	if err := outcome.Validate(); err != nil {
		t.Fatalf("canceled rejection outcome is invalid: %v", err)
	}
}

type freshCheckoutSeeder struct{}

func (freshCheckoutSeeder) FetchBase(_ context.Context, _, _, _, _ string) error { return nil }

func (freshCheckoutSeeder) FetchBaseWorktree(_ context.Context, _, _, _, dir string) error {
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checkout %s is not fresh: %w", dir, err)
	}
	return os.MkdirAll(dir, 0o700)
}

func TestSeedBaseClearsAPartialCheckoutBeforeFetching(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	in := orphan(t, d, phaseSeeding, nil)
	if err := os.MkdirAll(filepath.Join(in.Seed, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.Seed, "half-written.txt"), []byte("partial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.seeder = freshCheckoutSeeder{}
	if err := d.seedBase(context.Background(), in); err != nil {
		t.Fatalf("seedBase over a partial checkout = %v, want a fresh fetch", err)
	}
}

func TestPersistRepositoryBlobsDeduplicatesAndVerifiesDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	writeRepoBlob := func(t *testing.T, dir string, body []byte) (export.Digest, string) {
		t.Helper()
		sum := sha256.Sum256(body)
		hexDigits := hex.EncodeToString(sum[:])
		blobDir := filepath.Join(dir, "blobs", "sha256")
		if err := os.MkdirAll(blobDir, 0o750); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(blobDir, hexDigits)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return export.Digest("sha256:" + hexDigits), p
	}

	t.Run("deduplicates matching digests into one batch", func(t *testing.T) {
		t.Parallel()
		artifacts := newStubArtifacts()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		d.artifacts = artifacts
		dir := t.TempDir()
		sharedBody := []byte("shared content\n")
		otherBody := []byte("distinct content\n")
		sharedDigest, _ := writeRepoBlob(t, dir, sharedBody)
		otherDigest, _ := writeRepoBlob(t, dir, otherBody)
		mode := "100644"
		sharedSize := int64(len(sharedBody))
		otherSize := int64(len(otherBody))
		out := exportOutcome{
			dir: dir,
			manifest: export.Manifest{
				Version: export.ManifestVersion,
				Entries: []export.Entry{
					{Path: "a.txt", Kind: export.EntryRegular, Mode: &mode, Size: &sharedSize, Digest: &sharedDigest},
					{Path: "b.txt", Kind: export.EntryRegular, Mode: &mode, Size: &sharedSize, Digest: &sharedDigest},
					{Path: "c.txt", Kind: export.EntryRegular, Mode: &mode, Size: &otherSize, Digest: &otherDigest},
				},
			},
		}
		if err := d.persistRepositoryBlobs(ctx, out); err != nil {
			t.Fatalf("persistRepositoryBlobs: %v", err)
		}
		if artifacts.batchCalls != 1 {
			t.Fatalf("batchCalls = %d, want 1", artifacts.batchCalls)
		}
		if artifacts.batchPuts != 2 {
			t.Fatalf("batchPuts = %d, want 2 unique digests", artifacts.batchPuts)
		}
		if got := artifacts.blobs[domain.Digest(sharedDigest)]; !bytes.Equal(got, sharedBody) {
			t.Fatalf("stored shared blob = %q, want %q", got, sharedBody)
		}
		if got := artifacts.blobs[domain.Digest(otherDigest)]; !bytes.Equal(got, otherBody) {
			t.Fatalf("stored other blob = %q, want %q", got, otherBody)
		}
	})

	t.Run("refuses mismatched export bytes even when digest is already stored", func(t *testing.T) {
		t.Parallel()
		for _, skipRead := range []bool{false, true} {
			t.Run(fmt.Sprintf("skipRead=%t", skipRead), func(t *testing.T) {
				t.Parallel()
				artifacts := newStubArtifacts()
				artifacts.skipRead = skipRead
				d := newTestDriver(t, &stubGate{}, newStubExports())
				d.artifacts = artifacts
				dir := t.TempDir()
				validBody := []byte("valid stored blob\n")
				digest, blobPath := writeRepoBlob(t, dir, validBody)
				artifacts.blobs[domain.Digest(digest)] = validBody
				if err := os.WriteFile(blobPath, []byte("corrupted export blob\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				mode := "100644"
				size := int64(len(validBody))
				out := exportOutcome{
					dir: dir,
					manifest: export.Manifest{
						Version: export.ManifestVersion,
						Entries: []export.Entry{{
							Path: "README.md", Kind: export.EntryRegular,
							Mode: &mode, Size: &size, Digest: &digest,
						}},
					},
				}
				if err := d.persistRepositoryBlobs(ctx, out); err == nil {
					t.Fatal("persistRepositoryBlobs accepted corrupted bytes for an already-stored digest")
				}
			})
		}
	})

	t.Run("preserves errReleasedContentMissing when export blob file is absent", func(t *testing.T) {
		t.Parallel()
		artifacts := newStubArtifacts()
		d := newTestDriver(t, &stubGate{}, newStubExports())
		d.artifacts = artifacts
		dir := t.TempDir()
		missing := export.Digest("sha256:" + strings.Repeat("cd", 32))
		mode := "100644"
		size := int64(10)
		out := exportOutcome{
			dir: dir,
			manifest: export.Manifest{
				Version: export.ManifestVersion,
				Entries: []export.Entry{{
					Path: "missing.txt", Kind: export.EntryRegular,
					Mode: &mode, Size: &size, Digest: &missing,
				}},
			},
		}
		if err := d.persistRepositoryBlobs(ctx, out); !errors.Is(err, errReleasedContentMissing) {
			t.Fatalf("persistRepositoryBlobs on missing file = %v, want errReleasedContentMissing", err)
		}
	})
}

func TestFinishDoesNotRecordExecutionReplayWhenPutBlobBatchFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, base := emptyBaseRepo(t)
	released := timestampTestExport(t, base)
	artifacts := newStubArtifacts()
	batchErr := errors.New("injected trailing directory sync failure")
	artifacts.batchErr = batchErr
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	d.artifacts = artifacts
	d.seeder = recoveryGitSeeder{repo: repo}
	spec := testStartSpec()
	spec.Base.BaseSHA = base
	orphanWithSpec(t, d, phaseExported, released, spec)
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.finish(ctx, in, in.Export.outcome(), d.authority.ImportOptionsRecord, nil, nil); !errors.Is(err, batchErr) {
		t.Fatalf("finish = %v, want %v", err, batchErr)
	}
	after, err := d.loadIntent(ctx, testInvoke)
	if err != nil {
		t.Fatal(err)
	}
	if after.Export == nil || after.Export.Replay != nil {
		t.Fatalf("intent Replay = %+v after failed PutBlobBatch, want nil", after.Export)
	}
	if len(exports.records) != 0 {
		t.Fatalf("execution export recorded despite failed PutBlobBatch: %+v", exports.records)
	}
}
