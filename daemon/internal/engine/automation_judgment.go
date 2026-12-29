package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var (
	ErrJudgmentHeld    = errors.New("automation judgment needs attention")
	ErrJudgmentPending = errors.New("automation judgment pending")
)

const (
	JudgmentWindow = 15 * time.Minute
	reviewPurpose  = "automation_review"
)

type AutomationJudgments struct {
	Store    *store.Store
	Now      func() time.Time
	Agents   AgentSelection
	Client   *inference.Client
	Reviewer *AutomationReviewer
}

type JudgmentFacts struct {
	Scope      domain.AutomationScope
	PR         int
	Repository string
	BaseRef    string
	Base       string
	Head       string
	Merge      string
	Policy     string
	Evidence   map[string]string
	Choices    map[string]string
	Review     *VerifiedCandidate
}

type ReadJudgmentFacts func(context.Context) (JudgmentFacts, error)

type JudgmentResult struct {
	Attempt store.JudgmentAttempt
	Advice  domain.AutomationAdvice
	Answer  *inference.AutomationAnswer
}

type judgment struct {
	*AutomationJudgments
	read     ReadJudgmentFacts
	input    JudgmentFacts
	attempt  store.JudgmentAttempt
	deadline time.Time
	question inference.AutomationQuestion
}

func (j *judgment) check(ctx context.Context, tx *store.ReadTx) error {
	if err := tx.RequireNewWorkOpen(ctx); err != nil {
		return err
	}
	if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
		return err
	}
	f := j.input
	policy := domain.Digest(contentaddr.Sum([]byte(f.Policy)))
	o, guidance, err := tx.JudgmentOccurrence(ctx, j.attempt.Occurrence, policy)
	if err != nil {
		return err
	}
	project, err := tx.GetProject(ctx, o.Event.Scope.Project)
	if err != nil {
		return err
	}
	if o.Event.Scope != f.Scope || o.Event.PR != f.PR || project.Repo != f.Repository || project.RepositoryID != f.Scope.RepositoryID ||
		!pathfold.ValidSHA1Hex(f.Head) || !pathfold.ValidSHA1Hex(f.Base) || f.Policy == "" {
		return domain.ErrAutomationDenied
	}
	if o.Landing != nil {
		history, err := tx.LandingTransitions(ctx, j.attempt.Occurrence)
		if err != nil {
			return err
		}
		head := o.Event.Approval.Head
		if len(history) > 0 {
			head = history[len(history)-1].Head
		}
		if head != f.Head || o.Landing.BaseRef != f.BaseRef || f.Merge != "" {
			return domain.ErrAutomationDenied
		}
	} else if m := o.Event.Merge; m.MergeCommitSHA != f.Merge || f.Base != f.Merge || m.HeadSHA != f.Head || m.BaseRef != f.BaseRef || m.Repo != f.Repository || f.Review != nil {
		return domain.ErrAutomationDenied
	}
	if f.Review != nil && j.Reviewer != nil {
		if err := j.checkRecipe(ctx, tx); err != nil {
			return err
		}
	}
	j.question.Guidance = guidance
	return nil
}

func (j *judgment) digest(f JudgmentFacts) (domain.Digest, error) {
	var instructions domain.Digest
	if f.Review != nil && j.Reviewer != nil {
		if err := j.Reviewer.Host.validate(); err != nil {
			return "", err
		}
		instructions = j.Reviewer.Host.Digest
	}
	return domain.AutomationDigest(struct {
		Version      string
		Occurrence   domain.Digest
		Purpose      string
		Lineup       domain.Digest
		Instructions domain.Digest
		Input        JudgmentFacts
	}{"automation_judgment_v1", j.attempt.Occurrence, j.attempt.Purpose, j.Agents.LineupRevision, instructions, f})
}

