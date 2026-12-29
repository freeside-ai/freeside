package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

func projectionFixture(t *testing.T, s *Store) automationFixture {
	t.Helper()
	var f automationFixture
	automationOK(t, s.WriteInternal(t.Context(), func(tx *InternalTx) error {
		f = seedAutomation(t, tx, domain.MergeCleanup)
		return nil
	}))
	return f
}

func releaseOccurrence(t *testing.T, s *Store, f automationFixture, release domain.Digest) (domain.Digest, domain.Digest) {
	t.Helper()
	ctx := t.Context()
	var id, pin domain.Digest
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		scope := f.pin.Holder.Scope
		control, err := tx.AutomationControl(ctx, scope)
		automationOK(t, err)
		control.Revision++
		control.Source = nil
		automationOK(t, tx.SetAutomationControl(ctx, control))
		p, err := tx.LastAutomationSnapshot(ctx, scope)
		automationOK(t, err)
		p.Revision++
		p.Guidance = nil
		p.Evaluator = release
		automationOK(t, tx.AcceptAutomationSnapshot(ctx, p))
		policy := guidancetest.Policy(t, p, nil)
		policy.Integration = cp.Integration
		automationOK(t, tx.EnrollGuidance(ctx, policy))
		g, err := tx.guidanceState(ctx, scope)
		automationOK(t, err)
		c := guidancetest.Export(scope.Role, "a", "")
		root := "../cleanupprojection/testdata/upstream"
		upstream, err := os.OpenRoot(root)
		automationOK(t, err)
		defer func() { _ = upstream.Close() }()
		raw, err := upstream.ReadFile("vectors.json")
		automationOK(t, err)
		vectors := map[string]string{}
		automationOK(t, json.Unmarshal(raw, &vectors))
		c.Files = map[string][]byte{}
		for name, body := range vectors {
			c.Files[name] = []byte(body)
		}
		for _, name := range []string{"SKILL.md", "export/manifest.tsv", "export/guidance/tracker-projection.md", "export/guidance/tracker-reconciliation.md", "export/evaluators/tracker-units.awk", "export/evaluators/unit-dependencies.awk", "export/evaluators/tracker-refresh.awk"} {
			c.Files[name], err = upstream.ReadFile(name)
			automationOK(t, err)
		}
		guidance, err := policy.Verify(c, g.observation.Boundary)
		automationOK(t, err)
		automationOK(t, g.publish(ctx, tx, c, guidance, nil, nil))
		current, err := tx.LastAutomationSnapshot(ctx, scope)
		automationOK(t, err)
		pin = automationID(t, current)
		o := f.occurrence
		merge := *o.Event.Merge
		o.Event.ID = strconv.FormatInt(current.Revision, 10)
		o.Event.PR += int(current.Revision)
		merge.PRNumber = o.Event.PR
		o.Event.Merge = &merge
		o.Snapshot = pin
		automationOK(t, tx.ObserveAutomation(ctx, o.Event, nil))
		id, err = tx.BeginAutomation(ctx, o)
		return err
	}))
	return id, pin
}

func projectionInput() cp.Input {
	return cp.Input{Repository: "owner/repo", Tracker: 18, Text: "## Status\n\n\x60\x60\x60mermaid\nflowchart LR\n    i17[\"#17 Work\"]\n\x60\x60\x60\n\n- **Startable now:** #17.\n\n## Units\n\n- [ ] #17\n", Units: []cp.Unit{{Issue: cp.Issue{Key: "owner/repo#17", State: cp.Merged}, Node: "i17", Ref: "#17"}}}
}

func TestProjectionPinRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, pin := range []domain.Digest{cp.Integration, cp.Interpreter} {
		s := openTemplateStore(t, Options{})
		f := projectionFixture(t, s)
		id, _ := releaseOccurrence(t, s, f, cp.Release)
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.RevokeAutomation(ctx, pin, f.pin.Build, time.Now().UTC())
		}))
		if _, err := s.ProjectCleanup(ctx, id, projectionInput(), ""); !errors.Is(err, domain.ErrAutomationDenied) {
			t.Fatal("accepted revoked pin", err)
		}
	}
}

func TestProjectionRechecksAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	f := projectionFixture(t, s)
	in := projectionInput()
	id, _ := releaseOccurrence(t, s, f, cp.Release)
	for i := range 2 {
		wrong := in
		if i == 0 {
			wrong.Tracker++
		} else {
			wrong.Text += "changed"
		}
		digest, err := wrong.Digest()
		automationOK(t, err)
		a, err := s.projectCleanup(ctx, id, in, "", func(context.Context, cp.Input) (cp.Advice, error) {
			return cp.Advice{Input: digest, Text: "wrong tracker"}, nil
		})
		if !errors.Is(err, ErrStaleWrite) || a != (cp.Advice{}) {
			t.Fatal("accepted stale result", err)
		}
	}
	if len(receipts(t, s, id)) != 2 {
		t.Fatal("lost prior refusal")
	}
	revoked := false
	a, err := s.projectCleanup(ctx, id, in, "", func(ctx context.Context, input cp.Input) (cp.Advice, error) {
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.RevokeAutomation(ctx, cp.Release, f.pin.Build, time.Now().UTC())
		}))
		revoked = true
		digest, err := input.Digest()
		return cp.Advice{Input: digest, Text: "too late"}, err
	})
	if !revoked || !errors.Is(err, domain.ErrAutomationDenied) || a != (cp.Advice{}) {
		t.Fatal("accepted revoked release", err)
	}
}

func receipts(t *testing.T, s *Store, id domain.Digest) []projectionReceipt {
	t.Helper()
	var receipts []projectionReceipt
	automationOK(t, s.Read(t.Context(), func(tx *ReadTx) error {
		vault, err := tx.guidanceVault(t.Context())
		automationOK(t, err)
		dir := filepath.Join(string(vault), "projections", contentaddr.Hex(string(id)))
		entries, err := os.ReadDir(dir)
		automationOK(t, err)
		root, err := os.OpenRoot(dir)
		automationOK(t, err)
		defer func() { _ = root.Close() }()
		for _, entry := range entries {
			body, err := root.ReadFile(entry.Name())
			automationOK(t, err)
			if contentaddr.Hex(contentaddr.Sum(body)) != entry.Name() {
				t.Fatal("receipt hash")
			}
			var r projectionReceipt
			automationOK(t, json.Unmarshal(body, &r))
			receipts = append(receipts, r)
		}
		return nil
	}))
	return receipts
}

func TestProjectionRequiresEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	f := projectionFixture(t, s)
	id, _ := releaseOccurrence(t, s, f, cp.Release)
	in := projectionInput()
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		v, err := tx.guidanceVault(ctx)
		automationOK(t, err)
		return os.WriteFile(filepath.Join(string(v), "projections"), []byte("occupied"), 0o600)
	}))
	ran := false
	result, err := s.projectCleanup(ctx, id, in, "", func(_ context.Context, input cp.Input) (cp.Advice, error) {
		ran = true
		digest, err := input.Digest()
		return cp.Advice{Input: digest, Text: input.Text, Report: "unchanged"}, err
	})
	if !ran || err == nil || result != (cp.Advice{}) {
		t.Fatal("advice without receipt", err)
	}
}
