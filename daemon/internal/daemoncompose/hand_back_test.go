package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const handBackTestLabel = "needs rework"

// staticHandBackLabel names label for every project.
func staticHandBackLabel(label string) publish.HandBackLabelLookup {
	return func(context.Context, *store.ReadTx, domain.ProjectID) (string, error) { return label, nil }
}

// handBackTestMergeBase is the merge base the fake forge reports for the
// handed-back head: not the base the last review used, as after a rebase.
var handBackTestMergeBase = strings.Repeat("e", 40)

// handBackReconciler observes reentryReadyItem's pull request open on the
// head the lander pushed, with labels, and the maintainer's conversation
// comment on that head when comment is set.
func handBackReconciler(st *store.Store, labels []string, comment bool) (*ActiveResourceReconciler, *[]string) {
	activity := publish.PullReviewObservation{}
	if comment {
		activity.ConversationComments = []publish.PullConversationComment{
			conversationComment(600200, externalTestMaintainerID, externalTestMaintainerLogin,
				"Handed back: the rebase broke the build.", activeResourceTestTime),
		}
	}
	reconciler := conversationReconciler(st, staticReview(activity), &fakeAppBotIdentity{id: conversationTestBotID})
	reconciler.Pull = func(context.Context, string, int) (publish.PullObservation, error) {
		observed := exactPull("open", false)
		observed.HeadSHA = reentryTestNewHead
		observed.Labels = labels
		return observed, nil
	}
	reconciler.handBackLabels = staticHandBackLabel(handBackTestLabel)
	var reads []string
	reconciler.mergeBase = func(_ context.Context, repo, baseRef, head string) (string, error) {
		reads = append(reads, repo+" "+baseRef+"..."+head)
		return handBackTestMergeBase, nil
	}
	return &reconciler, &reads
}

// TestActiveResourceStartsHandBackCycle proves a labeled pull request's new
// head supersedes the ready item without starting a head_changed re-entry,
// and the maintainer's comment on that head, read on the next pass, seals a
// hand_back authority that adopts the head at its merge base with the target,
// read from the forge once, and queues the cycle's task. A later pass starts
// no second cycle (issue #3160).
func TestActiveResourceStartsHandBackCycle(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-start")
	armActiveTestSchedules(t, st, item)
	profile := activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, reads := handBackReconciler(st, []string{"bug", handBackTestLabel}, true)

	reconcileClean(t, reconciler, "first pass")
	got := readActiveItem(t, st, item.ID)
	if got.Status != domain.StatusSuperseded || got.ReadinessInvalidation == nil ||
		got.ReadinessInvalidation.Reason != domain.ReadinessInvalidationHeadChanged {
		t.Fatalf("ready item = status %s invalidation %+v; want superseded on the head change",
			got.Status, got.ReadinessInvalidation)
	}
	assertNoReentry(t, st, *item.Subject.RunID)
	reconcileClean(t, reconciler, "second pass")
	successor, queued := readReentry(t, st, *item.Subject.RunID)
	if successor == nil || !queued {
		t.Fatalf("cycle = authority %+v, task queued %t; want both", successor, queued)
	}
	if successor.Version != domain.PublicationHandBackVersion || !successor.HandsBack() ||
		successor.PredecessorItemID != item.ID || successor.PriorReviewInvocationID != reentryTestReviewID ||
		successor.Reentry.BaseSHA != handBackTestMergeBase || successor.Reentry.HeadSHA != reentryTestNewHead ||
		successor.AdmittingProfileDigest != profile.ProfileDigest {
		t.Fatalf("authority = %+v (re-entry %+v); want a hand_back cycle on the new head at its merge base",
			successor, successor.Reentry)
	}
	want := "owner/repo main..." + reentryTestNewHead
	if len(*reads) != 1 || (*reads)[0] != want {
		t.Fatalf("merge-base reads = %q, want one of %q", *reads, want)
	}

	started := readRevision(t, st)
	reconcileClean(t, reconciler, "third pass")
	if got := readRevision(t, st); got != started {
		t.Fatalf("a pass after the cycle started moved the revision %d to %d", started, got)
	}
	if len(*reads) != 1 {
		t.Fatalf("a pass with no cycle due read the merge base again: %q", *reads)
	}
}

