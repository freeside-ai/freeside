package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	ScenarioLiveWriterScript = `{"type":"assistant","message":{"content":[{"type":"text","text":"I'll read the README before I describe the repository."}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_scenario_read","name":"Read","input":{"file_path":"README.md"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_scenario_read","content":"# Scenario repository\n"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"The README has only a title. I'm waiting for a message from the operator before I finish."}]}}
`
	ScenarioLiveWriterAcknowledgment = `{"type":"assistant","message":{"content":[{"type":"text","text":"Thanks for the message. I'll finish the README now."}]}}
`

	scenarioLiveWriterAcknowledgmentGrace = 10 * time.Second
)

type scenarioLiveWriter struct {
	tails *reviewLiveTranscripts

	delivery sync.Mutex

	mu   sync.Mutex
	runs map[domain.InvocationID]*scenarioLiveRun
}

type scenarioLiveRun struct {
	transcript []byte
	served     int
	steeredAt  *time.Time
	ended      bool
}

func (r *scenarioLiveRun) finishing(now time.Time) bool {
	if r.steeredAt == nil {
		return false
	}
	return r.served == len(r.transcript) || now.Sub(*r.steeredAt) >= scenarioLiveWriterAcknowledgmentGrace
}

func newScenarioLiveWriter(logger *slog.Logger) *scenarioLiveWriter {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &scenarioLiveWriter{
		tails: newReviewLiveTranscripts(logger),
		runs:  map[domain.InvocationID]*scenarioLiveRun{},
	}
}

func (w *scenarioLiveWriter) begin(id domain.InvocationID) {
	w.mu.Lock()
	w.runs[id] = &scenarioLiveRun{transcript: []byte(ScenarioLiveWriterScript)}
	w.mu.Unlock()
	w.tails.Track(id, w)
}

func (w *scenarioLiveWriter) began(id domain.InvocationID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, begun := w.runs[id]
	return begun
}

func (w *scenarioLiveWriter) waiting(id domain.InvocationID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	run := w.runs[id]
	return !run.ended && !run.finishing(time.Now())
}

func (w *scenarioLiveWriter) end(id domain.InvocationID) {
	w.mu.Lock()
	w.runs[id].ended = true
	w.mu.Unlock()
	w.tails.End(id)
}

func (w *scenarioLiveWriter) ReadLiveReviewTranscript(
	_ context.Context, id domain.InvocationID, offset int64, maxBytes int,
) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	run := w.runs[id]
	end := min(len(run.transcript), int(offset)+maxBytes)
	run.served = max(run.served, end)
	return append([]byte(nil), run.transcript[offset:end]...), nil
}

func (w *scenarioLiveWriter) SendMessage(
	_ context.Context, id domain.InvocationID, _ int64, _, _ string,
) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	run, begun := w.runs[id]
	switch {
	case !begun:
		return fmt.Errorf("scenario live writer message %s: %w", id, exec.ErrUnknownInvocation)
	case run.ended:
		return fmt.Errorf("scenario live writer message %s: %w", id, stage.ErrCordonRunEnded)
	}
	run.transcript = append(run.transcript, ScenarioLiveWriterAcknowledgment...)
	if run.steeredAt == nil {
		run.steeredAt = new(time.Now())
	}
	return nil
}

type scenarioCheckPort struct {
	home string
}

func (p scenarioCheckPort) Check(ctx context.Context, check engine.CordonedCheck) (engine.CordonedCheckEnd, error) {
	room := verify.ProcRoom{Home: p.home}
	result, err := room.Run(ctx, check.Workspace, check.Argv)
	if err != nil {
		return engine.CordonedCheckEnd{}, err
	}
	return engine.CordonedCheckEnd{
		EndedBy: stage.CordonEndedByExited, ExitCode: result.ExitCode,
		Output: result.Output, Truncated: result.Truncated,
	}, nil
}

func (scenarioCheckPort) RecoverCheck(context.Context, string) (engine.CordonedCheckEnd, error) {
	return engine.CordonedCheckEnd{}, stage.ErrCordonNoRun
}

func (scenarioCheckPort) ReleaseFinished(context.Context, []string) {}
