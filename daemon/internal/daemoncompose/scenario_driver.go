package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type scenarioStageDriver struct {
	*fake.StageDriver
	scenario Scenario
	store    *store.Store
	blobs    *signet.BlobStore
	imports  ScenarioImportAuthority
	exports  ScenarioExportLookup
	world    scenarioWorld
	workDir  string
	live     *scenarioLiveWriter
}

type ScenarioImportAuthority interface {
	ImportOptionsRecord(
		ctx context.Context, id domain.InvocationID, spec exec.StartSpec, base importer.Options,
	) (importer.Options, error)
}

type ScenarioExportLookup interface {
	LookupExecutionExportRecord(
		ctx context.Context, id domain.InvocationID,
	) (domain.ExecutionExport, bool, error)
}

func (d scenarioStageDriver) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if _, started := d.StartSpec(id); started {
		return d.StageDriver.Start(ctx, id, spec)
	}
	run, project, err := d.runProject(ctx, spec.RunID)
	if err != nil {
		return err
	}
	if engine.IsSpecificationInvocationIdentity(id, spec.RunID, spec.StageID) {
		output := specificationOutput(project.ScenarioProject)
		if d.scenario.Outbound != nil && id == domain.SpecificationInvocationID(spec.RunID, 1) {
			output = specify.Output{FetchRequests: []specify.FetchRequest{{
				URL: project.ResearchURL(), Purpose: "Read the scenario's research page.",
			}}}
		}
		if err := specifyfake.Script(d.StageDriver, id, 0, 0, output); err != nil {
			return err
		}
		return d.StageDriver.Start(ctx, id, spec)
	}
	if refused, err := d.refuseOnQuota(ctx, id, spec, run); err != nil || refused {
		return err
	}
	if d.live != nil {
		d.Script(id, fake.StageScript{
			Outcome: fake.OutcomeComplete,
			Result:  exec.StageResult{Summary: "The scenario implementer delivered its files after the operator's message."},
		})
		if err := d.StageDriver.Start(ctx, id, spec); err != nil {
			return err
		}
		d.live.begin(id)
		return nil
	}
	if outbound := d.scenario.Outbound; outbound != nil {
		outbound.Delivering(project.ID)
	}
	if err := d.deliver(ctx, id, spec, project); err != nil {
		return fmt.Errorf("scenario %s: deliver %s: %w", d.scenario.Name, id, err)
	}
	d.Script(id, fake.StageScript{
		PendingInspects: 1, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{Summary: "The scenario implementer delivered its files."},
	})
	return d.StageDriver.Start(ctx, id, spec)
}

func (d scenarioStageDriver) runProject(
	ctx context.Context, id domain.RunID,
) (domain.Run, scenarioProjectWorld, error) {
	var run domain.Run
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, id)
		return err
	}); err != nil {
		return domain.Run{}, scenarioProjectWorld{}, fmt.Errorf("scenario %s: read run %s: %w", d.scenario.Name, id, err)
	}
	project, err := d.world.project(run.ProjectID)
	return run, project, err
}

func (d scenarioStageDriver) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	if d.live == nil || !d.live.began(id) {
		return d.StageDriver.Inspect(ctx, id)
	}
	if d.live.waiting(id) {
		return exec.Inspection{Status: exec.StatusRunning, Live: true}, nil
	}
	if err := d.deliverSteered(ctx, id); err != nil {
		return exec.Inspection{}, err
	}
	inspection, err := d.StageDriver.Inspect(ctx, id)
	if err == nil && (inspection.Status.Terminal() || inspection.Status == exec.StatusGone) {
		d.live.end(id)
	}
	return inspection, err
}

func (d scenarioStageDriver) deliverSteered(ctx context.Context, id domain.InvocationID) error {
	d.live.delivery.Lock()
	defer d.live.delivery.Unlock()
	if _, err := d.Collect(ctx, id); !errors.Is(err, exec.ErrResultNotReady) {
		return nil
	}
	spec, _ := d.StartSpec(id)
	_, project, err := d.runProject(ctx, spec.RunID)
	if err != nil {
		return err
	}
	if err := d.deliver(ctx, id, spec, project); err != nil {
		return fmt.Errorf("scenario %s: deliver %s: %w", d.scenario.Name, id, err)
	}
	return nil
}

func (d scenarioStageDriver) refuseOnQuota(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, run domain.Run,
) (bool, error) {
	refusal := d.scenario.QuotaRefusal
	if refusal == nil {
		return false, nil
	}
	if run.AttemptNumber > 1 {
		return false, nil
	}
	quota := &domain.QuotaRefusal{Window: refusal.Window}
	if refusal.ResetAfter > 0 {
		resetsAt := time.Now().UTC().Add(refusal.ResetAfter)
		quota.ResetsAt = &resetsAt
	}
	d.Script(id, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result: exec.StageResult{
			Summary:      "The scenario provider refused the run: its quota window is exhausted.",
			Cause:        domain.FailureCauseQuota,
			QuotaRefusal: quota,
		},
	})
	return true, d.StageDriver.Start(ctx, id, spec)
}

