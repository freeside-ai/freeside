package signet_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

const reevaluationRequestMembers = `"run_id":"run-a","item_id":"item-a","item_version":1,"command_id":"cmd-a",` +
	`"pr_head_sha":"cafebabe","trust_profile_digest":"sha256:profile","review_round":1`

func TestDecodePublicationReevaluationRequestRefusesUnknownAndDuplicateMembers(t *testing.T) {
	t.Parallel()
	if _, err := signet.DecodePublicationReevaluationRequest([]byte(`{` + reevaluationRequestMembers + `}`)); err != nil {
		t.Fatalf("well-formed request refused: %v", err)
	}
	for name, payload := range map[string]string{
		"unknown member":   `{` + reevaluationRequestMembers + `,"approved":true}`,
		"duplicate member": `{` + reevaluationRequestMembers + `,"run_id":"run-b"}`,
	} {
		if _, err := signet.DecodePublicationReevaluationRequest([]byte(payload)); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: error = %v, want ErrParentKeyMismatch", name, err)
		}
	}
}

func TestDecodePublicationReevaluationRequestToleratesInvalidUTF8InAValue(t *testing.T) {
	t.Parallel()
	payload := []byte(`{` + reevaluationRequestMembers + `}`)
	payload[len(`{"run_id":"run-`)] = 0xff
	request, err := signet.DecodePublicationReevaluationRequest(payload)
	if err != nil {
		t.Fatalf("request with invalid UTF-8 in its run id refused: %v", err)
	}
	if request.ItemID != "item-a" || request.ReviewRound != 1 {
		t.Fatalf("request = %+v, want the other members decoded", request)
	}
}
