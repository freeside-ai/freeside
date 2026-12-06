package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

var safeTableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const outboxPublicationInsertTrigger = "outbox_publication_intent_requires_current_insert"

const (
	usageObservationsDeleteTrigger      = "usage_observations_append_only_delete"
	decisionActionSurfacesDeleteTrigger = "decision_action_surfaces_append_only_delete"
	comprehensionEventsDeleteTrigger    = "comprehension_events_append_only_delete"
	comprehensionDefectsDeleteTrigger   = "comprehension_defects_append_only_delete"
	followUpFilingIntentsDeleteTrigger  = "follow_up_filing_intents_append_only_delete"
	followUpFilingAttemptsDeleteTrigger = "follow_up_filing_attempts_append_only_delete"
	followUpFiledIssuesDeleteTrigger    = "follow_up_filed_issues_append_only_delete"
	issueCommentIntentsDeleteTrigger    = "issue_comment_intents_append_only_delete"
	issueCommentAttemptsDeleteTrigger   = "issue_comment_attempts_append_only_delete"
	postedIssueCommentsDeleteTrigger    = "posted_issue_comments_append_only_delete"
)

const canonicalOutboxPublicationInsertTriggerSQL = `CREATE TRIGGER outbox_publication_intent_requires_current_insert
BEFORE INSERT ON outbox
WHEN NEW.kind = 'publish.publication' AND NEW.payload_version NOT IN (3, 4)
BEGIN
    SELECT RAISE(ABORT, 'new publication intents require current payload version');
END`

const canonicalUsageObservationsDeleteTriggerSQL = `CREATE TRIGGER usage_observations_append_only_delete
BEFORE DELETE ON usage_observations
BEGIN
    SELECT RAISE(ABORT, 'usage observations are append-only');
END`

const canonicalDecisionActionSurfacesDeleteTriggerSQL = `CREATE TRIGGER decision_action_surfaces_append_only_delete
BEFORE DELETE ON decision_action_surfaces
BEGIN
    SELECT RAISE(ABORT, 'decision action surfaces are append-only');
END`

const canonicalComprehensionEventsDeleteTriggerSQL = `CREATE TRIGGER comprehension_events_append_only_delete
BEFORE DELETE ON comprehension_events
BEGIN
    SELECT RAISE(ABORT, 'comprehension events are append-only');
END`

const canonicalComprehensionDefectsDeleteTriggerSQL = `CREATE TRIGGER comprehension_defects_append_only_delete
BEFORE DELETE ON comprehension_defects
BEGIN
    SELECT RAISE(ABORT, 'comprehension defects are append-only');
END`

const canonicalFollowUpFilingIntentsDeleteTriggerSQL = `CREATE TRIGGER follow_up_filing_intents_append_only_delete
BEFORE DELETE ON follow_up_filing_intents
BEGIN
    SELECT RAISE(ABORT, 'follow-up filing intents are append-only');
END`

const canonicalFollowUpFilingAttemptsDeleteTriggerSQL = `CREATE TRIGGER follow_up_filing_attempts_append_only_delete
BEFORE DELETE ON follow_up_filing_attempts
BEGIN
    SELECT RAISE(ABORT, 'follow-up filing attempts are append-only');
END`

const canonicalFollowUpFiledIssuesDeleteTriggerSQL = `CREATE TRIGGER follow_up_filed_issues_append_only_delete
BEFORE DELETE ON follow_up_filed_issues
BEGIN
    SELECT RAISE(ABORT, 'filed follow-up issues are append-only');
END`

const canonicalIssueCommentIntentsDeleteTriggerSQL = `CREATE TRIGGER issue_comment_intents_append_only_delete
BEFORE DELETE ON issue_comment_intents
BEGIN
    SELECT RAISE(ABORT, 'issue comment intents are append-only');
END`

const canonicalIssueCommentAttemptsDeleteTriggerSQL = `CREATE TRIGGER issue_comment_attempts_append_only_delete
BEFORE DELETE ON issue_comment_attempts
BEGIN
    SELECT RAISE(ABORT, 'issue comment attempts are append-only');
END`

const canonicalPostedIssueCommentsDeleteTriggerSQL = `CREATE TRIGGER posted_issue_comments_append_only_delete
BEFORE DELETE ON posted_issue_comments
BEGIN
    SELECT RAISE(ABORT, 'posted issue comments are append-only');
END`

