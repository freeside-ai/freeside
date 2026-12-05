package importer

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func loadEvidenceManifest(handoffDir string, pol Policy) (export.EvidenceManifest, bool, error) {
	name := filepath.Join(handoffDir, export.EvidenceFilename)
	f, err := openRegular(name, ErrEvidenceUnreadable)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return export.EvidenceManifest{}, false, nil
		}
		return export.EvidenceManifest{}, false, fmt.Errorf("open evidence manifest: %w: %w", ErrEvidenceUnreadable, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, pol.MaxManifestBytes+1))
	if err != nil {
		return export.EvidenceManifest{}, false, fmt.Errorf("read evidence manifest: %w: %w", ErrEvidenceUnreadable, err)
	}
	if int64(len(data)) > pol.MaxManifestBytes {
		return export.EvidenceManifest{}, false, fmt.Errorf("evidence manifest exceeds %d bytes: %w", pol.MaxManifestBytes, ErrManifestTooLarge)
	}
	if manifestEntryCountExceeds(data, pol.MaxEntries) {
		return export.EvidenceManifest{}, false, fmt.Errorf("evidence entries exceed the cap of %d: %w", pol.MaxEntries, ErrManifestTooLarge)
	}
	em, err := export.DecodeEvidenceManifest(data)
	if err != nil {
		return export.EvidenceManifest{}, false, fmt.Errorf("%w: %w", ErrEvidenceInvalid, err)
	}
	return em, true, nil
}

func manifestEntryCountExceeds(data []byte, max int) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return false
	}
	total := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		if !strings.EqualFold(key, "entries") {
			if err := skipJSONValue(dec); err != nil {
				return false
			}
			continue
		}
		open, err := dec.Token()
		if err != nil {
			return false
		}
		d, ok := open.(json.Delim)
		if !ok || d != '[' {
			if ok {
				if err := skipUntilJSONClose(dec); err != nil {
					return false
				}
			}
			continue
		}
		for dec.More() {
			if err := skipJSONValue(dec); err != nil {
				return false
			}
			total++
			if total > max {
				return true
			}
		}
		if _, err := dec.Token(); err != nil {
			return false
		}
	}
	return total > max
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); ok && (d == '{' || d == '[') {
		return skipUntilJSONClose(dec)
	}
	return nil
}

func skipUntilJSONClose(dec *json.Decoder) error {
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func buildClaims(
	em export.EvidenceManifest, blobs map[export.Digest]blobInfo, opts Options,
) ([]domain.AgentClaim, []Finding, *domain.ReviewGuideNotice, error) {
	pol := opts.Policy.withDefaults()
	createdAt := opts.evidenceCreatedAt()
	claims := make([]domain.AgentClaim, 0, len(em.Entries))
	var findings []Finding
	var guideNotice *domain.ReviewGuideNotice
	for _, e := range em.Entries {
		info, ok := blobs[e.Digest]
		if !ok {
			return nil, nil, nil, fmt.Errorf("evidence entry %q digest %s has no verified blob: %w", e.Label, e.Digest, ErrMissingBlob)
		}
		if err := validateEvidenceType(e, info.verifiedPath); err != nil {
			return nil, nil, nil, err
		}
		prov, err := mapEvidenceProvenance(e.Provenance)
		if err != nil {
			return nil, nil, nil, err
		}
		mediaType, err := mapEvidenceMediaType(e.MediaType)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("evidence entry %q: %w", e.Label, err)
		}
		claim := domain.AgentClaim{
			Label:      e.Label,
			Artifact:   agentArtifactID(prov, e.Digest),
			Digest:     domain.Digest(string(e.Digest)),
			Provenance: prov,
			Metadata: domain.EvidenceMetadata{
				MediaType: mediaType, SizeBytes: e.Size, CreatedAt: createdAt,
				Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
			},
		}
		if e.Label == export.ReviewGuideEvidenceLabel {
			guide, err := reviewGuideClaim(e, info, pol.SecretMaxScanBytes)
			if err != nil {
				return nil, nil, nil, err
			}
			findings = append(findings, guide.findings...)
			guideNotice = guide.notice
			if guide.omitted {
				continue
			}
		}
		if e.MediaType == "text/markdown" && e.Size <= pol.SecretMaxScanBytes {
			body, readErr := readScanBlob(info, e.Digest)
			if readErr != nil {
				return nil, nil, nil, fmt.Errorf("read evidence entry %q text: %w", e.Label, readErr)
			}
			matches := scanText(e.Label, body)
			findings = append(findings, matches...)
			if len(matches) == 0 && e.Size <= domain.MaxClaimTextBytes &&
				prov.SensitivityClass != domain.SensitivityHigh {
				claim.Text = &domain.ClaimText{
					MediaType: domain.MediaTypeTextMarkdown,
					Content:   string(body),
				}
			}
		}
		if err := claim.Validate(); err != nil {
			return nil, nil, nil, fmt.Errorf("evidence entry %q: %w", e.Label, err)
		}
		claims = append(claims, claim)
	}
	if err := checkReviewGuideDigestUnique(claims); err != nil {
		return nil, nil, nil, err
	}
	return claims, findings, guideNotice, nil
}

