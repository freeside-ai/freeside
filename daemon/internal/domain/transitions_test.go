package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

func TestValidateRunTransition(t *testing.T) {
	if err := domain.ValidateRunTransition(validRun(), appendedRun()); err != nil {
		t.Fatalf("appending an attempt rejected: %v", err)
	}
	if err := domain.ValidateRunTransition(validRun(), validRun()); err != nil {
		t.Fatalf("identical run rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*domain.Run)
	}{
		{"identity changes", func(r *domain.Run) { r.ID = "run-other" }},
		{"project changes", func(r *domain.Run) { r.ProjectID = "proj-other" }},
		{"spec digest changes", func(r *domain.Run) { r.SpecDigest = "sha256:other" }},
		{"policy digest changes", func(r *domain.Run) { r.PolicyDigest = "sha256:other" }},
		{"stage dropped", func(r *domain.Run) { r.Stages = nil }},
		{"stage identity changes", func(r *domain.Run) { r.Stages[0].ID = "stage-other" }},
		{"stage name changes", func(r *domain.Run) { r.Stages[0].Name = "review" }},
		{"recorded attempt changes", func(r *domain.Run) { r.Stages[0].Attempts[0].InvocationID = "inv-other" }},
		{"attempt dropped", func(r *domain.Run) { r.Stages[0].Attempts = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updated := validRun()
			tt.mutate(&updated)
			if err := domain.ValidateRunTransition(validRun(), updated); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateRunTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}

	t.Run("review recovery binding changes", func(t *testing.T) {
		oldRecovery := mustItem(t, validItemInput(domain.AttentionReviewContradiction))
		updated := validItemInput(domain.AttentionReviewContradiction)
		updated.ItemVersion = 2
		updated.ReviewRecoveryBinding.Round = 2
		if err := domain.ValidateAttentionItemTransition(oldRecovery, mustItem(t, updated)); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("ValidateAttentionItemTransition() = %v, want ErrImmutableTransition", err)
		}
	})
}

func TestRunTransitionComparesAttemptPurposeByValue(t *testing.T) {
	withPurpose := validRun()
	withPurpose.Stages[0].Attempts[0].Purpose = new(domain.AttemptPurposeFirstDraft)
	body, err := json.Marshal(withPurpose)
	if err != nil {
		t.Fatal(err)
	}
	var first, second domain.Run
	if err := json.Unmarshal(body, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &second); err != nil {
		t.Fatal(err)
	}
	if err := domain.ValidateRunTransition(first, second); err != nil {
		t.Fatalf("two decoded copies of one run: %v", err)
	}

	changed := second
	changed.Stages = []domain.Stage{second.Stages[0]}
	changed.Stages[0].Attempts = []domain.Attempt{second.Stages[0].Attempts[0]}
	changed.Stages[0].Attempts[0].Purpose = new(domain.AttemptPurposeRetry)
	if err := domain.ValidateRunTransition(first, changed); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("changed purpose = %v, want ErrImmutableTransition", err)
	}
	cleared := second
	cleared.Stages = []domain.Stage{second.Stages[0]}
	cleared.Stages[0].Attempts = []domain.Attempt{second.Stages[0].Attempts[0]}
	cleared.Stages[0].Attempts[0].Purpose = nil
	if err := domain.ValidateRunTransition(first, cleared); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("cleared purpose = %v, want ErrImmutableTransition", err)
	}

	legacy := []byte(`{"task_id":"","id":"run-1","project_id":"proj-1","spec_digest":"sha256:spec",` +
		`"policy_digest":"sha256:policy","stages":[{"id":"stage-1","run_id":"run-1","name":"implementation",` +
		`"attempts":[{"id":"attempt-1","stage_id":"stage-1","number":1,"invocation_id":"inv-1"}]}]}`)
	var old domain.Run
	if err := json.Unmarshal(legacy, &old); err != nil {
		t.Fatal(err)
	}
	if old.Stages[0].Attempts[0].Purpose != nil {
		t.Fatalf("legacy attempt purpose = %v, want none", *old.Stages[0].Attempts[0].Purpose)
	}
	if err := old.Validate(); err != nil {
		t.Fatalf("legacy run: %v", err)
	}
	appended := old
	appended.Stages = []domain.Stage{old.Stages[0]}
	appended.Stages[0].Attempts = append(slices.Clone(old.Stages[0].Attempts), domain.Attempt{
		ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2",
		Purpose: new(domain.AttemptPurposeRetry),
	})
	if err := domain.ValidateRunTransition(old, appended); err != nil {
		t.Fatalf("appending to a legacy run: %v", err)
	}
}

