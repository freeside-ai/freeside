package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/mod/modfile"

	"github.com/freeside-ai/freeside/daemon/internal/gocomment"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: freeside-comment-strip <file.go>...")
		return 2
	}
	for _, path := range args {
		if filepath.Ext(path) != ".go" {
			_, _ = fmt.Fprintf(stderr, "freeside-comment-strip: %s: not a .go file\n", path)
			return 2
		}
	}
	modules := map[string]gocomment.Options{}
	for _, path := range args {
		if err := stripFile(path, modules, stdout, stderr); err != nil {
			_, _ = fmt.Fprintf(stderr, "freeside-comment-strip: %s: %v\n", path, err)
			return 2
		}
	}
	return 0
}

func stripFile(path string, modules map[string]gocomment.Options, stdout, stderr io.Writer) error {
	opts, err := moduleOptions(filepath.Dir(path), modules)
	if err != nil {
		return err
	}
	info, err := os.Stat(path) //nolint:gosec // G703: the caller names the files to strip
	if err != nil {
		return err
	}
	src, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the files to strip
	if err != nil {
		return err
	}
	stripped, generated, err := gocomment.Strip(path, src, opts)
	if err != nil {
		return err
	}
	if generated {
		_, _ = fmt.Fprintf(stderr, "freeside-comment-strip: %s: generated, skipped\n", path)
		return nil
	}
	if bytes.Equal(stripped, src) {
		return nil
	}
	if err := os.WriteFile(path, stripped, info.Mode().Perm()); err != nil { //nolint:gosec // G703: the caller names the files to strip
		return err
	}
	_, _ = fmt.Fprintln(stdout, path)
	return nil
}

func moduleOptions(dir string, modules map[string]gocomment.Options) (gocomment.Options, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return gocomment.Options{}, err
	}
	if opts, ok := modules[abs]; ok {
		return opts, nil
	}
	for search := abs; ; search = filepath.Dir(search) {
		gomod := filepath.Join(search, "go.mod")
		data, err := os.ReadFile(gomod) //nolint:gosec // G304: the go.mod above a file the caller named
		if errors.Is(err, fs.ErrNotExist) {
			if filepath.Dir(search) == search {
				return gocomment.Options{}, errors.New("no go.mod above the file")
			}
			continue
		}
		if err != nil {
			return gocomment.Options{}, err
		}
		file, err := modfile.Parse(gomod, data, nil)
		if err != nil {
			return gocomment.Options{}, err
		}
		if file.Module == nil {
			return gocomment.Options{}, fmt.Errorf("%s names no module", gomod)
		}
		opts := gocomment.Options{ModulePath: file.Module.Mod.Path}
		if file.Go != nil {
			opts.LangVersion = "go" + file.Go.Version
		}
		modules[abs] = opts
		return opts, nil
	}
}
