package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var approvalClock = time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)

func signInAntigravity(t *testing.T, s *Store, ordinal int) {
	t.Helper()
	signInAntigravityOn(t, s, domain.DaemonHostID, ordinal)
}

func signInAntigravityOn(t *testing.T, s *Store, host domain.ExecutionHostID, ordinal int) {
	t.Helper()
	ctx := context.Background()
	at := approvalClock.Add(time.Duration(ordinal) * time.Hour)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		lease, err := tx.AcquireCLIHeldHomeLease(
			ctx, "enroll-1", host, "codex-store", "inv-sign-in", at, at.Add(time.Hour))
		if err != nil {
			return err
		}
		entry := enrollmentEntry(lease.Fence)
		entry.StoreManifestDigest, entry.TokenExpiry, entry.ExecutionHostID = nil, nil, host
		stamped, err := tx.AppendEnrollmentGeneration(ctx, entry, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if stamped.Ordinal != ordinal {
			return fmt.Errorf("appended generation %d, want %d", stamped.Ordinal, ordinal)
		}
		return tx.ReleaseCLIHeldHomeLease(ctx, "enroll-1", host, "inv-sign-in", lease.Fence, at.Add(2*time.Minute))
	}); err != nil {
		t.Fatalf("sign in generation %d: %v", ordinal, err)
	}
}

func recordApproval(s *Store, generation int, kinds ...domain.AntigravityCallKind) error {
	ctx := context.Background()
	return s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordAntigravityCallApproval(ctx, domain.AntigravityCallApproval{
			EnrollmentID: "enroll-1", Generation: generation, Kinds: kinds, ApprovedAt: approvalClock,
		})
	})
}

func gateCall(s *Store, kind domain.AntigravityCallKind) (domain.EnrollmentGeneration, error) {
	ctx := context.Background()
	var generation domain.EnrollmentGeneration
	err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		generation, err = tx.AntigravityCallApproved(ctx, "enroll-1", domain.DaemonHostID, kind)
		return err
	})
	return generation, err
}

func approvedAntigravityStore(t *testing.T, kinds ...domain.AntigravityCallKind) *Store {
	t.Helper()
	s := openEnrollmentStore(t)
	recordCLIHeldFixtures(t, s)
	signInAntigravity(t, s, 1)
	if err := recordApproval(s, 1, kinds...); err != nil {
		t.Fatalf("record approval: %v", err)
	}
	return s
}

func TestAntigravityCallApprovedRefusesEachUnnamedKind(t *testing.T) {
	t.Parallel()
	for _, refused := range domain.AllAntigravityCallKinds {
		t.Run(string(refused), func(t *testing.T) {
			t.Parallel()
			others := slices.DeleteFunc(slices.Clone(domain.AllAntigravityCallKinds),
				func(k domain.AntigravityCallKind) bool { return k == refused })
			s := approvedAntigravityStore(t, others...)
			if _, err := gateCall(s, refused); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
				t.Fatalf("gate(%s) = %v, want ErrAntigravityCallNotApproved", refused, err)
			}
			for _, kind := range others {
				generation, err := gateCall(s, kind)
				if err != nil || generation.Ordinal != 1 {
					t.Fatalf("gate(%s) = generation %d, %v; want 1, nil", kind, generation.Ordinal, err)
				}
			}
		})
	}
}

func TestAntigravityCallApprovalRoundTrip(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	ctx := context.Background()
	var got domain.AntigravityCallApproval
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		got, err = tx.GetAntigravityCallApproval(ctx, "enroll-1", 1)
		return err
	}); err != nil {
		t.Fatalf("get approval: %v", err)
	}
	want := slices.Sorted(slices.Values(domain.AllAntigravityCallKinds))
	if !slices.Equal(got.Kinds, want) || !got.ApprovedAt.Equal(approvalClock) || got.WithdrawnAt != nil {
		t.Fatalf("approval = %+v, want kinds %v approved at %s, live", got, want, approvalClock)
	}
}

func TestAntigravityWriterNeedsItsOwnApproval(t *testing.T) {
	t.Parallel()
	older := []domain.AntigravityCallKind{"review", "model_list", "usage_reading", "proof_launch"}
	s := approvedAntigravityStore(t, older...)
	if _, err := gateCall(s, domain.AntigravityCallWriter); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate(writer) over the four older kinds = %v, want ErrAntigravityCallNotApproved", err)
	}

	signInAntigravity(t, s, 2)
	if err := recordApproval(s, 2, domain.AntigravityCallWriter); err != nil {
		t.Fatalf("record a writer approval: %v", err)
	}
	if generation, err := gateCall(s, domain.AntigravityCallWriter); err != nil || generation.Ordinal != 2 {
		t.Fatalf("gate(writer) = generation %d, %v; want 2, nil", generation.Ordinal, err)
	}
	for _, kind := range older {
		if _, err := gateCall(s, kind); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(%s) over a writer approval = %v, want ErrAntigravityCallNotApproved", kind, err)
		}
	}
}