func TestRunTransitionRecordsBaseOnce(t *testing.T) {
	base := domain.BaseRevision{Repo: "o/r", RepositoryID: 1, BaseRef: "main", BaseSHA: "aaaa"}
	unrecorded := validRun()
	recorded := appendedRun()
	recorded.Base = new(base)
	if err := domain.ValidateRunTransition(unrecorded, recorded); err != nil {
		t.Fatalf("recording the first base: %v", err)
	}
	same := appendedRun()
	same.Base = new(base)
	if err := domain.ValidateRunTransition(recorded, same); err != nil {
		t.Fatalf("an equal copy of the recorded base: %v", err)
	}

	moved := base
	moved.BaseSHA = "bbbb"
	tests := map[string]*domain.BaseRevision{"changed": &moved, "cleared": nil}
	for name, next := range tests {
		t.Run(name, func(t *testing.T) {
			updated := appendedRun()
			updated.Base = next
			if err := domain.ValidateRunTransition(recorded, updated); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateRunTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}

	legacy := []byte(`{"id":"run-1","project_id":"proj-1","spec_digest":"sha256:spec",` +
		`"policy_digest":"sha256:policy","stages":[]}`)
	var old domain.Run
	if err := json.Unmarshal(legacy, &old); err != nil {
		t.Fatal(err)
	}
	if old.Base != nil {
		t.Fatalf("legacy run base = %+v, want none", *old.Base)
	}
	if err := old.Validate(); err != nil {
		t.Fatalf("legacy run: %v", err)
	}
}

func appendedRun() domain.Run {
	r := validRun()
	r.Stages[0].Attempts = append(r.Stages[0].Attempts,
		domain.Attempt{ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2"})
	return r
}

func TestValidateConversationTransition(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	m1 := mustMessage(t, "m1", "conv-1", domain.AuthorUser, "first", at)
	m2 := mustMessage(t, "m2", "conv-1", domain.AuthorAgent, "second", at.Add(time.Minute))

	old, _ := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}.Append(m1)
	appended, _ := old.Append(m2)
	if err := domain.ValidateConversationTransition(old, appended); err != nil {
		t.Fatalf("appending a message rejected: %v", err)
	}
	if err := domain.ValidateConversationTransition(old, old); err != nil {
		t.Fatalf("identical conversation rejected: %v", err)
	}

	t.Run("identity changes", func(t *testing.T) {
		other := domain.Conversation{ID: "conv-other", Messages: old.Messages}
		if err := domain.ValidateConversationTransition(old, other); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("changing conversation id = %v, want ErrImmutableTransition", err)
		}
	})
	t.Run("messages dropped", func(t *testing.T) {
		if err := domain.ValidateConversationTransition(appended, old); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("dropping a message = %v, want ErrImmutableTransition", err)
		}
	})
	t.Run("stored message rewritten", func(t *testing.T) {
		rewritten := domain.Conversation{ID: "conv-1", Messages: []domain.Message{old.Messages[0]}}
		rewritten.Messages[0].Body = "tampered"
		if err := domain.ValidateConversationTransition(old, rewritten); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("rewriting a stored message = %v, want ErrImmutableTransition", err)
		}
	})
	t.Run("status moves freely", func(t *testing.T) {
		waiting := old
		waiting.Status = domain.ConversationAwaitingAgent
		if err := domain.ValidateConversationTransition(old, waiting); err != nil {
			t.Fatalf("idle -> awaiting_agent rejected: %v", err)
		}
		if err := domain.ValidateConversationTransition(waiting, old); err != nil {
			t.Fatalf("awaiting_agent -> idle rejected: %v", err)
		}
	})
}

func mustMessage(t *testing.T, id domain.MessageID, conv domain.ConversationID, author domain.Author, body string, at time.Time) domain.Message {
	t.Helper()
	m, err := domain.NewMessage(id, conv, author, body, nil, at)
	if err != nil {
		t.Fatalf("NewMessage: %v", err)
	}
	return m
}

