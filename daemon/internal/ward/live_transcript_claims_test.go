package ward

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func liveTranscriptClaimsRun(t *testing.T, path string, offset int64, maxBytes int) (string, int) {
	t.Helper()
	argv := liveTranscriptReadArgv(offset, maxBytes)
	argv[4] = path
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the fixed read script against a test-owned path
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("read script did not exit on its own: %v", ctx.Err())
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	default:
		t.Fatal(err)
		return "", -1
	}
}

func TestLiveTranscriptReadScriptReadsOnlyARegularFileFromTheDaemonsOffset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	regular := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(regular, []byte("abcdefgh"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		path     string
		offset   int64
		maxBytes int
		out      string
		exit     int
	}{
		{"regular-from-offset-under-cap", regular, 2, 3, "cde", 0},
		{"regular-to-end", regular, 6, 100, "gh", 0},
		{"missing-reads-empty", filepath.Join(dir, "absent.jsonl"), 0, 100, "", 0},
		{"symbolic-link-refused", link, 0, 100, "", 3},
		{"directory-refused", dir, 0, 100, "", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, exit := liveTranscriptClaimsRun(t, tc.path, tc.offset, tc.maxBytes)
			if out != tc.out || exit != tc.exit {
				t.Errorf("read = %q exit %d, want %q exit %d", out, exit, tc.out, tc.exit)
			}
		})
	}
}
