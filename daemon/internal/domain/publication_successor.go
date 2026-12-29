package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	PublicationSuccessorKind           = "publication_successor_authority"
	PublicationSuccessorVersion        = "freeside.publication-successor/v1"
	PublicationContinuationVersion     = "freeside.publication-successor/v2"
	PublicationReentryVersion          = "freeside.publication-successor/v3"
	PublicationExternalReviewVersion   = "freeside.publication-successor/v4"
	PublicationHandoffConflictVersion  = "freeside.publication-successor/v7"
	PublicationHandBackVersion         = "freeside.publication-successor/v8"
	PublicationCheckFailureVersion     = "freeside.publication-successor/v9"
	PublicationInternalHandBackVersion = "freeside.publication-successor/v10"
)

type PublicationSuccessorOrigin string

const (
	PublicationSuccessorFeedback              PublicationSuccessorOrigin = "feedback"
	PublicationSuccessorRemediation           PublicationSuccessorOrigin = "remediation_continuation"
	PublicationSuccessorReadinessInvalidation PublicationSuccessorOrigin = "readiness_invalidation"
	PublicationSuccessorExternalReview        PublicationSuccessorOrigin = "external_review"
	PublicationSuccessorHandoffConflict       PublicationSuccessorOrigin = "handoff_conflict"
	PublicationSuccessorHandBack              PublicationSuccessorOrigin = "hand_back"
	PublicationSuccessorCheckFailure          PublicationSuccessorOrigin = "check_failure"
	PublicationSuccessorInternalHandBack      PublicationSuccessorOrigin = "internal_hand_back"
)

var AllPublicationSuccessorOrigins = []PublicationSuccessorOrigin{
	PublicationSuccessorFeedback, PublicationSuccessorRemediation, PublicationSuccessorReadinessInvalidation,
	PublicationSuccessorExternalReview, PublicationSuccessorHandoffConflict, PublicationSuccessorHandBack,
	PublicationSuccessorCheckFailure, PublicationSuccessorInternalHandBack,
}

func (o PublicationSuccessorOrigin) valid() bool {
	switch o {
	case PublicationSuccessorFeedback, PublicationSuccessorRemediation, PublicationSuccessorReadinessInvalidation,
		PublicationSuccessorExternalReview, PublicationSuccessorHandoffConflict, PublicationSuccessorHandBack,
		PublicationSuccessorCheckFailure, PublicationSuccessorInternalHandBack:
		return true
	default:
		return false
	}
}

type HandoffConflictCause string

const (
	HandoffConflictTextual                 HandoffConflictCause = "textual_conflict"
	HandoffConflictMergeVerificationFailed HandoffConflictCause = "merge_verification_failed"
)

var AllHandoffConflictCauses = []HandoffConflictCause{
	HandoffConflictTextual, HandoffConflictMergeVerificationFailed,
}

func (c HandoffConflictCause) valid() bool {
	switch c {
	case HandoffConflictTextual, HandoffConflictMergeVerificationFailed:
		return true
	default:
		return false
	}
}

type PublicationSuccessorReentry struct {
	Reason  ReadinessInvalidationReason `json:"reason,omitempty"`
	BaseSHA string                      `json:"base_sha"`
	HeadSHA string                      `json:"head_sha"`
}

func (r PublicationSuccessorReentry) valid() bool {
	switch r.Reason {
	case ReadinessInvalidationBaseAdvanced, ReadinessInvalidationHeadChanged:
		return r.BaseSHA != "" && r.HeadSHA != ""
	case ReadinessInvalidationRetargeted, ReadinessInvalidationIdentityChanged:
		return false
	}
	return false
}

