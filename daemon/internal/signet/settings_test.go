package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestHTTPSettingsGolden pins the GET /settings wire shape: instance and
// project records in project id order, every section of each scope in
// declaration order, set sections with their value and metadata (object,
// string array, bare string), and unset sections with explicit nulls.
func TestHTTPSettingsGolden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	setAt := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	digest := "sha256:" + strings.Repeat("a", 64)

	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		// Set object and bare-string instance sections, and set then clear an
		// optional section so the folded record carries revision 4 with
		// judgment unset.
		for i, in := range []domain.InstanceSettingsInput{
			{Section: domain.InstanceSectionHostTools, Value: json.RawMessage(`{"container":"/usr/local/bin/container"}`), SetBy: "cli:operator"},
			{Section: domain.InstanceSectionSeedRoot, Value: json.RawMessage(`"/rig/seed"`), SetBy: "cli:operator"},
			{Section: domain.InstanceSectionJudgment, Value: json.RawMessage(`{"claude_bin":"/usr/local/bin/claude","claude_sha256":"abc123","publication_author_prompt":"/prompts/author.md"}`), SetBy: "cli:operator"},
			{Section: domain.InstanceSectionJudgment, Value: nil, SetBy: "cli:operator"},
		} {
			if _, err := tx.AppendInstanceSettingsRevision(ctx, in, setAt.Add(time.Duration(i)*time.Minute)); err != nil {
				return err
			}
		}
		// Write project-widgets before project-alpha to verify project id order.
		for i, in := range []domain.ProjectSettingsInput{
			{ProjectID: "project-widgets", Section: domain.ProjectSectionRepository, Value: json.RawMessage(`{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`), SetBy: "cli:operator"},
			{ProjectID: "project-widgets", Section: domain.ProjectSectionAllowedPaths, Value: json.RawMessage(`["src/**","docs/**"]`), SetBy: "cli:operator"},
			{ProjectID: "project-widgets", Section: domain.ProjectSectionApprovedRecipe, Value: json.RawMessage(`"` + digest + `"`), SetBy: "cli:operator"},
			{ProjectID: "project-alpha", Section: domain.ProjectSectionEnabled, Value: json.RawMessage(`{"enabled":true}`), SetBy: "cli:operator"},
		} {
			if _, err := tx.AppendProjectSettingsRevision(ctx, in, setAt.Add(time.Duration(10+i)*time.Minute)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	response := authenticatedRequest(t, handler, http.MethodGet, "/settings", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /settings status = %d body=%s", response.Code, response.Body.Bytes())
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, response.Body.Bytes(), "", "  "); err != nil {
		t.Fatalf("indent GET /settings body: %v", err)
	}
	golden.Assert(t, "settings", indented.Bytes())
}

// TestHTTPSettingsEmptyStore returns instance revision 0 with every instance
// section unset, an empty projects array (never null), and writes nothing.
func TestHTTPSettingsEmptyStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)

	before, err := f.store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	response := authenticatedRequest(t, handler, http.MethodGet, "/settings", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /settings status = %d body=%s", response.Code, response.Body.Bytes())
	}
	if strings.Contains(response.Body.String(), `"projects":null`) {
		t.Fatalf("empty store returned null projects: %s", response.Body.String())
	}
	var snapshot signet.SettingsSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if snapshot.AsOfRevision != before.Revision {
		t.Fatalf("as_of_revision = %d, want %d", snapshot.AsOfRevision, before.Revision)
	}
	if snapshot.Instance.Revision != 0 || len(snapshot.Projects) != 0 {
		t.Fatalf("empty snapshot = instance rev %d, %d projects; want 0 and 0",
			snapshot.Instance.Revision, len(snapshot.Projects))
	}
	if len(snapshot.Instance.Sections) != len(domain.AllInstanceSettingsSections) {
		t.Fatalf("instance sections = %d, want %d", len(snapshot.Instance.Sections), len(domain.AllInstanceSettingsSections))
	}
	for i, section := range domain.AllInstanceSettingsSections {
		got := snapshot.Instance.Sections[i]
		if got.Section != string(section) || got.Value != nil || got.SetBy != nil || got.SetAt != nil || got.SetRevision != nil {
			t.Errorf("section[%d] = %+v, want unset %q", i, got, section)
		}
	}
	after, err := f.store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("GET /settings mutated server state from %+v to %+v", before, after)
	}
}

// TestHTTPSettingsReadsGateRefusedValues verifies that GET /settings runs no
// settings gate: values that pass domain shape validation but that
// daemoncompose.CheckInstanceSettingsSection and CheckProjectSettingsSection
// refuse still read back verbatim.
func TestHTTPSettingsReadsGateRefusedValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	setAt := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

	// review.auth_mode "unsupported_mode" passes domain.validateReviewSettings
	// (non-empty) but is refused by daemoncompose.CheckInstanceSettingsSection
	// (not in ReviewAuthModes). allowed_paths ["**"] passes
	// domain.ProjectSettings.ValidateSection but is refused by
	// daemoncompose.CheckProjectSettingsSection (engine.ExplicitAllowedPaths).
	const (
		refusedReview = `{"input_root":"/review","auth_mode":"unsupported_mode","auth_snapshot":"/review/auth.json","instructions":"/review/AGENTS.md"}`
		refusedPaths  = `["**"]`
	)
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionReview, Value: json.RawMessage(refusedReview), SetBy: "cli:operator",
		}, setAt); err != nil {
			return err
		}
		_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-gated", Section: domain.ProjectSectionAllowedPaths,
			Value: json.RawMessage(refusedPaths), SetBy: "cli:operator",
		}, setAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	response := authenticatedRequest(t, handler, http.MethodGet, "/settings", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /settings status = %d body=%s, want 200", response.Code, response.Body.Bytes())
	}
	var snapshot signet.SettingsSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	var gotReview, gotPaths string
	for _, s := range snapshot.Instance.Sections {
		if s.Section == string(domain.InstanceSectionReview) && s.Value != nil {
			gotReview = string(*s.Value)
		}
	}
	if gotReview != refusedReview {
		t.Fatalf("review value = %q, want %q", gotReview, refusedReview)
	}
	if len(snapshot.Projects) != 1 || snapshot.Projects[0].ProjectID != "project-gated" {
		t.Fatalf("projects = %+v, want [project-gated]", snapshot.Projects)
	}
	for _, s := range snapshot.Projects[0].Sections {
		if s.Section == string(domain.ProjectSectionAllowedPaths) && s.Value != nil {
			gotPaths = string(*s.Value)
		}
	}
	if gotPaths != refusedPaths {
		t.Fatalf("allowed_paths value = %q, want %q", gotPaths, refusedPaths)
	}
}
