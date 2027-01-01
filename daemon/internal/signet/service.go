package signet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type Service struct {
	store                    *store.Store
	pairingKey               []byte
	blobs                    *BlobStore
	ntfy                     *ntfyChannel
	hostFacts                HostFacts
	effectiveReviewConfig    func() domain.Digest
	agentCatalogFunc         func() *AgentCatalog
	doctorSchedule           domain.ScheduleID
	doctorAvailable          func() bool
	now                      func() time.Time
	logger                   *slog.Logger
	taskSubmitter            TaskSubmitter
	submissionCheck          SubmissionCheck
	taskStopGuard            func(context.Context, domain.TaskID, func() error) error
	taskCompletionRetirement func(context.Context, *store.WriteTx, domain.TaskID) error
	usageOperator            UsageOperator
	taskLineChanger          TaskLineChanger
	routingPolicySetter      RoutingPolicySetter
	automationOperator       AutomationOperator
	workflowPolicySetter     WorkflowPolicySetter
	servedProjects           []domain.ProjectID
	parkedTaskMover          ParkedTaskMover
	alternateAgentRetrier    AlternateAgentRetrier
	usageRefreshAge          time.Duration
	followUpFiler            func() FollowUpFiler
	invocationPrompts        func() InvocationPromptReader
	liveTranscripts          func() LiveTranscriptReader
	writerMessages           func() WriterMessageSender
	runningWork              func() []store.RestartBlockerDetail
	janitorQuiesced          func() bool
	verificationProgress     func(domain.RunID) *CurrentVerificationStep
	closing                  chan struct{}
	closeOnce                sync.Once
	unseenMu                 sync.Mutex
	unseenWarned             map[domain.ItemID]struct{}
	testNoticeMu             sync.Mutex
	testNoticeLastSent       map[domain.DeviceID]time.Time
	deviceActivity           deviceActivityThrottle
}

type FollowUpFiler interface {
	Wake()
}

func WithFollowUpFiler(filer func() FollowUpFiler) Option {
	return func(s *Service) { s.followUpFiler = filer }
}

func (s *Service) wakeFollowUpFiler() {
	if s.followUpFiler == nil {
		return
	}
	if filer := s.followUpFiler(); filer != nil {
		filer.Wake()
	}
}

type InvocationPromptReader interface {
	InvocationPrompt(ctx context.Context, id domain.InvocationID) (prompt string, found bool, err error)
}

func WithInvocationPrompts(reader func() InvocationPromptReader) Option {
	return func(s *Service) { s.invocationPrompts = reader }
}

type LiveTranscriptReader interface {
	LiveTranscript(ctx context.Context, id domain.InvocationID, after int64) (
		InvocationTranscriptAvailability, *LiveTranscript, error)
}

func WithLiveTranscripts(reader func() LiveTranscriptReader) Option {
	return func(s *Service) { s.liveTranscripts = reader }
}

func WithRunningWork(details func() []store.RestartBlockerDetail) Option {
	return func(s *Service) { s.runningWork = details }
}

func WithJanitorQuiesce(quiescedOrBegun func() bool) Option {
	return func(s *Service) { s.janitorQuiesced = quiescedOrBegun }
}

func WithVerificationProgress(current func(domain.RunID) *CurrentVerificationStep) Option {
	return func(s *Service) { s.verificationProgress = current }
}

func WithTaskStopGuard(guard func(context.Context, domain.TaskID, func() error) error) Option {
	return func(s *Service) { s.taskStopGuard = guard }
}

func WithTaskCompletionRetirement(retire func(context.Context, *store.WriteTx, domain.TaskID) error) Option {
	return func(s *Service) { s.taskCompletionRetirement = retire }
}

type Option func(*Service)

func WithDoctorSchedule(id domain.ScheduleID, available func() bool) Option {
	return func(s *Service) {
		s.doctorSchedule = id
		s.doctorAvailable = available
	}
}

