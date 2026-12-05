package store

import (
	"context"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// restoreTargets names the stores a plaintext Restore of src's checkpoint
// can land in: src itself, whose live rows match the checkpoint, and an
// empty store, which holds none of the rows an insert trigger reads.
var restoreTargets = map[string]func(t *testing.T, src *Store) *Store{
	"over the live store": func(_ *testing.T, src *Store) *Store { return src },
	"into an empty store": func(t *testing.T, _ *Store) *Store {
		return openTemplateStoreAt(t, filepath.Join(t.TempDir(), "restored.db"), Options{})
	},
}

// TestRestoreKeepsFindingDispositions: plaintext Restore copies a
// disposition after the review round its insert trigger reads, so the row
// survives, and the trigger still guards later inserts.
func TestRestoreKeepsFindingDispositions(t *testing.T) {
	t.Parallel()
	for name, target := range restoreTargets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			src, want, finding := seedFindingDisposition(t)
			st := target(t, src)
			restoreCheckpoint(t, src, st)
			restoreCheckpoint(t, st, st)

			var got domain.ReviewDispositionRecord
			if err := st.Read(ctx, func(tx *ReadTx) error {
				var err error
				got, err = tx.GetFindingDisposition(ctx, want.FindingID, want.Round)
				return err
			}); err != nil {
				t.Fatalf("read restored disposition: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("restored disposition = %#v, want %#v", got, want)
			}

			foreign := finding
			foreign.ID = "finding-unlisted"
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, foreign) }); err != nil {
				t.Fatal(err)
			}
			outside := want
			outside.FindingID = foreign.ID
			body, err := encode(outside)
			if err != nil {
				t.Fatal(err)
			}
			_, err = st.db.ExecContext(ctx, putFindingDispositionSQL,
				outside.FindingID, outside.RunID, outside.Round,
				outside.Disposition, outside.Reason, outside.RemediationInvocationID,
				formatTime(outside.CreatedAt), reviewBodyDigest(body), body)
			if err == nil || !strings.Contains(err.Error(), "finding does not belong to review round") {
				t.Fatalf("direct insert outside the round after restore = %v, want the trigger's refusal", err)
			}
		})
	}
}

// TestRestoreKeepsExternalFindingDispositions is the same check for an
// external disposition, whose trigger reads the cycle's review record and
// its outbox authority.
func TestRestoreKeepsExternalFindingDispositions(t *testing.T) {
	t.Parallel()
	for name, target := range restoreTargets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedExternalCycle(t)
			want := f.decided(t, f.second, domain.ReviewDispositionDeferred)
			if err := f.put(want); err != nil {
				t.Fatalf("put: %v", err)
			}
			restored := f
			restored.st = target(t, f.st)
			restoreCheckpoint(t, f.st, restored.st)
			restoreCheckpoint(t, restored.st, restored.st)

			got, err := restored.get(want)
			if err != nil {
				t.Fatalf("read restored disposition: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("restored disposition = %#v, want %#v", got, want)
			}

			outside := want
			outside.Round = f.otherBase.Round
			err = restored.insertRaw(t, outside)
			if err == nil || !strings.Contains(err.Error(),
				"external finding does not belong to an external review cycle round") {
				t.Fatalf("direct insert outside the cycle after restore = %v, want the trigger's refusal", err)
			}
		})
	}
}

// TestLocalBackupProducerRestoresFindingDispositions: the producer's restore
// test, which copies an encrypted checkpoint into an empty store, accepts a
// store holding either kind of disposition, so the checkpoint installs with
// a recorded restore test.
func TestLocalBackupProducerRestoresFindingDispositions(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]func(*testing.T) *Store{
		"finding disposition": func(t *testing.T) *Store {
			st, _, _ := seedFindingDisposition(t)
			return st
		},
		"external finding disposition": func(t *testing.T) *Store {
			f := seedExternalCycle(t)
			if err := f.put(f.decided(t, f.second, domain.ReviewDispositionDeferred)); err != nil {
				t.Fatalf("put: %v", err)
			}
			return f.st
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := seed(t)
			files, err := NewDefaultLocalBackupFiles(filepath.Join(t.TempDir(), "freeside.db"))
			if err != nil {
				t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
			}
			// The external fixture's outbox rows reference no blob this test
			// needs; the extractors only let the producer compute a complete
			// closure so it reaches its restore test.
			noBlobs := func(QueueEntry) ([]domain.Digest, error) { return nil, nil }
			if _, err := files.NewCheckpointHealthSource(schemaCheckpointArtifacts{}, nil,
				map[string]BackupPayloadDigestExtractor{
					"publish.publication":             noBlobs,
					"publication_successor_authority": noBlobs,
				}); err != nil {
				t.Fatalf("NewCheckpointHealthSource: %v", err)
			}
			producer, err := files.NewProducer(st)
			if err != nil {
				t.Fatalf("NewProducer: %v", err)
			}
			if err := producer.Maintain(ctx); err != nil {
				t.Fatalf("Maintain: %v", err)
			}
			current := schemaTestBackupHealthContext(t, ctx, st)
			snapshot, _, found, err := inspectEncryptedCheckpoint(
				ctx, current.SchemaVersion, files, true, files.approvedRecipes, files.payloadExtractors)
			if err != nil || !found {
				t.Fatalf("inspect sealed checkpoint: found=%v, err=%v", found, err)
			}
			if snapshot.restoredAt.IsZero() {
				t.Fatal("sealed checkpoint has no successful restore test")
			}
		})
	}
}

