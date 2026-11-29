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

// Service is the attention service's command-acceptance boundary (§4
// lifecycle, §5.14): it accepts ClientCommands over the store, enforcing the
// checks the store cannot see from a domain.Command alone (the
// expected_entity_version match) and applying the accepted decision's item
// transition in the same transaction. It also owns the device lifecycle
// policy the store's shapes make enforceable: pairing-code minting and
// redemption (pairing.go) and revocation plus the active-device gate on
// command acceptance (device.go).
type Service struct {
	store *store.Store
	// pairingKey is the daemon-held HMAC key pairing-code digests are derived
	// under (domain.PairingCode.CodeHash); it never enters the store. Nil means
	// pairing is unavailable and fails closed; the daemon composition supplies
	// it.
	pairingKey []byte
	// blobs is the digest-addressed attachment store (plan §5.14 "attachments
	// in the artifact store by digest"). Nil means attachments are unavailable
	// and any command or completion referencing one fails closed; the daemon
	// composition supplies it.
	blobs *BlobStore
	// ntfy is the notification channel the delivery pipeline publishes over
	// (delivery.go, ntfy.go). Nil means delivery submission is unavailable and
	// fails closed; the daemon composition supplies it via WithNtfy.
	ntfy *ntfyChannel
	// hostFacts is the composition's half of PairingFacts (pairing.go): the
	// host display name and listener-derived connection mode. Zero means
	// unconfigured, and preview and pairing fail closed rather than emit an
	// empty fact; the daemon composition supplies it via WithHostFacts.
	hostFacts HostFacts
	// effectiveReviewConfig reports the daemon's currently effective reviewer
	// configuration digest for the decision-time adoption gate (issue #611,
	// Codex round 4): an adoption whose resolved target does not approve that
	// digest is rejected instead of accepted-then-permanently-ineffective. A
	// nil func or an empty digest means no effective configuration is known
	// (the dev CLI, the fake driver) and the gate is absent; the engine still
	// re-derives effectiveness on every read either way.
	effectiveReviewConfig func() domain.Digest
	// agentCatalogFunc reports the committed agent tree's catalog for the
	// bootstrap and heartbeat. A nil func or a nil result means the daemon
	// holds no admitted lineup (the fake driver): the bootstrap's catalog
	// then has an empty lineup and a null lineup_revision beside the stored
	// enrollments, and the heartbeat's lineup_revision is null.
	agentCatalogFunc func() *AgentCatalog
	doctorSchedule   domain.ScheduleID
	doctorAvailable  func() bool
	now              func() time.Time
	// logger records durable diagnoses the read projections would otherwise
	// swallow into an undifferentiated 500 (issue #767): when a listing read
	// isolates a run whose observation rows contradict their durable authority,
	// it names that run here. Never nil; a discard handler is the default so a
	// composition that supplies none stays silent.
	logger *slog.Logger
	// taskSubmitter performs the engine-side work of a submit_task command
	// (WithTaskSubmitter). Nil means task submission is unavailable and fails
	// closed; it is injected because the engine imports signet, so signet
	// cannot call the engine directly.
	taskSubmitter TaskSubmitter
	taskStopGuard func(context.Context, domain.TaskID, func() error) error
	// usageOperator, taskLineChanger, and routingPolicySetter apply the
	// operator commands' effects (operator_commands.go). Nil fails the
	// command closed, after replay.
	usageOperator       UsageOperator
	taskLineChanger     TaskLineChanger
	routingPolicySetter RoutingPolicySetter
	// workflowPolicySetter applies set_workflow_policy, and servedProjects are
	// the projects the daemon accepts client task submissions for, which
	// bootstrap, heartbeat, workflow_policy, and set_workflow_policy share
	// (projects.go, workflow_policy.go).
	workflowPolicySetter WorkflowPolicySetter
	servedProjects       []domain.ProjectID
	// parkedTaskMover and alternateAgentRetrier apply an alternate-agent
	// choice (alternate_agent_retry.go, operator_commands.go). Nil fails the
	// command closed, after replay.
	parkedTaskMover       ParkedTaskMover
	alternateAgentRetrier AlternateAgentRetrier
	// usageRefreshAge bounds how long a usage reading counts as fresh in the
	// projection (WithUsageRefreshAge); zero means only its reset does.
	usageRefreshAge time.Duration
	// followUpFiler is the dispatcher an approved follow-up filing or issue
	// comment wakes (WithFollowUpFiler). Nil means none is bound.
	followUpFiler func() FollowUpFiler
	// invocationPrompts reads a writer's prompt for the transcript read
	// (WithInvocationPrompts). Nil means none is bound.
	invocationPrompts func() InvocationPromptReader
	// liveTranscripts reads a running writer's transcript for the transcript
	// read (WithLiveTranscripts). Nil means none is bound.
	liveTranscripts func() LiveTranscriptReader
	// writerMessages offers an operator's message to a running cordoned
	// writer (WithWriterMessages). Nil means none is bound.
	writerMessages func() WriterMessageSender
	// imageUpkeepWake asks image upkeep for a pass after an approved
	// adoption card commits (WithImageUpkeepWake). Nil means none is bound.
	imageUpkeepWake func()
	// runningWork counts in-process restart blockers; nil counts none.
	runningWork func() map[domain.RestartBlockerKind]int
	// closing releases every open revision long-poll (RevisionAfter) when the
	// daemon shuts down; closeOnce makes Shutdown idempotent.
	closing   chan struct{}
	closeOnce sync.Once
	// unseenMu guards unseenWarned, the open items the delivery sender has
	// already logged as reaching no device (warnUnseenItems), so each is
	// logged once per process.
	unseenMu     sync.Mutex
	unseenWarned map[domain.ItemID]struct{}
	// testNoticeMu guards testNoticeLastSent, the last instant the device
	// test-notification HTTP route published a notice per device
	// (test_notice.go). Kept in process memory: a restart forgets it.
	testNoticeMu       sync.Mutex
	testNoticeLastSent map[domain.DeviceID]time.Time
}

