package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type repairTransfer struct {
	Repository                                        int64
	PR                                                int
	Decision                                          domain.Digest
	Generation, PreviousGeneration, PendingGeneration int64
	Previous, Head                                    string
	Return                                            bool
}

type repairObservation struct {
	Target                               repairTransfer
	Drained, Reconciled, Relinquished    bool
	VerifiedSuccessor                    domain.Digest
	Approved, Rework                     bool
	LiveHead, Ref, Commit, Tree, Message string
}

type repairRefControl interface {
	StartReplaceEmptyTree(context.Context, int64, string, string, string) <-chan error
}

func (r repairTransfer) ref() string { return fmt.Sprintf("refs/land/transfer/landing/%d", r.PR) }

func (r repairTransfer) message(head string) string {
	if head == "" {
		return ""
	}
	return fmt.Sprintf("land transfer\n\nformat: 1\nrole: landing\npr: %d\nhead: %s\ngeneration: %d\nto: standalone\n", r.PR, head, r.Generation)
}

func (r repairTransfer) observedPending(message string) bool {
	if r.Return || r.PendingGeneration <= 0 || r.PendingGeneration >= r.Generation {
		return false
	}
	r.Generation = r.PendingGeneration
	return message == r.message(r.Head)
}

func (r repairTransfer) verify(live automationAdmission, after bool) error {
	evidence := live.Repair
	if r.Generation <= 0 || r.PreviousGeneration > r.Generation || evidence == nil || evidence.Target != r || evidence.LiveHead != r.Head || !evidence.Drained || !evidence.Reconciled || r.Generation != live.shared.Current.Generation ||
		r.Repository != live.Designation.Scope.RepositoryID || r.PR <= 0 || !pathfold.ValidSHA1Hex(r.Head) || evidence.Ref != r.ref() || !contentaddr.Valid(string(r.Decision)) {
		return domain.ErrAutomationDenied
	}
	if r.Return {
		if !evidence.Relinquished || r.Previous != r.Head || evidence.Rework {
			return domain.ErrAutomationDenied
		}
	} else if !evidence.Rework || evidence.Approved || r.Previous != "" && r.Head != r.Previous && !contentaddr.Valid(string(evidence.VerifiedSuccessor)) {
		return domain.ErrAutomationDenied
	}
	want := r.Head
	prior := r
	if !after {
		if r.observedPending(evidence.Message) {
			prior.Generation = r.PendingGeneration
		} else {
			want, prior.Generation = r.Previous, r.PreviousGeneration
		}
	} else if r.Return {
		want = ""
	}
	count := 0
	for _, slot := range live.RepairSlots {
		if slot.PR == r.PR {
			count++
			if !slot.RepairSlot(r.Generation) || slot.Head != want {
				return domain.ErrAutomationDenied
			}
		}
	}
	if want == "" {
		if count != 0 || evidence.Commit != "" || evidence.Tree != "" || evidence.Message != "" {
			return domain.ErrAutomationDenied
		}
	} else if !pathfold.ValidSHA1Hex(evidence.Commit) || evidence.Tree != "4b825dc642cb6eb9a060e54bf8d69288fbee4904" || evidence.Message != prior.message(want) || after && count != 1 || count > 1 {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (a *AutomationController) TransferRepair(ctx context.Context, id domain.Digest, head string, generation int64, giveBack bool, remote repairRefControl) error {
	if remote == nil {
		return domain.ErrAutomationUnsupported
	}
	if _, busy := a.active.LoadOrStore(id, true); busy {
		return domain.ErrAutomationDenied
	}
	defer a.active.Delete(id)
	var q automationChallenge
	var target repairTransfer
	var initial store.RepairSlot
	err := a.st.Read(ctx, func(tx *store.ReadTx) error {
		o, err := tx.AutomationOccurrence(ctx, id)
		if err != nil || o.Landing == nil {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
		s := o.Event.Scope
		slot, _, err := tx.RepairSlot(ctx, s.RepositoryID, o.Event.PR)
		if err != nil || slot.Occurrence != id || slot.Confirmation == "" || max(slot.Generation, slot.PendingGeneration) > generation || giveBack && slot.ReleaseHead == "" && slot.PendingHead == "" {
			return errors.Join(err, store.ErrStaleWrite)
		}
		previous, previousGeneration := slot.ReleaseHead, slot.Generation
		if slot.PendingHead != "" && (giveBack || slot.PendingHead != head) {
			previous, previousGeneration = slot.PendingHead, slot.PendingGeneration
		}
		d, err := tx.LandingDecision(ctx, slot.Decision)
		if err != nil || previous == "" && d.Head != head {
			return errors.Join(err, store.ErrStaleWrite)
		}
		c, err := tx.CurrentAutomationControl(ctx, s)
		if err != nil || c.Paused || !c.Enabled {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
		target = repairTransfer{Repository: s.RepositoryID, PR: o.Event.PR, Decision: slot.Decision, Previous: previous, PreviousGeneration: previousGeneration, Head: head, Generation: generation, Return: giveBack}
		if !giveBack && slot.PendingHead == head && slot.PendingGeneration < generation {
			target.PendingGeneration = slot.PendingGeneration
		}
		pin, err := tx.LastAutomationSnapshot(ctx, s)
		if err != nil {
			return err
		}
		snapshot, err := domain.AutomationDigest(pin)
		if err != nil {
			return err
		}
		q = automationChallenge{Scope: s, Revision: c.Revision, Snapshot: snapshot, Operation: "repair-transfer", Repair: target}
		initial = slot
		return nil
	})
	if err != nil {
		return err
	}
	next := head
	if giveBack {
		next = ""
	}
	previous := target.Previous
	var result <-chan error
	verify := func(after bool) (automationAdmission, error) {
		live, err := a.admit(ctx, q)
		if err != nil {
			return live, err
		}
		check := func(tx *store.ReadTx) error {
			if _, _, err := a.verify(ctx, tx, live); err != nil {
				return err
			}
			c, err := tx.CurrentAutomationControl(ctx, q.Scope)
			if err != nil || c.Revision != q.Revision || c.Designation != live.Designation || c.Transfer == nil || c.Transfer.Exclusion != live.Transfer {
				return errors.Join(err, domain.ErrAutomationDenied)
			}
			pin, err := tx.LastAutomationSnapshot(ctx, q.Scope)
			if err != nil || !pin.Matches(c) {
				return errors.Join(err, domain.ErrAutomationDenied)
			}
			if err := a.checkPin(ctx, tx, live, pin); err != nil {
				return err
			}
			if err := tx.CheckAutomationFence(ctx, q.Scope, live.Epoch, live.Fence); err != nil {
				return err
			}
			return target.verify(live, after)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		err = a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			if err := check(&tx.ReadTx); err != nil {
				return err
			}
			if after {
				return tx.RecordRepairRelease(ctx, target.Repository, target.PR, previous, next, generation)
			}
			current, _, err := tx.RepairSlot(ctx, target.Repository, target.PR)
			if err != nil || current != initial {
				return errors.Join(err, store.ErrStaleWrite)
			}
			if err := tx.ParkRepair(ctx, target.Repository, target.PR); err != nil {
				return err
			}
			if !giveBack {
				if target.observedPending(live.Repair.Message) {
					previous = target.Head
					if err := tx.RecordRepairRelease(ctx, target.Repository, target.PR, initial.ReleaseHead, previous, target.PendingGeneration); err != nil {
						return err
					}
				}
				return tx.PrepareRepairRelease(ctx, target.Repository, target.PR, previous, head, generation)
			}
			if initial.PendingHead != "" {
				return tx.RecordRepairRelease(ctx, target.Repository, target.PR, initial.ReleaseHead, target.Previous, target.PreviousGeneration)
			}
			return nil
		})
		if err == nil && !after {
			err = a.st.WithAutomationDispatch(ctx, check, func() error {
				if !a.now().Before(live.Expires) || ctx.Err() != nil {
					return domain.ErrAutomationDenied
				}
				result = remote.StartReplaceEmptyTree(ctx, target.Repository, target.ref(), live.Repair.Commit, target.message(next))
				return nil
			})
		}
		return live, err
	}
	before, err := verify(false)
	if err == nil {
		select {
		case sent, ok := <-result:
			if !ok {
				return domain.ErrAutomationDenied
			}
			if sent != nil {
				return sent
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if !initial.Parked || initial.PendingHead != next || before.Repair == nil || target.verify(before, true) != nil {
		return err
	}
	q.Operation = "repair-reread"
	_, err = verify(true)
	return err
}

type restorationEvidence struct {
	Repository, Actor                                  int64
	PR                                                 int
	Run, VerifiedHead, Event, EventHead, PostLabelHead string
	VerifiedAt, LabelAt                                time.Time
	Attribution, Verification, Decision                domain.Digest
	Generation                                         int64
	OwnerDirected, Ordered                             bool
}

func (r *restorationEvidence) admits(e domain.AutomationEvent) bool {
	return r != nil && e.Approval != nil && r.Repository == e.Scope.RepositoryID && r.PR == e.PR && r.Actor == e.Approval.ActorID &&
		r.Event == e.ID && r.LabelAt.Equal(e.At) && !r.VerifiedAt.IsZero() && r.VerifiedAt.Before(r.LabelAt) && r.Run != "" &&
		r.VerifiedHead == e.Approval.Head && r.VerifiedHead == r.EventHead && r.PostLabelHead == r.EventHead && pathfold.ValidSHA1Hex(r.PostLabelHead) &&
		r.OwnerDirected && r.Ordered && contentaddr.Valid(string(r.Attribution)) && contentaddr.Valid(string(r.Verification))
}

func (live automationAdmission) admitsRestoration(e domain.AutomationEvent) bool {
	if e.Approval == nil {
		return true
	}
	if live.Restoration != nil {
		return live.Restoration.admits(e)
	}
	return live.SharedAccounts != nil && !slices.Contains(live.SharedAccounts, e.Approval.ActorID)
}
