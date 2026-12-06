package ward

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxProofBytes = 64 << 10

const maxArchivePathBytes = 4 << 10

func redactPath(p string) string {
	return domain.RedactedName(p)
}

var errExtractionCap = errors.New("extraction cap exhausted")

var errBlobMismatch = errors.New("blob mismatch")

type exportOutput struct {
	Dir               string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
}

func (b *Backend) verifyExport(ctx context.Context, tarPath, destDir string) (*exportOutput, error) {
	if err := b.extractHandoff(tarPath, destDir); err != nil {
		return nil, err
	}
	out, err := b.verifyMaterializedExport(ctx, destDir)
	if err != nil {
		return nil, err
	}
	if err := syncMaterializedExport(destDir); err != nil {
		return nil, failw(CheckExportVerification, err, "make verified export durable: %v", err)
	}
	return out, nil
}

func prepareExportRoot(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create export root: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("inspect export root: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("export root is not a daemon-owned directory")
	}
	if err := atomicfile.SyncDir(root); err != nil {
		return fmt.Errorf("sync export root: %w", err)
	}
	if err := atomicfile.SyncDir(filepath.Dir(root)); err != nil {
		return fmt.Errorf("sync export root parent: %w", err)
	}
	return nil
}

func syncMaterializedExport(root string) error {
	var dirs []string
	if err := filepath.WalkDir(root, func(
		path string, entry fs.DirEntry, walkErr error,
	) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		file, err := os.Open(path) //nolint:gosec // verified gate-owned output
		if err != nil {
			return err
		}
		syncErr := file.Sync()
		closeErr := file.Close()
		return errors.Join(syncErr, closeErr)
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := atomicfile.SyncDir(dirs[i]); err != nil {
			return err
		}
	}
	return atomicfile.SyncDir(filepath.Dir(root))
}

func (b *Backend) verifyMaterializedExport(ctx context.Context, destDir string) (*exportOutput, error) {
	if err := verifyMaterializedTree(destDir); err != nil {
		return nil, err
	}
	manifest, repoRef, err := b.verifyManifest(destDir)
	if err != nil {
		return nil, err
	}
	evidence, evidencePresent, evidenceRef, err := b.verifyEvidence(destDir)
	if err != nil {
		return nil, err
	}
	planPresent, err := b.verifyCommitPlan(destDir)
	if err != nil {
		return nil, err
	}
	if err := verifyNoStrays(destDir, repoRef, evidenceRef, evidencePresent, planPresent); err != nil {
		return nil, err
	}
	out := &exportOutput{Dir: destDir, Manifest: manifest, Evidence: evidence, EvidencePresent: evidencePresent, CommitPlanPresent: planPresent}
	if err := b.cfg.Scanner.Scan(ctx, destDir); err != nil {
		return nil, evidencef(CheckExportVerification, "%s", scanRefusalReason(err, out))
	}
	return out, nil
}

func scanRefusalReason(err error, out *exportOutput) string {
	var refusal *OutputScanRefusal
	if !errors.As(err, &refusal) {
		return "output scan refused the export (details withheld)"
	}
	rule := "an unnamed credential rule"
	for _, known := range credentialpattern.All() {
		if refusal.Rule == known.ID {
			rule = "credential rule " + known.ID
			break
		}
	}
	return fmt.Sprintf("output scan refused the export: %s matched %s", scannedItem(refusal.File, out), rule)
}

