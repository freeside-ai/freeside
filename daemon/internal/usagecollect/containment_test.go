package usagecollect

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var permittedImports = map[string]bool{
	"cmp":      true,
	"context":  true,
	"errors":   true,
	"fmt":      true,
	"log/slog": true,
	"slices":   true,
	"sync":     true,
	"time":     true,
	"github.com/freeside-ai/freeside/daemon/internal/domain":   true,
	"github.com/freeside-ai/freeside/daemon/internal/runnerio": true,
	"github.com/freeside-ai/freeside/daemon/internal/store":    true,
}

var permittedRunnerNames = map[string]bool{
	"UsageCollector":         true,
	"UsageCollectionRequest": true,
	"UsageCollection":        true,
	"UsageThrottleError":     true,
}

func TestCollectionReachesNoCredentialSurface(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Name != nil || !permittedImports[imported] {
				t.Errorf("%s imports %s outside the collection boundary", name, spec.Path.Value)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "runnerio" && !permittedRunnerNames[selector.Sel.Name] {
				t.Errorf("%s names runnerio.%s, outside the collector interface", name, selector.Sel.Name)
			}
			return true
		})
	}
	if files < 3 {
		t.Fatalf("inspected %d non-test files", files)
	}
}
