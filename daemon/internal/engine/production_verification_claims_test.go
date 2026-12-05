package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHostRefusedVerificationEvidenceConvergesOnReplay(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	recordedAt := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	binding := productionBinding{image: admitted, export: domain.ExecutionExport{RecordedAt: recordedAt}}
	task := productionPublicationTask{RunID: "run-host-refused", VerificationID: "inv-verification"}
	unavailable := &hostVerificationUnavailable{refusal: errors.New("no executor admitted")}
	approved := map[domain.Digest]bool{admitted.RecipeDigest: true}
	first, err := hostVerificationRefusedVerification(task, binding, strings.Repeat("c", 40), unavailable, approved)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := hostVerificationRefusedVerification(task, binding, strings.Repeat("c", 40), unavailable, approved)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, replay) {
		t.Fatalf("a replayed host refusal differs:\n%+v\n%+v", first.Evidence[0].Artifact, replay.Evidence[0].Artifact)
	}
	if got := first.Evidence[0].Artifact.Metadata.CreatedAt; !got.Equal(recordedAt) {
		t.Fatalf("evidence created at %s, want the export's %s", got, recordedAt)
	}
}

func TestReentryHistoryRefusalStopsWithTheRefusalLine(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{HeadSHA: strings.Repeat("d", 40)}
	base := strings.Repeat("e", 40)
	refused := &selfCheckHistoryRefused{argv0: "git-log-check"}
	reason, stops := reentryHistoryRefusedReason(task, base, fmt.Errorf("verify: %w", refused))
	if !stops || !strings.Contains(reason, selfCheckHistoryRefusedLine(refused)) ||
		!strings.Contains(reason, task.HeadSHA) || !strings.Contains(reason, base) {
		t.Fatalf("reentry history refusal = %q, %t; want a stop naming the refusal line, head, and base", reason, stops)
	}
	if reason, stops := reentryHistoryRefusedReason(task, base, errors.New("room failed")); stops || reason != "" {
		t.Fatalf("another error = %q, %t; want no stop", reason, stops)
	}
}