func scannedItem(file string, out *exportOutput) string {
	switch file {
	case export.ManifestFilename:
		return "the repo manifest"
	case export.EvidenceFilename:
		if out.EvidencePresent {
			return "the evidence manifest"
		}
	case export.CommitPlanFilename:
		if out.CommitPlanPresent {
			return "the commit plan"
		}
	}
	if hexDigest, ok := strings.CutPrefix(file, "blobs/sha256/"); ok {
		var paths []string
		for _, e := range out.Manifest.Entries {
			if e.Kind == export.EntryRegular && !e.BlobOmitted && contentaddr.Hex(string(*e.Digest)) == hexDigest {
				paths = append(paths, e.Path)
			}
		}
		if len(paths) > 0 {
			return "workspace file " + namedWithOthers(paths)
		}
	}
	if hexDigest, ok := strings.CutPrefix(file, export.EvidenceBlobsDirname+"/sha256/"); ok && out.EvidencePresent {
		var labels []string
		for _, e := range out.Evidence.Entries {
			if contentaddr.Hex(string(e.Digest)) == hexDigest {
				labels = append(labels, e.Label)
			}
		}
		if len(labels) > 0 {
			return "evidence item " + namedWithOthers(labels)
		}
	}
	return "an unnamed exported file"
}

func namedWithOthers(names []string) string {
	shown := screenedName(names[0])
	if len(names) == 1 {
		return shown
	}
	return fmt.Sprintf("%s (and %d more with the same content)", shown, len(names)-1)
}

func screenedName(name string) string {
	for _, rule := range credentialpattern.All() {
		if rule.Pattern.MatchString(name) {
			return redactPath(name)
		}
	}
	return strconv.Quote(name)
}

func verifyMaterializedTree(destDir string) error {
	return filepath.WalkDir(destDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return failf(CheckExportVerification, "walk output failed")
		}
		if p == destDir || d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return evidencef(CheckExportVerification, "output carries non-regular member %s",
				redactPath(filepath.ToSlash(filepath.Base(p))))
		}
		return nil
	})
}

func (b *Backend) verifyCommitPlan(destDir string) (bool, error) {
	f, err := os.Open(filepath.Join(destDir, export.CommitPlanFilename)) //nolint:gosec // gate-owned extraction dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, failf(CheckExportVerification, "read commit plan")
	}
	defer f.Close() //nolint:errcheck // read-only handle
	info, err := f.Stat()
	if err != nil {
		return false, failf(CheckExportVerification, "stat commit plan")
	}
	if !info.Mode().IsRegular() {
		return false, evidencef(CheckExportVerification, "commit plan is not a regular file")
	}
	if info.Size() > b.cfg.MaxManifestBytes {
		return false, evidencef(CheckExportVerification, "commit plan exceeds the byte cap")
	}
	return true, nil
}

func (b *Backend) extractHandoff(tarPath, destDir string) error {
	f, err := os.Open(tarPath) //nolint:gosec // gate-generated temp path, never external input
	if err != nil {
		return failw(CheckExportVerification, err, "open exported archive: %v", err)
	}
	defer f.Close() //nolint:errcheck // read-only handle

	handoffRel := strings.TrimPrefix(b.cfg.HandoffDir, "/")

	var extracted int64
	var outputEntries int
	seenDirs := map[string]struct{}{"": {}}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return failw(CheckExportVerification, err, "read exported archive: %v", err)
		}
		if len(hdr.Name) > maxArchivePathBytes {
			return evidencef(CheckExportVerification, "archive entry path exceeds the length cap")
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") {
			return evidencef(CheckExportVerification, "archive entry %s escapes the archive root", redactPath(hdr.Name))
		}
		if name != handoffRel && !strings.HasPrefix(name, handoffRel+"/") {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(name, handoffRel), "/")
		if rel == "" {
			if hdr.Typeflag != tar.TypeDir {
				return evidencef(CheckExportVerification, "handoff root is not a directory")
			}
			continue
		}
		parent := path.Dir(rel)
		if parent == "." {
			parent = ""
		}
		if _, ok := seenDirs[parent]; !ok {
			return evidencef(CheckExportVerification, "handoff output parent directory was not declared")
		}
		outputEntries++
		if outputEntries > b.cfg.MaxExportEntries {
			return evidencef(CheckExportVerification, "handoff output exceeds the entry cap")
		}
		dest := filepath.Join(destDir, filepath.FromSlash(rel))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(dest, 0o750); err != nil {
				return failf(CheckExportVerification, "create output dir for entry %s failed", redactPath(name))
			}
			seenDirs[rel] = struct{}{}
		case tar.TypeReg:
			n, err := extractFile(tr, dest, b.cfg.MaxExportBytes-extracted)
			extracted += n
			if err != nil {
				if errors.Is(err, errExtractionCap) {
					return evidencef(CheckExportVerification, "extract entry %s: %v", redactPath(name), err)
				}
				return failw(CheckExportVerification, err, "extract entry %s: %v", redactPath(name), err)
			}
		default:
			return evidencef(CheckExportVerification,
				"handoff output entry %s has non-regular type %q", redactPath(name), string(hdr.Typeflag))
		}
	}
	return nil
}