func TestValidateAttentionItemFixedBindings(t *testing.T) {
	old := mustItem(t, validItemInput(domain.AttentionSpecApproval))

	resolved := validItemInput(domain.AttentionSpecApproval)
	resolved.Status = domain.StatusResolved
	resolved.ItemVersion = 2
	if err := domain.ValidateAttentionItemTransition(old, concluded(t, mustItem(t, resolved))); err != nil {
		t.Fatalf("status transition rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*domain.AttentionItemInput)
	}{
		{"identity changes", func(in *domain.AttentionItemInput) { in.ID = "item-other" }},
		{"project changes", func(in *domain.AttentionItemInput) { in.ProjectID = "proj-other" }},
		{"type changes", func(in *domain.AttentionItemInput) { in.Type = domain.AttentionExecutionFailure }},
		{"subject id changes", func(in *domain.AttentionItemInput) { in.Subject.ID = "run-other" }},
		{"subject type changes", func(in *domain.AttentionItemInput) {
			in.Subject = domain.Subject{Type: domain.SubjectProject, ID: "proj-1"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validItemInput(domain.AttentionSpecApproval)
			in.ItemVersion = 2
			tt.mutate(&in)
			if err := domain.ValidateAttentionItemTransition(old, mustItem(t, in)); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateAttentionItemTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}

	t.Run("pull request reference changes", func(t *testing.T) {
		oldReady := mustItem(t, validItemInput(domain.AttentionReadyForFinalReview))
		updated := validItemInput(domain.AttentionReadyForFinalReview)
		updated.ItemVersion = 2
		updated.PRReference.Number++
		if err := domain.ValidateAttentionItemTransition(oldReady, mustItem(t, updated)); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("ValidateAttentionItemTransition() = %v, want ErrImmutableTransition", err)
		}
	})
}

func TestValidateAttentionItemPRReferenceAttachesOnce(t *testing.T) {
	reference := &domain.PRReference{Repo: "owner/repo", Number: 123}
	hold := func(version int, status domain.ItemStatus, ref *domain.PRReference) domain.AttentionItem {
		in := validItemInput(domain.AttentionPublishBlocked)
		in.ItemVersion = version
		in.Status = status
		in.PRReference = ref
		return concluded(t, mustItem(t, in))
	}

	t.Run("open hold gains its reference", func(t *testing.T) {
		old := hold(1, domain.StatusOpen, nil)
		if err := domain.ValidateAttentionItemTransition(old, hold(2, domain.StatusOpen, reference)); err != nil {
			t.Fatalf("none to set on an open hold = %v, want accepted", err)
		}
	})
	t.Run("set reference survives later versions", func(t *testing.T) {
		old := hold(2, domain.StatusOpen, reference)
		if err := domain.ValidateAttentionItemTransition(old, hold(3, domain.StatusResolved, reference)); err != nil {
			t.Fatalf("unchanged reference = %v, want accepted", err)
		}
	})

	rejected := []struct {
		name         string
		old, updated domain.AttentionItem
	}{
		{
			"set reference changes", hold(1, domain.StatusOpen, reference),
			hold(2, domain.StatusOpen, &domain.PRReference{Repo: "owner/repo", Number: 124}),
		},
		{"set reference is removed", hold(1, domain.StatusOpen, reference), hold(2, domain.StatusOpen, nil)},
		{
			"reference arrives with the resolution", hold(1, domain.StatusOpen, nil),
			hold(2, domain.StatusResolved, reference),
		},
		{
			"reference arrives after the resolution", hold(1, domain.StatusResolved, nil),
			hold(2, domain.StatusResolved, reference),
		},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			if err := domain.ValidateAttentionItemTransition(tt.old, tt.updated); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateAttentionItemTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}
}

func TestValidateAttentionItemStaleWrite(t *testing.T) {
	v2in := validItemInput(domain.AttentionSpecApproval)
	v2in.Status = domain.StatusResolved
	v2in.ItemVersion = 2
	old := mustItem(t, v2in)

	t.Run("older version", func(t *testing.T) {
		stale := mustItem(t, validItemInput(domain.AttentionSpecApproval))
		if err := domain.ValidateAttentionItemTransition(old, stale); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("stale v1 over v2 = %v, want ErrStaleTransition", err)
		}
	})
	t.Run("same version, changed body", func(t *testing.T) {
		sameVersion := validItemInput(domain.AttentionSpecApproval)
		sameVersion.Status = domain.StatusDismissed
		sameVersion.ItemVersion = 2
		if err := domain.ValidateAttentionItemTransition(old, mustItem(t, sameVersion)); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("same-version changed body = %v, want ErrStaleTransition", err)
		}
	})
}

func TestValidateAttentionItemTimingUpdate(t *testing.T) {
	old := mustItem(t, validItemInput(domain.AttentionSpecApproval))
	submitted := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	timing := domain.TimingSummary{DeliveryCount: 1, FirstSubmittedAt: &submitted}

	t.Run("timing alone", func(t *testing.T) {
		updated := old
		updated.Timing = timing
		if err := domain.ValidateAttentionItemTimingUpdate(old, updated); err != nil {
			t.Fatalf("timing-only update: %v", err)
		}
		if err := domain.ValidateAttentionItemTransition(old, updated); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("timing-only update as a transition = %v, want ErrStaleTransition", err)
		}
	})
	t.Run("unchanged item", func(t *testing.T) {
		if err := domain.ValidateAttentionItemTimingUpdate(old, old); err != nil {
			t.Fatalf("unchanged item: %v", err)
		}
	})
	t.Run("moved version", func(t *testing.T) {
		updated := old
		updated.Timing = timing
		updated.ItemVersion++
		if err := domain.ValidateAttentionItemTimingUpdate(old, updated); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("timing update with a moved version = %v, want ErrStaleTransition", err)
		}
	})
	t.Run("another field changed", func(t *testing.T) {
		updated := old
		updated.Timing = timing
		updated.Status = domain.StatusResolved
		if err := domain.ValidateAttentionItemTimingUpdate(old, updated); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("timing update that also resolves = %v, want ErrImmutableTransition", err)
		}
	})
}