// TestActiveResourceHandBackReadsTheRunsProjectLabel: the label that marks
// a hand-back is the one the run's project names (#3209). While only another
// project names the label on the pull request, its head change is an
// ordinary one: no hand-back cycle starts and no merge base is read.
func TestActiveResourceHandBackReadsTheRunsProjectLabel(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-other-project")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, reads := handBackReconciler(st, []string{handBackTestLabel}, true)
	reconciler.handBackLabels = func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) (string, error) {
		if project == "project-other" {
			return handBackTestLabel, nil
		}
		return "", nil
	}

	reconcileClean(t, reconciler, "first pass")
	reconcileClean(t, reconciler, "second pass")
	if successor, _ := readReentry(t, st, *item.Subject.RunID); successor != nil && successor.HandsBack() {
		t.Fatalf("cycle = %+v; want no hand-back for a label only another project names", successor)
	}
	if len(*reads) != 0 {
		t.Fatalf("merge-base reads = %q, want none", *reads)
	}
}

// TestActiveResourceHandBackWaitsForAComment proves a labeled pull request
// whose head moved starts nothing until an admitted account comments: the
// head change supersedes the ready item, as any head change does, but starts
// no head_changed re-entry, which the hand-back cycle would replace.
func TestActiveResourceHandBackWaitsForAComment(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-wait")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, reads := handBackReconciler(st, []string{handBackTestLabel}, false)

	reconcileClean(t, reconciler, "first pass")
	reconcileClean(t, reconciler, "second pass")
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusSuperseded {
		t.Fatalf("ready item = status %s; want superseded on the head change", got.Status)
	}
	assertNoReentry(t, st, *item.Subject.RunID)
	if len(*reads) != 0 {
		t.Fatalf("merge base read with no cycle due: %q", *reads)
	}
}

// TestActiveResourceHandBackNeedsTheLabel proves the same comment on an
// unlabeled pull request starts no hand-back cycle: the moved head starts
// the ordinary head_changed re-entry instead.
func TestActiveResourceHandBackNeedsTheLabel(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-unlabeled")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, reads := handBackReconciler(st, []string{"bug"}, true)

	if _, err := reconciler.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertReentryStarted(t, st, item, domain.ReadinessInvalidationHeadChanged, reentryTestBase, reentryTestNewHead)
	if len(*reads) != 0 {
		t.Fatalf("merge base read for an unlabeled pull request: %q", *reads)
	}
}

