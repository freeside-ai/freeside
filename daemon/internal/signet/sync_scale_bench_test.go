package signet_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func seedScaleFixture(b *testing.B, count int) (*signet.Service, domain.RunID) {
	b.Helper()
	ctx := context.Background()
	dbPath := b.TempDir() + "/signet.db"
	s := storetest.Open(b, dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	expires := start.Add(24 * time.Hour)
	blobs, err := signet.NewBlobStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	service := signet.NewService(s,
		signet.WithBlobStore(blobs),
		signet.WithPairingKey(testPairingKey),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return start }),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL: "https://ntfy.example", TopicKey: testTopicKey,
		}),
	)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		for i := range count {
			runID := domain.RunID(fmt.Sprintf("run-%04d", i))
			stageID := domain.StageID(fmt.Sprintf("stage-%04d", i))
			run := domain.Run{
				ID: runID, ProjectID: "proj-1",
				SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
				Stages: []domain.Stage{{ID: stageID, RunID: runID, Name: "implementation"}},
			}
			if err := tx.PutRun(ctx, run); err != nil {
				return err
			}
			item, err := domain.NewAttentionItem(domain.AttentionItemInput{
				ID: domain.ItemID(fmt.Sprintf("item-%04d", i)), ProjectID: "proj-1",
				Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
				Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
				Reason:            "checks are green and the diff is ready",
				RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss},
				PRHeadSHA:         "cafebabe",
				PRReference:       &domain.PRReference{Repo: "owner/repo", Number: i + 1},
				ItemVersion:       1,
				InterruptionClass: domain.InterruptionPlannedGate,
				ExpiresWhen:       &expires, Status: domain.StatusOpen,
			}, nil)
			if err != nil {
				return err
			}
			if err := storetest.BindSubject(ctx, tx, &item); err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed %d runs: %v", count, err)
	}
	target := domain.RunID(fmt.Sprintf("run-%04d", count/2))
	return service, target
}

func BenchmarkBootstrapAtScale(b *testing.B) {
	ctx := context.Background()
	for _, count := range []int{200, 800} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			service, _ := seedScaleFixture(b, count)
			got, err := service.Bootstrap(ctx)
			if err != nil {
				b.Fatal(err)
			}
			if len(got.Runs) != count || len(got.Tasks) != count || len(got.AttentionItems) != count {
				b.Fatalf("seeded counts = %d/%d/%d, want %d",
					len(got.Runs), len(got.Tasks), len(got.AttentionItems), count)
			}
			for b.Loop() {
				if _, err := service.Bootstrap(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkGetRunAtScale(b *testing.B) {
	ctx := context.Background()
	for _, count := range []int{200, 800} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			service, target := seedScaleFixture(b, count)
			if _, err := service.GetRun(ctx, target); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if _, err := service.GetRun(ctx, target); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
