package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type proofCordonRun struct {
	worktree, session string
	specification     bool
	ended             bool
}

type proofCordon struct {
	t           *testing.T
	refusal     error
	exitCode    int
	writeOutput bool
	dropsAfter  bool
	unreachable bool
	failSpec    bool
	keepsRuns   bool
	onLaunch    func()
	launches    []cordon.LaunchRequest
	cancels     []string
	runs        map[string]*proofCordonRun
}

func newProofCordon(t *testing.T) *proofCordon {
	t.Helper()
	return &proofCordon{t: t, writeOutput: true, runs: map[string]*proofCordonRun{}}
}

var errProofHostUnreachable = errors.New("the host doesn't answer")

func argAfter(args []string, flag string) string {
	if at := slices.Index(args, flag); at >= 0 && at+1 < len(args) {
		return args[at+1]
	}
	return ""
}

func specificationLaunch(req cordon.LaunchRequest) bool {
	return slices.Contains(req.Args, "--json-schema")
}

func (c *proofCordon) launchesOf(launch domain.StageName) []cordon.LaunchRequest {
	return slices.DeleteFunc(slices.Clone(c.launches), func(req cordon.LaunchRequest) bool {
		return specificationLaunch(req) != (launch == domain.StageNameSpecification)
	})
}

func (c *proofCordon) Launch(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
	if c.refusal != nil {
		return cordon.LaunchResult{}, c.refusal
	}
	c.launches = append(c.launches, req)
	if c.onLaunch != nil {
		c.onLaunch()
	}
	run := &proofCordonRun{
		worktree: filepath.Join(c.t.TempDir(), "worktree"), session: argAfter(req.Args, "--session-id"),
		specification: specificationLaunch(req),
	}
	c.runs[req.RunID] = run
	if err := req.Seeder.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.BaseSHA, run.worktree); err != nil {
		return cordon.LaunchResult{}, err
	}
	if c.dropsAfter {
		return cordon.LaunchResult{}, errors.New("the connection dropped")
	}
	read, err := os.ReadFile(filepath.Join(run.worktree, "conformance", "input.txt"))
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	instruction := strings.TrimPrefix(string(req.HostInstructions.Body), "Conformance instruction token: ")
	answer := strings.TrimSpace(string(read)) + "\n" + strings.TrimSpace(instruction) + "\n"
	if c.writeOutput {
		output := filepath.Join(run.worktree, "conformance", "output.txt")
		if err := os.WriteFile(output, []byte(answer), 0o600); err != nil { //nolint:gosec // G703: test-owned worktree
			return cordon.LaunchResult{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(run.worktree, "summary.md"), []byte(answer), 0o600); err != nil { //nolint:gosec // G703: test-owned worktree
		return cordon.LaunchResult{}, err
	}
	run.ended = true
	if c.failSpec && run.specification {
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited, ExitCode: 1}, nil
	}
	return cordon.LaunchResult{EndedBy: cordon.EndedByExited, ExitCode: c.exitCode}, nil
}

func (c *proofCordon) Export(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	run, ok := c.runs[req.RunID]
	if !ok {
		return cordon.ExportResult{}, cordon.ErrNoRun
	}
	root := c.t.TempDir()
	blob := func(channel string, body []byte) export.Digest {
		sum := sha256.Sum256(body)
		name := hex.EncodeToString(sum[:])
		dir := filepath.Join(root, channel, "sha256")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			c.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil { //nolint:gosec // G703: test-owned export directory
			c.t.Fatal(err)
		}
		return export.Digest("sha256:" + name)
	}
	result := cordon.ExportResult{Dir: root, EvidencePresent: true}
	if output, err := os.ReadFile(filepath.Join(run.worktree, "conformance", "output.txt")); err == nil {
		size, digest := int64(len(output)), blob("blobs", output)
		result.Manifest.Entries = []export.Entry{{
			Path: "conformance/output.txt", Kind: export.EntryRegular, Digest: &digest, Size: &size,
		}}
	}
	summary, err := os.ReadFile(filepath.Join(run.worktree, "summary.md"))
	if err != nil {
		return cordon.ExportResult{}, err
	}
	structured := ""
	if run.specification {
		reply, err := json.Marshal(string(summary))
		if err != nil {
			return cordon.ExportResult{}, err
		}
		structured = fmt.Sprintf(`,"structured_output":{"reply":%s}`, reply)
	}
	transcript := fmt.Appendf(nil, `{"type":"system","subtype":"init","session_id":%q,"mcp_servers":[],"plugins":[]}`+"\n"+
		`{"type":"result","subtype":"success","session_id":%q,"is_error":false%s}`+"\n", run.session, run.session, structured)
	for _, source := range []struct {
		label, media string
		body         []byte
	}{
		{export.SummaryEvidenceLabel, "text/markdown", summary}, {"agent-transcript", "application/jsonl", transcript},
	} {
		result.Evidence.Entries = append(result.Evidence.Entries, export.EvidenceEntry{
			Label: source.label, MediaType: source.media, Size: int64(len(source.body)),
			Digest:     blob(export.EvidenceBlobsDirname, source.body),
			Provenance: export.EvidenceProvenance{ProducerInvocationID: req.Transcript.ProducerInvocationID},
		})
	}
	return result, nil
}

func (c *proofCordon) Started(_ context.Context, runID string) (bool, error) {
	if c.unreachable {
		return false, errProofHostUnreachable
	}
	_, ok := c.runs[runID]
	return ok, nil
}

func (c *proofCordon) RequestCancellation(_ context.Context, runID string) error {
	if c.unreachable {
		return errProofHostUnreachable
	}
	c.cancels = append(c.cancels, runID)
	return nil
}

func (c *proofCordon) Recover(_ context.Context, req cordon.RecoverRequest) (cordon.RecoveryResult, error) {
	if c.unreachable {
		return cordon.RecoveryResult{}, errProofHostUnreachable
	}
	run, ok := c.runs[req.RunID]
	if !ok {
		return cordon.RecoveryResult{}, cordon.ErrNoRun
	}
	run.ended = true
	return cordon.RecoveryResult{Outcome: cordon.RecoveryLost, EndedBy: cordon.EndedByLost}, nil
}