func (j *judgment) fresh(ctx context.Context) error {
	f, err := j.read(ctx)
	if err != nil {
		return err
	}
	id, err := j.digest(f)
	if err != nil || id != j.attempt.Facts {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (j *judgment) hold(ctx context.Context, tx *store.InternalTx) error {
	action := domain.ReportHandBack
	if j.input.Scope.Role == domain.MergeCleanup {
		action = domain.EditTracker
	}
	return tx.RaiseAutomationHold(ctx, domain.AutomationHold{
		Scope: j.input.Scope, PR: j.input.PR, Action: action, JudgmentOnly: true, Evidence: j.attempt.Facts,
		NextStep: "Check the " + j.attempt.Purpose + " evidence and reconcile the call before continuing.",
	})
}

func (s *AutomationJudgments) begin(ctx context.Context, id domain.Digest, read ReadJudgmentFacts, review bool) (*judgment, *domain.AutomationAdvice, error) {
	f, err := read(ctx)
	if err != nil {
		return nil, nil, err
	}
	if f.Review != nil {
		candidate := *f.Review
		candidate.Verification.ArtifactDigests = slices.Clone(candidate.Verification.ArtifactDigests)
		f.Review = &candidate
	}
	if (f.Review != nil) != review {
		return nil, nil, domain.ErrAutomationDenied
	}
	purpose := inference.IntegrationSiteID
	if review {
		purpose = reviewPurpose
	} else if f.Scope.Role == domain.MergeCleanup {
		purpose = inference.CleanupSiteID
	}
	j := &judgment{AutomationJudgments: s, input: f, read: read, attempt: store.JudgmentAttempt{Occurrence: id, Purpose: purpose}}
	j.attempt.Facts, err = j.digest(f)
	if err != nil {
		return nil, nil, err
	}
	evidence := maps.Clone(f.Evidence)
	if evidence == nil {
		evidence = map[string]string{}
	}
	evidence["candidate"] = fmt.Sprintf("%s PR %d base %s %s head %s merge %s", f.Repository, f.PR, f.BaseRef, f.Base, f.Head, f.Merge)
	j.question = inference.AutomationQuestion{Facts: j.attempt.Facts, Policy: f.Policy, Evidence: evidence, Choices: maps.Clone(f.Choices)}
	var saved *domain.AutomationAdvice
	var stop error
	err = s.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := j.check(ctx, &tx.ReadTx); err != nil {
			if errors.Is(err, domain.ErrAutomationDenied) {
				o, lookup := tx.AutomationOccurrence(ctx, id)
				if lookup == nil && o.Event.Scope == f.Scope && o.Event.PR == f.PR {
					stop = errors.Join(ErrJudgmentHeld, err)
					return j.hold(ctx, tx)
				}
			}
			return err
		}
		attempts, err := tx.JudgmentAttempts(ctx, id)
		if err != nil {
			return err
		}
		now := s.Now().UTC()
		var first time.Time
		for _, a := range attempts {
			if !a.Completed && (a.Facts != j.attempt.Facts || a.Purpose != purpose) {
				stop = ErrJudgmentHeld
				return j.hold(ctx, tx)
			}
			if a.Purpose != purpose || a.Facts != j.attempt.Facts {
				continue
			}
			if first.IsZero() {
				first = a.Reserved
			}
			j.attempt = a
		}
		if first.IsZero() {
			first = now
		}
		j.deadline = first.Add(JudgmentWindow)
		a := &j.attempt
		if a.Number > 0 {
			if !a.Completed {
				if review && a.ReviewAuthority != "" {
					return nil
				}
				if now.Before(a.Reserved.Add(2 * time.Minute)) {
					stop = ErrJudgmentPending
					return nil
				}
				stop = ErrJudgmentHeld
				unknown := domain.AutomationAdvice{CallID: a.ID, Occurrence: id, Facts: a.Facts, Judgment: "interrupted"}
				var tokens *int64
				if s.Client != nil && a.Ledger != "" {
					tokens = s.Client.AutomationUsage(a.Ledger, id)
				}
				if tokens != nil {
					unknown.Usage = *tokens
				}
				if err := tx.CompleteJudgment(ctx, unknown, tokens != nil); err != nil {
					return err
				}
				return j.hold(ctx, tx)
			}
			advice, err := tx.JudgmentAdvice(ctx, a.ID)
			if err != nil {
				return err
			}
			if advice.Facts != a.Facts || advice.Occurrence != id {
				return domain.ErrAutomationDenied
			}
			if a.LateUsage != nil {
				advice.Usage = *a.LateUsage
			}
			if !a.Measured && a.Ledger != "" && s.Client != nil {
				if late := s.Client.AutomationUsage(a.Ledger, id); late != nil {
					if err := tx.RecordLateJudgmentUsage(ctx, a.ID, a.Ledger, *late); err != nil {
						return err
					}
					advice.Usage = *late
					a.LateUsage = late
					a.Measured = true
				}
			}
			if advice.WaitUntil == nil || now.Before(*advice.WaitUntil) {
				saved = &advice
				if advice.WaitUntil != nil {
					stop = ErrJudgmentPending
				} else if advice.Judgment != "" {
					stop = ErrJudgmentHeld
				}
				return nil
			}
		}
		limitReached := len(attempts) >= 12
		if review {
			o, err := tx.AutomationOccurrence(ctx, id)
			if err != nil {
				return err
			}
			if o.Landing != nil && o.Landing.Binding != nil {
				unit, err := tx.GetWorkUnitDeclaration(ctx, o.Landing.Binding.UnitID)
				if err != nil {
					return err
				}
				policy, err := tx.ReviewConvergencePolicy(ctx, unit.RunID)
				if err != nil {
					return err
				}
				rounds := 0
				for _, attempt := range attempts {
					if attempt.Purpose == reviewPurpose {
						rounds++
					}
				}
				limitReached = limitReached || rounds >= policy.HardRoundLimit
			}
		}
		if a.Number >= 3 || limitReached || !now.Before(j.deadline) {
			stop = ErrJudgmentHeld
			return j.hold(ctx, tx)
		}
		a.Number++
		a.Reserved = now
		a.Completed = false
		a.Measured = false
		a.LateUsage = nil
		a.Ledger = ""
		a.Reviewer, a.ReviewAuthority = "", ""
		a.ID = domain.InvocationID(fmt.Sprintf("aj-%s-%d", contentaddr.Hex(string(a.Facts))[:40], a.Number))
		return tx.ReserveJudgment(ctx, *a)
	})
	return j, saved, errors.Join(err, stop)
}

