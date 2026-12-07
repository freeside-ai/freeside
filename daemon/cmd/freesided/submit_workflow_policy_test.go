package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func readStoredSubmitPolicy(t *testing.T, dbPath string, runID domain.RunID) domain.ResolvedPolicy {
	t.Helper()
	st := storetest.Open(t, dbPath, store.Options{})
	defer func() { _ = st.Close() }()
	var policy domain.ResolvedPolicy
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		policy, err = tx.GetResolvedPolicy(t.Context(), runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return policy
}

func policyKeyMap(keys []domain.PolicyKey) map[string]domain.PolicyKey {
	byKey := make(map[string]domain.PolicyKey, len(keys))
	for _, k := range keys {
		byKey[k.Key] = k
	}
	return byKey
}

func TestSubmitFileWorkflowKeyDoesNotOverrideStoreAndWarns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)

	rawPolicy, err := os.ReadFile(policyPath) //nolint:gosec // fixture under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	var fileKeys []domain.PolicyKey
	if err := json.Unmarshal(rawPolicy, &fileKeys); err != nil {
		t.Fatal(err)
	}
	if warnings := workflowPolicyFileWarnings(fileKeys); len(warnings) != 0 {
		t.Fatalf("warnings for file without pane keys = %v, want none", warnings)
	}
	fileKeys = append(fileKeys, domain.PolicyKey{
		Key:   string(domain.WorkflowGateSourceIssueClosure),
		Value: "true",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: "sha256:" + domain.Digest(strings.Repeat("ab", 32)),
		},
	})
	warnings := workflowPolicyFileWarnings(fileKeys)
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want 1 warning", warnings)
	}
	for _, want := range []string{string(domain.WorkflowGateSourceIssueClosure), `"true"`, "new work", "Workflow pane"} {
		if !strings.Contains(warnings[0], want) {
			t.Fatalf("warning %q missing %q", warnings[0], want)
		}
	}

	updatedPolicy, err := json.Marshal(fileKeys)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, updatedPolicy, 0o600); err != nil {
		t.Fatal(err)
	}
	filePolicyDigest, err := (domain.ResolvedPolicy{Keys: fileKeys}).ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	cfg := submitCommandConfig{
		SubmissionID:    "file-override-ignored",
		DBPath:          filepath.Join(root, "freeside.db"),
		TaskPath:        taskPath,
		PolicyPath:      policyPath,
		WorkUnitPath:    declaredWorkUnit(t),
		PublicationPath: publicationPath,
		ProjectID:       "proj-submit",
	}
	seedTemplateStore(t, cfg.DBPath)
	result, err := runSubmitCommand(ctx, cfg)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if result.SpecificationPolicyDigest == filePolicyDigest {
		t.Fatal("stored policy digest matched the file's digest despite layer overlay")
	}
	stored := readStoredSubmitPolicy(t, cfg.DBPath, result.SpecificationRunID)
	got := policyKeyMap(stored.Keys)[string(domain.WorkflowGateSourceIssueClosure)]
	if got.Value != "false" || got.Provenance.Source != domain.ProvenancePreset {
		t.Fatalf("stored closure gate = %+v, want false from preset", got)
	}
}
