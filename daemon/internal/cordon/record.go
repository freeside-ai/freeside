package cordon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrNoEndRecord = errors.New("cordon: the launch has no end record")

const maxRecordBytes = 64 << 10

const endRecordVersion = "freeside.cordon.end/v2"

type endRecord struct {
	Version       string        `json:"version"`
	RunID         string        `json:"run_id"`
	Kind          launchKind    `json:"kind,omitempty"`
	Configuration domain.Digest `json:"configuration,omitempty"`
	Repository    string        `json:"repository"`
	BaseRef       string        `json:"base_ref"`
	BaseSHA       string        `json:"base_sha"`
	EndedBy       EndedBy       `json:"ended_by"`
	ExitCode      int           `json:"exit_code"`
}

func writeEndRecord(l layout, rec endRecord) error {
	rec.Version = endRecordVersion
	return writeRecord(l.ended, rec)
}

func writeHeld(l layout, rec endRecord) error {
	rec.Version = endRecordVersion
	return writeRecord(l.held, rec)
}

func readEndRecord(l layout, runID string) (endRecord, error) {
	rec, err := readRecordedEnd(l, runID)
	if err != nil {
		return endRecord{}, err
	}
	canceled, err := cancellationRequested(l, runID)
	if err != nil {
		return endRecord{}, err
	}
	if canceled {
		rec.EndedBy = EndedByCanceled
	}
	return rec, nil
}

func validateEndRecord(rec endRecord, runID string) bool {
	v, ok := acceptsRecordVersion(endFormatName, rec.Version)
	if !ok || rec.RunID != runID || !rec.EndedBy.valid() {
		return false
	}
	if v == 1 {
		return rec.Kind == "" && rec.Configuration == ""
	}
	if rec.Kind == "" {
		return rec.EndedBy == EndedByLost && rec.Configuration == ""
	}
	return rec.Kind.valid()
}

func readRecordedEnd(l layout, runID string) (endRecord, error) {
	var rec endRecord
	if err := readRecord(l.ended, &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return endRecord{}, fmt.Errorf("%w: %s", ErrNoEndRecord, runID)
		}
		return endRecord{}, err
	}
	if !validateEndRecord(rec, runID) {
		return endRecord{}, fmt.Errorf("cordon: end record for %s is not this run's", runID)
	}
	return rec, nil
}

const requestVersion = "freeside.cordon.supervise/v5"

type launchKind string

const (
	kindWriter      launchKind = "writer"
	kindCheck       launchKind = "check"
	kindProbe       launchKind = "probe"
	kindReview      launchKind = "review"
	kindCodexReview launchKind = "codex_review"
	kindCodexWriter launchKind = "codex_writer"

	kindAntigravityReview  launchKind = "antigravity_review"
	kindAntigravityCall    launchKind = "antigravity_call"
	kindAntigravitySession launchKind = "antigravity_session"
	kindAntigravityWriter  launchKind = "antigravity_writer"
)

var allLaunchKinds = []launchKind{
	kindWriter, kindCheck, kindProbe, kindReview, kindCodexReview, kindCodexWriter, kindAntigravityReview, kindAntigravityCall,
	kindAntigravitySession, kindAntigravityWriter,
}

func (k launchKind) writes() bool {
	return k == kindWriter || k == kindCodexWriter || k == kindAntigravityWriter
}

func (k launchKind) exportsFor(writer *runnerio.ACPWriterLaunch) bool {
	return k.writes() && (k == kindAntigravityWriter) == (writer != nil)
}

func (k launchKind) isReview() bool {
	return k == kindReview || k == kindCodexReview || k == kindAntigravityReview
}

func (k launchKind) valid() bool {
	switch k {
	case kindWriter, kindCheck, kindProbe, kindReview, kindCodexReview, kindCodexWriter, kindAntigravityReview, kindAntigravityCall,
		kindAntigravitySession, kindAntigravityWriter:
		return true
	default:
		return false
	}
}

type supervisedProcess struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir"`
	Env  []string `json:"env"`
}

