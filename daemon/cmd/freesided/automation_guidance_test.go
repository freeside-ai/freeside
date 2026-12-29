package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestGuidanceCommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "freeside.db")
	s := storetest.Open(t, path, store.Options{})
	var policy sg.Policy
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: domain.LandApprovedPRs}, OwnerID: 2, Operator: "op", Installation: "machine", Generation: 1, AppID: 4, BotID: 5, AppInstallationID: 6}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: "p", RepositoryID: 1, Repo: "owner/repo"}); err != nil {
			return err
		}
		if err := tx.SetAutomationControl(ctx, domain.AutomationControl{Designation: h, Consent: h, Revision: 1}); err != nil {
			return err
		}
		policy = guidancetest.Policy(t, storetest.GuidanceBase(t, tx, h), nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	run := func(action string) error {
		out.Reset()
		return runGuidance(ctx, []string{"-db", path, "-project", "p", "-repository-id", "1", "-role", "land-approved-prs", action}, bytes.NewReader(data), &out, guidancetest.Fetch("a", "private sentinel"))
	}
	if !errors.Is(run("refresh"), domain.ErrAutomationDenied) {
		t.Fatal("read before enrollment")
	}
	for _, action := range []string{"enroll", "refresh", "inspect"} {
		if err := run(action); err != nil {
			t.Fatal(action, err)
		}
		if bytes.Contains(out.Bytes(), []byte("private")) || bytes.Contains(out.Bytes(), []byte("github.com")) {
			t.Fatal("leaked source")
		}
	}
	if !bytes.Contains(out.Bytes(), []byte(`"Freshness":"current"`)) {
		t.Fatal(out.String())
	}
	if !errors.Is(run("enroll"), domain.ErrAutomationDenied) {
		t.Fatal("replaced policy")
	}
}
