package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestReattemptArgumentsFailBeforeOpeningStore(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	for _, tc := range []struct {
		name string
		cfg  reattemptCommandConfig
		want string
	}{
		{"no selector", reattemptCommandConfig{DBPath: dbPath, Reason: "repair"}, "exactly one"},
		{"parent and campaign", reattemptCommandConfig{
			DBPath: dbPath, ParentRunID: "run-1", CampaignID: "campaign-1", Reason: "repair",
		}, "exactly one"},
		{"task and parent", reattemptCommandConfig{
			DBPath: dbPath, TaskID: "task-1", ParentRunID: "run-1", Reason: "repair",
		}, "exactly one"},
		{"task and campaign", reattemptCommandConfig{
			DBPath: dbPath, TaskID: "task-1", CampaignID: "campaign-1", Reason: "repair",
		}, "exactly one"},
		{"all selectors", reattemptCommandConfig{
			DBPath: dbPath, TaskID: "task-1", ParentRunID: "run-1", CampaignID: "campaign-1", Reason: "repair",
		}, "exactly one"},
		{"untrimmed reason", reattemptCommandConfig{
			DBPath: dbPath, ParentRunID: "run-1", Reason: " repair ",
		}, "non-empty and trimmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := runReattemptCommand(t.Context(), tc.cfg); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runReattemptCommand() = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid command created database: %v", err)
			}
		})
	}
}

func TestReattemptTaskMatchesCampaignAndUsesLatestAttempt(t *testing.T) {
	t.Parallel()
	var campaignResult submitResult
	for _, selector := range []string{"--campaign", "--task"} {
		t.Run(selector, func(t *testing.T) {
			dbPath, st, parent := reattemptTaskFixture(t)
			id := string(parent.CampaignID)
			if selector == "--task" {
				id = string(parent.TaskID)
			}
			cfg, err := parseReattemptCommand([]string{
				"-db", dbPath, selector, id, "-reason", "Repair the fixture",
			}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runReattemptCommand(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "use resume while it is live") {
				t.Fatalf("live parent = %v, want resume refusal", err)
			}
			finish := func(runID domain.RunID, invocationID domain.InvocationID) {
				t.Helper()
				terminal := domain.ObservedStatusFailed
				if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
					return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
						RunID: runID, Kind: domain.MilestoneTerminalRecorded,
						InvocationID: &invocationID, Terminal: &terminal,
						RecordedAt: time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC),
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			finish(parent.ID, domain.InvocationID("inv-implement-"+string(parent.ID)))
			first, err := runReattemptCommand(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if first.ParentRunID != parent.ID || first.CampaignID != parent.CampaignID || first.AttemptNumber != 2 {
				t.Fatalf("first retry = %+v, want parent %q in campaign %q", first, parent.ID, parent.CampaignID)
			}
			if parent.TaskID == "" || first.TaskID != parent.TaskID {
				t.Fatalf("first retry task id = %q, want the parent's %q", first.TaskID, parent.TaskID)
			}
			if _, err := runReattemptCommand(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "use resume while it is live") {
				t.Fatalf("live latest attempt = %v, want refusal instead of retrying the older terminal run", err)
			}
			finish(first.RunID, first.InvocationID)
			latest, err := runReattemptCommand(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if latest.ParentRunID != first.RunID || latest.AttemptNumber != 3 {
				t.Fatalf("latest retry = %+v, want attempt 3 from %q", latest, first.RunID)
			}
			if latest.TaskID != parent.TaskID {
				t.Fatalf("latest retry task id = %q, want the parent's %q", latest.TaskID, parent.TaskID)
			}
			latest.TaskID = ""
			if selector == "--campaign" {
				campaignResult = latest
			} else if latest != campaignResult {
				t.Fatalf("task retry = %+v, want campaign result %+v", latest, campaignResult)
			}
		})
	}
}

func TestReattemptTaskSelectsNewestCampaign(t *testing.T) {
	t.Parallel()
	dbPath, st, parent := reattemptTaskFixture(t)
	implementationID := domain.RunID("newer-campaign-implementation")
	campaignID, err := engine.ProductionCampaignIDForImplementation(implementationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		original, err := tx.GetProductionAttemptByRun(t.Context(), parent.ID)
		if err != nil {
			return err
		}
		specificationID := domain.SpecificationRunIDForImplementation(implementationID)
		if err := tx.PutProductionAttempt(t.Context(), domain.ProductionAttempt{
			CampaignID: campaignID, AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
			SourceDigest: original.SourceDigest, PublicationDigest: "sha256:newer-publication",
			SpecificationRunID: specificationID, ImplementationRunID: implementationID,
		}); err != nil {
			return err
		}
		return tx.PutRun(t.Context(), domain.Run{
			ID: specificationID, TaskID: parent.TaskID, ProjectID: parent.ProjectID,
			SpecDigest: original.SourceDigest, PolicyDigest: parent.PolicyDigest,
			CampaignID: campaignID, AttemptNumber: 1,
		})
	}); err != nil {
		t.Fatal(err)
	}
	cfg := reattemptCommandConfig{DBPath: dbPath, CampaignID: campaignID, Reason: "Repair the fixture"}
	_, campaignErr := runReattemptCommand(t.Context(), cfg)
	cfg.CampaignID, cfg.TaskID = "", parent.TaskID
	_, taskErr := runReattemptCommand(t.Context(), cfg)
	if !errors.Is(campaignErr, store.ErrNotFound) {
		t.Fatalf("newest campaign error = %v, want missing implementation", campaignErr)
	}
	specificationID := domain.SpecificationRunIDForImplementation(implementationID)
	if !errors.Is(taskErr, engine.ErrSpecificationNotRetryable) || !strings.Contains(taskErr.Error(), string(specificationID)) {
		t.Fatalf("newest campaign task error = %v, want its specification run %q refused", taskErr, specificationID)
	}
}

func reattemptTaskFixture(t *testing.T) (string, *store.Store, domain.Run) {
	t.Helper()
	approved := approveSubmittedSpecification(t, "# Task\n\nImplement the thing.")
	if err := approved.st.Close(); err != nil {
		t.Fatal(err)
	}
	dbPath := approved.cfg.DBPath
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var parent domain.Run
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		parent, err = tx.GetRun(t.Context(), approved.implementationRun.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return dbPath, st, parent
}

func TestParseReattemptRejectsPositionalArguments(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	_, err := parseReattemptCommand([]string{
		"-db", "state.db", "-parent-run", "run-1", "-reason", "repair", "ignored",
	}, &stderr)
	if err == nil || !strings.Contains(err.Error(), "unexpected positional arguments") {
		t.Fatalf("parseReattemptCommand() = %v, want positional-argument refusal", err)
	}
}
