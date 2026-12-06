package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const stageIntentItemPrefix = "system-health-stage-intent-"

var stageIntentItemKind = healthItemKind{Prefix: stageIntentItemPrefix, Code: "stage_intent_quarantined"}

func heldClaudeRecovery(err error) bool {
	return errors.Is(err, claude.ErrRecoveryRetryable) || engine.MutableAdmissionPolicyRefusal(err)
}

func stageIntentCauseKey(failure claude.IntentFailure) string {
	return contentaddr.Hex(contentaddr.Sum([]byte(failure.Entry + "\x00" + string(failure.Cause))))[:12]
}

func stageIntentCause(failure claude.IntentFailure) healthCause {
	invocation := "an invocation the file does not name readably"
	if failure.Invocation != "" {
		invocation = "invocation " + string(failure.Invocation)
	}
	return healthCause{
		Reason: fmt.Sprintf(
			"Restart recovery quarantined the stage intent %q in %s (%s): %s The daemon reports the invocation "+
				"as running and never adopts or collects it, so its run stays open and keeps its usage-pool slot; "+
				"recovery does not rewrite or delete the intent, its export, or their records. The daemon log has "+
				"the full error. A task stop is refused until a start adopts the intent. To give the task up, freesided abandon "+
				"closes its workflow without collecting the invocation. %s Then restart; the item resolves at the "+
				"first start that no longer quarantines the intent.",
			failure.Entry, failure.Path, invocation, stageIntentFailureText(failure.Cause),
			stageIntentRepairText(failure.Cause)),
		Posture: domain.HealthPostureAdvisory, Impairs: domain.ImpairedCapabilityNone,
	}
}

func stageIntentFailureText(cause claude.QuarantineCause) string {
	switch cause {
	case claude.QuarantineUnreadable:
		return "the file could not be read or decoded, or is not named for the run it records."
	case claude.QuarantineUnauthenticated:
		return "the record failed the reconstruction check against the database and the ward journal."
	case claude.QuarantineExportConflict:
		return "its released export no longer matches the export record in the database."
	}
	return "recovery could not use it."
}

func stageIntentRepairText(cause claude.QuarantineCause) string {
	switch cause {
	case claude.QuarantineUnreadable:
		return "To resume the invocation, restore the intent file from a copy taken before it changed."
	case claude.QuarantineUnauthenticated:
		return "To resume the invocation, restore the intent file or the record the logged error names " +
			"from a copy taken before it changed."
	case claude.QuarantineExportConflict:
		return "To resume the invocation, restore the export directory the intent names, under ward-exports in " +
			"the state directory, from a copy taken before it changed."
	}
	return ""
}

func convergeStageIntentItems(
	ctx context.Context, st *store.Store, quarantined []claude.IntentFailure, now time.Time,
) error {
	causes := make(map[string]healthCause, len(quarantined))
	for _, failure := range quarantined {
		causes[stageIntentCauseKey(failure)] = stageIntentCause(failure)
	}
	return convergeHealthItems(ctx, st, stageIntentItemKind, causes, nil, now)
}