func TestValidateAttentionItemStatusTerminality(t *testing.T) {
	for _, tc := range []struct {
		from, to domain.ItemStatus
		ok       bool
	}{
		{domain.StatusOpen, domain.StatusOpen, true},
		{domain.StatusOpen, domain.StatusResolved, true},
		{domain.StatusResolved, domain.StatusResolved, true},
		{domain.StatusResolved, domain.StatusDismissed, false},
		{domain.StatusDismissed, domain.StatusOpen, false},
		{domain.StatusResolved, domain.StatusOpen, false},
	} {
		t.Run(string(tc.from)+" to "+string(tc.to), func(t *testing.T) {
			oldIn := validItemInput(domain.AttentionSpecApproval)
			oldIn.Status = tc.from
			oldIn.ItemVersion = 2
			updatedIn := validItemInput(domain.AttentionSpecApproval)
			updatedIn.Status = tc.to
			updatedIn.ItemVersion = 3
			err := domain.ValidateAttentionItemTransition(concluded(t, mustItem(t, oldIn)), concluded(t, mustItem(t, updatedIn)))
			if tc.ok {
				if err != nil {
					t.Fatalf("legal status move rejected: %v", err)
				}
				return
			}
			if !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateAttentionItemTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}
}

func TestValidateAttentionItemFieldsImmutable(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	later := ts.Add(time.Hour)

	dismissedIn := validItemInput(domain.AttentionSpecApproval)
	dismissedIn.Status = domain.StatusDismissed
	dismissedIn.ItemVersion = 2
	decided, err := mustItem(t, dismissedIn).WithDecidedAt(ts)
	if err != nil {
		t.Fatalf("WithDecidedAt: %v", err)
	}
	decided = concluded(t, decided)

	if err := domain.ValidateAttentionItemTransition(mustItem(t, validItemInput(domain.AttentionSpecApproval)), decided); err != nil {
		t.Fatalf("stamping decided_at rejected: %v", err)
	}

	createdIn := validItemInput(domain.AttentionSpecApproval)
	createdIn.CreatedAt = &ts
	withCreated := mustItem(t, createdIn)

	readyIn := validItemInput(domain.AttentionReadyForFinalReview)
	readyIn.Readiness = &domain.ReadinessSummary{Class: domain.ReadinessReadyClean, EvaluationSetDigest: "sha256:evaluation"}
	history := validReviewYieldHistory()
	readyIn.YieldHistory = &history
	withReady := mustItem(t, readyIn)

	supIn := validItemInput(domain.AttentionSystemHealth)
	supIn.BlockingSupersession = &domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 42}
	withSup := mustItem(t, supIn)

	cases := []struct {
		name string
		old  domain.AttentionItem
		edit func(*domain.AttentionItem)
	}{
		{"erase decided_at", decided, func(i *domain.AttentionItem) { i.DecidedAt = nil }},
		{"move decided_at", decided, func(i *domain.AttentionItem) { i.DecidedAt = &later }},
		{"erase created_at", withCreated, func(i *domain.AttentionItem) { i.CreatedAt = nil }},
		{"move created_at", withCreated, func(i *domain.AttentionItem) { i.CreatedAt = &later }},
		{"backfill created_at", mustItem(t, validItemInput(domain.AttentionSpecApproval)), func(i *domain.AttentionItem) { i.CreatedAt = &ts }},
		{"remove readiness", withReady, func(i *domain.AttentionItem) { i.Readiness = nil }},
		{"replace readiness", withReady, func(i *domain.AttentionItem) {
			i.Readiness = &domain.ReadinessSummary{Class: domain.ReadinessReadyDegraded, EvaluationSetDigest: "sha256:other"}
		}},
		{"backfill readiness", mustItem(t, validItemInput(domain.AttentionReadyForFinalReview)), func(i *domain.AttentionItem) { i.Readiness = readyIn.Readiness }},
		{"remove yield history", withReady, func(i *domain.AttentionItem) { i.YieldHistory = nil }},
		{"replace yield history", withReady, func(i *domain.AttentionItem) {
			r := validReviewYieldHistory()
			r.Rounds[0].Declined = 0
			i.YieldHistory = &r
		}},
		{"backfill yield history", mustItem(t, validItemInput(domain.AttentionReadyForFinalReview)), func(i *domain.AttentionItem) { i.YieldHistory = &history }},
		{"remove supersession", withSup, func(i *domain.AttentionItem) { i.BlockingSupersession = nil }},
		{"retarget supersession", withSup, func(i *domain.AttentionItem) {
			i.BlockingSupersession = &domain.BlockingSupersession{Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 7}
		}},
		{"add supersession", mustItem(t, validItemInput(domain.AttentionSystemHealth)), func(i *domain.AttentionItem) { i.BlockingSupersession = supIn.BlockingSupersession }},
		{"change health posture", mustItem(t, validItemInput(domain.AttentionSystemHealth)), func(i *domain.AttentionItem) {
			advisory := domain.HealthPostureAdvisory
			i.Posture = &advisory
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := tc.old
			next.ItemVersion++
			tc.edit(&next)
			if err := domain.ValidateAttentionItemTransition(tc.old, next); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateAttentionItemTransition = %v, want ErrImmutableTransition", err)
			}
		})
	}
}

