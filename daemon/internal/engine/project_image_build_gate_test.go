package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// At a limit of one the gate hands itself over oldest waiter first, a
// publication rebuild's try never queues, and a waiter whose pass ends
// leaves the queue.
func TestProjectImageBuildGateIsFIFO(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var gate projectImageBuildGate
		if !gate.tryAcquire(1) {
			t.Fatal("an open gate refused a try")
		}
		var order []string
		wait := func(name string, ctx context.Context) chan error {
			done := make(chan error, 1)
			go func() {
				err := gate.acquire(ctx, 1)
				if err == nil {
					order = append(order, name)
				}
				done <- err
			}()
			synctest.Wait()
			return done
		}
		cancelled, cancel := context.WithCancel(t.Context())
		first := wait("first", t.Context())
		gone := wait("gone", cancelled)
		second := wait("second", t.Context())
		if gate.tryAcquire(1) {
			t.Fatal("a try took a held gate")
		}
		cancel()
		if err := <-gone; !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled waiter = %v, want its context's error", err)
		}
		gate.release()
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(order) != 1 {
			t.Fatalf("order = %v, want only the first waiter holding", order)
		}
		gate.release()
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		gate.release()
		if len(order) != 2 || order[0] != "first" || order[1] != "second" || !gate.tryAcquire(1) {
			t.Fatalf("order = %v, want first then second, then an open gate", order)
		}
	})
}

// At a limit of two, two builds hold slots at once, a third waits and a try
// is refused while it does, and a release hands the waiter the freed slot.
func TestProjectImageBuildGateHoldsUpToItsLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var gate projectImageBuildGate
		for range 2 {
			if err := gate.acquire(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
		}
		third := make(chan error, 1)
		go func() { third <- gate.acquire(t.Context(), 2) }()
		synctest.Wait()
		select {
		case err := <-third:
			t.Fatalf("a third build took a slot past the limit: %v", err)
		default:
		}
		gate.release()
		if gate.tryAcquire(2) {
			t.Fatal("a try took the slot a release handed to the waiter")
		}
		if err := <-third; err != nil {
			t.Fatal(err)
		}
		gate.release()
		if !gate.tryAcquire(2) {
			t.Fatal("a try was refused a free slot")
		}
	})
}

func TestProjectImageBuildGateTreatsALimitBelowOneAsOne(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, -1} {
		var gate projectImageBuildGate
		if !gate.tryAcquire(limit) {
			t.Fatalf("limit %d: an open gate refused a try", limit)
		}
		if gate.tryAcquire(limit) {
			t.Fatalf("limit %d: a second try took a slot", limit)
		}
		gate.release()
		if !gate.tryAcquireAll(limit) {
			t.Fatalf("limit %d: an open gate refused an exclusive hold", limit)
		}
		gate.releaseAll(limit)
		if !gate.tryAcquire(limit) {
			t.Fatalf("limit %d: the gate stayed held after releaseAll", limit)
		}
	}
}

func TestProjectImageBuildGatePassesOnASlotHandedOverAsTheWaiterGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gaveUp := 0
		for range 64 {
			var gate projectImageBuildGate
			if !gate.tryAcquire(1) {
				t.Fatal("an open gate refused a try")
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- gate.acquire(ctx, 1) }()
			synctest.Wait()
			cancel()
			gate.release()
			if err := <-done; err == nil {
				gate.release()
				continue
			}
			gaveUp++
			if !gate.tryAcquire(1) {
				t.Fatal("a slot handed to a waiter that gave up stayed held")
			}
		}
		if gaveUp == 0 {
			t.Fatal("no waiter gave up as its slot was handed over")
		}
	})
}

// TestProjectImageBuildGateExclusiveHold: tryAcquireAll succeeds only when no
// slot is held and nobody waits, excludes both tryAcquire and acquire while
// held, releaseAll wakes waiting acquirers in FIFO order up to the limit, and
// WithExclusiveBuildGate fails closed on a nil receiver without running fn.
func TestProjectImageBuildGateExclusiveHold(t *testing.T) {
	t.Parallel()
	var nilRebuild *ProjectImageRebuild
	if err := nilRebuild.WithExclusiveBuildGate(func() error {
		t.Fatal("WithExclusiveBuildGate ran fn on a nil receiver")
		return nil
	}); err == nil {
		t.Fatal("WithExclusiveBuildGate on a nil receiver succeeded, want error")
	}
	synctest.Test(t, func(t *testing.T) {
		var gate projectImageBuildGate
		if !gate.tryAcquire(2) {
			t.Fatal("an open gate refused a single slot")
		}
		// One slot held at limit 2 still blocks an exclusive hold.
		if gate.tryAcquireAll(2) {
			t.Fatal("tryAcquireAll succeeded while one slot of two was held")
		}
		gate.release()

		if !gate.tryAcquireAll(2) {
			t.Fatal("tryAcquireAll failed on an open gate")
		}
		if gate.tryAcquire(2) || gate.tryAcquireAll(2) {
			t.Fatal("an exclusive hold admitted another try")
		}
		wait := func() chan error {
			done := make(chan error, 1)
			go func() {
				done <- gate.acquire(t.Context(), 2)
			}()
			synctest.Wait()
			return done
		}
		first := wait()
		second := wait()
		third := wait()
		fourth := wait()
		for i, ch := range []chan error{first, second, third, fourth} {
			select {
			case err := <-ch:
				t.Fatalf("waiter %d entered during exclusive hold: %v", i+1, err)
			default:
			}
		}

		// Releasing the exclusive hold wakes the first two waiters; the third
		// and fourth stay queued until slots free, in FIFO order.
		gate.releaseAll(2)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for i, ch := range []chan error{third, fourth} {
			select {
			case err := <-ch:
				t.Fatalf("waiter %d entered past limit 2: %v", i+3, err)
			default:
			}
		}
		gate.release()
		if err := <-third; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case err := <-fourth:
			t.Fatalf("fourth waiter entered before a second slot freed: %v", err)
		default:
		}
		gate.release()
		if err := <-fourth; err != nil {
			t.Fatal(err)
		}
		gate.release()
		gate.release()
		if !gate.tryAcquireAll(2) {
			t.Fatal("gate did not return to open after all holders released")
		}
		gate.releaseAll(2)
	})
}
