package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/repotemplate"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type productionReplayTemplateMeta struct {
	headSHA      string
	manifestJSON string
}

var productionReplayTemplates repotemplate.Cache[productionReplayTemplateMeta]

func buildProductionReplayWorkspaceFiles(
	baseFiles, files map[string]string,
) map[string]string {
	workspaceFiles := make(map[string]string, len(files)+3)
	for _, name := range append(slices.Collect(maps.Keys(productionBaseManifests())), verify.DefaultRecipePath) {
		if content, ok := baseFiles[name]; ok {
			workspaceFiles[name] = content
		}
	}
	maps.Copy(workspaceFiles, files)
	return workspaceFiles
}

func writeProductionReplayWorkspace(t *testing.T, files map[string]string) string {
	t.Helper()
	workspace := t.TempDir()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		writeFile(t, workspace, name, files[name])
	}
	return workspace
}

func productionReplayImportOptions(
	t *testing.T,
	h *publicationHarness,
	base string,
	runID domain.RunID,
	specDigest domain.Digest,
	specBody []byte,
	boundIssue *int,
	commitDate time.Time,
	allowlist []string,
) importer.Options {
	t.Helper()
	policy, err := (importer.Policy{Allowlist: slices.Clone(allowlist)}).WithProtectedPaths(h.profile)
	if err != nil {
		t.Fatal(err)
	}
	if h.replayStanceClaim != "" {
		policy.CandidateAutomationChanges = h.replayStanceClaim
	}
	options := importer.Options{
		BaseSHA:     base,
		CommitDate:  commitDate,
		AuthorName:  productionPublicationMetadata().CommitAuthor.Name(),
		AuthorEmail: productionPublicationMetadata().CommitAuthor.Email(),
		Policy:      policy,
	}
	options.CommitMessage = engine.FallbackCommitMessage(engine.FallbackCommitMessageInput{
		Spec:       specBody,
		BoundIssue: boundIssue,
		RunID:      runID,
		SpecDigest: specDigest,
		Policy:     policy,
	})
	return options
}

func exportProductionReplayHandoff(
	t *testing.T,
	h *publicationHarness,
	workspace string,
	options importer.Options,
) (string, productionReplayTemplateMeta) {
	t.Helper()
	handoff := filepath.Join(t.TempDir(), "handoff")
	manifest, err := export.Export(os.DirFS(workspace), handoff, export.Options{MaxBlobs: h.exportMaxBlobs})
	if err != nil {
		t.Fatal(err)
	}
	manifestBody, err := manifest.Encode()
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	runGit(t, h.baseDir, "clone", "-q", "--no-hardlinks", ".", checkout)
	imported, err := importer.Import(t.Context(), handoff, checkout, options)
	if err != nil {
		t.Fatal(err)
	}
	if !importer.AllAdvisory(imported.Findings, options.Policy.CandidateAutomationChanges) || imported.CommitSHA == "" {
		t.Fatalf("production replay import = %#v", imported)
	}
	author := strings.TrimSpace(runGit(
		t, checkout, "show", "-s", "--format=%an <%ae>", imported.CommitSHA,
	))
	wantAuthor := productionPublicationMetadata().CommitAuthor
	if author != wantAuthor.Name()+" <"+wantAuthor.Email()+">" {
		t.Fatalf("production commit author = %q, want App bot attribution", author)
	}
	return handoff, productionReplayTemplateMeta{
		headSHA:      imported.CommitSHA,
		manifestJSON: string(manifestBody),
	}
}

func materializeProductionReplay(
	t *testing.T,
	h *publicationHarness,
	handoff string,
	meta productionReplayTemplateMeta,
	invocationID domain.InvocationID,
	options importer.Options,
) engine.ProductionReplay {
	t.Helper()
	manifestBody := []byte(meta.manifestJSON)
	var manifest export.Manifest
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		t.Fatal(err)
	}
	manifestDigest := productionDigest(manifestBody)
	putProductionBlob(t, h, manifestDigest, manifestBody)
	handoffRoot, err := os.OpenRoot(handoff)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handoffRoot.Close() }()
	for _, entry := range manifest.Entries {
		if entry.Kind != export.EntryRegular || entry.BlobOmitted || entry.Digest == nil {
			continue
		}
		digest := domain.Digest(*entry.Digest)
		hexDigits := strings.TrimPrefix(string(digest), "sha256:")
		body, err := handoffRoot.ReadFile("blobs/sha256/" + hexDigits)
		if err != nil {
			t.Fatal(err)
		}
		putProductionBlob(t, h, digest, body)
	}
	return engine.ProductionReplay{
		InvocationID:    invocationID,
		ObservedBaseSHA: options.BaseSHA,
		HeadSHA:         meta.headSHA,
		Manifest:        manifest,
		ManifestDigest:  manifestDigest,
		ImportOptions:   options,
	}
}