type deleteGuard struct {
	name         string
	canonicalSQL string
}

var appendOnlyDeleteGuards = []deleteGuard{
	{usageObservationsDeleteTrigger, canonicalUsageObservationsDeleteTriggerSQL},
	{decisionActionSurfacesDeleteTrigger, canonicalDecisionActionSurfacesDeleteTriggerSQL},
	{comprehensionEventsDeleteTrigger, canonicalComprehensionEventsDeleteTriggerSQL},
	{comprehensionDefectsDeleteTrigger, canonicalComprehensionDefectsDeleteTriggerSQL},
	{followUpFilingIntentsDeleteTrigger, canonicalFollowUpFilingIntentsDeleteTriggerSQL},
	{followUpFilingAttemptsDeleteTrigger, canonicalFollowUpFilingAttemptsDeleteTriggerSQL},
	{followUpFiledIssuesDeleteTrigger, canonicalFollowUpFiledIssuesDeleteTriggerSQL},
	{issueCommentIntentsDeleteTrigger, canonicalIssueCommentIntentsDeleteTriggerSQL},
	{issueCommentAttemptsDeleteTrigger, canonicalIssueCommentAttemptsDeleteTriggerSQL},
	{postedIssueCommentsDeleteTrigger, canonicalPostedIssueCommentsDeleteTriggerSQL},
}

var restoreLateCopyTables = []string{
	"external_finding_dispositions",
	"finding_dispositions",
	"runs",
}

func orderRestoredTables(tables []string) []string {
	ordered := make([]string, 0, len(tables))
	var late []string
	for _, table := range tables {
		if slices.Contains(restoreLateCopyTables, table) {
			late = append(late, table)
		} else {
			ordered = append(ordered, table)
		}
	}
	return append(ordered, late...)
}

func (s *Store) Checkpoint(ctx context.Context, path string) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("checkpoint into %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("checkpoint: restrict %s: %w", path, err)
	}
	return nil
}

func (s *Store) Restore(ctx context.Context, path string) (state ServerState, err error) {
	src := "file:" + (&url.URL{Path: path}).EscapedPath() + "?mode=ro"
	return s.restoreFromSource(ctx, src)
}