type PublicationSuccessor struct {
	Version                 string                       `json:"version"`
	RunID                   RunID                        `json:"run_id"`
	CommandID               string                       `json:"command_id"`
	FeedbackInvocationID    InvocationID                 `json:"feedback_invocation_id"`
	PredecessorItemID       ItemID                       `json:"predecessor_item_id"`
	PriorReviewInvocationID InvocationID                 `json:"prior_review_invocation_id"`
	ReviewRound             int                          `json:"review_round"`
	Origin                  PublicationSuccessorOrigin   `json:"origin,omitempty"`
	ReevaluationCommandID   string                       `json:"reevaluation_command_id,omitempty"`
	Reentry                 *PublicationSuccessorReentry `json:"reentry,omitempty"`
	ExternalFindingID       FindingID                    `json:"external_finding_id,omitempty"`
	AdmittingProfileDigest  Digest                       `json:"admitting_profile_digest,omitempty"`
	HandoffConflictCause    HandoffConflictCause         `json:"handoff_conflict_cause,omitempty"`
	FirstPublication        bool                         `json:"first_publication,omitempty"`
	CheckFailureDigest      Digest                       `json:"check_failure_digest,omitempty"`
	HandBackConfirmation    Digest                       `json:"hand_back_confirmation,omitempty"`
}

func (s PublicationSuccessor) EffectiveOrigin() PublicationSuccessorOrigin {
	if s.Version == PublicationSuccessorVersion || s.Origin == "" {
		return PublicationSuccessorFeedback
	}
	return s.Origin
}

func (s PublicationSuccessor) commandless() bool {
	return s.CommandID == ""
}

func (s PublicationSuccessor) predecessorKey() string {
	sum := sha256.Sum256([]byte(s.PredecessorItemID))
	return hex.EncodeToString(sum[:])
}

func (s PublicationSuccessor) PublicationID() InvocationID {
	if s.commandless() {
		return InvocationID("publish-reentry-" + s.predecessorKey())
	}
	if s.EffectiveOrigin() == PublicationSuccessorRemediation {
		return InvocationID("publish-continuation-" + s.CommandID)
	}
	return InvocationID("publish-feedback-" + s.CommandID)
}

func (s PublicationSuccessor) Key() string {
	return "publication-successor/" + url.PathEscape(string(s.RunID)) + "/" + string(s.PublicationID())
}

func (s PublicationSuccessor) TaskKey() string {
	if s.commandless() {
		return "production-publication-reentry/" + url.PathEscape(string(s.RunID)) + "/" + s.predecessorKey()
	}
	if s.EffectiveOrigin() == PublicationSuccessorRemediation {
		return "production-publication-continuation/" + url.PathEscape(string(s.RunID)) + "/" + s.CommandID
	}
	return "production-publication-successor/" + url.PathEscape(string(s.RunID)) + "/" + s.CommandID
}

func (s PublicationSuccessor) ReadyItemID() ItemID {
	if s.commandless() {
		return ItemID("production-ready-reentry-" + s.predecessorKey())
	}
	if s.EffectiveOrigin() == PublicationSuccessorRemediation {
		return ItemID("production-ready-continuation-" + s.CommandID)
	}
	return ItemID("production-ready-feedback-" + s.CommandID)
}

func (s PublicationSuccessor) BlockedItemID() ItemID {
	if s.commandless() {
		return ItemID("production-blocked-reentry-" + s.predecessorKey())
	}
	if s.EffectiveOrigin() == PublicationSuccessorRemediation {
		return ItemID("production-blocked-continuation-" + s.CommandID)
	}
	return ItemID("production-blocked-feedback-" + s.CommandID)
}