func WithPairingKey(key []byte) Option {
	return func(s *Service) { s.pairingKey = key }
}

func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

func WithHostFacts(facts HostFacts) Option {
	return func(s *Service) { s.hostFacts = facts }
}

func WithBlobStore(blobs *BlobStore) Option {
	return func(s *Service) { s.blobs = blobs }
}

func WithEffectiveReviewConfiguration(digest func() domain.Digest) Option {
	return func(s *Service) { s.effectiveReviewConfig = digest }
}

func WithAgentCatalog(catalog func() *AgentCatalog) Option {
	return func(s *Service) { s.agentCatalogFunc = catalog }
}

func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger == nil {
			return
		}
		s.logger = logger.With("subsystem", "signet")
	}
}

func WithTaskSubmitter(submitter TaskSubmitter) Option {
	return func(s *Service) { s.taskSubmitter = submitter }
}

func WithSubmissionCheck(check SubmissionCheck) Option {
	return func(s *Service) { s.submissionCheck = check }
}

func NewService(st *store.Store, opts ...Option) *Service {
	s := &Service{
		store: st, now: time.Now, logger: slog.New(slog.DiscardHandler),
		closing: make(chan struct{}),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) PutItem(ctx context.Context, item domain.AttentionItem) error {
	if err := ValidateItemIntake(item); err != nil {
		return err
	}
	return s.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, item)
	})
}

func ValidateItemIntake(item domain.AttentionItem) error {
	if err := item.Validate(); err != nil {
		return fmt.Errorf("put item %q: %w", item.ID, err)
	}
	if item.DecidedAt != nil {
		return fmt.Errorf("put item %q: %w", item.ID, ErrCallerSetDecidedAt)
	}
	if err := validateRequestedActions(item); err != nil {
		return fmt.Errorf("put item %q: %w", item.ID, err)
	}
	if item.Type == domain.AttentionTaskProposal || item.Type == domain.AttentionEffectProposal {
		return fmt.Errorf("put item %q: %w", item.ID, ErrProposalAdmissionRequired)
	}
	return nil
}

var errReplay = errors.New("idempotent replay: original result captured")

func (s *Service) Submit(ctx context.Context, in ClientCommand) (CommandResult, error) {
	result, err := s.submit(ctx, in)
	if err != nil {
		s.projectReplacementView(ctx, err)
	}
	return result, err
}

func (s *Service) projectReplacementView(ctx context.Context, err error) {
	var (
		stale   *StaleVersionError
		closed  *ClosedItemError
		pending *AgentPendingError
	)
	var item *domain.AttentionItem
	var snapshot *store.Snapshot
	switch {
	case errors.As(err, &stale):
		item, snapshot = &stale.Replacement, &stale.Snapshot
	case errors.As(err, &closed):
		item, snapshot = &closed.Item, &closed.Snapshot
	case errors.As(err, &pending):
		item, snapshot = &pending.Item, &pending.Snapshot
	default:
		return
	}
	if readErr := s.store.Read(ctx, func(tx *store.ReadTx) error {
		*item, *snapshot = s.withSurfaceView(ctx, tx, *item, *snapshot)
		return nil
	}); readErr != nil {
		s.logger.Warn("serve replacement item without view state", "item_id", item.ID, "error", readErr)
	}
}

