package export

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBlobAllowedOverflow(t *testing.T) {
	cases := []struct {
		name    string
		size    int64
		written int64
		blobs   int
		opts    Options
		want    bool
	}{
		{"within budget", 10, 5, 0, Options{MaxTotalBlobBytes: 20}, true},
		{"exactly remaining headroom", 15, 5, 0, Options{MaxTotalBlobBytes: 20}, true},
		{"over remaining headroom", 16, 5, 0, Options{MaxTotalBlobBytes: 20}, false},
		{"hostile size would wrap a sum", math.MaxInt64, 5, 0, Options{MaxTotalBlobBytes: 20}, false},
		{"hostile size with budget disabled", math.MaxInt64, 5, 0, Options{}, true},
		{"per-file cap still applies", math.MaxInt64, 0, 0, Options{MaxBlobBytes: 100, MaxTotalBlobBytes: 0}, false},
		{"below blob count", 1, 0, 2, Options{MaxBlobs: 3}, true},
		{"at blob count", 1, 0, 3, Options{MaxBlobs: 3}, false},
		{"blob count disabled", 1, 0, 3, Options{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := blobAllowed(tc.size, tc.written, tc.blobs, tc.opts); got != tc.want {
				t.Fatalf("blobAllowed(%d, %d, %d, %+v) = %v, want %v", tc.size, tc.written, tc.blobs, tc.opts, got, tc.want)
			}
		})
	}
}

func TestBlobWriterNeverTrustsAPreexistingDigestFile(t *testing.T) {
	out := t.TempDir()
	bw, err := newBlobWriter(out, "blobs", true)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("payload")
	sum := sha256.Sum256(content)
	stale := filepath.Join(out, "blobs", "sha256", hex.EncodeToString(sum[:]))
	if err := os.WriteFile(stale, []byte("not the advertised bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := bw.digestAndStore(fstest.MapFS{"a.txt": {Data: content}}, "a.txt", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.stored {
		t.Fatal("a digest-named file this writer did not write counted as stored")
	}
}

func TestBlobWriterSyncsUnlessTheExportSkipsIt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		opts Options
		want bool
	}{
		{"default options", DefaultOptions(), true},
		{"zero options", Options{}, true},
		{"skip blob sync", Options{SkipBlobSync: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bw, err := newBlobWriter(t.TempDir(), "blobs", tc.opts.syncBlobs())
			if err != nil {
				t.Fatal(err)
			}
			if bw.syncBlobs != tc.want {
				t.Fatalf("newBlobWriter(..., %+v).syncBlobs = %v, want %v", tc.opts, bw.syncBlobs, tc.want)
			}
		})
	}
}

type hugeSizeFS struct {
	fstest.MapFS
	huge string
}

func (h hugeSizeFS) Lstat(name string) (fs.FileInfo, error) {
	info, err := h.MapFS.Lstat(name)
	if err != nil || name != h.huge {
		return info, err
	}
	return hugeInfo{info}, nil
}

type hugeInfo struct{ fs.FileInfo }

func (hugeInfo) Size() int64 { return math.MaxInt64 - 2 }

func TestEvidenceBudgetComparesAgainstRemainingHeadroom(t *testing.T) {
	descriptor := `{"version":"` + EvidenceSourceVersion + `","sources":[` +
		`{"label":"a","media_type":"image/png","path":".freeside-evidence/a.png","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"},` +
		`{"label":"b","media_type":"image/png","path":".freeside-evidence/b.png","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"}]}`
	fsys := hugeSizeFS{MapFS: fstest.MapFS{
		EvidenceDescriptorPath:     {Data: []byte(descriptor)},
		".freeside-evidence/a.png": {Data: []byte("aaaaa")},
		".freeside-evidence/b.png": {Data: []byte("b")},
	}, huge: ".freeside-evidence/b.png"}
	_, err := resolveEvidence(fsys, Options{MaxEvidenceTotalBytes: 10})
	if !errors.Is(err, ErrEvidenceBudgetExhausted) {
		t.Fatalf("resolveEvidence = %v, want ErrEvidenceBudgetExhausted", err)
	}
}

const (
	exportDaemonImportPath = "github.com/freeside-ai/freeside/daemon"
	exportPackagePath      = exportDaemonImportPath + "/internal/export"
)