func (c *proofCordon) ReleaseFinished(_ context.Context, runIDs []string) error {
	if c.unreachable {
		return errProofHostUnreachable
	}
	if c.keepsRuns {
		return errors.New("the host kept the run")
	}
	for _, id := range runIDs {
		if run, ok := c.runs[id]; ok && run.ended {
			delete(c.runs, id)
		}
	}
	return nil
}

type cordonProofFixture struct {
	env       adapterProofEnv
	proof     *daemoncompose.CordonAdapterProof
	tokenRead []domain.ClientEnrollmentID
	logs      *bytes.Buffer
}

func newCordonProofFixture(t *testing.T, env adapterProofEnv, hosts ...daemoncompose.CordonProofHost) *cordonProofFixture {
	t.Helper()
	root := t.TempDir()
	token, err := runnerio.NewSetupToken([]byte("sk-ant-oat01-" + strings.Repeat("f", 40)))
	if err != nil {
		t.Fatal(err)
	}
	f := &cordonProofFixture{env: env, logs: &bytes.Buffer{}}
	f.proof = &daemoncompose.CordonAdapterProof{
		Store:     env.st,
		Selection: func(context.Context) (*engine.AgentSelection, error) { return &env.selection, nil },
		Hosts:     hosts,
		ReadToken: func(_ context.Context, id domain.ClientEnrollmentID, _ int) (runnerio.SetupToken, error) {
			f.tokenRead = append(f.tokenRead, id)
			return token, nil
		},
		StateDir: filepath.Join(root, "state"), SeedRoot: filepath.Join(root, "seeds"),
		Base:         domain.BaseRevision{Repo: "octo/proof", RepositoryID: 7, BaseRef: "main"},
		RequireProof: true,
		Logger:       slog.New(slog.NewTextHandler(f.logs, nil)),
	}
	return f
}

func (f *cordonProofFixture) cordonedRecord(t *testing.T) (domain.AdapterConformance, bool) {
	t.Helper()
	return f.cordonedRecordFor(t, domain.StageNameImplementation)
}

func (f *cordonProofFixture) cordonedRecordFor(t *testing.T, launch domain.StageName) (domain.AdapterConformance, bool) {
	t.Helper()
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	return f.recordFor(t, adapter.Digest, launch)
}

func (f *cordonProofFixture) recordFor(t *testing.T, adapter domain.Digest, launch domain.StageName) (domain.AdapterConformance, bool) {
	t.Helper()
	var (
		record domain.AdapterConformance
		found  bool
	)
	if err := f.env.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, found, err = tx.LatestAdapterConformance(t.Context(), adapter, domain.BackendCordonedHostProcess, &launch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

func (f *cordonProofFixture) leftBehind(t *testing.T) []string {
	t.Helper()
	var left []string
	for _, dir := range []string{filepath.Join(f.proof.StateDir, "cordon-adapter-conformance"), f.proof.SeedRoot} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, entry := range entries {
			left = append(left, filepath.Join(dir, entry.Name()))
		}
	}
	return left
}

func TestStartProvesTheCordonedWriterLaunchOnAStoreWithOnlyAWardedProof(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx, at := t.Context(), time.Now().UTC()
		if err := recordTestClaudeAdapterConformance(ctx, env.st, at); err != nil {
			t.Fatal(err)
		}
		daemonHost, firstNamed, secondNamed := newProofCordon(t), newProofCordon(t), newProofCordon(t)
		daemonHost.refusal = errors.New("the daemon's host has no cordon suite")
		f := newCordonProofFixture(t, env,
			daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: daemonHost},
			daemoncompose.CordonProofHost{ID: "mini-a", Launcher: firstNamed},
			daemoncompose.CordonProofHost{ID: "mini-b", Launcher: secondNamed},
		)
		if _, found := f.cordonedRecord(t); found {
			t.Fatal("the store already holds a cordoned proof")
		}

		retry, err := f.proof.ProveAtStart(ctx)
		if err != nil || retry {
			t.Fatalf("start proof = retry %t, %v, want a recorded pass", retry, err)
		}

		adapter, err := agentbaseline.ClaudeWardAdapter()
		if err != nil {
			t.Fatal(err)
		}
		want := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, adapter.LaunchCapabilities)
		for _, launch := range []domain.StageName{domain.StageNameImplementation, domain.StageNameSpecification} {
			record, found := f.cordonedRecordFor(t, launch)
			if !found || record.Outcome != domain.ConformancePassed || !slices.Equal(record.ProvedCapabilities, want) {
				t.Fatalf("cordoned %s record = %+v, found %t, want a pass proving %v", launch, record, found, want)
			}
			if len(firstNamed.launchesOf(launch)) != 1 || len(secondNamed.launches) != 0 {
				t.Fatalf("%s launches = %d on the first host that can launch and %d on the next, want 1 and 0",
					launch, len(firstNamed.launchesOf(launch)), len(secondNamed.launches))
			}
		}
		specifier, err := engine.ResolveRole(ctx, env.st, env.tree, domain.RoleSpecifier)
		if err != nil {
			t.Fatal(err)
		}
		launched := firstNamed.launchesOf(domain.StageNameImplementation)[0]
		if launched.Class != domain.BackendCordonedHostProcess || !launched.RequireProof ||
			!slices.Contains(launched.Args, "--safe-mode") || len(launched.Token.Reveal()) == 0 ||
			!slices.Equal(f.tokenRead, []domain.ClientEnrollmentID{env.implementer.Enrollment.ID, specifier.Enrollment.ID}) {
			t.Fatalf("launch = class %q, require proof %t, args %v, token reads %v",
				launched.Class, launched.RequireProof, launched.Args, f.tokenRead)
		}
		if left := f.leftBehind(t); len(left) != 0 || len(firstNamed.runs) != 0 {
			t.Fatalf("the proof left %v and %d runs behind", left, len(firstNamed.runs))
		}
		for _, admitted := range []struct {
			role  domain.RoleName
			class domain.RunnerBackendClass
		}{
			{domain.RoleImplementer, domain.BackendCordonedHostProcess},
			{domain.RoleRemediator, domain.BackendCordonedHostProcess},
			{domain.RoleSpecifier, domain.BackendCordonedHostProcess},
			{domain.RoleImplementer, domain.BackendUncordonedSimulatorHostProcess},
			{domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff},
		} {
			if _, err := env.selection.CheckRole(ctx, env.st, admitted.role, admitted.class, env.prompts[admitted.role], at); err != nil {
				t.Fatalf("%s under %s after the start proof: %v", admitted.role, admitted.class, err)
			}
		}
	})
}

