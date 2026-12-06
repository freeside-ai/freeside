package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestGetAgentClaimsRejectsTamperedRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawTemplate(t)
	if err := seedEpoch(ctx, db); err != nil {
		t.Fatalf("seedEpoch: %v", err)
	}
	s := &Store{db: db}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO agent_invocations (id, entity_version, as_of_revision, body) VALUES ('inv-1', 1, 1, '{}')`); err != nil {
		t.Fatalf("insert parent invocation: %v", err)
	}

	const agentProvenance = `{"producer_class":"agent","producer_invocation_id":"inv-1","head_binding":"head_bound","source_head_sha":"cafebabe","verification_recipe_digest":null,"sensitivity_class":"normal"}`
	const verifierProvenance = `{"producer_class":"verifier","producer_invocation_id":"inv-1","head_binding":"head_bound","source_head_sha":"cafebabe","verification_recipe_digest":null,"sensitivity_class":"normal"}`
	const claimMetadata = `{"media_type":"image/png","size_bytes":1,"created_at":"2026-01-02T03:04:05Z","source":"claim","availability":"available"}`

	cases := []struct {
		name    string
		body    string
		wantErr error
	}{
		{
			"laundered producer class",
			`{"invocation_id":"inv-1","claims":[{"label":"screenshot","artifact_id":"art-2","digest":"sha256:img","provenance":` + verifierProvenance + `,"text":null}]}`,
			domain.ErrNonAgentClaim,
		},
		{
			"body invocation_id disagrees with row key",
			`{"invocation_id":"inv-2","claims":[{"label":"screenshot","artifact_id":"art-2","digest":"sha256:img","provenance":` + agentProvenance + `,"text":null,"metadata":` + claimMetadata + `}]}`,
			errRowInconsistent,
		},
		{
			"text claim digest unbound from content",
			`{"invocation_id":"inv-1","claims":[{"label":"summary","artifact_id":"art-3","digest":"sha256:wrong","provenance":` + agentProvenance + `,"text":{"media_type":"text/markdown","content":"hello"}}]}`,
			domain.ErrClaimTextDigestMismatch,
		},
		{
			"empty claim set",
			`{"invocation_id":"inv-1","claims":[]}`,
			domain.ErrEmptyField,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, `DELETE FROM agent_claims`); err != nil {
				t.Fatalf("reset: %v", err)
			}
			if _, err := db.ExecContext(ctx,
				`INSERT INTO agent_claims (invocation_id, entity_version, as_of_revision, body) VALUES ('inv-1', 1, 1, ?)`,
				tc.body); err != nil {
				t.Fatalf("insert corrupt row: %v", err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetAgentClaims(ctx, "inv-1")
				return err
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetAgentClaims error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