// FollowUpFiler is the dispatcher that files approved follow-up issues and
// posts approved issue comments. It is injected because its package imports
// signet's store-side peers, and signet needs only its wake.
type FollowUpFiler interface {
	// Wake asks for a filing pass now. It must not block.
	Wake()
}

// WithFollowUpFiler supplies the filer a committed approval of a follow-up
// filing or an issue comment wakes, so the issue is filed or the comment
// posted without waiting for the next sweep. The func is read at each
// approval so the composition can bind the filer after the service is
// built. The wake is a latency hint only: with no option, a nil func, or a
// nil filer, the approval is recorded all the same and the filer's own sweep
// finds it.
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

// InvocationPromptReader reads the prompt a writer invocation received. The
// stage driver implements it; it is injected because the driver is composed
// after the service.
type InvocationPromptReader interface {
	// InvocationPrompt returns the prompt, re-checked against the
	// invocation's admission. found is false when none is held. An error is
	// a refusal or a read failure; the transcript read decides which.
	InvocationPrompt(ctx context.Context, id domain.InvocationID) (prompt string, found bool, err error)
}

// WithInvocationPrompts supplies the reader the transcript read asks for a
// writer's prompt. The func is read on each request so the composition can
// bind the driver after the service is built. With no option, a nil func, or
// a nil reader, every prompt reads as null.
func WithInvocationPrompts(reader func() InvocationPromptReader) Option {
	return func(s *Service) { s.invocationPrompts = reader }
}

// LiveTranscriptReader reads a running writer's scanned transcript. The
// stage driver implements it through an adapter; it is injected because the
// driver is composed after the service.
type LiveTranscriptReader interface {
	// LiveTranscript returns the records after byte offset after. The
	// availability is live with records, withheld when a credential rule
	// matched, or unavailable when no handoff for the invocation runs in this
	// process. An offset that isn't a record boundary is
	// ErrLiveTranscriptOffset.
	LiveTranscript(ctx context.Context, id domain.InvocationID, after int64) (
		InvocationTranscriptAvailability, *LiveTranscript, error)
}

// WithLiveTranscripts supplies the reader the transcript read asks for a
// running writer's records. The func is read on each request so the
// composition can bind the driver after the service is built. With no
// option, a nil func, or a nil reader, a running writer reads as
// unavailable.
func WithLiveTranscripts(reader func() LiveTranscriptReader) Option {
	return func(s *Service) { s.liveTranscripts = reader }
}

// WithImageUpkeepWake supplies the wake a committed approval of an
// image-policy adoption card calls, so upkeep builds under the adoption
// without waiting for its next trigger. It must not block. The wake is a
// latency hint only: with no option, the adoption is recorded all the same
// and upkeep's start and doctor-schedule triggers find it.
func WithImageUpkeepWake(wake func()) Option {
	return func(s *Service) { s.imageUpkeepWake = wake }
}

