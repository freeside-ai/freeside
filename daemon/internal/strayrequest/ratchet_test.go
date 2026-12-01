package strayrequest_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const (
	httptestImport     = "net/http/httptest"
	strayrequestImport = "github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

// loopbackConstructors are the httptest calls that open a 127.0.0.1 port.
// NewTestServer is absent: it opens no port, so nothing else can reach it.
var loopbackConstructors = map[string]bool{
	"NewServer":          true,
	"NewTLSServer":       true,
	"NewUnstartedServer": true,
}

// unwrappedServer is one loopback httptest call whose handler argument is
// not an inline strayrequest.Ignore call.
type unwrappedServer struct {
	line     int
	function string // enclosing top-level function; "" at package level
}

// importNames returns the names a file uses for importPath. Blank and dot
// imports are left out: neither can qualify a call.
func importNames(file *ast.File, importPath string) map[string]bool {
	names := make(map[string]bool)
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != importPath {
			continue
		}
		switch {
		case spec.Name == nil:
			names[filepath.Base(importPath)] = true
		case spec.Name.Name != "_" && spec.Name.Name != ".":
			names[spec.Name.Name] = true
		}
	}
	return names
}

// qualifiedCall reports whether expr is a call to one of names' packages'
// functions accepted by isFunction.
func qualifiedCall(expr ast.Expr, names map[string]bool, isFunction func(string) bool) (*ast.CallExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	if !ok || !names[qualifier.Name] || !isFunction(selector.Sel.Name) {
		return nil, false
	}
	return call, true
}

// findUnwrappedServers lists the file's loopback httptest calls whose handler
// isn't wrapped inline. Inline is the rule because a wrap through a variable
// can't be told apart, syntactically, from a handler that skips it.
func findUnwrappedServers(fset *token.FileSet, file *ast.File) []unwrappedServer {
	httptestNames := importNames(file, httptestImport)
	if len(httptestNames) == 0 {
		return nil
	}
	strayrequestNames := importNames(file, strayrequestImport)
	isIgnore := func(name string) bool { return name == "Ignore" }

	var found []unwrappedServer
	for _, decl := range file.Decls {
		function := ""
		if funcDecl, ok := decl.(*ast.FuncDecl); ok {
			function = funcDecl.Name.Name
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			call, ok := qualifiedCall(expr, httptestNames, func(name string) bool { return loopbackConstructors[name] })
			if !ok {
				return true
			}
			if len(call.Args) == 1 {
				if _, wrapped := qualifiedCall(call.Args[0], strayrequestNames, isIgnore); wrapped {
					return true
				}
			}
			found = append(found, unwrappedServer{line: fset.Position(call.Pos()).Line, function: function})
			return true
		})
	}
	return found
}

func TestUnwrappedServerDetection(t *testing.T) {
	t.Parallel()
	const imports = "package p\nimport (\n\"net/http/httptest\"\n\"github.com/freeside-ai/freeside/daemon/internal/strayrequest\"\n)\n"
	tests := []struct {
		name string
		body string
		want int
	}{
		{"inline wrap", imports + "func f() { httptest.NewServer(strayrequest.Ignore(h)) }", 0},
		{"inline TLS wrap", imports + "func f() { httptest.NewTLSServer(strayrequest.Ignore(h)) }", 0},
		{"bare handler", imports + "func f() { httptest.NewServer(h) }", 1},
		{"bare unstarted", imports + "func f() { httptest.NewUnstartedServer(h) }", 1},
		{"bare package-level", imports + "var s = httptest.NewServer(h)", 1},
		{"test server opens no port", imports + "func f() { httptest.NewTestServer(h) }", 0},
		{"aliased httptest", "package p\nimport ht \"net/http/httptest\"\nfunc f() { ht.NewServer(h) }", 1},
		{"aliased strayrequest", "package p\nimport (\n\"net/http/httptest\"\nsr \"github.com/freeside-ai/freeside/daemon/internal/strayrequest\"\n)\nfunc f() { httptest.NewServer(sr.Ignore(h)) }", 0},
		{"wrap through a variable", imports + "func f() { w := strayrequest.Ignore(h); httptest.NewServer(w) }", 1},
		{"other package's Ignore", imports + "func f() { httptest.NewServer(other.Ignore(h)) }", 1},
		{"no httptest import", "package p\nfunc f() { httptest.NewServer(h) }", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", tt.body, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			if got := findUnwrappedServers(fset, file); len(got) != tt.want {
				t.Fatalf("findUnwrappedServers() = %v, want %d calls", got, tt.want)
			}
		})
	}
}

// exemptServer names a loopback httptest call left unwrapped because the
// code under test itself requests "/", which Ignore would answer instead.
type exemptServer struct {
	path     string // relative to the daemon module root, slash-separated
	function string
	reason   string
}

var exemptServers = []exemptServer{
	{
		path:     "internal/daemoncompose/agent_base_test.go",
		function: "TestReadLatestClaudeCode",
		reason:   "readLatestClaudeCode requests the URL it is given, and the test passes server.URL",
	},
}

// TestLoopbackServersIgnoreStrayRequests keeps every loopback httptest server
// in the daemon module wrapped in strayrequest.Ignore (#2465, #2442), so a
// host tool's port probe can't fail a fake that counts, records, or refuses
// requests. This package's own tests are skipped: they run a bare server on
// purpose to show the probe reaching it.
func TestLoopbackServersIgnoreStrayRequests(t *testing.T) {
	t.Parallel()
	// go test runs a package with its directory as the working directory;
	// under -trimpath, runtime.Caller returns import paths, not file paths.
	strayrequestDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	daemonRoot := filepath.Clean(filepath.Join(strayrequestDir, "..", ".."))

	exemptionUses := make(map[exemptServer]int)
	fset := token.NewFileSet()
	err = filepath.WalkDir(daemonRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path == strayrequestDir || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		calls := findUnwrappedServers(fset, file)
		if len(calls) == 0 {
			return nil
		}
		rel, err := filepath.Rel(daemonRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
	calls:
		for _, call := range calls {
			for _, exemption := range exemptServers {
				if exemption.path == rel && exemption.function == call.function {
					exemptionUses[exemption]++
					continue calls
				}
			}
			t.Errorf("%s:%d: httptest server doesn't wrap its handler inline in strayrequest.Ignore; wrap it, or exempt it in this test with a reason if the code under test requests /", rel, call.line)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan daemon source: %v", err)
	}
	for _, exemption := range exemptServers {
		if exemptionUses[exemption] == 0 {
			t.Errorf("exemption %s %s matches no unwrapped httptest server; remove it", exemption.path, exemption.function)
		}
	}
}
