package fake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

var (
	_ exec.StageDriver  = (*StageDriver)(nil)
	_ exec.ReviewSource = (*ReviewSource)(nil)
)

var ErrUnscripted = errors.New("fake: no script registered for invocation id")

type Outcome string

const (
	OutcomeComplete          Outcome = "complete"
	OutcomeFail              Outcome = "fail"
	OutcomeCancel            Outcome = "cancel"
	OutcomeBlocked           Outcome = "blocked"
	OutcomeCrashBeforeResult Outcome = "crash_before_result"
	OutcomeCrashAfterResult  Outcome = "crash_after_result"
)

var AllOutcomes = []Outcome{
	OutcomeComplete,
	OutcomeFail,
	OutcomeCancel,
	OutcomeBlocked,
	OutcomeCrashBeforeResult,
	OutcomeCrashAfterResult,
}

func (o Outcome) valid() bool {
	switch o {
	case OutcomeComplete, OutcomeFail, OutcomeCancel, OutcomeBlocked, OutcomeCrashBeforeResult, OutcomeCrashAfterResult:
		return true
	default:
		return false
	}
}

type StageScript struct {
	PendingInspects int              `json:"pending_inspects"`
	RunningInspects int              `json:"running_inspects"`
	Outcome         Outcome          `json:"outcome"`
	Result          exec.StageResult `json:"result"`
	Transcript      []byte           `json:"transcript,omitempty"`
}

type stageSession struct {
	script   StageScript
	pending  int
	running  int
	lost     bool
	finished bool
}

type StageDriver struct {
	mu        sync.Mutex
	dir       string
	scripts   map[domain.InvocationID]StageScript
	sessions  map[domain.InvocationID]*stageSession
	committed map[domain.InvocationID]exec.StageResult
	intents   map[domain.InvocationID]exec.StartSpec
}

func (*StageDriver) SimulatesWard() {}

func NewStageDriver() *StageDriver {
	return &StageDriver{
		scripts:   make(map[domain.InvocationID]StageScript),
		sessions:  make(map[domain.InvocationID]*stageSession),
		committed: make(map[domain.InvocationID]exec.StageResult),
		intents:   make(map[domain.InvocationID]exec.StartSpec),
	}
}

func NewStageDriverAt(dir string) (*StageDriver, error) {
	st, err := loadStageState(dir)
	if err != nil {
		return nil, err
	}
	d := &StageDriver{
		dir:       dir,
		scripts:   st.Scripts,
		sessions:  make(map[domain.InvocationID]*stageSession),
		committed: st.Committed,
		intents:   st.Intents,
	}
	for id := range d.intents {
		d.sessions[id] = &stageSession{script: d.scripts[id], lost: true}
	}
	return d, nil
}

func (d *StageDriver) persistLocked() error {
	if d.dir == "" {
		return nil
	}
	return atomicWrite(d.dir, stageStateFile, stageState{
		Scripts:   d.scripts,
		Committed: d.committed,
		Intents:   d.intents,
	})
}

func (d *StageDriver) mustPersistLocked(op string, id domain.InvocationID) {
	if err := d.persistLocked(); err != nil {
		panic(fmt.Errorf("fake stage driver %s %s: %w", op, id, err))
	}
}

func (d *StageDriver) Script(id domain.InvocationID, s StageScript) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s.Result = cloneStageResult(s.Result)
	d.scripts[id] = s
	d.mustPersistLocked("script", id)
}

func (d *StageDriver) Start(_ context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.sessions[id]; ok {
		return fmt.Errorf("fake stage driver start %s: %w", id, exec.ErrDuplicateStart)
	}
	if _, ok := d.committed[id]; ok {
		return fmt.Errorf("fake stage driver start %s: %w", id, exec.ErrDuplicateStart)
	}
	script, ok := d.scripts[id]
	if !ok {
		return fmt.Errorf("fake stage driver start %s: %w", id, ErrUnscripted)
	}
	d.sessions[id] = &stageSession{
		script:  script,
		pending: script.PendingInspects,
		running: script.RunningInspects,
	}
	d.intents[id] = spec
	d.mustPersistLocked("start", id)
	return nil
}

