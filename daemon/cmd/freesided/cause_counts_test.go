package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCauseCountsCommandRefusesBadArguments(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "cause-counts.db")
	seedTemplateStore(t, dbPath)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"unknown project": {[]string{"-db", dbPath, "-project", "proj-2"}, `unknown project "proj-2"`},
		"missing db":      {[]string{}, "-db is required"},
		"zero period":     {[]string{"-db", dbPath, "-period", "0s"}, "-period must be positive"},
		"bad end":         {[]string{"-db", dbPath, "-end", "tomorrow"}, "-end:"},
		"positional":      {[]string{"-db", dbPath, "extra"}, "unexpected positional arguments"},
	} {
		var stdout bytes.Buffer
		err := runCauseCountsCommand(context.Background(), tc.args, &stdout, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
		if name == "unknown project" && !errors.Is(err, store.ErrNotFound) {
			t.Errorf("unknown project error %v does not wrap store.ErrNotFound", err)
		}
		if stdout.Len() != 0 {
			t.Errorf("%s: printed %q", name, stdout.String())
		}
	}
}
