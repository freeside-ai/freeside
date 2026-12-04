package fake

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

const DefaultReviewConfigurationDigest domain.Digest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

var ErrResultHeadMismatch = errors.New("fake: review result head does not match the requested head")

type ReviewScript struct {
	PendingInspects int               `json:"pending_inspects"`
	PendingPolls    int               `json:"pending_polls"`
	Outcome         Outcome           `json:"outcome"`
	Result          exec.ReviewResult `json:"result"`
}

type reviewSession struct {
	script   ReviewScript
	inspects int
	polls    int
	lost     bool
	finished bool
}

type ReviewSource struct {
	mu              sync.Mutex
	dir             string
	scripts         map[domain.InvocationID]ReviewScript
	sessions        map[domain.InvocationID]*reviewSession
	committed       map[domain.InvocationID]exec.ReviewResult
	failed          map[domain.InvocationID]bool
	rejected        map[domain.InvocationID]bool
	intents         map[domain.InvocationID]exec.ReviewRequest
	recoveredAborts map[domain.InvocationID]int
}

func NewReviewSource() *ReviewSource {
	return &ReviewSource{
		scripts:   make(map[domain.InvocationID]ReviewScript),
		sessions:  make(map[domain.InvocationID]*reviewSession),
		committed: make(map[domain.InvocationID]exec.ReviewResult),
		failed:    make(map[domain.InvocationID]bool),
		rejected:  make(map[domain.InvocationID]bool),
		intents:   make(map[domain.InvocationID]exec.ReviewRequest),
	}
}

func NewReviewSourceAt(dir string) (*ReviewSource, error) {
	st, err := loadReviewState(dir)
	if err != nil {
		return nil, err
	}
	s := &ReviewSource{
		dir:       dir,
		scripts:   st.Scripts,
		sessions:  make(map[domain.InvocationID]*reviewSession),
		committed: st.Committed,
		failed:    st.Failed,
		rejected:  st.Rejected,
		intents:   st.Intents,
	}
	for id := range s.intents {
		script := s.scripts[id]
		s.sessions[id] = &reviewSession{
			script:   script,
			lost:     !s.failed[id],
			finished: s.failed[id],
		}
	}
	return s, nil
}

func (s *ReviewSource) persistLocked() error {
	if s.dir == "" {
		return nil
	}
	return atomicWrite(s.dir, reviewStateFile, reviewState{
		Scripts:   s.scripts,
		Committed: s.committed,
		Failed:    s.failed,
		Rejected:  s.rejected,
		Intents:   s.intents,
	})
}

func (s *ReviewSource) mustPersistLocked(op string, id domain.InvocationID) {
	if err := s.persistLocked(); err != nil {
		panic(fmt.Errorf("fake review source %s %s: %w", op, id, err))
	}
}

func (s *ReviewSource) Script(id domain.InvocationID, sc ReviewScript) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc.Result = cloneReviewResult(sc.Result)
	s.scripts[id] = sc
	s.mustPersistLocked("script", id)
}

func (s *ReviewSource) RequestReview(_ context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := req.Validate(); err != nil {
		return fmt.Errorf("fake review source request %s: %w", id, err)
	}
	if _, ok := s.sessions[id]; ok {
		return fmt.Errorf("fake review source request %s: %w", id, exec.ErrDuplicateStart)
	}
	if _, ok := s.committed[id]; ok {
		return fmt.Errorf("fake review source request %s: %w", id, exec.ErrDuplicateStart)
	}
	if _, ok := s.intents[id]; ok {
		return fmt.Errorf("fake review source request %s: %w", id, exec.ErrDuplicateStart)
	}
	script, ok := s.scripts[id]
	if !ok {
		return fmt.Errorf("fake review source request %s: %w", id, ErrUnscripted)
	}
	s.sessions[id] = &reviewSession{
		script:   script,
		inspects: script.PendingInspects,
		polls:    script.PendingPolls,
	}
	s.intents[id] = cloneReviewRequest(req)
	s.mustPersistLocked("request", id)
	return nil
}

func (s *ReviewSource) Inspect(_ context.Context, id domain.InvocationID) (exec.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return "", fmt.Errorf("fake review source inspect %s: %w", id, exec.ErrUnknownInvocation)
	}
	switch {
	case sess.lost:
		return exec.StatusGone, nil
	case sess.finished:
		return finishedReviewStatus(sess.script.Outcome), nil
	case sess.inspects > 0:
		sess.inspects--
		return exec.StatusRunning, nil
	}

	switch sess.script.Outcome {
	case OutcomeComplete:
		sess.finished = true
		return exec.StatusCompleted, nil
	case OutcomeFail:
		sess.finished = true
		s.failed[id] = true
		s.mustPersistLocked("record failed review", id)
		return exec.StatusFailed, nil
	case OutcomeCrashBeforeResult:
		sess.lost = true
		return exec.StatusGone, nil
	case OutcomeCrashAfterResult:
		sess.lost = true
		s.commit(id, sess.script.Result)
		s.mustPersistLocked("inspect", id)
		return exec.StatusGone, nil
	case OutcomeBlocked, OutcomeCancel:
		return "", fmt.Errorf("fake review source inspect %s: outcome %q is not a review outcome", id, sess.script.Outcome)
	}
	return "", fmt.Errorf("fake review source inspect %s: unknown outcome %q", id, sess.script.Outcome)
}