// insertTriggerRestoreHandling classifies every insert trigger in the
// migrated schema by how restore copes with it.
var insertTriggerRestoreHandling = map[string]string{
	// The trigger reads rows in other tables, so restore copies its table
	// after every other table (restoreLateCopyTables).
	"runs_task_insert":                                     "late-copy",
	"finding_disposition_requires_round_finding":           "late-copy",
	"external_finding_disposition_requires_admitted_cycle": "late-copy",
	// Restore drops the trigger and reinstates it before commit.
	outboxPublicationInsertTrigger: "suspended",
	// The trigger only rejects a row that conflicts with one already in
	// another table; a consistent checkpoint holds no such pair, and the
	// trigger needs nothing copied first.
	"execution_exports_exclude_outcomes":       "exclusion",
	"execution_outcomes_exclude_exports":       "exclusion",
	"review_record_rejects_failure":            "exclusion",
	"review_failure_rejects_record":            "exclusion",
	"shadow_review_rejects_routed_invocation":  "exclusion",
	"routed_review_rejects_shadow_invocation":  "exclusion",
	"review_failure_rejects_shadow_invocation": "exclusion",
	"review_retry_rejects_shadow_invocation":   "exclusion",
	"routed_review_finding_rejects_shadow":     "exclusion",
	"shadow_review_finding_rejects_routed":     "exclusion",
}

var insertTriggerSQL = regexp.MustCompile(`(?is)^\s*CREATE\s+TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?\S+\s+(?:BEFORE\s+|AFTER\s+|INSTEAD\s+OF\s+)?INSERT\s+ON\s`)

// TestRestoreClassifiesEveryInsertTrigger keeps restore's copy order in step
// with the schema: a new insert trigger fails here until it is classified,
// and a trigger that reads other tables must have its table registered in
// restoreLateCopyTables, or restore of a store holding its rows fails.
func TestRestoreClassifiesEveryInsertTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	rows, err := st.db.QueryContext(ctx,
		`SELECT name, tbl_name, sql FROM sqlite_master WHERE type = 'trigger' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	var lateTables []string
	for rows.Next() {
		var name, table, definition string
		if err := rows.Scan(&name, &table, &definition); err != nil {
			t.Fatal(err)
		}
		if !insertTriggerSQL.MatchString(definition) {
			// A header the pattern cannot read must not let an insert
			// trigger skip classification.
			header, _, _ := strings.Cut(strings.ToUpper(definition), "BEGIN")
			if strings.Contains(header, "INSERT") {
				t.Errorf("cannot read the event of trigger %s: %s", name, header)
			}
			continue
		}
		seen[name] = true
		switch insertTriggerRestoreHandling[name] {
		case "late-copy":
			if !slices.Contains(restoreLateCopyTables, table) {
				t.Errorf("trigger %s reads other tables, but its table %s is not in restoreLateCopyTables",
					name, table)
			}
			lateTables = append(lateTables, table)
		case "suspended", "exclusion":
		default:
			t.Errorf("insert trigger %s on %s is unclassified: if it requires rows in another table, "+
				"register %s in restoreLateCopyTables (restore.go); then classify it here", name, table, table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range insertTriggerRestoreHandling {
		if !seen[name] {
			t.Errorf("classified insert trigger %s is not in the schema", name)
		}
	}
	for _, table := range restoreLateCopyTables {
		if !slices.Contains(lateTables, table) {
			t.Errorf("restoreLateCopyTables lists %s, but no late-copy trigger is on it", table)
		}
	}
}

// deleteTriggerRestoreExclusions maps each delete trigger restore may leave in
// place to the reason it may. An entry belongs here only for a trigger that
// never fires during restore: one on a table restore doesn't clear
// (schema_migrations or an sqlite_ table), or an INSTEAD OF trigger on a view.
// Every other delete trigger goes in appendOnlyDeleteGuards (restore.go),
// including one that never raises, because its side effects would run on
// every row restore deletes.
var deleteTriggerRestoreExclusions = map[string]string{}

var deleteTriggerSQL = regexp.MustCompile(`(?is)^\s*CREATE\s+TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?\S+\s+(?:BEFORE\s+|AFTER\s+|INSTEAD\s+OF\s+)?DELETE\s+ON\s`)

// TestRestoreSuspendsEveryDeleteGuard keeps appendOnlyDeleteGuards in step
// with the schema. An unlisted trigger stays in place while restore deletes
// every table's rows, so it fires only once its table holds a row, which a
// test store rarely does: an unlisted append-only guard would first fail a
// real restore, and a trigger that writes would change other tables' rows
// during one. Listed guards need no check here, since every restore fails
// when one is missing or not canonical.
func TestRestoreSuspendsEveryDeleteGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	rows, err := st.db.QueryContext(ctx,
		`SELECT name, tbl_name, sql FROM sqlite_master WHERE type = 'trigger' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	for rows.Next() {
		var name, table, definition string
		if err := rows.Scan(&name, &table, &definition); err != nil {
			t.Fatal(err)
		}
		if !deleteTriggerSQL.MatchString(definition) {
			// A header the pattern cannot read must not let a delete
			// trigger skip the check.
			header, _, _ := strings.Cut(strings.ToUpper(definition), "BEGIN")
			if strings.Contains(header, "DELETE") {
				t.Errorf("cannot read the event of trigger %s: %s", name, header)
			}
			continue
		}
		seen[name] = true
		listed := slices.ContainsFunc(appendOnlyDeleteGuards, func(g deleteGuard) bool { return g.name == name })
		if _, excluded := deleteTriggerRestoreExclusions[name]; !listed && !excluded {
			t.Errorf("delete trigger %s on %s is not suspended by restore: add a deleteGuard with its "+
				"canonical SQL to appendOnlyDeleteGuards (restore.go), or, if it never fires during restore, "+
				"add it to deleteTriggerRestoreExclusions with the reason", name, table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range deleteTriggerRestoreExclusions {
		if !seen[name] {
			t.Errorf("excluded delete trigger %s is not in the schema", name)
		}
	}
}

// restoreCheckpoint checkpoints src and restores that checkpoint into dst
// with the plaintext Restore path.
func restoreCheckpoint(t *testing.T, src, dst *Store) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := src.Checkpoint(ctx, path); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if _, err := dst.Restore(ctx, path); err != nil {
		t.Fatalf("restore: %v", err)
	}
}

func TestRestoreRefusesATableNameThatIsNotAPlainIdentifier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	if _, err := st.db.ExecContext(ctx, `CREATE TABLE "odd name" (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create oddly named table: %v", err)
	}
	path := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := st.Checkpoint(ctx, path); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if _, err := st.Restore(ctx, path); err == nil || !strings.Contains(err.Error(), "unexpected name") {
		t.Fatalf("Restore = %v, want the oddly named table refused", err)
	}
}

func TestRestoreLateCopyTriggersReadNoOtherLateTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	for name, handling := range insertTriggerRestoreHandling {
		if handling != "late-copy" {
			continue
		}
		var table, definition string
		if err := st.db.QueryRowContext(ctx,
			`SELECT tbl_name, sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, name,
		).Scan(&table, &definition); err != nil {
			t.Fatalf("read trigger %s: %v", name, err)
		}
		for _, late := range restoreLateCopyTables {
			if late == table {
				continue
			}
			if regexp.MustCompile(`\b` + late + `\b`).MatchString(definition) {
				t.Errorf("late-copy trigger %s on %s reads late-copy table %s, so one late group no longer suffices",
					name, table, late)
			}
		}
	}
}

