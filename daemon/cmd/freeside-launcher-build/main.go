package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const streamVersion = "freeside.launcher-build/v1"

var defaultTargets = []string{
	"./internal/cordonhost",
	"./internal/commitplancheck",
}

type listPackage struct {
	Dir               string      `json:"Dir"`
	ImportPath        string      `json:"ImportPath"`
	Standard          bool        `json:"Standard"`
	Incomplete        bool        `json:"Incomplete"`
	Error             *listError  `json:"Error"`
	Module            *listModule `json:"Module"`
	GoFiles           []string    `json:"GoFiles"`
	CgoFiles          []string    `json:"CgoFiles"`
	IgnoredGoFiles    []string    `json:"IgnoredGoFiles"`
	CFiles            []string    `json:"CFiles"`
	CXXFiles          []string    `json:"CXXFiles"`
	MFiles            []string    `json:"MFiles"`
	HFiles            []string    `json:"HFiles"`
	FFiles            []string    `json:"FFiles"`
	SFiles            []string    `json:"SFiles"`
	SwigFiles         []string    `json:"SwigFiles"`
	SwigCXXFiles      []string    `json:"SwigCXXFiles"`
	SysoFiles         []string    `json:"SysoFiles"`
	IgnoredOtherFiles []string    `json:"IgnoredOtherFiles"`
	EmbedFiles        []string    `json:"EmbedFiles"`
}

type listError struct {
	Err string `json:"Err"`
}

type listModule struct {
	Path    string      `json:"Path"`
	Version string      `json:"Version"`
	Main    bool        `json:"Main"`
	Dir     string      `json:"Dir"`
	GoMod   string      `json:"GoMod"`
	Replace *listModule `json:"Replace"`
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: freeside-launcher-build")
		return 2
	}
	digest, err := hashClosure(ctx, ".", defaultTargets)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "freeside-launcher-build: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, digest)
	return 0
}