// WithRunningWork supplies the count of in-process work a restart would cut
// short (verification jobs, image builds, probes, and publication passes),
// which the restart readiness read adds to what the store records (issue
// #3104). It must not block. With no option those kinds read as zero.
func WithRunningWork(counts func() map[domain.RestartBlockerKind]int) Option {
	return func(s *Service) { s.runningWork = counts }
}

// WithTaskStopGuard connects Stop acceptance to the runtime's short launch
// boundary. The guard must call commit exactly once and must not wait for
// provider execution or teardown while accepting the command.
func WithTaskStopGuard(guard func(context.Context, domain.TaskID, func() error) error) Option {
	return func(s *Service) { s.taskStopGuard = guard }
}

// Option configures a Service. The clock source exists so tests can pin
// expiry.
type Option func(*Service)

// WithDoctorSchedule binds Run doctor to the deployment's existing durable
// doctor job. available reports whether its diagnostic consumer is running;
// persisted schedule rows alone do not establish a consumer in this process.
func WithDoctorSchedule(id domain.ScheduleID, available func() bool) Option {
	return func(s *Service) {
		s.doctorSchedule = id
		s.doctorAvailable = available
	}
}

// WithPairingKey supplies the daemon-held pairing key. Without it, minting
// and redeeming pairing codes fail closed.
func WithPairingKey(key []byte) Option {
	return func(s *Service) { s.pairingKey = key }
}

// WithClock overrides the time source used for pairing-code lifetimes,
// expiry-at-redemption, and pairing/revocation timestamps.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithHostFacts supplies the daemon host's display name and the connection
// mode its listener implies, the process-fixed half of every PairingFacts.
// Without it, previewing and redeeming pairing codes fail closed.
func WithHostFacts(facts HostFacts) Option {
	return func(s *Service) { s.hostFacts = facts }
}

// WithBlobStore supplies the digest-addressed attachment store. Without it,
// attachment upload/read and any command or agent completion referencing an
// attachment fail closed.
func WithBlobStore(blobs *BlobStore) Option {
	return func(s *Service) { s.blobs = blobs }
}

// WithEffectiveReviewConfiguration supplies the daemon's effective reviewer
// configuration digest for the decision-time adoption gate on
// adopt_review_configuration commands. The func is read at each decision so
// the composition can bind it before the digest is computed.
func WithEffectiveReviewConfiguration(digest func() domain.Digest) Option {
	return func(s *Service) { s.effectiveReviewConfig = digest }
}

// WithAgentCatalog supplies the committed agent tree's catalog. The func is
// read at each bootstrap and heartbeat so the composition can bind it before
// the tree is loaded; it answers nil until then.
func WithAgentCatalog(catalog func() *AgentCatalog) Option {
	return func(s *Service) { s.agentCatalogFunc = catalog }
}

// WithLogger supplies the process logger the read projections record a run
// integrity contradiction through (issue #767). A nil logger is ignored so the
// discard default stands; the daemon composition threads its process logger in.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger == nil {
			return
		}
		s.logger = logger.With("subsystem", "signet")
	}
}

// WithTaskSubmitter supplies the engine-backed submitter a submit_task command
// delegates its task creation to. Without it, submit_task commands fail closed;
// the decision command path is unaffected.
func WithTaskSubmitter(submitter TaskSubmitter) Option {
	return func(s *Service) { s.taskSubmitter = submitter }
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

// PutItem creates or advances an AttentionItem through the signet boundary.
// Domain validation runs first, then the per-type action policy, before any
// Write begins; a rejected item cannot consume a server revision. The store
// remains responsible for transition, evidence-policy, and persistence gates.
func (s *Service) PutItem(ctx context.Context, item domain.AttentionItem) error {
	if err := ValidateItemIntake(item); err != nil {
		return err
	}
	return s.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, item)
	})
}