func TestAllEvidenceProducerClassesMatchesValid(t *testing.T) {
	t.Parallel()

	if !slices.Equal(AllEvidenceProducerClasses, []EvidenceProducerClass{EvidenceProducerAgent}) {
		t.Errorf("AllEvidenceProducerClasses = %v, want [%q]", AllEvidenceProducerClasses, EvidenceProducerAgent)
	}
	for _, class := range AllEvidenceProducerClasses {
		if !class.valid() {
			t.Errorf("AllEvidenceProducerClasses member %q failed valid()", class)
		}
	}
	if EvidenceProducerClass("").valid() {
		t.Error(`EvidenceProducerClass("").valid() = true, want false`)
	}

	buildContext := currentExportBuildContext()
	fset, files := parseActiveExportSourceFiles(t, buildContext)
	checkedPkg, typeInfo := typeCheckExportPackage(t, buildContext, fset, files)

	producerClassObj, ok := checkedPkg.Scope().Lookup("EvidenceProducerClass").(*types.TypeName)
	if !ok || producerClassObj.IsAlias() {
		t.Fatal("EvidenceProducerClass named type not found in export package")
	}
	producerClassType, ok := producerClassObj.Type().(*types.Named)
	if !ok {
		t.Fatalf("EvidenceProducerClass type = %T, want *types.Named", producerClassObj.Type())
	}

	declaredConsts := collectDeclaredEvidenceProducerClassConsts(t, fset, files, typeInfo, producerClassType)
	registered := collectRegisteredEvidenceProducerClasses(t, fset, files)
	assertIdentifierSetsEqual(t, "declared EvidenceProducerClass consts", declaredConsts, "AllEvidenceProducerClasses", registered)

	validCases := collectEvidenceProducerClassValidCases(t, fset, files, typeInfo, producerClassType)
	assertIdentifierSetsEqual(t, "EvidenceProducerClass.valid cases", validCases, "AllEvidenceProducerClasses", registered)
}

func currentExportBuildContext() build.Context {
	buildContext := build.Default
	buildInfo, ok := debug.ReadBuildInfo()
	if !ok {
		return buildContext
	}
	for _, setting := range buildInfo.Settings {
		switch {
		case setting.Key == "-tags":
			buildContext.BuildTags = strings.Fields(strings.ReplaceAll(setting.Value, ",", " "))
		case setting.Key == "CGO_ENABLED":
			buildContext.CgoEnabled = setting.Value == "1"
		case setting.Value == "true" && slices.Contains([]string{"-race", "-msan", "-asan"}, setting.Key):
			buildContext.ToolTags = append(buildContext.ToolTags, strings.TrimPrefix(setting.Key, "-"))
		}
	}
	return buildContext
}