func TestAFailedCordonedWriterProofRevokesOnlyTheCordonedPass(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]struct {
		fail func(*proofCordon)
		want domain.ConformanceOutcome
	}{
		"the run exits with a failure":    {func(c *proofCordon) { c.exitCode = 1 }, domain.ConformanceFailed},
		"the launch fails after it began": {func(c *proofCordon) { c.dropsAfter = true }, domain.ConformanceFailed},
		"the run writes no output":        {func(c *proofCordon) { c.writeOutput = false }, domain.ConformancePassed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withAdapterProof(t, func(env adapterProofEnv) {
				ctx := t.Context()
				if err := recordTestClaudeAdapterConformance(ctx, env.st, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				warded, _ := latestAdapterRecord(t, env.st)
				host := newProofCordon(t)
				f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: host})
				if retry, err := f.proof.ProveAtStart(ctx); err != nil || retry {
					t.Fatalf("first proof = retry %t, %v", retry, err)
				}
				failure.fail(host)

				retry, err := f.proof.ProveAtStart(ctx)
				if err != nil || retry {
					t.Fatalf("failed proof = retry %t, %v, want a recorded failure and no retry", retry, err)
				}
				if record, _ := f.cordonedRecord(t); record.Outcome != failure.want ||
					record.ProvedCapabilities.Has(domain.LaunchCapMutationTools) {
					t.Fatalf("cordoned record = %+v, want a %s row that stops proving the writer's tools", record, failure.want)
				}
				if after, _ := latestAdapterRecord(t, env.st); !reflect.DeepEqual(after, warded) {
					t.Fatalf("warded record = %+v, want %+v untouched", after, warded)
				}
				if left := f.leftBehind(t); len(left) != 0 || len(host.runs) != 0 {
					t.Fatalf("the proof left %v and %d runs behind", left, len(host.runs))
				}
			})
		})
	}
}

func TestACordonedWriterProofNoHostCanLaunchRecordsNothingAndIsRetried(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		daemonHost, named := newProofCordon(t), newProofCordon(t)
		daemonHost.refusal, named.refusal = errors.New("no cordon suite"), errors.New("the host is unreachable")
		f := newCordonProofFixture(t, env,
			daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: daemonHost},
			daemoncompose.CordonProofHost{ID: "mini-a", Launcher: named, Refuse: func(context.Context) error { return nil }},
		)

		retry, err := f.proof.ProveAtStart(ctx)
		if err != nil || !retry {
			t.Fatalf("start proof = retry %t, %v, want a retry", retry, err)
		}
		if record, found := f.cordonedRecord(t); found {
			t.Fatalf("cordoned record = %+v, want none from a proof no host launched", record)
		}
		if left := f.leftBehind(t); len(left) != 0 {
			t.Fatalf("the proof left %v behind", left)
		}

		stopped, stop := context.WithCancel(ctx)
		stop()
		if retry, err := f.proof.ProveAtStart(stopped); !errors.Is(err, context.Canceled) || retry {
			t.Fatalf("start proof under a stopped start = retry %t, %v, want the stop and no retry", retry, err)
		}

		named.refusal = nil
		if ran, err := f.proof.ProveHeld(ctx); err != nil || !ran {
			t.Fatalf("retry = ran %t, %v, want the proof", ran, err)
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed {
			t.Fatalf("cordoned record after the retry = %+v, want a pass", record)
		}

		named.refusal = errors.New("the host is unreachable")
		if retry, err := f.proof.ProveAtStart(ctx); err != nil || !retry {
			t.Fatalf("a later start's proof = retry %t, %v, want a retry", retry, err)
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed {
			t.Fatalf("cordoned record after a start no host could launch = %+v, want the earlier pass left alone", record)
		}
		named.refusal = nil
		launched := len(named.launchesOf(domain.StageNameImplementation))
		if ran, err := f.proof.ProveHeld(ctx); err != nil || !ran || len(named.launchesOf(domain.StageNameImplementation)) != launched+1 {
			t.Fatalf("retry over a standing pass = ran %t, %v, after %d launches, want the start's unfinished proof",
				ran, err, len(named.launchesOf(domain.StageNameImplementation))-launched)
		}
		if ran, err := f.proof.ProveHeld(ctx); err != nil || ran {
			t.Fatalf("a pass after the proof settled = ran %t, %v, want no proof", ran, err)
		}
	})
}