func (d *StageDriver) StartSpec(id domain.InvocationID) (exec.StartSpec, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	spec, ok := d.intents[id]
	return spec, ok
}

func (d *StageDriver) Inspect(_ context.Context, id domain.InvocationID) (exec.Inspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[id]
	if !ok {
		return exec.Inspection{}, fmt.Errorf("fake stage driver inspect %s: %w", id, exec.ErrUnknownInvocation)
	}
	switch {
	case s.lost:
		return exec.Inspection{Status: exec.StatusGone}, nil
	case s.finished:
		return exec.Inspection{Status: d.committed[id].Status}, nil
	case s.pending > 0:
		s.pending--
		return exec.Inspection{Status: exec.StatusPending}, nil
	case s.running > 0:
		s.running--
		return exec.Inspection{Status: exec.StatusRunning, Live: true}, nil
	}

	var status exec.Status
	switch s.script.Outcome {
	case OutcomeComplete:
		s.finished = true
		d.commit(id, s.script.Result, exec.StatusCompleted)
		status = exec.StatusCompleted
	case OutcomeFail:
		s.finished = true
		d.commit(id, s.script.Result, exec.StatusFailed)
		status = exec.StatusFailed
	case OutcomeCancel:
		s.finished = true
		d.commit(id, s.script.Result, exec.StatusCanceled)
		status = exec.StatusCanceled
	case OutcomeBlocked:
		s.finished = true
		d.commit(id, s.script.Result, exec.StatusBlocked)
		status = exec.StatusBlocked
	case OutcomeCrashBeforeResult:
		s.lost = true
		return exec.Inspection{Status: exec.StatusGone}, nil
	case OutcomeCrashAfterResult:
		s.lost = true
		d.commit(id, s.script.Result, exec.StatusCompleted)
		status = exec.StatusGone
	}
	if !s.script.Outcome.valid() {
		return exec.Inspection{}, fmt.Errorf("fake stage driver inspect %s: unknown outcome %q", id, s.script.Outcome)
	}
	d.mustPersistLocked("inspect", id)
	return exec.Inspection{Status: status}, nil
}

func (d *StageDriver) commit(id domain.InvocationID, r exec.StageResult, status exec.Status) {
	r.InvocationID = id
	r.Status = status
	d.committed[id] = cloneStageResult(r)
}

func (d *StageDriver) Stream(_ context.Context, id domain.InvocationID) (io.ReadCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.sessions[id]; !ok {
		return nil, fmt.Errorf("fake stage driver stream %s: %w", id, exec.ErrUnknownInvocation)
	}
	return io.NopCloser(bytes.NewReader(d.scripts[id].Transcript)), nil
}

func (d *StageDriver) Cancel(_ context.Context, id domain.InvocationID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[id]
	if !ok {
		return fmt.Errorf("fake stage driver cancel %s: %w", id, exec.ErrUnknownInvocation)
	}
	if _, ok := d.committed[id]; ok || s.lost {
		return nil
	}
	s.finished = true
	d.commit(id, s.script.Result, exec.StatusCanceled)
	d.mustPersistLocked("cancel", id)
	return nil
}

func (d *StageDriver) Collect(_ context.Context, id domain.InvocationID) (exec.StageResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[id]
	if !ok {
		return exec.StageResult{}, fmt.Errorf("fake stage driver collect %s: %w", id, exec.ErrUnknownInvocation)
	}
	if r, ok := d.committed[id]; ok {
		return cloneStageResult(r), nil
	}
	if s.lost {
		return exec.StageResult{}, fmt.Errorf("fake stage driver collect %s: %w", id, exec.ErrNoResult)
	}
	return exec.StageResult{}, fmt.Errorf("fake stage driver collect %s: %w", id, exec.ErrResultNotReady)
}
