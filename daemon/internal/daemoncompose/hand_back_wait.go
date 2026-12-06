package daemoncompose

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const handBackCommentMissingCode = "hand_back_comment_missing"

func handBackWaitPrefix(ready domain.ItemID) string {
	digest := sha256.Sum256([]byte(ready))
	return fmt.Sprintf("hand-back-comment-missing-%x-", digest[:])
}

func handBackWaitItemID(ready domain.ItemID, head string) domain.ItemID {
	return domain.ItemID(handBackWaitPrefix(ready) + head)
}

func handBackWaitMatches(id, base domain.ItemID) bool {
	if id == base {
		return true
	}
	suffix, ok := strings.CutPrefix(string(id), string(base)+"-")
	if !ok || suffix == "" {
		return false
	}
	for i := range len(suffix) {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func (r *ActiveResourceReconciler) convergeHandBackWait(
	ctx context.Context, snapshots []store.Snapshotted[domain.AttentionItem],
	ready domain.AttentionItem, gap *engine.HandBackWait,
) error {
	persists := false
	var baseID domain.ItemID
	if gap == nil {
		delete(r.handBackGapSeen, ready.ID)
	} else {
		baseID = handBackWaitItemID(ready.ID, gap.HeadSHA)
		persists = r.handBackGapSeen[ready.ID] == gap.HeadSHA
		if r.handBackGapSeen == nil {
			r.handBackGapSeen = make(map[domain.ItemID]string)
		}
		r.handBackGapSeen[ready.ID] = gap.HeadSHA
	}
	attention := signet.NewService(r.Store)
	prefix := handBackWaitPrefix(ready.ID)
	for _, snapshot := range snapshots {
		item := snapshot.Value
		if item.Type != domain.AttentionSystemHealth || item.Status != domain.StatusOpen ||
			!strings.HasPrefix(string(item.ID), prefix) ||
			(gap != nil && handBackWaitMatches(item.ID, baseID)) {
			continue
		}
		item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, r.Now().UTC(),
			"Resolved when a hand-back cycle started, the label came off, or the pull request moved on from this head.", nil)
		if err != nil {
			return err
		}
		item.ItemVersion++
		if err := attention.PutItem(ctx, item); err != nil {
			return err
		}
	}
	if !persists {
		return nil
	}
	var prior []domain.ItemID
	for _, snapshot := range snapshots {
		item := snapshot.Value
		if item.Type != domain.AttentionSystemHealth || !handBackWaitMatches(item.ID, baseID) {
			continue
		}
		if item.Status == domain.StatusOpen {
			return nil
		}
		prior = append(prior, item.ID)
	}
	itemID := baseID
	if len(prior) > 0 {
		itemID = domain.ItemID(fmt.Sprintf("%s-%d", baseID, len(prior)+1))
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	var (
		acknowledged bool
		displayNames *domain.DisplayNames
	)
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		for _, id := range prior {
			commands, err := tx.ListCommandsForItem(ctx, id)
			if err != nil {
				return err
			}
			for _, cmd := range commands {
				if cmd.Action == domain.ActionAcknowledge {
					acknowledged = true
					return nil
				}
			}
		}
		var err error
		displayNames, err = tx.DisplayNamesFor(ctx, ready.ProjectID, subject)
		return err
	}); err != nil || acknowledged {
		return err
	}
	var details []string
	if gap.Answered {
		details = append(details, "An earlier cycle already answered comments on this head; a new comment from an admitted account is needed to start another.")
	}
	if len(gap.Commenters) > 0 {
		details = append(details, fmt.Sprintf("Comments from %s are from accounts the trust profile's external-reviewer allowlist does not admit to drive a round.",
			strings.Join(gap.Commenters, ", ")))
	}
	if len(details) == 0 {
		details = append(details, "No one has commented on this head.")
	}
	posture := domain.HealthPostureAdvisory
	createdAt := r.Now().UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: ready.ProjectID, Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason: fmt.Sprintf(
			"Pull request %s#%d carries the hand-back label on head %s, but no admitted account has "+
				"left a comment on that head that a cycle has not already answered, so no hand-back "+
				"cycle starts. %s This notice resolves itself when a hand-back cycle starts on the head "+
				"or the label comes off.",
			gap.Repo, gap.PRNumber, gap.HeadSHA, strings.Join(details, " ")),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: handBackCommentMissingCode, Impairs: domain.ImpairedCapabilityNone,
		},
		DisplayNames: displayNames,
		ItemVersion:  1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt,
		Posture:   &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return attention.PutItem(ctx, item)
}