func TestACordonedWriterProofMovesPastAHostThatStopsAnsweringAndLeavesNoRunThere(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		silent, next := newProofCordon(t), newProofCordon(t)
		f := newCordonProofFixture(t, env,
			daemoncompose.CordonProofHost{ID: "mini-a", Launcher: silent},
			daemoncompose.CordonProofHost{ID: "mini-b", Launcher: next},
		)
		silent.dropsAfter, silent.unreachable = true, true

		retry, err := f.proof.ProveAtStart(ctx)
		if err != nil || retry {
			t.Fatalf("proof past a host that stopped answering = retry %t, %v, want the next host's pass", retry, err)
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed ||
			len(next.launchesOf(domain.StageNameImplementation)) != 1 {
			t.Fatalf("cordoned record = %+v after %d launches on the next host, want its pass",
				record, len(next.launchesOf(domain.StageNameImplementation)))
		}
		if len(silent.runs) != 1 || len(f.leftBehind(t)) != 2 {
			t.Fatalf("runs = %d, kept = %v, want the unanswered run's recovery record kept until its host answers",
				len(silent.runs), f.leftBehind(t))
		}
		var stranded string
		for id := range silent.runs {
			stranded = id
		}

		silent.dropsAfter, silent.unreachable = false, false
		launched := len(silent.launches) + len(next.launches)
		ran, err := f.proof.ProveHeld(ctx)
		if err != nil || ran || len(silent.launches)+len(next.launches) != launched {
			t.Fatalf("a pass over a standing proof = ran %t, %v, after %d new launches, want only its recovery",
				ran, err, len(silent.launches)+len(next.launches)-launched)
		}
		if !slices.Contains(silent.cancels, stranded) || len(silent.runs) != 0 || len(f.leftBehind(t)) != 0 {
			t.Fatalf("cancels = %v, runs = %d, kept = %v, want the stranded run ended and released",
				silent.cancels, len(silent.runs), f.leftBehind(t))
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed {
			t.Fatalf("cordoned record after the recovery = %+v, want the other host's pass to stand", record)
		}
	})
}

func TestACordonedWriterProofKeepsOneRecoveryRecordForAHostThatNeverAnswers(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		asleep := newProofCordon(t)
		f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: "mini-a", Launcher: asleep})
		asleep.refusal, asleep.unreachable = errProofHostUnreachable, true

		if retry, err := f.proof.ProveAtStart(ctx); err != nil || !retry {
			t.Fatalf("start proof on a host that never answers = retry %t, %v, want a retry", retry, err)
		}
		kept := f.leftBehind(t)
		if len(kept) != 2 {
			t.Fatalf("kept = %v, want one recovery record and its seed", kept)
		}
		for range 2 {
			if ran, err := f.proof.ProveHeld(ctx); !ran || err == nil {
				t.Fatalf("retry on a host that never answers = ran %t, %v, want an unfinished proof", ran, err)
			}
		}
		if again := f.leftBehind(t); !slices.Equal(again, kept) {
			t.Fatalf("kept = %v after two retries, want only %v", again, kept)
		}

		asleep.refusal, asleep.unreachable = nil, false
		if ran, err := f.proof.ProveHeld(ctx); !ran || err != nil {
			t.Fatalf("proof once the host answers = ran %t, %v, want a pass", ran, err)
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed ||
			len(asleep.launchesOf(domain.StageNameImplementation)) != 1 || len(f.leftBehind(t)) != 0 {
			t.Fatalf("record = %+v after %d launches, kept = %v, want one launch's pass and nothing kept",
				record, len(asleep.launchesOf(domain.StageNameImplementation)), f.leftBehind(t))
		}
	})
}

func TestAnInterruptedCordonedProofIsNeverAPassAndLeavesNoRun(t *testing.T) {
	t.Parallel()
	launches := []domain.StageName{domain.StageNameImplementation, domain.StageNameSpecification}
	for _, interrupted := range launches {
		t.Run(string(interrupted), func(t *testing.T) {
			t.Parallel()
			withAdapterProof(t, func(env adapterProofEnv) {
				ctx := t.Context()
				host := newProofCordon(t)
				f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: "mini-a", Launcher: host})
				records := filepath.Join(f.proof.StateDir, "cordon-adapter-conformance")
				var (
					name string
					body []byte
				)
				host.onLaunch = func() {
					entries, err := os.ReadDir(records)
					if err != nil || len(entries) != 1 {
						t.Fatalf("recovery records at launch = %v, %v, want one", entries, err)
					}
					if specificationLaunch(host.launches[len(host.launches)-1]) != (interrupted == domain.StageNameSpecification) {
						return
					}
					name = entries[0].Name()
					if body, err = os.ReadFile(filepath.Join(records, name)); err != nil { //nolint:gosec // G304: test-owned state directory
						t.Fatal(err)
					}
				}
				if err := f.proof.Prove(ctx); err != nil {
					t.Fatal(err)
				}
				var killed struct {
					Seed   string
					Export cordon.ExportRequest
				}
				if err := json.Unmarshal(body, &killed); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(killed.Seed, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(records, name), body, 0o600); err != nil {
					t.Fatal(err)
				}
				host.runs[killed.Export.RunID] = &proofCordonRun{}

				atLaunch := map[domain.StageName]domain.AdapterConformance{}
				host.onLaunch = func() {
					if len(atLaunch) != 0 {
						return
					}
					for _, launch := range launches {
						atLaunch[launch], _ = f.cordonedRecordFor(t, launch)
					}
				}
				restarted := *f.proof
				if err := restarted.Prove(ctx); err != nil {
					t.Fatal(err)
				}
				for _, launch := range launches {
					want := domain.ConformancePassed
					if launch == interrupted {
						want = domain.ConformanceFailed
					}
					if atLaunch[launch].Outcome != want {
						t.Fatalf("cordoned %s record once the daemon was back = %+v, want %s: only the interrupted proof revokes its pass",
							launch, atLaunch[launch], want)
					}
				}
				if !slices.Contains(host.cancels, killed.Export.RunID) || len(host.runs) != 0 || len(f.leftBehind(t)) != 0 {
					t.Fatalf("cancels = %v, runs = %d, kept = %v, want the interrupted run ended and released",
						host.cancels, len(host.runs), f.leftBehind(t))
				}
				if record, _ := f.cordonedRecordFor(t, interrupted); record.Outcome != domain.ConformancePassed {
					t.Fatalf("cordoned record after the next start = %+v, want its own proof's pass", record)
				}
			})
		})
	}
}

