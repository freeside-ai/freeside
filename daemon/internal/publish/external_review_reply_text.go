package publish

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

func ExternalReviewThreadID(reviewID int64) string { return fmt.Sprintf("review/%d", reviewID) }

func ExternalReviewCommentThreadID(rootCommentID int64) string {
	return fmt.Sprintf("review_comment/%d", rootCommentID)
}

func ExternalReviewConversationThreadID(commentID int64) string {
	return fmt.Sprintf("issue_comment/%d", commentID)
}

func IsExternalReviewConversationThread(thread string) bool {
	return domain.IsExternalConversationThread(thread)
}

type externalReplyThread struct{ review, root, comment int64 }

func parseExternalReplyThread(thread string) (externalReplyThread, error) {
	kind, value, ok := strings.Cut(thread, "/")
	id, err := strconv.ParseInt(value, 10, 64)
	if !ok || err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return externalReplyThread{}, errors.New("review reply: invalid thread")
	}
	switch kind {
	case "review":
		return externalReplyThread{review: id}, nil
	case "review_comment":
		return externalReplyThread{root: id}, nil
	case "issue_comment":
		return externalReplyThread{comment: id}, nil
	}
	return externalReplyThread{}, errors.New("review reply: invalid thread")
}

const externalReplyReasonLimit = 8192

func externalReviewReplyText(d domain.ExternalFindingDisposition, entry *domain.FindingAdjudicationEntry, thread externalReplyThread, binding domain.ReadyItemPRBinding, ruleset domain.IssueTextRuleset) (string, error) {
	if err := publicationtext.ScreenIssueBody(ruleset, d.Reason, externalReplyReasonLimit); err != nil {
		return "", err
	}
	var body string
	var err error
	switch d.Disposition {
	case domain.ReviewDispositionDeclined:
		body, err = adjudicatedReplyText("declined", d.FindingID, entry, ruleset)
	case domain.ReviewDispositionDeferred:
		body, err = adjudicatedReplyText("deferred", d.FindingID, entry, ruleset)
	case domain.ReviewDispositionFixed:
		body = "Freeside recorded this finding as fixed after reviewing a remediated head.\n\nPublished commit: " + dispositionCode(binding.HeadSHA) + ".\n\nFreeside has not proven the finding fixed.\n"
	}
	if err != nil {
		return "", err
	}
	if body == "" {
		return "", errors.New("review reply: unsupported disposition")
	}
	switch {
	case thread.review > 0:
		body = fmt.Sprintf("In response to [review %d](/%s/pull/%d#pullrequestreview-%d):\n\n", thread.review, binding.Repo, binding.PRNumber, thread.review) + body
	case thread.comment > 0:
		body = fmt.Sprintf("In response to [comment %d](/%s/pull/%d#issuecomment-%d):\n\n", thread.comment, binding.Repo, binding.PRNumber, thread.comment) + body
	}
	return body, nil
}

func adjudicatedReplyText(verb string, id domain.FindingID, entry *domain.FindingAdjudicationEntry, ruleset domain.IssueTextRuleset) (string, error) {
	if entry == nil || entry.FindingID != id {
		return "", errors.New("review reply: adjudication entry missing")
	}
	if entry.Producer == domain.AdjudicationProducerHuman {
		reason := entry.HumanReason()
		if reason == "" {
			return "A maintainer " + verb + " this finding.\n", nil
		}
		if err := publicationtext.ScreenIssueBody(ruleset, reason, externalReplyReasonLimit); err != nil {
			return "", err
		}
		return "A maintainer " + verb + " this finding.\n\nReason: " + reason + "\n", nil
	}
	reason := strings.TrimSpace(entry.Rationale)
	if err := publicationtext.ScreenIssueBody(ruleset, reason, externalReplyReasonLimit); err != nil {
		return "", err
	}
	return "Freeside " + verb + " this finding.\n\nReason: " + boundedClaim(reason, externalReplyReasonLimit) + "\n", nil
}
