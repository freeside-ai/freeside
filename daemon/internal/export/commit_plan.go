package export

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const CommitPlanFilename = ".freeside-commit-plan.json"

var (
	commitPlanPathFold  = cases.Fold()
	commitPlanComponent = commitPlanPathFold.String(norm.NFC.String(CommitPlanFilename))
)

func IsCommitPlanNamespacePath(p string) bool {
	component, _, _ := strings.Cut(p, "/")
	return commitPlanPathFold.String(norm.NFC.String(component)) == commitPlanComponent
}

const DefaultMaxCommitPlanBytes int64 = 64 << 20

func resolveCommitPlan(fsys fs.FS, maxBytes int64, opts Options) ([]byte, error) {
	info, err := fs.Lstat(fsys, CommitPlanFilename)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("lstat commit plan: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("commit plan %q: %w", CommitPlanFilename, ErrCommitPlanNotRegular)
	}
	if err := opts.checkLinks(CommitPlanFilename, info); err != nil {
		return nil, err
	}
	f, err := fsys.Open(CommitPlanFilename)
	if err != nil {
		return nil, fmt.Errorf("open commit plan: %w", err)
	}
	defer func() { _ = f.Close() }()
	r := io.Reader(f)
	if maxBytes > 0 {
		r = io.LimitReader(f, maxBytes+1)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read commit plan: %w", err)
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("commit plan %q: %w", CommitPlanFilename, ErrCommitPlanTooLarge)
	}
	if int64(len(raw)) != info.Size() {
		return nil, fmt.Errorf("commit plan size %d became %d: %w", info.Size(), len(raw), ErrWorkspaceChanged)
	}
	return raw, nil
}

func writeCommitPlan(outDir string, raw []byte) error {
	if raw == nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(outDir, CommitPlanFilename), raw, 0o600); err != nil {
		return fmt.Errorf("write commit plan: %w", err)
	}
	return nil
}
