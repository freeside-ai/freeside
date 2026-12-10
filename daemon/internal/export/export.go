package export

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Options struct {
	MaxBlobBytes          int64
	MaxTotalBlobBytes     int64
	MaxBlobs              int
	MaxEntries            int
	MaxEvidenceBlobBytes  int64
	MaxEvidenceTotalBytes int64
	MaxCommitPlanBytes    int64
	RefuseLinkedFiles     bool
	SkipBlobSync          bool
}

const DefaultMaxBlobs = 9_000

func DefaultOptions() Options {
	return Options{
		MaxBlobBytes:          100 << 20,
		MaxTotalBlobBytes:     1 << 30,
		MaxBlobs:              DefaultMaxBlobs,
		MaxEntries:            1_000_000,
		MaxEvidenceBlobBytes:  100 << 20,
		MaxEvidenceTotalBytes: 1 << 30,
	}
}

func (o Options) syncBlobs() bool {
	return !o.SkipBlobSync
}

const ManifestFilename = "manifest.json"

func Export(fsys fs.FS, outDir string, opts Options) (Manifest, error) {
	if err := ensureEmptyOutput(outDir); err != nil {
		return Manifest{}, err
	}
	entries, err := walkWorkspace(fsys, opts)
	if err != nil {
		return Manifest{}, err
	}
	evidence, err := resolveEvidence(fsys, opts)
	if err != nil {
		return Manifest{}, err
	}
	maxCommitPlanBytes := opts.MaxCommitPlanBytes
	if maxCommitPlanBytes == 0 {
		maxCommitPlanBytes = DefaultMaxCommitPlanBytes
	}
	if maxCommitPlanBytes < 0 {
		return Manifest{}, fmt.Errorf("negative commit-plan cap")
	}
	plan, err := resolveCommitPlan(fsys, maxCommitPlanBytes, opts)
	if err != nil {
		return Manifest{}, err
	}
	if err := writeBlobs(fsys, outDir, entries, opts); err != nil {
		return Manifest{}, err
	}
	if entries == nil {
		entries = []Entry{}
	}
	m := Manifest{Version: ManifestVersion, Entries: entries}
	body, err := m.Encode()
	if err != nil {
		return Manifest{}, err
	}
	if err := writeEvidence(fsys, outDir, evidence, opts); err != nil {
		return Manifest{}, err
	}
	if err := writeCommitPlan(outDir, plan); err != nil {
		return Manifest{}, err
	}
	if err := os.WriteFile(filepath.Join(outDir, ManifestFilename), body, 0o600); err != nil {
		return Manifest{}, fmt.Errorf("write manifest: %w", err)
	}
	return m, nil
}

func writeBlobs(fsys fs.FS, outDir string, entries []Entry, opts Options) error {
	bw, err := newBlobWriter(outDir, "blobs", opts.syncBlobs())
	if err != nil {
		return err
	}
	var written int64
	digest := func(i int, capture io.Writer) error {
		e := &entries[i]
		store := blobAllowed(*e.Size, written, bw.blobs(), opts)
		res, err := bw.digestAndStore(fsys, e.Path, store, capture)
		if err != nil {
			return err
		}
		if res.size != *e.Size {
			return fmt.Errorf("file %q: size %d became %d: %w", e.Path, *e.Size, res.size, ErrWorkspaceChanged)
		}
		written += res.bytesWritten
		e.Digest = &res.digest
		e.BlobOmitted = !res.stored
		return nil
	}

	hint := newIgnoreHint()
	var rulesFiles []int
	for i, e := range entries {
		if e.Kind == EntryRegular && isIgnoreFile(e.Path) {
			rulesFiles = append(rulesFiles, i)
		}
	}
	slices.SortStableFunc(rulesFiles, func(a, b int) int {
		return cmp.Compare(strings.Count(entries[a].Path, "/"), strings.Count(entries[b].Path, "/"))
	})
	for _, i := range rulesFiles {
		e := entries[i]
		if hint.underIgnoredDir(e.Path) {
			continue
		}
		var content *bytes.Buffer
		if *e.Size <= maxIgnoreFileBytes {
			content = &bytes.Buffer{}
		}
		if err := digest(i, writerOrNil(content)); err != nil {
			return err
		}
		if content != nil {
			hint.add(e.Path, content.Bytes())
		}
	}
	hint.forgetVerdicts()

	var ignored []int
	for i, e := range entries {
		if e.Kind != EntryRegular || e.Digest != nil {
			continue
		}
		if hint.ignored(e.Path) {
			ignored = append(ignored, i)
			continue
		}
		if err := digest(i, nil); err != nil {
			return err
		}
	}
	for _, i := range ignored {
		if err := digest(i, nil); err != nil {
			return err
		}
	}
	return nil
}

func writerOrNil(b *bytes.Buffer) io.Writer {
	if b == nil {
		return nil
	}
	return b
}

func blobAllowed(size, written int64, blobs int, opts Options) bool {
	if opts.MaxBlobBytes > 0 && size > opts.MaxBlobBytes {
		return false
	}
	if opts.MaxTotalBlobBytes > 0 && size > opts.MaxTotalBlobBytes-written {
		return false
	}
	if opts.MaxBlobs > 0 && blobs >= opts.MaxBlobs {
		return false
	}
	return true
}

func ensureEmptyOutput(outDir string) error {
	existing, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(outDir, 0o750); err != nil {
				return fmt.Errorf("create output directory: %w", err)
			}
			return nil
		}
		return fmt.Errorf("inspect output directory: %w", err)
	}
	if len(existing) > 0 {
		return fmt.Errorf("output directory %q holds %d entries: %w", outDir, len(existing), ErrOutputNotEmpty)
	}
	return nil
}