type supervisorRequest struct {
	Version         string             `json:"version"`
	RunID           string             `json:"run_id"`
	Kind            launchKind         `json:"kind"`
	Repository      string             `json:"repository"`
	BaseRef         string             `json:"base_ref"`
	BaseSHA         string             `json:"base_sha"`
	Canary          supervisedProcess  `json:"canary"`
	Program         supervisedProcess  `json:"program"`
	StallLimit      int64              `json:"stall_limit_ns"`
	EndGrace        int64              `json:"end_grace_ns"`
	EndProofTimeout int64              `json:"end_proof_timeout_ns"`
	Simulator       *simulatorRequest  `json:"simulator"`
	AskUsage        bool               `json:"ask_usage,omitempty"`
	Model           string             `json:"model,omitempty"`
	CodexRelay      *codexRelayRequest `json:"codex_relay,omitempty"`
	Configuration   domain.Digest      `json:"configuration,omitempty"`

	Writer *runnerio.ACPWriterLaunch `json:"acp_writer,omitempty"`
}

func (r supervisorRequest) check(runID string) error {
	if r.Version != requestVersion || r.RunID != runID {
		return fmt.Errorf("cordon: the supervisor request is not %s's", runID)
	}
	if !r.Kind.valid() {
		return fmt.Errorf("cordon: the supervisor request names an invalid kind %q", r.Kind)
	}
	if len(r.Canary.Argv) == 0 || len(r.Program.Argv) == 0 {
		return errors.New("cordon: the supervisor request names no program")
	}
	if r.StallLimit <= 0 || r.EndGrace <= 0 || r.EndProofTimeout <= 0 {
		return errors.New("cordon: the supervisor request has a non-positive limit")
	}
	if s := r.Simulator; s != nil &&
		(r.Kind != kindWriter && r.Kind != kindCheck || s.Prefix != simulatorPrefix(runID) || len(s.Env) == 0) {
		return errors.New("cordon: the supervisor request's Simulator part is not this launch's")
	}
	if (r.Kind == kindAntigravitySession) != (r.Model != "") || r.Model != "" && !runnerio.ACPModel(r.Model) {
		return fmt.Errorf("cordon: a %s launch may not name the model %q", r.Kind, r.Model)
	}
	if (r.Kind == kindAntigravityWriter) != (r.Writer != nil) || r.Writer != nil && !r.namesWriter() {
		return errors.New("cordon: the supervisor request's ACP writer is not this launch's")
	}
	if codex := r.Kind == kindCodexReview || r.Kind == kindCodexWriter; codex != (r.CodexRelay != nil) ||
		codex && !validCodexUpstream(r.CodexRelay.Upstream) {
		return errors.New("cordon: the supervisor request's Codex relay is not this launch's")
	}
	return nil
}

func (r supervisorRequest) namesWriter() bool {
	base := r.Writer.Base
	return validateExportWriter(r.Writer, r.RunID) == nil &&
		base.Repo == r.Repository && base.BaseRef == r.BaseRef && base.BaseSHA == r.BaseSHA
}

func readRequest(l layout, runID string) (supervisorRequest, error) {
	var req supervisorRequest
	if err := readRecord(l.request, &req); err != nil {
		return supervisorRequest{}, err
	}
	if err := req.check(runID); err != nil {
		return supervisorRequest{}, fmt.Errorf("%w: %w", errMalformedRecord, err)
	}
	return req, nil
}

type requestHeader struct {
	Version       string        `json:"version"`
	RunID         string        `json:"run_id"`
	Kind          launchKind    `json:"kind"`
	Configuration domain.Digest `json:"configuration,omitempty"`
}

func readRequestHeader(l layout, runID string) (requestHeader, error) {
	var hdr requestHeader
	if err := readRecordAllowingUnknownFields(l.request, &hdr); err != nil {
		return requestHeader{}, err
	}
	if _, ok := acceptsRecordVersion(superviseFormatName, hdr.Version); !ok || hdr.RunID != runID {
		return requestHeader{}, fmt.Errorf("%w: cordon: the supervisor request is not %s's", errMalformedRecord, runID)
	}
	if !hdr.Kind.valid() {
		return requestHeader{}, fmt.Errorf("%w: cordon: the supervisor request names an invalid kind %q", errMalformedRecord, hdr.Kind)
	}
	return hdr, nil
}

type launchMeta struct {
	Kind          launchKind
	Configuration domain.Digest
}

