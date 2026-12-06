package cordon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
)

// TestReadLiveTranscriptReadsARunningWritersRange shows the daemon reads
// any byte range of a running writer's transcript, bounded by maxBytes,
// and an offset at or past its end reads nothing.
func TestReadLiveTranscriptReadsARunningWritersRange(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		wrote, release := make(chan struct{}), make(chan struct{})
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			_, _ = io.WriteString(spec.stdout, "{\"a\":1}\n{\"b\":2}\n")
			close(wrote)
			<-release
			p.exit(0)
		}})
		done := launchInBackground(t, b, request("run-live"))
		<-wrote
		ctx := t.Context()
		for _, c := range []struct {
			offset int64
			max    int
			want   string
		}{
			{0, 1 << 20, "{\"a\":1}\n{\"b\":2}\n"},
			{8, 3, "{\"b"},
			{16, 1 << 20, ""},
			{99, 1 << 20, ""},
		} {
			got, err := b.ReadLiveTranscript(ctx, "run-live", c.offset, c.max)
			if err != nil || string(got) != c.want {
				t.Errorf("ReadLiveTranscript(%d, %d) = %q, %v; want %q", c.offset, c.max, got, err, c.want)
			}
		}
		close(release)
		if out := <-done; out.err != nil {
			t.Fatalf("Launch: %v", out.err)
		}
	})
}

// TestReadLiveTranscriptBeforeTheWriterStarts shows a run with no
// directory is ErrNoRun, and one whose request or transcript doesn't exist
// yet reads as nothing.
func TestReadLiveTranscriptBeforeTheWriterStarts(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		b := launched(t, cfg, "run-done", agentWriting(0, func(string) {}))
		if _, err := b.ReadLiveTranscript(ctx, "run-none", 0, 1); !errors.Is(err, ErrNoRun) {
			t.Errorf("an unknown run = %v, want ErrNoRun", err)
		}
		if err := os.MkdirAll(layoutFor(cfg.RunsRoot, "run-claimed").dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := b.ReadLiveTranscript(ctx, "run-claimed", 0, 1); err != nil || len(got) != 0 {
			t.Errorf("a run with no request = %q, %v; want nothing", got, err)
		}
		if err := os.Remove(layoutFor(cfg.RunsRoot, "run-done").transcript); err != nil {
			t.Fatal(err)
		}
		if got, err := b.ReadLiveTranscript(ctx, "run-done", 0, 1); err != nil || len(got) != 0 {
			t.Errorf("a writer with no transcript = %q, %v; want nothing", got, err)
		}
		for _, c := range []struct {
			offset int64
			max    int
		}{{-1, 1}, {0, 0}} {
			if _, err := b.ReadLiveTranscript(ctx, "run-done", c.offset, c.max); err == nil {
				t.Errorf("ReadLiveTranscript(%d, %d) read", c.offset, c.max)
			}
		}
	})
}

func TestReadLiveTranscriptReadsAnEndedWritersTranscriptTheSame(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b := launched(t, cfg, "run-ended", agentWriting(0, func(string) {}))
		got, err := b.ReadLiveTranscript(t.Context(), "run-ended", 0, 1<<20)
		if want := "{\"type\":\"result\"}\n"; err != nil || string(got) != want {
			t.Fatalf("ReadLiveTranscript of an ended writer = %q, %v; want %q", got, err, want)
		}
	})
}

// TestReadLiveTranscriptRefusesAnythingButAWritersTranscript shows the
// read refuses a check's run, and a symlink, a directory, or a FIFO in
// place of the transcript, without blocking on the FIFO.
func TestReadLiveTranscriptRefusesAnythingButAWritersTranscript(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		host := newFakeHost()
		checks := fakeBackend(t, cfg, &fakeLauncher{host: host, script: checkWriting("out\n", "", 0)})
		if _, err := checks.Check(ctx, checkRequest("check-live")); err != nil {
			t.Fatalf("Check: %v", err)
		}
		if got, err := checks.ReadLiveTranscript(ctx, "check-live", 0, 1<<20); err == nil {
			t.Errorf("a check's run read %q", got)
		}
		b := launched(t, cfg, "run-planted", agentWriting(0, func(string) {}))
		transcript := layoutFor(cfg.RunsRoot, "run-planted").transcript
		elsewhere := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.WriteFile(elsewhere, []byte("not the transcript\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, plant := range map[string]func() error{
			"symlink":   func() error { return os.Symlink(elsewhere, transcript) },
			"directory": func() error { return os.Mkdir(transcript, 0o700) },
			"fifo":      func() error { return syscall.Mkfifo(transcript, 0o600) },
		} {
			if err := os.RemoveAll(transcript); err != nil {
				t.Fatal(err)
			}
			if err := plant(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got, err := b.ReadLiveTranscript(ctx, "run-planted", 0, 1<<20); err == nil {
				t.Errorf("a %s at the transcript read %q", name, got)
			}
		}
	})
}
