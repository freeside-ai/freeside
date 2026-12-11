package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type DaemonMemory struct {
	Store  *store.Store
	Bound  runnerio.LaunchBound
	Now    func() time.Time
	Logger *slog.Logger
	Poll   time.Duration

	mu   sync.Mutex
	held map[domain.InvocationID]bool
}

const daemonMemoryPoll = 10 * time.Second

type DaemonWork struct {
	Kind domain.LaunchReservationKind
	ID   domain.InvocationID
	Size runnerio.ContainerSize
	VMs  int
}

func NewDaemonWorkID(prefix string) (domain.InvocationID, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("daemon work id: %w", err)
	}
	return domain.InvocationID(prefix + "-" + hex.EncodeToString(suffix[:])), nil
}

type DaemonReservation struct {
	memory *DaemonMemory
	id     domain.InvocationID
}

func (r DaemonReservation) Context(ctx context.Context) context.Context {
	if r.id == "" {
		return ctx
	}
	return ward.WithLaunchReservation(ctx, r.id)
}

func (r DaemonReservation) Held() bool { return r.id != "" }

func (r DaemonReservation) ID() domain.InvocationID { return r.id }

func (r DaemonReservation) Release(ctx context.Context, proof error) error {
	if r.id == "" {
		return nil
	}
	r.memory.unmarkHeld(r.id)
	callerDone := ctx.Err() != nil
	ctx = context.WithoutCancel(ctx)
	if proof != nil {
		r.memory.logger().WarnContext(ctx, "daemon memory reservation kept: its containers are not proved gone",
			"reservation", r.id, "error", proof)
		if callerDone {
			return nil
		}
		now := r.memory.now()
		return r.memory.Store.Write(ctx, func(tx *store.WriteTx) error {
			reservation, reservedAt, found, err := tx.GetOpenDaemonReservation(ctx, r.id)
			if err != nil || !found {
				return err
			}
			return fileDaemonMemoryHeld(ctx, tx, reservation, reservedAt, proof, now)
		})
	}
	now := r.memory.now()
	return r.memory.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.ReleaseDaemonReservation(ctx, r.id, now); err != nil {
			return err
		}
		return concludeDaemonMemoryHeld(ctx, tx, r.id, now,
			"Resolved when the daemon reservation's containers were proved gone and the reservation was released.")
	})
}

func (m *DaemonMemory) Wait(ctx context.Context, work DaemonWork) (DaemonReservation, error) {
	return m.reserve(ctx, work, true)
}

func (m *DaemonMemory) TryReserve(ctx context.Context, work DaemonWork) (DaemonReservation, error) {
	return m.reserve(ctx, work, false)
}

func (m *DaemonMemory) reserve(ctx context.Context, work DaemonWork, wait bool) (DaemonReservation, error) {
	if m == nil {
		return DaemonReservation{}, nil
	}
	bound, err := currentLaunchBound(ctx, m.Store, m.Bound)
	if err != nil {
		return DaemonReservation{}, err
	}
	reservation, ok, err := bound.DaemonReservation(work.ID, work.Kind, work.Size, work.VMs)
	if err != nil || !ok {
		return DaemonReservation{}, err
	}
	poll := m.Poll
	if poll == 0 {
		poll = daemonMemoryPoll
	}
	var (
		ticker    *time.Ticker
		refreshed time.Time
	)
	wasHeld := m.markHeld(work.ID)
	fail := func(err error) (DaemonReservation, error) {
		if !wasHeld {
			m.unmarkHeld(work.ID)
		}
		if refreshed.IsZero() {
			return DaemonReservation{}, err
		}
		return DaemonReservation{}, errors.Join(err, m.leave(ctx, work.ID))
	}
	for {
		now := m.now()
		err := m.Store.Write(ctx, func(tx *store.WriteTx) error {
			gate, err := launchBoundAt(ctx, &tx.ReadTx, m.Bound)
			if err != nil {
				return err
			}
			return tx.RequireMachineCapacity(ctx, gate.BudgetMiB, reservation, now)
		})
		if err == nil {
			return DaemonReservation{memory: m, id: work.ID}, nil
		}
		if !wait || !errors.Is(err, domain.ErrMachineCapacity) {
			return fail(err)
		}
		if refreshed.IsZero() || now.Sub(refreshed) >= store.LaunchWaitRefresh {
			if writeErr := m.Store.Write(ctx, func(tx *store.WriteTx) error {
				return tx.RecordDaemonLaunchWait(ctx, work.ID, now)
			}); writeErr != nil {
				refreshed = now
				return fail(writeErr)
			}
			if refreshed.IsZero() {
				m.logger().InfoContext(ctx, "daemon work waits for memory",
					"reservation", work.ID, "kind", work.Kind, "error", err)
			}
			refreshed = now
		}
		if ticker == nil {
			ticker = time.NewTicker(poll)
			defer ticker.Stop()
		}
		select {
		case <-ctx.Done():
			return fail(context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

func (m *DaemonMemory) leave(ctx context.Context, id domain.InvocationID) error {
	ctx = context.WithoutCancel(ctx)
	return m.Store.Write(ctx, func(tx *store.WriteTx) error { return tx.LeaveLaunchWait(ctx, id) })
}

func (m *DaemonMemory) ListLeft(ctx context.Context) ([]domain.LaunchReservation, error) {
	return m.listOpen(ctx, false)
}

func (m *DaemonMemory) ListReleasable(ctx context.Context) ([]domain.LaunchReservation, error) {
	return m.listOpen(ctx, true)
}

func (m *DaemonMemory) listOpen(ctx context.Context, includeHeldRegistries bool) ([]domain.LaunchReservation, error) {
	if m == nil {
		return nil, nil
	}
	var open []domain.LaunchReservation
	if err := m.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenDaemonReservations(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var listed []domain.LaunchReservation
	for _, r := range open {
		if !m.held[r.InvocationID] || (includeHeldRegistries && r.Kind == domain.ReservationImageRegistry) {
			listed = append(listed, r)
		}
	}
	return listed, nil
}

func (m *DaemonMemory) markHeld(id domain.InvocationID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil {
		m.held = make(map[domain.InvocationID]bool)
	}
	was := m.held[id]
	m.held[id] = true
	return was
}

func (m *DaemonMemory) unmarkHeld(id domain.InvocationID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.held, id)
}

func (m *DaemonMemory) Recovered(id domain.InvocationID) DaemonReservation {
	if m == nil {
		return DaemonReservation{}
	}
	return DaemonReservation{memory: m, id: id}
}

func (m *DaemonMemory) ClearWaits(ctx context.Context) error {
	if m == nil {
		return nil
	}
	return m.Store.Write(ctx, func(tx *store.WriteTx) error { return tx.ClearDaemonLaunchWaits(ctx) })
}

func (m *DaemonMemory) now() time.Time {
	if m.Now == nil {
		return time.Now().UTC()
	}
	return m.Now().UTC()
}

func (m *DaemonMemory) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return m.Logger
}