// handBackNotices returns every hand_back_comment_missing notice, in any
// status.
func handBackNotices(t *testing.T, st *store.Store) []domain.AttentionItem {
	t.Helper()
	var snapshots []store.Snapshotted[domain.AttentionItem]
	if err := st.Read(context.Background(), func(tx *store.ReadTx) (err error) {
		snapshots, err = tx.ListAttentionItems(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var notices []domain.AttentionItem
	for _, snapshot := range snapshots {
		if item := snapshot.Value; item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == handBackCommentMissingCode {
			notices = append(notices, item)
		}
	}
	return notices
}

// assertHandBackNotice requires exactly one notice and that it is open on
// head, observed through ready, with a reason that names the pull request,
// the head, and what is missing.
func assertHandBackNotice(t *testing.T, st *store.Store, ready domain.ItemID, head, missing string) {
	t.Helper()
	notices := handBackNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("hand-back notices = %#v, want one", notices)
	}
	got := notices[0]
	if got.ID != handBackWaitItemID(ready, head) || got.Status != domain.StatusOpen ||
		got.Type != domain.AttentionSystemHealth || got.Subject.Type != domain.SubjectSystem ||
		got.Posture == nil || *got.Posture != domain.HealthPostureAdvisory ||
		got.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone {
		t.Fatalf("hand-back notice = %#v, want an open advisory system notice for %s on %s", got, ready, head)
	}
	for _, want := range []string{"owner/repo#450", head, missing} {
		if !strings.Contains(got.Reason, want) {
			t.Fatalf("hand-back notice reason = %q, want it to name %q", got.Reason, want)
		}
	}
}

func assertHandBackNoticeResolved(t *testing.T, st *store.Store, id domain.ItemID) {
	t.Helper()
	if got := readActiveItem(t, st, id); got.Status != domain.StatusResolved {
		t.Fatalf("hand-back notice %s = status %s, want resolved", id, got.Status)
	}
}

// TestActiveResourceHandBackRaisesCommentNotice proves a labeled pull
// request whose moved head no one commented on raises one advisory notice
// on the second pass that sees it wait, through the concluded ready item,
// raises nothing more while it still waits, and resolves it when the label
// comes off (issue #3192).
func TestActiveResourceHandBackRaisesCommentNotice(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-notice")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)

	reconcileClean(t, reconciler, "pass that supersedes")
	reconcileClean(t, reconciler, "first waiting pass")
	if notices := handBackNotices(t, st); len(notices) != 0 {
		t.Fatalf("first waiting pass raised %#v, want nothing yet", notices)
	}
	reconcileClean(t, reconciler, "second waiting pass")
	assertHandBackNotice(t, st, item.ID, reentryTestNewHead, "No one has commented on this head.")
	raised := readRevision(t, st)
	reconcileClean(t, reconciler, "third waiting pass")
	if got := readRevision(t, st); got != raised || len(handBackNotices(t, st)) != 1 {
		t.Fatalf("a pass that still waits moved the revision %d to %d or raised another notice", raised, got)
	}
	assertNoReentry(t, st, *item.Subject.RunID)

	reconciler.Pull = func(context.Context, string, int) (publish.PullObservation, error) {
		observed := exactPull("open", false)
		observed.HeadSHA = reentryTestNewHead
		return observed, nil
	}
	reconcileClean(t, reconciler, "pass with the label off")
	assertHandBackNoticeResolved(t, st, handBackWaitItemID(item.ID, reentryTestNewHead))
	assertNoReentry(t, st, *item.Subject.RunID)

	// After the daemon resolves an unacknowledged notice, the label put back
	// on the same head raises a repeat notice under "-2" on the second pass
	// and keeps it open without further writes (issue #3387).
	relabeled, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
	relabeled.projects = reconciler.projects
	reconcileClean(t, relabeled, "first pass with the label back")
	if notices := handBackNotices(t, st); len(notices) != 1 || notices[0].Status != domain.StatusResolved {
		t.Fatalf("first relabeled pass = %#v, want only the resolved notice", notices)
	}
	reconcileClean(t, relabeled, "second pass with the label back")
	firstID := handBackWaitItemID(item.ID, reentryTestNewHead)
	secondID := domain.ItemID(string(firstID) + "-2")
	if notices := handBackNotices(t, st); len(notices) != 2 {
		t.Fatalf("hand-back notices = %#v, want two", notices)
	}
	assertHandBackNoticeResolved(t, st, firstID)
	second := readActiveItem(t, st, secondID)
	if second.Status != domain.StatusOpen || second.Type != domain.AttentionSystemHealth {
		t.Fatalf("repeat notice = %#v, want an open system health notice", second)
	}
	raisedAgain := readRevision(t, st)
	reconcileClean(t, relabeled, "third pass with the label back")
	if got := readRevision(t, st); got != raisedAgain || len(handBackNotices(t, st)) != 2 {
		t.Fatalf("third relabeled pass moved revision %d to %d or changed notices %#v",
			raisedAgain, got, handBackNotices(t, st))
	}
}

// TestActiveResourceHandBackNoNoticeWhileACycleRuns proves a labeled head
// with no comment raises no notice while another cycle's task still acts
// for the run: here an external review cycle the maintainer's inline
// comments on the published head started before the lander pushed.
func TestActiveResourceHandBackNoNoticeWhileACycleRuns(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-cycle-running")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	review := externalReentryReconciler(st, staticReview(externalReentryActivity()))
	reconcileClean(t, &review, "pass that starts the external review cycle")
	if successor, queued := readReentry(t, st, *item.Subject.RunID); successor == nil || !queued ||
		successor.HandsBack() {
		t.Fatalf("cycle = authority %+v, task queued %t; want a queued external review cycle", successor, queued)
	}

	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
	for _, step := range []string{"first labeled pass", "second labeled pass", "third labeled pass"} {
		reconcileClean(t, reconciler, step)
	}
	if notices := handBackNotices(t, st); len(notices) != 0 {
		t.Fatalf("hand-back notices = %#v, want none while a cycle runs", notices)
	}
}

// TestActiveResourceHandBackNoticeNamesUnlistedCommenters proves the notice
// names an account that commented but is not on the allowlist, and that
// the admitted maintainer's comment, which starts the cycle, resolves it.
func TestActiveResourceHandBackNoticeNamesUnlistedCommenters(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-unlisted")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
	stranger := conversationComment(600300, 4999, "lander-bot", "Handed back: CI is red.", activeResourceTestTime)
	reconciler.Review = staticReview(publish.PullReviewObservation{
		ConversationComments: []publish.PullConversationComment{stranger},
	})

	for _, step := range []string{"pass that supersedes", "first waiting pass", "second waiting pass"} {
		reconcileClean(t, reconciler, step)
	}
	assertHandBackNotice(t, st, item.ID, reentryTestNewHead,
		"Comments from lander-bot are from accounts the trust profile's external-reviewer allowlist does not admit to drive a round.")
	assertNoReentry(t, st, *item.Subject.RunID)

	reconciler.Review = staticReview(publish.PullReviewObservation{
		ConversationComments: []publish.PullConversationComment{stranger, conversationComment(
			600301, externalTestMaintainerID, externalTestMaintainerLogin,
			"Handed back: the rebase broke the build.", activeResourceTestTime.Add(time.Minute))},
	})
	reconcileClean(t, reconciler, "pass with the maintainer's comment")
	if successor, queued := readReentry(t, st, *item.Subject.RunID); successor == nil || !queued ||
		!successor.HandsBack() {
		t.Fatalf("cycle = authority %+v, task queued %t; want a hand_back cycle", successor, queued)
	}
	assertHandBackNoticeResolved(t, st, handBackWaitItemID(item.ID, reentryTestNewHead))
}

// TestActiveResourceHandBackNoticeOnTheReadyHead proves a labeled pull
// request whose head did not move raises the notice through its open ready
// item, that the head moving on resolves it, and that the pull request
// closing resolves the new head's notice.
func TestActiveResourceHandBackNoticeOnTheReadyHead(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-ready-head")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
	pullOn := func(state, head string) {
		reconciler.Pull = func(context.Context, string, int) (publish.PullObservation, error) {
			observed := exactPull(state, false)
			observed.HeadSHA = head
			observed.Labels = []string{handBackTestLabel}
			return observed, nil
		}
	}

	pullOn("open", reentryTestHead)
	reconcileClean(t, reconciler, "first waiting pass")
	reconcileClean(t, reconciler, "second waiting pass")
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
		t.Fatalf("ready item = status %s, want open on its own head", got.Status)
	}
	assertHandBackNotice(t, st, item.ID, reentryTestHead, "No one has commented on this head.")

	pullOn("open", reentryTestNewHead)
	reconcileClean(t, reconciler, "pass that sees the head move")
	assertHandBackNoticeResolved(t, st, handBackWaitItemID(item.ID, reentryTestHead))
	reconcileClean(t, reconciler, "first pass waiting on the new head")
	reconcileClean(t, reconciler, "second pass waiting on the new head")
	newHead := handBackWaitItemID(item.ID, reentryTestNewHead)
	if got := readActiveItem(t, st, newHead); got.Status != domain.StatusOpen {
		t.Fatalf("new head's notice = status %s, want open", got.Status)
	}

	pullOn("closed", reentryTestNewHead)
	reconcileClean(t, reconciler, "pass that sees the pull request closed")
	assertHandBackNoticeResolved(t, st, newHead)
}

// TestActiveResourceHandBackAdmittedCommentRaisesNoNotice proves an admitted
// comment on the head raises no notice though the cycle it makes due cannot
// start: the comment is there, and the refusal is reported on its own.
func TestActiveResourceHandBackAdmittedCommentRaisesNoNotice(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-not-ready")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, true)
	reconciler.readinessGate = func(context.Context, *store.ReadTx, domain.ProjectID) error {
		return fmt.Errorf("fixture: %w", domain.ErrProjectNotReady)
	}

	reconcileClean(t, reconciler, "pass that supersedes")
	for _, step := range []string{"first refused pass", "second refused pass", "third refused pass"} {
		result, err := reconciler.Reconcile(context.Background())
		if err != nil || len(result.Failures) != 1 || !errors.Is(result.Failures[0], domain.ErrProjectNotReady) {
			t.Fatalf("%s: Reconcile = %+v, %v; want the readiness refusal alone", step, result, err)
		}
	}
	if notices := handBackNotices(t, st); len(notices) != 0 {
		t.Fatalf("hand-back notices = %#v, want none with an admitted comment", notices)
	}
	assertNoReentry(t, st, *item.Subject.RunID)
}

// TestActiveResourceHandBackAcknowledgedNoticeSuppressesRepeat proves an
// acknowledge command stored on an open notice before the daemon resolves it
// keeps a later relabel of the same head from raising a repeat notice
// (issue #3387).
func TestActiveResourceHandBackAcknowledgedNoticeSuppressesRepeat(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-hand-back-acked")
	armActiveTestSchedules(t, st, item)
	activateExternalTestProfile(t, st, activeResourceTestTime.Add(-time.Hour), externalTestMaintainer())
	reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)

	for _, step := range []string{"pass that supersedes", "first waiting pass", "second waiting pass"} {
		reconcileClean(t, reconciler, step)
	}
	noticeID := handBackWaitItemID(item.ID, reentryTestNewHead)
	notice := readActiveItem(t, st, noticeID)
	if notice.Status != domain.StatusOpen {
		t.Fatalf("notice = %#v, want open", notice)
	}
	var entityVersion int64
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		_, snap, err := tx.GetAttentionItemSnapshot(context.Background(), noticeID)
		entityVersion = snap.EntityVersion
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.PutDevice(context.Background(), domain.Device{
			ID: "device-1", DisplayName: "test device",
			Status: domain.DeviceActive, PairedAt: activeResourceTestTime,
		})
	}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	service := signet.NewService(st, signet.WithClock(func() time.Time { return activeResourceTestTime }))
	if _, err := service.Submit(context.Background(), signet.ClientCommand{
		CommandID: "cmd-ack-hand-back", DeviceID: "device-1", ExpectedEntityVersion: entityVersion,
		Payload: signet.DecisionPayload{
			ItemID: notice.ID, Action: domain.ActionAcknowledge, ItemVersion: notice.ItemVersion,
		},
	}); err != nil {
		t.Fatalf("Submit(acknowledge): %v", err)
	}
	if got := readActiveItem(t, st, noticeID); got.Status != domain.StatusOpen {
		t.Fatalf("acknowledged notice = status %s, want still open", got.Status)
	}

	reconciler.Pull = func(context.Context, string, int) (publish.PullObservation, error) {
		observed := exactPull("open", false)
		observed.HeadSHA = reentryTestNewHead
		return observed, nil
	}
	reconcileClean(t, reconciler, "pass with the label off")
	assertHandBackNoticeResolved(t, st, noticeID)

	relabeled, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
	relabeled.projects = reconciler.projects
	reconcileClean(t, relabeled, "first pass with the label back")
	reconcileClean(t, relabeled, "second pass with the label back")
	if notices := handBackNotices(t, st); len(notices) != 1 || notices[0].ID != noticeID ||
		notices[0].Status != domain.StatusResolved {
		t.Fatalf("hand-back notices = %#v, want only the acknowledged resolved notice", notices)
	}
}