func driftTrigger(t *testing.T, st *Store, name string) {
	t.Helper()
	ctx := context.Background()
	var definition string
	if err := st.db.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, name,
	).Scan(&definition); err != nil {
		t.Fatalf("read trigger %s: %v", name, err)
	}
	drifted := strings.Replace(definition, "BEGIN", "BEGIN\n   ", 1)
	if drifted == definition {
		t.Fatalf("trigger %s has no BEGIN to drift", name)
	}
	if _, err := st.db.ExecContext(ctx, `DROP TRIGGER "`+name+`"`); err != nil {
		t.Fatalf("drop trigger %s: %v", name, err)
	}
	if _, err := st.db.ExecContext(ctx, drifted); err != nil {
		t.Fatalf("recreate drifted trigger %s: %v", name, err)
	}
}

func TestRestoreRefusesADriftedSuspendedTrigger(t *testing.T) {
	t.Parallel()
	for _, name := range []string{outboxPublicationInsertTrigger, usageObservationsDeleteTrigger} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
			path := filepath.Join(t.TempDir(), "checkpoint.db")
			if err := st.Checkpoint(ctx, path); err != nil {
				t.Fatalf("checkpoint: %v", err)
			}
			driftTrigger(t, st, name)
			if _, err := st.Restore(ctx, path); err == nil || !strings.Contains(err.Error(), "not canonical") {
				t.Fatalf("Restore = %v, want the drifted trigger refused", err)
			}
		})
	}
}

func TestRestoreReinstatesEverySuspendedTriggerCanonically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	restoreCheckpoint(t, st, st)
	want := map[string]string{outboxPublicationInsertTrigger: canonicalOutboxPublicationInsertTriggerSQL}
	for _, guard := range appendOnlyDeleteGuards {
		want[guard.name] = guard.canonicalSQL
	}
	for name, canonical := range want {
		var definition string
		if err := st.db.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, name,
		).Scan(&definition); err != nil {
			t.Fatalf("read trigger %s after restore: %v", name, err)
		}
		if definition != canonical {
			t.Fatalf("trigger %s after restore = %q, want the canonical definition", name, definition)
		}
	}
}