// ValidateItemIntake checks the public intake policy before a caller starts a
// transaction. Producers that also create an item's parent can then persist
// both atomically; store still owns transition and evidence authentication.
func ValidateItemIntake(item domain.AttentionItem) error {
	if err := item.Validate(); err != nil {
		return fmt.Errorf("put item %q: %w", item.ID, err)
	}
	// The decision instant is stamped only by Submit's concluding transaction
	// (#171): item intake never carries one, so the boundary fails closed
	// instead of trusting the caller's copy (see ErrCallerSetDecidedAt).
	if item.DecidedAt != nil {
		return fmt.Errorf("put item %q: %w", item.ID, ErrCallerSetDecidedAt)
	}
	if err := validateRequestedActions(item); err != nil {
		return fmt.Errorf("put item %q: %w", item.ID, err)
	}
	// A task or effect proposal is authoritative only when its dedicated opener
	// creates the instance, evidence carrier, item, and immutable item binding
	// in one transaction (AdmitProposal for a task proposal, OpenEffectProposal
	// for an effect proposal). Generic intake has none of that trusted admission
	// context.
	if item.Type == domain.AttentionTaskProposal || item.Type == domain.AttentionEffectProposal {
		return fmt.Errorf("put item %q: %w", item.ID, ErrProposalAdmissionRequired)
	}
	return nil
}

// errReplay abandons the Write transaction of an idempotent retry after the
// original result has been captured: nothing was written, so rolling back
// keeps a replay from bumping the server revision (§5.14 test 4: the
// original committed result, no second effect).
var errReplay = errors.New("idempotent replay: original result captured")

// Submit accepts one ClientCommand and returns its committed result. The
// checks run in the store's documented acceptance order: idempotency by
// CommandID first (a retry converges on the original result regardless of the
// item's current state), then openness (issue #55; a concluded lifecycle is
// the more fundamental rejection than staleness), then version and binding
// authority, then the action-offered gate delegated to store.PutCommand.
// An accepted decision's item transition commits atomically with the command:
// one Write, one revision, no window where the command exists without its
// resolution.
//
// A 409 carrier's replacement item is projected with its view state
// (withSurfaceView) before it returns, so the item a client re-renders from a
// conflict agrees with what sync serves for it.
func (s *Service) Submit(ctx context.Context, in ClientCommand) (CommandResult, error) {
	result, err := s.submit(ctx, in)
	if err != nil {
		s.projectReplacementView(ctx, err)
	}
	return result, err
}

// projectReplacementView sets the view state on the item a 409 carrier in err
// holds, in place. The carrier's item was read in the rejected write's
// transaction, which rolled back, so the view is read in a fresh one. A read
// failure leaves the carrier as it was: the view is a display hint and must
// never change the rejection.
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
	case domain.CommandKindSubmitTask:
		return s.submitTask(ctx, in)
	case domain.CommandKindRefreshUsage:
		return s.refreshUsage(ctx, in)
	case domain.CommandKindReassignCollector:
		return s.reassignCollector(ctx, in)
	case domain.CommandKindChangeTaskLine:
		return s.changeTaskLine(ctx, in)
	case domain.CommandKindSetRoutingPolicy:
		return s.setRoutingPolicy(ctx, in)
	case domain.CommandKindMoveParkedTask:
		return s.moveParkedTask(ctx, in)
	case domain.CommandKindSetWorkflowPolicy:
		return s.setWorkflowPolicy(ctx, in)
	case domain.CommandKindSendWriterMessage:
		return s.sendWriterMessage(ctx, in)
	case domain.CommandKindDecision, "":
		// The empty zero value is the intentional legacy decision default, so
		// existing decision callers stay unchanged (ClientCommand.Kind).
		return s.submitDecision(ctx, in)
	}
	// No default: the exhaustive linter forces a newly registered CommandKind
	// to be handled here rather than silently routed to a decision. A nonempty
	// invalid kind (already rejected at the HTTP boundary) fails closed.
	return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, domain.ErrInvalidCommandKind)
}