func readLaunchMeta(l layout, runID string) (launchMeta, error) {
	end, err := readRecordedEnd(l, runID)
	if err == nil && end.Kind != "" {
		return launchMeta{Kind: end.Kind, Configuration: end.Configuration}, nil
	}
	if err != nil && !errors.Is(err, ErrNoEndRecord) {
		return launchMeta{}, err
	}
	hdr, err := readRequestHeader(l, runID)
	if err != nil {
		return launchMeta{}, err
	}
	return launchMeta{Kind: hdr.Kind, Configuration: hdr.Configuration}, nil
}

func readRequestKind(l layout, runID string) (launchKind, error) {
	hdr, err := readRequestHeader(l, runID)
	return hdr.Kind, err
}

const claimVersion = "freeside.cordon.claim/v1"

type supervisorClaim struct {
	Version    string          `json:"version"`
	RunID      string          `json:"run_id"`
	Supervisor *claimedProcess `json:"supervisor"`
}

type claimedProcess struct {
	PID   int   `json:"pid"`
	Start int64 `json:"start_us"`
}

func (p claimedProcess) hostProcess() hostProcess {
	return hostProcess{pid: p.PID, start: p.Start, settled: true}
}

func claimRun(l layout, runID string, supervisor *claimedProcess) (won bool, _ error) {
	err := writeRecord(l.claim, supervisorClaim{Version: claimVersion, RunID: runID, Supervisor: supervisor})
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return err == nil, err
}

func readClaim(l layout, runID string) (supervisorClaim, error) {
	var c supervisorClaim
	if err := readRecord(l.claim, &c); err != nil {
		return supervisorClaim{}, err
	}
	if _, ok := acceptsRecordVersion(claimFormatName, c.Version); !ok || c.RunID != runID || (c.Supervisor != nil && (c.Supervisor.PID <= 1 || c.Supervisor.Start <= 0)) {
		return supervisorClaim{}, fmt.Errorf("cordon: the claim is not %s's", runID)
	}
	return c, nil
}

const cancelVersion = "freeside.cordon.cancel/v1"

type cancelMarker struct {
	Version string `json:"version"`
	RunID   string `json:"run_id"`
}

func cancellationRequested(l layout, runID string) (bool, error) {
	var m cancelMarker
	err := readRecord(l.cancel, &m)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, ok := acceptsRecordVersion(cancelFormatName, m.Version); !ok || m.RunID != runID {
		return false, fmt.Errorf("cordon: the cancellation marker is not %s's", runID)
	}
	return true, nil
}

const exportRecordVersion = "freeside.cordon.export/v1"

type exportRecord struct {
	Version    string  `json:"version"`
	RunID      string  `json:"run_id"`
	Manifest   string  `json:"manifest_sha256"`
	Evidence   *string `json:"evidence_sha256"`
	CommitPlan *string `json:"commit_plan_sha256"`

	Writer *runnerio.ACPWriterEvidence `json:"acp_writer,omitempty"`
}

func (b *Backend) AuthenticateReleasedExport(
	ctx context.Context, runID, exportDir string, writer *runnerio.ACPWriterLaunch,
) error {
	_, err := b.authenticatedExport(ctx, runID, exportDir, writer)
	return err
}

func (b *Backend) authenticatedExport(
	ctx context.Context, runID, exportDir string, writer *runnerio.ACPWriterLaunch,
) (exportRecord, error) {
	if err := ctx.Err(); err != nil {
		return exportRecord{}, err
	}
	if !runIDPattern.MatchString(runID) || strings.Contains(runID, "..") {
		return exportRecord{}, fmt.Errorf("%w: run id %q is not one plain path component", ErrExportUnauthenticated, runID)
	}
	l := layoutFor(b.cfg.RunsRoot, runID)
	if exportDir != l.export {
		return exportRecord{}, fmt.Errorf("%w: %s is not %s's export directory", ErrExportUnauthenticated, exportDir, runID)
	}
	var rec exportRecord
	if err := readRecord(l.exportRecord, &rec); err != nil {
		return exportRecord{}, fmt.Errorf("%w: %s: %w", ErrExportUnauthenticated, runID, err)
	}
	if _, ok := acceptsRecordVersion(exportFormatName, rec.Version); !ok || rec.RunID != runID {
		return exportRecord{}, fmt.Errorf("%w: the export record is not %s's", ErrExportUnauthenticated, runID)
	}
	if err := CheckExportedWriter(runID, writer, rec.Writer); err != nil {
		return exportRecord{}, fmt.Errorf("%w: %s: %w", ErrExportUnauthenticated, runID, err)
	}
	return rec, VerifyExportDigests(exportDir, rec.digests())
}

