package runnerio

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

var codexReviewEpoch = time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

func codexReviewJWT(t *testing.T, expires time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]int64{"exp": expires.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestNewCodexAccessSnapshotRefusesARefreshToken(t *testing.T) {
	t.Parallel()
	body := fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":%q,"refresh_token":"still-here"}}`,
		codexReviewJWT(t, codexReviewEpoch.Add(4*time.Hour)))
	if _, err := NewCodexAccessSnapshot(body); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Fatalf("NewCodexAccessSnapshot = %v, want a refusal", err)
	}
}
