package importer

import (
	"crypto/sha1" //nolint:gosec // G505: git object identity under the sha1 object format, not cryptographic integrity
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

type blobHasher struct {
	h    hash.Hash
	size int64
}

func newBlobHasher() *blobHasher {
	return &blobHasher{h: sha256.New()}
}

func (b *blobHasher) Write(p []byte) (int, error) {
	b.size += int64(len(p))
	return b.h.Write(p)
}

func (b *blobHasher) digest() export.Digest {
	return export.Digest(contentaddr.Format(b.h.Sum(nil)))
}

type blobInfo struct {
	size         int64
	gitOID       string
	verifiedPath string
}

func verifyBlobs(handoffDir, scratch string, m export.Manifest, em export.EvidenceManifest, emPresent, planPresent bool, pol Policy) (repo, evidence map[export.Digest]blobInfo, err error) {
	repoNeeded := make(map[export.Digest]int64, len(m.Entries))
	var repoTotal int64
	for _, e := range m.Entries {
		if e.Kind != export.EntryRegular || e.BlobOmitted {
			continue
		}
		if err := accumulateNeeded(repoNeeded, &repoTotal, *e.Digest, *e.Size, pol.MaxBlobBytes, pol.MaxTotalBytes); err != nil {
			return nil, nil, err
		}
	}
	evidenceNeeded := make(map[export.Digest]int64, len(em.Entries))
	var evidenceTotal int64
	for _, e := range em.Entries {
		if err := accumulateNeeded(evidenceNeeded, &evidenceTotal, e.Digest, e.Size, pol.MaxEvidenceBlobBytes, pol.MaxEvidenceTotalBytes); err != nil {
			return nil, nil, err
		}
	}
	repoSha256, evidenceSha256, err := auditHandoffLayout(handoffDir, repoNeeded, evidenceNeeded, emPresent, planPresent, pol.dirBatch)
	if err != nil {
		return nil, nil, err
	}
	if repoSha256 != nil {
		defer func() { _ = repoSha256.Close() }()
	}
	if evidenceSha256 != nil {
		defer func() { _ = evidenceSha256.Close() }()
	}
	repo, err = snapshotChannel(scratch, "repo", repoSha256, repoNeeded)
	if err != nil {
		return nil, nil, err
	}
	evidence, err = snapshotChannel(scratch, "evidence", evidenceSha256, evidenceNeeded)
	if err != nil {
		return nil, nil, err
	}
	return repo, evidence, nil
}

func accumulateNeeded(needed map[export.Digest]int64, storedTotal *int64, digest export.Digest, size, maxBlob, maxTotal int64) error {
	if maxBlob > 0 && size > maxBlob {
		return fmt.Errorf("stored blob %s declares %d bytes, over the %d-byte cap: %w", digest, size, maxBlob, ErrBlobTooLarge)
	}
	if prev, ok := needed[digest]; ok {
		if prev != size {
			return fmt.Errorf("digest %s claimed at sizes %d and %d: %w", digest, prev, size, ErrSizeMismatch)
		}
		return nil
	}
	if maxTotal > 0 && size > maxTotal-*storedTotal {
		return fmt.Errorf("stored blobs exceed the %d-byte total cap: %w", maxTotal, ErrBlobTooLarge)
	}
	*storedTotal += size
	needed[digest] = size
	return nil
}

func snapshotChannel(scratch, name string, sha256Dir *os.File, needed map[export.Digest]int64) (map[export.Digest]blobInfo, error) {
	blobs := make(map[export.Digest]blobInfo, len(needed))
	if len(needed) == 0 {
		return blobs, nil
	}
	if sha256Dir == nil {
		for digest := range needed {
			return nil, fmt.Errorf("channel %s stores %s but has no blob directory: %w", name, digest, ErrMissingBlob)
		}
	}
	verifiedDir := filepath.Join(scratch, "verified-blobs", name)
	if err := os.MkdirAll(verifiedDir, 0o700); err != nil {
		return nil, fmt.Errorf("create verified-blob scratch for %s: %w", name, err)
	}
	for digest, size := range needed {
		verifiedPath := filepath.Join(verifiedDir, contentaddr.Hex(string(digest)))
		info, err := snapshotVerifiedBlob(sha256Dir, verifiedPath, digest, size)
		if err != nil {
			return nil, err
		}
		blobs[digest] = info
	}
	return blobs, nil
}

func auditHandoffLayout(dir string, repoNeeded, evidenceNeeded map[export.Digest]int64, evidencePresent, planPresent bool, batch int) (repoSha256, evidenceSha256 *os.File, err error) {
	root, err := openDirectory(dir, ErrHandoffUnreadable)
	if err != nil {
		return nil, nil, fmt.Errorf("open %q: %w: %w", dir, ErrHandoffUnreadable, err)
	}
	defer func() { _ = root.Close() }()
	blobsDir, evidenceDir := false, false
	if err := scanOpenDirBatched(root, dir, batch, ErrHandoffUnreadable, func(de os.DirEntry) error {
		switch {
		case de.Name() == export.ManifestFilename && de.Type().IsRegular():
			return nil
		case de.Name() == "blobs" && de.IsDir():
			blobsDir = true
			return nil
		case evidencePresent && de.Name() == export.EvidenceFilename && de.Type().IsRegular():
			return nil
		case evidencePresent && de.Name() == export.EvidenceBlobsDirname && de.IsDir():
			evidenceDir = true
			return nil
		case planPresent && de.Name() == export.CommitPlanFilename && de.Type().IsRegular():
			return nil
		default:
			return fmt.Errorf("unexpected handoff entry %q: %w", de.Name(), ErrOrphanBlob)
		}
	}); err != nil {
		return nil, nil, err
	}
	repoSha256, err = auditBlobStore(root, dir, "blobs", blobsDir, repoNeeded, batch)
	if err != nil {
		return nil, nil, err
	}
	evidenceSha256, err = auditBlobStore(root, dir, export.EvidenceBlobsDirname, evidenceDir, evidenceNeeded, batch)
	if err != nil {
		if repoSha256 != nil {
			_ = repoSha256.Close()
		}
		return nil, nil, err
	}
	return repoSha256, evidenceSha256, nil
}

func auditBlobStore(root *os.File, dir, storeName string, present bool, needed map[export.Digest]int64, batch int) (*os.File, error) {
	if !present {
		if len(needed) > 0 {
			return nil, fmt.Errorf("manifest references blobs but the handoff has no %s store: %w", storeName, ErrMissingBlob)
		}
		return nil, nil
	}
	storePath := filepath.Join(dir, storeName)
	store, err := openDirectoryAt(root, storeName, ErrHandoffUnreadable)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w: %w", storePath, ErrHandoffUnreadable, err)
	}
	defer func() { _ = store.Close() }()
	sha256Present := false
	if err := scanOpenDirBatched(store, storePath, batch, ErrHandoffUnreadable, func(de os.DirEntry) error {
		if de.Name() != "sha256" || !de.IsDir() {
			return fmt.Errorf("unexpected %s-store entry %q: %w", storeName, de.Name(), ErrOrphanBlob)
		}
		sha256Present = true
		return nil
	}); err != nil {
		return nil, err
	}
	if !sha256Present {
		for digest := range needed {
			return nil, fmt.Errorf("%s manifest stores %s but the handoff does not hold it: %w", storeName, digest, ErrMissingBlob)
		}
		return nil, nil
	}
	sha256Path := filepath.Join(storePath, "sha256")
	sha256, err := openDirectoryAt(store, "sha256", ErrHandoffUnreadable)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w: %w", sha256Path, ErrHandoffUnreadable, err)
	}
	found := make(map[string]struct{}, len(needed))
	if err := scanOpenDirBatched(sha256, sha256Path, batch, ErrHandoffUnreadable, func(bf os.DirEntry) error {
		addr, validName := contentaddr.FromHex(bf.Name())
		digest := export.Digest(addr)
		_, referenced := needed[digest]
		if !validName || !referenced || !bf.Type().IsRegular() {
			return fmt.Errorf("%s-store entry %q is unreferenced or not a regular file: %w", storeName, bf.Name(), ErrOrphanBlob)
		}
		found[bf.Name()] = struct{}{}
		return nil
	}); err != nil {
		_ = sha256.Close()
		return nil, err
	}
	for digest := range needed {
		if _, ok := found[contentaddr.Hex(string(digest))]; !ok {
			_ = sha256.Close()
			return nil, fmt.Errorf("%s manifest stores %s but the handoff does not hold it: %w", storeName, digest, ErrMissingBlob)
		}
	}
	return sha256, nil
}

