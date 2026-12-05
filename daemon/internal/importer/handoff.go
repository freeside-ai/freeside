package importer

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func loadManifest(handoffDir string, pol Policy) (export.Manifest, error) {
	name := filepath.Join(handoffDir, export.ManifestFilename)
	f, err := openRegular(name, ErrManifestUnreadable)
	if err != nil {
		return export.Manifest{}, fmt.Errorf("open manifest: %w: %w", ErrManifestUnreadable, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, pol.MaxManifestBytes+1))
	if err != nil {
		return export.Manifest{}, fmt.Errorf("read manifest: %w: %w", ErrManifestUnreadable, err)
	}
	if int64(len(data)) > pol.MaxManifestBytes {
		return export.Manifest{}, fmt.Errorf("manifest exceeds %d bytes: %w", pol.MaxManifestBytes, ErrManifestTooLarge)
	}
	if !utf8.Valid(data) {
		return export.Manifest{}, fmt.Errorf("manifest bytes: %w: %w", ErrManifestInvalid, export.ErrInvalidUTF8)
	}
	if manifestEntryCountExceeds(data, pol.MaxEntries) {
		return export.Manifest{}, fmt.Errorf("entries exceed the cap of %d: %w", pol.MaxEntries, ErrManifestTooLarge)
	}
	var m export.Manifest
	if err := strictjson.Decode(
		data, &m, strictjson.RejectInvalidUTF8, strictjson.Limit(pol.MaxManifestBytes),
	); err != nil {
		if errors.Is(err, strictjson.ErrInvalidUTF8) {
			return export.Manifest{}, fmt.Errorf("manifest bytes: %w: %w", ErrManifestInvalid, export.ErrInvalidUTF8)
		}
		if errors.Is(err, strictjson.ErrTrailingData) {
			return export.Manifest{}, fmt.Errorf("manifest carries trailing content: %w", ErrManifestInvalid)
		}
		return export.Manifest{}, fmt.Errorf("decode manifest: %w: %w", ErrManifestInvalid, err)
	}
	if len(m.Entries) > pol.MaxEntries {
		return export.Manifest{}, fmt.Errorf("%d entries exceed the cap of %d: %w", len(m.Entries), pol.MaxEntries, ErrManifestTooLarge)
	}
	if err := m.Validate(); err != nil {
		return export.Manifest{}, fmt.Errorf("%w: %w", ErrManifestInvalid, err)
	}
	if err := capPaths(m, pol); err != nil {
		return export.Manifest{}, err
	}
	return m, nil
}

func capPaths(m export.Manifest, pol Policy) error {
	for _, e := range m.Entries {
		name, depth := e.Path, 0
		if e.Kind == export.EntryInvalidPath {
			name = e.PathHex
		} else {
			depth = strings.Count(e.Path, "/") + 1
		}
		if int64(len(name)) > pol.MaxPathBytes {
			return fmt.Errorf("entry path length %d exceeds the cap of %d: %w", len(name), pol.MaxPathBytes, ErrManifestTooLarge)
		}
		if depth > pol.MaxPathDepth {
			return fmt.Errorf("entry path depth %d exceeds the cap of %d: %w", depth, pol.MaxPathDepth, ErrManifestTooLarge)
		}
	}
	return nil
}
