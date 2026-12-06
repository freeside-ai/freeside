package ward

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func verificationOwnershipJoinedRecord(t *testing.T, owned *VerificationOwnership, invocation domain.InvocationID) (Label, string) {
	t.Helper()
	owner, err := newOwnershipLabel()
	if err != nil {
		t.Fatal(err)
	}
	_, cidPath, finish, err := owned.begin(t.Context(), verificationOwner{Version: 1, TaskID: "task", RunID: "run", InvocationID: invocation}, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(true); err != nil {
		t.Fatal(err)
	}
	return owner, cidPath
}

func TestVerificationOwnershipRefusesASharedRunDirectoryBecauseItHoldsTheCIDFile(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "owned")
	owned, err := NewVerificationOwnership(root, newFakeRuntime(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, verificationRunKey("run"))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the test makes the run directory shared on purpose
		t.Fatal(err)
	}
	owner := Label{Key: ownershipLabelKey, Value: "owner"}
	binding := verificationOwner{Version: 1, TaskID: "task", RunID: "run", InvocationID: "verify"}
	if _, _, _, err := owned.begin(t.Context(), binding, owner); err == nil {
		t.Fatal("begin accepted a run directory other users can read")
	}
	if names, err := verificationRecordNames(dir); err != nil || len(names) != 0 {
		t.Fatalf("refused begin left records %v, %v", names, err)
	}
}

func TestVerificationProofNamesTheRecordedContainerOrElseTheOwnerLabel(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{true, false} {
		t.Run(map[bool]string{true: "cid-recorded", false: "crash-before-cid"}[recorded], func(t *testing.T) {
			t.Parallel()
			runtime := newFakeRuntime(t)
			owned, err := NewVerificationOwnership(filepath.Join(t.TempDir(), "owned"), runtime)
			if err != nil {
				t.Fatal(err)
			}
			owner, cidPath := verificationOwnershipJoinedRecord(t, owned, "verify")
			if recorded {
				if err := os.WriteFile(cidPath, []byte("verification-7\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runtime.ctrs["verification-7"] = &fakeCtr{spec: ContainerSpec{Labels: []Label{owner}}, stopped: true, created: "stuck-created"}
			runtime.onDeleteContainer = func(string) (bool, error) {
				return false, errors.New("runtime refused the delete")
			}
			err = owned.ProveInvocationAbsent(t.Context(), "task", "run", "verify")
			want := "containers labeled " + owner.Key + "=" + owner.Value
			if recorded {
				want = "container verification-7"
			}
			if !errors.Is(err, ErrVerificationAbsenceUnproven) || !strings.Contains(err.Error(), want) {
				t.Fatalf("proof = %v, want it to name %q", err, want)
			}
		})
	}
}

func TestVerificationRecordRefusesAnotherRunOrAFileNameItsOwnerDoesNotBind(t *testing.T) {
	t.Parallel()
	for _, tamper := range []string{"another-run", "renamed-file"} {
		t.Run(tamper, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "owned")
			owned, err := NewVerificationOwnership(root, newFakeRuntime(t))
			if err != nil {
				t.Fatal(err)
			}
			owner, _ := verificationOwnershipJoinedRecord(t, owned, "verify")
			if err := owned.ProveInvocationAbsent(t.Context(), "task", "run", "verify"); err != nil {
				t.Fatalf("proof over the untouched record = %v", err)
			}
			dir := filepath.Join(root, verificationRunKey("run"))
			path := filepath.Join(dir, verificationRunKey(domain.RunID(owner.Value))+".json")
			switch tamper {
			case "another-run":
				body, err := json.Marshal(verificationOwner{
					Version: 1, TaskID: "task", RunID: "another-run", InvocationID: "verify", Owner: owner, CommandJoined: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, body, 0o600); err != nil {
					t.Fatal(err)
				}
			case "renamed-file":
				if err := os.Rename(path, filepath.Join(dir, verificationRunKey("another-owner")+".json")); err != nil {
					t.Fatal(err)
				}
			}
			if err := owned.ProveInvocationAbsent(t.Context(), "task", "run", "verify"); !errors.Is(err, ErrVerificationAbsenceUnproven) {
				t.Fatalf("proof over a %s record = %v, want unproven", tamper, err)
			}
		})
	}
}
