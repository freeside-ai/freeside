package observedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

var wantSurface = map[string]bool{
	"AdjudicationDispatch":                        true,
	"AdjudicationDispatch.AdjudicationConfidence": true,
	"AdjudicationDispatch.AttemptNumber":          true,
	"AdjudicationDispatch.ClassifierConfidence":   true,
	"AdjudicationDispatch.ClassifierMateriality":  true,
	"AdjudicationDispatch.FindingID":              true,
	"AdjudicationDispatch.FindingSeverity":        true,
	"AdjudicationDispatch.InSurface":              true,
	"AdjudicationDispatch.Producer":               true,
	"AdjudicationDispatch.ResolvedPolicyDigest":   true,
	"AdjudicationDispatch.Revision":               true,
	"AdjudicationDispatch.Round":                  true,
	"AdjudicationDispatch.Route":                  true,
	"Admission":                                   true,
	"Admission.Base":                              true,
	"Admission.ImageDigest":                       true,
	"Admission.ImageRef":                          true,
	"Admission.InvocationID":                      true,
	"Admission.ReviewConfigurationDigest":         true,
	"Admission.Stage":                             true,
	"Admission.TrustProfileDigest":                true,
	"AttentionItem":                               true,
	"AttentionItem.CreatedAt":                     true,
	"AttentionItem.ID":                            true,
	"AttentionItem.RequestedDecision":             true,
	"AttentionItem.ReviewConfigurationRecovery":   true,
	"AttentionItem.Status":                        true,
	"AttentionItem.Type":                          true,
	"Lineage":                                     true,
	"Lineage.ApprovedSpecDigest":                  true,
	"Lineage.AttemptNumber":                       true,
	"Lineage.CampaignID":                          true,
	"Lineage.SpecificationRunID":                  true,
	"Lineage.ImplementationRunID":                 true,
	"Lineage.Kind":                                true,
	"Lineage.ParentRunID":                         true,
	"Lineage.PublicationDigest":                   true,
	"Lineage.SourceDigest":                        true,
	"Open":                                        true,
	"Borrow":                                      true,
	"Snapshot":                                    true,
	"Snapshot.Adjudications":                      true,
	"Snapshot.Admissions":                         true,
	"Snapshot.AuthenticatedConclusion":            true,
	"Snapshot.Attempt":                            true,
	"Snapshot.AttentionItems":                     true,
	"Snapshot.ClassifierSamples":                  true,
	"Snapshot.Observation":                        true,
	"Snapshot.ProducingInvocationID":              true,
	"Snapshot.PublicationReadyAuthenticated":      true,
	"Snapshot.ShadowReviews":                      true,
	"Snapshot.LastStage":                          true,
	"Snapshot.PublicationInvocationID":            true,
	"Snapshot.ReviewYield":                        true,
	"Store":                                       true,
	"Store.Close":                                 true,
	"Store.ObserveConclusion":                     true,
	"Store.ObserveRun":                            true,
	"Store.ObserveSnapshot":                       true,
	"ReviewYield":                                 true,
	"ReviewYield.AttemptNumber":                   true,
	"ReviewYield.ConfigurationDigest":             true,
	"ReviewYield.DecisionAction":                  true,
	"ReviewYield.Declined":                        true,
	"ReviewYield.Deferred":                        true,
	"ReviewYield.FindingsIngested":                true,
	"ReviewYield.Fixed":                           true,
	"ReviewYield.NewFindings":                     true,
	"ReviewYield.Outcome":                         true,
	"ReviewYield.RecurringFindings":               true,
	"ReviewYield.Round":                           true,
}

