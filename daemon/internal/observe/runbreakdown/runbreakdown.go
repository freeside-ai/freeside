package runbreakdown

import (
	"cmp"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type WorkKind string

const (
	WorkKindInvocation   WorkKind = "invocation"
	WorkKindVerification WorkKind = "verification"
)

var AllWorkKinds = []WorkKind{WorkKindInvocation, WorkKindVerification}

func (k WorkKind) valid() bool {
	switch k {
	case WorkKindInvocation, WorkKindVerification:
		return true
	default:
		return false
	}
}

type Input struct {
	AsOf             time.Time
	HoldHistorySince time.Time
	SkippedRunCount  int
	IncludeSegments  bool
	Runs             []RunInput
}

type RunInput struct {
	Run        domain.WorkHoursRun
	ProjectID  domain.ProjectID
	Items      []domain.AttentionItem
	Admissions []domain.InvocationAdmissionFacts
	Cost       *domain.CostSoFar
}

type Report struct {
	HoldHistorySince time.Time `json:"hold_history_since"`
	SkippedRunCount  int       `json:"skipped_run_count"`
	Runs             []Run     `json:"runs"`
	Summary          *Summary  `json:"summary"`
}

type Run struct {
	RunID                    domain.RunID       `json:"run_id"`
	TaskID                   domain.TaskID      `json:"task_id"`
	ProjectID                domain.ProjectID   `json:"project_id"`
	StartedAt                *time.Time         `json:"started_at"`
	EndedAt                  *time.Time         `json:"ended_at"`
	StartedBeforeHoldHistory bool               `json:"started_before_hold_history"`
	ElapsedSeconds           int64              `json:"elapsed_seconds"`
	AgentWorkingSeconds      int64              `json:"agent_working_seconds"`
	WaitingOnYouSeconds      int64              `json:"waiting_on_you_seconds"`
	HeldSeconds              int64              `json:"held_seconds"`
	OtherSeconds             int64              `json:"other_seconds"`
	HeldByReason             []HeldSeconds      `json:"held_by_reason"`
	AgentWorkingByWork       []WorkSplitSeconds `json:"agent_working_by_work"`
	BillableCost             *domain.CostSoFar  `json:"billable_cost"`
	Segments                 []Segment          `json:"segments"`
}

type HeldSeconds struct {
	Reason  domain.RunHoldReason `json:"reason"`
	Seconds int64                `json:"seconds"`
}

type WorkSplitSeconds struct {
	Kind    WorkKind         `json:"kind"`
	Role    *domain.RoleName `json:"role"`
	Seconds int64            `json:"seconds"`
}

type Segment struct {
	StartedAt    time.Time             `json:"started_at"`
	EndedAt      time.Time             `json:"ended_at"`
	Seconds      int64                 `json:"seconds"`
	Class        domain.RunTimeClass   `json:"class"`
	HoldReason   *domain.RunHoldReason `json:"hold_reason"`
	InvocationID *domain.InvocationID  `json:"invocation_id"`
	WorkKind     *WorkKind             `json:"work_kind"`
	Role         *domain.RoleName      `json:"role"`
}

type Summary struct {
	RunCount           int                 `json:"run_count"`
	Elapsed            PercentileSeconds   `json:"elapsed"`
	ByClass            []ClassSummary      `json:"by_class"`
	HeldByReason       []HoldReasonSummary `json:"held_by_reason"`
	AgentWorkingByWork []WorkSplitSummary  `json:"agent_working_by_work"`
}

type PercentileSeconds struct {
	P50Seconds   int64 `json:"p50_seconds"`
	P95Seconds   int64 `json:"p95_seconds"`
	TotalSeconds int64 `json:"total_seconds"`
}

type ClassSummary struct {
	Class domain.RunTimeClass `json:"class"`
	PercentileSeconds
}

type HoldReasonSummary struct {
	Reason domain.RunHoldReason `json:"reason"`
	PercentileSeconds
}

type WorkSplitSummary struct {
	Kind WorkKind         `json:"kind"`
	Role *domain.RoleName `json:"role"`
	PercentileSeconds
}

type workKey struct {
	kind WorkKind
	role domain.RoleName
}

type runDurations struct {
	elapsed      time.Duration
	agentWorking time.Duration
	waitingOnYou time.Duration
	held         time.Duration
	other        time.Duration
	heldByReason map[domain.RunHoldReason]time.Duration
	workByKey    map[workKey]time.Duration
}

func Compute(in Input) Report {
	asOf := in.AsOf.UTC()
	holdHistorySince := in.HoldHistorySince.UTC()
	runs := make([]Run, 0, len(in.Runs))
	for _, runInput := range in.Runs {
		projected, _ := computeRun(runInput, asOf, holdHistorySince, in.IncludeSegments)
		runs = append(runs, projected)
	}
	slices.SortFunc(runs, compareRunsNewestFirst)
	var summary *Summary
	if !in.IncludeSegments && len(runs) > 0 {
		s := summarize(runs)
		summary = &s
	}
	return Report{
		HoldHistorySince: holdHistorySince,
		SkippedRunCount:  in.SkippedRunCount,
		Runs:             runs,
		Summary:          summary,
	}
}

func computeRun(in RunInput, asOf, holdHistorySince time.Time, includeSegments bool) (Run, runDurations) {
	roleByInvocation := make(map[domain.InvocationID]domain.RoleName, len(in.Admissions))
	for _, admission := range in.Admissions {
		if admission.Role != nil && *admission.Role != "" {
			roleByInvocation[admission.InvocationID] = *admission.Role
		}
	}
	runItems := make([]domain.AttentionItem, 0, len(in.Items))
	for _, item := range in.Items {
		if item.Subject.RunID != nil && *item.Subject.RunID == in.Run.RunID {
			runItems = append(runItems, item)
		}
	}
	rawSegments := domain.RunTimeSegmentsOf(in.Run, runItems, asOf)
	durations := runDurations{
		heldByReason: make(map[domain.RunHoldReason]time.Duration),
		workByKey:    make(map[workKey]time.Duration),
	}
	var segments []Segment
	if includeSegments {
		segments = make([]Segment, 0, len(rawSegments))
	}
	for _, raw := range rawSegments {
		d := raw.EndedAt.Sub(raw.StartedAt)
		durations.elapsed += d
		var workKind *WorkKind
		var role *domain.RoleName
		switch raw.Class {
		case domain.RunTimeAgentWorking:
			durations.agentWorking += d
			if raw.Verification {
				kind := WorkKindVerification
				workKind = &kind
				durations.workByKey[workKey{kind: WorkKindVerification}] += d
			} else {
				kind := WorkKindInvocation
				workKind = &kind
				var r domain.RoleName
				if raw.InvocationID != nil {
					r = roleByInvocation[*raw.InvocationID]
				}
				if r != "" {
					role = new(r)
				}
				durations.workByKey[workKey{kind: WorkKindInvocation, role: r}] += d
			}
		case domain.RunTimeWaitingOnYou:
			durations.waitingOnYou += d
		case domain.RunTimeHeld:
			durations.held += d
			if raw.HoldReason != nil {
				durations.heldByReason[*raw.HoldReason] += d
			}
		case domain.RunTimeOther:
			durations.other += d
		}
		if includeSegments {
			var holdReason *domain.RunHoldReason
			if raw.HoldReason != nil {
				holdReason = new(*raw.HoldReason)
			}
			var invocationID *domain.InvocationID
			if raw.InvocationID != nil {
				invocationID = new(*raw.InvocationID)
			}
			segments = append(segments, Segment{
				StartedAt:    raw.StartedAt.UTC(),
				EndedAt:      raw.EndedAt.UTC(),
				Seconds:      wholeSeconds(d),
				Class:        raw.Class,
				HoldReason:   holdReason,
				InvocationID: invocationID,
				WorkKind:     workKind,
				Role:         role,
			})
		}
	}

	var startedAt, endedAt *time.Time
	var startedBeforeHoldHistory bool
	if clocks := domain.RunClocksOf(in.Run.Milestones, in.Run.Finished, asOf); clocks != nil {
		start := clocks.StartedAt.UTC()
		startedAt = &start
		if clocks.EndedAt != nil {
			end := clocks.EndedAt.UTC()
			endedAt = &end
		}
		startedBeforeHoldHistory = !holdHistorySince.IsZero() && start.Before(holdHistorySince)
	}

	var cost *domain.CostSoFar
	if in.Cost != nil {
		cost = new(*in.Cost)
	}
	return Run{
		RunID:                    in.Run.RunID,
		TaskID:                   in.Run.TaskID,
		ProjectID:                in.ProjectID,
		StartedAt:                startedAt,
		EndedAt:                  endedAt,
		StartedBeforeHoldHistory: startedBeforeHoldHistory,
		ElapsedSeconds:           wholeSeconds(durations.elapsed),
		AgentWorkingSeconds:      wholeSeconds(durations.agentWorking),
		WaitingOnYouSeconds:      wholeSeconds(durations.waitingOnYou),
		HeldSeconds:              wholeSeconds(durations.held),
		OtherSeconds:             wholeSeconds(durations.other),
		HeldByReason:             projectHeldByReason(durations.heldByReason),
		AgentWorkingByWork:       projectWorkSplits(durations.workByKey),
		BillableCost:             cost,
		Segments:                 segments,
	}, durations
}

func projectHeldByReason(byReason map[domain.RunHoldReason]time.Duration) []HeldSeconds {
	reasons := make([]domain.RunHoldReason, 0, len(byReason))
	for reason := range byReason {
		reasons = append(reasons, reason)
	}
	slices.SortFunc(reasons, compareHoldReason)
	out := make([]HeldSeconds, 0, len(reasons))
	for _, reason := range reasons {
		out = append(out, HeldSeconds{Reason: reason, Seconds: wholeSeconds(byReason[reason])})
	}
	return out
}

func projectWorkSplits(byKey map[workKey]time.Duration) []WorkSplitSeconds {
	keys := make([]workKey, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, compareWorkKey)
	out := make([]WorkSplitSeconds, 0, len(keys))
	for _, key := range keys {
		var role *domain.RoleName
		if key.role != "" {
			role = new(key.role)
		}
		out = append(out, WorkSplitSeconds{Kind: key.kind, Role: role, Seconds: wholeSeconds(byKey[key])})
	}
	return out
}

func summarize(runs []Run) Summary {
	elapsedVals := make([]int64, len(runs))
	for i, run := range runs {
		elapsedVals[i] = run.ElapsedSeconds
	}
	byClass := make([]ClassSummary, 0, len(domain.AllRunTimeClasses))
	for _, class := range domain.AllRunTimeClasses {
		vals := make([]int64, len(runs))
		for i, run := range runs {
			vals[i] = runClassSeconds(run, class)
		}
		byClass = append(byClass, ClassSummary{Class: class, PercentileSeconds: percentileSummary(vals)})
	}

	seenReasons := make(map[domain.RunHoldReason]bool)
	for _, run := range runs {
		for _, entry := range run.HeldByReason {
			seenReasons[entry.Reason] = true
		}
	}
	reasons := make([]domain.RunHoldReason, 0, len(seenReasons))
	for reason := range seenReasons {
		reasons = append(reasons, reason)
	}
	slices.SortFunc(reasons, compareHoldReason)
	heldByReason := make([]HoldReasonSummary, 0, len(reasons))
	for _, reason := range reasons {
		vals := make([]int64, len(runs))
		for i, run := range runs {
			for _, entry := range run.HeldByReason {
				if entry.Reason == reason {
					vals[i] = entry.Seconds
					break
				}
			}
		}
		heldByReason = append(heldByReason, HoldReasonSummary{Reason: reason, PercentileSeconds: percentileSummary(vals)})
	}

	seenWork := make(map[workKey]bool)
	for _, run := range runs {
		for _, entry := range run.AgentWorkingByWork {
			seenWork[workKeyOf(entry.Kind, entry.Role)] = true
		}
	}
	workKeys := make([]workKey, 0, len(seenWork))
	for key := range seenWork {
		workKeys = append(workKeys, key)
	}
	slices.SortFunc(workKeys, compareWorkKey)
	workBySplit := make([]WorkSplitSummary, 0, len(workKeys))
	for _, key := range workKeys {
		vals := make([]int64, len(runs))
		for i, run := range runs {
			for _, entry := range run.AgentWorkingByWork {
				if workKeyOf(entry.Kind, entry.Role) == key {
					vals[i] = entry.Seconds
					break
				}
			}
		}
		var role *domain.RoleName
		if key.role != "" {
			role = new(key.role)
		}
		workBySplit = append(workBySplit, WorkSplitSummary{
			Kind: key.kind, Role: role, PercentileSeconds: percentileSummary(vals),
		})
	}

	return Summary{
		RunCount:           len(runs),
		Elapsed:            percentileSummary(elapsedVals),
		ByClass:            byClass,
		HeldByReason:       heldByReason,
		AgentWorkingByWork: workBySplit,
	}
}

func runClassSeconds(run Run, class domain.RunTimeClass) int64 {
	switch class {
	case domain.RunTimeAgentWorking:
		return run.AgentWorkingSeconds
	case domain.RunTimeWaitingOnYou:
		return run.WaitingOnYouSeconds
	case domain.RunTimeHeld:
		return run.HeldSeconds
	case domain.RunTimeOther:
		return run.OtherSeconds
	}
	return 0
}

func percentileSummary(values []int64) PercentileSeconds {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	var total int64
	for _, v := range sorted {
		total += v
	}
	return PercentileSeconds{
		P50Seconds:   nearestRank(sorted, 50),
		P95Seconds:   nearestRank(sorted, 95),
		TotalSeconds: total,
	}
}

func nearestRank(sorted []int64, percentile int) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	return sorted[(percentile*n+99)/100-1]
}

