package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/observe/runbreakdown"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func TestInspectIndexGolden(t *testing.T) {
	t.Parallel()
	latest := domain.RunID("run-freeside-656")
	got, err := json.MarshalIndent(inspectIndex{
		Version: inspectIndexVersion, AsOfRevision: 22, Reads: inspectReads(),
		Tasks: []inspectTask{
			{
				TaskID: "task-with-runs", ProjectID: "freeside",
				CreatedAt: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), LatestRunID: &latest,
			},
			{TaskID: "task-without-runs", ProjectID: "freeside", CreatedAt: time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "inspect_index", append(got, '\n'))
}

func startSeededDaemon(t *testing.T) (*daemon, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	h := startDaemon(t, config{
		DBPath: dbPath, ListenAddr: "127.0.0.1:0", SeedFixture: "representative", Environment: environmentEphemeral,
	})
	return h, dbPath
}

func inspect[T any](t *testing.T, ctx context.Context, args ...string) T {
	t.Helper()
	var out bytes.Buffer
	if err := runInspectCommand(ctx, args, &out, io.Discard); err != nil {
		t.Fatalf("inspect %v: %v", args, err)
	}
	if bytes.Count(out.Bytes(), []byte("\n")) != 1 {
		t.Fatalf("inspect %v printed more than one line", args)
	}
	var value T
	if err := strictjson.Decode(out.Bytes(), &value, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatalf("inspect %v: %v", args, err)
	}
	return value
}

func TestInspectReadsThroughRunningDaemon(t *testing.T) {
	t.Parallel()
	h, dbPath := startSeededDaemon(t)
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("inspect opened the database a daemon holds")
		}))
	index := inspect[inspectIndex](t, ctx, "-db", dbPath)
	if index.Version != inspectIndexVersion || index.AsOfRevision == 0 || len(index.Tasks) != 6 ||
		!slices.EqualFunc(index.Reads, inspectReads(), equalInspectReads) {
		t.Fatalf("index = %+v", index)
	}
	for _, task := range index.Tasks {
		record := inspect[taskRecord](t, ctx, "task", "-db", dbPath, "-task", string(task.TaskID))
		if record.Version != taskRecordVersion || record.TaskID != task.TaskID || record.AsOfRevision < index.AsOfRevision {
			t.Errorf("task %s: version %q, id %q, revision %d", task.TaskID, record.Version, record.TaskID, record.AsOfRevision)
		}
		if record.Timeline == nil || record.Items == nil || len(record.Runs) == 0 ||
			!equalPointers(task.LatestRunID, &record.Runs[len(record.Runs)-1].RunID) {
			t.Errorf("task %s: timeline error %+v, items error %+v, %d runs, latest run %v",
				task.TaskID, record.TimelineError, record.ItemsError, len(record.Runs), task.LatestRunID)
		}
		conversations := inspect[taskConversations](t, ctx, "conversations", "-db", dbPath, "-task", string(task.TaskID))
		if conversations.Version != taskConversationsVersion || conversations.TaskID != task.TaskID ||
			conversations.AsOfRevision < index.AsOfRevision || conversations.Conversations == nil {
			t.Errorf("task %s: conversations = %+v", task.TaskID, conversations)
		}
	}
	health := inspect[systemHealth](t, ctx, "health", "-db", dbPath)
	if health.Version != systemHealthVersion || health.AsOfRevision < index.AsOfRevision || len(health.Items) == 0 {
		t.Errorf("health = %+v", health)
	}
	proposals := inspect[proposalCards](t, ctx, "proposals", "-db", dbPath)
	if proposals.Version != proposalCardsVersion || proposals.AsOfRevision < index.AsOfRevision ||
		proposals.Cards == nil || proposals.RefusedRows == nil {
		t.Errorf("proposals = %+v", proposals)
	}
	item := inspect[attentionItemRead](t, ctx, "item", "-db", dbPath, "-item", string(seededQuestionItemID))
	if item.Version != attentionItemReadVersion || item.ID != seededQuestionItemID || item.Error != nil ||
		item.AgentQuestion == nil {
		t.Errorf("item = %+v", item)
	}
	breakdown := inspect[runBreakdownOutput](t, ctx, "run-breakdown", "-db", dbPath)
	if breakdown.Version != runBreakdownVersion || breakdown.AsOfRevision < index.AsOfRevision ||
		len(breakdown.Runs) == 0 || breakdown.Summary == nil || breakdown.Runs[0].Segments != nil {
		t.Errorf("run-breakdown = %+v", breakdown)
	}
	singleBreakdown := inspect[runBreakdownOutput](t, ctx, "run-breakdown", "-db", dbPath, "-run", string(breakdown.Runs[0].RunID))
	if singleBreakdown.Version != runBreakdownVersion || len(singleBreakdown.Runs) != 1 ||
		singleBreakdown.Runs[0].RunID != breakdown.Runs[0].RunID || singleBreakdown.Runs[0].Segments == nil ||
		singleBreakdown.Summary != nil {
		t.Errorf("single run-breakdown = %+v", singleBreakdown)
	}
	for _, args := range unknownInspectReads(dbPath) {
		err := runInspectCommand(ctx, args, io.Discard, io.Discard)
		if !errors.Is(err, store.ErrNotFound) || errors.Is(err, observe.ErrUsage) {
			t.Fatalf("%s of an unknown id over the socket: %v", args[0], err)
		}
	}
}