const defaultDirBatch = 4096

func scanOpenDirBatched(d *os.File, path string, batch int, unreadableErr error, fn func(os.DirEntry) error) error {
	for {
		entries, err := d.ReadDir(batch)
		for _, de := range entries {
			if ferr := fn(de); ferr != nil {
				return ferr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %q: %w: %w", path, unreadableErr, err)
		}
	}
}

func snapshotVerifiedBlob(dir *os.File, dst string, digest export.Digest, size int64) (blobInfo, error) {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: daemon-private scratch path derived from a validated digest
	if err != nil {
		return blobInfo{}, fmt.Errorf("create verified snapshot for %s: %w", digest, err)
	}
	info, verifyErr := verifyBlobTo(dir, digest, size, f)
	closeErr := f.Close()
	if verifyErr != nil {
		_ = os.Remove(dst)
		return blobInfo{}, verifyErr
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return blobInfo{}, fmt.Errorf("close verified snapshot for %s: %w", digest, closeErr)
	}
	info.verifiedPath = dst
	return info, nil
}

func verifyBlobTo(dir *os.File, digest export.Digest, size int64, dst io.Writer) (blobInfo, error) {
	hexName := contentaddr.Hex(string(digest))
	f, err := openRegularAt(dir, hexName, ErrOrphanBlob)
	if err != nil {
		return blobInfo{}, fmt.Errorf("open blob %s: %w: %w", digest, ErrMissingBlob, err)
	}
	defer func() { _ = f.Close() }()
	content := sha256.New()
	object := sha1.New() //nolint:gosec // G401: git object identity under the sha1 object format, not cryptographic integrity (the sha256 beside it is)
	_, _ = fmt.Fprintf(object, "blob %s\x00", strconv.FormatInt(size, 10))
	writers := []io.Writer{content, object, dst}
	n, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(f, size+1))
	if err != nil {
		return blobInfo{}, fmt.Errorf("stream blob %s: %w: %w", digest, ErrHandoffUnreadable, err)
	}
	if n != size {
		return blobInfo{}, fmt.Errorf("blob %s does not hold exactly the manifest's %d bytes: %w", digest, size, ErrSizeMismatch)
	}
	if got := contentaddr.Format(content.Sum(nil)); got != string(digest) {
		return blobInfo{}, fmt.Errorf("blob content hashes to %s, manifest claims %s: %w", got, digest, ErrDigestMismatch)
	}
	return blobInfo{size: size, gitOID: hex.EncodeToString(object.Sum(nil))}, nil
}