func (s *Service) submit(ctx context.Context, in ClientCommand) (CommandResult, error) {
	switch in.Kind {
	case domain.CommandKindStopTask:
		return s.stopTask(ctx, in)
	case domain.CommandKindCompleteTask:
		return s.completeTask(ctx, in)
	case domain.CommandKindDeleteTask:
		return s.deleteTask(ctx, in)
	case domain.CommandKindSubmitTask:
		return s.submitTask(ctx, in)
	case domain.CommandKindRefreshUsage:
		return s.refreshUsage(ctx, in)
	case domain.CommandKindReassignCollector:
		return s.reassignCollector(ctx, in)
	case domain.CommandKindSetPoolLimit:
		return s.setPoolLimit(ctx, in)
	case domain.CommandKindChangeTaskLine:
		return s.changeTaskLine(ctx, in)
	case domain.CommandKindSetRoutingPolicy:
		return s.setRoutingPolicy(ctx, in)
	case domain.CommandKindMoveParkedTask:
		return s.moveParkedTask(ctx, in)
	case domain.CommandKindControlAutomation:
		return s.controlAutomation(ctx, in)
	case domain.CommandKindSetWorkflowPolicy:
		return s.setWorkflowPolicy(ctx, in)
	case domain.CommandKindSendWriterMessage:
		return s.sendWriterMessage(ctx, in)
	case domain.CommandKindDecision, "":
		return s.submitDecision(ctx, in)
	}
	return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, domain.ErrInvalidCommandKind)
}