var scenarioCommitDate = time.Unix(1700000000, 0).UTC()

func (d scenarioStageDriver) deliver(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, project scenarioProjectWorld,
) error {
	if _, recorded, err := d.exports.LookupExecutionExportRecord(ctx, id); err != nil || recorded {
		return err
	}
	var admission domain.ExecutionAdmission
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
		return err
	}); err != nil {
		return fmt.Errorf("read admission: %w", err)
	}
	dir := filepath.Join(d.workDir, string(id))
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	workspace := filepath.Join(dir, "workspace")
	if err := writeTree(workspace, project.workspace()); err != nil {
		return err
	}
	handoff := filepath.Join(dir, "handoff")
	manifest, err := export.Export(os.DirFS(workspace), handoff, export.Options{})
	if err != nil {
		return fmt.Errorf("export workspace: %w", err)
	}
	manifestDigest, err := d.putExport(manifest, handoff)
	if err != nil {
		return err
	}
	checkout := filepath.Join(dir, "checkout")
	if _, err := scenarioGit(d.workDir, "clone", "-q", "--no-hardlinks", project.BaseDir, checkout); err != nil {
		return err
	}
	options, err := d.imports.ImportOptionsRecord(
		ctx, id, spec, importer.Options{BaseSHA: spec.Base.BaseSHA, CommitDate: scenarioCommitDate},
	)
	if err != nil {
		return fmt.Errorf("import options: %w", err)
	}
	imported, err := importer.Import(ctx, handoff, checkout, options)
	if err != nil {
		return fmt.Errorf("import delivery: %w", err)
	}
	if !importer.AllAdvisory(imported.Findings, options.Policy.CandidateAutomationChanges) || imported.CommitSHA == "" {
		return fmt.Errorf("import delivery: refused with findings %v", imported.Findings)
	}
	record, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: id, AdmissionID: admission.ID, ObservedBaseSHA: spec.Base.BaseSHA,
		HeadSHA: imported.CommitSHA, ManifestDigest: manifestDigest, RecordedAt: admission.AdmittedAt,
	})
	if err != nil {
		return err
	}
	return engine.RecordExecutionExport(ctx, d.store, record, engine.ProductionReplay{
		InvocationID: id, ObservedBaseSHA: spec.Base.BaseSHA, HeadSHA: imported.CommitSHA,
		Manifest: manifest, ManifestDigest: manifestDigest, ImportOptions: options,
	}, nil, nil)
}

func (d scenarioStageDriver) putExport(manifest export.Manifest, handoff string) (domain.Digest, error) {
	body, err := manifest.Encode()
	if err != nil {
		return "", err
	}
	digest := scenarioDigest(body)
	if _, err := d.blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return "", fmt.Errorf("store export manifest: %w", err)
	}
	for _, entry := range manifest.Entries {
		if entry.Kind != export.EntryRegular || entry.BlobOmitted || entry.Digest == nil {
			continue
		}
		blob := domain.Digest(*entry.Digest)
		content, err := os.ReadFile(filepath.Join(handoff, "blobs", "sha256", contentaddr.Hex(string(blob)))) //nolint:gosec // the driver's own export directory and a manifest digest
		if err != nil {
			return "", err
		}
		if _, err := d.blobs.Put(blob, bytes.NewReader(content)); err != nil {
			return "", fmt.Errorf("store export blob: %w", err)
		}
	}
	return digest, nil
}

func specificationOutput(project ScenarioProject) specify.Output {
	specification := project.Specification
	return specify.Output{Specification: &specification}
}

type scenarioReviewSource struct {
	*fake.ReviewSource
}

var _ exec.ReviewSource = scenarioReviewSource{}

func (s scenarioReviewSource) RequestReview(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	s.Script(id, fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.ReviewResult{HeadSHA: req.HeadSHA, Findings: []domain.Finding{}},
	})
	return s.ReviewSource.RequestReview(ctx, id, req)
}

type scenarioRoom struct {
	verify.ProcRoom
	recipe []byte
	before func(context.Context) error
}

func (r *scenarioRoom) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	if r.before != nil {
		if err := r.before(ctx); err != nil {
			return verify.StepResult{}, err
		}
	}
	return r.ProcRoom.Run(ctx, workdir, argv)
}

func (r scenarioRoom) ReadRecipe(context.Context) ([]byte, error) {
	return bytes.Clone(r.recipe), nil
}