func extractFile(r io.Reader, dest string, budget int64) (int64, error) {
	if budget < 0 {
		return 0, errExtractionCap
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // dest is joined under the gate-owned destDir
	if err != nil {
		return 0, errors.New("create destination file failed")
	}
	n, err := io.Copy(f, io.LimitReader(r, budget))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, errors.New("write failed")
	}
	if n == budget {
		var probe [1]byte
		if m, perr := io.ReadFull(r, probe[:]); m > 0 {
			return n, errExtractionCap
		} else if perr != nil && !errors.Is(perr, io.EOF) {
			return n, errors.New("read failed")
		}
	}
	return n, nil
}

func (b *Backend) verifyManifest(destDir string) (export.Manifest, map[string]bool, error) {
	var manifest export.Manifest
	mf, err := os.Open(filepath.Join(destDir, export.ManifestFilename)) //nolint:gosec // gate-owned extraction dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return manifest, nil, evidencef(CheckExportVerification, "manifest is missing")
		}
		return manifest, nil, failw(CheckExportVerification, err, "read manifest: %v", err)
	}
	defer mf.Close() //nolint:errcheck // read-only handle
	raw, err := io.ReadAll(io.LimitReader(mf, b.cfg.MaxManifestBytes+1))
	if err != nil {
		return manifest, nil, failw(CheckExportVerification, err, "read manifest: %v", err)
	}
	if int64(len(raw)) > b.cfg.MaxManifestBytes {
		return manifest, nil, evidencef(CheckExportVerification, "manifest exceeds the %d-byte cap", b.cfg.MaxManifestBytes)
	}
	if err := RejectDuplicateJSONKeys(raw); err != nil {
		return manifest, nil, evidencef(CheckExportVerification, "manifest is not canonical %s JSON", export.ManifestVersion)
	}
	if err := strictjson.Decode(
		raw, &manifest, strictjson.TolerateInvalidUTF8, strictjson.Limit(b.cfg.MaxManifestBytes),
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return manifest, nil, evidencef(CheckExportVerification, "manifest carries trailing bytes after the first JSON value")
		}
		return manifest, nil, evidencef(CheckExportVerification, "manifest is not valid %s JSON", export.ManifestVersion)
	}
	if err := manifest.Validate(); err != nil {
		return manifest, nil, evidencef(CheckExportVerification, "manifest failed %s validation", export.ManifestVersion)
	}

	referenced := make(map[string]bool)
	verified := make(map[string]bool)
	for _, e := range manifest.Entries {
		if e.Kind != export.EntryRegular || e.BlobOmitted {
			continue
		}
		hexDigest := contentaddr.Hex(string(*e.Digest))
		rel := path.Join("blobs", "sha256", hexDigest)
		referenced[rel] = true
		key := hexDigest + ":" + strconv.FormatInt(*e.Size, 10)
		if verified[key] {
			continue
		}
		verified[key] = true
		if err := verifyBlob(filepath.Join(destDir, filepath.FromSlash(rel)), hexDigest, *e.Size); err != nil {
			if !errors.Is(err, errBlobMismatch) {
				return manifest, nil, failw(CheckExportVerification, err, "blob %s read failed: %v", redactPath(hexDigest), err)
			}
			return manifest, nil, evidencef(CheckExportVerification, "blob %s failed verification: %v", redactPath(hexDigest), err)
		}
	}
	return manifest, referenced, nil
}

