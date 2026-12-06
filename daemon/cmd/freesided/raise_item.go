package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type raiseAlert string

const (
	raiseAlertStall        raiseAlert = "stall"
	raiseAlertHeldWork     raiseAlert = "held-work"
	raiseAlertReviewGrowth raiseAlert = "review-growth"
)

var AllRaiseAlerts = []raiseAlert{
	raiseAlertStall,
	raiseAlertHeldWork,
	raiseAlertReviewGrowth,
}

func (a raiseAlert) valid() bool {
	switch a {
	case raiseAlertStall, raiseAlertHeldWork, raiseAlertReviewGrowth:
		return true
	default:
		return false
	}
}

func (a raiseAlert) needsRun() bool {
	switch a {
	case raiseAlertHeldWork, raiseAlertReviewGrowth:
		return true
	case raiseAlertStall:
		return false
	}
	return false
}

const (
	raiseItemRoute = "/attention/raise"

	raisedMarker = "synthetic-raise-item"
)

var errRaiseItemNoDaemon = errors.New(
	"raise-item needs a running daemon started with -environment " + string(environmentEphemeral) +
		"; no daemon holds this database")

func runRaiseItemMain(args []string) {
	cfg, list, err := parseRaiseItemCommand(args, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided raise-item:", err)
		os.Exit(2)
	}
	if list {
		if err := writeRaiseAlerts(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	result, err := runRaiseItemCommand(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
}

func writeRaiseAlerts(w io.Writer) error {
	for _, alert := range AllRaiseAlerts {
		if _, err := fmt.Fprintln(w, alert); err != nil {
			return err
		}
	}
	return nil
}

func parseRaiseItemCommand(args []string, stderr io.Writer) (_ raiseItemCommandConfig, list bool, _ error) {
	flags := flag.NewFlagSet("freesided raise-item", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listAlerts := flags.Bool("list", false, "print the alert names and exit")
	dbPath := flags.String("db", "", "SQLite database path of the running daemon (required)")
	alert := flags.String("alert", "", "alert whose item to raise (required; see -list)")
	run := flags.String("run", "", "run the item is about (required by held-work and review-growth)")
	if err := flags.Parse(args); err != nil {
		return raiseItemCommandConfig{}, false, err
	}
	if flags.NArg() != 0 {
		return raiseItemCommandConfig{}, false, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *listAlerts {
		if flags.NFlag() != 1 {
			return raiseItemCommandConfig{}, false, errors.New("-list takes no other flag")
		}
		return raiseItemCommandConfig{}, true, nil
	}
	cfg := raiseItemCommandConfig{DBPath: *dbPath, Alert: raiseAlert(*alert), RunID: domain.RunID(*run)}
	if err := validateRaiseItemConfig(cfg); err != nil {
		return raiseItemCommandConfig{}, false, err
	}
	return cfg, false, nil
}

type raiseItemCommandConfig struct {
	DBPath string
	Alert  raiseAlert
	RunID  domain.RunID
}

type raiseItemResult struct {
	ItemID domain.ItemID        `json:"item_id"`
	Type   domain.AttentionType `json:"type"`
	Alert  raiseAlert           `json:"alert"`
}

func validateRaiseItemConfig(cfg raiseItemCommandConfig) error {
	switch {
	case cfg.DBPath == "":
		return errors.New("-db is required")
	case cfg.Alert == "":
		return errors.New("-alert is required")
	case !cfg.Alert.valid():
		return fmt.Errorf("-alert %q is not one of %v", cfg.Alert, AllRaiseAlerts)
	case cfg.Alert.needsRun() && cfg.RunID == "":
		return fmt.Errorf("-alert %s requires -run", cfg.Alert)
	case !cfg.Alert.needsRun() && cfg.RunID != "":
		return fmt.Errorf("-alert %s takes no -run", cfg.Alert)
	default:
		return nil
	}
}

func runRaiseItemCommand(ctx context.Context, cfg raiseItemCommandConfig) (raiseItemResult, error) {
	if err := validateRaiseItemConfig(cfg); err != nil {
		return raiseItemResult{}, fmt.Errorf("raise-item: %w", err)
	}
	access, err := openStoreOrControl(cfg.DBPath)
	if err != nil {
		return raiseItemResult{}, fmt.Errorf("raise-item: %w", err)
	}
	if access.client == nil {
		return raiseItemResult{}, errors.Join(errRaiseItemNoDaemon, access.Close())
	}
	defer access.client.Close()
	cfg.DBPath = access.client.dbPath
	var result raiseItemResult
	err = access.client.call(ctx, raiseItemRoute, cfg, &result)
	return result, err
}

func raiseItem(
	ctx context.Context, st *store.Store, env environment, now time.Time, req raiseItemCommandConfig,
) (raiseItemResult, error) {
	if env != environmentEphemeral {
		return raiseItemResult{}, fmt.Errorf(
			"raise-item requires a daemon started with -environment %s, not %q", environmentEphemeral, env)
	}
	if err := validateRaiseItemConfig(req); err != nil {
		return raiseItemResult{}, fmt.Errorf("raise-item: %w", err)
	}
	var item domain.AttentionItem
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		item, err = raisedItem(ctx, tx, req, now)
		if err != nil {
			return err
		}
		if err := signet.ValidateItemIntake(item); err != nil {
			return err
		}
		if item.Subject.Type == domain.SubjectTask {
			return tx.PutTaskAttentionItem(ctx, item, req.RunID)
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		return raiseItemResult{}, fmt.Errorf("raise-item: %s: %w", req.Alert, err)
	}
	return raiseItemResult{ItemID: item.ID, Type: item.Type, Alert: req.Alert}, nil
}

func requireCompletedRun(ctx context.Context, tx *store.WriteTx, runID domain.RunID) error {
	declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
	if err == nil {
		_, err = tx.GetWorkUnitCompletion(ctx, declaration.ID)
	}
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("run %q has no recorded completion, and this alert needs a run whose work unit is complete",
			runID)
	}
	return err
}

func raisedItem(
	ctx context.Context, tx *store.WriteTx, req raiseItemCommandConfig, now time.Time,
) (domain.AttentionItem, error) {
	switch req.Alert {
	case raiseAlertStall:
		return daemoncompose.InvocationStalledItem(ctx, tx, raisedMarker, daemoncompose.StallInterval(0), now)
	case raiseAlertHeldWork:
		return raisedHeldWorkItem(ctx, tx, req.RunID, now)
	case raiseAlertReviewGrowth:
		return raisedReviewGrowthItem(ctx, tx, req.RunID, now)
	}
	return domain.AttentionItem{}, fmt.Errorf("alert %q is not one of %v", req.Alert, AllRaiseAlerts)
}

func raisedHeldWorkItem(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, now time.Time,
) (domain.AttentionItem, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("run %q: %w", runID, err)
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	id := domain.ItemID(fmt.Sprintf("%s%s-%d", daemoncompose.RaisedHeldWorkItemPrefix, runID, state.Revision+1))
	hold := domain.RunHoldObservation{
		RunID: runID, Reason: domain.HoldAdmissionPolicyRefused, FirstObservedAt: now, LastObservedAt: now,
	}
	return engine.HeldWorkNoticeItem(ctx, tx, id, run, hold, now)
}

func raisedReviewGrowthItem(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, now time.Time,
) (domain.AttentionItem, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("run %q: %w", runID, err)
	}
	if err := requireCompletedRun(ctx, tx, runID); err != nil {
		return domain.AttentionItem{}, err
	}
	policy, err := tx.ReviewConvergencePolicy(ctx, runID)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	round, err := raisedReviewRound(ctx, &tx.ReadTx, runID)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	cause := domain.ReviewDiminishingGrowthWithoutBlockers
	itemID := store.ReviewDiminishingItemID(runID, round)
	reason, err := store.ReviewDiminishingReason(store.ReviewDiminishingBinding{
		ItemID: itemID, RunID: runID, Round: round, HeadSHA: raisedMarker,
		FindingIDs:         []domain.FindingID{raisedMarker},
		AdjudicationDigest: raisedDigest("adjudication"),
		FindingBatchDigest: raisedDigest("finding-batch"),
		PolicyDigest:       policy.Digest, ContinueWhile: policy.ContinueWhile,
		LowValueStreakBeforeAttention: policy.LowValueStreakBeforeAttention,
		HardRoundLimit:                policy.HardRoundLimit,
		Cause:                         cause,
	})
	if err != nil {
		return domain.AttentionItem{}, err
	}
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
	names, err := tx.DisplayNamesFor(ctx, run.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: run.ProjectID, Subject: subject,
		Type: domain.AttentionReviewDiminishing, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: store.ReviewDiminishingRequestedActions(round, policy.HardRoundLimit),
		PRHeadSHA:         raisedMarker,
		ReviewDiminishing: &domain.ReviewDiminishingFacts{Cause: cause},
		DisplayNames:      names,
		ItemVersion:       1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &now, Status: domain.StatusOpen,
	}, nil)
}

func raisedReviewRound(ctx context.Context, tx *store.ReadTx, runID domain.RunID) (int, error) {
	records, err := tx.ListReviewRecords(ctx, runID)
	if err != nil {
		return 0, err
	}
	last := 0
	for _, record := range records {
		last = max(last, record.Round)
	}
	round := last + 2
	for {
		_, err := tx.GetAttentionItem(ctx, store.ReviewDiminishingItemID(runID, round))
		if errors.Is(err, store.ErrNotFound) {
			return round, nil
		}
		if err != nil {
			return 0, err
		}
		round++
	}
}

func raisedDigest(label string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(raisedMarker + "/" + label)))
}
