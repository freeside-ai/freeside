package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type submissionEgressCase struct {
	name    string
	values  map[string]string
	wantErr error
	wantKey string
}

func TestRetainedMalformedEgressSubmissionDoesNotCreateWork(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	task, policy, publication := writeSubmissionInputs(t, root)
	writeSubmissionEgressPolicy(t, policy, map[string]string{domain.EgressProfilePolicyKey: "provider_unknown"})
	cfg := submitCommandConfig{DBPath: filepath.Join(root, "state.db"), SubmissionID: "historical-journal", TaskPath: task, PolicyPath: policy, PublicationPath: publication, ProjectID: "project-journal"}
	prepared, err := prepareSubmission(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retainSubmission(prepared); err != nil {
		t.Fatal(err)
	}
	seedTemplateStore(t, cfg.DBPath)
	if _, err := runSubmitCommand(t.Context(), submitCommandConfig{DBPath: cfg.DBPath, RetrySubmissionID: cfg.SubmissionID}); !errors.Is(err, domain.ErrInvalidEgressProfile) {
		t.Fatalf("journal-only retry = %v, want invalid egress profile", err)
	}
	policyFile, err := readSubmissionFile(policy)
	if err != nil {
		t.Fatal(err)
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policyFile.body, &keys); err != nil {
		t.Fatal(err)
	}
	spec, err := readSubmissionFile(task)
	if err != nil {
		t.Fatal(err)
	}
	publicationFile, err := readSubmissionFile(publication)
	if err != nil {
		t.Fatal(err)
	}
	var metadata engine.ProductionPublication
	if err := json.Unmarshal(publicationFile.body, &metadata); err != nil {
		t.Fatal(err)
	}
	publicationBody, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	keysDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	runID := engine.ManualSubmissionRunID("cli:"+cfg.SubmissionID, cfg.ProjectID, spec.digest, keysDigest, submissionBytes(publicationBody).digest, "")
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := signet.NewBlobStore(cfg.DBPath + ".blobs")
	if err != nil {
		t.Fatal(err)
	}
	if found, err := blobs.Has(resolved.Digest); err != nil || found {
		t.Fatalf("journal-only retry stored malformed policy blob: found=%t err=%v", found, err)
	}
	st := storetest.Open(t, cfg.DBPath, store.Options{})
	assertEgressPolicyAbsent(t, st, blobs, specificationRunID, resolved.Digest)
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, err := tx.GetManualSubmission(t.Context(), "cli:"+cfg.SubmissionID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("journal-only retry manual submission = %v, want absent", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func submissionEgressCases() []submissionEgressCase {
	return []submissionEgressCase{
		{"unknown profile", map[string]string{domain.EgressProfilePolicyKey: "provider_unknown"}, domain.ErrInvalidEgressProfile, domain.EgressProfilePolicyKey},
		{"malformed provider registry set", map[string]string{domain.EgressProfilePolicyKey: "provider_registry", domain.RegistrySetPolicyKey: `["registry.local"]`}, domain.ErrRegistrySetInvalid, domain.RegistrySetPolicyKey},
		{"provider registry set", map[string]string{domain.EgressProfilePolicyKey: "provider_registry", domain.RegistrySetPolicyKey: `["pypi.org"]`}, nil, ""},
	}
}

func withSubmissionEgress(keys []domain.PolicyKey, values map[string]string) []domain.PolicyKey {
	out := slices.Clone(keys)
	for key, value := range values {
		out = append(out, domain.PolicyKey{Key: key, Value: value, Provenance: keys[0].Provenance})
	}
	return out
}

func checkSubmissionEgressError(t *testing.T, err error, tc submissionEgressCase) {
	t.Helper()
	if !errors.Is(err, tc.wantErr) || (tc.wantErr != nil && !strings.Contains(err.Error(), tc.wantKey)) {
		t.Fatalf("error = %v, want %v naming %s", err, tc.wantErr, tc.wantKey)
	}
}

func writeSubmissionEgressPolicy(t *testing.T, path string, values map[string]string) {
	t.Helper()
	keys := withSubmissionEgress(manualConfigFixture(t).Projects[0].PolicyKeys, values)
	body, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitCommandEgressPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range submissionEgressCases() {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			task, policy, publication := writeSubmissionInputs(t, root)
			writeSubmissionEgressPolicy(t, policy, tc.values)
			cfg := submitCommandConfig{DBPath: filepath.Join(root, "state.db"), SubmissionID: "egress", ProjectID: "proj-egress", TaskPath: task, PolicyPath: policy, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publication}
			if tc.wantErr == nil {
				seedTemplateStore(t, cfg.DBPath)
			}
			_, err := runSubmitCommand(t.Context(), cfg)
			checkSubmissionEgressError(t, err, tc)
			if tc.wantErr != nil {
				for _, path := range []string{cfg.DBPath, cfg.DBPath + ".blobs", cfg.DBPath + ".submissions"} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("rejected submission left %s: %v", path, err)
					}
				}
			}
		})
	}
}

