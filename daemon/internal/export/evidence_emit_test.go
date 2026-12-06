package export_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

const evidenceDescriptor = `{
  "version": "freeside.export.evidence-source/v1",
  "sources": [
    {"label": "style-reference", "media_type": "image/jpeg", "path": ".freeside-evidence/style.jpg",
     "head_binding": "head_independent", "sensitivity_class": "sensitive",
     "producer_invocation_id": "agent-run-7f"},
    {"label": "after-screenshot", "media_type": "image/png", "path": ".freeside-evidence/shots/after.png",
     "head_binding": "head_bound", "source_head_sha": "4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e",
     "sensitivity_class": "normal", "producer_invocation_id": "agent-run-7f"}
  ]
}`

func buildEvidenceWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, dir, "README.md", "repo content\n")
	mustWrite(t, dir, ".freeside-evidence/evidence.json", evidenceDescriptor)
	mustWrite(t, dir, ".freeside-evidence/style.jpg", "style-bytes")
	mustWrite(t, dir, ".freeside-evidence/shots/after.png", "after-bytes")
	return dir
}

func mustWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir for %q: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", rel, err)
	}
}

func TestEmitEvidenceGolden(t *testing.T) {
	out := t.TempDir()
	if _, err := export.Export(os.DirFS(buildEvidenceWorkspace(t)), out, export.Options{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(out, export.EvidenceFilename)) //nolint:gosec // test-owned temp path
	if err != nil {
		t.Fatalf("read evidence.json: %v", err)
	}
	golden.Assert(t, "evidence_emitted", body)

	if _, err := export.DecodeEvidenceManifest(body); err != nil {
		t.Fatalf("emitted evidence.json is not canonical wire form: %v", err)
	}
}

func TestEmitEvidenceExcludedFromRepo(t *testing.T) {
	out := t.TempDir()
	m, err := export.Export(os.DirFS(buildEvidenceWorkspace(t)), out, export.Options{})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	for _, e := range m.Entries {
		if e.Path == ".freeside-evidence" || strings.HasPrefix(e.Path, ".freeside-evidence/") {
			t.Errorf("repo manifest carries reserved-subtree entry %q", e.Path)
		}
	}
	var sawRepo bool
	for _, e := range m.Entries {
		if e.Path == "README.md" {
			sawRepo = true
		}
	}
	if !sawRepo {
		t.Errorf("repo manifest dropped a non-reserved file")
	}
}

func TestEmitEvidenceAbsentDescriptor(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "README.md", "repo content\n")
	out := t.TempDir()
	if _, err := export.Export(os.DirFS(dir), out, export.Options{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, export.EvidenceFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evidence.json present with no descriptor: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, export.EvidenceBlobsDirname)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evidence/ present with no descriptor: %v", err)
	}
}

func TestEmitTextMarkdownEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "valid UTF-8", content: "Changed the retry path; one edge remains open.\n"},
		{name: "empty", content: "", wantErr: true},
		{name: "invalid UTF-8", content: "summary \xff", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, dir, "README.md", "repo\n")
			mustWrite(t, dir, export.SummaryEvidencePath, tc.content)
			mustWrite(t, dir, export.EvidenceDescriptorPath, `{"version":"freeside.export.evidence-source/v1","sources":[`+
				`{"label":"freeside.summary","media_type":"text/markdown","path":".freeside-evidence/summary.md",`+
				`"head_binding":"head_independent","sensitivity_class":"sensitive","producer_invocation_id":"inv-summary"}]}`)
			_, err := export.Export(os.DirFS(dir), t.TempDir(), export.Options{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Export error = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, export.ErrInvalidUTF8) {
				t.Fatalf("Export error = %v, want ErrInvalidUTF8", err)
			}
		})
	}
}

