package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func TestSystemHealthGolden(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	command := "command-stop"
	blocking, advisory := domain.HealthPostureBlocking, domain.HealthPostureAdvisory
	diagnostic := &domain.HealthDiagnostic{Code: "unattended.stopped", Impairs: domain.ImpairedCapabilityUnattendedAdmission}
	system := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	runID, taskID := domain.RunID("run-closed"), domain.TaskID("task-closed")
	holds, advisoryAdmission := systemHealthHolds, systemHealthAdvisory
	superseded, closed := systemHealthSuperseded, systemHealthWorkflowClosed
	reason := `item "system-health-unattended-stopped-command-stop": blocking system health`
	got, err := json.MarshalIndent(systemHealth{
		Version: systemHealthVersion, AsOfRevision: 41, AsOf: at,
		OperatorStop: &systemHealthStop{CommandID: &command, Reason: "operator stop", OccurredAt: at.Add(-time.Hour)},
		Items: []systemHealthItem{
			{
				ID: "system-health-unattended-stopped-command-stop", ProjectID: "project-system", Subject: system,
				Posture: blocking, HealthDiagnostic: diagnostic,
				RequestedDecision: []domain.Action{domain.ActionResumeUnattended}, CreatedAt: new(at.Add(-time.Hour)),
				Admission: &holds, HoldReason: &reason,
			},
			{
				ID: "system-health-advisory", ProjectID: "project-system", Subject: system, Posture: advisory,
				RequestedDecision: []domain.Action{domain.ActionAcknowledge}, CreatedAt: new(at.Add(-50 * time.Minute)),
				Admission: &advisoryAdmission,
			},
			{
				ID: "system-health-waived", ProjectID: "project-system", Subject: system, Posture: blocking,
				RequestedDecision: []domain.Action{domain.ActionAcknowledge}, CreatedAt: new(at.Add(-40 * time.Minute)),
				Supersession: &domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 1296269},
				Admission:    &superseded,
			},
			{
				ID: "system-health-closed-workflow", ProjectID: "freeside",
				Subject:   domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID, TaskID: &taskID},
				Posture:   blocking,
				CreatedAt: new(at.Add(-30 * time.Minute)), RequestedDecision: []domain.Action{domain.ActionAcknowledge},
				Admission: &closed,
			},
			{
				ID: "system-health-unexplained", ProjectID: "project-system", Subject: system, Posture: blocking,
				RequestedDecision: []domain.Action{domain.ActionAcknowledge}, CreatedAt: new(at.Add(-20 * time.Minute)),
				AdmissionError: &taskRecordError{Kind: taskRecordErrorIntegrity, Message: "item unexplained"},
			},
		},
		RefusedRows: []systemHealthRefusedRow{{
			ID:    "execution-failure-evidence",
			Error: &taskRecordError{Kind: taskRecordErrorUnapprovedRecipe, Message: "recipe not approved"},
		}},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "system_health", append(got, '\n'))
}