func egressApplyRequest(t *testing.T, values map[string]string) submitApplyRequest {
	t.Helper()
	keys := withSubmissionEgress(manualConfigFixture(t).Projects[0].PolicyKeys, values)
	policy, err := domain.NewResolvedPolicy("temporary", keys)
	if err != nil {
		t.Fatal(err)
	}
	policyBody, err := json.Marshal(policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	publication := engine.ProductionPublication{Title: "Check the policy", Body: "Reviewer context.", CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345}}
	publicationBody, err := json.Marshal(publication)
	if err != nil {
		t.Fatal(err)
	}
	spec := submissionBytes([]byte("# Check egress policy\n"))
	publicationDigest := submissionBytes(publicationBody).digest
	runID := engine.ManualSubmissionRunID("cli:egress", "proj-egress", spec.digest, policy.Digest, publicationDigest, "")
	specID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		t.Fatal(err)
	}
	campaignID, err := engine.ProductionCampaignIDForImplementation(runID)
	if err != nil {
		t.Fatal(err)
	}
	policy, err = domain.NewResolvedPolicy(specID, policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	return submitApplyRequest{
		SubmissionID: "egress", ProjectID: "proj-egress",
		SpecBody: spec.body, SpecDigest: spec.digest, PolicyBody: policyBody, PolicyDigest: policy.Digest,
		Keys: policy.Keys, ResolvedPolicy: policy, Publication: publication,
		PublicationDigest: publicationDigest, PublicationBodyDigest: publicationDigest,
		ImplementationRunID: runID, SpecificationRunID: specID, CampaignID: campaignID,
	}
}