func TestEmitEvidenceHostile(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		opts    export.Options
		wantErr error
	}{
		{"source missing", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/evidence.json", oneSource(".freeside-evidence/nope.png"))
		}, export.Options{}, export.ErrEvidenceSourceMissing},
		{"source is a directory", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/thing/inside.txt", "x")
			mustWrite(t, dir, ".freeside-evidence/evidence.json", oneSource(".freeside-evidence/thing"))
		}, export.Options{}, export.ErrEvidenceSourceNotRegular},
		{"over per-blob cap", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/big.png", "0123456789")
			mustWrite(t, dir, ".freeside-evidence/evidence.json", oneSource(".freeside-evidence/big.png"))
		}, export.Options{MaxEvidenceBlobBytes: 4}, export.ErrEvidenceBlobTooLarge},
		{"over aggregate cap", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/a.png", "aaaa")
			mustWrite(t, dir, ".freeside-evidence/b.png", "bbbb")
			mustWrite(t, dir, ".freeside-evidence/evidence.json", twoSources(".freeside-evidence/a.png", ".freeside-evidence/b.png"))
		}, export.Options{MaxEvidenceTotalBytes: 6}, export.ErrEvidenceBudgetExhausted},
		{"descriptor malformed json", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/evidence.json", "{not json")
		}, export.Options{}, nil},
		{"descriptor unknown field", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/evidence.json",
				`{"version":"freeside.export.evidence-source/v1","sources":[{"label":"a","media_type":"text/plain","path":".freeside-evidence/a","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r","publish_eligible":true}]}`)
		}, export.Options{}, nil},
		{"descriptor too large", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/evidence.json", "["+strings.Repeat("0", 1<<20)+"]")
		}, export.Options{}, export.ErrEvidenceDescriptorTooLarge},
		{"empty descriptor rejected", func(t *testing.T, dir string) {
			mustWrite(t, dir, ".freeside-evidence/evidence.json",
				`{"version":"freeside.export.evidence-source/v1","sources":[]}`)
		}, export.Options{}, export.ErrEmptyEvidenceSources},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, dir, "README.md", "repo\n")
			tc.setup(t, dir)
			out := t.TempDir()
			_, err := export.Export(os.DirFS(dir), out, tc.opts)
			if err == nil {
				t.Fatalf("expected export to fail closed")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("export err = %v, want %v", err, tc.wantErr)
			}
			if _, statErr := os.Stat(filepath.Join(out, export.EvidenceFilename)); statErr == nil {
				t.Errorf("evidence.json written despite emission failure")
			}
			if _, statErr := os.Stat(filepath.Join(out, export.ManifestFilename)); statErr == nil {
				t.Errorf("repo manifest.json written despite a malformed evidence declaration; export must fail closed before writing output")
			}
		})
	}
}

func oneSource(path string) string {
	return `{"version":"freeside.export.evidence-source/v1","sources":[` +
		`{"label":"a","media_type":"image/png","path":"` + path + `",` +
		`"head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"}]}`
}

func twoSources(a, b string) string {
	return `{"version":"freeside.export.evidence-source/v1","sources":[` +
		`{"label":"a","media_type":"image/png","path":"` + a + `","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"},` +
		`{"label":"b","media_type":"image/png","path":"` + b + `","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"}]}`
}

func TestEvidenceAndRepoChannelsKeepSeparateBlobStores(t *testing.T) {
	const body = "same bytes"
	dir := t.TempDir()
	mustWrite(t, dir, "shot.png", body)
	mustWrite(t, dir, ".freeside-evidence/shot.png", body)
	mustWrite(t, dir, export.EvidenceDescriptorPath, oneSource(".freeside-evidence/shot.png"))
	out := t.TempDir()
	if _, err := export.Export(os.DirFS(dir), out, export.Options{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	hexName := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	for _, store := range []string{"blobs", export.EvidenceBlobsDirname} {
		if _, err := os.Stat(filepath.Join(out, store, "sha256", hexName)); err != nil {
			t.Errorf("%s store lacks its own copy of the shared content: %v", store, err)
		}
	}
}