func hashClosure(ctx context.Context, moduleDir string, targets []string) (string, error) {
	absModDir, err := filepath.Abs(moduleDir)
	if err != nil {
		return "", fmt.Errorf("resolve module directory: %w", err)
	}
	modDir, err := filepath.EvalSymlinks(absModDir)
	if err != nil {
		return "", fmt.Errorf("resolve module directory symlinks: %w", err)
	}

	pkgs, err := listClosure(ctx, modDir, targets)
	if err != nil {
		return "", err
	}

	var inModule []listPackage
	var externalMods []string
	for _, pkg := range pkgs {
		if pkg.Error != nil {
			return "", fmt.Errorf("package %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
		if pkg.Incomplete {
			return "", fmt.Errorf("package %s is incomplete", pkg.ImportPath)
		}
		if pkg.Standard {
			continue
		}
		if pkg.Module == nil {
			return "", fmt.Errorf("package %s has no module", pkg.ImportPath)
		}
		if pkg.Module.Main {
			inModule = append(inModule, pkg)
		} else {
			externalMods = append(externalMods, externalModuleKey(pkg.Module))
		}
	}
	if len(inModule) == 0 {
		return "", fmt.Errorf("no in-module packages in closure of %s", strings.Join(targets, " "))
	}

	slices.SortFunc(inModule, func(a, b listPackage) int {
		return cmp.Compare(a.ImportPath, b.ImportPath)
	})
	slices.Sort(externalMods)
	externalMods = slices.Compact(externalMods)

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\n", streamVersion)

	for _, pkg := range inModule {
		files, err := packageFiles(modDir, pkg)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "pkg %s\n", pkg.ImportPath)
		for _, rel := range files {
			full := filepath.Join(modDir, filepath.FromSlash(rel))
			data, err := os.ReadFile(full) //nolint:gosec // G304: file listed by go list inside the module directory
			if err != nil {
				return "", fmt.Errorf("read %s: %w", rel, err)
			}
			_, _ = fmt.Fprintf(h, "file %s %d\n", rel, len(data))
			_, _ = h.Write(data)
			_, _ = h.Write([]byte{'\n'})
		}
	}

	for _, mod := range externalMods {
		_, _ = fmt.Fprintf(h, "mod %s\n", mod)
	}

	goModPath := filepath.Join(modDir, "go.mod")
	modBytes, err := os.ReadFile(goModPath)
	if err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	mf, err := modfile.ParseLax("go.mod", modBytes, nil)
	if err != nil {
		return "", fmt.Errorf("parse go.mod: %w", err)
	}
	if mf.Go != nil {
		_, _ = fmt.Fprintf(h, "go %s\n", mf.Go.Version)
	}
	if mf.Toolchain != nil {
		_, _ = fmt.Fprintf(h, "toolchain %s\n", mf.Toolchain.Name)
	}

	return contentaddr.Format(h.Sum(nil)), nil
}

func listClosure(ctx context.Context, modDir string, targets []string) ([]listPackage, error) {
	args := append([]string{"list", "-deps", "-json"}, targets...)
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // G204: invokes go list on the closure targets
	cmd.Dir = modDir
	cmd.Env = cleanGoEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procbound.Run(cmd, 0); err != nil {
		msg := strings.TrimSpace(stderr.String())
		joined := strings.Join(targets, " ")
		if msg != "" {
			return nil, fmt.Errorf("go list %s: %w: %s", joined, err, msg)
		}
		return nil, fmt.Errorf("go list %s: %w", joined, err)
	}
	objs, err := splitJSONObjects(stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("read go list output: %w", err)
	}
	pkgs := make([]listPackage, 0, len(objs))
	for _, raw := range objs {
		var pkg listPackage
		if err := strictjson.DecodeAllowingUnknownFields(raw, &pkg, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

func splitJSONObjects(data []byte) ([][]byte, error) {
	var objs [][]byte
	depth := 0
	start := -1
	inString := false
	escaped := false
	for i, b := range data {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch b {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			if depth == 0 {
				return nil, fmt.Errorf("unexpected string outside object at offset %d", i)
			}
			inString = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unexpected '}' at offset %d", i)
			}
			if depth == 0 {
				objs = append(objs, data[start:i+1])
				start = -1
			}
		case ' ', '\t', '\r', '\n':
		default:
			if depth == 0 {
				return nil, fmt.Errorf("unexpected byte %q outside object at offset %d", b, i)
			}
		}
	}
	if inString || depth != 0 {
		return nil, errors.New("unterminated JSON object in go list output")
	}
	return objs, nil
}

func cleanGoEnv(env []string) []string {
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if strings.HasPrefix(entry, "GOFLAGS=") || strings.HasPrefix(entry, "GOWORK=") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "GOFLAGS=", "GOWORK=off")
}

func packageFiles(modDir string, pkg listPackage) ([]string, error) {
	pkgDir, err := filepath.EvalSymlinks(pkg.Dir)
	if err != nil {
		return nil, fmt.Errorf("package %s dir: %w", pkg.ImportPath, err)
	}
	var names []string
	for _, list := range [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.IgnoredGoFiles} {
		for _, name := range list {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			names = append(names, name)
		}
	}
	for _, list := range [][]string{
		pkg.CFiles, pkg.CXXFiles, pkg.MFiles, pkg.HFiles, pkg.FFiles,
		pkg.SFiles, pkg.SwigFiles, pkg.SwigCXXFiles, pkg.SysoFiles,
		pkg.IgnoredOtherFiles, pkg.EmbedFiles,
	} {
		names = append(names, list...)
	}
	rels := make([]string, 0, len(names))
	for _, name := range names {
		full := filepath.Join(pkgDir, filepath.FromSlash(name))
		rel, err := filepath.Rel(modDir, full)
		if err != nil {
			return nil, fmt.Errorf("package %s file %s: %w", pkg.ImportPath, name, err)
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
			return nil, fmt.Errorf("package %s file %s escapes module directory", pkg.ImportPath, name)
		}
		rels = append(rels, relSlash)
	}
	slices.Sort(rels)
	return slices.Compact(rels), nil
}

func externalModuleKey(m *listModule) string {
	key := m.Path + "@" + m.Version
	if m.Replace != nil {
		key += "=>" + m.Replace.Path
		if m.Replace.Version != "" {
			key += "@" + m.Replace.Version
		}
	}
	return key
}
