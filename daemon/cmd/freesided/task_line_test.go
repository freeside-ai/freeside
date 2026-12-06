package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func runTaskLine(t *testing.T, ctx context.Context, args ...string) (taskLineResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runTaskLineCommand(ctx, args, &stdout, io.Discard)
	var result taskLineResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

func TestTaskLineCommandRefusals(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	task := string(seedReviewedRun(t, st, "run-line").TaskID)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	const pasted = "sk-ant-oat01 fixture not a token"
	for name, args := range map[string][]string{
		"no db":               {"-task", task, "-role", "reviewer", "-clear"},
		"no task":             {"-db", dbPath, "-role", "reviewer", "-clear"},
		"no role":             {"-db", dbPath, "-task", task, "-clear"},
		"neither":             {"-db", dbPath, "-task", task, "-role", "reviewer"},
		"both":                {"-db", dbPath, "-task", task, "-role", "reviewer", "-enrollment", "enroll-codex", "-model", "gpt-5.1-codex", "-effort", "high", "-clear"},
		"positional":          {"-db", dbPath, "-task", task, "-role", "reviewer", "-clear", pasted},
		"ineligible role":     {"-db", dbPath, "-task", task, "-role", "shadow_reviewer", "-enrollment", "enroll-codex", "-model", "gpt-5.1-codex", "-effort", "high"},
		"unknown role":        {"-db", dbPath, "-task", task, "-role", pasted, "-enrollment", "enroll-codex", "-model", "gpt-5.1-codex", "-effort", "high"},
		"malformed selection": {"-db", dbPath, "-task", task, "-role", "reviewer", "-enrollment", pasted, "-model", "m", "-effort", "high"},
		"partial selection":   {"-db", dbPath, "-task", task, "-role", "reviewer", "-enrollment", "enroll-codex", "-model", "gpt-5.1-codex"},
		"unknown task":        {"-db", dbPath, "-task", "task-missing", "-role", "reviewer", "-enrollment", "enroll-codex", "-model", "gpt-5.1-codex", "-effort", "high"},
		"a missing db file":   {"-db", dbPath + ".missing", "-task", task, "-role", "reviewer", "-clear"},
	} {
		_, err := runTaskLine(t, t.Context(), args...)
		if err == nil {
			t.Errorf("%s: task-line succeeded", name)
		} else if strings.Contains(err.Error(), pasted) {
			t.Errorf("%s: the refusal repeats the request text: %v", name, err)
		}
	}
}