func (s *ReviewSource) Poll(_ context.Context, id domain.InvocationID) (exec.ReviewResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrUnknownInvocation)
	}
	if r, ok := s.committed[id]; ok {
		return cloneReviewResult(r), nil
	}
	if sess.lost {
		return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrNoResult)
	}
	switch sess.script.Outcome {
	case OutcomeComplete:
		if sess.polls > 0 {
			sess.polls--
			return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrResultNotReady)
		}
		r := s.commit(id, sess.script.Result)
		s.mustPersistLocked("poll", id)
		return r, nil
	case OutcomeFail:
		if sess.finished {
			return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrNoResult)
		}
		return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrResultNotReady)
	case OutcomeCrashBeforeResult, OutcomeCrashAfterResult:
		return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: %w", id, exec.ErrResultNotReady)
	case OutcomeBlocked, OutcomeCancel:
		return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: outcome %q is not a review outcome", id, sess.script.Outcome)
	}
	return exec.ReviewResult{}, fmt.Errorf("fake review source poll %s: unknown outcome %q", id, sess.script.Outcome)
}

func (s *ReviewSource) commit(id domain.InvocationID, r exec.ReviewResult) exec.ReviewResult {
	r.InvocationID = id
	intent := s.intents[id]
	if r.BaseSHA == "" {
		r.BaseSHA = intent.BaseSHA
	}
	if r.Admission.InvocationID == "" {
		r.Admission = intent.Admission
	}
	if r.ConfigurationDigest == "" {
		r.ConfigurationDigest = DefaultReviewConfigurationDigest
	}
	if r.InstructionDigest == "" {
		r.InstructionDigest = intent.Instructions.ResultDigest
	}
	if r.CompletedAt.IsZero() {
		r.CompletedAt = intent.RequestedAt
	}
	if r.CompletionEvidence == "" {
		r.CompletionEvidence = domain.Digest(contentaddr.Sum(
			[]byte("fake-review-completion")))
	}
	s.committed[id] = cloneReviewResult(r)
	return cloneReviewResult(r)
}

func (s *ReviewSource) Verify(
	_ context.Context, id domain.InvocationID, expectedBase, expectedHead string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return fmt.Errorf("fake review source verify %s: %w", id, exec.ErrUnknownInvocation)
	}
	r, ok := s.committed[id]
	if !ok {
		if sess.lost || (sess.script.Outcome == OutcomeFail && sess.finished) {
			return fmt.Errorf("fake review source verify %s: %w", id, exec.ErrNoResult)
		}
		return fmt.Errorf("fake review source verify %s: %w", id, exec.ErrResultNotReady)
	}
	if intent := s.intents[id]; r.HeadSHA != intent.HeadSHA {
		return fmt.Errorf("fake review source verify %s: result head %q, requested %q: %w",
			id, r.HeadSHA, intent.HeadSHA, ErrResultHeadMismatch)
	}
	if intent := s.intents[id]; r.BaseSHA != intent.BaseSHA {
		return fmt.Errorf("fake review source verify %s: result base %q, requested %q: %w",
			id, r.BaseSHA, intent.BaseSHA, ErrResultHeadMismatch)
	}
	if intent := s.intents[id]; r.InstructionDigest != intent.Instructions.ResultDigest {
		return fmt.Errorf("fake review source verify %s: result instructions %q, requested %q: %w",
			id, r.InstructionDigest, intent.Instructions.ResultDigest, ErrResultHeadMismatch)
	}
	if r.BaseSHA != expectedBase {
		return fmt.Errorf("fake review source verify %s: result base %q, expected %q: %w",
			id, r.BaseSHA, expectedBase, exec.ErrStaleHead)
	}
	if r.HeadSHA != expectedHead {
		return fmt.Errorf("fake review source verify %s: result head %q, expected %q: %w",
			id, r.HeadSHA, expectedHead, exec.ErrStaleHead)
	}
	return nil
}

func (s *ReviewSource) VerifyRequestAuthority(
	_ context.Context, id domain.InvocationID, expected domain.Digest,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	request, ok := s.intents[id]
	if !ok {
		return fmt.Errorf("fake review source verify request %s: %w", id, exec.ErrUnknownInvocation)
	}
	if s.rejected[id] {
		return fmt.Errorf("fake review source verify %s request authority: %w", id, domain.ErrParentKeyMismatch)
	}
	authority, err := request.AuthorityDigest()
	if err != nil || authority != expected {
		delete(s.sessions, id)
		delete(s.committed, id)
		delete(s.failed, id)
		s.rejected[id] = true
		s.mustPersistLocked("reject request authority", id)
		return fmt.Errorf("fake review source verify %s request authority: %w",
			id, errors.Join(err, domain.ErrParentKeyMismatch))
	}
	return nil
}

func (s *ReviewSource) AbortRecoveredReview(_ context.Context, id domain.InvocationID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.intents[id]; !ok {
		return fmt.Errorf("fake review source abort recovered %s: %w", id, exec.ErrUnknownInvocation)
	}
	if s.recoveredAborts == nil {
		s.recoveredAborts = make(map[domain.InvocationID]int)
	}
	s.recoveredAborts[id]++
	return nil
}

func (s *ReviewSource) RecoveredAborts(id domain.InvocationID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recoveredAborts[id]
}

func finishedReviewStatus(o Outcome) exec.Status {
	if o == OutcomeFail {
		return exec.StatusFailed
	}
	return exec.StatusCompleted
}