func (j *judgment) save(ctx context.Context, advice domain.AutomationAdvice, tokens *int64) (JudgmentResult, error) {
	a := j.attempt
	advice.Occurrence, advice.Facts, advice.CallID = a.Occurrence, a.Facts, a.ID
	if tokens != nil {
		advice.Usage = *tokens
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	stale := j.fresh(ctx)
	if stale == nil && j.input.Review == nil && !j.Now().Before(j.deadline) {
		stale = ErrJudgmentHeld
	}
	err := j.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if stale == nil {
			stale = j.check(ctx, &tx.ReadTx)
		}
		if stale != nil {
			advice.Proposal, advice.WaitUntil, advice.Judgment = "", nil, "superseded"
		}
		if err := tx.CompleteJudgment(ctx, advice, tokens != nil); err != nil {
			return err
		}
		if advice.Judgment != "" {
			return j.hold(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return JudgmentResult{}, err
	}
	a.Completed, a.Measured = true, tokens != nil
	out := JudgmentResult{Attempt: a, Advice: advice}
	if advice.Judgment != "" {
		return out, errors.Join(ErrJudgmentHeld, stale)
	}
	if advice.WaitUntil != nil {
		return out, ErrJudgmentPending
	}
	return out, nil
}

func (j *judgment) refuse(ctx context.Context, cause error, tokens *int64) (JudgmentResult, error) {
	advice := domain.AutomationAdvice{Judgment: "unavailable"}
	var quota *QuotaWindowExhaustedError
	if j.attempt.Number < 3 && errors.As(cause, &quota) && quota.Hold.ResetsAt != nil && quota.Hold.ResetsAt.Before(j.deadline) {
		advice = domain.AutomationAdvice{WaitUntil: utcPtr(quota.Hold.ResetsAt)}
	}
	out, err := j.save(ctx, advice, tokens)
	return out, errors.Join(err, cause)
}

func (j *judgment) launch(ctx context.Context, admission domain.WardlessAdmission, pool domain.UsagePoolID, ledger string) error {
	if !j.Now().Before(j.deadline) || !j.Now().Before(j.attempt.Reserved.Add(2*time.Minute)) {
		return ErrJudgmentHeld
	}
	if err := j.fresh(ctx); err != nil {
		return err
	}
	return j.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := j.check(ctx, &tx.ReadTx); err != nil {
			return err
		}
		agent, err := AdvisorRoute(ctx, &tx.ReadTx, j.Agents.Tree, j.Now())
		if err != nil {
			return err
		}
		if agent.Identity.EffectiveUsagePool() != pool || agent.Enrollment.ID != admission.EnrollmentID || agent.Generation.Ordinal != admission.EnrollmentGeneration ||
			admission.LineupRevision != j.Agents.LineupRevision || admission.Role != domain.RoleAutomationAdvisor {
			return domain.ErrAutomationDenied
		}
		j.attempt.Ledger = ledger
		return tx.BindJudgmentCall(ctx, j.attempt.ID, ledger)
	})
}