func TestObserveSnapshotProjectsPublicationCompletionIdentities(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "freeside.db")
	runID := domain.RunID("run-snapshot-publication-completion")
	projectID := domain.ProjectID("project-snapshot-publication-completion")
	producingInvocation := domain.InvocationID("inv-implement-" + string(runID))
	publicationInvocation := domain.InvocationID("publish-production-" + string(runID))
	verificationInvocation := domain.InvocationID("verify-production-" + string(runID))
	stageID := domain.StageID("implement-" + string(runID))
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	blob := export.Digest("sha256:" + strings.Repeat("c", 64))
	mode := "0644"
	size := int64(3)
	manifest := export.Manifest{
		Version: export.ManifestVersion,
		Entries: []export.Entry{{
			Path: "README.md", Kind: export.EntryRegular,
			Mode: &mode, Size: &size, Digest: &blob,
		}},
	}
	manifestBytes, err := manifest.Encode()
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest := domain.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256(manifestBytes)))
	taskPayload, err := json.Marshal(struct {
		Version               string                       `json:"version"`
		RunID                 domain.RunID                 `json:"run_id"`
		ProjectID             domain.ProjectID             `json:"project_id"`
		ProducingInvocationID domain.InvocationID          `json:"producing_invocation_id"`
		VerificationID        domain.InvocationID          `json:"verification_invocation_id"`
		PublicationID         domain.InvocationID          `json:"publication_invocation_id"`
		HeadSHA               string                       `json:"head_sha"`
		Replay                engine.ProductionReplay      `json:"replay"`
		Publication           engine.ProductionPublication `json:"publication"`
	}{
		Version:               "freeside.production-publication/v1",
		RunID:                 runID,
		ProjectID:             projectID,
		ProducingInvocationID: producingInvocation,
		VerificationID:        verificationInvocation,
		PublicationID:         publicationInvocation,
		HeadSHA:               head,
		Replay: engine.ProductionReplay{
			InvocationID: producingInvocation, ObservedBaseSHA: base, HeadSHA: head,
			Manifest: manifest, ManifestDigest: manifestDigest,
			ImportOptions: importer.Options{
				BaseSHA:    base,
				CommitDate: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
			},
		},
		Publication: engine.ProductionPublication{
			Title: "Publish the production run", Body: "Produced by a production run.\n",
			CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside", BotUserID: 42},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	terminalPayload, err := json.Marshal(struct {
		InvocationID domain.InvocationID `json:"invocation_id"`
		RunID        domain.RunID        `json:"run_id"`
		StageID      domain.StageID      `json:"stage_id"`
		Status       string              `json:"status"`
		HeadSHA      string              `json:"head_sha"`
	}{
		InvocationID: producingInvocation, RunID: runID, StageID: stageID,
		Status: "completed", HeadSHA: head,
	})
	if err != nil {
		t.Fatal(err)
	}

	seedTopicStore(t, path)
	st, _, err := topicstore.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		run := domain.Run{
			ID: runID, ProjectID: projectID,
			SpecDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
			PolicyDigest: domain.Digest("sha256:" + strings.Repeat("e", 64)),
			Stages: []domain.Stage{{
				ID: stageID, RunID: runID, Name: "implement", Attempts: []domain.Attempt{},
			}},
		}
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestoneRunSubmitted,
			InvocationID: &producingInvocation,
			RecordedAt:   time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
		})
	}); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		key := "production-publication/" + string(runID)
		if _, _, err := tx.EnqueueOutbox(
			ctx, key, engine.KindProductionPublicationRequested, taskPayload,
		); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(
			ctx, string(producingInvocation), "production_stage_terminal", terminalPayload,
		); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, key)
	}); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	observed, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observed.Close() })
	snapshot, err := observed.ObserveSnapshot(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ProducingInvocationID != producingInvocation ||
		snapshot.PublicationInvocationID != publicationInvocation {
		t.Fatalf("publication identities = %q / %q, want %q / %q",
			snapshot.ProducingInvocationID, snapshot.PublicationInvocationID,
			producingInvocation, publicationInvocation)
	}
}