func TestClassifySystemHealthItem(t *testing.T) {
	t.Parallel()
	blocking, advisory := domain.HealthPostureBlocking, domain.HealthPostureAdvisory
	item := func(id domain.ItemID, posture domain.HealthPosture, supersession *domain.BlockingSupersession) domain.AttentionItem {
		return domain.AttentionItem{ID: id, Type: domain.AttentionSystemHealth, Posture: &posture, BlockingSupersession: supersession}
	}
	waiver := &domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 7}
	held := item("held", blocking, waiver)
	gate := domain.UnattendedOperationGate{Blocking: []domain.UnattendedBlockingItem{
		{Item: held, Err: errors.New("held: waiver not configured")},
	}}
	open := func() error { return nil }
	unread := func() error { t.Error("an item the gate listed, or an advisory one, read its workflow"); return nil }
	diskErr := errors.New("disk I/O error")
	for _, tc := range []struct {
		name         string
		item         domain.AttentionItem
		workflowOpen func() error
		want         systemHealthAdmission
		wantReason   string
		wantKind     taskRecordErrorKind
	}{
		{"listed by the gate", held, unread, systemHealthHolds, "held: waiver not configured", ""},
		{"advisory", item("advisory", advisory, nil), unread, systemHealthAdvisory, "", ""},
		{
			"closed workflow", item("closed", blocking, nil), func() error { return store.ErrTaskWorkflowClosed },
			systemHealthWorkflowClosed, "", "",
		},
		{"superseded", item("waived", blocking, waiver), open, systemHealthSuperseded, "", ""},
		{"workflow unreadable", item("unread", blocking, nil), func() error { return diskErr }, "", "", taskRecordErrorOther},
		{"unexplained", item("unexplained", blocking, nil), open, "", "", taskRecordErrorIntegrity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason, err := classifySystemHealthItem(gate, tc.item, tc.workflowOpen)
			if tc.wantKind != "" {
				if err == nil || newTaskRecordError(err).Kind != tc.wantKind {
					t.Fatalf("err = %v, want kind %s", err, tc.wantKind)
				}
				return
			}
			if err != nil || got != tc.want || !got.valid() {
				t.Fatalf("admission = %q, err = %v, want %q", got, err, tc.want)
			}
			if (reason == nil) != (tc.wantReason == "") || (reason != nil && *reason != tc.wantReason) {
				t.Fatalf("reason = %v, want %q", reason, tc.wantReason)
			}
		})
	}
	for _, admission := range allSystemHealthAdmissions {
		if !admission.valid() {
			t.Errorf("%q is listed but not valid", admission)
		}
	}
	if systemHealthAdmission("").valid() {
		t.Error("the zero value is valid")
	}
}

func TestInspectHealthReadsStoppedRootWithRecipeEvidence(t *testing.T) {
	t.Parallel()
	recipe := domain.Digest("sha256:" + strings.Repeat("e", 64))
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	h := startDaemon(t, config{
		DBPath: dbPath, ListenAddr: "127.0.0.1:0", SeedFixture: "representative",
		Environment: environmentEphemeral, ApprovedRecipes: map[domain.Digest]bool{recipe: true},
	})
	const evidence = domain.ItemID("execution-failure-evidence")
	putRecipeEvidenceItem(t, h.Store, recipe, fixtureActiveRunID, evidence)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"health", "-db", dbPath}
	var stdout, stderr bytes.Buffer
	if err := runInspectCommand(t.Context(), args, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var refused systemHealth
	if err := strictjson.Decode(stdout.Bytes(), &refused, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if len(refused.RefusedRows) != 1 || refused.RefusedRows[0].ID != evidence ||
		refused.RefusedRows[0].Error.Kind != taskRecordErrorUnapprovedRecipe {
		t.Fatalf("refused rows = %+v", refused.RefusedRows)
	}
	if healthItem(refused, "system-health-seed-fixture") == nil {
		t.Fatalf("items = %+v", refused.Items)
	}
	if note := stderr.String(); !strings.Contains(note, "-approved-recipe") || !strings.Contains(note, "approved 0 ") {
		t.Fatalf("stderr = %q, want the approved-recipe note", note)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runInspectCommand(t.Context(), append(args, "-approved-recipe", string(recipe)), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var approved systemHealth
	if err := strictjson.Decode(stdout.Bytes(), &approved, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if len(approved.RefusedRows) != 0 || len(approved.Items) != len(refused.Items) || stderr.Len() != 0 {
		t.Fatalf("approved read = %s, stderr = %q", comparableHealth(t, approved), stderr.String())
	}
}

func healthItem(health systemHealth, id domain.ItemID) *systemHealthItem {
	for index := range health.Items {
		if health.Items[index].ID == id {
			return &health.Items[index]
		}
	}
	return nil
}

func comparableHealth(t *testing.T, health systemHealth) []byte {
	t.Helper()
	health.AsOf, health.AsOfRevision = time.Time{}, 0
	out, err := json.Marshal(health)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
