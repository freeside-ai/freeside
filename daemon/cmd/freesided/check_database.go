package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const checkDatabaseDirName = "check-database"

func runCheckDatabaseMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	context.AfterFunc(ctx, stop)
	err := runCheckDatabaseCommand(ctx, args, os.Stdout, os.Stderr, checkDatabaseSeams{})
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errCheckDatabaseUsage):
		fmt.Fprintln(os.Stderr, "freesided check-database:", err)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "freesided check-database:", err)
		os.Exit(1)
	}
}

var errCheckDatabaseUsage = errors.New("usage")

type checkDatabaseSeams struct {
	open func(context.Context, string, store.Options) (*store.Store, error)
}

func runCheckDatabaseCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, seams checkDatabaseSeams,
) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.Join(err, errors.New("the check panicked while reading the copy; the panic is not printed, since it can quote stored rows"))
		}
	}()
	flags := flag.NewFlagSet("freesided check-database", flag.ContinueOnError)
	flags.SetOutput(stderr)
	rawEnvironment := flags.String("environment", "", "tier the LaunchAgent daemon runs as: prod, dev, or ephemeral (required)")
	dbPath := flags.String("db", "", "the tier's live SQLite database (required)")
	stateDir := flags.String("state-dir", "", "the tier's state directory; the copy is made under it (required)")
	requireReviewApproval := flags.Bool("require-review-approval", false,
		"also require that every active trust profile approves the reviewer configuration this build would compose")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w: %w", errCheckDatabaseUsage, err)
	}
	if *rawEnvironment == "" || *dbPath == "" || *stateDir == "" || flags.NArg() != 0 {
		return fmt.Errorf("%w: -environment, -db, and -state-dir are required, and nothing else", errCheckDatabaseUsage)
	}
	env, err := parseEnvironment(*rawEnvironment)
	if err != nil {
		return fmt.Errorf("%w: %w", errCheckDatabaseUsage, err)
	}
	if *dbPath, err = filepath.Abs(*dbPath); err != nil {
		return fmt.Errorf("%w: -db: %w", errCheckDatabaseUsage, err)
	}
	if *stateDir, err = filepath.Abs(*stateDir); err != nil {
		return fmt.Errorf("%w: -state-dir: %w", errCheckDatabaseUsage, err)
	}
	if err := checkDatabaseEnvironment(env, *dbPath, *stateDir); err != nil {
		return fmt.Errorf("%w: %w", errCheckDatabaseUsage, err)
	}
	dir := filepath.Join(*stateDir, checkDatabaseDirName)
	if *dbPath == dir || strings.HasPrefix(*dbPath, dir+string(filepath.Separator)) {
		return fmt.Errorf("%w: -db %s is inside the check's own copy directory %s", errCheckDatabaseUsage, *dbPath, dir)
	}
	opts, err := config{Environment: env}.storeOptions()
	if err != nil {
		return err
	}
	if seams.open == nil {
		seams.open = store.Open //nolint:forbidigo // see above
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("live database: %w", err)
	}

	if err := removeCheckDatabaseDir(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	defer func() { err = errors.Join(err, removeCheckDatabaseDir(dir)) }()
	copyPath := filepath.Join(dir, "freeside.db")
	if err := copyLiveDatabase(ctx, *dbPath, copyPath); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(copyPath)
	if err != nil {
		return fmt.Errorf("inspect copy: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("copy %s is %v, want a regular file with mode 0600", copyPath, info.Mode())
	}

	before, err := store.ReadSchemaVersion(ctx, copyPath)
	if err != nil {
		return errors.New("the copy's schema version could not be read")
	}
	st, err := seams.open(ctx, copyPath, opts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		var migration *store.MigrationError
		if errors.As(err, &migration) {
			return fmt.Errorf("migration %s failed on the copy; the live database is unchanged", migration.Name)
		}
		var below *store.BelowBaselineError
		if errors.As(err, &below) {
			return fmt.Errorf("%w; the live database is unchanged", below)
		}
		return errors.New("this build could not open the copy; its migration history does not match this build's")
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	after, err := st.SchemaVersion(ctx)
	if err != nil {
		return errors.New("the migrated copy's schema version could not be read")
	}

	report, err := st.DecodeStoredRows(ctx)
	if err != nil {
		return err
	}
	if len(report.Failed) > 0 {
		return fmt.Errorf("these kinds of stored row failed to decode on the copy: %s", strings.Join(report.Failed, ", "))
	}

	discard := slog.New(slog.DiscardHandler)
	if err := daemoncompose.ConvergeStoredState(ctx, st, daemoncompose.ExecutionNotConfigured, "", nil, time.Now, discard); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		step := "an unnamed step"
		var stepErr *daemoncompose.StoredStateError
		if errors.As(err, &stepErr) {
			step = stepErr.Step
		}
		return fmt.Errorf("startup step %q failed on the copy", step)
	}
	if *requireReviewApproval {
		if err := checkReviewApproval(ctx, st, *stateDir); err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(stdout,
		"database check passed: schema %d to %d, %d kinds of stored row decoded, %d tables not walked%s\n",
		before, after, report.Walked, report.NotWalked, reviewApprovalNote(*requireReviewApproval))
	return err
}

var (
	errReviewApprovalMissing = errors.New("this build's reviewer configuration is not approved by " +
		"every active trust profile, so after the update the daemon would serve without executing. " +
		"The live database is unchanged")
	errReviewRepositoryMismatch = errors.New("a served repository's active trust profile doesn't read, or " +
		"names another repository ID than the project's repository setting, so after the update the daemon would serve " +
		"without executing. The live database is unchanged. Approving a reviewer digest doesn't fix this: " +
		"compare the setting (freesided settings show) with the repository's ID on GitHub, correct the one " +
		"that is wrong, and run the update again")
	errReviewApprovalUnchecked = errors.New("the reviewer approval check could not complete on the copy, " +
		"so whether this build would execute after the update is unknown. The live database is unchanged; " +
		"to find the cause, read the running daemon's freesided inspect status and the stored settings " +
		"(freesided settings show)")
)

func checkReviewApproval(ctx context.Context, st *store.Store, stateDir string) error {
	err := daemoncompose.CheckStoredReviewApproval(ctx, st, prodRunLaunch(stateDir, "", "", ""), time.Now())
	var unapproved *daemoncompose.StoredReviewUnapprovedError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &unapproved) && unapproved.ApprovableDigest == "":
		return errReviewRepositoryMismatch
	case unapproved != nil:
		return fmt.Errorf("%w. Before updating, review this build's reviewer configuration digest %s for every "+
			"repository with an active trust profile, approve it with freesided onboard -review-config-digest %s, "+
			"and run the update again (daemon/README.md, Prepare A Reviewer Change Before An Update)",
			errReviewApprovalMissing, unapproved.ApprovableDigest, unapproved.ApprovableDigest)
	default:
		return errReviewApprovalUnchecked
	}
}

func reviewApprovalNote(checked bool) string {
	if !checked {
		return ""
	}
	return ", reviewer configuration approved"
}

func checkDatabaseEnvironment(env environment, dbPath, stateDir string) error {
	paths := environmentPaths{DB: dbPath, StateDir: stateDir}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if err := checkEnvironment(env, home, paths, ""); err != nil {
		return err
	}
	if env == environmentEphemeral {
		accountHome, err := currentAccountHome()
		if err != nil {
			return err
		}
		return checkEnvironment(env, accountHome, paths, "")
	}
	return nil
}

func copyLiveDatabase(ctx context.Context, dbPath, copyPath string) error {
	access, err := openStoreOrControl(dbPath)
	if err != nil {
		return err
	}
	if access.client != nil {
		return callCommand(context.WithoutCancel(ctx), access.client, "/snapshot",
			snapshotRequest{Output: copyPath}, io.Discard)
	}
	return errors.Join(store.CopyDatabaseFile(ctx, dbPath, copyPath), access.Close())
}

func removeCheckDatabaseDir(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("could not remove the database copy under %s; remove it by hand: %w", dir, err)
	}
	return nil
}
