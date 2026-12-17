package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type BenchCheckPhase struct {
	BackendPrejobAndClaimSec float64 `json:"backend_prejob_and_claim_sec"`
	WorkspaceSeedCopySec     float64 `json:"workspace_seed_copy_sec"`
	SuperviseAndExecSec      float64 `json:"supervise_and_exec_sec"`
	BackendTotalSec          float64 `json:"backend_total_sec"`
}

const (
	BenchCacheWarm          = "warm"
	BenchCacheCold          = "cold"
	BenchCacheUncachedTests = "uncached-tests"
)

const coldCacheWrapper = `set -eu
mkdir -p "$TMPDIR/cold-gocache" "$TMPDIR/cold-lint-cache"
exec env GOCACHE="$TMPDIR/cold-gocache" GOLANGCI_LINT_CACHE="$TMPDIR/cold-lint-cache" "$@"`

const uncachedTestsWrapper = `set -eu
real_go=$(command -v go)
shim_dir="$TMPDIR/uncached-bin"
mkdir -p "$shim_dir"
cat >"$shim_dir/go" <<EOF
#!/bin/sh
if [ "\${1-}" = "test" ]; then
  shift
  compile_only=0
  for a in "\$@"; do
    case "\$a" in
      -c|-list|-list=*) compile_only=1 ;;
    esac
  done
  if [ "\$compile_only" -eq 0 ]; then
    exec '$real_go' test -count=1 "\$@"
  fi
  exec '$real_go' test "\$@"
fi
exec '$real_go' "\$@"
EOF
chmod 0700 "$shim_dir/go"
exec env PATH="${PATH%%:*}:$shim_dir:${PATH#*:}" "$@"`

type benchLauncherObserver struct {
	*cordon.Backend
	cacheMode string
	mu        sync.Mutex
	phases    map[string]BenchCheckPhase
}

type timingSeeder struct {
	inner cordon.Seeder
	start time.Time
	end   time.Time
}

func (s *timingSeeder) FetchBaseWorktree(ctx context.Context, repo, baseRef, baseSHA, dir string) error {
	s.start = time.Now()
	err := s.inner.FetchBaseWorktree(ctx, repo, baseRef, baseSHA, dir)
	s.end = time.Now()
	return err
}

func wrapArgvForCacheMode(cacheMode string, argv []string) []string {
	switch cacheMode {
	case BenchCacheCold:
		return append([]string{"sh", "-c", coldCacheWrapper, "_"}, argv...)
	case BenchCacheUncachedTests:
		return append([]string{"sh", "-c", uncachedTestsWrapper, "_"}, argv...)
	default:
		return argv
	}
}

func (o *benchLauncherObserver) Check(ctx context.Context, req cordon.CheckRequest) (cordon.CheckResult, error) {
	t0 := time.Now()
	var ts *timingSeeder
	if req.Seeder != nil {
		ts = &timingSeeder{inner: req.Seeder}
		req.Seeder = ts
	}
	req.Argv = wrapArgvForCacheMode(o.cacheMode, req.Argv)
	res, err := o.Backend.Check(ctx, req)
	tEnd := time.Now()
	phase := BenchCheckPhase{
		BackendTotalSec: tEnd.Sub(t0).Seconds(),
	}
	if ts != nil && !ts.start.IsZero() && !ts.end.IsZero() {
		phase.BackendPrejobAndClaimSec = ts.start.Sub(t0).Seconds()
		phase.WorkspaceSeedCopySec = ts.end.Sub(ts.start).Seconds()
		phase.SuperviseAndExecSec = tEnd.Sub(ts.end).Seconds()
	}
	o.mu.Lock()
	o.phases[req.RunID] = phase
	o.mu.Unlock()
	return res, err
}

type BenchCordon struct {
	Backend     *cordon.Backend
	Port        engine.CordonedCheckPort
	RunsRoot    string
	FullProofMS float64
	observer    *benchLauncherObserver
}

func (b BenchCordon) Phases() map[string]BenchCheckPhase {
	if b.observer == nil {
		return nil
	}
	b.observer.mu.Lock()
	defer b.observer.mu.Unlock()
	return maps.Clone(b.observer.phases)
}

func ComposeBenchCordon(
	ctx context.Context, st *store.Store, cfg cordon.Config, cacheMode string, logger *slog.Logger,
) (BenchCordon, error) {
	switch cacheMode {
	case BenchCacheWarm, BenchCacheCold, BenchCacheUncachedTests:
	default:
		return BenchCordon{}, fmt.Errorf("invalid cache mode %q", cacheMode)
	}
	proofs := newCordonProofs(st, logger)
	start := time.Now()
	composed, err := ComposeCordonBackend(ctx, proofs, cfg, cordonhost.NoForgeSeeder{}, proveCordon)
	if err != nil {
		return BenchCordon{}, err
	}
	fullProofMS := float64(time.Since(start).Microseconds()) / 1000.0
	var latest domain.BackendConformance
	var found bool
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		latest, found, err = tx.LatestBackendConformance(ctx, domain.DaemonHostID, domain.BackendCordonedHostProcess)
		return err
	}); err != nil {
		return BenchCordon{}, fmt.Errorf("read cordon conformance: %w", err)
	}
	if !found || latest.Outcome != domain.ConformancePassed {
		return BenchCordon{}, fmt.Errorf("cordon full proof did not pass (found=%t outcome=%q)", found, latest.Outcome)
	}
	obs := &benchLauncherObserver{
		Backend:   composed.Backend,
		cacheMode: cacheMode,
		phases:    make(map[string]BenchCheckPhase),
	}
	gate := newCordonGate(obs, domain.DaemonHostID, proofs, cordonGateConfig{
		store:      st,
		unattended: true,
		scanRoot:   filepath.Join(filepath.Dir(cfg.RunsRoot), cordonScanDir),
		logger:     logger,
	})
	return BenchCordon{
		Backend:     composed.Backend,
		Port:        gate,
		RunsRoot:    cfg.RunsRoot,
		FullProofMS: fullProofMS,
		observer:    obs,
	}, nil
}
