package cordonhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	receivingName          = ".receiving"
	exportName             = "export"
	recordName             = "receipt.json"
	maxExportManifestBytes = export.DefaultMaxCommitPlanBytes
	maxReceiptRecordBytes  = 64 << 10
	receiptVersion         = "freeside.cordonhost.receipt/v1"
)

var receiptNames = []string{receivingName, exportName, recordName}

var ErrExportRefused = fmt.Errorf("%w: the export is not one the client accepts", ErrProtocol)

var commitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

type receiptLayout struct{ dir, receiving, export, record string }

func (c *Client) receipt(runID string) receiptLayout {
	dir := filepath.Join(c.cfg.ExportRoot, runID)
	return receiptLayout{
		dir: dir, receiving: filepath.Join(dir, receivingName),
		export: filepath.Join(dir, exportName), record: filepath.Join(dir, recordName),
	}
}

type receiptRecord struct {
	Version    string  `json:"version"`
	RunID      string  `json:"run_id"`
	BaseSHA    string  `json:"base_sha"`
	Manifest   string  `json:"manifest_sha256"`
	Evidence   *string `json:"evidence_sha256"`
	CommitPlan *string `json:"commit_plan_sha256"`

	Writer *runnerio.ACPWriterEvidence `json:"acp_writer,omitempty"`
}

func (r receiptRecord) digests() cordon.ExportDigests {
	return cordon.ExportDigests{Manifest: r.Manifest, Evidence: r.Evidence, CommitPlan: r.CommitPlan}
}

func (r receiptRecord) verify(dir string, writer *runnerio.ACPWriterLaunch) error {
	if err := cordon.CheckExportedWriter(r.RunID, writer, r.Writer); err != nil {
		return fmt.Errorf("%w: %w", cordon.ErrExportUnauthenticated, err)
	}
	return cordon.VerifyExportDigests(dir, r.digests())
}

func readReceiptRecord(path, runID string) (receiptRecord, error) {
	f, err := os.Open(path) //nolint:gosec // G304: a fixed name in the client's own receipt directory
	if err != nil {
		return receiptRecord{}, err
	}
	defer func() { _ = f.Close() }()
	var rec receiptRecord
	if err := strictjson.DecodeReader(f, &rec, strictjson.RejectInvalidUTF8, strictjson.Limit(maxReceiptRecordBytes)); err != nil {
		return receiptRecord{}, fmt.Errorf("cordonhost: decode %s: %w", path, err)
	}
	if rec.Version != receiptVersion || rec.RunID != runID || !commitSHAPattern.MatchString(rec.BaseSHA) {
		return receiptRecord{}, fmt.Errorf("cordonhost: the receipt record is not %s's", runID)
	}
	for _, d := range []*string{&rec.Manifest, rec.Evidence, rec.CommitPlan} {
		if d != nil && !contentaddr.Valid(*d) {
			return receiptRecord{}, fmt.Errorf("cordonhost: the receipt record names a malformed digest")
		}
	}
	return rec, nil
}

func (c *Client) received(runID string, writer *runnerio.ACPWriterLaunch) (cordon.ExportResult, bool, error) {
	l := c.receipt(runID)
	rec, err := readReceiptRecord(l.record, runID)
	if errors.Is(err, os.ErrNotExist) {
		return cordon.ExportResult{}, false, l.removeOwned()
	}
	if err != nil {
		return cordon.ExportResult{}, false, fmt.Errorf("%w: %w", cordon.ErrExportUnauthenticated, err)
	}
	if err := rec.verify(l.export, writer); err != nil {
		return cordon.ExportResult{}, false, err
	}
	res, err := readReceived(l.export)
	if err != nil {
		return cordon.ExportResult{}, false, err
	}
	res.BaseSHA, res.Writer = rec.BaseSHA, rec.Writer
	return res, true, nil
}

func (c *Client) fetch(ctx context.Context, req frame, runID string, check func(*replyBody) error) (*replyBody, *cordon.ExportResult, error) {
	l := c.receipt(runID)
	reply, err := c.callThen(ctx, req, func(r io.Reader, reply *replyBody) error {
		if err := check(reply); err != nil {
			return err
		}
		if reply.Export == nil {
			return nil
		}
		if !commitSHAPattern.MatchString(reply.Export.BaseSHA) {
			return fmt.Errorf("%w: an export from base %q", ErrExportRefused, boundText(reply.Export.BaseSHA))
		}
		return l.take(r)
	})
	if err != nil {
		return nil, nil, errors.Join(err, l.discard())
	}
	if reply.Export == nil {
		return reply, nil, nil
	}
	res, err := l.commit(ctx, runID, *reply.Export)
	if err != nil {
		return nil, nil, err
	}
	return reply, &res, nil
}

