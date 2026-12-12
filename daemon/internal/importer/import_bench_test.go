package importer

import (
	"bytes"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func buildBenchWorkspaceFixture(n int) (baseFiles, workspaceFiles map[string]string, wantChanged int) {
	baseFiles = make(map[string]string, n)
	for i := range n {
		path := fmt.Sprintf("pkg/%02d/sub%02d/file_%04d.go", i%10, (i/10)%10, i)
		baseFiles[path] = fmt.Sprintf("package sub%02d\n\nconst value%04d = %d\n", (i/10)%10, i, i)
	}
	workspaceFiles = maps.Clone(baseFiles)
	modCount := n / 10
	delCount := n / 20
	addCount := n / 20
	for i := range modCount {
		path := fmt.Sprintf("pkg/%02d/sub%02d/file_%04d.go", i%10, (i/10)%10, i)
		workspaceFiles[path] = fmt.Sprintf("package sub%02d\n\nconst value%04d = %d\n", (i/10)%10, i, i+10000)
	}
	for i := modCount; i < modCount+delCount; i++ {
		path := fmt.Sprintf("pkg/%02d/sub%02d/file_%04d.go", i%10, (i/10)%10, i)
		delete(workspaceFiles, path)
	}
	for i := range addCount {
		path := fmt.Sprintf("pkg/%02d/added/new_%04d.go", i%10, i)
		workspaceFiles[path] = fmt.Sprintf("package added\n\nconst added%04d = %d\n", i, i)
	}
	return baseFiles, workspaceFiles, modCount + delCount + addCount
}

func prepareBenchImportFixture(b *testing.B, baseFiles, workspaceFiles map[string]string) (string, string, Options, string) {
	b.Helper()
	repo, base := initBaseRepo(b, baseFiles)
	workspace := writeWorkspaceFiles(b, workspaceFiles)
	handoff := exportWorkspace(b, workspace)
	clone := cloneAtBase(b, repo)
	opts := testImportOptions(base)
	opts.ImportRef = "refs/freeside/imports/bench"
	return handoff, clone, opts, base
}

func BenchmarkImportWorkspace(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			baseFiles, workspaceFiles, wantChanged := buildBenchWorkspaceFixture(n)
			{
				handoff, clone, opts, base := prepareBenchImportFixture(b, baseFiles, workspaceFiles)
				res, err := Import(b.Context(), handoff, clone, opts)
				if err != nil {
					b.Fatalf("verify Import: %v", err)
				}
				if res.CommitSHA == "" || len(res.Findings) != 0 {
					b.Fatalf("verify Import result = %+v", res)
				}
				if len(res.Changes) != wantChanged {
					b.Fatalf("verify changes = %d, want %d", len(res.Changes), wantChanged)
				}
				diff := rungit(b, clone, "diff", "--name-only", base, res.CommitSHA)
				if diff == "" {
					b.Fatalf("git diff --name-only was empty, want %d paths", wantChanged)
				}
				changedPaths := strings.Split(diff, "\n")
				if len(changedPaths) != wantChanged {
					b.Fatalf("git diff --name-only = %d paths, want %d", len(changedPaths), wantChanged)
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				handoff, clone, opts, _ := prepareBenchImportFixture(b, baseFiles, workspaceFiles)
				b.StartTimer()
				res, err := Import(b.Context(), handoff, clone, opts)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				if res.CommitSHA == "" || len(res.Findings) != 0 || len(res.Changes) != wantChanged {
					b.Fatalf("Import result = %+v, want commit with %d changes and no findings", res, wantChanged)
				}
			}
			b.ReportMetric(float64(n), "files/op")
		})
	}
}

func BenchmarkMatchesAllowlist(b *testing.B) {
	patterns := []string{
		"daemon/internal/**/*.go",
		"daemon/cmd/**/*.go",
		"daemon/README.md",
		"docs/**/*.md",
		"scripts/*.sh",
		"api/*.yaml",
	}
	const totalPaths = 10000
	const wantMatches = 5000
	paths := make([]string, totalPaths)
	for i := range totalPaths {
		switch i % 10 {
		case 0:
			paths[i] = fmt.Sprintf("daemon/internal/engine/file_%04d.go", i)
		case 1:
			paths[i] = fmt.Sprintf("daemon/internal/store/sub/file_%04d.go", i)
		case 2:
			paths[i] = fmt.Sprintf("daemon/cmd/freesided/cmd_%04d.go", i)
		case 3:
			paths[i] = fmt.Sprintf("docs/arch/note_%04d.md", i)
		case 4:
			paths[i] = fmt.Sprintf("scripts/tool_%04d.sh", i)
		case 5:
			paths[i] = fmt.Sprintf("app/Sources/FreesideApp/View_%04d.swift", i)
		case 6:
			paths[i] = fmt.Sprintf("daemon/internal/store/testdata/fixture_%04d.json", i)
		case 7:
			paths[i] = fmt.Sprintf(".github/workflows/ci_%04d.yml", i)
		case 8:
			paths[i] = fmt.Sprintf("scripts/sub/nested_%04d.sh", i)
		case 9:
			paths[i] = fmt.Sprintf("vendor/mod/pkg/dep_%04d.go", i)
		}
	}
	countMatches := func() int {
		matches := 0
		for _, p := range paths {
			if MatchesAllowlist(patterns, p) {
				matches++
			}
		}
		return matches
	}
	if got := countMatches(); got != wantMatches {
		b.Fatalf("allowlist matches = %d, want %d", got, wantMatches)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := countMatches(); got != wantMatches {
			b.Fatalf("allowlist matches = %d, want %d", got, wantMatches)
		}
	}
	b.ReportMetric(float64(totalPaths), "paths/op")
	b.ReportMetric(float64(wantMatches), "matches/op")
}

func buildSecretScanBuffer(size int, plantSecret bool) []byte {
	var buf bytes.Buffer
	buf.Grow(size)
	line := 0
	for buf.Len() < size {
		fmt.Fprintf(&buf, "func handler%05d(value string) string { return value }\n", line)
		line++
	}
	data := buf.Bytes()[:size]
	data[size-1] = '\n'
	if plantSecret {
		tokenLine := []byte("token := \"" + "sk-ant-" + strings.Repeat("X", 20) + "\"\n")
		copy(data[size-len(tokenLine):], tokenLine)
	}
	return data
}

func BenchmarkContainsSecret(b *testing.B) {
	sizes := []struct {
		name string
		size int
	}{
		{name: "4KiB", size: 4 << 10},
		{name: "256KiB", size: 256 << 10},
	}
	variants := []struct {
		name    string
		planted bool
	}{
		{name: "clean", planted: false},
		{name: "planted", planted: true},
	}
	for _, sc := range sizes {
		b.Run(sc.name, func(b *testing.B) {
			for _, v := range variants {
				b.Run(v.name, func(b *testing.B) {
					buf := buildSecretScanBuffer(sc.size, v.planted)
					if len(buf) != sc.size {
						b.Fatalf("buffer size = %d, want %d", len(buf), sc.size)
					}
					if got := ContainsSecret(buf); got != v.planted {
						b.Fatalf("ContainsSecret = %v, want %v", got, v.planted)
					}
					b.SetBytes(int64(len(buf)))
					b.ReportAllocs()
					for b.Loop() {
						if got := ContainsSecret(buf); got != v.planted {
							b.Fatalf("ContainsSecret = %v, want %v", got, v.planted)
						}
					}
				})
			}
		})
	}
}