func TestFindingInSurfaceRejectsNonCanonicalPaths(t *testing.T) {
	t.Parallel()
	matchAll := []string{"**"}
	daemonScope := []string{"daemon/**"}
	tests := []struct {
		name          string
		location      *domain.FindingLocation
		declaredPaths []string
		want          bool
	}{
		{"nil location", nil, matchAll, false},
		{"empty path", &domain.FindingLocation{Path: ""}, matchAll, false},
		{"canonical in scope", &domain.FindingLocation{Path: "daemon/observe/x.go"}, daemonScope, true},
		{"canonical out of scope", &domain.FindingLocation{Path: "app/x.swift"}, daemonScope, false},
		{"canonical matches match-all", &domain.FindingLocation{Path: "daemon/x.go"}, matchAll, true},
		{"leading slash", &domain.FindingLocation{Path: "/etc/passwd"}, matchAll, false},
		{"parent traversal", &domain.FindingLocation{Path: "../secret"}, matchAll, false},
		{"dotdot segment", &domain.FindingLocation{Path: "daemon/../etc"}, matchAll, false},
		{"dot segment", &domain.FindingLocation{Path: "daemon/./x"}, matchAll, false},
		{"backslash", &domain.FindingLocation{Path: `daemon\x`}, matchAll, false},
		{"double slash", &domain.FindingLocation{Path: "daemon//x"}, matchAll, false},
		{"trailing slash", &domain.FindingLocation{Path: "daemon/"}, matchAll, false},
		{"control character", &domain.FindingLocation{Path: "daemon/\x01x"}, matchAll, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := findingInSurface(tc.location, tc.declaredPaths); got != tc.want {
				t.Fatalf("findingInSurface(%+v, %v) = %v, want %v",
					tc.location, tc.declaredPaths, got, tc.want)
			}
		})
	}
}

func TestExportedSurfaceStaysNarrow(t *testing.T) {
	t.Parallel()
	got := map[string]bool{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	files := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		collectExported(t, fset, name, nil, got)
	}
	if files == 0 {
		t.Fatal("no non-test Go files found; the surface assertion would pass vacuously")
	}
	for name := range got {
		if !wantSurface[name] {
			t.Errorf("package exports %s, which widens what the follow path can reach; "+
				"add it to wantSurface deliberately or keep it unexported", name)
		}
	}
	for name := range wantSurface {
		if !got[name] {
			t.Errorf("expected export %s is gone; wantSurface is stale", name)
		}
	}
}

func collectExported(
	t *testing.T, fset *token.FileSet, path string, src any, into map[string]bool,
) {
	t.Helper()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() {
				continue
			}
			if d.Recv == nil {
				into[d.Name.Name] = true
				continue
			}
			into[receiverName(d.Recv)+"."+d.Name.Name] = true
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				collectSpec(spec, into)
			}
		}
	}
}

func collectSpec(spec ast.Spec, into map[string]bool) {
	for _, name := range specNames(spec) {
		if name.IsExported() {
			into[name.Name] = true
		}
	}
	typeSpec, ok := spec.(*ast.TypeSpec)
	if !ok || !typeSpec.Name.IsExported() {
		return
	}
	switch t := typeSpec.Type.(type) {
	case *ast.StructType:
		collectFields(typeSpec.Name.Name, t.Fields, into)
	case *ast.InterfaceType:
		collectFields(typeSpec.Name.Name, t.Methods, into)
	}
}

func collectFields(owner string, fields *ast.FieldList, into map[string]bool) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			into[owner+" embeds "+typeName(field.Type)] = true
			continue
		}
		for _, name := range field.Names {
			if name.IsExported() {
				into[owner+"."+name.Name] = true
			}
		}
	}
}

func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.SelectorExpr:
		return typeName(t.X) + "." + t.Sel.Name
	case *ast.Ident:
		return t.Name
	default:
		return "unknown"
	}
}

func receiverName(recv *ast.FieldList) string {
	if len(recv.List) == 0 {
		return ""
	}
	expr := recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func specNames(spec ast.Spec) []*ast.Ident {
	switch s := spec.(type) {
	case *ast.TypeSpec:
		return []*ast.Ident{s.Name}
	case *ast.ValueSpec:
		return s.Names
	default:
		return nil
	}
}

func TestObserveConclusionRefusesUnauthenticatedCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	seedTopicStore(t, path)
	st, _, err := topicstore.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	runID := domain.RunID("run-orphan")
	publicationInvocationID := domain.ProductionPublicationInvocationID(runID)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestoneWorkUnitCompleted,
			InvocationID: &publicationInvocationID,
			RecordedAt:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		})
	}); err != nil {
		t.Fatalf("append orphan milestone: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observed.Close() })
	_, conclusion, err := observed.ObserveConclusion(ctx, runID)
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("ObserveConclusion() = %+v, %v, want ErrParentKeyMismatch", conclusion, err)
	}
}