func matchingExportGoFiles(buildContext build.Context, directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		matches, matchErr := buildContext.MatchFile(directory, entry.Name())
		if matchErr != nil {
			return nil, matchErr
		}
		if matches {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func parseActiveExportSourceFiles(t *testing.T, buildContext build.Context) (*token.FileSet, []*ast.File) {
	t.Helper()

	names, err := matchingExportGoFiles(buildContext, ".")
	if err != nil {
		t.Fatalf("match active Go files: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		file, parseErr := parser.ParseFile(fset, name, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", name, parseErr)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatal("parsed zero active non-test Go files in export package")
	}
	return fset, files
}

type exportSourceImporter struct {
	buildContext build.Context
	fset         *token.FileSet
	packages     map[string]*types.Package
	standard     types.Importer
}

func newExportSourceImporter(buildContext build.Context, fset *token.FileSet) *exportSourceImporter {
	output, listErr := exec.Command("go", "list", "-export", "-f", "{{.ImportPath}} {{.Export}}", "-deps", "-test", ".").Output()
	exports := make(map[string]string)
	if listErr == nil {
		for line := range strings.SplitSeq(string(output), "\n") {
			name, path, found := strings.Cut(line, " ")
			if found {
				exports[name] = path
			}
		}
	}
	return &exportSourceImporter{
		buildContext: buildContext,
		fset:         fset,
		packages:     map[string]*types.Package{},
		standard: importer.ForCompiler(fset, "gc", func(importPath string) (io.ReadCloser, error) {
			if listErr != nil {
				return nil, listErr
			}
			if path, found := exports[importPath]; found {
				return os.Open(path) //nolint:gosec // compiler export path from the fixed go list command, not external input
			}
			return nil, fmt.Errorf("no compiled export for dependency %q", importPath)
		}),
	}
}

func (i *exportSourceImporter) Import(importPath string) (*types.Package, error) {
	if pkg := i.packages[importPath]; pkg != nil {
		return pkg, nil
	}
	pkg, err := i.standard.Import(importPath)
	if err == nil {
		return pkg, nil
	}
	if !strings.HasPrefix(importPath, exportDaemonImportPath+"/") {
		return nil, err
	}

	relativePath := strings.TrimPrefix(importPath, exportDaemonImportPath+"/")
	directory := filepath.Join("..", "..", filepath.FromSlash(relativePath))
	names, err := matchingExportGoFiles(i.buildContext, directory)
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, name := range names {
		file, parseErr := parser.ParseFile(i.fset, filepath.Join(directory, name), nil, 0)
		if parseErr != nil {
			return nil, parseErr
		}
		files = append(files, file)
	}
	configuration := types.Config{IgnoreFuncBodies: true, Importer: i}
	pkg, err = configuration.Check(importPath, i.fset, files, nil)
	if err != nil {
		return nil, err
	}
	i.packages[importPath] = pkg
	return pkg, nil
}

func typeCheckExportPackage(
	t *testing.T,
	buildContext build.Context,
	fset *token.FileSet,
	files []*ast.File,
) (*types.Package, *types.Info) {
	t.Helper()

	typeInfo := &types.Info{
		Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{},
	}
	configuration := types.Config{
		Importer: newExportSourceImporter(buildContext, fset),
	}
	checkedPkg, err := configuration.Check(exportPackagePath, fset, files, typeInfo)
	if err != nil {
		t.Fatalf("type-check export package: %v", err)
	}
	return checkedPkg, typeInfo
}

func unparenExpr(expr ast.Expr) ast.Expr {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}

func isUniverseBoolReturn(typeInfo *types.Info, stmts []ast.Stmt, want bool) bool {
	if len(stmts) != 1 {
		return false
	}
	ret, ok := stmts[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	ident, ok := unparenExpr(ret.Results[0]).(*ast.Ident)
	if !ok {
		return false
	}
	obj, ok := typeInfo.Uses[ident].(*types.Const)
	if !ok || obj.Pkg() != nil || obj.Val().Kind() != constant.Bool {
		return false
	}
	return constant.BoolVal(obj.Val()) == want
}

func collectDeclaredEvidenceProducerClassConsts(
	t *testing.T,
	fset *token.FileSet,
	files []*ast.File,
	typeInfo *types.Info,
	producerClassType *types.Named,
) map[string]struct{} {
	t.Helper()

	declared := map[string]struct{}{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				valueSpec := spec.(*ast.ValueSpec)
				for _, name := range valueSpec.Names {
					c, ok := typeInfo.Defs[name].(*types.Const)
					if !ok {
						continue
					}
					if types.Unalias(c.Type()) != producerClassType {
						continue
					}
					if name.Name == "_" {
						t.Errorf("blank EvidenceProducerClass constant at %s is not allowed", fset.Position(name.Pos()))
						continue
					}
					declared[name.Name] = struct{}{}
				}
			}
		}
	}
	return declared
}

func collectRegisteredEvidenceProducerClasses(t *testing.T, fset *token.FileSet, files []*ast.File) map[string]struct{} {
	t.Helper()

	registered := map[string]struct{}{}
	declCount := 0
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				valueSpec := spec.(*ast.ValueSpec)
				for i, name := range valueSpec.Names {
					if name.Name != "AllEvidenceProducerClasses" {
						continue
					}
					declCount++
					if i >= len(valueSpec.Values) {
						t.Errorf("AllEvidenceProducerClasses at %s has no initializer", fset.Position(name.Pos()))
						continue
					}
					lit, ok := unparenExpr(valueSpec.Values[i]).(*ast.CompositeLit)
					if !ok {
						t.Errorf("AllEvidenceProducerClasses at %s is not a slice composite literal", fset.Position(valueSpec.Values[i].Pos()))
						continue
					}
					for _, elt := range lit.Elts {
						ident, ok := unparenExpr(elt).(*ast.Ident)
						if !ok {
							t.Errorf("AllEvidenceProducerClasses contains non-identifier element at %s", fset.Position(elt.Pos()))
							continue
						}
						if _, duplicate := registered[ident.Name]; duplicate {
							t.Errorf("AllEvidenceProducerClasses contains duplicate member %s at %s", ident.Name, fset.Position(elt.Pos()))
							continue
						}
						registered[ident.Name] = struct{}{}
					}
				}
			}
		}
	}
	if declCount != 1 {
		t.Fatalf("found %d declarations of AllEvidenceProducerClasses, want 1", declCount)
	}
	return registered
}

func matchEvidenceProducerClassReceiver(recvType types.Type, producerClassType *types.Named) (matches bool, pointer bool) {
	unaliased := types.Unalias(recvType)
	if unaliased == producerClassType {
		return true, false
	}
	if ptr, ok := unaliased.(*types.Pointer); ok && types.Unalias(ptr.Elem()) == producerClassType {
		return true, true
	}
	return false, false
}