func agentArtifactID(prov domain.Provenance, digest export.Digest) domain.ArtifactID {
	recipe := ""
	if prov.VerificationRecipeDigest != nil {
		recipe = string(*prov.VerificationRecipeDigest)
	}
	h := sha256.New()
	for _, field := range []string{
		string(digest),
		string(prov.ProducerClass),
		string(prov.ProducerInvocationID),
		string(prov.HeadBinding),
		prov.SourceHeadSHA,
		recipe,
		string(prov.SensitivityClass),
	} {
		_, _ = fmt.Fprintf(h, "%d:", len(field))
		_, _ = h.Write([]byte(field))
	}
	return domain.ArtifactID(fmt.Sprintf("agent:%x", h.Sum(nil)))
}

func mapEvidenceProvenance(p export.EvidenceProvenance) (domain.Provenance, error) {
	producer, err := mapProducerClass(p.ProducerClass)
	if err != nil {
		return domain.Provenance{}, err
	}
	binding, err := mapHeadBinding(p.HeadBinding)
	if err != nil {
		return domain.Provenance{}, err
	}
	sensitivity, err := mapSensitivityClass(p.SensitivityClass)
	if err != nil {
		return domain.Provenance{}, err
	}
	return domain.Provenance{
		ProducerClass:            producer,
		ProducerInvocationID:     domain.InvocationID(p.ProducerInvocationID),
		HeadBinding:              binding,
		SourceHeadSHA:            p.SourceHeadSHA,
		VerificationRecipeDigest: nil,
		SensitivityClass:         sensitivity,
	}, nil
}

func mapProducerClass(c export.EvidenceProducerClass) (domain.ProducerClass, error) {
	switch c {
	case export.EvidenceProducerAgent:
		return domain.ProducerAgent, nil
	}
	return "", fmt.Errorf("evidence producer_class %q: %w", c, ErrEvidenceInvalid)
}

func mapHeadBinding(b export.EvidenceHeadBinding) (domain.HeadBinding, error) {
	switch b {
	case export.EvidenceHeadBound:
		return domain.HeadBound, nil
	case export.EvidenceHeadIndependent:
		return domain.HeadIndependent, nil
	}
	return "", fmt.Errorf("evidence head_binding %q: %w", b, ErrEvidenceInvalid)
}

func mapEvidenceMediaType(mediaType string) (domain.EvidenceMediaType, error) {
	switch mediaType {
	case "image/png":
		return domain.EvidenceMediaImagePNG, nil
	case "image/jpeg":
		return domain.EvidenceMediaImageJPEG, nil
	case "image/gif":
		return domain.EvidenceMediaImageGIF, nil
	case "image/webp":
		return domain.EvidenceMediaImageWEBP, nil
	case "application/jsonl":
		return domain.EvidenceMediaApplicationJSONL, nil
	case "application/json":
		return domain.EvidenceMediaApplicationJSON, nil
	case "text/markdown":
		return domain.EvidenceMediaTextMarkdown, nil
	}
	return "", fmt.Errorf("evidence media_type %q is not an allowed type: %w", mediaType, ErrEvidenceMediaMismatch)
}

func mapSensitivityClass(c export.EvidenceSensitivityClass) (domain.SensitivityClass, error) {
	switch c {
	case export.EvidenceSensitivityNormal:
		return domain.SensitivityNormal, nil
	case export.EvidenceSensitivitySensitive:
		return domain.SensitivitySensitive, nil
	case export.EvidenceSensitivityHigh:
		return domain.SensitivityHigh, nil
	}
	return "", fmt.Errorf("evidence sensitivity_class %q: %w", c, ErrEvidenceInvalid)
}

const evidenceMagicPeek = 12