func seedTopicStore(t *testing.T, path string) {
	t.Helper()
	if _, err := topicstore.LoadOrCreateKey(path, false); err != nil {
		t.Fatalf("create topic key: %v", err)
	}
	storetest.Copy(t, path)
}

func openRunningSeed(t *testing.T) (*store.Store, domain.ExecutionAdmission, domain.InvocationObservation) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	seedTopicStore(t, path)
	st, _, err := topicstore.Open(ctx, path, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: seedfixture.AdmissionCapabilities,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := seedfixture.Seed(ctx, st, seedfixture.Representative); err != nil {
		t.Fatal(err)
	}
	var admission domain.ExecutionAdmission
	var observation domain.RunObservation
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		parent, err := tx.GetRun(ctx, "run-freeside-656")
		if err != nil {
			return err
		}
		runID, err := engine.ProductionAttemptRunID(parent.CampaignID, 2)
		if err != nil {
			return err
		}
		if observation, err = tx.ObserveRun(ctx, runID); err != nil {
			return err
		}
		if len(observation.Invocations) != 1 {
			return fmt.Errorf("run %s invocations = %+v, want one", runID, observation.Invocations)
		}
		admission, err = tx.GetExecutionAdmissionRecord(ctx, observation.Invocations[0].InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if row := observation.Invocations[0]; row.Status != domain.ObservedStatusRunning || !row.Live {
		t.Fatalf("seeded invocation = %+v, want running and live", row)
	}
	return st, admission, observation.Invocations[0]
}

func recordTerminal(
	t *testing.T, st *store.Store, admission domain.ExecutionAdmission,
	terminal domain.ObservedInvocationStatus, at time.Time,
) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if terminal == domain.ObservedStatusCompleted {
			record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
				InvocationID: admission.InvocationID, AdmissionID: admission.ID,
				ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
				ManifestDigest: domain.Digest(contentaddr.Sum([]byte("manifest"))), RecordedAt: at,
			})
			if err != nil {
				return err
			}
			if err := tx.RecordExecutionExportRecord(ctx, record); err != nil {
				return err
			}
		} else if err := tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: admission.InvocationID, AdmissionID: admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "failed",
			Cause: domain.FailureCauseUnknown, RecordedAt: at,
		}); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &admission.InvocationID, Terminal: &terminal, RecordedAt: at,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestObserveConclusionShowsRecordedTerminal(t *testing.T) {
	t.Parallel()
	for _, terminal := range []domain.ObservedInvocationStatus{
		domain.ObservedStatusCompleted, domain.ObservedStatusFailed,
	} {
		t.Run(string(terminal), func(t *testing.T) {
			ctx := context.Background()
			st, admission, row := openRunningSeed(t)
			recordTerminal(t, st, admission, terminal, row.ObservedAt.Add(time.Minute))

			observation, conclusion, err := Borrow(st).ObserveConclusion(ctx, admission.RunID)
			if err != nil {
				t.Fatalf("ObserveConclusion: %v", err)
			}
			want := row
			want.Status, want.Live = terminal, false
			if len(observation.Invocations) != 1 || observation.Invocations[0] != want {
				t.Fatalf("invocations = %+v, want [%+v]", observation.Invocations, want)
			}

			var stored domain.RunConclusion
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				run, err := tx.GetRun(ctx, admission.RunID)
				if err != nil {
					return err
				}
				raw, err := tx.ObserveRun(ctx, admission.RunID)
				if err != nil {
					return err
				}
				_, _, stored, err = authenticateRunConclusion(ctx, tx, run, raw)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(conclusion, stored) {
				t.Fatalf("conclusion = %+v, want the stored observation's %+v", conclusion, stored)
			}
		})
	}
}

var observationReads = map[string]func(*Store, context.Context, domain.RunID) (domain.RunObservation, error){
	"ObserveRun": (*Store).ObserveRun,
	"ObserveSnapshot": func(s *Store, ctx context.Context, runID domain.RunID) (domain.RunObservation, error) {
		snapshot, err := s.ObserveSnapshot(ctx, runID)
		return snapshot.Observation, err
	},
}