func (l receiptLayout) take(r io.Reader) error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return fmt.Errorf("cordonhost: create %s: %w", l.dir, err)
	}
	if err := atomicfile.SyncDir(filepath.Dir(l.dir)); err != nil {
		return fmt.Errorf("cordonhost: sync %s: %w", filepath.Dir(l.dir), err)
	}
	if err := readTree(r, l.receiving, exportRules); err != nil {
		return fmt.Errorf("cordonhost: receive the export: %w", err)
	}
	return nil
}

func (l receiptLayout) commit(ctx context.Context, runID string, from exportReplyBody) (cordon.ExportResult, error) {
	res, digests, err := checkReceived(ctx, l.receiving)
	if err == nil {
		err = os.Rename(l.receiving, l.export)
	}
	if err == nil {
		err = atomicfile.SyncDir(l.dir)
	}
	if err == nil {
		err = writeReceiptRecord(l.record, receiptRecord{
			Version: receiptVersion, RunID: runID, BaseSHA: from.BaseSHA, Writer: from.Writer,
			Manifest: digests.Manifest, Evidence: digests.Evidence, CommitPlan: digests.CommitPlan,
		})
	}
	if err != nil {
		return cordon.ExportResult{}, errors.Join(err, l.discard())
	}
	res.Dir, res.BaseSHA, res.Writer = l.export, from.BaseSHA, from.Writer
	return res, nil
}

func checkReceived(ctx context.Context, dir string) (cordon.ExportResult, cordon.ExportDigests, error) {
	res, err := readReceived(dir)
	if err != nil {
		return cordon.ExportResult{}, cordon.ExportDigests{}, err
	}
	if err := cordon.ScanExportDir(ctx, res); err != nil {
		return cordon.ExportResult{}, cordon.ExportDigests{}, err
	}
	digests, err := cordon.DigestExportDir(dir)
	if err != nil {
		return cordon.ExportResult{}, cordon.ExportDigests{}, err
	}
	if err := cordon.SyncTree(dir); err != nil {
		return cordon.ExportResult{}, cordon.ExportDigests{}, fmt.Errorf("cordonhost: make the export durable: %w", err)
	}
	return res, digests, nil
}

func readReceived(dir string) (cordon.ExportResult, error) {
	for _, name := range []string{export.ManifestFilename, export.EvidenceFilename} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return cordon.ExportResult{}, fmt.Errorf("cordonhost: inspect the export's %s: %w", name, err)
		}
		if info.Size() > maxExportManifestBytes {
			return cordon.ExportResult{}, fmt.Errorf("%w: its %s is over %d bytes", ErrExportRefused, name, maxExportManifestBytes)
		}
	}
	res, err := cordon.ReadExportDir(dir)
	if err != nil {
		return cordon.ExportResult{}, fmt.Errorf("%w: %w", ErrExportRefused, err)
	}
	if res.Manifest.Validate() != nil {
		return cordon.ExportResult{}, fmt.Errorf("%w: its manifest failed %s validation", ErrExportRefused, export.ManifestVersion)
	}
	return res, nil
}

func writeReceiptRecord(path string, rec receiptRecord) error {
	body, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("cordonhost: encode the receipt record: %w", err)
	}
	if err := atomicfile.WriteFileNoReplace(path, body, 0o600); err != nil {
		return fmt.Errorf("cordonhost: write the receipt record: %w", err)
	}
	return nil
}

func (l receiptLayout) discard() error {
	if _, err := os.Lstat(l.record); err == nil {
		return os.RemoveAll(l.receiving)
	}
	return errors.Join(os.RemoveAll(l.receiving), os.RemoveAll(l.export))
}

func (l receiptLayout) removeOwned() error {
	entries, err := os.ReadDir(l.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cordonhost: read %s: %w", l.dir, err)
	}
	for _, e := range entries {
		if !ownedName(e.Name()) {
			return fmt.Errorf("cordonhost: %s holds %q, which no receipt puts there", l.dir, e.Name())
		}
	}
	var errs []error
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(l.dir, e.Name())))
	}
	return errors.Join(errs...)
}

func ownedName(name string) bool {
	return slices.Contains(receiptNames, name) ||
		(strings.HasPrefix(name, "."+recordName+"-") && strings.HasSuffix(name, ".tmp"))
}

func (l receiptLayout) release() error {
	if err := l.removeOwned(); err != nil {
		return err
	}
	if err := os.Remove(l.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cordonhost: remove %s: %w", l.dir, err)
	}
	return nil
}
