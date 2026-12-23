package store

import (
	"context"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestHandBackDispositionMigrationAdmitsHandBackRound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedExternalCycle(t)
	f.rewriteAuthority(t, `"origin":"`+string(domain.PublicationSuccessorExternalReview)+`"`,
		`"origin":"`+string(domain.PublicationSuccessorHandBack)+`"`)
	want := f.fixed(f.finding, f.fixedBy.InvocationID)

	copyRowsThrough(t, f.st, "0140_")
	if err := f.insertRaw(t, want); err == nil ||
		!strings.Contains(err.Error(), "does not belong to an external review cycle round") {
		t.Fatalf("insert under the 0090 guard = %v, want its refusal", err)
	}
	if err := migrate(ctx, f.st.db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if err := f.insertRaw(t, want); err != nil {
		t.Fatalf("insert for a hand_back round after 0140: %v", err)
	}
}
