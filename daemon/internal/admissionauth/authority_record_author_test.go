package admissionauth_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestImportOptionsRecordReadsTheDurableAuthorWithoutAskingGitHub(t *testing.T) {
	t.Parallel()
	f := newCollectFixture(t, domain.BackendCordonedHostProcess)
	resolver := &admissionauth.CountingCommitAuthorResolver{
		Identity: publish.AppBotIdentity{AppSlug: "freeside-test", BotUserID: 12345},
	}
	f.authority.CommitAuthors = resolver
	opts, err := f.authority.ImportOptionsRecord(
		t.Context(), f.admission.InvocationID, exec.StartSpecFromAdmission(f.admission), importer.Options{})
	if err != nil {
		t.Fatalf("replay import options: %v", err)
	}
	if opts.AuthorName != "freeside-test[bot]" ||
		opts.AuthorEmail != "12345+freeside-test[bot]@users.noreply.github.com" {
		t.Fatalf("replayed author = %q <%q>, want the submission's App bot", opts.AuthorName, opts.AuthorEmail)
	}
	if resolver.ResolveCalls != 0 || resolver.RevalidateCalls != 0 {
		t.Fatalf("replay made %d resolve and %d revalidate calls, want none",
			resolver.ResolveCalls, resolver.RevalidateCalls)
	}
}