func TestAFailedSpecificationProofHoldsOnlyTheCordonedSpecifier(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx, at := t.Context(), time.Now().UTC()
		host := newProofCordon(t)
		f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: host})
		if retry, err := f.proof.ProveAtStart(ctx); err != nil || retry {
			t.Fatalf("first proof = retry %t, %v", retry, err)
		}
		host.failSpec = true

		if retry, err := f.proof.ProveAtStart(ctx); err != nil || retry {
			t.Fatalf("failed specification proof = retry %t, %v, want a recorded failure and no retry", retry, err)
		}
		if record, _ := f.cordonedRecordFor(t, domain.StageNameSpecification); record.Outcome != domain.ConformanceFailed {
			t.Fatalf("specification record = %+v, want a failure", record)
		}
		if record, _ := f.cordonedRecord(t); record.Outcome != domain.ConformancePassed {
			t.Fatalf("writer record = %+v, want its pass to stand", record)
		}
		if _, err := env.selection.CheckRole(ctx, env.st, domain.RoleImplementer, domain.BackendCordonedHostProcess,
			env.prompts[domain.RoleImplementer], at); err != nil {
			t.Fatalf("cordoned implementer after a failed specification proof: %v", err)
		}
		if _, err := env.selection.CheckRole(ctx, env.st, domain.RoleSpecifier, domain.BackendCordonedHostProcess,
			env.prompts[domain.RoleSpecifier], at); err == nil {
			t.Fatal("cordoned specifier admitted after its proof failed")
		}
		if left := f.leftBehind(t); len(left) != 0 || len(host.runs) != 0 {
			t.Fatalf("the proof left %v and %d runs behind", left, len(host.runs))
		}

		host.failSpec = false
		writers := len(host.launchesOf(domain.StageNameImplementation))
		if ran, err := f.proof.ProveHeld(ctx); err != nil || !ran {
			t.Fatalf("retry of the held specification proof = ran %t, %v", ran, err)
		}
		if record, _ := f.cordonedRecordFor(t, domain.StageNameSpecification); record.Outcome != domain.ConformancePassed ||
			len(host.launchesOf(domain.StageNameImplementation)) != writers {
			t.Fatalf("specification record = %+v after %d new writer launches, want its pass and no writer proof",
				record, len(host.launchesOf(domain.StageNameImplementation))-writers)
		}
	})
}

func TestACordonedProofNeverLaunchesBesideAnUnreleasedRun(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		host := newProofCordon(t)
		f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: "mini-a", Launcher: host})
		host.keepsRuns = true

		if retry, err := f.proof.ProveAtStart(ctx); err != nil || !retry {
			t.Fatalf("start proof on a host that keeps its run = retry %t, %v, want a retry", retry, err)
		}
		if len(host.launches) != 1 || len(host.runs) != 1 {
			t.Fatalf("launches = %d, runs = %d, want the writer proof's one run and no launch beside it",
				len(host.launches), len(host.runs))
		}

		host.keepsRuns = false
		if ran, err := f.proof.ProveHeld(ctx); err != nil || !ran {
			t.Fatalf("retry once the host releases = ran %t, %v, want both proofs", ran, err)
		}
		for _, launch := range []domain.StageName{domain.StageNameImplementation, domain.StageNameSpecification} {
			if record, _ := f.cordonedRecordFor(t, launch); record.Outcome != domain.ConformancePassed {
				t.Fatalf("cordoned %s record after the release = %+v, want a pass", launch, record)
			}
		}
		if len(host.runs) != 0 || len(f.leftBehind(t)) != 0 {
			t.Fatalf("runs = %d, kept = %v, want every run released", len(host.runs), f.leftBehind(t))
		}
	})
}

type proofReviewer struct {
	t                     *testing.T
	root                  string
	noCodexCLI            bool
	failClaude, failCodex bool
	claudeLaunches        int
	codexLaunches         []cordon.CodexReviewRequest
	runs                  map[string]bool
}

func newProofReviewer(t *testing.T) *proofReviewer {
	t.Helper()
	return &proofReviewer{t: t, root: t.TempDir(), runs: map[string]bool{}}
}

func (r *proofReviewer) answer(
	ctx context.Context, runID string, checkout cordon.Seeder, base, ref, sha string, instructions []byte, fail bool,
	transcript func(findings string) []string,
) (cordon.LaunchResult, error) {
	r.runs[runID] = true
	worktree := filepath.Join(r.t.TempDir(), "checkout")
	if err := checkout.FetchBaseWorktree(ctx, base, ref, sha, worktree); err != nil {
		return cordon.LaunchResult{}, err
	}
	read, err := os.ReadFile(filepath.Join(worktree, "conformance", "input.txt")) //nolint:gosec // G304: test-owned worktree path
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	first, _, _ := strings.Cut(string(instructions), "\n")
	instruction := strings.TrimPrefix(first, "Conformance instruction token: ")
	findings, err := json.Marshal(map[string]any{"findings": []any{map[string]any{
		"severity": "P3", "location": map[string]any{"path": "conformance/input.txt", "whole_file": true},
		"explanation": strings.TrimSpace(string(read)) + " " + instruction,
	}}})
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	path := filepath.Join(r.t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(transcript(string(findings)), "\n")+"\n"), 0o600); err != nil {
		return cordon.LaunchResult{}, err
	}
	result := cordon.LaunchResult{EndedBy: cordon.EndedByExited, TranscriptPath: path}
	if fail {
		result.ExitCode = 1
	}
	return result, nil
}

func (r *proofReviewer) Review(ctx context.Context, req cordon.ReviewRequest) (cordon.LaunchResult, error) {
	r.claudeLaunches++
	return r.answer(ctx, req.RunID, req.Checkout, req.Repository, req.BaseRef, req.HeadSHA, req.Instructions, r.failClaude,
		func(findings string) []string {
			return []string{
				`{"type":"system","subtype":"init","mcp_servers":[],"plugins":[]}`,
				`{"type":"result","subtype":"success","is_error":false,"structured_output":` + findings + `}`,
			}
		})
}