func unknownInspectReads(dbPath string) [][]string {
	return [][]string{
		{"task", "-db", dbPath, "-task", "task-unknown"},
		{"conversations", "-db", dbPath, "-task", "task-unknown"},
		{"item", "-db", dbPath, "-item", "item-unknown"},
		{"run-breakdown", "-db", dbPath, "-run", "run-unknown"},
		{"run-breakdown", "-db", dbPath, "-task", "task-unknown"},
	}
}

func equalInspectReads(a, b inspectRead) bool {
	return a.Name == b.Name && a.Command == b.Command && slices.Equal(a.IDs, b.IDs) && equalPointers(a.Version, b.Version)
}

func TestInspectReadsStoppedRootWithRecipeEvidence(t *testing.T) {
	t.Parallel()
	recipe := domain.Digest("sha256:" + strings.Repeat("e", 64))
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	h := startDaemon(t, config{
		DBPath: dbPath, ListenAddr: "127.0.0.1:0", SeedFixture: "representative",
		Environment: environmentEphemeral, ApprovedRecipes: map[domain.Digest]bool{recipe: true},
	})
	ctx := t.Context()
	const own, foreign = domain.ItemID("execution-failure-evidence-own"), domain.ItemID("execution-failure-evidence-foreign")
	putRecipeEvidenceItem(t, h.Store, recipe, fixtureActiveRunID, own)
	putRecipeEvidenceItem(t, h.Store, recipe, "run-evidence-foreign", foreign)
	id := taskOfRun(t, h.Store, fixtureActiveRunID)
	args := []string{"task", "-db", dbPath, "-task", string(id)}
	served := inspect[taskRecord](t, ctx, args...)
	if item := recordItem(served, own); item == nil || item.Error != nil || recordItem(served, foreign) != nil {
		t.Fatalf("served own item = %+v, foreign present = %t", item, recordItem(served, foreign) != nil)
	}
	breakdownArgs := []string{"run-breakdown", "-db", dbPath, "-run", string(fixtureActiveRunID)}
	servedBreakdown := inspect[runBreakdownOutput](t, ctx, breakdownArgs...)
	if servedBreakdown.Version != runBreakdownVersion || len(servedBreakdown.Runs) != 1 ||
		servedBreakdown.Runs[0].RunID != fixtureActiveRunID || len(servedBreakdown.Runs[0].Segments) == 0 {
		t.Fatalf("served run-breakdown = %+v", servedBreakdown)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := runInspectCommand(ctx, args, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var refused taskRecord
	if err := strictjson.Decode(stdout.Bytes(), &refused, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	item := recordItem(refused, own)
	if item == nil || item.Error == nil || item.Error.Kind != taskRecordErrorUnapprovedRecipe ||
		!strings.Contains(item.Error.Message, string(recipe)) || item.Type != nil || item.Commands != nil {
		t.Fatalf("refused own item = %+v", item)
	}
	if recordItem(refused, foreign) != nil || refused.ItemsError != nil || len(refused.Items) != len(served.Items) {
		t.Fatalf("items = %d (served %d), foreign present = %t, items_error = %+v",
			len(refused.Items), len(served.Items), recordItem(refused, foreign) != nil, refused.ItemsError)
	}
	if !equalPointers(refused.Counts.UnattributedRefusedItems, new(1)) ||
		!equalPointers(served.Counts.UnattributedRefusedItems, new(0)) {
		t.Fatalf("unattributed refused items: direct %v, served %v",
			refused.Counts.UnattributedRefusedItems, served.Counts.UnattributedRefusedItems)
	}
	if refused.TimelineError == nil || refused.TimelineError.Kind != taskRecordErrorUnapprovedRecipe {
		t.Fatalf("timeline error = %+v", refused.TimelineError)
	}
	if note := stderr.String(); !strings.Contains(note, "-approved-recipe") || !strings.Contains(note, "approved 0 ") {
		t.Fatalf("stderr = %q, want the approved-recipe note", note)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runInspectCommand(ctx, []string{"item", "-db", dbPath, "-item", string(own)}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if got, want := stdout.String(), `{"version":"`+attentionItemReadVersion+`","as_of_revision":`; !strings.HasPrefix(got, want) {
		t.Fatalf("item read = %s", got)
	}
	var refusedItem attentionItemRead
	if err := strictjson.Decode(stdout.Bytes(), &refusedItem, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if refusedItem.ID != own || refusedItem.Error == nil || refusedItem.Error.Kind != taskRecordErrorUnapprovedRecipe {
		t.Fatalf("refused item = %+v", refusedItem)
	}
	refusedItem.Version, refusedItem.AsOfRevision, refusedItem.ID, refusedItem.Error = "", 0, "", nil
	if !bytes.Equal(mustJSON(t, refusedItem), mustJSON(t, attentionItemRead{})) {
		t.Fatalf("refused item carries fields beyond its id and error: %s", mustJSON(t, refusedItem))
	}
	if note := stderr.String(); !strings.Contains(note, "-approved-recipe") {
		t.Fatalf("item stderr = %q, want the approved-recipe note", note)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runInspectCommand(ctx, append(args, "-approved-recipe", string(recipe)), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var approved taskRecord
	if err := strictjson.Decode(stdout.Bytes(), &approved, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(comparableRecord(t, approved), comparableRecord(t, served)) || stderr.Len() != 0 {
		t.Fatalf("approved direct record differs from the served one, or stderr = %q\ndirect: %s\nserved: %s",
			stderr.String(), comparableRecord(t, approved), comparableRecord(t, served))
	}

	stdout.Reset()
	stderr.Reset()
	breakdownErr := runInspectCommand(ctx, breakdownArgs, &stdout, &stderr)
	if !errors.Is(breakdownErr, domain.ErrUnapprovedRecipe) || !strings.Contains(breakdownErr.Error(), string(recipe)) || stdout.Len() != 0 {
		t.Fatalf("refused run-breakdown: err = %v, stdout = %q", breakdownErr, stdout.String())
	}
	if note := stderr.String(); !strings.Contains(note, "-approved-recipe") || !strings.Contains(note, "approved 0 ") {
		t.Fatalf("run-breakdown stderr = %q, want the approved-recipe note", note)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runInspectCommand(ctx, append(slices.Clone(breakdownArgs), "-approved-recipe", string(recipe)), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var approvedBreakdown runBreakdownOutput
	if err := strictjson.Decode(stdout.Bytes(), &approvedBreakdown, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("approved direct run-breakdown stderr = %q, want empty", stderr.String())
	}
	if approvedBreakdown.Version != servedBreakdown.Version ||
		approvedBreakdown.AsOfRevision != servedBreakdown.AsOfRevision ||
		!approvedBreakdown.HoldHistorySince.Equal(servedBreakdown.HoldHistorySince) ||
		approvedBreakdown.SkippedRunCount != servedBreakdown.SkippedRunCount ||
		approvedBreakdown.Summary != nil || servedBreakdown.Summary != nil ||
		len(approvedBreakdown.Runs) != 1 || len(servedBreakdown.Runs) != 1 {
		t.Fatalf("approved direct run-breakdown envelope differs from served\ndirect: %+v\nserved: %+v",
			approvedBreakdown, servedBreakdown)
	}
	gotRun, wantRun := approvedBreakdown.Runs[0], servedBreakdown.Runs[0]
	if gotRun.RunID != wantRun.RunID || gotRun.TaskID != wantRun.TaskID ||
		gotRun.ProjectID != wantRun.ProjectID ||
		gotRun.StartedBeforeHoldHistory != wantRun.StartedBeforeHoldHistory ||
		!slices.Equal(segmentClasses(gotRun.Segments), segmentClasses(wantRun.Segments)) {
		t.Fatalf("approved direct run-breakdown differs from served\ndirect: %+v\nserved: %+v", gotRun, wantRun)
	}
}

func segmentClasses(segments []runbreakdown.Segment) []domain.RunTimeClass {
	classes := make([]domain.RunTimeClass, len(segments))
	for i, seg := range segments {
		classes[i] = seg.Class
	}
	return classes
}

func putRecipeEvidenceItem(t *testing.T, st *store.Store, recipe domain.Digest, runID domain.RunID, id domain.ItemID) {
	t.Helper()
	approved := map[domain.Digest]bool{recipe: true}
	artifact := recipeEvidenceArtifact(t, recipe, id)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if errors.Is(err, store.ErrNotFound) {
			run = domain.Run{ID: runID, ProjectID: "proj-evidence", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
			if err := tx.PutRun(t.Context(), run); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: id, ProjectID: run.ProjectID,
			Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
			Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityHigh, Reason: "Recovery needed.",
			RequestedDecision: []domain.Action{domain.ActionStop}, ItemVersion: 1, Status: domain.StatusOpen,
			InterruptionClass: domain.InterruptionExceptional, EvidenceSnapshot: []domain.Artifact{artifact},
		}, approved)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(t.Context(), item)
	}); err != nil {
		t.Fatal(err)
	}
}

func recipeEvidenceArtifact(t *testing.T, recipe domain.Digest, id domain.ItemID) domain.Artifact {
	t.Helper()
	at := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: domain.ArtifactID(id) + "-evidence", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:" + domain.Digest(id),
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerVerifier, ProducerInvocationID: domain.InvocationID("invocation-" + id),
			HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe",
			VerificationRecipeDigest: &recipe, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1, CreatedAt: at,
			Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, map[domain.Digest]bool{recipe: true})
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func comparableRecord(t *testing.T, record taskRecord) []byte {
	t.Helper()
	record.AsOf, record.AsOfRevision = time.Time{}, 0
	if record.Timeline != nil {
		timeline := *record.Timeline
		timeline.AsOf, timeline.AsOfRevision = time.Time{}, 0
		timeline.Sections = slices.Clone(timeline.Sections)
		for i := range timeline.Sections {
			runs := slices.Clone(timeline.Sections[i].Runs)
			for j := range runs {
				if clocks := runs[j].Clocks; clocks != nil && clocks.EndedAt == nil {
					open := *clocks
					open.ElapsedSeconds, open.ActiveSeconds = 0, 0
					runs[j].Clocks = &open
				}
			}
			timeline.Sections[i].Runs = runs
		}
		record.Timeline = &timeline
	}
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInspectUsageErrors(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	for name, args := range map[string][]string{
		"no database":                  {},
		"task with no id":              {"task", "-db", dbPath},
		"conversations with no id":     {"conversations", "-db", dbPath},
		"conversations positional":     {"conversations", "-db", dbPath, "-task", "task-1", "extra"},
		"task flag on index":           {"-db", dbPath, "-task", "task-1"},
		"item with no id":              {"item", "-db", dbPath},
		"task flag on item":            {"item", "-db", dbPath, "-item", "item-1", "-task", "task-1"},
		"item flag on task":            {"task", "-db", dbPath, "-task", "task-1", "-item", "item-1"},
		"unknown verb":                 {"run", "-db", dbPath},
		"positional":                   {"-db", dbPath, "task"},
		"unknown flag":                 {"-db", dbPath, "-follow"},
		"health with no db":            {"health"},
		"health positional":            {"health", "-db", dbPath, "extra"},
		"task flag on health":          {"health", "-db", dbPath, "-task", "task-1"},
		"proposals with no db":         {"proposals"},
		"proposals positional":         {"proposals", "-db", dbPath, "extra"},
		"task flag on proposals":       {"proposals", "-db", dbPath, "-task", "task-1"},
		"run-breakdown with no db":     {"run-breakdown"},
		"run-breakdown positional":     {"run-breakdown", "-db", dbPath, "extra"},
		"run-breakdown run and task":   {"run-breakdown", "-db", dbPath, "-run", "run-1", "-task", "task-1"},
		"run-breakdown run and limit":  {"run-breakdown", "-db", dbPath, "-run", "run-1", "-limit", "20"},
		"run-breakdown limit zero":     {"run-breakdown", "-db", dbPath, "-limit", "0"},
		"run-breakdown limit too high": {"run-breakdown", "-db", dbPath, "-limit", "201"},
		"run-breakdown empty run":      {"run-breakdown", "-db", dbPath, "-run", ""},
		"run-breakdown empty task":     {"run-breakdown", "-db", dbPath, "-task", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := runInspectCommand(t.Context(), args, &out, io.Discard)
			if !errors.Is(err, observe.ErrUsage) || out.Len() != 0 {
				t.Fatalf("err = %v, stdout = %q", err, out.String())
			}
		})
	}
	err := runInspectCommand(t.Context(), []string{"-db", dbPath}, io.Discard, io.Discard)
	if err == nil || errors.Is(err, observe.ErrUsage) {
		t.Fatalf("missing database: %v", err)
	}
	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("inspect created the database: %v", statErr)
	}
}
