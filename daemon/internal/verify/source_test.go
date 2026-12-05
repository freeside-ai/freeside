package verify

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testRecipePath = ".freeside/verify.json"

func TestLoadTrustedRecipeFromConfig(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"README.md": "hello"})
	g := newTestRunner(t, dir)
	got, err := loadTrustedRecipeBytes(context.Background(), g, ConfigRecipe([]byte(trustedRecipeBytes)), base, testRecipePath, 1<<20)
	if err != nil {
		t.Fatalf("loadTrustedRecipeBytes: %v", err)
	}
	if !bytes.Equal(got, []byte(trustedRecipeBytes)) {
		t.Fatalf("loaded %q, want the config recipe bytes", got)
	}
}

func TestLoadTrustedRecipeFailsClosed(t *testing.T) {
	t.Parallel()
	t.Run("absent at base", func(t *testing.T) {
		dir, base := initRepo(t, map[string]string{"README.md": "hello"})
		g := newTestRunner(t, dir)
		_, err := loadTrustedRecipeBytes(context.Background(), g, BaseCommitRecipe(), base, testRecipePath, 1<<20)
		if !errors.Is(err, ErrRecipeUnreadable) {
			t.Fatalf("err = %v, want ErrRecipeUnreadable", err)
		}
	})
	t.Run("directory at base", func(t *testing.T) {
		dir, base := initRepo(t, map[string]string{testRecipePath + "/nested": "x"})
		g := newTestRunner(t, dir)
		_, err := loadTrustedRecipeBytes(context.Background(), g, BaseCommitRecipe(), base, testRecipePath, 1<<20)
		if !errors.Is(err, ErrRecipeUnreadable) {
			t.Fatalf("err = %v, want ErrRecipeUnreadable", err)
		}
	})
	t.Run("beyond the read cap", func(t *testing.T) {
		dir, base := initRepo(t, map[string]string{testRecipePath: trustedRecipeBytes})
		g := newTestRunner(t, dir)
		_, err := loadTrustedRecipeBytes(context.Background(), g, BaseCommitRecipe(), base, testRecipePath, 8)
		if !errors.Is(err, ErrRecipeUnreadable) {
			t.Fatalf("err = %v, want ErrRecipeUnreadable", err)
		}
	})
	t.Run("unset source", func(t *testing.T) {
		dir, base := initRepo(t, map[string]string{testRecipePath: trustedRecipeBytes})
		g := newTestRunner(t, dir)
		_, err := loadTrustedRecipeBytes(context.Background(), g, RecipeSource{}, base, testRecipePath, 1<<20)
		if !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("err = %v, want ErrInvalidOptions", err)
		}
	})
}

// TestRecipeDivergence proves acceptance 1's detection half over real
// candidate commits: a workspace-modified recipe copy is flagged, and
// the trusted bytes are what the comparison holds against.
func TestRecipeDivergence(t *testing.T) {
	t.Parallel()
	hostile := `{"commands": [["true"]], "capture": "none"}`
	cases := []struct {
		name       string
		baseFiles  map[string]string
		changes    map[string]string
		src        RecipeSource
		wantDetail string // "" means no finding
	}{
		{
			name:       "modified at head",
			baseFiles:  map[string]string{testRecipePath: trustedRecipeBytes},
			changes:    map[string]string{testRecipePath: hostile},
			src:        BaseCommitRecipe(),
			wantDetail: "differs",
		},
		{
			name:       "deleted at head",
			baseFiles:  map[string]string{testRecipePath: trustedRecipeBytes, "README.md": "keep"},
			changes:    map[string]string{testRecipePath: ""},
			src:        BaseCommitRecipe(),
			wantDetail: "deleted",
		},
		{
			name:       "added at head against config source",
			baseFiles:  map[string]string{"README.md": "keep"},
			changes:    map[string]string{testRecipePath: hostile},
			src:        ConfigRecipe([]byte(trustedRecipeBytes)),
			wantDetail: "differs",
		},
		{
			name:       "identical at head",
			baseFiles:  map[string]string{testRecipePath: trustedRecipeBytes},
			changes:    map[string]string{"main.go": "package main"},
			src:        BaseCommitRecipe(),
			wantDetail: "",
		},
		{
			name:       "absent at head against config source",
			baseFiles:  map[string]string{"README.md": "keep"},
			changes:    map[string]string{"main.go": "package main"},
			src:        ConfigRecipe([]byte(trustedRecipeBytes)),
			wantDetail: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, base := initRepo(t, tc.baseFiles)
			head := commitCandidate(t, dir, base, tc.changes)
			g := newTestRunner(t, dir)
			trusted, err := loadTrustedRecipeBytes(context.Background(), g, tc.src, base, testRecipePath, 1<<20)
			if err != nil {
				t.Fatalf("loadTrustedRecipeBytes: %v", err)
			}
			findings, err := recipeDivergence(context.Background(), g, tc.src, head, testRecipePath, trusted, 1<<20)
			if err != nil {
				t.Fatalf("recipeDivergence: %v", err)
			}
			if tc.wantDetail == "" {
				if len(findings) != 0 {
					t.Fatalf("findings = %v, want none", findings)
				}
				return
			}
			if len(findings) != 1 {
				t.Fatalf("findings = %v, want exactly one", findings)
			}
			f := findings[0]
			if f.Kind != FindingRecipeDivergence || f.Path != testRecipePath {
				t.Fatalf("finding = %+v, want recipe_divergence on %s", f, testRecipePath)
			}
			if !strings.Contains(f.Detail, tc.wantDetail) {
				t.Fatalf("detail %q does not mention %q", f.Detail, tc.wantDetail)
			}
		})
	}
}

