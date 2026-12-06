package admissionauth_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestImportForgetsTheCachedStartAuthor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newCollectFixture(t, domain.BackendCordonedHostProcess)
	resolver := &admissionauth.CountingCommitAuthorResolver{
		Identity: publish.AppBotIdentity{AppSlug: "freeside-test", BotUserID: 12345},
	}
	f.authority.CommitAuthors = resolver
	f.authority.StartAuthors = admissionauth.NewCommitAuthorCache()
	id, spec := f.admission.InvocationID, exec.StartSpecFromAdmission(f.admission)
	for range 2 {
		if err := f.authority.AuthenticateStart(ctx, id, spec); err != nil {
			t.Fatalf("start: %v", err)
		}
	}
	if resolver.ResolveCalls != 1 {
		t.Fatalf("two starts resolved the author %d times, want 1 from the cache", resolver.ResolveCalls)
	}
	if _, err := f.authority.ImportOptions(ctx, id, spec, importer.Options{}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if err := f.authority.AuthenticateStart(ctx, id, spec); err != nil {
		t.Fatalf("start after import: %v", err)
	}
	if resolver.ResolveCalls != 2 {
		t.Fatalf("start after import resolved the author %d times in all, want 2", resolver.ResolveCalls)
	}
}
