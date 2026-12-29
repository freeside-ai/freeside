package publish

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDeleteBranchLease(t *testing.T) {
	t.Parallel()
	r := newLocalRemote(t)
	head := r.commitOn(t, "feat/done", "done.txt", "done\n")
	moved := r.commitOn(t, "feat/moved", "moved.txt", "moved\n")
	gitOut(t, r.work, "push", r.bare, moved+":refs/heads/feat/raced")
	rights, err := AutomationPermissions(domain.RemoveBranch)
	if err != nil {
		t.Fatal(err)
	}
	token := stubToken()
	token.Repo, token.Permissions, token.ExpiresAt = r.repo, rights, time.Now().Add(time.Minute)
	send := func(start func() error) error { return start() }
	remove := func(branch string, tok InstallationToken, guard func(func() error) error) error {
		ref := "refs/heads/" + branch
		e := domain.AutomationEffect{Occurrence: domain.Digest("sha256:" + strings.Repeat("a", 64)), Action: domain.RemoveBranch, Head: head, Branch: &ref}
		return r.transport.DeleteBranch(t.Context(), r.repo, tok.RepositoryID, tok, e, guard)
	}
	tip := func(branch string) string {
		return gitOut(t, r.bare, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
	}
	if err := remove("feat/moved", token, send); !errors.Is(err, ErrPublicationConflict) || tip("feat/moved") != moved {
		t.Fatal("removed a moved branch", err)
	}
	wrong := token
	wrong.Permissions = Permissions{Metadata: "read"}
	if err := remove("feat/done", wrong, send); !errors.Is(err, domain.ErrAutomationDenied) || tip("feat/done") != head {
		t.Fatal("removed a branch with another permission", err)
	}
	refusal := errors.New("fence refused")
	if err := remove("feat/done", token, func(func() error) error { return refusal }); !errors.Is(err, refusal) || tip("feat/done") != head {
		t.Fatal("removed a branch past the fence", err)
	}
	if err := remove("feat/done", token, func(start func() error) error {
		gitOut(t, r.bare, "update-ref", "refs/heads/feat/done", moved, head)
		return start()
	}); !errors.Is(err, ErrPublicationConflict) || tip("feat/done") != moved {
		t.Fatal("removed a branch reused after the last read", err)
	}
	gitOut(t, r.bare, "update-ref", "refs/heads/feat/done", head, moved)
	for range 2 {
		if err := remove("feat/done", token, send); err != nil || tip("feat/done") != "" {
			t.Fatal("exact branch was not removed", err)
		}
	}
	if tip("feat/raced") != moved || tip("main") == "" {
		t.Fatal("removed an unrelated branch")
	}
}
