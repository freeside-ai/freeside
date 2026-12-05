package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var approvalClock = time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)

// signInAntigravity appends the Antigravity fixture enrollment's next
// generation under its own bound lease, as a sign-in does, and returns it.
func signInAntigravity(t *testing.T, s *Store, ordinal int) {
	t.Helper()
	ctx := context.Background()
	at := approvalClock.Add(time.Duration(ordinal) * time.Hour)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, "auth-1", "inv-sign-in",
			&domain.LeaseGenerationBinding{
				EnrollmentID: "enroll-1", Generation: ordinal - 1, AuthStoreVolume: "codex-store",
			}, at, at.Add(time.Hour))
		if err != nil {
			return err
		}
		entry := enrollmentEntry(lease.Fence)
		entry.StoreManifestDigest, entry.TokenExpiry = nil, nil
		if _, err := tx.AppendEnrollmentGeneration(ctx, entry, at.Add(time.Minute)); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, "auth-1", "inv-sign-in", lease.Fence, at.Add(2*time.Minute))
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
		generation, err = tx.AntigravityCallApproved(ctx, "enroll-1", kind)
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

// TestAntigravityCallApprovedRefusesEachUnnamedKind pins the per-kind rule:
// for each kind, an approval naming every other kind refuses it and passes
// the others, and no kind implies another.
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

// TestAntigravityCallApprovalRoundTrip reads back every kind of the enum.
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

// TestAntigravityCallApprovedStaleGeneration pins that a sign-in's approval
// never carries to the next generation.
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

// TestAntigravityCallApprovedWithdrawn pins that a withdrawn approval
// refuses every kind it named.
func TestAntigravityCallApprovedWithdrawn(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	ctx := context.Background()
	end := func() bool {
		t.Helper()
		var ended bool
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			var err error
			ended, err = tx.EndAntigravityCallApproval(ctx, "enroll-1", approvalClock.Add(time.Hour))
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

// TestAntigravityCallApprovedTamperedKind pins that a stored kind the
// operator never gave, outside the enum, fails the whole read: no kind
// passes, the validly stored ones included.
func TestAntigravityCallApprovedTamperedKind(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO antigravity_call_approval_kinds (enrollment_id, generation_ordinal, kind)
		 VALUES ('enroll-1', 1, 'writer')`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	for _, kind := range domain.AllAntigravityCallKinds {
		if _, err := gateCall(s, kind); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("gate(%s) over a tampered approval = %v, want ErrAntigravityCallKindUnknown", kind, err)
		}
	}
}

// TestAntigravityCallApprovedRefusals covers the gate's other refusals.
func TestAntigravityCallApprovedRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a kind outside the enum", func(t *testing.T) {
		t.Parallel()
		s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
		if _, err := gateCall(s, "writer"); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("gate(writer) = %v, want ErrAntigravityCallKindUnknown", err)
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

// TestRecordAntigravityCallApprovalRefusals covers the record's refusals
// beyond the stale generation.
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

func TestEndAntigravityCallApprovalEndsEveryLiveApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := approvedAntigravityStore(t, domain.AntigravityCallReview)
	signInAntigravity(t, s, 2)
	if err := recordApproval(s, 2, domain.AntigravityCallReview); err != nil {
		t.Fatalf("record generation 2 approval: %v", err)
	}
	end := approvalClock.Add(5 * time.Hour)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.EndAntigravityCallApproval(ctx, "enroll-1", end)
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
		_, err := tx.AntigravityCallApproved(ctx, "enroll-missing", domain.AntigravityCallReview)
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
