package signet_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const claimedIssue = "https://github.com/owner/repo/issues/7"

type fakeSubmissionCheck struct {
	refusal error
	calls   int
}

func (c *fakeSubmissionCheck) check(_ context.Context, in signet.PendingSubmission) error {
	c.calls++
	if in.ProjectID != "project-1" || string(in.Source) != claimedIssue {
		return errors.New("checked another submission")
	}
	return c.refusal
}

func TestSubmitTaskCommandRefusesAClaimedIssueUntilItsClaimEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	link := claimedIssue + "#issuecomment-3"
	check := &fakeSubmissionCheck{refusal: &signet.IssueClaimedError{Issue: claimedIssue, Holder: "hand-run session", Link: link}}
	submitter := &fakeTaskSubmitter{}
	service, st := newSubmitTaskService(t, submitter, domain.DeviceActive, signet.WithSubmissionCheck(check.check))
	command := submitTaskCommand("cmd-1", claimedIssue, "")

	if _, err := service.Submit(ctx, command); !errors.Is(err, signet.ErrIssueClaimed) || !strings.Contains(err.Error(), link) {
		t.Fatalf("submit while claimed = %v, want a refusal linking the claim", err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSubmission(ctx, "cmd-1")
		return err
	}); !errors.Is(err, store.ErrNotFound) || submitter.calls != 0 {
		t.Fatalf("refused submission = %v after %d submitter calls, want no record", err, submitter.calls)
	}

	check.refusal = nil
	accepted, err := service.Submit(ctx, command)
	if err != nil {
		t.Fatalf("submit once released: %v", err)
	}
	check.refusal = &signet.IssueClaimUncheckedError{Issue: claimedIssue, Cause: errors.New("GitHub is down")}
	calls := check.calls
	replay, err := service.Submit(ctx, command)
	if err != nil || !reflect.DeepEqual(replay, accepted) || check.calls != calls {
		t.Fatalf("replay = %+v, %v after %d checks; want %+v without a check", replay, err, check.calls-calls, accepted)
	}
}

func TestSubmitTaskCommandChecksClaimsOnlyForADeviceThatMaySubmit(t *testing.T) {
	t.Parallel()
	check := &fakeSubmissionCheck{refusal: signet.ErrIssueClaimed}
	service, _ := newSubmitTaskService(t, &fakeTaskSubmitter{}, domain.DeviceRevoked, signet.WithSubmissionCheck(check.check))
	if _, err := service.Submit(t.Context(), submitTaskCommand("cmd-1", claimedIssue, "")); !errors.Is(err, signet.ErrDeviceNotActive) ||
		check.calls != 0 {
		t.Fatalf("revoked device = %v after %d checks, want ErrDeviceNotActive without a check", err, check.calls)
	}
}

func TestIssueClaimedErrorPrintsAnUntrustedHolderSafely(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 12, 6, 18, 30, 0, 0, time.UTC)
	refusal := &signet.IssueClaimedError{
		Issue: claimedIssue, Holder: "run\x1b[31m\u202e\n" + strings.Repeat("é", 400), ExpiresAt: &expires, Link: "LINK",
	}
	got := refusal.Error()
	if strings.ContainsAny(got, "\x1b\u202e\n") || len(got) > 400 ||
		!strings.HasPrefix(got, "issue "+claimedIssue+" is already claimed by run [31m é") ||
		!strings.HasSuffix(got, "é... until 2026-12-06T18:30Z: LINK") {
		t.Fatalf("message = %q", got)
	}
}
