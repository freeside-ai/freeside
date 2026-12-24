package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const maxWriterTranscriptBytes = 100 << 20

func (writerProvider) ExtractUsage(
	evidenceDir string, evidence export.EvidenceManifest, observedAt time.Time,
) ([]exec.UsageMeasurement, *exec.ClaudeUsageCapture, error) {
	body, found, err := readEvidence(evidenceDir, evidence, transcriptLabel)
	if err != nil || !found {
		return nil, nil, err
	}
	prompts, err := acp.TranscriptUsage(body)
	if err != nil {
		return nil, nil, err
	}
	var measurements []exec.UsageMeasurement
	for _, prompt := range prompts {
		measurements = append(measurements, promptMeasurements(prompt.Ordinal, prompt.Usage, observedAt)...)
	}
	return measurements, nil, nil
}

func (writerProvider) ExtractTurnUsage(turns []acp.TurnResult, observedAt time.Time) []exec.UsageMeasurement {
	var measurements []exec.UsageMeasurement
	for _, turn := range turns {
		if turn.Usage != nil {
			measurements = append(measurements, promptMeasurements(turn.Ordinal, *turn.Usage, observedAt)...)
		}
	}
	return measurements
}

func promptMeasurements(ordinal int, usage acp.Usage, observedAt time.Time) []exec.UsageMeasurement {
	var measurements []exec.UsageMeasurement
	for _, reported := range []struct {
		metric   string
		quantity *int64
	}{
		{"input_tokens", usage.InputTokens},
		{"output_tokens", usage.OutputTokens},
		{"cache_read_input_tokens", usage.CachedReadTokens},
		{"cache_creation_input_tokens", usage.CachedWriteTokens},
		{"thought_tokens", usage.ThoughtTokens},
		{"total_tokens", usage.TotalTokens},
	} {
		if reported.quantity == nil {
			continue
		}
		measurements = append(measurements, exec.UsageMeasurement{
			Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
			Metric: reported.metric, Unit: "tokens", Quantity: *reported.quantity,
			Sequence: ordinal, ObservedAt: observedAt.UTC(),
		})
	}
	return measurements
}

func readEvidence(dir string, evidence export.EvidenceManifest, label string) ([]byte, bool, error) {
	at := slices.IndexFunc(evidence.Entries, func(e export.EvidenceEntry) bool { return e.Label == label })
	if at < 0 {
		return nil, false, nil
	}
	entry := evidence.Entries[at]
	body, err := readAddressed(dir, string(entry.Digest), entry.Size)
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", label, err)
	}
	return body, true, nil
}

func readAddressed(dir, digest string, size int64) ([]byte, error) {
	hexDigits, ok := contentaddr.Parse(digest)
	if !ok {
		return nil, fmt.Errorf("digest %q is not canonical", digest)
	}
	if size > maxWriterTranscriptBytes {
		return nil, fmt.Errorf("its size %d exceeds limit %d", size, maxWriterTranscriptBytes)
	}
	f, err := os.Open(filepath.Join(dir, "sha256", hexDigits)) //nolint:gosec // G304: verified export root and content-addressed blob
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != size {
		return nil, fmt.Errorf("it is not the %d bytes the manifest records", size)
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != hexDigits {
		return nil, fmt.Errorf("it does not match digest %s", digest)
	}
	return body, nil
}