type ExportDigests struct {
	Manifest   string
	Evidence   *string
	CommitPlan *string
}

func (r exportRecord) digests() ExportDigests {
	return ExportDigests{Manifest: r.Manifest, Evidence: r.Evidence, CommitPlan: r.CommitPlan}
}

func DigestExportDir(dir string) (ExportDigests, error) {
	var d ExportDigests
	manifest, present, err := digestMember(dir, export.ManifestFilename)
	if err != nil {
		return ExportDigests{}, err
	}
	if !present {
		return ExportDigests{}, fmt.Errorf("cordon: the export has no %s", export.ManifestFilename)
	}
	d.Manifest = manifest
	for _, m := range []struct {
		name string
		dst  **string
	}{{export.EvidenceFilename, &d.Evidence}, {export.CommitPlanFilename, &d.CommitPlan}} {
		got, present, err := digestMember(dir, m.name)
		if err != nil {
			return ExportDigests{}, err
		}
		if present {
			*m.dst = &got
		}
	}
	return d, nil
}

func VerifyExportDigests(dir string, want ExportDigests) error {
	members := []struct {
		name string
		want *string
	}{
		{export.ManifestFilename, &want.Manifest},
		{export.EvidenceFilename, want.Evidence},
		{export.CommitPlanFilename, want.CommitPlan},
	}
	for _, m := range members {
		got, present, err := digestMember(dir, m.name)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrExportUnauthenticated, err)
		}
		if present != (m.want != nil) || (present && got != *m.want) {
			return fmt.Errorf("%w: %s differs from the export record", ErrExportUnauthenticated, m.name)
		}
	}
	return nil
}

func openMember(dir, name string) (*os.File, error) {
	p := filepath.Join(dir, name)
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cordon: inspect %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cordon: %s is not a regular file", name)
	}
	f, err := os.Open(p) //nolint:gosec // G304: a fixed member of the run's export directory
	if err != nil {
		return nil, fmt.Errorf("cordon: open %s: %w", name, err)
	}
	return f, nil
}

func digestMember(dir, name string) (string, bool, error) {
	f, err := openMember(dir, name)
	if err != nil || f == nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, fmt.Errorf("cordon: read %s: %w", name, err)
	}
	return contentaddr.Format(h.Sum(nil)), true, nil
}

func readMember(dir, name string) ([]byte, error) {
	f, err := openMember(dir, name)
	if err != nil || f == nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("cordon: read %s: %w", name, err)
	}
	return body, nil
}

func writeRecord(path string, rec any) error { return writeRecordUpTo(path, rec, maxRecordBytes) }

func writeRecordUpTo(path string, rec any, limit int) error {
	body, err := encodeRecord(path, rec, limit)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFileNoReplace(path, body, 0o600); err != nil {
		return fmt.Errorf("cordon: write %s: %w", path, err)
	}
	return nil
}

func encodeRecord(path string, rec any, limit int) ([]byte, error) {
	body, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("cordon: encode %s: %w", path, err)
	}
	if len(body) > limit {
		return nil, fmt.Errorf("cordon: %s would exceed %d bytes", path, limit)
	}
	return body, nil
}

var errMalformedRecord = errors.New("cordon: malformed record")

func readRecord(path string, rec any) error { return readRecordUpTo(path, rec, maxRecordBytes) }

func readRecordAllowingUnknownFields(path string, rec any) error {
	return readRecordDecoded(path, rec, maxRecordBytes, true)
}

func readRecordUpTo(path string, rec any, limit int) error {
	return readRecordDecoded(path, rec, limit, false)
}

func readRecordDecoded(path string, rec any, limit int, allowUnknown bool) error {
	f, err := os.Open(path) //nolint:gosec // G304: a path in the launch's own control directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return fmt.Errorf("cordon: read %s: %w", path, err)
	}
	if len(body) > limit {
		return fmt.Errorf("%w: %s exceeds %d bytes", errMalformedRecord, path, limit)
	}
	decode := strictjson.Decode
	if allowUnknown {
		decode = strictjson.DecodeAllowingUnknownFields
	}
	if err := decode(body, rec, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return fmt.Errorf("%w: decode %s: %w", errMalformedRecord, path, err)
	}
	return nil
}