func concluded(t *testing.T, item domain.AttentionItem) domain.AttentionItem {
	t.Helper()
	if item.Status == domain.StatusOpen {
		return item
	}
	if item.Status == domain.StatusDismissed && item.DecidedAt == nil {
		var err error
		if item, err = item.WithDecidedAt(domaintest.ConcludedAt); err != nil {
			t.Fatalf("WithDecidedAt: %v", err)
		}
	}
	return domaintest.MustConclude(item)
}

func mustItem(t *testing.T, in domain.AttentionItemInput) domain.AttentionItem {
	t.Helper()
	item, err := domain.NewAttentionItem(in, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	return item
}

func TestValidateAttentionDeliveryLifecycle(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	accepted := at.Add(time.Minute)
	opened := at.Add(5 * time.Minute)

	submitted := domain.AttentionDelivery{
		ItemID: "item-1", DeviceID: "dev-1", Channel: "ntfy", Attempt: 1,
		SubmittedAt: at, Status: domain.DeliverySubmitted,
	}
	acceptedDelivery := submitted
	acceptedDelivery.Status = domain.DeliveryChannelAccepted
	acceptedDelivery.ChannelAcceptedAt = ptr(accepted)

	if err := domain.ValidateAttentionDeliveryTransition(submitted, acceptedDelivery); err != nil {
		t.Fatalf("advancing to channel-accepted rejected: %v", err)
	}

	openedDelivery := acceptedDelivery
	openedDelivery.Status = domain.DeliveryOpened
	openedDelivery.OpenedAt = ptr(opened)
	if err := domain.ValidateAttentionDeliveryTransition(acceptedDelivery, openedDelivery); err != nil {
		t.Fatalf("advancing to opened rejected: %v", err)
	}

	t.Run("identity changes", func(t *testing.T) {
		other := openedDelivery
		other.Attempt = 2
		if err := domain.ValidateAttentionDeliveryTransition(acceptedDelivery, other); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("changing the delivery key = %v, want ErrImmutableTransition", err)
		}
	})
	t.Run("status regresses", func(t *testing.T) {
		if err := domain.ValidateAttentionDeliveryTransition(acceptedDelivery, submitted); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("regression = %v, want ErrStaleTransition", err)
		}
	})
	t.Run("same rank does not advance", func(t *testing.T) {
		if err := domain.ValidateAttentionDeliveryTransition(submitted, submitted); !errors.Is(err, domain.ErrStaleTransition) {
			t.Fatalf("same status = %v, want ErrStaleTransition", err)
		}
	})
	t.Run("recorded receipt rewritten", func(t *testing.T) {
		rewritten := openedDelivery
		rewritten.Status = domain.DeliveryOpened
		rewritten.ChannelAcceptedAt = ptr(accepted.Add(time.Hour))
		if err := domain.ValidateAttentionDeliveryTransition(acceptedDelivery, rewritten); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Fatalf("receipt rewrite = %v, want ErrImmutableTransition", err)
		}
	})
}

