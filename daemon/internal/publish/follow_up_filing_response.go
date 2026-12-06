package publish

import (
	"net/http"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func classifyFollowUpFilingCreate(result issueCreateResult, sendErr error) domain.FollowUpFilingResponseClass {
	return classifyForgeCreate(result.Status, result.Header, result.Issue != nil, sendErr)
}

func classifyForgeCreate(status int, header http.Header, decoded bool, sendErr error) domain.FollowUpFilingResponseClass {
	if sendErr != nil {
		return domain.FollowUpFilingResponseUnproven
	}
	switch status {
	case http.StatusCreated:
		if decoded {
			return domain.FollowUpFilingResponseSuccess
		}
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound,
		http.StatusGone, http.StatusUnprocessableEntity:
		return domain.FollowUpFilingResponseDefiniteRejection
	case http.StatusTooManyRequests:
		return domain.FollowUpFilingResponseTransientRejection
	case http.StatusForbidden:
		if forbiddenByRateLimit(header) {
			return domain.FollowUpFilingResponseTransientRejection
		}
		return domain.FollowUpFilingResponseDefiniteRejection
	}
	return domain.FollowUpFilingResponseUnproven
}

func forbiddenByRateLimit(header http.Header) bool {
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != ""
}