// submitDecision accepts one decision ClientCommand and applies it in the
// accepting transaction. Command-id replay and durable item policy take
// precedence over per-action content policy.
func (s *Service) submitDecisionTransaction(ctx context.Context, in ClientCommand) (CommandResult, error) {
	// Validate before replay as well: only proposal starts can set lines,
	// and a malformed list must never appear to have been accepted.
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
	// Build the structural command first, without interpreting parameterized
	// action content. Durable item policy and command-id replay have precedence
	// over content policy; the canonical typed message is overlaid inside the
	// appropriate branch below.
	command, err := newCommand(in.Payload.Message)
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, err)
	}
	if in.ExpectedEntityVersion < 1 {
		return CommandResult{}, fmt.Errorf("submit command %q: expected_entity_version %d: %w",
			in.CommandID, in.ExpectedEntityVersion, domain.ErrNonPositive)
	}

	var result CommandResult
	// approvedFiling and approvedAdoption are set only by a new command that
	// approves a follow-up filing, issue comment, or image-policy adoption
	// card. A replay never sets them and a failed write returns before the
	// wake, so only a committed approval wakes the filer or upkeep.
	approvedFiling, approvedAdoption := false, false
	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		_, _, getErr := tx.GetCommandSnapshot(ctx, command.CommandID)
		if getErr != nil && !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}
		replay := getErr == nil
		if !replay {
			// The active-device gate (§5.14 test 15) runs only for a genuinely
			// new command_id, before any item-carrying rejection can leak state
			// to a revoked device. A replay skips it by design (test 16): the
			// replay branch never writes, so returning the recorded result to a
			// now-revoked device produces no new side effect. Reading the device
			// inside the accepting transaction closes the gap between the HTTP
			// authorizer's check and the commit.
			if err := gateActiveDevice(ctx, tx, command.DeviceID); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			// Checked in the order the client sent them, so a refusal names
			// its own index. A replay compares the stored lines instead.
			if err := validateLineSelections(ctx, &tx.ReadTx, in.Payload.TaskLines); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			item, snap, err := tx.GetAttentionItemSnapshot(ctx, command.ItemID)
			if err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			// Re-run current signet policy against the durable row. PutItem gates
			// new writes, but a pre-policy row or an internal direct-store write
			// must not remain an authority for accepting a now-illegitimate action.
			if err := validateRequestedActions(item); err != nil {
				return fmt.Errorf("submit command %q: item %q: %w", command.CommandID, item.ID, err)
			}
			if snoozed, err := proposalSnoozed(ctx, tx, item, s.now().UTC()); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			} else if snoozed {
				return fmt.Errorf("submit command %q: %w", command.CommandID, ErrProposalSnoozed)
			}
			// The pending-action gate runs only for a genuinely new command_id,
			// after replay and durable-item policy have been judged: an id already
			// on record keeps the command-id-first contract, while an invalid legacy
			// item fails closed before its action's not-yet-implemented effect is
			// considered.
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
			// The per-action content policy sits with the pending gate, inside
			// the new-command branch: a committed command_id retried with
			// malformed content still gets command-id-first idempotent
			// judgment (the #65 ordering), and an error here rolls the Write
			// back, so no revision is consumed.
			if err := s.validateCommandContent(command); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateAnswerRoute(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			if err := validateQuestionAnswers(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			// revise_specification starts a fresh campaign under the blocked run's
			// task, so the run must be campaign-backed; refuse it here rather than
			// supersede the question and then wedge when no campaign can be found
			// (#1083). A campaign-less run can still answer with retry_implementation.
			if command.Action == domain.ActionAnswerAndRetry && command.AnswerRoute != nil &&
				*command.AnswerRoute == domain.AnswerRouteReviseSpecification && item.Subject.RunID != nil {
				if _, err := tx.GetProductionAttemptByRun(ctx, *item.Subject.RunID); err != nil {
					return fmt.Errorf(
						"submit command %q: revise_specification requires a campaign-backed run: %w",
						command.CommandID, err)
				}
			}
			if (command.Action == domain.ActionReturnToAgent ||
				(command.Action == domain.ActionApprove && strings.HasPrefix(string(item.ID), domain.PublicationContinuationItemPrefix))) && item.Subject.RunID != nil {
				if err := tx.RequireIncompletePublication(ctx, *item.Subject.RunID); err != nil {
					return err
				}
			}
			if err := validateFailureRetry(command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			// A feedback card's Retry re-sends the feedback, so its parent
			// must still authenticate.
			if command.Action == domain.ActionRetry && item.ExecutionFailure != nil &&
				domain.IsOperatorFeedbackExecutionFailureItemID(item.ID) {
				if _, err := tx.OperatorFeedbackRetryParent(ctx, item); err != nil {
					return fmt.Errorf("authenticate feedback retry: %w", err)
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
			if err := requireFailureRetryTaskNotStopped(ctx, tx, command, item); err != nil {
				return fmt.Errorf("submit command %q: %w", command.CommandID, err)
			}
			// Revalidate a referenced action surface (never trusting the client's
			// copy) and stamp the daemon-authored decision evidence — the
			// accepted surface digest and the item's recommendation — onto the
			// command for the §9 override query.
			command, err = s.stampDecisionEvidence(
				ctx, tx, command, item, in.Payload.DecisionActionSurfaceDigest, snap)
			if err != nil {
				return err
			}
			// PutCommand re-gates openness and checks the payload's binding
			// authority and the action-offered set. Submit has already re-gated the
			// durable item's offered set against current per-type signet policy.
			if err := tx.PutCommand(ctx, command); err != nil {
				return translateRejection(err, snap)
			}
			if err := s.applySpecificationStop(ctx, tx, command, item); err != nil {
				return err
			}
			switch status, kind := decisionOutcome(item.Type, command.Action); kind {
			case outcomeConcludes:
				// The stamp-and-flip semantics live in concludeItem, shared
				// with the operating-state transactions below.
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
				approvedAdoption = item.Type == domain.AttentionEffectProposal &&
					kind == domain.EffectImagePolicyAdoption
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
				// Records: the command record is the whole effect. Pending:
				// unreachable, rejected above before PutCommand.
			}
		} else {
			// A valid typed retry must reconstruct the same canonical durable
			// message. If typed decoding fails, retain the structural command:
			// PutCommand will still surface an immutable conflict for a changed
			// body under the occupied id, preserving command-id-first judgment.
			if message, messageErr := decisionMessage(in.Payload); messageErr == nil {
				if canonical, commandErr := newCommand(message); commandErr == nil {
					command = canonical
				}
			}
			// Preserve the daemon-stamped decision evidence from the original
			// acceptance: it is telemetry metadata, not part of the command's
			// client-authored identity. Without this a retry (in particular one
			// carrying a different or absent action surface digest) would rebuild
			// a command with no evidence and collide with the recorded one under
			// a false immutable conflict instead of converging (§5.14 test 4).
			if stored, _, storedErr := tx.GetCommandSnapshot(ctx, command.CommandID); storedErr == nil {
				command.DecisionEvidence = stored.DecisionEvidence
			}
			// A byte-identical replay is a no-op inside PutCommand; a changed
			// body under the same id surfaces its ErrImmutableConflict here,
			// before any item check, so the item-carrying rejections cannot
			// occur on this path and no translation is needed.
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
	if approvedAdoption && s.imageUpkeepWake != nil {
		s.imageUpkeepWake()
	}
	return result, nil
}

// outcomeKind classifies what accepting an action does beyond recording the
// command itself.
type outcomeKind int

const (
	// outcomeConcludes: the decision itself concludes the item; Submit applies
	// the status transition in the accepting transaction.
	outcomeConcludes outcomeKind = iota
	// outcomeRecords: the command record is the whole server-side effect; the
	// item is left untouched.
	outcomeRecords
	// outcomeDiscusses: the discuss transaction (plan §5.14): append the
	// user's message, supersede the item version, record the invocation, and
	// commit the AgentInvocationRequested outbox intent, all in the accepting
	// transaction (applyDiscuss).
	outcomeDiscusses
	// outcomePending: the action's accepted effect is a transaction a later
	// unit owns; Submit rejects it with ErrUnsupportedAction rather than
	// record a command whose effect would be silently dropped.
	outcomePending
	// outcomeStopsUnattended: the operator stop transaction (plan §4
	// stop_unattended; issue #319): conclude the decided item, append the
	// durable stopped transition, and raise the resume-offering notice, all
	// in the accepting transaction (applyStopUnattended).
	outcomeStopsUnattended
	// outcomeResumesUnattended: the explicit resume transaction (issue #319):
	// conclude the stopped notice and append the resumed transition in the
	// accepting transaction (applyResumeUnattended). Only this operator path
	// writes "resumed"; a restart alone never does.
	outcomeResumesUnattended
	// outcomeRecoversReview: conclude the contradiction item and append the
	// exact-row-bound recovery transition in the accepting transaction.
	outcomeRecoversReview
	// outcomeRerunsTrustEvaluation: conclude the definitive publication block
	// and enqueue the exact-command-bound reevaluation intent in the accepting
	// transaction.
	outcomeRerunsTrustEvaluation
	// outcomeAdoptsReviewConfiguration: conclude the review_configuration item
	// and append the exact-row, profile-supersession-bound configuration
	// recovery transition in the accepting transaction.
	outcomeAdoptsReviewConfiguration
	// outcomeResolvesReenrollment: conclude the revoked-identity marker and
	// append its latest-verified-operation-bound recovery transition.
	outcomeResolvesReenrollment
	// outcomeDeclaresHostLost: set the host's lost condition and conclude the
	// notice with its binding kept (issue #2167; applyDeclareHostLost).
	outcomeDeclaresHostLost
	// Finding-adjudication outcomes validate the typed choice against the
	// displayed binding before concluding the item.
	outcomeAcceptsRecommendedRoute
	outcomeChoosesAlternativeRoute
	outcomeAdjudicatesFindings
	// Proposal outcomes own the instance ledger and exact proposal digest.
	outcomeStartsProposal
	outcomeRevisesAndStartsProposal
	outcomeDeclinesProposal
	outcomeSnoozesProposal
	// Answer-and-retry and return-to-agent conclude their carrier as
	// superseded; the engine consumes the authenticated command as recorded
	// input and creates the next invocation exactly once.
	outcomeAnswersAndRetries
	outcomeReturnsToAgent
	// outcomeRetriesWithCapabilities validates the selected manifest against
	// the displayed offer and concludes the carrier as superseded. The engine
	// consumes the durable command into a new production attempt.
	outcomeRetriesWithCapabilities
	// outcomeRetriesWithAlternateAgent validates the chosen agent against the
	// card's offers, records the choice after re-deriving its rule, and
	// concludes the carrier as superseded. The engine consumes the record
	// into a new production attempt.
	outcomeRetriesWithAlternateAgent
	outcomeRunsDoctor
)

// decisionOutcome resolves an action's outcome with the deciding item's type in
// hand. Only approve is genuinely type-dependent: on an effect_proposal it
// records an approval binding through the proposal start path, whereas on every
// other type it merely concludes the item with no ledger row. Every other
// action, including approve_with_changes, decline, and snooze, resolves by
// action alone (approve_with_changes is offered only by effect_proposal).
func decisionOutcome(itemType domain.AttentionType, action domain.Action) (domain.ItemStatus, outcomeKind) {
	if itemType == domain.AttentionEffectProposal && action == domain.ActionApprove {
		return domain.StatusResolved, outcomeStartsProposal
	}
	return actionOutcome(action)
}

// validateFailureRetry holds a retry on an execution failure card to what
// its reconciler can act on (#3440). Each retry reconciler writes the
// command id into the new attempt's reason, which must be trimmed, so an
// untrimmed id would be accepted, then fail every reconcile pass and stop
// dispatch. A plain Retry carries no message, and on a card other than an
// operator feedback card the stored facts must still offer it, so a card
// written before #3440 that lists Retry authorizes nothing.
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

// requireFailureRetryTaskNotStopped re-checks the task's cancellation on every
// new retry command against an execution_failure card (#3566). Any Stop state
// (requested, confirmed, or failed_to_stop) fences new starts on the task, so
// accepting a retry would resolve the card with nothing able to run. A run
// with no task has no Stop.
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

// actionOutcome maps an action to what its acceptance does, following plan
// §4. Concluding actions are the parameterless decisions whose whole accepted
// effect is the status flip plus the durable record (downstream reactions are
// the Wave 2 engine's, the issue's own deferral). Record-only actions have no
// item effect by design: open_pr is navigation, not resolution; acknowledge
// means seen, never resolved; mark_seen decides nothing; inspect_trust_failure
// is navigation. run_doctor makes the existing diagnostic schedule due while
// leaving a system_health item blocking until the diagnostic clears.
// Stop/resume of unattended operation conclude the decided
// item and append the durable operating transition in the accepting
// transaction (issue #319; applyStopUnattended, applyResumeUnattended).
// Recover review similarly concludes its carrier and appends the command-backed
// exact-row transition (issue #580; applyReviewRecovery). Rerun trust
// evaluation concludes a definitive publication block and enqueues the
// command-bound reevaluation intent (issue #419; applyRerunTrustEvaluation).
// Discuss runs the conversation transaction (plan §5.14
// discuss semantics; applyDiscuss). The only pending action is
// convert_to_policy: it carries decision parameters DecisionPayload has no
// field for, so Submit rejects it before any transaction rather than record
// a command whose effect would be silently dropped. A behaviour switch, no
// default, so a new Action member must declare its outcome here.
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
		// approve_with_changes revises an effect proposal exactly as
		// start_with_changes revises a task proposal: only an effect_proposal item
		// offers it, so the outcome is safe to fix by action alone.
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
	// Invalid zero value: unreachable past NewCommand's validation and
	// PutCommand's offered-action gate.
	return "", outcomeRecords
}