// TestRecipeDivergenceNonBlobHead covers the candidate turning the
// recipe path into a directory: the trusted source still governs and
// the swap is flagged.
func TestRecipeDivergenceNonBlobHead(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"README.md": "keep"})
	head := commitCandidate(t, dir, base, map[string]string{testRecipePath + "/nested": "x"})
	g := newTestRunner(t, dir)
	findings, err := recipeDivergence(context.Background(), g, ConfigRecipe([]byte(trustedRecipeBytes)), head, testRecipePath, []byte(trustedRecipeBytes), 1<<20)
	if err != nil {
		t.Fatalf("recipeDivergence: %v", err)
	}
	if len(findings) != 1 || findings[0].Kind != FindingRecipeDivergence {
		t.Fatalf("findings = %v, want one recipe_divergence", findings)
	}
}

func TestRecipeDivergenceFlagsAnOversizedHeadCopy(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{testRecipePath: trustedRecipeBytes})
	head := commitCandidate(t, dir, base, map[string]string{testRecipePath: trustedRecipeBytes + "\n\n"})
	g := newTestRunner(t, dir)
	readCap := int64(len(trustedRecipeBytes))
	findings, err := recipeDivergence(context.Background(), g, BaseCommitRecipe(), head, testRecipePath, []byte(trustedRecipeBytes), readCap)
	if err != nil {
		t.Fatalf("recipeDivergence: %v", err)
	}
	if len(findings) != 1 || findings[0].Kind != FindingRecipeDivergence || !strings.Contains(findings[0].Detail, "exceeds") {
		t.Fatalf("findings = %v, want one recipe_divergence for the oversized copy", findings)
	}
}

func TestBlobAtReadsAPathspecMagicPathLiterally(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"recipe.json": trustedRecipeBytes})
	g := newTestRunner(t, dir)
	content, state, err := g.blobAt(context.Background(), base, ":/recipe.json", 1<<20)
	if err != nil {
		t.Fatalf("blobAt: %v", err)
	}
	if state != blobAbsent || content != nil {
		t.Fatalf("blobAt(%q) = %q, state %d; want absent, since no entry has that literal name", ":/recipe.json", content, state)
	}
}

func TestTreeAtClassifiesEachEntry(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"dir/inner.txt": "x\n", "file.txt": "y\n"})
	if err := os.Symlink("file.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "add link")
	head := runGit(t, dir, "rev-parse", "HEAD")
	wantTree := runGit(t, dir, "rev-parse", head+":dir")
	g := newTestRunner(t, dir)
	for _, tc := range []struct {
		path  string
		oid   string
		state blobState
	}{
		{"dir", wantTree, blobPresent},
		{"file.txt", "", blobNotRegular},
		{"link", "", blobNotRegular},
		{"missing", "", blobAbsent},
	} {
		oid, state, err := g.treeAt(context.Background(), head, tc.path)
		if err != nil {
			t.Fatalf("treeAt(%q): %v", tc.path, err)
		}
		if oid != tc.oid || state != tc.state {
			t.Errorf("treeAt(%q) = %q, state %d; want %q, state %d", tc.path, oid, state, tc.oid, tc.state)
		}
	}
}

func TestFindingKindValidity(t *testing.T) {
	t.Parallel()
	for _, k := range AllFindingKinds {
		if !k.valid() {
			t.Errorf("registered finding kind %q reports invalid", k)
		}
	}
	if FindingKind("").valid() {
		t.Error("zero finding kind reports valid")
	}
}