func TestObservationReadsRefuseUnbackedTerminal(t *testing.T) {
	t.Parallel()
	for name, read := range observationReads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st, admission, row := openRunningSeed(t)
			failed := domain.ObservedStatusFailed
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				return tx.AppendRunMilestone(ctx, domain.RunMilestone{
					RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
					InvocationID: &admission.InvocationID, Terminal: &failed,
					RecordedAt: row.ObservedAt.Add(time.Minute),
				})
			}); err != nil {
				t.Fatal(err)
			}
			observation, err := read(Borrow(st), ctx, admission.RunID)
			if !errors.Is(err, signet.ErrRunObservationIntegrity) {
				t.Fatalf("%s = %+v, %v, want ErrRunObservationIntegrity", name, observation, err)
			}
		})
	}
}

func TestObserveConclusionRefusesUnbackedTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, admission, row := openRunningSeed(t)
	failed := domain.ObservedStatusFailed
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &admission.InvocationID, Terminal: &failed,
			RecordedAt: row.ObservedAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	observation, _, err := Borrow(st).ObserveConclusion(ctx, admission.RunID)
	if !errors.Is(err, signet.ErrRunObservationIntegrity) {
		t.Fatalf("ObserveConclusion() = %+v, %v, want ErrRunObservationIntegrity", observation, err)
	}
}

func TestObserveSnapshotRefusesUnapprovedRecipeAndMissingAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	seedTopicStore(t, path)
	staleRecipe := domain.Digest("sha256:stale-recipe")
	staleRecipes := map[domain.Digest]bool{staleRecipe: true}
	st, _, err := topicstore.Open(ctx, path, store.Options{ApprovedRecipes: staleRecipes})
	if err != nil {
		t.Fatal(err)
	}
	staleArtifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "artifact-stale-evidence", Type: domain.ArtifactKindVerifyLog,
		Digest: "sha256:stale-evidence",
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-stale-evidence",
			HeadBinding: domain.HeadIndependent, VerificationRecipeDigest: &staleRecipe,
			SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1,
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Source:    domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, staleRecipes)
	if err != nil {
		t.Fatal(err)
	}
	staleRunID := domain.RunID("run-snapshot-stale-evidence")
	staleAttention, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "execution-failure-stale-evidence", ProjectID: "proj-snapshot",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(staleRunID), RunID: &staleRunID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
		Reason: "old run evidence", RequestedDecision: []domain.Action{domain.ActionRetry, domain.ActionStop},
		EvidenceSnapshot: []domain.Artifact{staleArtifact}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, staleRecipes)
	if err != nil {
		t.Fatal(err)
	}
	orphanImplRunID := domain.RunID("run-snapshot-orphan-impl")
	campaignID, err := engine.ProductionCampaignIDForImplementation(orphanImplRunID)
	if err != nil {
		t.Fatal(err)
	}
	orphanCampaignRunID, err := engine.SpecificationRunIDForImplementation(orphanImplRunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: staleRunID, ProjectID: "proj-snapshot",
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, staleAttention); err != nil {
			return err
		}
		if err := tx.PutProductionAttempt(ctx, domain.ProductionAttempt{
			CampaignID: campaignID, AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
			SourceDigest: "sha256:spec", PublicationDigest: "sha256:pub",
			SpecificationRunID: orphanCampaignRunID, ImplementationRunID: orphanImplRunID,
		}); err != nil {
			return err
		}
		return tx.PutRun(ctx, domain.Run{
			ID: orphanCampaignRunID, ProjectID: "proj-snapshot",
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
			CampaignID: campaignID, AttemptNumber: 1,
		})
	}); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM production_attempts WHERE campaign_id = ?`, campaignID); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observed.Close() })
	if _, err := observed.ObserveSnapshot(ctx, staleRunID); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("ObserveSnapshot(stale run evidence) = %v, want ErrUnapprovedRecipe", err)
	}
	if _, err := observed.ObserveSnapshot(ctx, orphanCampaignRunID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ObserveSnapshot(missing production attempt) = %v, want ErrNotFound", err)
	}
}
