package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	daemonMemoryHeldItemPrefix = "daemon-memory-held-"
	daemonMemoryHeldCode       = "daemon_memory_held"
)

func daemonMemoryHeldPrefix(id domain.InvocationID) string {
	return daemonMemoryHeldItemPrefix + string(id) + "-"
}

// daemonMemoryHeldReservation returns the reservation id an alert's item id
// names. The remainder after the reservation id is the filing revision alone,
// so the alert of "image-registry-5000" never reads as one for
// "image-registry" or another id sharing a prefix.
func daemonMemoryHeldReservation(itemID domain.ItemID) (domain.InvocationID, bool) {
	rest, ok := strings.CutPrefix(string(itemID), daemonMemoryHeldItemPrefix)
	if !ok {
		return "", false
	}
	cut := strings.LastIndexByte(rest, '-')
	if cut <= 0 {
		return "", false
	}
	revision := rest[cut+1:]
	if revision == "" || strings.Trim(revision, "0123456789") != "" {
		return "", false
	}
	return domain.InvocationID(rest[:cut]), true
}

// fileDaemonMemoryHeld files the alert for a kept daemon reservation unless an
// alert for this reservation id already exists, in any status, created at or
// after reservedAt: keeping the same reservation again, even after the
// operator acknowledged the first item, files none, while a reused id
// (image-registry-<port>) reserved again after a release alerts again if kept.
func fileDaemonMemoryHeld(
	ctx context.Context, tx *store.WriteTx, reservation domain.LaunchReservation, reservedAt time.Time,
	proof error, createdAt time.Time,
) error {
	rows, err := tx.ListAttentionItemRows(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, ok := daemonMemoryHeldReservation(row.ID)
		if !ok || id != reservation.InvocationID {
			continue
		}
		// A refused row's id is its own column; without a decoded CreatedAt
		// treat it as an existing alert so repeated keeps never pile up items.
		if row.Err != nil || row.Item == nil || row.Item.CreatedAt == nil || !row.Item.CreatedAt.Before(reservedAt) {
			return nil
		}
	}
	item, err := daemonMemoryHeldItem(ctx, tx, reservation, proof, createdAt)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}

// concludeDaemonMemoryHeld concludes any open daemon_memory_held item for id.
// When no item is open for id it writes nothing.
func concludeDaemonMemoryHeld(
	ctx context.Context, tx *store.WriteTx, id domain.InvocationID, now time.Time, reason string,
) error {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return err
	}
	for _, item := range items {
		if reservationID, ok := daemonMemoryHeldReservation(item.ID); !ok || reservationID != id {
			continue
		}
		concluded, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, now, reason, nil)
		if err != nil {
			return err
		}
		concluded.ItemVersion++
		if err := tx.PutAttentionItem(ctx, concluded); err != nil {
			return err
		}
	}
	return nil
}

func daemonMemoryHeldItem(
	ctx context.Context, tx *store.WriteTx, reservation domain.LaunchReservation, proof error, createdAt time.Time,
) (domain.AttentionItem, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	posture := domain.HealthPostureAdvisory
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%d", daemonMemoryHeldPrefix(reservation.InvocationID), state.Revision+1)),
		ProjectID: "project-system", Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            daemonMemoryHeldReason(reservation, proof),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: daemonMemoryHeldCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		DisplayNames: names, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
	}, nil)
}

func daemonMemoryHeldReason(reservation domain.LaunchReservation, proof error) string {
	return fmt.Sprintf(
		"Daemon %s reservation %s still holds %d MiB of the memory budget because its containers could not be proved gone. "+
			"Check what still holds memory, then run `freesided release-daemon-memory -reservation %s`. "+
			"Until then the budget keeps that memory reserved. Proof: %s",
		reservation.Kind, reservation.InvocationID, reservation.TotalMiB(), reservation.InvocationID,
		strings.ReplaceAll(proof.Error(), "\n", "; "))
}
