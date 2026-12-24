package cordon

import (
	"context"
	"encoding/json"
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
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var (
	ErrNotExportable         = errors.New("cordon: the launch did not exit cleanly")
	ErrCanceled              = errors.New("cordon: the launch was canceled")
	ErrWorktreeReplaced      = errors.New("cordon: the worktree is not the launch's own directory")
	ErrAlreadyExported       = errors.New("cordon: the launch is already exported")
	ErrExportUnauthenticated = errors.New("cordon: the export does not match its record")
)

type ScanRefusalError struct{ Reason string }

func (e *ScanRefusalError) Error() string { return "cordon: " + e.Reason }

func (e *ScanRefusalError) Unwrap() error { return runnerio.ErrOutputScanRefused }

type ExportRequest struct {
	RunID      string
	Transcript export.EvidenceSource
	Sources    []export.EvidenceSource
	Writer     *runnerio.ACPWriterLaunch
}

type ExportResult struct {
	Dir               string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	BaseSHA           string
	Writer            *runnerio.ACPWriterEvidence
}

func (b *Backend) Export(ctx context.Context, req ExportRequest) (ExportResult, error) {
	if err := req.validate(); err != nil {
		return ExportResult{}, err
	}
	l := layoutFor(b.cfg.RunsRoot, req.RunID)
	end, err := readEndRecord(l, req.RunID)
	if err != nil {
		return ExportResult{}, err
	}
	if end.EndedBy == EndedByCanceled {
		return ExportResult{}, fmt.Errorf("%w: %w: %s", ErrCanceled, ErrNotExportable, req.RunID)
	}
	if end.EndedBy != EndedByExited || end.ExitCode != 0 {
		return ExportResult{}, fmt.Errorf("%w: %s %s with exit code %d", ErrNotExportable, req.RunID, end.EndedBy, end.ExitCode)
	}
	writer, err := provenWriter(l, req.Writer, end)
	if err != nil {
		return ExportResult{}, err
	}
	kind := end.Kind
	if kind == "" {
		hdr, err := readRequestHeader(l, req.RunID)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errMalformedRecord) {
			return ExportResult{}, fmt.Errorf("%w: %s: %w", ErrNotExportable, req.RunID, err)
		}
		if err != nil {
			return ExportResult{}, err
		}
		kind = hdr.Kind
	}
	if !kind.exportsFor(req.Writer) {
		return ExportResult{}, fmt.Errorf("%w: %s is a %s launch, not the writer's this export is for", ErrNotExportable, req.RunID, kind)
	}
	if _, err := os.Lstat(l.exportRecord); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return ExportResult{}, fmt.Errorf("cordon: inspect %s: %w", l.exportRecord, err)
		}
		return ExportResult{}, fmt.Errorf("%w: %s", ErrAlreadyExported, req.RunID)
	}
	root, err := openWorktree(l)
	if err != nil {
		return ExportResult{}, err
	}
	defer func() { _ = root.Close() }()
	workspace := root.FS()
	if kind == kindAntigravityWriter {
		view, closeHeld, err := viewWithWithheld(l, req.RunID, root)
		if err != nil {
			return ExportResult{}, err
		}
		defer func() { _ = closeHeld() }()
		workspace = view
	}
	if err := os.Mkdir(l.export, 0o750); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ExportResult{}, fmt.Errorf("%w: %s", ErrAlreadyExported, req.RunID)
		}
		return ExportResult{}, fmt.Errorf("cordon: create %s: %w", l.export, err)
	}
	if err := stageEvidence(root, l, req); err != nil {
		return ExportResult{}, err
	}
	opts := export.DefaultOptions()
	opts.RefuseLinkedFiles = true
	opts.SkipBlobSync = true
	exportWorkspace := b.exportWorkspace
	if exportWorkspace == nil {
		exportWorkspace = export.Export
	}
	manifest, err := exportWorkspace(workspace, l.export, opts)
	if err != nil {
		return ExportResult{}, fmt.Errorf("cordon: export %s: %w", req.RunID, err)
	}
	res := ExportResult{Dir: l.export, Manifest: manifest, BaseSHA: end.BaseSHA, Writer: writer}
	digests, err := DigestExportDir(l.export)
	if err != nil {
		return ExportResult{}, err
	}
	if digests.Evidence != nil {
		evidence, err := readMember(l.export, export.EvidenceFilename)
		if err != nil {
			return ExportResult{}, err
		}
		res.EvidencePresent = true
		if res.Evidence, err = export.DecodeEvidenceManifest(evidence); err != nil {
			return ExportResult{}, fmt.Errorf("cordon: decode the exported evidence: %w", err)
		}
	}
	res.CommitPlanPresent = digests.CommitPlan != nil
	if err := ScanExportDir(ctx, res); err != nil {
		return ExportResult{}, err
	}
	syncExportTree := b.syncExportTree
	if syncExportTree == nil {
		syncExportTree = SyncTree
	}
	if err := syncExportTree(l.export); err != nil {
		return ExportResult{}, fmt.Errorf("cordon: make the export durable: %w", err)
	}
	rec := exportRecord{
		Version: exportRecordVersion, RunID: req.RunID,
		Manifest: digests.Manifest, Evidence: digests.Evidence, CommitPlan: digests.CommitPlan, Writer: writer,
	}
	if err := writeRecord(l.exportRecord, rec); err != nil {
		return ExportResult{}, err
	}
	return res, nil
}