func (s *AutomationJudgments) Propose(ctx context.Context, id domain.Digest, read ReadJudgmentFacts) (JudgmentResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	j, saved, err := s.begin(ctx, id, read, false)
	if saved != nil {
		out := JudgmentResult{Attempt: j.attempt, Advice: *saved}
		if err != nil {
			return out, err
		}
		answer, err := j.question.Answer(j.attempt.Purpose, []byte(saved.Proposal))
		if err != nil {
			return JudgmentResult{}, err
		}
		out.Answer = &answer
		return out, nil
	}
	if err != nil {
		return JudgmentResult{}, err
	}
	ctx, stop := context.WithTimeout(ctx, j.deadline.Sub(s.Now()))
	defer stop()
	if s.Client == nil {
		return j.refuse(ctx, inference.ErrUnavailable, nil)
	}
	if err := s.Store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := AdvisorRoute(ctx, tx, s.Agents.Tree, s.Now())
		return err
	}); err != nil {
		return j.refuse(ctx, err, nil)
	}
	j.question.RecordLateUsage = func(ctx context.Context, ledger string, tokens int64) error {
		return s.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordLateJudgmentUsage(ctx, j.attempt.ID, ledger, tokens)
		})
	}
	result, err := s.Client.AskAutomation(ctx, j.attempt.Purpose, j.input.Scope, id, j.question, j.launch)
	if err != nil || result.Fallback {
		return j.refuse(ctx, errors.Join(err, inference.ErrUnavailable), result.OutputTokens)
	}
	answer, err := j.question.Answer(j.attempt.Purpose, result.Output)
	if err != nil {
		return j.refuse(ctx, err, result.OutputTokens)
	}
	canonical, err := json.Marshal(answer)
	if err != nil {
		return j.refuse(ctx, err, result.OutputTokens)
	}
	advice := domain.AutomationAdvice{Proposal: string(canonical)}
	if answer.Kind == "judgment" {
		advice.Proposal, advice.Judgment = "", string(canonical)
	}
	out, err := j.save(ctx, advice, result.OutputTokens)
	if err == nil {
		out.Answer = &answer
	}
	return out, err
}