func assertEgressPolicyAbsent(t *testing.T, st *store.Store, blobs *signet.BlobStore, runID domain.RunID, digest domain.Digest) {
	t.Helper()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, err := tx.GetRun(t.Context(), runID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("run %s = %v, want absent", runID, err)
		}
		if _, err := tx.GetResolvedPolicy(t.Context(), runID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("resolved policy = %v, want absent", err)
		}
		artifact, err := engine.SubmissionArtifact(domain.ArtifactKindPolicy, digest, domain.EvidenceMediaApplicationJSON, 1)
		if err != nil {
			return err
		}
		if _, err := tx.GetArtifact(t.Context(), artifact.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("policy artifact = %v, want absent", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if found, err := blobs.Has(digest); err != nil || found {
		t.Fatalf("policy blob = %t, %v, want absent", found, err)
	}
}

func TestPreflightEgressPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range submissionEgressCases() {
		t.Run(tc.name, func(t *testing.T) {
			args, env := preflightFixture(t)
			args = append(args, "-work-unit", declaredWorkUnit(t), "-submission-id", "egress")
			cfg, err := parsePreflightConfig(args, &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			writeSubmissionEgressPolicy(t, cfg.PolicyPath, tc.values)
			_, err = inspectCompositionIdentity(t.Context(), cfg)
			checkSubmissionEgressError(t, err, tc)
			var stdout bytes.Buffer
			err = runPreflightCommandWithEnvironment(t.Context(), args, &stdout, &bytes.Buffer{}, env,
				time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
			var manifest compositionManifest
			if decodeErr := json.Unmarshal(stdout.Bytes(), &manifest); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			want := compositionPassed
			if tc.wantErr != nil {
				want = compositionFailed
				if !errors.Is(err, errCompositionPreflight) || manifest.Status != compositionFailed {
					t.Fatalf("preflight = %v, status %s, want failed manifest", err, manifest.Status)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := checkStatus(manifest, "source_implementation_identity"); got != want {
				t.Fatalf("composition input check = %s, want %s", got, want)
			}
		})
	}
}

func TestPreflightRetainedModernEgressPolicyInspection(t *testing.T) {
	t.Parallel()
	for name, values := range map[string]map[string]string{
		"unknown profile":             {domain.EgressProfilePolicyKey: "provider_unknown"},
		"provider only malformed set": {domain.EgressProfilePolicyKey: "provider_only", domain.RegistrySetPolicyKey: "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			args, env := preflightFixture(t)
			args = append(args, "-work-unit", declaredWorkUnit(t), "-submission-id", "retained-modern")
			cfg, err := parsePreflightConfig(args, &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			writeSubmissionEgressPolicy(t, cfg.PolicyPath, values)
			cfg.DBPath = filepath.Join(t.TempDir(), "state.db")
			env.rig.Resources.DatabasePath = cfg.DBPath
			policy := preflightResolvedPolicy(t, cfg)
			seedPreflightResolvedPolicy(t, cfg.DBPath, cfg.ProjectID, policy, cfg.TaskPath)
			identity, err := inspectCompositionIdentity(t.Context(), cfg)
			if err != nil {
				t.Fatalf("retained modern inspection = %v", err)
			}
			if identity.SubmissionID != cfg.SubmissionID {
				t.Fatalf("retained modern identity submission = %q, want %q", identity.SubmissionID, cfg.SubmissionID)
			}
			var stdout bytes.Buffer
			if err := runPreflightCommandWithEnvironment(t.Context(), args, &stdout, &bytes.Buffer{}, env, time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23"); err != nil {
				t.Fatal(err)
			}
			var manifest compositionManifest
			if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
				t.Fatal(err)
			}
			if got := checkStatus(manifest, "source_implementation_identity"); got != compositionPassed {
				t.Fatalf("identity check = %s, want passed", got)
			}
		})
	}
}

func TestPreflightRetainedModernEgressPolicyRequiresMatchingStoredPolicy(t *testing.T) {
	t.Parallel()
	args, env := preflightFixture(t)
	args = append(args, "-work-unit", declaredWorkUnit(t), "-submission-id", "retained-modern")
	cfg, err := parsePreflightConfig(args, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	writeSubmissionEgressPolicy(t, cfg.PolicyPath, map[string]string{domain.EgressProfilePolicyKey: "provider_unknown"})
	cfg.DBPath = filepath.Join(t.TempDir(), "state.db")
	env.rig.Resources.DatabasePath = cfg.DBPath
	other := cfg
	other.SubmissionID = "other-retained-modern"
	seedPreflightResolvedPolicy(t, cfg.DBPath, cfg.ProjectID, preflightResolvedPolicy(t, other), cfg.TaskPath)
	if _, err := inspectCompositionIdentity(t.Context(), cfg); !errors.Is(err, domain.ErrInvalidEgressProfile) {
		t.Fatalf("reused identity with another stored policy = %v, want invalid egress profile", err)
	}
}

func preflightResolvedPolicy(t *testing.T, cfg preflightConfig) domain.ResolvedPolicy {
	t.Helper()
	spec, err := readSubmissionFile(cfg.TaskPath)
	if err != nil {
		t.Fatal(err)
	}
	policyFile, err := readSubmissionFile(cfg.PolicyPath)
	if err != nil {
		t.Fatal(err)
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policyFile.body, &keys); err != nil {
		t.Fatal(err)
	}
	policyDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	publicationFile, err := readSubmissionFile(cfg.PublicationPath)
	if err != nil {
		t.Fatal(err)
	}
	var publication engine.ProductionPublication
	if err := json.Unmarshal(publicationFile.body, &publication); err != nil {
		t.Fatal(err)
	}
	publicationBody, err := json.Marshal(publication)
	if err != nil {
		t.Fatal(err)
	}
	workUnit, err := readSubmissionFile(cfg.WorkUnitPath)
	if err != nil {
		t.Fatal(err)
	}
	runID := engine.ManualSubmissionRunID("cli:"+cfg.SubmissionID, cfg.ProjectID, spec.digest, policyDigest, submissionBytes(publicationBody).digest, workUnit.digest)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func seedPreflightResolvedPolicy(t *testing.T, dbPath string, projectID domain.ProjectID, policy domain.ResolvedPolicy, taskPath string) {
	t.Helper()
	spec, err := readSubmissionFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, dbPath, store.Options{})
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), engine.NewReservedSpecificationRun(policy.RunID, projectID, spec.digest, policy.Digest)); err != nil {
			return err
		}
		return tx.PutResolvedPolicy(t.Context(), policy)
	}); err != nil {
		t.Fatal(err)
	}
}