func productionReplayTemplateKey(
	t *testing.T,
	workspaceFiles map[string]string,
	options importer.Options,
) string {
	t.Helper()
	encoded, err := json.Marshal(struct {
		FilesKey string           `json:"files_key"`
		Options  importer.Options `json:"options"`
	}{
		FilesKey: repotemplate.FilesKey(workspaceFiles),
		Options:  options,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func buildCachedProductionReplayWithFilesAt(
	t *testing.T,
	h *publicationHarness,
	runID domain.RunID,
	specDigest domain.Digest,
	specBody []byte,
	boundIssue *int,
	invocationID domain.InvocationID,
	commitDate time.Time,
	files map[string]string,
	allowlist []string,
) engine.ProductionReplay {
	t.Helper()
	workspaceFiles := buildProductionReplayWorkspaceFiles(h.baseFiles, files)
	options := productionReplayImportOptions(
		t, h, h.baseSHA, runID, specDigest, specBody, boundIssue, commitDate, allowlist,
	)
	key := productionReplayTemplateKey(t, workspaceFiles, options)
	handoff, meta := productionReplayTemplates.Copy(t, key, func() (string, productionReplayTemplateMeta) {
		workspace := writeProductionReplayWorkspace(t, workspaceFiles)
		return exportProductionReplayHandoff(t, h, workspace, options)
	})
	return materializeProductionReplay(t, h, handoff, meta, invocationID, options)
}

func readHarnessBlob(t *testing.T, h *publicationHarness, digest domain.Digest) []byte {
	t.Helper()
	rc, err := h.blobs.Open(digest)
	if err != nil {
		t.Fatalf("open blob %s: %v", digest, err)
	}
	body, readErr := io.ReadAll(rc)
	closeErr := rc.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read blob %s: %v, %v", digest, readErr, closeErr)
	}
	return body
}

func TestProductionReplayTemplateMatchesDirectExportAndIsolatesState(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`)
	hDirect := newPublicationHarnessWithBaseFiles(t, recipe, productionBaseManifests())
	hFirst := newPublicationHarnessWithBaseFiles(t, recipe, productionBaseManifests())
	hSecond := newPublicationHarnessWithBaseFiles(t, recipe, productionBaseManifests())
	hThird := newPublicationHarnessWithBaseFiles(t, recipe, productionBaseManifests())

	runID := domain.RunID("run-replay-template-check")
	specBody := submissionSpecification(string(runID))
	specDigest := productionDigest(specBody)
	issue := 79
	invID := domain.InvocationID("inv-implement-replay-template-check")
	files := map[string]string{"README.md": "template equivalence change\n"}
	allowlist := []string{"README.md"}

	direct := buildProductionReplayWithFilesAt(
		t, hDirect, runID, specDigest, specBody, &issue, invID, fakePublicationTime, files, allowlist,
	)
	first := buildCachedProductionReplayWithFilesAt(
		t, hFirst, runID, specDigest, specBody, &issue, invID, fakePublicationTime, files, allowlist,
	)
	secondInv := domain.InvocationID("inv-implement-replay-template-second")
	second := buildCachedProductionReplayWithFilesAt(
		t, hSecond, runID, specDigest, specBody, &issue, secondInv, fakePublicationTime, files, allowlist,
	)

	if !reflect.DeepEqual(first, direct) {
		t.Fatalf("first templated replay differs from direct export:\ngot:  %#v\nwant: %#v", first, direct)
	}
	wantSecond := direct
	wantSecond.InvocationID = secondInv
	if !reflect.DeepEqual(second, wantSecond) {
		t.Fatalf("cached replay differs from direct export:\ngot:  %#v\nwant: %#v", second, wantSecond)
	}

	if hFirst.blobDir == hSecond.blobDir {
		t.Fatalf("harnesses share blobDir %q", hFirst.blobDir)
	}
	for _, h := range []*publicationHarness{hFirst, hSecond} {
		if !bytes.Equal(readHarnessBlob(t, h, direct.ManifestDigest), readHarnessBlob(t, hDirect, direct.ManifestDigest)) {
			t.Fatalf("manifest blob mismatch in %s", h.blobDir)
		}
		for _, entry := range direct.Manifest.Entries {
			if entry.Kind != export.EntryRegular || entry.BlobOmitted || entry.Digest == nil {
				continue
			}
			digest := domain.Digest(*entry.Digest)
			if !bytes.Equal(readHarnessBlob(t, h, digest), readHarnessBlob(t, hDirect, digest)) {
				t.Fatalf("entry blob %s mismatch in %s", digest, h.blobDir)
			}
		}
	}

	first.Manifest.Entries[0].Path = "mutated.txt"
	if first.Manifest.Entries[0].Mode != nil {
		*first.Manifest.Entries[0].Mode = "0000"
	}
	if first.Manifest.Entries[0].Size != nil {
		*first.Manifest.Entries[0].Size = -1
	}
	if first.Manifest.Entries[0].Digest != nil {
		*first.Manifest.Entries[0].Digest = "sha256:0000"
	}
	first.ImportOptions.Policy.Allowlist[0] = "other.txt"

	third := buildCachedProductionReplayWithFilesAt(
		t, hThird, runID, specDigest, specBody, &issue, invID, fakePublicationTime, files, allowlist,
	)
	if !reflect.DeepEqual(third, direct) {
		t.Fatalf("mutation leaked into cached template:\ngot:  %#v\nwant: %#v", third, direct)
	}

	later := buildCachedProductionReplayWithFilesAt(
		t, hThird, runID, specDigest, specBody, &issue, invID, fakePublicationTime.Add(time.Minute), files, allowlist,
	)
	if later.HeadSHA == direct.HeadSHA {
		t.Fatalf("different commitDate reused identical HeadSHA %s", later.HeadSHA)
	}
	otherIssue := 80
	rebound := buildCachedProductionReplayWithFilesAt(
		t, hThird, runID, specDigest, specBody, &otherIssue, invID, fakePublicationTime, files, allowlist,
	)
	if rebound.HeadSHA == direct.HeadSHA {
		t.Fatalf("different boundIssue reused identical HeadSHA %s", rebound.HeadSHA)
	}
	otherFiles := map[string]string{"README.md": "different file contents\n"}
	changed := buildCachedProductionReplayWithFilesAt(
		t, hThird, runID, specDigest, specBody, &issue, invID, fakePublicationTime, otherFiles, allowlist,
	)
	if changed.HeadSHA == direct.HeadSHA || changed.ManifestDigest == direct.ManifestDigest {
		t.Fatalf("different workspace files reused identical replay (%s, %s)", changed.HeadSHA, changed.ManifestDigest)
	}
}