func (b *Backend) verifyEvidence(destDir string) (export.EvidenceManifest, bool, map[string]bool, error) {
	var em export.EvidenceManifest
	ef, err := os.Open(filepath.Join(destDir, export.EvidenceFilename)) //nolint:gosec // gate-owned extraction dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return em, false, nil, nil
		}
		return em, false, nil, failw(CheckExportVerification, err, "read evidence manifest: %v", err)
	}
	defer ef.Close() //nolint:errcheck // read-only handle
	raw, err := io.ReadAll(io.LimitReader(ef, b.cfg.MaxManifestBytes+1))
	if err != nil {
		return em, false, nil, failw(CheckExportVerification, err, "read evidence manifest: %v", err)
	}
	if int64(len(raw)) > b.cfg.MaxManifestBytes {
		return em, false, nil, evidencef(CheckExportVerification, "evidence manifest exceeds the %d-byte cap", b.cfg.MaxManifestBytes)
	}
	em, err = export.DecodeEvidenceManifest(raw)
	if err != nil {
		return export.EvidenceManifest{}, false, nil, evidencef(CheckExportVerification, "evidence manifest is not valid %s", export.EvidenceManifestVersion)
	}

	referenced := make(map[string]bool)
	verified := make(map[string]bool)
	for _, e := range em.Entries {
		hexDigest := contentaddr.Hex(string(e.Digest))
		rel := path.Join(export.EvidenceBlobsDirname, "sha256", hexDigest)
		referenced[rel] = true
		key := hexDigest + ":" + strconv.FormatInt(e.Size, 10)
		if verified[key] {
			continue
		}
		verified[key] = true
		if err := verifyBlob(filepath.Join(destDir, filepath.FromSlash(rel)), hexDigest, e.Size); err != nil {
			if !errors.Is(err, errBlobMismatch) {
				return export.EvidenceManifest{}, false, nil, failw(CheckExportVerification, err, "evidence blob %s read failed: %v", redactPath(hexDigest), err)
			}
			return export.EvidenceManifest{}, false, nil, evidencef(CheckExportVerification, "evidence blob %s failed verification: %v", redactPath(hexDigest), err)
		}
	}
	return em, true, referenced, nil
}

func verifyBlob(blobPath, wantHex string, wantSize int64) error {
	f, err := os.Open(blobPath) //nolint:gosec // path built from a validated manifest digest under the gate-owned dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: missing", errBlobMismatch)
		}
		return errors.New("unreadable")
	}
	defer f.Close() //nolint:errcheck // read-only handle
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return errors.New("read failed")
	}
	if n != wantSize {
		return fmt.Errorf("%w: size does not match the manifest", errBlobMismatch)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantHex {
		return fmt.Errorf("%w: content does not match the manifest digest", errBlobMismatch)
	}
	return nil
}

func verifyNoStrays(destDir string, repoRef, evidenceRef map[string]bool, evidencePresent, planPresent bool) error {
	allowedDirs := map[string]bool{"": true, "blobs": true, "blobs/sha256": true}
	if evidencePresent {
		allowedDirs[export.EvidenceBlobsDirname] = true
		allowedDirs[export.EvidenceBlobsDirname+"/sha256"] = true
	}
	return filepath.WalkDir(destDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return failf(CheckExportVerification, "walk output failed")
		}
		rel, err := filepath.Rel(destDir, p)
		if err != nil {
			return failf(CheckExportVerification, "walk output failed")
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if allowedDirs[rel] {
				return nil
			}
			return evidencef(CheckExportVerification, "output carries unreferenced directory %s", redactPath(rel))
		}
		if !d.Type().IsRegular() {
			return evidencef(CheckExportVerification, "output carries non-regular member %s", redactPath(rel))
		}
		if rel == export.ManifestFilename || repoRef[rel] {
			return nil
		}
		if evidencePresent && (rel == export.EvidenceFilename || evidenceRef[rel]) {
			return nil
		}
		if planPresent && rel == export.CommitPlanFilename {
			return nil
		}
		return evidencef(CheckExportVerification, "output carries unreferenced file %s", redactPath(rel))
	})
}