func ScanExportDir(ctx context.Context, res ExportResult) error {
	if err := (exportscan.Scanner{}).Scan(ctx, res.Dir); err != nil {
		var refusal *runnerio.OutputScanRefusal
		if errors.As(err, &refusal) {
			return &ScanRefusalError{Reason: scanRefusalReason(refusal, res)}
		}
		return fmt.Errorf("cordon: scan the export: %w", err)
	}
	return nil
}

func (r ExportRequest) validate() error {
	if !runIDPattern.MatchString(r.RunID) || strings.Contains(r.RunID, "..") {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if path.Dir(r.Transcript.Path) != export.EvidenceWorkspaceDir {
		return fmt.Errorf("cordon: transcript path %q must sit directly under %s", r.Transcript.Path, export.EvidenceWorkspaceDir)
	}
	paths := map[string]bool{}
	for _, s := range append([]export.EvidenceSource{r.Transcript}, r.Sources...) {
		if paths[s.Path] {
			return fmt.Errorf("cordon: evidence path %q is declared twice", s.Path)
		}
		paths[s.Path] = true
	}
	if err := validateExportWriter(r.Writer, r.RunID); err != nil {
		return err
	}
	_, err := export.DecodeEvidenceSourceManifest(descriptorBytes(append([]export.EvidenceSource{r.Transcript}, r.Sources...)))
	if err != nil {
		return fmt.Errorf("cordon: evidence sources: %w", err)
	}
	return nil
}

func openWorktree(l layout) (*os.Root, error) {
	run, err := os.OpenRoot(filepath.Dir(l.runRoot))
	if err != nil {
		return nil, fmt.Errorf("cordon: open the run directory: %w", err)
	}
	defer func() { _ = run.Close() }()
	name := filepath.Base(l.runRoot)
	var inspected fs.FileInfo
	for _, p := range []string{name, filepath.Join(name, filepath.Base(l.worktree))} {
		if inspected, err = run.Lstat(p); err != nil {
			return nil, fmt.Errorf("cordon: inspect %s: %w", p, err)
		}
		if !inspected.IsDir() {
			return nil, fmt.Errorf("%w: %s is not a directory", ErrWorktreeReplaced, p)
		}
	}
	root, err := run.OpenRoot(filepath.Join(name, filepath.Base(l.worktree)))
	if err != nil {
		return nil, fmt.Errorf("cordon: open the worktree: %w", err)
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(opened, inspected) {
		_ = root.Close()
		return nil, fmt.Errorf("%w: it changed while it was opened", ErrWorktreeReplaced)
	}
	return root, nil
}

func stageEvidence(root *os.Root, l layout, req ExportRequest) error {
	info, err := root.Lstat(export.EvidenceWorkspaceDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("cordon: inspect the evidence directory: %w", err)
	case !info.IsDir():
		if err := root.Remove(export.EvidenceWorkspaceDir); err != nil {
			return fmt.Errorf("cordon: replace the evidence directory: %w", err)
		}
		err = os.ErrNotExist
	}
	if err != nil {
		if err := root.Mkdir(export.EvidenceWorkspaceDir, 0o700); err != nil {
			return fmt.Errorf("cordon: create the evidence directory: %w", err)
		}
	}
	transcript, err := os.Open(l.transcript)
	if err != nil {
		return fmt.Errorf("cordon: open the transcript: %w", err)
	}
	defer func() { _ = transcript.Close() }()
	if err := replaceFile(root, req.Transcript.Path, transcript); err != nil {
		return err
	}
	sources := []export.EvidenceSource{req.Transcript}
	for _, s := range req.Sources {
		if info, err := root.Lstat(s.Path); err == nil && info.Mode().IsRegular() {
			sources = append(sources, s)
		}
	}
	return replaceFile(root, export.EvidenceDescriptorPath, strings.NewReader(string(descriptorBytes(sources))))
}

func descriptorBytes(sources []export.EvidenceSource) []byte {
	body, err := json.Marshal(export.EvidenceSourceManifest{Version: export.EvidenceSourceVersion, Sources: sources})
	if err != nil {
		panic(fmt.Sprintf("marshal evidence descriptor: %v", err))
	}
	return body
}

func replaceFile(root *os.Root, name string, body io.Reader) error {
	if err := root.RemoveAll(name); err != nil {
		return fmt.Errorf("cordon: clear %s: %w", name, err)
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("cordon: create %s: %w", name, err)
	}
	_, err = io.Copy(f, body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("cordon: write %s: %w", name, err)
	}
	return nil
}

func SyncTree(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		f, err := os.Open(p) //nolint:gosec // G304: the export the daemon just wrote
		if err != nil {
			return err
		}
		return errors.Join(f.Sync(), f.Close())
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := atomicfile.SyncDir(dirs[i]); err != nil {
			return err
		}
	}
	return atomicfile.SyncDir(filepath.Dir(dir))
}

func scanRefusalReason(refusal *runnerio.OutputScanRefusal, res ExportResult) string {
	rule := "an unnamed credential rule"
	for _, known := range credentialpattern.All() {
		if refusal.Rule == known.ID {
			rule = "credential rule " + known.ID
			break
		}
	}
	return fmt.Sprintf("output scan refused the export: %s matched %s", scannedItem(refusal.File, res), rule)
}

func scannedItem(file string, res ExportResult) string {
	switch file {
	case export.ManifestFilename:
		return "the repo manifest"
	case export.EvidenceFilename:
		return "the evidence manifest"
	case export.CommitPlanFilename:
		return "the commit plan"
	}
	var names []string
	if hexDigest, ok := strings.CutPrefix(file, "blobs/sha256/"); ok {
		for _, e := range res.Manifest.Entries {
			if e.Kind == export.EntryRegular && !e.BlobOmitted && contentaddr.Hex(string(*e.Digest)) == hexDigest {
				names = append(names, e.Path)
			}
		}
		if len(names) > 0 {
			return "worktree file " + namedWithOthers(names)
		}
	}
	if hexDigest, ok := strings.CutPrefix(file, export.EvidenceBlobsDirname+"/sha256/"); ok {
		for _, e := range res.Evidence.Entries {
			if contentaddr.Hex(string(e.Digest)) == hexDigest {
				names = append(names, e.Label)
			}
		}
		if len(names) > 0 {
			return "evidence item " + namedWithOthers(names)
		}
	}
	return "an unnamed exported file"
}

func namedWithOthers(names []string) string {
	shown := strconv.Quote(names[0])
	for _, rule := range credentialpattern.All() {
		if rule.Pattern.MatchString(names[0]) {
			shown = domain.RedactedName(names[0])
			break
		}
	}
	if len(names) == 1 {
		return shown
	}
	return fmt.Sprintf("%s (and %d more with the same content)", shown, len(names)-1)
}
