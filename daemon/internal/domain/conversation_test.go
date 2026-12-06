package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestConversationPrefixContentBindsExactMessageBytes(t *testing.T) {
	at := time.Date(2026, 7, 27, 1, 2, 3, 0, time.UTC)
	first, err := domain.NewMessage(
		"m1", "conv-1", domain.AuthorUser, "first",
		[]domain.Digest{stageDigest("a")}, at,
	)
	if err != nil {
		t.Fatal(err)
	}
	second, err := domain.NewMessage(
		"m2", "conv-1", domain.AuthorAgent, "later", nil, at.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	conversation := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}
	conversation, _ = conversation.Append(first)
	conversation, _ = conversation.Append(second)

	digest, body, err := conversation.PrefixContent(1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"body":"first"`) ||
		strings.Contains(string(body), `"body":"later"`) {
		t.Fatalf("prefix body = %s", body)
	}
	conversation.Status = domain.ConversationAwaitingAgent
	again, sameBody, err := conversation.PrefixContent(1)
	if err != nil {
		t.Fatal(err)
	}
	if again != digest || string(sameBody) != string(body) {
		t.Fatal("conversation lifecycle state changed immutable prefix content")
	}
	if _, _, err := conversation.PrefixContent(3); err == nil {
		t.Fatal("prefix beyond the recorded conversation succeeded")
	}
}

func TestMessageSequenceDaemonAssigned(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	m1, err := domain.NewMessage("m1", "conv-1", domain.AuthorUser, "hello", nil, at)
	if err != nil {
		t.Fatal(err)
	}
	if m1.Sequence != 0 {
		t.Fatalf("NewMessage produced sequence %d, want 0 (unassigned until appended)", m1.Sequence)
	}
	if m1.Attachments == nil {
		t.Error("NewMessage left attachments nil; the stored body must carry an array-shaped field")
	}
	if err := m1.Validate(); err == nil {
		t.Error("unsequenced message validated; a stored message needs a daemon-assigned sequence")
	}

	conv := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}
	conv, stamped1 := conv.Append(m1)
	if stamped1.Sequence != 1 {
		t.Fatalf("first appended sequence = %d, want 1", stamped1.Sequence)
	}

	m2, _ := domain.NewMessage("m2", "conv-1", domain.AuthorAgent, "reply", nil, at.Add(time.Minute))
	convAfter, stamped2 := conv.Append(m2)
	if stamped2.Sequence != 2 {
		t.Fatalf("second appended sequence = %d, want 2", stamped2.Sequence)
	}
	if len(conv.Messages) != 1 {
		t.Errorf("Append mutated the receiver; len = %d, want 1", len(conv.Messages))
	}
	if convAfter.Status != domain.ConversationIdle {
		t.Errorf("Append dropped status; got %q, want %q", convAfter.Status, domain.ConversationIdle)
	}
	if err := convAfter.Validate(); err != nil {
		t.Errorf("appended conversation invalid: %v", err)
	}
}

func TestNewMessageRejects(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if _, err := domain.NewMessage("m", "c", "narrator", "x", nil, at); err == nil {
		t.Error("invalid author accepted")
	}
	if _, err := domain.NewMessage("", "c", domain.AuthorUser, "x", nil, at); err == nil {
		t.Error("empty id accepted")
	}
	if _, err := domain.NewMessage("m", "c", domain.AuthorUser, "x", nil, time.Time{}); err == nil {
		t.Error("zero created_at accepted")
	}
	if _, err := domain.NewMessage("m", "c", domain.AuthorUser, "x", []domain.Digest{""}, at); !errors.Is(err, domain.ErrEmptyField) {
		t.Error("empty attachment digest accepted")
	}
	if _, err := domain.NewMessage("m", "c", domain.AuthorUser, "x", []domain.Digest{"sha256:a", "sha256:a"}, at); !errors.Is(err, domain.ErrDuplicate) {
		t.Error("duplicate attachment digest accepted")
	}
	if _, err := domain.NewMessage("m", "c", domain.AuthorUser, "x", []domain.Digest{"sha256:b", "sha256:a"}, at); err != nil {
		t.Errorf("unsorted attachments rejected: %v", err)
	}
}

func TestAppendDetachesAttachmentBackingArrays(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	caller := []domain.Digest{"sha256:a"}
	m1, err := domain.NewMessage("m1", "conv-1", domain.AuthorUser, "x", caller, at)
	if err != nil {
		t.Fatal(err)
	}
	conv, stamped1 := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}.Append(m1)

	caller[0] = "sha256:tampered"
	m1.Attachments[0] = "sha256:tampered"
	stamped1.Attachments[0] = "sha256:tampered"
	if got := conv.Messages[0].Attachments[0]; got != "sha256:a" {
		t.Fatalf("stored attachment = %q, want sha256:a (backing array shared)", got)
	}

	m2, err := domain.NewMessage("m2", "conv-1", domain.AuthorAgent, "y", nil, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	after, _ := conv.Append(m2)
	conv.Messages[0].Attachments[0] = "sha256:tampered"
	if got := after.Messages[0].Attachments[0]; got != "sha256:a" {
		t.Fatalf("appended prefix attachment = %q, want sha256:a (prefix shares backing array)", got)
	}
}

func TestConversationRejectsDuplicateMessageID(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	conv := domain.Conversation{ID: "c", Status: domain.ConversationIdle, Messages: []domain.Message{
		{ID: "m1", ConversationID: "c", Sequence: 1, Author: domain.AuthorUser, Body: "a", CreatedAt: at},
		{ID: "m1", ConversationID: "c", Sequence: 2, Author: domain.AuthorAgent, Body: "b", CreatedAt: at},
	}}
	if err := conv.Validate(); !errors.Is(err, domain.ErrDuplicate) {
		t.Fatalf("duplicate message id accepted: %v", err)
	}
}

func TestConversationStatusRequired(t *testing.T) {
	if err := (domain.Conversation{ID: "c"}).Validate(); !errors.Is(err, domain.ErrInvalidConversationStatus) {
		t.Errorf("zero-status conversation accepted: %v", err)
	}
	if err := (domain.Conversation{ID: "c", Status: "paused"}).Validate(); !errors.Is(err, domain.ErrInvalidConversationStatus) {
		t.Errorf("unknown status accepted: %v", err)
	}
	for _, s := range domain.AllConversationStatuses {
		if err := (domain.Conversation{ID: "c", Status: s}).Validate(); err != nil {
			t.Errorf("registered status %q rejected: %v", s, err)
		}
	}
}

func TestNewAgentInvocationCanonicalInputs(t *testing.T) {
	conv := domain.ConversationID("conv-1")
	fromNil, err := domain.NewAgentInvocation("inv-1", nil, &conv, 2)
	if err != nil {
		t.Fatal(err)
	}
	fromEmpty, err := domain.NewAgentInvocation("inv-1", []domain.ArtifactID{}, &conv, 2)
	if err != nil {
		t.Fatal(err)
	}
	if fromNil.InputIDs == nil {
		t.Error("constructor left InputIDs nil; the record would render input_ids null")
	}
	a, err := json.Marshal(fromNil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(fromEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Errorf("nil and empty inputs render different byte-forms:\n%s\n%s", a, b)
	}
}

func TestAgentInvocationValidate(t *testing.T) {
	conv := domain.ConversationID("conv-1")
	empty := domain.ConversationID("")
	cases := []struct {
		name string
		inv  domain.AgentInvocation
		want error
	}{
		{"inputs only", domain.AgentInvocation{ID: "inv-1", InputIDs: []domain.ArtifactID{"a", "b"}}, nil},
		{"conversation only", domain.AgentInvocation{ID: "inv-1", ConversationID: &conv, ThroughSequence: 1}, nil},
		{"inputs and conversation", domain.AgentInvocation{ID: "inv-1", InputIDs: []domain.ArtifactID{"a"}, ConversationID: &conv, ThroughSequence: 3}, nil},
		{"no id", domain.AgentInvocation{}, domain.ErrEmptyID},
		{"empty input id", domain.AgentInvocation{ID: "inv-1", InputIDs: []domain.ArtifactID{""}}, domain.ErrEmptyID},
		{"bound to nothing", domain.AgentInvocation{ID: "inv-1"}, domain.ErrUnboundInvocation},
		{"empty conversation id", domain.AgentInvocation{ID: "inv-1", ConversationID: &empty, ThroughSequence: 1}, domain.ErrEmptyID},
		{"conversation without sequence", domain.AgentInvocation{ID: "inv-1", ConversationID: &conv}, domain.ErrNonPositiveSeq},
		{"sequence without conversation", domain.AgentInvocation{ID: "inv-1", InputIDs: []domain.ArtifactID{"a"}, ThroughSequence: 2}, domain.ErrInvocationInconsistent},
	}
	for _, tc := range cases {
		err := tc.inv.Validate()
		if tc.want == nil {
			if err != nil {
				t.Errorf("%s: valid invocation rejected: %v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestComputeInputDigestAddressesInputsNotTheRecord(t *testing.T) {
	conversation := domain.ConversationID("conv-1")
	first, err := domain.NewAgentInvocation("inv-1", []domain.ArtifactID{"art-1"}, &conversation, 2)
	if err != nil {
		t.Fatalf("NewAgentInvocation: %v", err)
	}
	rerun, err := domain.NewAgentInvocation("inv-2", []domain.ArtifactID{"art-1"}, &conversation, 2)
	if err != nil {
		t.Fatalf("NewAgentInvocation: %v", err)
	}

	firstDigest, err := first.ComputeInputDigest()
	if err != nil {
		t.Fatalf("ComputeInputDigest: %v", err)
	}
	rerunDigest, err := rerun.ComputeInputDigest()
	if err != nil {
		t.Fatalf("ComputeInputDigest: %v", err)
	}
	if firstDigest != rerunDigest {
		t.Fatalf("same inputs under a new id digest to %s and %s", firstDigest, rerunDigest)
	}

	for _, tc := range []struct {
		name       string
		invocation domain.AgentInvocation
	}{
		{"other artifact", mustInvocation(t, "inv-3", []domain.ArtifactID{"art-2"}, &conversation, 2)},
		{"other prefix", mustInvocation(t, "inv-4", []domain.ArtifactID{"art-1"}, &conversation, 1)},
		{"artifacts only", mustInvocation(t, "inv-5", []domain.ArtifactID{"art-1"}, nil, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other, err := tc.invocation.ComputeInputDigest()
			if err != nil {
				t.Fatalf("ComputeInputDigest: %v", err)
			}
			if other == firstDigest {
				t.Fatalf("%s digests the same as the original binding", tc.name)
			}
		})
	}
}

func mustInvocation(
	t *testing.T, id domain.InvocationID, inputs []domain.ArtifactID,
	conversation *domain.ConversationID, through int,
) domain.AgentInvocation {
	t.Helper()
	invocation, err := domain.NewAgentInvocation(id, inputs, conversation, through)
	if err != nil {
		t.Fatalf("NewAgentInvocation: %v", err)
	}
	return invocation
}

func TestNewMessageKeepsAuthoredAttachmentOrder(t *testing.T) {
	authored := []domain.Digest{stageDigest("b"), stageDigest("a")}
	m, err := domain.NewMessage("m1", "conv-1", domain.AuthorUser, "see both", authored,
		time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Attachments, []domain.Digest{stageDigest("b"), stageDigest("a")}) {
		t.Fatalf("Attachments = %v, want authored order", m.Attachments)
	}
}

func TestConversationOwnsItsContiguousSequence(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	stray, err := domain.NewMessage("m1", "conv-other", domain.AuthorUser, "hello", nil, at)
	if err != nil {
		t.Fatal(err)
	}
	second, err := domain.NewMessage("m2", "conv-1", domain.AuthorAgent, "hi", nil, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	conversation := domain.Conversation{ID: "conv-1", Status: domain.ConversationIdle}
	conversation, stamped := conversation.Append(stray)
	conversation, _ = conversation.Append(second)
	if stamped.ConversationID != "conv-1" || conversation.Messages[0].ConversationID != "conv-1" {
		t.Fatalf("appended message conversation = %q, stored %q", stamped.ConversationID, conversation.Messages[0].ConversationID)
	}
	if err := conversation.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func([]domain.Message) []domain.Message
		want error
	}{
		{"sequence gap", func(m []domain.Message) []domain.Message { m[1].Sequence = 3; return m }, domain.ErrNonPositiveSeq},
		{"first sequence after 1", func(m []domain.Message) []domain.Message { m[1].Sequence = 2; return m[1:] }, domain.ErrNonPositiveSeq},
		{"foreign message", func(m []domain.Message) []domain.Message { m[0].ConversationID = "conv-2"; return m }, domain.ErrEmptyID},
	} {
		broken := conversation
		broken.Messages = tc.edit(slices.Clone(conversation.Messages))
		if err := broken.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestAgentInvocationInputsAreDetachedAndOrdered(t *testing.T) {
	inputs := []domain.ArtifactID{"art-1", "art-2"}
	forward := mustInvocation(t, "inv-1", inputs, nil, 0)
	inputs[0] = "art-x"
	if !slices.Equal(forward.InputIDs, []domain.ArtifactID{"art-1", "art-2"}) {
		t.Fatalf("InputIDs after the caller reused its array = %v", forward.InputIDs)
	}
	reversed := mustInvocation(t, "inv-1", []domain.ArtifactID{"art-2", "art-1"}, nil, 0)
	forwardDigest, err := forward.ComputeInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	reversedDigest, err := reversed.ComputeInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	if forwardDigest == reversedDigest {
		t.Fatal("reordered inputs digest the same")
	}
}