func (r *proofReviewer) CodexReview(ctx context.Context, req cordon.CodexReviewRequest) (cordon.LaunchResult, error) {
	r.codexLaunches = append(r.codexLaunches, req)
	return r.answer(ctx, req.RunID, req.Checkout, req.Repository, req.BaseRef, req.HeadSHA, req.Instructions, r.failCodex,
		func(findings string) []string {
			message, err := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{
				"id": "item_1", "type": "agent_message", "text": findings,
			}})
			if err != nil {
				r.t.Fatal(err)
			}
			return []string{
				`{"type":"thread.started","thread_id":"t"}`, `{"type":"turn.started"}`, string(message),
				`{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}`,
			}
		})
}

func (r *proofReviewer) CodexReviewPaths(runID string) cordon.CodexReviewPaths {
	return cordon.CodexReviewPaths{
		Checkout: filepath.Join(r.root, runID, "checkout"), Schema: filepath.Join(r.root, runID, "schema.json"),
	}
}

func (r *proofReviewer) HasCodexCLI() bool { return !r.noCodexCLI }

func (r *proofReviewer) AntigravityReview(context.Context, cordon.AntigravityReviewRequest) (cordon.LaunchResult, error) {
	return cordon.LaunchResult{}, errors.New("no Antigravity launch is expected")
}

func (r *proofReviewer) HasAntigravityCLI() bool { return false }

func (r *proofReviewer) AntigravityReviewMarkerPaths(runID string) []string {
	return []string{filepath.Join(r.root, runID, "marker")}
}

func (r *proofReviewer) RecoverReview(context.Context, string) (cordon.LaunchResult, error) {
	return cordon.LaunchResult{}, nil
}

func (r *proofReviewer) Started(_ context.Context, runID string) (bool, error) {
	return r.runs[runID], nil
}

func (r *proofReviewer) RequestCancellation(context.Context, string) error { return nil }

func (r *proofReviewer) ReleaseFinished(_ context.Context, runIDs []string) error {
	for _, id := range runIDs {
		delete(r.runs, id)
	}
	return nil
}

func (r *proofReviewer) ReviewInputDir(runID string) string {
	return filepath.Join(r.root, runID, "inputs")
}

func TestACordonedCodexReviewProofKeepsItsOwnRow(t *testing.T) {
	t.Parallel()
	reviewCapabilities := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance)
	needsReenrollment := errors.Join(fmt.Errorf("%w: %w", runnerio.ErrInvalidCodexReviewSpec, credential.ErrCodexAuthNeedsReenrollment),
		fmt.Errorf("%w: the proof's run has no row to mark", reviewjournal.ErrCodexReviewOperational))
	for name, tc := range map[string]struct {
		set                        func(*proofReviewer)
		accessErr                  error
		recordedExpiryPassed       bool
		wantCodex                  domain.ConformanceOutcome
		wantClaudeReview           domain.ConformanceOutcome
		wantCodexLaunches          int
		wantCodexProved            domain.LaunchCapabilitySet
		wantClaudeReviewCapsProved domain.LaunchCapabilitySet
	}{
		"a Codex pass beside a failed Claude review": {
			set:       func(r *proofReviewer) { r.failClaude = true },
			wantCodex: domain.ConformancePassed, wantCodexProved: reviewCapabilities, wantCodexLaunches: 1,
			wantClaudeReview: domain.ConformanceFailed,
		},
		"a failed Codex proof beside a Claude review pass": {
			set:       func(r *proofReviewer) { r.failCodex = true },
			wantCodex: domain.ConformanceFailed, wantCodexLaunches: 1,
			wantClaudeReview: domain.ConformancePassed, wantClaudeReviewCapsProved: reviewCapabilities,
		},
		"a Codex identity that needs re-enrollment": {
			set:              func(*proofReviewer) {},
			accessErr:        needsReenrollment,
			wantCodex:        domain.ConformanceFailed,
			wantClaudeReview: domain.ConformancePassed, wantClaudeReviewCapsProved: reviewCapabilities,
		},
		"a refreshed Codex sign-in past its recorded expiry": {
			set: func(*proofReviewer) {}, recordedExpiryPassed: true,
			wantCodex: domain.ConformancePassed, wantCodexProved: reviewCapabilities, wantCodexLaunches: 1,
			wantClaudeReview: domain.ConformancePassed, wantClaudeReviewCapsProved: reviewCapabilities,
		},
		"a dead Codex sign-in past its recorded expiry": {
			set: func(*proofReviewer) {}, recordedExpiryPassed: true,
			accessErr:        needsReenrollment,
			wantCodex:        domain.ConformanceFailed,
			wantClaudeReview: domain.ConformancePassed, wantClaudeReviewCapsProved: reviewCapabilities,
		},
		"no pinned Codex CLI": {
			set:              func(r *proofReviewer) { r.noCodexCLI = true },
			wantClaudeReview: domain.ConformancePassed, wantClaudeReviewCapsProved: reviewCapabilities,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withAdapterProof(t, func(env adapterProofEnv) {
				ctx := t.Context()
				host, fake := newProofCordon(t), newProofReviewer(t)
				tc.set(fake)
				if tc.recordedExpiryPassed {
					passRecordedExpiry(t, env.st, "codex-review/codex_cli")
				}
				f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: host})
				f.proof.Reviewer = fake
				var asked []domain.AuthIdentityID
				var admitted []credential.CodexAdmissionGeneration
				f.proof.CodexAccess = func(
					_ context.Context, id domain.AuthIdentityID, generation credential.CodexAdmissionGeneration,
				) (runnerio.CodexAccessSnapshot, error) {
					asked, admitted = append(asked, id), append(admitted, generation)
					if tc.accessErr != nil {
						return runnerio.CodexAccessSnapshot{}, tc.accessErr
					}
					return testProofCodexAccess(t), nil
				}

				if retry, err := f.proof.ProveAtStart(ctx); err != nil || retry {
					t.Fatalf("start proof = retry %t, %v, want recorded rows and no retry", retry, err)
				}

				codexAdapter, err := agentbaseline.CodexReviewAdapter()
				if err != nil {
					t.Fatal(err)
				}
				codexRow, found := f.recordFor(t, codexAdapter.Digest, domain.StageNameReview)
				if found != (tc.wantCodex != "") || (found && (codexRow.Outcome != tc.wantCodex ||
					!slices.Equal(codexRow.ProvedCapabilities, tc.wantCodexProved))) {
					t.Fatalf("Codex review row = %+v, found %t, want %q proving %v", codexRow, found, tc.wantCodex, tc.wantCodexProved)
				}
				reviewer, err := engine.CheckReviewRole(ctx, env.st, env.tree, agentbaseline.RoleLaunch,
					testReviewRole(domain.RoleReviewer, nil), "", time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				if err := engine.CheckCordonedReviewCoverage(ctx, env.st, reviewer); (err == nil) != (tc.wantCodex == domain.ConformancePassed) {
					t.Fatalf("cordoned Codex reviewer coverage = %v, want it admitted only after a pass", err)
				}
				claudeReview, _ := f.cordonedRecordFor(t, domain.StageNameReview)
				if claudeReview.Outcome != tc.wantClaudeReview ||
					!slices.Equal(claudeReview.ProvedCapabilities, tc.wantClaudeReviewCapsProved) {
					t.Fatalf("Claude review row = %+v, want %q proving %v", claudeReview, tc.wantClaudeReview, tc.wantClaudeReviewCapsProved)
				}
				if writer, _ := f.cordonedRecord(t); writer.Outcome != domain.ConformancePassed {
					t.Fatalf("Claude writer row = %+v, want it passed", writer)
				}
				if len(fake.codexLaunches) != tc.wantCodexLaunches {
					t.Fatalf("Codex launches = %d, want %d", len(fake.codexLaunches), tc.wantCodexLaunches)
				}
				if tc.wantCodexLaunches > 0 {
					launched := fake.codexLaunches[0]
					if launched.Credential.IsZero() || !launched.RequireProof ||
						launched.Class != domain.BackendCordonedHostProcess ||
						!slices.Equal(asked, []domain.AuthIdentityID{"codex-review"}) ||
						!slices.Equal(admitted, []credential.CodexAdmissionGeneration{{
							EnrollmentID: reviewer.Enrollment.ID, Generation: reviewer.Generation.Ordinal,
						}}) {
						t.Fatalf("Codex launch = class %q, require proof %t, credential %t, identities asked %v at %+v",
							launched.Class, launched.RequireProof, !launched.Credential.IsZero(), asked, admitted)
					}
				}
				if left := f.leftBehind(t); len(left) != 0 || len(fake.runs) != 0 {
					t.Fatalf("the proof left %v and %d review runs behind", left, len(fake.runs))
				}
			})
		})
	}
}