func (s *Store) restoreFromSource(
	ctx context.Context, src string,
) (state ServerState, err error) {
	epoch, err := randomEpoch()
	if err != nil {
		return ServerState{}, err
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return ServerState{}, fmt.Errorf("restore: %w", err)
	}
	defer func() { _ = conn.Close() }()

	cleanupCtx := context.WithoutCancel(ctx)

	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS restore_src`, src); err != nil {
		return ServerState{}, fmt.Errorf("restore: attach source: %w", err)
	}
	defer func() {
		if _, derr := conn.ExecContext(cleanupCtx, `DETACH DATABASE restore_src`); derr != nil && err == nil {
			err = fmt.Errorf("restore: detach: %w", derr)
		}
	}()

	if err := checkSchemaMatch(ctx, conn); err != nil {
		return ServerState{}, err
	}
	tables, err := restorableTables(ctx, conn)
	if err != nil {
		return ServerState{}, err
	}

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return ServerState{}, fmt.Errorf("restore: suspend foreign keys: %w", err)
	}
	defer func() {
		if _, ferr := conn.ExecContext(cleanupCtx, `PRAGMA foreign_keys = ON`); ferr != nil && err == nil {
			err = fmt.Errorf("restore: re-enable foreign keys: %w", ferr)
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return ServerState{}, fmt.Errorf("restore: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	publicationInsertTriggerSQL, err := suspendPublicationInsertTrigger(ctx, tx)
	if err != nil {
		return ServerState{}, err
	}
	suspendedDeleteGuards, err := suspendDeleteGuards(ctx, tx)
	if err != nil {
		return ServerState{}, err
	}

	for _, t := range tables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM main."`+t+`"`); err != nil { //nolint:gosec // G202: t is a validated identifier from sqlite_master, not user input
			return ServerState{}, fmt.Errorf("restore: clear %s: %w", t, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO main."`+t+`" SELECT * FROM restore_src."`+t+`"`); err != nil { //nolint:gosec // G202: t is a validated identifier from sqlite_master, not user input
			return ServerState{}, fmt.Errorf("restore: copy %s: %w", t, err)
		}
	}
	if err := restorePublicationInsertTrigger(ctx, tx, publicationInsertTriggerSQL); err != nil {
		return ServerState{}, err
	}
	if err := restoreDeleteGuards(ctx, tx, suspendedDeleteGuards); err != nil {
		return ServerState{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE main.server_state SET sync_epoch = ? WHERE id = 1`, epoch); err != nil {
		return ServerState{}, fmt.Errorf("restore: rotate epoch: %w", err)
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT sync_epoch, revision FROM main.server_state WHERE id = 1`).
		Scan(&state.SyncEpoch, &state.Revision); err != nil {
		return ServerState{}, fmt.Errorf("restore: read server_state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ServerState{}, fmt.Errorf("restore: commit: %w", err)
	}
	committed = true
	s.signalRevisionChanged()
	return state, nil
}

func (s *Store) restoreFromDatabase(
	ctx context.Context, source *sql.Conn,
) (state ServerState, err error) {
	epoch, err := randomEpoch()
	if err != nil {
		return ServerState{}, err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return ServerState{}, fmt.Errorf("restore: %w", err)
	}
	defer func() { _ = conn.Close() }()
	cleanupCtx := context.WithoutCancel(ctx)

	var liveSchema, checkpointSchema int
	if err := conn.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).
		Scan(&liveSchema); err != nil {
		return ServerState{}, fmt.Errorf("restore: read live schema version: %w", err)
	}
	if err := source.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).
		Scan(&checkpointSchema); err != nil {
		return ServerState{}, fmt.Errorf("restore: read checkpoint schema version: %w", err)
	}
	if liveSchema != checkpointSchema {
		return ServerState{}, fmt.Errorf(
			"restore: checkpoint schema version %d does not match live version %d",
			checkpointSchema, liveSchema)
	}
	tables, err := restorableTablesFromDatabase(ctx, source)
	if err != nil {
		return ServerState{}, err
	}

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return ServerState{}, fmt.Errorf("restore: suspend foreign keys: %w", err)
	}
	defer func() {
		if _, foreignKeyErr := conn.ExecContext(
			cleanupCtx, `PRAGMA foreign_keys = ON`,
		); foreignKeyErr != nil && err == nil {
			err = fmt.Errorf("restore: re-enable foreign keys: %w", foreignKeyErr)
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return ServerState{}, fmt.Errorf("restore: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	publicationInsertTriggerSQL, err := suspendPublicationInsertTrigger(ctx, tx)
	if err != nil {
		return ServerState{}, err
	}
	suspendedDeleteGuards, err := suspendDeleteGuards(ctx, tx)
	if err != nil {
		return ServerState{}, err
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM "`+table+`"`); err != nil { //nolint:gosec // validated schema identifier
			return ServerState{}, fmt.Errorf("restore: clear %s: %w", table, err)
		}
		if err := copyRestoredTable(ctx, source, tx, table); err != nil {
			return ServerState{}, err
		}
	}
	if err := restorePublicationInsertTrigger(ctx, tx, publicationInsertTriggerSQL); err != nil {
		return ServerState{}, err
	}
	if err := restoreDeleteGuards(ctx, tx, suspendedDeleteGuards); err != nil {
		return ServerState{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE server_state SET sync_epoch = ? WHERE id = 1`, epoch); err != nil {
		return ServerState{}, fmt.Errorf("restore: rotate epoch: %w", err)
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT sync_epoch, revision FROM server_state WHERE id = 1`).
		Scan(&state.SyncEpoch, &state.Revision); err != nil {
		return ServerState{}, fmt.Errorf("restore: read server_state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ServerState{}, fmt.Errorf("restore: commit: %w", err)
	}
	committed = true
	s.signalRevisionChanged()
	return state, nil
}

func suspendPublicationInsertTrigger(ctx context.Context, tx *sql.Tx) (string, error) {
	var definition string
	if err := tx.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`,
		outboxPublicationInsertTrigger,
	).Scan(&definition); err != nil {
		return "", fmt.Errorf("restore: read publication insert guard: %w", err)
	}
	if definition != canonicalOutboxPublicationInsertTriggerSQL {
		return "", fmt.Errorf("restore: publication insert guard definition is not canonical")
	}
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER "`+outboxPublicationInsertTrigger+`"`); err != nil {
		return "", fmt.Errorf("restore: suspend publication insert guard: %w", err)
	}
	return definition, nil
}

