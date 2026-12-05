package importer

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"iter"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

var secretRules = credentialpattern.All()

func ContainsSecret(content []byte) bool {
	return len(scanText("", content)) > 0
}

func scanSecrets(blobs map[export.Digest]blobInfo, changes []plannedChange) ([]Finding, error) {
	var findings []Finding
	scans := make(map[export.Digest][]Finding)
	for _, c := range changes {
		if c.kind == ChangeDeleted || c.oid == "" || c.fromBase {
			continue
		}
		matches, scanned := scans[c.digest]
		if !scanned {
			info, ok := blobs[c.digest]
			if !ok {
				return nil, fmt.Errorf("blob %s has no verified snapshot for scanning: %w", c.digest, ErrTreeMismatch)
			}
			content, err := readScanBlob(info, c.digest)
			if err != nil {
				return nil, err
			}
			matches = scanText("", content)
			scans[c.digest] = matches
		}
		for _, match := range matches {
			match.Path = c.path
			findings = append(findings, match)
		}
	}
	return findings, nil
}

func readScanBlob(info blobInfo, digest export.Digest) ([]byte, error) {
	f, err := openRegular(info.verifiedPath, ErrHandoffUnreadable)
	if err != nil {
		return nil, fmt.Errorf("open blob %s for scanning: %w: %w", digest, ErrHandoffUnreadable, err)
	}
	defer func() { _ = f.Close() }()
	data := make([]byte, info.size)
	n, err := io.ReadFull(f, data)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("verified snapshot %s holds %d bytes, not %d: %w", digest, n, info.size, ErrSizeMismatch)
	}
	if err != nil {
		return nil, fmt.Errorf("read blob %s for scanning: %w: %w", digest, ErrHandoffUnreadable, err)
	}
	if extra, _ := f.Read(make([]byte, 1)); extra != 0 {
		return nil, fmt.Errorf("verified snapshot %s holds more than %d bytes: %w", digest, info.size, ErrSizeMismatch)
	}
	sum := sha256.Sum256(data)
	if got := contentaddr.Format(sum[:]); got != string(digest) {
		return nil, fmt.Errorf("blob for scanning hashes to %s, expected %s: %w", got, digest, ErrDigestMismatch)
	}
	return data, nil
}

func scanText(path string, content []byte) []Finding {
	var findings []Finding
	for line, b := range splitLines(content) {
		for _, rule := range secretRules {
			if rule.Pattern.Match(b) {
				findings = append(findings, Finding{Path: path, Kind: FindingSecret, Rule: rule.ID, Line: line + 1})
			}
		}
	}
	return findings
}

func splitLines(b []byte) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		for line := 0; len(b) > 0; line++ {
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				yield(line, bytes.TrimSuffix(b, []byte("\r")))
				return
			}
			if !yield(line, bytes.TrimSuffix(b[:i], []byte("\r"))) {
				return
			}
			b = b[i+1:]
		}
	}
}