func TestAntigravityWriterApprovalStaysOnItsHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := approvedAntigravityStore(t, domain.AntigravityCallWriter)
	gate := func(host domain.ExecutionHostID) (int, error) {
		var generation domain.EnrollmentGeneration
		err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			generation, err = tx.AntigravityCallApproved(ctx, "enroll-1", host, domain.AntigravityCallWriter)
			return err
		})
		return generation.Ordinal, err
	}
	addCapHost(t, s, "studio")
	if _, err := gate("studio"); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate on a host with no sign-in = %v, want ErrAntigravityCallNotApproved", err)
	}
	signInAntigravityOn(t, s, "studio", 2)
	if err := recordApproval(s, 2, domain.AntigravityCallWriter); err != nil {
		t.Fatalf("record studio's approval: %v", err)
	}
	signInAntigravityOn(t, s, "studio", 3)
	if _, err := gate("studio"); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate on studio after it signed in again = %v, want ErrAntigravityCallNotApproved", err)
	}
	if generation, err := gate(domain.DaemonHostID); err != nil || generation != 1 {
		t.Fatalf("gate on the daemon's host = generation %d, %v; want 1, nil", generation, err)
	}
}

func TestAntigravityCallApprovedStaleGeneration(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	signInAntigravity(t, s, 2)
	for _, kind := range domain.AllAntigravityCallKinds {
		if _, err := gateCall(s, kind); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(%s) after a later sign-in = %v, want ErrAntigravityCallNotApproved", kind, err)
		}
	}
	if err := recordApproval(s, 1, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallApprovalInvalid) {
		t.Fatalf("approval on a superseded generation = %v, want ErrAntigravityCallApprovalInvalid", err)
	}
}

func TestAntigravityCallApprovedWithdrawn(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	ctx := context.Background()
	end := func() bool {
		t.Helper()
		var ended bool
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			var err error
			ended, err = tx.EndAntigravityCallApprovals(ctx, "enroll-1", approvalClock.Add(time.Hour))
			return err
		}); err != nil {
			t.Fatalf("end approval: %v", err)
		}
		return ended
	}
	if !end() {
		t.Fatal("ending a live approval reported none live")
	}
	for _, kind := range domain.AllAntigravityCallKinds {
		if _, err := gateCall(s, kind); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(%s) after withdrawal = %v, want ErrAntigravityCallNotApproved", kind, err)
		}
	}
	if end() {
		t.Fatal("ending with no live approval reported one live")
	}
}

