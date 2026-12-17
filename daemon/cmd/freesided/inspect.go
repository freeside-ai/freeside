package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const inspectIndexVersion = "freeside-inspect-index-v1"

type inspectIndex struct {
	Version      string        `json:"version"`
	AsOfRevision int64         `json:"as_of_revision"`
	Reads        []inspectRead `json:"reads"`
	Tasks        []inspectTask `json:"tasks"`
}

type inspectRead struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	IDs     []string `json:"ids"`
	Version *string  `json:"version"`
}

type inspectTask struct {
	TaskID      domain.TaskID    `json:"task_id"`
	ProjectID   domain.ProjectID `json:"project_id"`
	CreatedAt   time.Time        `json:"created_at"`
	LatestRunID *domain.RunID    `json:"latest_run_id"`
}

func inspectReads() []inspectRead {
	index, record, health, proposals := inspectIndexVersion, taskRecordVersion, systemHealthVersion, proposalCardsVersion
	conversations, item, images := taskConversationsVersion, attentionItemReadVersion, projectImagesVersion
	modes, breakdown, availabilityRead := projectModesVersion, runBreakdownVersion, availabilityVersion
	return []inspectRead{
		{Name: "inspect", Command: "freesided inspect -db PATH", IDs: []string{}, Version: &index},
		{
			Name: "inspect task", Command: "freesided inspect task -db PATH -task TASK_ID",
			IDs: []string{"task_id"}, Version: &record,
		},
		{
			Name: "inspect conversations", Command: "freesided inspect conversations -db PATH -task TASK_ID",
			IDs: []string{"task_id"}, Version: &conversations,
		},
		{
			Name: "inspect item", Command: "freesided inspect item -db PATH -item ITEM_ID",
			IDs: []string{"item_id"}, Version: &item,
		},
		{Name: "inspect health", Command: "freesided inspect health -db PATH", IDs: []string{}, Version: &health},
		{Name: "inspect proposals", Command: "freesided inspect proposals -db PATH", IDs: []string{}, Version: &proposals},
		{Name: "inspect images", Command: "freesided inspect images -db PATH", IDs: []string{}, Version: &images},
		{Name: "inspect modes", Command: "freesided inspect modes -db PATH", IDs: []string{}, Version: &modes},
		{
			Name: "inspect run-breakdown", Command: "freesided inspect run-breakdown -db PATH [-run RUN_ID | -task TASK_ID] [-limit N]",
			IDs: []string{"run_id", "task_id"}, Version: &breakdown,
		},
		{
			Name: "inspect availability", Command: "freesided inspect availability -db PATH [-period DURATION] [-end RFC3339]",
			IDs: []string{}, Version: &availabilityRead,
		},
		{
			Name: "follow -snapshot", Command: "freesided follow -db PATH -run RUN_ID -snapshot",
			IDs: []string{"run_id"},
		},
		{Name: "comprehension", Command: "freesided comprehension -db PATH", IDs: []string{}},
		{Name: "cause-counts", Command: "freesided cause-counts -db PATH", IDs: []string{}},
		{Name: "ready-share", Command: "freesided ready-share -db PATH", IDs: []string{}},
		{Name: "auth list", Command: "freesided auth list -db PATH", IDs: []string{}},
	}
}

func runInspectMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := runInspectCommand(ctx, args, os.Stdout, os.Stderr)
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "freesided inspect:", err)
	stop()
	if errors.Is(err, observe.ErrUsage) {
		os.Exit(2)
	}
	os.Exit(1)
}

func runInspectCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	verb := "freesided inspect"
	wantTask := len(args) > 0 && args[0] == "task"
	wantConversations := len(args) > 0 && args[0] == "conversations"
	wantItem := len(args) > 0 && args[0] == "item"
	wantHealth := len(args) > 0 && args[0] == "health"
	wantProposals := len(args) > 0 && args[0] == "proposals"
	wantImages := len(args) > 0 && args[0] == "images"
	wantModes := len(args) > 0 && args[0] == "modes"
	wantRunBreakdown := len(args) > 0 && args[0] == "run-breakdown"
	wantAvailability := len(args) > 0 && args[0] == "availability"
	switch {
	case wantTask:
		verb, args = "freesided inspect task", args[1:]
	case wantConversations:
		verb, args = "freesided inspect conversations", args[1:]
	case wantItem:
		verb, args = "freesided inspect item", args[1:]
	case wantHealth:
		verb, args = "freesided inspect health", args[1:]
	case wantProposals:
		verb, args = "freesided inspect proposals", args[1:]
	case wantImages:
		verb, args = "freesided inspect images", args[1:]
	case wantModes:
		verb, args = "freesided inspect modes", args[1:]
	case wantRunBreakdown:
		verb, args = "freesided inspect run-breakdown", args[1:]
	case wantAvailability:
		verb, args = "freesided inspect availability", args[1:]
	}
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path (required)")
	approvedRecipes := digestSetFlag{}
	flags.Var(&approvedRecipes, "approved-recipe",
		"approved verification-recipe digest, used only when no daemon holds the database (repeatable)")
	taskID := new(string)
	if wantTask || wantConversations {
		taskID = flags.String("task", "", "task id (required)")
	} else if wantRunBreakdown {
		taskID = flags.String("task", "", "task id (optional; mutually exclusive with -run)")
	}
	runID := new(string)
	limit := new(int)
	if wantRunBreakdown {
		runID = flags.String("run", "", "run id (optional; mutually exclusive with -task and -limit)")
		limit = flags.Int("limit", defaultRunBreakdownLimit, fmt.Sprintf("maximum runs to return (1 to %d)", maxRunBreakdownLimit))
	}
	period, end := new(time.Duration), new(string)
	if wantAvailability {
		period = flags.Duration("period", defaultAvailabilityPeriod, "length of the window, ending at -end")
		end = flags.String("end", "", "end of the window, RFC 3339, exclusive (default now)")
	}
	itemID := new(string)
	if wantItem {
		itemID = flags.String("item", "", "attention item id (required)")
	}
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", observe.ErrUsage, err)
	}
	switch {
	case flags.NArg() != 0:
		return fmt.Errorf("%w: unexpected positional arguments: %v", observe.ErrUsage, flags.Args())
	case *dbPath == "":
		return fmt.Errorf("%w: -db is required", observe.ErrUsage)
	case (wantTask || wantConversations) && *taskID == "":
		return fmt.Errorf("%w: -task is required", observe.ErrUsage)
	case wantItem && *itemID == "":
		return fmt.Errorf("%w: -item is required", observe.ErrUsage)
	}
	route := "/inspect"
	var query url.Values
	read := func(ctx context.Context, st *store.Store) (any, error) {
		return readInspectIndexFrom(ctx, st)
	}
	if wantTask {
		route, read = "/tasks/"+url.PathEscape(*taskID)+"/record", func(ctx context.Context, st *store.Store) (any, error) {
			return readTaskRecordFrom(ctx, st, domain.TaskID(*taskID))
		}
	}
	if wantConversations {
		route, read = "/tasks/"+url.PathEscape(*taskID)+"/conversations", func(ctx context.Context, st *store.Store) (any, error) {
			return readTaskConversationsFrom(ctx, st, domain.TaskID(*taskID))
		}
	}
	if wantItem {
		route, read = "/items/"+url.PathEscape(*itemID), func(ctx context.Context, st *store.Store) (any, error) {
			return readAttentionItemFrom(ctx, st, domain.ItemID(*itemID))
		}
	}
	if wantHealth {
		route, read = "/system-health", func(ctx context.Context, st *store.Store) (any, error) {
			return readSystemHealthFrom(ctx, st)
		}
	}
	if wantProposals {
		route, read = "/proposal-cards", func(ctx context.Context, st *store.Store) (any, error) {
			return readProposalCardsFrom(ctx, st)
		}
	}
	if wantImages {
		route, read = "/project-images", func(ctx context.Context, st *store.Store) (any, error) {
			return readProjectImagesFrom(ctx, st)
		}
	}
	if wantModes {
		route, read = "/project-modes", func(ctx context.Context, st *store.Store) (any, error) {
			return readProjectModesFrom(ctx, st)
		}
	}
	if wantRunBreakdown {
		var runSet, taskSet, limitSet bool
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "run":
				runSet = true
			case "task":
				taskSet = true
			case "limit":
				limitSet = true
			}
		})
		selection, err := buildRunBreakdownSelection(*runID, runSet, *taskID, taskSet, *limit, limitSet)
		if err != nil {
			return err
		}
		route = "/run-breakdown"
		query = runBreakdownQuery(selection)
		read = func(ctx context.Context, st *store.Store) (any, error) {
			return readRunBreakdownFrom(ctx, st, selection)
		}
	}
	if wantAvailability {
		endSet := false
		flags.Visit(func(f *flag.Flag) { endSet = endSet || f.Name == "end" })
		selection, err := buildAvailabilitySelection(*period, *end, endSet)
		if err != nil {
			return err
		}
		route, query = "/availability", availabilityQuery(selection)
		read = func(ctx context.Context, st *store.Store) (any, error) {
			return readAvailabilityFrom(ctx, st, selection)
		}
	}
	handle, client, err := openCommandStore(ctx, *dbPath, store.Options{ApprovedRecipes: approvedRecipes}, storeExisting)
	if err != nil {
		return err
	}
	if client != nil {
		defer client.Close()
		var body json.RawMessage
		if err := client.get(ctx, route, query, &body); err != nil {
			return err
		}
		_, err := stdout.Write(append(body, '\n'))
		return err
	}
	value, readErr := read(ctx, handle.store)
	if err := errors.Join(readErr, handle.Close()); err != nil {
		if wantRunBreakdown && errors.Is(readErr, domain.ErrUnapprovedRecipe) {
			if _, noteErr := fmt.Fprintf(stderr, unapprovedRecipeErrorNote, len(approvedRecipes)); noteErr != nil {
				return errors.Join(err, noteErr)
			}
		}
		return err
	}
	if err := json.NewEncoder(stdout).Encode(value); err != nil {
		return err
	}
	if reporter, ok := value.(errorKindReporter); ok && reporter.hasErrorKind(taskRecordErrorUnapprovedRecipe) {
		_, err := fmt.Fprintf(stderr, unapprovedRecipeNote, len(approvedRecipes))
		return err
	}
	return nil
}