func (s *Service) submitDecisionTransaction(ctx context.Context, in ClientCommand) (CommandResult, error) {
	if in.Payload.TaskLines != nil && in.Payload.Action != domain.ActionStart && in.Payload.Action != domain.ActionStartWithChanges {
		return CommandResult{}, fmt.Errorf("submit command %q: task_lines require a proposal start: %w",
			in.CommandID, ErrInvalidProposalDecisionPayload)
	}
	lines, err := canonicalTaskLines(in.Payload.TaskLines)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w: %w", in.CommandID, ErrInvalidProposalDecisionPayload, err)
	}
	if err := s.convergeProposalSnoozes(ctx, s.now().UTC()); err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q proposal snoozes: %w", in.CommandID, err)
	}
	newCommand := func(message string) (domain.Command, error) {
		return domain.NewCommand(domain.CommandInput{
			CommandID: in.CommandID, DeviceID: in.DeviceID, ItemID: in.Payload.ItemID,
			ItemVersion: in.Payload.ItemVersion, PRHeadSHA: in.Payload.PRHeadSHA,
			ArtifactDigests: in.Payload.ArtifactDigests, Action: in.Payload.Action,
			Message: message, Attachments: in.Payload.Attachments,
			AnswerRoute:     in.Payload.AnswerRoute,
			QuestionAnswers: in.Payload.QuestionAnswers,
		})
	}
	command, err := newCommand(in.Payload.Message)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, err)
	}
	if in.ExpectedEntityVersion < 1 {
		return CommandResult{}, fmt.Errorf("submit command %q: expected_entity_version %d: %w",
			in.CommandID, in.ExpectedEntityVersion, domain.ErrNonPositive)
	}

	var result CommandResult
	approvedFiling := false
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateCommandSenderScope(ctx, tx, command.DeviceID, domain.CommandKindDecision); err != nil {
			return fmt.Errorf("submit command %q: %w", command.CommandID, err)
		}
		_, _, getErr := tx.GetCommandSnapshot(ctx, command.CommandID)
		if getErr != nil && !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		replay := getErr == nil
		if !replay {
			if err := gateActiveCommandSender(ctx, &tx.ReadTx, command.DeviceID, domain.CommandKindDecision); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateLineSelections(ctx, &tx.ReadTx, in.Payload.TaskLines); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			item, snap, err := visibleItem(ctx, &tx.ReadTx, command.ItemID)
			if err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateRequestedActions(item); err != nil {
				return fmt.Errorf("submit command %q: item %q: %w", command.CommandID, item.ID, err)
			}
			if snoozed, err := proposalSnoozed(ctx, tx, item, s.now().UTC()); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			} else if snoozed {
				return fmt.Errorf("submit command %q: %w", command.CommandID, ErrProposalSnoozed)
			}
			if _, kind := decisionOutcome(item.Type, command.Action); kind == outcomePending {
				return fmt.Errorf("submit command %q: action %q: %w",
					command.CommandID, command.Action, ErrUnsupportedAction)
			}
			message, err := decisionMessage(in.Payload)
			if err != nil {
				return fmt.Errorf("submit command %q: %w", in.CommandID, err)
			}
			command, err = newCommand(message)
			if err != nil {
				return fmt.Errorf("submit command %q: %w", in.CommandID, err)
			}
			if err := s.validateCommandContent(command); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateAnswerRoute(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateQuestionAnswers(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if command.Action == domain.ActionAnswerAndRetry && command.AnswerRoute != nil &&
				*command.AnswerRoute == domain.AnswerRouteReviseSpecification && item.Subject.RunID != nil {
				if _, err := tx.GetProductionAttemptByRun(ctx, *item.Subject.RunID); err != nil {
					return fmt.Errorf(
						"submit command %q: revise_specification requires a campaign-backed run: %w",
						command.CommandID, err)
				}
			}
			if item.Status != domain.StatusOpen {
				return fmt.Errorf("submit command %q: %w", command.CommandID,
					&ClosedItemError{CommandID: command.CommandID, Item: item, Snapshot: snap})
			}
			if snap.EntityVersion != in.ExpectedEntityVersion {
				return fmt.Errorf("submit command %q: %w", command.CommandID,
					&StaleVersionError{CommandID: command.CommandID, Replacement: item, Snapshot: snap})
			}
			if (command.Action == domain.ActionReturnToAgent ||
				(command.Action == domain.ActionApprove && strings.HasPrefix(string(item.ID), domain.PublicationContinuationItemPrefix))) && item.Subject.RunID != nil {
				if err := tx.RequireIncompletePublication(ctx, *item.Subject.RunID); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			}
			if err := validateFailureRetry(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if command.Action == domain.ActionRetry && item.ExecutionFailure != nil &&
				domain.IsOperatorFeedbackExecutionFailureItemID(item.ID) {
				if _, err := tx.OperatorFeedbackRetryParent(ctx, item); err != nil {
					return fmt.Errorf("authenticate feedback retry: %w", err)
				}
			}
			if err := requireFailureRetryTaskNotStopped(ctx, tx, command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if stop, err := tx.StopEndingItem(ctx, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			} else if stop != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, ErrTaskStopped)
			}
			command, err = s.stampDecisionEvidence(
				ctx, tx, command, item, in.Payload.DecisionActionSurfaceDigest, snap)
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return translateRejection(err, snap)
			}
			if err := s.applySpecificationStop(ctx, tx, command, item); err != nil {
				return err
			}
			switch status, kind := decisionOutcome(item.Type, command.Action); kind {
			case outcomeConcludes:
				if err := concludeItem(ctx, tx, command, item, status, s.now().UTC()); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeDiscusses:
				if err := s.applyDiscuss(ctx, tx, command, item, snap); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeAnswersAndRetries, outcomeReturnsToAgent:
				if err := concludeItem(ctx, tx, command, item, status, s.now().UTC()); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRetriesWithCapabilities:
				if err := s.applyCapabilityRetryDecision(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRetriesWithAlternateAgent:
				if err := s.applyAlternateAgentRetryDecision(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeStopsUnattended:
				if err := s.applyStopUnattended(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeResumesUnattended:
				if err := s.applyResumeUnattended(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRecoversReview:
				if err := s.applyReviewRecovery(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRerunsTrustEvaluation:
				if err := s.applyRerunTrustEvaluation(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeAdoptsReviewConfiguration:
				if err := s.applyReviewConfigurationRecovery(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeResolvesReenrollment:
				if err := s.applyCodexReenrollmentRecovery(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeDeclaresHostLost:
				if err := s.applyDeclareHostLost(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeAdjudicatesFindings:
				if err := validateReviewDisputeDecision(command, item); err != nil {
					return err
				}
				if err := concludeItem(ctx, tx, command, item, status, s.now().UTC()); err != nil {
					return err
				}
			case outcomeAcceptsRecommendedRoute, outcomeChoosesAlternativeRoute:
				if err := s.applyFindingAdjudicationDecision(ctx, tx, command, item, status); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeStartsProposal:
				kind, err := s.applyStartProposal(ctx, tx, command, item, lines, s.now().UTC())
				if err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
				approvedFiling = item.Type == domain.AttentionEffectProposal &&
					(kind == domain.EffectFollowUpFiling || kind == domain.EffectIssueComment)
			case outcomeRevisesAndStartsProposal:
				if err := s.applyStartProposalWithChanges(ctx, tx, command, item, lines, s.now().UTC()); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeDeclinesProposal:
				if err := s.applyDeclineProposal(ctx, tx, command, item, s.now().UTC()); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeSnoozesProposal:
				if err := s.applySnoozeProposal(ctx, tx, command, item, s.now().UTC()); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRunsDoctor:
				if err := s.requestDoctor(ctx, tx); err != nil {
					return fmt.Errorf("submit command %q: %w", command.CommandID, err)
				}
			case outcomeRecords, outcomePending:
			}
		} else {
			if message, messageErr := decisionMessage(in.Payload); messageErr == nil {
				if canonical, commandErr := newCommand(message); commandErr == nil {
					command = canonical
				}
			}
			if stored, _, storedErr := tx.GetCommandSnapshot(ctx, command.CommandID); storedErr == nil {
				command.DecisionEvidence = stored.DecisionEvidence
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
			if command.Action == domain.ActionStart || command.Action == domain.ActionStartWithChanges {
				if err := replayProposalTaskLines(ctx, tx, command, lines); err != nil {
					return err
				}
			}
		}
		record, snap, err := tx.GetCommandSnapshot(ctx, command.CommandID)
		if err != nil {
			return err
		}
		result = CommandResult{Record: record, Revision: snap.AsOfRevision}
		if replay {
			return errReplay
		}
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return CommandResult{}, err
	}
	if approvedFiling {
		s.wakeFollowUpFiler()
	}
	return result, nil
}

type outcomeKind int

const (
	outcomeConcludes outcomeKind = iota
	outcomeRecords
	outcomeDiscusses
	outcomePending
	outcomeStopsUnattended
	outcomeResumesUnattended
	outcomeRecoversReview
	outcomeRerunsTrustEvaluation
	outcomeAdoptsReviewConfiguration
	outcomeResolvesReenrollment
	outcomeDeclaresHostLost
	outcomeAcceptsRecommendedRoute
	outcomeChoosesAlternativeRoute
	outcomeAdjudicatesFindings
	outcomeStartsProposal
	outcomeRevisesAndStartsProposal
	outcomeDeclinesProposal
	outcomeSnoozesProposal
	outcomeAnswersAndRetries
	outcomeReturnsToAgent
	outcomeRetriesWithCapabilities
	outcomeRetriesWithAlternateAgent
	outcomeRunsDoctor
)

func decisionOutcome(itemType domain.AttentionType, action domain.Action) (domain.ItemStatus, outcomeKind) {
	if itemType == domain.AttentionEffectProposal && action == domain.ActionApprove {
		return domain.StatusResolved, outcomeStartsProposal
	}
	return actionOutcome(action)
}

func validateFailureRetry(command domain.Command, item domain.AttentionItem) error {
	facts := item.ExecutionFailure
	if facts == nil {
		return nil
	}
	retry := command.Action == domain.ActionRetry
	if !retry && command.Action != domain.ActionRetryWithCapability &&
		command.Action != domain.ActionRetryWithAlternateAgent {
		return nil
	}
	if command.CommandID != strings.TrimSpace(command.CommandID) {
		return fmt.Errorf("retry command id is not trimmed: %w", domain.ErrParentKeyMismatch)
	}
	if !retry {
		return nil
	}
	if command.Message != "" || len(command.Attachments) != 0 {
		return domain.ErrParentKeyMismatch
	}
	if !domain.IsOperatorFeedbackExecutionFailureItemID(item.ID) && !facts.OffersSameAgentRetry() {
		return fmt.Errorf("authenticate failure retry: %w", domain.ErrParentKeyMismatch)
	}
	return nil
}

func requireFailureRetryTaskNotStopped(
	ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem,
) error {
	if command.Action != domain.ActionRetry &&
		command.Action != domain.ActionRetryWithCapability &&
		command.Action != domain.ActionRetryWithAlternateAgent {
		return nil
	}
	if item.Type != domain.AttentionExecutionFailure || item.Subject.RunID == nil {
		return nil
	}
	run, err := tx.GetRun(ctx, *item.Subject.RunID)
	if err != nil {
		return err
	}
	if run.TaskID == "" {
		return nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if task.Cancellation != nil {
		return ErrTaskStopped
	}
	return nil
}

func actionOutcome(action domain.Action) (domain.ItemStatus, outcomeKind) {
	switch action {
	case domain.ActionDismiss:
		return domain.StatusDismissed, outcomeConcludes
	case domain.ActionApprove, domain.ActionStop, domain.ActionFinishNow,
		domain.ActionApplyThenFinish, domain.ActionContinueUnderPolicy,
		domain.ActionRetry:
		return domain.StatusResolved, outcomeConcludes
	case domain.ActionRerunTrustEvaluation:
		return domain.StatusResolved, outcomeRerunsTrustEvaluation
	case domain.ActionRequestChanges:
		return domain.StatusSuperseded, outcomeConcludes
	case domain.ActionAnswerAndRetry:
		return domain.StatusSuperseded, outcomeAnswersAndRetries
	case domain.ActionAnswerWithoutRetry:
		return domain.StatusResolved, outcomeConcludes
	case domain.ActionReturnToAgent:
		return domain.StatusSuperseded, outcomeReturnsToAgent
	case domain.ActionRetryWithCapability:
		return domain.StatusSuperseded, outcomeRetriesWithCapabilities
	case domain.ActionRetryWithAlternateAgent:
		return domain.StatusSuperseded, outcomeRetriesWithAlternateAgent
	case domain.ActionStopUnattended:
		return domain.StatusResolved, outcomeStopsUnattended
	case domain.ActionResumeUnattended:
		return domain.StatusResolved, outcomeResumesUnattended
	case domain.ActionRecoverReview:
		return domain.StatusResolved, outcomeRecoversReview
	case domain.ActionAdoptReviewConfiguration:
		return domain.StatusResolved, outcomeAdoptsReviewConfiguration
	case domain.ActionResolveReenrollment:
		return domain.StatusResolved, outcomeResolvesReenrollment
	case domain.ActionDeclareHostLost:
		return domain.StatusResolved, outcomeDeclaresHostLost
	case domain.ActionAcceptRecommendedRoute:
		return domain.StatusResolved, outcomeAcceptsRecommendedRoute
	case domain.ActionChooseAlternativeRoute:
		return domain.StatusResolved, outcomeChoosesAlternativeRoute
	case domain.ActionAdjudicateFindings:
		return domain.StatusResolved, outcomeAdjudicatesFindings
	case domain.ActionStart:
		return domain.StatusResolved, outcomeStartsProposal
	case domain.ActionStartWithChanges, domain.ActionApproveWithChanges:
		return domain.StatusResolved, outcomeRevisesAndStartsProposal
	case domain.ActionDecline:
		return domain.StatusDismissed, outcomeDeclinesProposal
	case domain.ActionSnooze:
		return "", outcomeSnoozesProposal
	case domain.ActionRunDoctor:
		return "", outcomeRunsDoctor
	case domain.ActionOpenPR, domain.ActionMarkSeen, domain.ActionAcknowledge,
		domain.ActionInspectTrustFailure:
		return "", outcomeRecords
	case domain.ActionDiscuss:
		return "", outcomeDiscusses
	case domain.ActionConvertToPolicy:
		return "", outcomePending
	}
	return "", outcomeRecords
}
