package export

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxEvidenceDescriptorBytes = 1 << 20

var errReservedAbsent = errors.New("reserved evidence path is absent")

type resolvedEvidenceSource struct {
	source EvidenceSource
	size   int64
}

func resolveEvidence(fsys fs.FS, opts Options) ([]resolvedEvidenceSource, error) {
	info, err := lstatUnderReserved(fsys, EvidenceDescriptorPath)
	if err != nil {
		if errors.Is(err, errReservedAbsent) {
			return nil, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("evidence descriptor %q: %w", EvidenceDescriptorPath, ErrEvidenceSourceNotRegular)
	}
	if err := opts.checkLinks(EvidenceDescriptorPath, info); err != nil {
		return nil, err
	}
	raw, err := readReservedFile(fsys, EvidenceDescriptorPath, maxEvidenceDescriptorBytes)
	if err != nil {
		return nil, err
	}
	desc, err := DecodeEvidenceSourceManifest(raw)
	if err != nil {
		return nil, err
	}

	resolved := make([]resolvedEvidenceSource, 0, len(desc.Sources))
	var total int64
	for _, s := range desc.Sources {
		finfo, err := lstatUnderReserved(fsys, s.Path)
		if err != nil {
			if errors.Is(err, errReservedAbsent) {
				return nil, fmt.Errorf("evidence source %q path %q: %w", s.Label, s.Path, ErrEvidenceSourceMissing)
			}
			return nil, err
		}
		if !finfo.Mode().IsRegular() {
			return nil, fmt.Errorf("evidence source %q path %q: %w", s.Label, s.Path, ErrEvidenceSourceNotRegular)
		}
		if err := opts.checkLinks(s.Path, finfo); err != nil {
			return nil, err
		}
		size := finfo.Size()
		if opts.MaxEvidenceBlobBytes > 0 && size > opts.MaxEvidenceBlobBytes {
			return nil, fmt.Errorf("evidence source %q: %d bytes: %w", s.Label, size, ErrEvidenceBlobTooLarge)
		}
		if opts.MaxEvidenceTotalBytes > 0 && size > opts.MaxEvidenceTotalBytes-total {
			return nil, fmt.Errorf("evidence source %q: %w", s.Label, ErrEvidenceBudgetExhausted)
		}
		if s.MediaType == "text/markdown" {
			if err := validateUTF8EvidenceSource(fsys, s.Path, size); err != nil {
				return nil, fmt.Errorf("evidence source %q content does not match declared media_type %q: %w",
					s.Label, s.MediaType, err)
			}
		}
		total += size
		resolved = append(resolved, resolvedEvidenceSource{source: s, size: size})
	}
	return resolved, nil
}

func validateUTF8EvidenceSource(fsys fs.FS, sourcePath string, size int64) error {
	if size <= 0 {
		return ErrInvalidUTF8
	}
	f, err := fsys.Open(sourcePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReader(f)
	for {
		r, width, readErr := reader.ReadRune()
		switch {
		case errors.Is(readErr, io.EOF):
			return nil
		case readErr != nil:
			return readErr
		case r == utf8.RuneError && width == 1:
			return ErrInvalidUTF8
		}
	}
}

func writeEvidence(fsys fs.FS, outDir string, sources []resolvedEvidenceSource, opts Options) error {
	if len(sources) == 0 {
		return nil
	}
	bw, err := newBlobWriter(outDir, EvidenceBlobsDirname, opts.syncBlobs())
	if err != nil {
		return err
	}
	entries := make([]EvidenceEntry, 0, len(sources))
	for _, rs := range sources {
		res, err := bw.digestAndStore(fsys, rs.source.Path, true, nil)
		if err != nil {
			return err
		}
		if res.size != rs.size {
			return fmt.Errorf("evidence source %q: size %d became %d: %w", rs.source.Label, rs.size, res.size, ErrWorkspaceChanged)
		}
		entries = append(entries, EvidenceEntry{
			Label:      rs.source.Label,
			MediaType:  rs.source.MediaType,
			Size:       res.size,
			Digest:     res.digest,
			Provenance: rs.source.provenance(),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare([]byte(entries[i].Label), []byte(entries[j].Label)) < 0
	})
	m := EvidenceManifest{Version: EvidenceManifestVersion, Entries: entries}
	body, err := m.Encode()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, EvidenceFilename), body, 0o600); err != nil {
		return fmt.Errorf("write evidence manifest: %w", err)
	}
	return nil
}

func lstatUnderReserved(fsys fs.FS, p string) (fs.FileInfo, error) {
	parts := strings.Split(p, "/")
	prefix := ""
	for i, part := range parts {
		if prefix == "" {
			prefix = part
		} else {
			prefix += "/" + part
		}
		info, err := fs.Lstat(fsys, prefix)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, errReservedAbsent
			}
			return nil, fmt.Errorf("lstat %q: %w", prefix, err)
		}
		if i == len(parts)-1 {
			return info, nil
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsDir() {
			return nil, fmt.Errorf("evidence path %q: component %q is not a directory: %w", p, prefix, ErrEvidenceSourceNotRegular)
		}
	}
	return nil, fmt.Errorf("evidence path %q: %w", p, ErrEvidenceSourceMissing)
}

func readReservedFile(fsys fs.FS, p string, limit int64) ([]byte, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", p, err)
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("evidence descriptor %q: %w", p, ErrEvidenceDescriptorTooLarge)
	}
	return raw, nil
}