func (s PublicationSuccessor) Validate() error {
	if s.RunID == "" || s.PredecessorItemID == "" ||
		s.PriorReviewInvocationID == "" || s.ReviewRound < 2 {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationInternalHandBackVersion {
		if !s.InternalHandBack() || !contentaddr.Valid(string(s.HandBackConfirmation)) || s.CheckFailureDigest != "" ||
			s.CommandID != "" || s.FeedbackInvocationID != "" || s.ReevaluationCommandID != "" ||
			s.ExternalFindingID != "" || s.AdmittingProfileDigest != "" || s.HandoffConflictCause != "" || s.FirstPublication ||
			s.Reentry == nil || s.Reentry.Reason != "" || s.Reentry.BaseSHA == "" || s.Reentry.HeadSHA == "" {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.HandBackConfirmation != "" {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationCheckFailureVersion {
		if s.Origin != PublicationSuccessorCheckFailure || s.CommandID != "" ||
			s.FeedbackInvocationID != "" || s.ReevaluationCommandID != "" ||
			s.ExternalFindingID != "" || s.AdmittingProfileDigest != "" ||
			s.HandoffConflictCause != "" || s.FirstPublication ||
			s.Reentry == nil || s.Reentry.Reason != "" || s.Reentry.BaseSHA == "" || s.Reentry.HeadSHA == "" ||
			!contentaddr.Valid(string(s.CheckFailureDigest)) {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.CheckFailureDigest != "" {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationHandoffConflictVersion {
		if s.Origin != PublicationSuccessorHandoffConflict || s.CommandID != "" ||
			s.FeedbackInvocationID != "" || s.ReevaluationCommandID != "" ||
			s.ExternalFindingID != "" || s.AdmittingProfileDigest != "" ||
			s.Reentry == nil || s.Reentry.Reason != "" || s.Reentry.BaseSHA == "" || s.Reentry.HeadSHA == "" ||
			s.Reentry.BaseSHA == s.Reentry.HeadSHA || !s.HandoffConflictCause.valid() {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.HandoffConflictCause != "" || s.FirstPublication {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationExternalReviewVersion || s.Version == PublicationHandBackVersion {
		origin := PublicationSuccessorExternalReview
		if s.Version == PublicationHandBackVersion {
			origin = PublicationSuccessorHandBack
		}
		if s.Origin != origin || s.CommandID != "" ||
			s.FeedbackInvocationID != "" || s.ReevaluationCommandID != "" ||
			s.Reentry == nil || s.Reentry.Reason != "" || s.Reentry.BaseSHA == "" || s.Reentry.HeadSHA == "" ||
			s.ExternalFindingID == "" || s.AdmittingProfileDigest == "" {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.ExternalFindingID != "" || s.AdmittingProfileDigest != "" {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationReentryVersion {
		if s.Origin != PublicationSuccessorReadinessInvalidation || s.CommandID != "" ||
			s.FeedbackInvocationID != "" || s.ReevaluationCommandID != "" ||
			s.Reentry == nil || !s.Reentry.valid() {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.CommandID == "" || s.Reentry != nil {
		return ErrParentKeyMismatch
	}
	if s.Version == PublicationSuccessorVersion {
		if s.Origin != "" || s.ReevaluationCommandID != "" || s.FeedbackInvocationID == "" {
			return ErrParentKeyMismatch
		}
		return nil
	}
	if s.Version != PublicationContinuationVersion || !s.Origin.valid() {
		return ErrParentKeyMismatch
	}
	switch s.Origin {
	case PublicationSuccessorFeedback:
		if s.FeedbackInvocationID == "" || s.ReevaluationCommandID != "" {
			return ErrParentKeyMismatch
		}
	case PublicationSuccessorRemediation:
		if s.FeedbackInvocationID != "" || s.ReevaluationCommandID == "" {
			return ErrParentKeyMismatch
		}
	case PublicationSuccessorReadinessInvalidation, PublicationSuccessorExternalReview,
		PublicationSuccessorHandoffConflict, PublicationSuccessorHandBack, PublicationSuccessorCheckFailure, PublicationSuccessorInternalHandBack:
		return ErrParentKeyMismatch
	}
	return nil
}

func (s PublicationSuccessor) MakesFirstPublication() bool {
	return s.RemediatesHandoffConflict() && s.FirstPublication
}

func (s PublicationSuccessor) CarriesForeignHead() bool {
	return s.Reentry != nil && s.Reentry.Reason == ReadinessInvalidationHeadChanged
}

func (s PublicationSuccessor) HandsBack() bool {
	return s.EffectiveOrigin() == PublicationSuccessorHandBack || s.InternalHandBack()
}

func (s PublicationSuccessor) InternalHandBack() bool {
	return s.Version == PublicationInternalHandBackVersion && s.Origin == PublicationSuccessorInternalHandBack
}

func (s PublicationSuccessor) ReworksCheckFailure() bool {
	return s.Version == PublicationCheckFailureVersion && s.Origin == PublicationSuccessorCheckFailure
}

func (s PublicationSuccessor) HandsOffInPlace() bool {
	return s.HandsBack() || s.ReworksCheckFailure()
}

func (s PublicationSuccessor) AnswersExternalFindings() bool {
	origin := s.EffectiveOrigin()
	return origin == PublicationSuccessorExternalReview || origin == PublicationSuccessorHandBack
}

func (s PublicationSuccessor) HandBackComment(finding Finding) bool {
	return s.EffectiveOrigin() == PublicationSuccessorHandBack && finding.ID == s.ExternalFindingID && finding.Location == nil
}

func (s PublicationSuccessor) InPlaceHandoffID() InvocationID {
	return InvocationID("handoff-" + string(s.PublicationID()))
}

func (s PublicationSuccessor) RemediatesHandoffConflict() bool {
	return s.Version == PublicationHandoffConflictVersion &&
		s.Origin == PublicationSuccessorHandoffConflict
}

func (s PublicationSuccessor) AllowsRemediation(r RemediationInvocationIntent) bool {
	if r.RunID != s.RunID || r.SuccessorPublicationID != s.PublicationID() {
		return false
	}
	if s.RemediatesHandoffConflict() {
		if r.BaseSHA != s.Reentry.BaseSHA {
			return false
		}
		if r.Round == s.ReviewRound-1 {
			return s.AdmitsHandoffConflictRemediation(r)
		}
		return r.Round >= s.ReviewRound
	}
	if s.Reentry != nil {
		ownHead := s.Reentry.Reason == ReadinessInvalidationBaseAdvanced ||
			s.AnswersExternalFindings() || s.ReworksCheckFailure() || s.InternalHandBack()
		if !ownHead || r.BaseSHA != s.Reentry.BaseSHA ||
			(r.Round == s.ReviewRound && r.HeadSHA != s.Reentry.HeadSHA) {
			return false
		}
		return r.Round >= s.ReviewRound
	}
	return r.Round >= s.ReviewRound || (s.EffectiveOrigin() == PublicationSuccessorRemediation &&
		r.Round == s.ReviewRound-1 && r.ReviewInvocationID == s.PriorReviewInvocationID)
}

func (s PublicationSuccessor) AdmitsHandoffConflictRemediation(r RemediationInvocationIntent) bool {
	return s.RemediatesHandoffConflict() && r.RunID == s.RunID &&
		r.SuccessorPublicationID == s.PublicationID() &&
		r.Round == s.ReviewRound-1 && r.ReviewInvocationID == s.PriorReviewInvocationID &&
		r.BaseSHA == s.Reentry.BaseSHA && r.HeadSHA == s.Reentry.HeadSHA &&
		r.AdjudicationDigest == "" && len(r.FindingIDs) == 0
}

func (s PublicationSuccessor) AdmitsCheckFailureRemediation(r RemediationInvocationIntent) bool {
	return s.ReworksCheckFailure() && s.AdmitsReasonRemediation(r)
}

func (s PublicationSuccessor) AdmitsReasonRemediation(r RemediationInvocationIntent) bool {
	return (s.ReworksCheckFailure() || s.InternalHandBack()) && r.RunID == s.RunID &&
		r.SuccessorPublicationID == s.PublicationID() && r.Round == s.ReviewRound &&
		r.BaseSHA == s.Reentry.BaseSHA && r.HeadSHA == s.Reentry.HeadSHA &&
		r.AdjudicationDigest == "" && len(r.FindingIDs) == 0
}

func DecodePublicationSuccessor(body []byte) (PublicationSuccessor, error) {
	var s PublicationSuccessor
	if err := strictjson.Decode(body, &s, strictjson.RejectInvalidUTF8, strictjson.Limit(1<<20)); err != nil {
		return s, err
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	canonical, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	if !bytes.Equal(canonical, body) {
		return s, ErrParentKeyMismatch
	}
	return s, nil
}