func collectEvidenceProducerClassValidCases(
	t *testing.T,
	fset *token.FileSet,
	files []*ast.File,
	typeInfo *types.Info,
	producerClassType *types.Named,
) map[string]struct{} {
	t.Helper()

	var validFunc *ast.FuncDecl
	var validSig *types.Signature
	var pointerReceiver bool
	found := 0
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "valid" || fn.Recv == nil {
				continue
			}
			fnObj, ok := typeInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			sig, ok := fnObj.Type().(*types.Signature)
			if !ok || sig.Recv() == nil {
				continue
			}
			matches, isPtr := matchEvidenceProducerClassReceiver(sig.Recv().Type(), producerClassType)
			if !matches {
				continue
			}
			found++
			validFunc = fn
			validSig = sig
			pointerReceiver = isPtr
		}
	}
	if found != 1 {
		t.Fatalf("found %d EvidenceProducerClass.valid methods, want 1", found)
	}
	if pointerReceiver {
		t.Fatalf("EvidenceProducerClass.valid at %s uses a pointer receiver, want value receiver", fset.Position(validFunc.Pos()))
	}
	recvVar := validSig.Recv()
	if recvVar.Name() == "" || recvVar.Name() == "_" {
		t.Fatalf("EvidenceProducerClass.valid at %s must name its receiver", fset.Position(validFunc.Pos()))
	}
	if validSig.Params().Len() != 0 {
		t.Fatalf("EvidenceProducerClass.valid at %s must take no parameters", fset.Position(validFunc.Pos()))
	}
	if validSig.Results().Len() != 1 || validSig.Results().At(0).Type() != types.Typ[types.Bool] {
		t.Fatalf("EvidenceProducerClass.valid at %s must return a single bool", fset.Position(validFunc.Pos()))
	}
	if validFunc.Body == nil || len(validFunc.Body.List) != 1 {
		t.Fatalf("EvidenceProducerClass.valid at %s must consist solely of a single switch statement", fset.Position(validFunc.Pos()))
	}
	sw, ok := validFunc.Body.List[0].(*ast.SwitchStmt)
	if !ok {
		t.Fatalf("EvidenceProducerClass.valid at %s body is %T, want *ast.SwitchStmt", fset.Position(validFunc.Body.List[0].Pos()), validFunc.Body.List[0])
	}
	if sw.Init != nil {
		t.Fatalf("EvidenceProducerClass.valid switch at %s must have no init statement", fset.Position(sw.Pos()))
	}
	tagIdent, ok := unparenExpr(sw.Tag).(*ast.Ident)
	if !ok || typeInfo.Uses[tagIdent] != recvVar {
		t.Fatalf("EvidenceProducerClass.valid switch at %s must switch directly on receiver %s", fset.Position(sw.Pos()), recvVar.Name())
	}
	if sw.Body == nil || len(sw.Body.List) == 0 {
		t.Fatalf("EvidenceProducerClass.valid switch at %s has empty body", fset.Position(sw.Pos()))
	}

	validCases := map[string]struct{}{}
	sawDefault := false
	for _, stmt := range sw.Body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			t.Errorf("EvidenceProducerClass.valid switch at %s contains non-case %T", fset.Position(stmt.Pos()), stmt)
			continue
		}
		if clause.List == nil {
			if sawDefault {
				t.Errorf("EvidenceProducerClass.valid switch has duplicate default clause at %s", fset.Position(clause.Pos()))
			}
			sawDefault = true
			if !isUniverseBoolReturn(typeInfo, clause.Body, false) {
				t.Errorf("EvidenceProducerClass.valid default clause at %s must solely return false", fset.Position(clause.Pos()))
			}
			continue
		}
		if !isUniverseBoolReturn(typeInfo, clause.Body, true) {
			t.Errorf("EvidenceProducerClass.valid case clause at %s must solely return true", fset.Position(clause.Pos()))
			continue
		}
		for _, expr := range clause.List {
			ident, ok := unparenExpr(expr).(*ast.Ident)
			if !ok {
				t.Errorf("EvidenceProducerClass.valid case expression at %s is not an identifier", fset.Position(expr.Pos()))
				continue
			}
			if _, duplicate := validCases[ident.Name]; duplicate {
				t.Errorf("EvidenceProducerClass.valid contains duplicate case %s at %s", ident.Name, fset.Position(expr.Pos()))
				continue
			}
			validCases[ident.Name] = struct{}{}
		}
	}
	if !sawDefault {
		t.Errorf("EvidenceProducerClass.valid switch at %s lacks a default clause returning false", fset.Position(sw.Pos()))
	}
	return validCases
}

func assertIdentifierSetsEqual(t *testing.T, leftName string, left map[string]struct{}, rightName string, right map[string]struct{}) {
	t.Helper()

	if maps.Equal(left, right) {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(left)) {
		if _, ok := right[name]; !ok {
			t.Errorf("%s contains %s, which is missing from %s", leftName, name, rightName)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(right)) {
		if _, ok := left[name]; !ok {
			t.Errorf("%s contains %s, which is missing from %s", rightName, name, leftName)
		}
	}
}