var evidenceMediaMagic = map[string]func([]byte) bool{
	"image/png":  hasPrefix([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}),
	"image/jpeg": hasPrefix([]byte{0xFF, 0xD8, 0xFF}),
	"image/gif": func(b []byte) bool {
		return bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a"))
	},
	"image/webp": func(b []byte) bool {
		return len(b) >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP"))
	},
}

func hasPrefix(prefix []byte) func([]byte) bool {
	return func(b []byte) bool { return bytes.HasPrefix(b, prefix) }
}

func validateEvidenceType(entry export.EvidenceEntry, verifiedPath string) error {
	if entry.MediaType == "application/jsonl" {
		if err := validateJSONLines(verifiedPath, entry.Size); err != nil {
			if !errors.Is(err, ErrEvidenceMediaMismatch) {
				return fmt.Errorf("validate evidence entry %q as %q: %w",
					entry.Label, entry.MediaType, err)
			}
			return fmt.Errorf("evidence entry %q content does not match declared media_type %q: %w",
				entry.Label, entry.MediaType, ErrEvidenceMediaMismatch)
		}
		return nil
	}
	if entry.MediaType == "application/json" {
		if err := validateJSONDocument(verifiedPath, entry.Size); err != nil {
			if !errors.Is(err, ErrEvidenceMediaMismatch) {
				return fmt.Errorf("validate evidence entry %q as %q: %w",
					entry.Label, entry.MediaType, err)
			}
			return fmt.Errorf("evidence entry %q content does not match declared media_type %q: %w",
				entry.Label, entry.MediaType, ErrEvidenceMediaMismatch)
		}
		return nil
	}
	if entry.MediaType == "text/markdown" {
		if err := validateUTF8Markdown(verifiedPath, entry.Size); err != nil {
			if !errors.Is(err, ErrEvidenceMediaMismatch) {
				return fmt.Errorf("validate evidence entry %q as %q: %w",
					entry.Label, entry.MediaType, err)
			}
			return fmt.Errorf("evidence entry %q content does not match declared media_type %q: %w",
				entry.Label, entry.MediaType, ErrEvidenceMediaMismatch)
		}
		return nil
	}
	matcher, ok := evidenceMediaMagic[entry.MediaType]
	if !ok {
		return fmt.Errorf("evidence entry %q media_type %q is not an allowed type: %w", entry.Label, entry.MediaType, ErrEvidenceMediaMismatch)
	}
	header, err := readEvidenceHeader(verifiedPath)
	if err != nil {
		return err
	}
	if !matcher(header) {
		return fmt.Errorf("evidence entry %q content does not match declared media_type %q: %w", entry.Label, entry.MediaType, ErrEvidenceMediaMismatch)
	}
	return nil
}

func validateJSONDocument(verifiedPath string, size int64) error {
	if size <= 0 {
		return ErrEvidenceMediaMismatch
	}
	body, err := os.ReadFile(verifiedPath) //nolint:gosec // G304: daemon-private verified-snapshot path
	if err != nil {
		return err
	}
	if int64(len(body)) != size || !utf8.Valid(body) || !json.Valid(body) {
		return ErrEvidenceMediaMismatch
	}
	return nil
}

func validateJSONLines(verifiedPath string, size int64) error {
	f, err := os.Open(verifiedPath) //nolint:gosec // G304: daemon-private verified-snapshot path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	maxInt := int(^uint(0) >> 1)
	if size <= 0 || size > int64(maxInt-1) {
		return ErrEvidenceMediaMismatch
	}
	maxToken := int(size) + 1
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, min(maxToken, 64<<10)), maxToken)
	records := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 || !utf8.Valid(line) || !json.Valid(line) {
			return ErrEvidenceMediaMismatch
		}
		records++
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if records == 0 {
		return ErrEvidenceMediaMismatch
	}
	return nil
}

func validateUTF8Markdown(verifiedPath string, size int64) error {
	if size <= 0 {
		return ErrEvidenceMediaMismatch
	}
	f, err := os.Open(verifiedPath) //nolint:gosec // G304: daemon-private verified-snapshot path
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
			return ErrEvidenceMediaMismatch
		}
	}
}

func readEvidenceHeader(verifiedPath string) ([]byte, error) {
	f, err := os.Open(verifiedPath) //nolint:gosec // G304: daemon-private verified-snapshot path, written by this import from a validated digest
	if err != nil {
		return nil, fmt.Errorf("open verified evidence snapshot: %w: %w", ErrEvidenceUnreadable, err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, evidenceMagicPeek)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("read verified evidence snapshot: %w: %w", ErrEvidenceUnreadable, err)
	}
	return buf[:n], nil
}