func TestValidateDeviceTransition(t *testing.T) {
	paired := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	active := domain.Device{
		ID: "device-1", DisplayName: "Ben's iPhone",
		Status: domain.DeviceActive, PairedAt: paired,
		Scope: domain.DeviceScopeOperator,
	}
	revoked := active
	revoked.Status = domain.DeviceRevoked
	revoked.RevokedAt = ptr(paired.Add(time.Hour))

	renamed := active
	renamed.DisplayName = "Ben's old iPhone"
	if err := domain.ValidateDeviceTransition(active, renamed); err != nil {
		t.Fatalf("renaming rejected: %v", err)
	}
	if err := domain.ValidateDeviceTransition(active, revoked); err != nil {
		t.Fatalf("revoking an active device rejected: %v", err)
	}
	if err := domain.ValidateDeviceTransition(revoked, revoked); err != nil {
		t.Fatalf("identical revoked device rejected: %v", err)
	}

	tests := []struct {
		name string
		old  domain.Device
		new  domain.Device
	}{
		{"identity changes", active, func() domain.Device { d := active; d.ID = "device-other"; return d }()},
		{"paired_at changes", active, func() domain.Device { d := active; d.PairedAt = paired.Add(time.Minute); return d }()},
		{"revoked reactivates", revoked, active},
		{"scope changes", active, func() domain.Device { d := active; d.Scope = domain.DeviceScopeSubmitOnly; return d }()},
		{"recorded revoked_at changes", revoked, func() domain.Device {
			d := revoked
			d.RevokedAt = ptr(paired.Add(2 * time.Hour))
			return d
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := domain.ValidateDeviceTransition(tt.old, tt.new); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidateDeviceTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}
}

func TestValidatePairingCodeTransition(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fresh := domain.PairingCode{
		CodeHash: "sha256:code", CreatedAt: created, ExpiresAt: created.Add(10 * time.Minute),
		Scope: domain.DeviceScopeOperator,
	}
	consumed := fresh
	consumed.ConsumedAt = ptr(created.Add(time.Minute))
	consumed.DeviceID = ptr(domain.DeviceID("device-1"))

	if err := domain.ValidatePairingCodeTransition(fresh, consumed); err != nil {
		t.Fatalf("consuming a fresh code rejected: %v", err)
	}
	if err := domain.ValidatePairingCodeTransition(consumed, consumed); err != nil {
		t.Fatalf("identical consumed code rejected: %v", err)
	}

	tests := []struct {
		name string
		old  domain.PairingCode
		new  domain.PairingCode
	}{
		{"identity changes", fresh, func() domain.PairingCode { p := fresh; p.CodeHash = "sha256:other"; return p }()},
		{"created_at changes", fresh, func() domain.PairingCode { p := fresh; p.CreatedAt = created.Add(time.Second); return p }()},
		{"expires_at changes", fresh, func() domain.PairingCode { p := fresh; p.ExpiresAt = created.Add(time.Hour); return p }()},
		{"consumption cleared", consumed, fresh},
		{"scope changes", fresh, func() domain.PairingCode { p := fresh; p.Scope = domain.DeviceScopeSubmitOnly; return p }()},
		{"consumed_at rewritten", consumed, func() domain.PairingCode {
			p := consumed
			p.ConsumedAt = ptr(created.Add(2 * time.Minute))
			return p
		}()},
		{"re-pointed at a second device", consumed, func() domain.PairingCode {
			p := consumed
			p.DeviceID = ptr(domain.DeviceID("device-2"))
			return p
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := domain.ValidatePairingCodeTransition(tt.old, tt.new); !errors.Is(err, domain.ErrImmutableTransition) {
				t.Fatalf("ValidatePairingCodeTransition() = %v, want ErrImmutableTransition", err)
			}
		})
	}
}