type errorKindReporter interface {
	hasErrorKind(kind taskRecordErrorKind) bool
}

const (
	unapprovedRecipeGuidance = " Pass -approved-recipe " +
		"once per digest the daemon was launched with: approved_recipe in <root>/daemon/settings.json " +
		"for a deputy root. The installed daemon's root approves each project's approved_recipe and " +
		"retained_recipes sections itself, so there it needs only a replaced recipe the project didn't retain.\n"
	unapprovedRecipeNote = "freesided inspect: this read approved %d verification recipes, so it " +
		"could not read evidence it reports as unapproved_recipe." + unapprovedRecipeGuidance
	unapprovedRecipeErrorNote = "freesided inspect: this read approved %d verification recipes, so it " +
		"could not read evidence naming an unapproved recipe." + unapprovedRecipeGuidance
)

func readTaskRecordFrom(ctx context.Context, st *store.Store, id domain.TaskID) (taskRecord, error) {
	var record taskRecord
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = readTaskRecord(ctx, tx, id, time.Now().UTC())
		return err
	})
	return record, err
}

func readInspectIndexFrom(ctx context.Context, st *store.Store) (inspectIndex, error) {
	var index inspectIndex
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		index, err = readInspectIndex(ctx, tx)
		return err
	})
	return index, err
}

func readInspectIndex(ctx context.Context, tx *store.ReadTx) (inspectIndex, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return inspectIndex{}, err
	}
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return inspectIndex{}, fmt.Errorf("list tasks: %w", err)
	}
	index := inspectIndex{
		Version: inspectIndexVersion, AsOfRevision: state.Revision,
		Reads: inspectReads(), Tasks: make([]inspectTask, 0, len(tasks)),
	}
	for _, snapshot := range tasks {
		task := snapshot.Value
		runIDs, err := tx.TaskRunIDs(ctx, task.ID)
		if err != nil {
			return inspectIndex{}, fmt.Errorf("task %q runs: %w", task.ID, err)
		}
		entry := inspectTask{TaskID: task.ID, ProjectID: task.ProjectID, CreatedAt: task.CreatedAt}
		if len(runIDs) > 0 {
			entry.LatestRunID = &runIDs[len(runIDs)-1]
		}
		index.Tasks = append(index.Tasks, entry)
	}
	return index, nil
}