func TestAntigravityCallApprovedTamperedKind(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO antigravity_call_approval_kinds (enrollment_id, generation_ordinal, kind)
		 VALUES ('enroll-1', 1, 'shell')`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	for _, kind := range domain.AllAntigravityCallKinds {
		if _, err := gateCall(s, kind); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("gate(%s) over a tampered approval = %v, want ErrAntigravityCallKindUnknown", kind, err)
		}
	}
}

func TestAntigravityCallApprovedRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a kind outside the enum", func(t *testing.T) {
		t.Parallel()
		s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
		if _, err := gateCall(s, "shell"); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("gate(shell) = %v, want ErrAntigravityCallKindUnknown", err)
		}
	})

	t.Run("a sign-in with no approval", func(t *testing.T) {
		t.Parallel()
		s := openEnrollmentStore(t)
		recordCLIHeldFixtures(t, s)
		signInAntigravity(t, s, 1)
		if _, err := gateCall(s, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate with no approval = %v, want ErrAntigravityCallNotApproved", err)
		}
	})

	t.Run("an enrollment with no sign-in", func(t *testing.T) {
		t.Parallel()
		s := openEnrollmentStore(t)
		recordCLIHeldFixtures(t, s)
		if _, err := gateCall(s, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate with no generation = %v, want ErrAntigravityCallNotApproved", err)
		}
	})
}

func TestRecordAntigravityCallApprovalRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a second approval on one generation", func(t *testing.T) {
		t.Parallel()
		s := approvedAntigravityStore(t, domain.AntigravityCallReview)
		if err := recordApproval(s, 1, domain.AntigravityCallModelList); err == nil {
			t.Fatal("a second approval on generation 1 was recorded")
		}
		if _, err := gateCall(s, domain.AntigravityCallModelList); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("gate(model_list) = %v, want ErrAntigravityCallNotApproved", err)
		}
	})

	t.Run("an enrollment that isn't Antigravity", func(t *testing.T) {
		t.Parallel()
		s := openEnrollmentStore(t)
		recordEnrollmentFixtures(t, s)
		if err := recordApproval(s, 1, domain.AntigravityCallReview); !errors.Is(err, domain.ErrEnrollmentPairing) {
			t.Fatalf("approval on a Codex enrollment = %v, want ErrEnrollmentPairing", err)
		}
		if _, err := gateCall(s, domain.AntigravityCallReview); !errors.Is(err, domain.ErrEnrollmentPairing) {
			t.Fatalf("gate on a Codex enrollment = %v, want ErrEnrollmentPairing", err)
		}
	})
}

func TestRecordAntigravityCallApprovalRefusesAnInvalidOrWithdrawnApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEnrollmentStore(t)
	recordCLIHeldFixtures(t, s)
	signInAntigravity(t, s, 1)
	if err := recordApproval(s, 1); !errors.Is(err, domain.ErrAntigravityCallApprovalInvalid) {
		t.Fatalf("approval naming no kind = %v, want ErrAntigravityCallApprovalInvalid", err)
	}
	withdrawn := approvalClock.Add(time.Minute)
	err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordAntigravityCallApproval(ctx, domain.AntigravityCallApproval{
			EnrollmentID: "enroll-1", Generation: 1, Kinds: []domain.AntigravityCallKind{domain.AntigravityCallReview},
			ApprovedAt: approvalClock, WithdrawnAt: &withdrawn,
		})
	})
	if !errors.Is(err, domain.ErrAntigravityCallApprovalInvalid) {
		t.Fatalf("approval recorded already withdrawn = %v, want ErrAntigravityCallApprovalInvalid", err)
	}
	if _, err := gateCall(s, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("gate after refused records = %v, want ErrAntigravityCallNotApproved", err)
	}
}

func TestEndAntigravityCallApprovalsEndsEveryHostsApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := approvedAntigravityStore(t, domain.AntigravityCallReview)
	addCapHost(t, s, "studio")
	signInAntigravityOn(t, s, "studio", 2)
	if err := recordApproval(s, 2, domain.AntigravityCallReview); err != nil {
		t.Fatalf("record generation 2 approval: %v", err)
	}
	end := approvalClock.Add(5 * time.Hour)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.EndAntigravityCallApprovals(ctx, "enroll-1", end)
		return err
	}); err != nil {
		t.Fatalf("end approvals: %v", err)
	}
	for _, generation := range []int{1, 2} {
		var got domain.AntigravityCallApproval
		if err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.GetAntigravityCallApproval(ctx, "enroll-1", generation)
			return err
		}); err != nil {
			t.Fatalf("get generation %d approval: %v", generation, err)
		}
		if got.WithdrawnAt == nil || !got.WithdrawnAt.Equal(end) {
			t.Fatalf("generation %d approval withdrawn_at = %v, want %s", generation, got.WithdrawnAt, end)
		}
	}
}

func TestAntigravityCallApprovedRefusesAnUnknownEnrollment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.AntigravityCallApproved(ctx, "enroll-missing", domain.DaemonHostID, domain.AntigravityCallReview)
		return err
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("gate on an unknown enrollment = %v, want ErrNotFound", err)
	}
}

func TestAntigravityCallApprovedReGatesTheIdentityBinding(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	if _, err := s.db.ExecContext(context.Background(), `
UPDATE auth_identities
SET account_binding = 'acct-stolen',
    body = json_set(body, '$.identity.account_binding', 'acct-stolen')
WHERE id = 'auth-1'`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := gateCall(s, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAccountBindingMismatch) {
		t.Fatalf("gate over a re-homed enrollment = %v, want ErrAccountBindingMismatch", err)
	}
}

func TestGetAntigravityCallApprovalRefusesAnApprovalNamingNoKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM antigravity_call_approval_kinds WHERE enrollment_id = 'enroll-1'`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAntigravityCallApproval(ctx, "enroll-1", 1)
		return err
	})
	if !errors.Is(err, domain.ErrAntigravityCallApprovalInvalid) {
		t.Fatalf("approval with its kinds deleted = %v, want ErrAntigravityCallApprovalInvalid", err)
	}
}
