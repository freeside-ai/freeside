package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	StartChecksRunningCode = "start_checks_running"
	startChecksItemPrefix  = "system-health-start-checks-"
)

var ErrStartChecksRunning = errors.New("this daemon is still running its start-up checks; try again once they finish")

type startChecks struct {
	running atomic.Bool
}

func (c *startChecks) refuseWhileRunning() error {
	if c.running.Load() {
		return ErrStartChecksRunning
	}
	return nil
}

func (c *startChecks) begin(ctx context.Context, st *store.Store, composesDriver bool, at time.Time) error {
	if !composesDriver {
		return nil
	}
	at = at.UTC()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := concludeHealthItems(ctx, tx, startChecksItemPrefix, at,
			"Resolved when the daemon that ran these checks stopped."); err != nil {
			return err
		}
		if err := concludeHealthItems(ctx, tx, ExecutionConfigurationItemPrefix, at,
			"Replaced while a new start of this daemon checks whether it can run agents."); err != nil {
			return err
		}
		return putStartChecksItem(ctx, tx, at)
	}); err != nil {
		return fmt.Errorf("report the start-up checks: %w", err)
	}
	c.running.Store(true)
	return nil
}

func (c *startChecks) finish(ctx context.Context, st *store.Store, at time.Time) error {
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return concludeHealthItems(ctx, tx, startChecksItemPrefix, at.UTC(),
			"Resolved when the start-up checks finished.")
	}); err != nil {
		return fmt.Errorf("report the start-up checks finished: %w", err)
	}
	c.running.Store(false)
	return nil
}

func concludeHealthItems(ctx context.Context, tx *store.WriteTx, prefix string, at time.Time, reason string) error {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return err
	}
	for _, item := range items {
		if !strings.HasPrefix(string(item.ID), prefix) {
			continue
		}
		item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, at, reason, nil)
		if err != nil {
			return err
		}
		item.ItemVersion++
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

func putStartChecksItem(ctx context.Context, tx *store.WriteTx, at time.Time) error {
	serverState, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return err
	}
	posture := domain.HealthPostureBlocking
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%d", startChecksItemPrefix, serverState.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason: "The daemon is running its start-up checks. New work waits until they finish. " +
			"This clears on its own.",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: StartChecksRunningCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &at, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}