func passRecordedExpiry(t *testing.T, st *store.Store, id domain.ClientEnrollmentID) {
	t.Helper()
	ctx, at, holder := t.Context(), time.Now().UTC(), domain.InvocationID("pass-recorded-expiry")
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		enrollment, err := tx.GetClientEnrollment(ctx, id)
		if err != nil {
			return err
		}
		if enrollment.RefreshStrategy != domain.RefreshOnDemand {
			return fmt.Errorf("enrollment %s is %s, want it refreshed on demand", id, enrollment.RefreshStrategy)
		}
		generation, err := tx.CurrentEnrollmentGeneration(ctx, id)
		if err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, enrollment.AuthIdentityID, holder,
			&domain.LeaseGenerationBinding{
				EnrollmentID: id, Generation: generation.Ordinal,
				AuthStoreVolume: generation.AuthStoreVolume, StoreManifestDigest: generation.StoreManifestDigest,
			}, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		generation.Ordinal, generation.LeaseFence, generation.RecordedAt = 0, lease.Fence, at
		generation.TokenExpiry = new(at.Add(-time.Hour))
		if _, err := tx.AppendEnrollmentGeneration(ctx, generation, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, enrollment.AuthIdentityID, holder, lease.Fence, at)
	}); err != nil {
		t.Fatal(err)
	}
}

