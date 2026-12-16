package daemoncompose

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	ExecutionConfigurationItemPrefix = "system-health-execution-configuration-"
	leftOutProjectItemPrefix         = "system-health-project-left-out-"
	leftOutProjectCode               = "project_left_out"
)

const ExecutionNotConfiguredCode = "execution_not_configured"

func IsExecutionConfigurationItem(id domain.ItemID) bool {
	return strings.HasPrefix(string(id), ExecutionConfigurationItemPrefix)
}

func convergeExecutionConfiguration(
	ctx context.Context, st *store.Store, state ExecutionState, detail string, now func() time.Time,
) error {
	if !state.valid() {
		return fmt.Errorf("invalid execution state %q", state)
	}
	at := time.Now().UTC()
	if now != nil {
		at = now().UTC()
	}
	code, reason := executionStateDiagnostic(state, detail)
	return st.Write(ctx, func(tx *store.WriteTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		found := false
		for _, item := range items {
			if !IsExecutionConfigurationItem(item.ID) {
				continue
			}
			if !state.Runs() && item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == code &&
				item.Reason == reason {
				found = true
				continue
			}
			resolution := "Resolved when an execution driver was configured."
			if !state.Runs() {
				resolution = "Replaced by the card for the reason this daemon now runs no agents."
			}
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, at, resolution, nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		if state.Runs() || found {
			return nil
		}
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
			ID:        domain.ItemID(fmt.Sprintf("%s%d", ExecutionConfigurationItemPrefix, serverState.Revision+1)),
			ProjectID: "project-system", Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            reason,
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic: &domain.HealthDiagnostic{
				Code: code, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
			},
			DisplayNames: names, ItemVersion: 1,
			InterruptionClass: domain.InterruptionExceptional,
			CreatedAt:         &at, Posture: &posture, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	})
}

func convergeLeftOutProjects(
	ctx context.Context, st *store.Store, state ExecutionState, leftOut []LeftOutProject, now func() time.Time,
) error {
	switch state {
	case ExecutionConfigured:
	case ExecutionNotConfigured, ExecutionNoEnabledProject:
		leftOut = nil
	case ExecutionAuthorityInUse, ExecutionRigLeasePresent, ExecutionPaused, ExecutionSettingsRefused,
		ExecutionCompositionFailed, ExecutionJanitorMintHeld, ExecutionHostCheckFailed, ExecutionContainerCLIMissing:
		return nil
	}
	at := time.Now().UTC()
	if now != nil {
		at = now().UTC()
	}
	return st.Write(ctx, func(tx *store.WriteTx) error {
		reasons := map[domain.ProjectID]string{}
		for _, project := range leftOut {
			reasons[project.ProjectID] = leftOutReason(project)
		}
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range items {
			if !strings.HasPrefix(string(item.ID), leftOutProjectItemPrefix) {
				continue
			}
			reason, still := reasons[item.ProjectID]
			if still && item.Reason == reason {
				delete(reasons, item.ProjectID)
				continue
			}
			resolution := "Resolved when this daemon no longer leaves this project out."
			if still {
				resolution = "Replaced by the card for the reason this daemon now leaves this project out."
			}
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, at, resolution, nil)
			if err != nil {
				return err
			}
			item.ItemVersion++
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		for _, project := range slices.Sorted(maps.Keys(reasons)) {
			if err := putLeftOutCard(ctx, tx, project, reasons[project], at); err != nil {
				return err
			}
		}
		return nil
	})
}

func leftOutReason(project LeftOutProject) string {
	return fmt.Sprintf("This daemon runs agents but leaves project %s out: %s. To fix it, %s. Then run freesided "+
		"execution pause and, once the daemon has restarted without execution, freesided execution resume, which "+
		"restarts it with this project.", project.ProjectID, project.Cause, project.Fix)
}

func putLeftOutCard(ctx context.Context, tx *store.WriteTx, project domain.ProjectID, reason string, at time.Time) error {
	serverState, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
	names, err := tx.DisplayNamesFor(ctx, project, subject)
	if err != nil {
		return err
	}
	posture := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        domain.ItemID(fmt.Sprintf("%s%s-%d", leftOutProjectItemPrefix, project, serverState.Revision+1)),
		ProjectID: project, Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: leftOutProjectCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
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

const executionDriverlessScope = "This daemon provides pairing, stored state, and backups, " +
	"but does not run agents or simulate work."

func executionStateDiagnostic(state ExecutionState, detail string) (code, reason string) {
	switch state {
	case ExecutionConfigured:
		return "", ""
	case ExecutionNotConfigured:
		return ExecutionNotConfiguredCode, "Agent execution is not configured. " + executionDriverlessScope +
			" Follow the README's real-run setup instructions to enable execution."
	case ExecutionAuthorityInUse:
		return "app_authority_in_use", "Agent execution is off: another process, most likely a deputy run, " +
			"held the App authority when this daemon started. " + executionDriverlessScope +
			" This daemon restarts with execution on its own once the App authority is free. " +
			"Run freesided execution resume to retry at once."
	case ExecutionRigLeasePresent:
		return "rig_lease_present", "Agent execution is off: a production rig lease existed when this daemon " +
			"started, so another command holds or held the rig. " + executionDriverlessScope +
			" Once that command ends, run freesided execution resume to restart this daemon with execution. " +
			"If nothing holds the lease, it is stale: run freesided rig recover first."
	case ExecutionPaused:
		return "execution_paused", "Agent execution is paused: an operator ran freesided execution pause, " +
			"and this daemon finished its running work and restarted without execution, so a deputy run " +
			"can use the App authority. " + executionDriverlessScope +
			" Once the deputy run ends, run freesided execution resume to restart this daemon with execution."
	case ExecutionSettingsRefused:
		return string(state), "Agent execution is on, but the stored settings cannot run: " + detail + ". " +
			executionDriverlessScope + " Fix the section with freesided settings set, then run freesided " +
			"execution resume to restart this daemon with execution."
	case ExecutionNoEnabledProject:
		return string(state), "Agent execution is on, but no project is enabled. " + executionDriverlessScope +
			" Enable one with freesided settings set -project <project> -section enabled " +
			"-value '{\"enabled\":true}', then run " +
			"freesided execution resume to restart this daemon with execution."
	case ExecutionCompositionFailed:
		return string(state), "Agent execution is on, but the driver could not be composed from the stored " +
			"settings: " + detail + ". " + executionDriverlessScope + " Fix the cause, then run freesided " +
			"execution resume to restart this daemon with execution."
	case ExecutionJanitorMintHeld:
		return string(ExecutionCompositionFailed), "Agent execution is on, but " + detail + ". " +
			executionDriverlessScope + " No action is needed."
	case ExecutionHostCheckFailed:
		return string(state), "Agent execution is on, but a start check failed: " + detail + ". " +
			executionDriverlessScope + " Once it is fixed, run freesided execution resume to restart this " +
			"daemon with execution."
	case ExecutionContainerCLIMissing:
		return string(ExecutionHostCheckFailed), containerCLIMissingReason(detail)
	}
	return "", ""
}

const (
	janitorMintHoldLead      = "a grant-read token mint is held, so the installation janitor could not cover every App registration: "
	janitorMintHoldRetryLead = "The installation janitor's last mint hold ends at "
	janitorMintHoldRetryTail = ", and this daemon retries the start on its own then"
	janitorMintHoldTime      = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z`
)

var janitorMintHoldReason = regexp.MustCompile("^" + regexp.QuoteMeta("Agent execution is on, but "+janitorMintHoldLead) +
	`installation \d+ is held until ` + janitorMintHoldTime + `(?:; installation \d+ is held until ` + janitorMintHoldTime + `)*\. ` +
	regexp.QuoteMeta(janitorMintHoldRetryLead) + "(" + janitorMintHoldTime + ")" + regexp.QuoteMeta(janitorMintHoldRetryTail) +
	regexp.QuoteMeta(". "+executionDriverlessScope+" No action is needed.") + "$")

func janitorMintHoldDetail(holds *JanitorMintHoldsError) string {
	held := make([]string, 0, len(holds.Holds))
	for _, hold := range holds.Holds {
		held = append(held, fmt.Sprintf("installation %d is held until %s",
			hold.InstallationID, hold.HeldUntil.UTC().Format(time.RFC3339)))
	}
	return janitorMintHoldLead + strings.Join(held, "; ") + ". " + janitorMintHoldRetry(holds.RetryAt())
}

func janitorMintHoldRetry(at time.Time) string {
	return janitorMintHoldRetryLead + at.UTC().Format(time.RFC3339) + janitorMintHoldRetryTail
}

const containerCLIRecheckNotice = "This daemon checks the path again on its own and restarts with execution " +
	"once an executable container CLI there answers; freesided execution status shows its last check."

const containerCLIPathMark = "\x00"

var containerCLIMissingPattern = regexp.MustCompile("^" + strings.Replace(
	regexp.QuoteMeta(containerCLIMissingReason(containerCLICheckError(containerCLIPathMark, nil).Error())),
	containerCLIPathMark, "(.+)", 1) + "$")

func containerCLIMissingReason(detail string) string {
	return "Agent execution is on, but a start check failed: " + detail + ". " + executionDriverlessScope + " " +
		containerCLIRecheckNotice + " Run freesided execution resume to retry at once."
}

func ContainerCLIRecheckNotice(item domain.AttentionItem) (string, bool) {
	if !IsExecutionConfigurationItem(item.ID) || item.HealthDiagnostic == nil ||
		item.HealthDiagnostic.Code != string(ExecutionHostCheckFailed) {
		return "", false
	}
	match := containerCLIMissingPattern.FindStringSubmatch(item.Reason)
	if match == nil {
		return "", false
	}
	return "The host_tools.container start check found no container CLI at " + match[1] + ". " +
		containerCLIRecheckNotice, true
}

func JanitorMintHoldRetryNotice(item domain.AttentionItem) (string, bool) {
	if !IsExecutionConfigurationItem(item.ID) || item.HealthDiagnostic == nil ||
		item.HealthDiagnostic.Code != string(ExecutionCompositionFailed) {
		return "", false
	}
	match := janitorMintHoldReason.FindStringSubmatch(item.Reason)
	if match == nil {
		return "", false
	}
	at, err := time.Parse(time.RFC3339, match[1])
	if err != nil {
		return "", false
	}
	return janitorMintHoldRetry(at) + ".", true
}