func restorePublicationInsertTrigger(ctx context.Context, tx *sql.Tx, definition string) error {
	if _, err := tx.ExecContext(ctx, definition); err != nil {
		return fmt.Errorf("restore: reinstate publication insert guard: %w", err)
	}
	return nil
}

func suspendDeleteGuards(ctx context.Context, tx *sql.Tx) ([]deleteGuard, error) {
	suspended := make([]deleteGuard, 0, len(appendOnlyDeleteGuards))
	for _, guard := range appendOnlyDeleteGuards {
		var definition string
		if err := tx.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`,
			guard.name,
		).Scan(&definition); err != nil {
			return nil, fmt.Errorf("restore: read %s guard: %w", guard.name, err)
		}
		if definition != guard.canonicalSQL {
			return nil, fmt.Errorf("restore: %s guard definition is not canonical", guard.name)
		}
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER "`+guard.name+`"`); err != nil {
			return nil, fmt.Errorf("restore: suspend %s guard: %w", guard.name, err)
		}
		suspended = append(suspended, guard)
	}
	return suspended, nil
}

func restoreDeleteGuards(ctx context.Context, tx *sql.Tx, guards []deleteGuard) error {
	for _, guard := range guards {
		if _, err := tx.ExecContext(ctx, guard.canonicalSQL); err != nil {
			return fmt.Errorf("restore: reinstate %s guard: %w", guard.name, err)
		}
	}
	return nil
}

func restorableTablesFromDatabase(ctx context.Context, source *sql.Conn) ([]string, error) {
	rows, err := source.QueryContext(ctx,
		`SELECT name FROM sqlite_master
		 WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schema_migrations'
		 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("restore: list checkpoint tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("restore: list checkpoint tables: %w", err)
		}
		if !safeTableName.MatchString(name) {
			return nil, fmt.Errorf("restore: refusing to copy table with unexpected name %q", name)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return orderRestoredTables(tables), nil
}

func copyRestoredTable(
	ctx context.Context, source *sql.Conn, target *sql.Tx, table string,
) error {
	rows, err := source.QueryContext(ctx, `SELECT * FROM "`+table+`"`) //nolint:gosec // validated schema identifier
	if err != nil {
		return fmt.Errorf("restore: read %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("restore: read %s columns: %w", table, err)
	}
	if len(columns) == 0 {
		return fmt.Errorf("restore: table %s has no columns", table)
	}
	insert := `INSERT INTO "` + table + `" VALUES (` + //nolint:gosec // validated schema identifier
		strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",") + `)`
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return fmt.Errorf("restore: read %s row: %w", table, err)
		}
		if _, err := target.ExecContext(ctx, insert, values...); err != nil {
			return fmt.Errorf("restore: copy %s row: %w", table, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("restore: read %s rows: %w", table, err)
	}
	return nil
}

func checkSchemaMatch(ctx context.Context, conn *sql.Conn) error {
	var live, ckpt int
	if err := conn.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM main.schema_migrations`).Scan(&live); err != nil {
		return fmt.Errorf("restore: read live schema version: %w", err)
	}
	if err := conn.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM restore_src.schema_migrations`).Scan(&ckpt); err != nil {
		return fmt.Errorf("restore: read checkpoint schema version: %w", err)
	}
	if live != ckpt {
		return fmt.Errorf("restore: checkpoint schema version %d does not match live version %d", ckpt, live)
	}
	return nil
}

func restorableTables(ctx context.Context, conn *sql.Conn) ([]string, error) {
	rows, err := conn.QueryContext(ctx,
		`SELECT name FROM main.sqlite_master
		 WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schema_migrations'
		 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("restore: list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("restore: list tables: %w", err)
		}
		if !safeTableName.MatchString(name) {
			return nil, fmt.Errorf("restore: refusing to copy table with unexpected name %q", name)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("restore: list tables: %w", err)
	}
	return orderRestoredTables(tables), nil
}