// TestConvergeHandBackWaitAnsweredReason proves a gap whose comments an
// earlier cycle already answered explains that a new comment from an
// admitted account is needed instead of saying no one commented, both alone
// and alongside unlisted commenters (issue #3387).
func TestConvergeHandBackWaitAnsweredReason(t *testing.T) {
	t.Parallel()
	const answeredSentence = "An earlier cycle already answered comments on this head; a new comment from an admitted account is needed to start another."
	for _, tc := range []struct {
		name       string
		runID      domain.RunID
		commenters []string
		want       []string
	}{
		{
			name:  "answered_only",
			runID: "run-hand-back-answered-only",
			want:  []string{"owner/repo#450", reentryTestNewHead, answeredSentence},
		},
		{
			name:       "answered_and_unlisted",
			runID:      "run-hand-back-answered-unlisted",
			commenters: []string{"lander-bot"},
			want: []string{
				"owner/repo#450",
				reentryTestNewHead,
				answeredSentence,
				"Comments from lander-bot are from accounts the trust profile's external-reviewer allowlist does not admit to drive a round.",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := schedTestStore(t)
			item := reentryReadyItem(t, st, tc.runID)
			reconciler, _ := handBackReconciler(st, []string{handBackTestLabel}, false)
			gap := &engine.HandBackWait{
				Repo: "owner/repo", PRNumber: 450, HeadSHA: reentryTestNewHead,
				Commenters: tc.commenters, Answered: true,
			}
			listSnapshots := func() []store.Snapshotted[domain.AttentionItem] {
				t.Helper()
				var snapshots []store.Snapshotted[domain.AttentionItem]
				if err := st.Read(context.Background(), func(tx *store.ReadTx) (err error) {
					snapshots, err = tx.ListAttentionItems(context.Background())
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return snapshots
			}

			if err := reconciler.convergeHandBackWait(context.Background(), listSnapshots(), item, gap); err != nil {
				t.Fatalf("first converge: %v", err)
			}
			if notices := handBackNotices(t, st); len(notices) != 0 {
				t.Fatalf("first pass raised %#v, want grace pass", notices)
			}
			if err := reconciler.convergeHandBackWait(context.Background(), listSnapshots(), item, gap); err != nil {
				t.Fatalf("second converge: %v", err)
			}
			notices := handBackNotices(t, st)
			if len(notices) != 1 || notices[0].Status != domain.StatusOpen {
				t.Fatalf("hand-back notices = %#v, want one open notice", notices)
			}
			reason := notices[0].Reason
			for _, want := range tc.want {
				if !strings.Contains(reason, want) {
					t.Fatalf("reason = %q, want it to contain %q", reason, want)
				}
			}
			if strings.Contains(reason, "No one has commented on this head.") {
				t.Fatalf("reason = %q, must not say no one commented", reason)
			}
		})
	}
}

func TestHandBackLabelLookupNamesNoLabelForARefusedProject(t *testing.T) {
	t.Parallel()
	refused := func(context.Context, *store.ReadTx, domain.ProjectID) (engine.ProjectAuthority, error) {
		return engine.ProjectAuthority{HandBackLabel: handBackTestLabel},
			errors.Join(engine.ErrProjectSettingsRefused, errors.New("allowed paths too broad"))
	}
	if label, err := handBackLabelLookup(refused)(t.Context(), nil, "project-a"); label != "" || err != nil {
		t.Fatalf("refused project: label %q, err %v; want no label and no error", label, err)
	}
	unreadable := errors.New("disk I/O error")
	failing := func(context.Context, *store.ReadTx, domain.ProjectID) (engine.ProjectAuthority, error) {
		return engine.ProjectAuthority{}, unreadable
	}
	if _, err := handBackLabelLookup(failing)(t.Context(), nil, "project-a"); !errors.Is(err, unreadable) {
		t.Fatalf("read failure: err %v, want it returned", err)
	}
}
