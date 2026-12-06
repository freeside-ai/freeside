package observe

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

var permittedImports = map[string]bool{
	"context":       true,
	"encoding/json": true,
	"errors":        true,
	"flag":          true,
	"fmt":           true,
	"io":            true,
	"slices":        true,
	"strconv":       true,
	"strings":       true,
	"time":          true,

	"github.com/freeside-ai/freeside/daemon/internal/domain":            true,
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb": true,
}

func TestFollowReachesNoWriterSurface(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	files := 0
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" ||
			len(name) > 8 && name[len(name)-8:] == "_test.go" {
			continue
		}
		files++
		assertImportsPermitted(t, fset, name)
	}
	if files < 2 {
		t.Fatalf("inspected %d non-test files; expected the display and the command", files)
	}
}

func assertImportsPermitted(t *testing.T, fset *token.FileSet, path string) {
	t.Helper()
	file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("parse %s import %s: %v", path, spec.Path.Value, err)
		}
		if permittedImports[imported] {
			continue
		}
		t.Errorf("%s imports %s, which is outside the containment boundary; "+
			"widening it is a deliberate change to permittedImports, not a passing test",
			path, imported)
	}
}
