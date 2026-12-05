package signet_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func newHTTPHandlerBody(t *testing.T) *ast.BlockStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "NewHTTPHandler" && fn.Body != nil {
			return fn.Body
		}
	}
	t.Fatal("http.go declares no NewHTTPHandler")
	return nil
}

func TestHTTPRouteTableIsMountedUnconditionallyOnTheServedMux(t *testing.T) {
	t.Parallel()
	body := newHTTPHandlerBody(t)
	var loop *ast.RangeStmt
	for _, statement := range body.List {
		if r, ok := statement.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
			loop = r
		}
	}
	if loop == nil || len(loop.Body.List) != 1 {
		t.Fatal("NewHTTPHandler must range over h.routes() as a top-level statement of its body")
	}
	call := loop.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
	receiver, ok := call.Fun.(*ast.SelectorExpr).X.(*ast.Ident)
	if !ok {
		t.Fatal("the loop must mount on a local mux")
	}
	last, ok := body.List[len(body.List)-1].(*ast.ReturnStmt)
	if !ok || len(last.Results) != 1 {
		t.Fatal("NewHTTPHandler must end by returning its handler")
	}
	served, ok := last.Results[0].(*ast.CallExpr)
	if !ok || len(served.Args) != 1 {
		t.Fatal("NewHTTPHandler must return the wrapped mux")
	}
	if arg, ok := served.Args[0].(*ast.Ident); !ok || arg.Name != receiver.Name {
		t.Fatalf("NewHTTPHandler mounts the routes on %q but serves something else", receiver.Name)
	}
}

func TestHTTPServesEveryRouteWithTheDaemonsConstructorArguments(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer, signet.HealthResponse{
		Status: "ok", Version: "v1.2.3", StartedAt: time.Date(2026, 8, 10, 12, 13, 14, 0, time.UTC),
	})
	open := map[string]bool{"GET /health": true, "POST /pairing": true, "POST /pairing/preview": true}
	remainder := regexp.MustCompile(`\{[^}]*\.\.\.\}`)
	segment := regexp.MustCompile(`\{[^}]*\}`)
	for _, pattern := range signet.HTTPRoutePatterns() {
		if open[pattern] {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		target := segment.ReplaceAllString(remainder.ReplaceAllString(strings.ReplaceAll(path, "{$}", ""), "x/x"), "x")
		if response := bearerRequest(t, handler, method, target, "", nil); response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with the daemon's arguments = %d, want 401", method, target, response.Code)
		}
	}
	if response := bearerRequest(t, handler, http.MethodGet, "/health", "", nil); response.Code != http.StatusOK {
		t.Fatalf("GET /health with the daemon's arguments = %d, want 200", response.Code)
	}
	for _, path := range []string{"/pairing", "/pairing/preview"} {
		response := bearerRequest(t, handler, http.MethodPost, path, "", nil)
		if response.Code == http.StatusNotFound || response.Code == http.StatusMethodNotAllowed ||
			response.Code == http.StatusUnauthorized {
			t.Errorf("POST %s with the daemon's arguments = %d, want its own handler's answer", path, response.Code)
		}
	}
}
