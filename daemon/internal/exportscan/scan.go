package exportscan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var credentialRules = credentialpattern.All()

const scanChunkBytes = 1 << 20

const scanOverlapBytes = 4 << 10

type Scanner struct{}

func (Scanner) Scan(ctx context.Context, dir string) error {
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rule, matched, err := scanFile(ctx, path)
		if err != nil {
			return err
		}
		if matched {
			rel, relErr := filepath.Rel(dir, path)
			if relErr != nil {
				rel = filepath.Base(path)
			}
			return &runnerio.OutputScanRefusal{Rule: rule.ID, File: filepath.ToSlash(rel)}
		}
		return nil
	})
}

func scanFile(ctx context.Context, path string) (credentialpattern.Rule, bool, error) {
	f, err := os.Open(path) //nolint:gosec // G304: gate-extracted export path handed to this scanner
	if err != nil {
		return credentialpattern.Rule{}, false, fmt.Errorf("scan export file: %w", err)
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, 0, scanChunkBytes+scanOverlapBytes)
	chunk := make([]byte, scanChunkBytes)
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return credentialpattern.Rule{}, false, ctxErr
		}
		n, readErr := f.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			for _, rule := range credentialRules {
				if rule.Pattern.Match(buf) {
					return rule, true, nil
				}
			}
			if len(buf) > scanOverlapBytes {
				buf = append(buf[:0], buf[len(buf)-scanOverlapBytes:]...)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return credentialpattern.Rule{}, false, nil
			}
			return credentialpattern.Rule{}, false, fmt.Errorf("scan export file: %w", readErr)
		}
	}
}
