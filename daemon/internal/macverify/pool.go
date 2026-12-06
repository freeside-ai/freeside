package macverify

import (
	"errors"
	"fmt"
	"slices"
	"sync"
)

var ErrNoFreeSlot = errors.New("macverify: no free verification slot")

type NoFreeSlotError struct {
	ExecutorRoot string
	Slots        int
	Quarantined  []string
}

func (e *NoFreeSlotError) Error() string {
	return fmt.Sprintf("%v: executor %s, %d slots, %d quarantined",
		ErrNoFreeSlot, e.ExecutorRoot, e.Slots, len(e.Quarantined))
}

func (e *NoFreeSlotError) Is(target error) bool { return target == ErrNoFreeSlot }

func (e *NoFreeSlotError) AllQuarantined() bool {
	return e.Slots > 0 && len(e.Quarantined) == e.Slots
}

type slotPool struct {
	mu          sync.Mutex
	root        string
	slots       []string
	leased      map[string]bool
	quarantined map[string]bool
}

func newSlotPool(root string, slots []string) *slotPool {
	return &slotPool{
		root:        root,
		slots:       slices.Clone(slots),
		leased:      make(map[string]bool, len(slots)),
		quarantined: make(map[string]bool, len(slots)),
	}
}

func (p *slotPool) lease() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, slot := range p.slots {
		if !p.leased[slot] && !p.quarantined[slot] {
			p.leased[slot] = true
			return slot, nil
		}
	}
	quarantined := make([]string, 0, len(p.quarantined))
	for slot := range p.quarantined {
		quarantined = append(quarantined, slot)
	}
	slices.Sort(quarantined)
	return "", &NoFreeSlotError{ExecutorRoot: p.root, Slots: len(p.slots), Quarantined: quarantined}
}

func (p *slotPool) leaseNamed(slot string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !slices.Contains(p.slots, slot):
		return fmt.Errorf("slot %s is not in the pool", slot)
	case p.quarantined[slot]:
		return fmt.Errorf("slot %s is quarantined", slot)
	case p.leased[slot]:
		return fmt.Errorf("%w: slot %s is leased", ErrNoFreeSlot, slot)
	}
	p.leased[slot] = true
	return nil
}

func (p *slotPool) release(slot string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.leased, slot)
}

func (p *slotPool) quarantine(slot string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.leased, slot)
	p.quarantined[slot] = true
}