func workKeyOf(kind WorkKind, role *domain.RoleName) workKey {
	var r domain.RoleName
	if role != nil {
		r = *role
	}
	return workKey{kind: kind, role: r}
}

func compareRunsNewestFirst(a, b Run) int {
	switch {
	case a.StartedAt == nil && b.StartedAt == nil:
		return cmp.Compare(a.RunID, b.RunID)
	case a.StartedAt == nil:
		return 1
	case b.StartedAt == nil:
		return -1
	default:
		return cmp.Or(b.StartedAt.Compare(*a.StartedAt), cmp.Compare(a.RunID, b.RunID))
	}
}

func compareHoldReason(a, b domain.RunHoldReason) int {
	return cmp.Or(cmp.Compare(holdReasonRank(a), holdReasonRank(b)), cmp.Compare(a, b))
}

func holdReasonRank(r domain.RunHoldReason) int {
	if i := slices.Index(domain.AllRunHoldReasons, r); i >= 0 {
		return i
	}
	return len(domain.AllRunHoldReasons)
}

func compareWorkKey(a, b workKey) int {
	if c := cmp.Compare(a.kind, b.kind); c != 0 {
		return c
	}
	switch {
	case a.role == "" && b.role == "":
		return 0
	case a.role == "":
		return 1
	case b.role == "":
		return -1
	default:
		return cmp.Or(cmp.Compare(roleRank(a.role), roleRank(b.role)), cmp.Compare(a.role, b.role))
	}
}

func roleRank(r domain.RoleName) int {
	if i := slices.Index(domain.AllRoleNames, r); i >= 0 {
		return i
	}
	return len(domain.AllRoleNames)
}

func wholeSeconds(d time.Duration) int64 {
	return int64(d / time.Second)
}
