package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func notReadyGate(checks ...domain.ProjectReadinessCheck) ProjectReadinessGate {
	return func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) error {
		refusal := &domain.ProjectNotReadyError{ProjectID: project}
		for _, check := range checks {
			refusal.NotPassed = append(refusal.NotPassed, domain.ProjectReadinessResult{
				Check: check, Status: domain.ProjectReadinessFailed, Detail: "broken for the test",
			})
		}
		return refusal
	}
}

func TestProjectNotReadyErrorNamesTheChecks(t *testing.T) {
	t.Parallel()
	err := notReadyGate(domain.ProjectReadinessTrustProfile, domain.ProjectReadinessWriterImage)(
		t.Context(), nil, "project-1")
	for _, want := range []string{"project-1", "trust_profile failed", "writer_image failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}
	missing := &domain.ProjectNotReadyError{ProjectID: "project-1", Reason: "not yet evaluated"}
	if missing.OnlyNotPassed(domain.ProjectReadinessWriterImage) {
		t.Fatal("a refusal with no record waived writer_image")
	}
	if requireProjectReady(t.Context(), nil, nil, "project-1") != nil {
		t.Fatal("a nil gate refused")
	}
}