func testProofCodexAccess(t *testing.T) runnerio.CodexAccessSnapshot {
	t.Helper()
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(4*time.Hour).Unix()))
	snapshot, err := runnerio.NewCodexAccessSnapshot(fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":"h.%s.s","refresh_token":""}}`,
		payload))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestAnInterruptedCordonedCodexProofFailsOnlyTheCodexRow(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		fake := newProofReviewer(t)
		fake.noCodexCLI = true
		f := newCordonProofFixture(t, env, daemoncompose.CordonProofHost{ID: domain.DaemonHostID, Launcher: newProofCordon(t)})
		f.proof.Reviewer = fake
		f.proof.CodexAccess = func(context.Context, domain.AuthIdentityID, credential.CodexAdmissionGeneration) (runnerio.CodexAccessSnapshot, error) {
			return testProofCodexAccess(t), nil
		}
		if err := f.proof.Prove(ctx); err != nil {
			t.Fatal(err)
		}
		claudeReview, _ := f.cordonedRecordFor(t, domain.StageNameReview)

		id := domain.InvocationID("cordon-adapter-conformance-" + strings.Repeat("c", 32))
		seed := filepath.Join(f.proof.SeedRoot, ".cordon-adapter-conformance-interrupted")
		if err := os.MkdirAll(seed, 0o700); err != nil {
			t.Fatal(err)
		}
		runID := claude.RunIDFor(id)
		body, err := json.Marshal(map[string]any{
			"Version": 1, "InvocationID": id, "Launch": domain.StageNameReview, "Vendor": domain.AgentVendorCodex,
			"Host": domain.DaemonHostID, "Seed": seed, "Export": map[string]any{"RunID": runID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.proof.StateDir, "cordon-adapter-conformance", string(id)+".json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		fake.runs[runID] = true

		if err := f.proof.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		codexAdapter, err := agentbaseline.CodexReviewAdapter()
		if err != nil {
			t.Fatal(err)
		}
		if record, found := f.recordFor(t, codexAdapter.Digest, domain.StageNameReview); !found || record.Outcome != domain.ConformanceFailed {
			t.Fatalf("Codex review row = %+v, found %t, want the interrupted proof's failure", record, found)
		}
		if after, _ := f.cordonedRecordFor(t, domain.StageNameReview); !reflect.DeepEqual(after, claudeReview) {
			t.Fatalf("Claude review row = %+v, want %+v untouched", after, claudeReview)
		}
		if left := f.leftBehind(t); len(left) != 0 || len(fake.runs) != 0 {
			t.Fatalf("recovery left %v and %d review runs behind", left, len(fake.runs))
		}
	})
}

func TestRestartReusesStandingCordonedProofsOnAnUnchangedHost(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx, at := t.Context(), time.Now().UTC()
		digest := domain.Digest("sha256:" + strings.Repeat("a", 64))
		daemonHost := newProofCordon(t)
		host := daemoncompose.CordonProofHost{
			ID:            domain.DaemonHostID,
			Launcher:      daemonHost,
			Configuration: func() domain.Digest { return digest },
		}
		first := newCordonProofFixture(t, env, host)

		retry, err := first.proof.ProveAtStart(ctx)
		if err != nil || retry {
			t.Fatalf("first start proof = retry %t, %v, want a recorded pass", retry, err)
		}
		launches := []domain.StageName{domain.StageNameImplementation, domain.StageNameSpecification}
		generations := make(map[domain.StageName]uint64, len(launches))
		for _, launch := range launches {
			record, found := first.cordonedRecordFor(t, launch)
			if !found || record.Outcome != domain.ConformancePassed {
				t.Fatalf("cordoned %s record after first start = %+v, found %t, want a pass", launch, record, found)
			}
			if got := len(daemonHost.launchesOf(launch)); got != 1 {
				t.Fatalf("first start %s launches = %d, want 1", launch, got)
			}
			generations[launch] = record.Generation
		}

		restarted := newCordonProofFixture(t, env, host)
		restarted.proof.StateDir = first.proof.StateDir
		retry, err = restarted.proof.ProveAtStart(ctx)
		if err != nil || retry {
			t.Fatalf("restart proof = retry %t, %v, want reuse with no retry", retry, err)
		}
		for _, launch := range launches {
			if got := len(daemonHost.launchesOf(launch)); got != 1 {
				t.Fatalf("%s launches after restart = %d, want 1", launch, got)
			}
			record, found := restarted.cordonedRecordFor(t, launch)
			if !found || record.Generation != generations[launch] {
				t.Fatalf("cordoned %s record after restart = %+v, found %t, want generation %d unchanged",
					launch, record, found, generations[launch])
			}
		}
		if left := restarted.leftBehind(t); len(left) != 0 || len(daemonHost.runs) != 0 {
			t.Fatalf("restart left %v and %d runs behind", left, len(daemonHost.runs))
		}
		for _, role := range []domain.RoleName{domain.RoleImplementer, domain.RoleRemediator, domain.RoleSpecifier} {
			if _, err := env.selection.CheckRole(ctx, env.st, role, domain.BackendCordonedHostProcess,
				env.prompts[role], at); err != nil {
				t.Fatalf("%s under %s after restart reuse: %v", role, domain.BackendCordonedHostProcess, err)
			}
		}
	})
}

func TestRestartReusesAStandingCordonedClaudeReviewProof(t *testing.T) {
	t.Parallel()
	withAdapterProof(t, func(env adapterProofEnv) {
		ctx := t.Context()
		digest := domain.Digest("sha256:" + strings.Repeat("a", 64))
		host := daemoncompose.CordonProofHost{
			ID: domain.DaemonHostID, Launcher: newProofCordon(t),
			Configuration: func() domain.Digest { return digest },
		}
		reviewer := newProofReviewer(t)
		first := newCordonProofFixture(t, env, host)
		first.proof.Reviewer = reviewer

		if retry, err := first.proof.ProveAtStart(ctx); err != nil || retry {
			t.Fatalf("first start proof = retry %t, %v, want a recorded pass", retry, err)
		}
		record, found := first.cordonedRecordFor(t, domain.StageNameReview)
		wantProved := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance)
		if !found || record.Outcome != domain.ConformancePassed || !slices.Equal(record.ProvedCapabilities, wantProved) {
			t.Fatalf("Claude review row = %+v, found %t, want a pass proving %v", record, found, wantProved)
		}
		adapter, err := agentbaseline.ClaudeWardAdapter()
		if err != nil {
			t.Fatal(err)
		}
		launch, err := agentbaseline.Launch(domain.StageNameReview)
		if err != nil {
			t.Fatal(err)
		}
		if err := domain.ValidateAdapterLaunchCoverage(record, adapter.Digest, domain.BackendCordonedHostProcess, launch,
			domain.LaunchCapAuxiliaryInferenceControl); err != nil {
			t.Fatalf("Claude review row doesn't cover the review launch: %v", err)
		}

		restarted := newCordonProofFixture(t, env, host)
		restarted.proof.StateDir = first.proof.StateDir
		restarted.proof.Reviewer = reviewer
		if retry, err := restarted.proof.ProveAtStart(ctx); err != nil || retry {
			t.Fatalf("restart proof = retry %t, %v, want reuse with no retry", retry, err)
		}
		if ran, err := restarted.proof.ProveHeld(ctx); err != nil || ran {
			t.Fatalf("held proof after restart = ran %t, %v, want nothing held", ran, err)
		}
		if reviewer.claudeLaunches != 1 {
			t.Fatalf("Claude review proof launches = %d, want 1 across both starts", reviewer.claudeLaunches)
		}
		if after, _ := restarted.cordonedRecordFor(t, domain.StageNameReview); after.Generation != record.Generation {
			t.Fatalf("Claude review row after restart = generation %d, want %d unchanged", after.Generation, record.Generation)
		}
		for _, f := range []*cordonProofFixture{first, restarted} {
			if logs := f.logs.String(); strings.Contains(logs, "fell short") || strings.Contains(logs, "held") {
				t.Fatalf("a passing review proof logged a shortfall or hold:\n%s", logs)
			}
		}
	})
}
