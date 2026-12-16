package cordon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const codexDownloadName = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef--codex-package-aarch64-apple-darwin.tar.gz"

var approvedCodex = []byte("#!/bin/sh\necho codex-cli 0.177.4\n")

type packageEntry struct {
	name     string
	typeflag byte
	body     []byte
	link     string
}

func file(name string, body []byte) packageEntry {
	return packageEntry{name: name, typeflag: tar.TypeReg, body: body}
}

func codexPackage(t *testing.T, entries ...packageEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: 0o755, Size: int64(len(e.body)), Linkname: e.link}
		if e.typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body); err != nil && hdr.Size > 0 {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func goodCodexPackage(t *testing.T) []byte {
	t.Helper()
	return codexPackage(t,
		packageEntry{name: "bin/", typeflag: tar.TypeDir},
		file("bin/codex", approvedCodex),
		file("bin/codex-exec-server", []byte("a helper")),
		file("codex-package.json", []byte(`{"version":"0.177.4"}`)),
	)
}

func homebrewDownloads(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, "Library", "Caches", "Homebrew", "downloads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

type cachedCodexHost struct {
	root, home, state string
	cfg               Config
}

func newCachedCodexHost(t *testing.T) cachedCodexHost {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := cachedCodexHost{root: root, home: filepath.Join(root, "home"), state: filepath.Join(root, "Application Support")}
	for _, dir := range []string{h.home, h.state, filepath.Join(root, "Code"), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	agent := filepath.Join(root, "bin", "claude")
	execfixture.Write(t, agent, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	agentPin, err := fileSHA256(agent)
	if err != nil {
		t.Fatal(err)
	}
	h.cfg, err = NewDaemonConfig(BackendConfig{
		AgentCLI: agent, AgentCLISHA256: agentPin, Projects: filepath.Join(root, "Code"),
		CodexCLI:       filepath.Join(root, "Caskroom", "codex", "0.177.4", "codex"),
		CodexCLISHA256: digestOf(approvedCodex),
		StallLimit:     DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
	}, Account{Home: h.home, UserTemp: root, UserCache: root}, h.state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestFullRecoversCodexFromTheHomebrewDownloadCacheAfterLocalSourcesFail(t *testing.T) {
	h := newCachedCodexHost(t)
	path := filepath.Join(h.root, "path")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path)
	execfixture.Write(t, filepath.Join(path, "codex"), []byte("#!/bin/sh\necho codex-cli 0.178.0\n"), 0o700)
	if err := os.WriteFile(filepath.Join(homebrewDownloads(t, h.home), codexDownloadName), goodCodexPackage(t), 0o600); err != nil {
		t.Fatal(err)
	}
	b := fakeBackend(t, h.cfg, &fakeLauncher{host: newFakeHost(), script: passingProbe})

	var f *ConformanceFailure
	if err := b.checkLaunchPins(t.Context()); !errors.As(err, &f) || f.Check != CheckCodexCLIPin {
		t.Fatalf("launch pin check = %v, want the Codex pin unproven without reading the cache", err)
	}
	if _, err := os.Lstat(h.cfg.CodexCLI); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the launch path staged Codex: %v", err)
	}

	err := testSuite(t, b, WithConformanceRecorder(&fakeRecorder{})).Full(t.Context())
	if errors.As(err, &f) && f.Check == CheckCodexCLIPin {
		t.Fatalf("Full = %v, want the cached package to restore the Codex pin", err)
	}
	if got, err := fileSHA256(h.cfg.CodexCLI); err != nil || got != h.cfg.CodexCLISHA256 {
		t.Fatalf("retained digest = %q, %v", got, err)
	}
	if info, err := os.Stat(h.cfg.CodexCLI); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("retained executable = %v, %v", info, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(h.cfg.CodexCLI)); err != nil || len(entries) != 1 {
		t.Fatalf("retained directory holds %v, %v; want only the executable", entries, err)
	}
	if pins := b.Pins(); pins.CodexCLI != filepath.Join(h.root, "Caskroom", "codex", "0.177.4", "codex") ||
		pins.CodexCLISHA256 != h.cfg.CodexCLISHA256 {
		t.Fatalf("running pins = %+v, want the configured source and digest", pins)
	}
}

func TestCodexCacheRecoveryRefusesWhatItCannotVerify(t *testing.T) {
	t.Parallel()
	wrong := []byte("#!/bin/sh\necho unapproved\n")
	good := func(t *testing.T) []byte { return goodCodexPackage(t) }
	cases := map[string]struct {
		download func(t *testing.T) []byte
		place    func(t *testing.T, downloads string, body []byte)
		limits   func(*codexCacheLimits)
		cancel   bool
	}{
		"wrong executable": {download: func(t *testing.T) []byte { return codexPackage(t, file("bin/codex", wrong)) }},
		"no executable":    {download: func(t *testing.T) []byte { return codexPackage(t, file("bin/codex-exec-server", approvedCodex)) }},
		"symlink after the executable": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("bin/codex", approvedCodex), packageEntry{name: "bin/rg", typeflag: tar.TypeSymlink, link: "/etc/passwd"})
		}},
		"hard link": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("bin/codex", approvedCodex), packageEntry{name: "bin/codex2", typeflag: tar.TypeLink, link: "bin/codex"})
		}},
		"fifo entry": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("bin/codex", approvedCodex), packageEntry{name: "pipe", typeflag: tar.TypeFifo})
		}},
		"escaping name after the executable": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("bin/codex", approvedCodex), file("../outside", []byte("x")))
		}},
		"absolute name": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("/bin/codex", approvedCodex))
		}},
		"duplicate executable": {download: func(t *testing.T) []byte {
			return codexPackage(t, file("bin/codex", approvedCodex), file("./bin/codex", wrong))
		}},
		"truncated download": {download: func(t *testing.T) []byte {
			body := good(t)
			return body[:len(body)-12]
		}},
		"corrupt gzip trailer": {download: func(t *testing.T) []byte {
			body := bytes.Clone(good(t))
			body[len(body)-6] ^= 0xff
			return body
		}},
		"data after the archive's end": {download: func(t *testing.T) []byte {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			tw := tar.NewWriter(gz)
			_ = tw.WriteHeader(&tar.Header{Name: "bin/codex", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(approvedCodex))})
			_, _ = tw.Write(approvedCodex)
			_ = tw.Close()
			_, _ = gz.Write([]byte("smuggled"))
			_ = gz.Close()
			return buf.Bytes()
		}},
		"one end block after zero data": {download: func(t *testing.T) []byte {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			tw := tar.NewWriter(gz)
			_ = tw.WriteHeader(&tar.Header{Name: "bin/codex", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(approvedCodex))})
			_, _ = tw.Write(approvedCodex)
			_ = tw.WriteHeader(&tar.Header{Name: "zeros", Typeflag: tar.TypeReg, Mode: 0o644, Size: tarEndOfArchive})
			_, _ = tw.Write(make([]byte, tarEndOfArchive))
			_ = tw.Flush()
			_, _ = gz.Write(make([]byte, tarEndOfArchive/2))
			_ = gz.Close()
			return buf.Bytes()
		}},
		"incomplete download": {
			download: good,
			place: func(t *testing.T, downloads string, body []byte) {
				if err := os.WriteFile(filepath.Join(downloads, codexDownloadName+".incomplete"), body, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		"download is a link": {
			download: good,
			place: func(t *testing.T, downloads string, body []byte) {
				target := filepath.Join(t.TempDir(), "elsewhere.tar.gz")
				if err := os.WriteFile(target, body, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(downloads, codexDownloadName)); err != nil {
					t.Fatal(err)
				}
			},
		},
		"download is a fifo": {
			download: good,
			place: func(t *testing.T, downloads string, _ []byte) {
				if err := syscall.Mkfifo(filepath.Join(downloads, codexDownloadName), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		"downloads directory is a link": {
			download: good,
			place: func(t *testing.T, downloads string, body []byte) {
				elsewhere := t.TempDir()
				if err := os.WriteFile(filepath.Join(elsewhere, codexDownloadName), body, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(downloads); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(elsewhere, downloads); err != nil {
					t.Fatal(err)
				}
			},
		},
		"download over the size limit":  {download: good, limits: func(l *codexCacheLimits) { l.archive = 64 }},
		"expansion over the limit":      {download: good, limits: func(l *codexCacheLimits) { l.expanded = 16 }},
		"too many entries":              {download: good, limits: func(l *codexCacheLimits) { l.entries = 2 }},
		"too many files in the cache":   {download: good, limits: func(l *codexCacheLimits) { l.listed = 0 }},
		"executable over the CLI limit": {download: good, limits: func(l *codexCacheLimits) { l.executable = 8 }},
		"canceled read":                 {download: good, cancel: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCachedCodexHost(t)
			downloads := homebrewDownloads(t, h.home)
			body := tc.download(t)
			if tc.place != nil {
				tc.place(t, downloads, body)
			} else if err := os.WriteFile(filepath.Join(downloads, codexDownloadName), body, 0o600); err != nil {
				t.Fatal(err)
			}
			working := filepath.Join(filepath.Dir(filepath.Dir(h.cfg.CodexCLI)), strings.Repeat("c", 64), "codex")
			if err := os.MkdirAll(filepath.Dir(working), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(working, []byte("an earlier approved build"), 0o600); err != nil {
				t.Fatal(err)
			}
			limits := defaultCodexCacheLimits()
			if tc.limits != nil {
				tc.limits(&limits)
			}
			ctx := t.Context()
			if tc.cancel {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			if err := h.cfg.retainCodexFromCache(ctx, limits); err == nil {
				t.Fatal("recovery accepted a package it could not verify")
			}
			if _, err := os.Lstat(h.cfg.CodexCLI); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unverified bytes reached the retained path: %v", err)
			}
			if entries, err := os.ReadDir(filepath.Dir(h.cfg.CodexCLI)); err == nil && len(entries) != 0 {
				t.Fatalf("staging left %v behind", entries)
			}
			if got, err := os.ReadFile(working); err != nil || string(got) != "an earlier approved build" { //nolint:gosec // G304: a test fixture
				t.Fatalf("an earlier retained build changed: %q, %v", got, err)
			}
		})
	}
}

func TestCodexCacheRecoveryKeepsAWorkingCopyAndConcurrentRepairs(t *testing.T) {
	t.Parallel()
	h := newCachedCodexHost(t)
	downloads := homebrewDownloads(t, h.home)
	if err := os.WriteFile(filepath.Join(downloads, codexDownloadName), goodCodexPackage(t), 0o600); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(codexDownloadName, "0123", "4567", 1)
	if err := os.WriteFile(filepath.Join(downloads, other), codexPackage(t, file("bin/codex", []byte("0.178.0"))), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { errs[i] = h.cfg.retainCodexFromCache(t.Context(), defaultCodexCacheLimits()) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("a concurrent repair failed: %v", err)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(h.cfg.CodexCLI)); err != nil || len(entries) != 1 {
		t.Fatalf("retained directory holds %v, %v; want only the executable", entries, err)
	}
	if err := os.WriteFile(filepath.Join(downloads, codexDownloadName), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.cfg.checkCodexPin(t.Context(), true); err != nil {
		t.Fatalf("a good retained copy failed its check: %v", err)
	}
	if got, err := fileSHA256(h.cfg.CodexCLI); err != nil || got != h.cfg.CodexCLISHA256 {
		t.Fatalf("retained digest = %q, %v", got, err)
	}
}
