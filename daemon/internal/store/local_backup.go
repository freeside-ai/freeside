package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type BackupArtifactStore interface {
	Verify(domain.Digest) (bool, error)
}

type BackupPayloadDigestExtractor func(QueueEntry) ([]domain.Digest, error)

var ErrBackupClosureIncomplete = fmt.Errorf(
	"%w: a durable task's references are not reconstructable by this binary",
	domain.ErrArtifactClosureIncomplete)

type artifactClosure struct {
	digests []domain.Digest
	gap     error
}

func rejectBackupDuplicateJSONKeys(payload []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	if err := checkBackupJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("backup JSON contains more than one top-level value")
		}
		return err
	}
	return nil
}

func checkBackupJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("backup JSON object key is not a string")
			}
			folded := strings.ToLower(key)
			if _, duplicate := seen[folded]; duplicate {
				return errors.New("backup JSON object contains a duplicate key")
			}
			seen[folded] = struct{}{}
			if err := checkBackupJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("backup JSON object is not terminated")
		}
	case '[':
		for decoder.More() {
			if err := checkBackupJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("backup JSON array is not terminated")
		}
	default:
		return errors.New("backup JSON contains an unexpected delimiter")
	}
	return nil
}

func (c *artifactClosure) recordGap(gap error) {
	if c.gap == nil {
		c.gap = gap
	}
}

const (
	localBackupMarkerSchemaVersion = 15
	DefaultLocalCheckpointMaxAge   = 24 * time.Hour
	DefaultLocalRestoreTestMaxAge  = 30 * 24 * time.Hour
)

type LocalCheckpointHealthOptions struct {
	CheckpointPath    string
	RestoreTestPath   string
	Artifacts         BackupArtifactStore
	ApprovedRecipes   map[domain.Digest]bool
	PayloadExtractors map[string]BackupPayloadDigestExtractor
	CheckpointMaxAge  time.Duration
	RestoreTestMaxAge time.Duration
	Now               func() time.Time
}

type LocalBackupFiles struct {
	dir               string
	checkpointPath    string
	restoreTestPath   string
	encryptionKey     []byte
	artifacts         BackupArtifactStore
	approvedRecipes   map[domain.Digest]bool
	payloadExtractors map[string]BackupPayloadDigestExtractor
	mu                sync.RWMutex
	liveClosureGap    atomic.Bool
}

type localCheckpointHealthSource struct {
	files             *LocalBackupFiles
	artifacts         BackupArtifactStore
	approvedRecipes   map[domain.Digest]bool
	payloadExtractors map[string]BackupPayloadDigestExtractor
	checkpointMaxAge  time.Duration
	restoreTestMaxAge time.Duration
	now               func() time.Time
}

func NewDefaultLocalBackupFiles(dbPath string) (*LocalBackupFiles, error) {
	dir, checkpointPath, restoreTestPath, err := defaultLocalBackupPaths(dbPath)
	if err != nil {
		return nil, fmt.Errorf("local backup files: %w", err)
	}
	key, err := loadOrCreateBackupEncryptionKey(dbPath, checkpointPath)
	if err != nil {
		return nil, fmt.Errorf("local backup files: %w", err)
	}
	return &LocalBackupFiles{
		dir: dir, checkpointPath: checkpointPath, restoreTestPath: restoreTestPath,
		encryptionKey: key,
	}, nil
}

func NewEncryptedLocalBackupFiles(
	checkpointPath string, encryptionKey []byte,
) (*LocalBackupFiles, error) {
	if checkpointPath == "" {
		return nil, errors.New("encrypted local backup files: empty checkpoint path")
	}
	if len(encryptionKey) != backupEncryptionKeySize {
		return nil, fmt.Errorf("encrypted local backup files: key is %d bytes, want %d",
			len(encryptionKey), backupEncryptionKeySize)
	}
	dir := filepath.Dir(checkpointPath)
	return &LocalBackupFiles{
		dir:             dir,
		checkpointPath:  checkpointPath,
		restoreTestPath: filepath.Join(dir, legacyRestoreTestFilename),
		encryptionKey:   slices.Clone(encryptionKey),
	}, nil
}

func (f *LocalBackupFiles) NewCheckpointHealthSource(
	artifacts BackupArtifactStore,
	approvedRecipes map[domain.Digest]bool,
	payloadExtractors map[string]BackupPayloadDigestExtractor,
) (BackupHealthSource, error) {
	opts := LocalCheckpointHealthOptions{
		Artifacts:         artifacts,
		ApprovedRecipes:   approvedRecipes,
		PayloadExtractors: payloadExtractors,
	}
	if f == nil || len(f.encryptionKey) == 0 {
		return nil, errors.New("encrypted checkpoint health: missing encryption key")
	}
	f.artifacts = artifacts
	f.approvedRecipes = backupApprovedRecipes(approvedRecipes)
	f.payloadExtractors = maps.Clone(payloadExtractors)
	return newEncryptedCheckpointHealthSource(opts, f)
}

func backupApprovedRecipes(configured map[domain.Digest]bool) map[domain.Digest]bool {
	approved := maps.Clone(configured)
	if approved == nil {
		approved = map[domain.Digest]bool{}
	}
	approved[domain.EffectProposalRecipeDigest] = true
	return approved
}

func (f *LocalBackupFiles) NewScopedCheckpointHealthSource(requested map[domain.Digest]bool) (BackupHealthSource, error) {
	if f == nil {
		return nil, errors.New("encrypted checkpoint health: nil backup files")
	}
	approved := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true}
	for recipe, requested := range requested {
		if requested && f.approvedRecipes[recipe] {
			approved[recipe] = true
		}
	}
	return newEncryptedCheckpointHealthSource(LocalCheckpointHealthOptions{
		Artifacts: f.artifacts, ApprovedRecipes: approved, PayloadExtractors: f.payloadExtractors,
	}, f)
}

func NewLocalCheckpointHealthSource(opts LocalCheckpointHealthOptions) (BackupHealthSource, error) {
	return newLocalCheckpointHealthSource(opts, &LocalBackupFiles{
		checkpointPath:  opts.CheckpointPath,
		restoreTestPath: opts.RestoreTestPath,
	})
}

func newLocalCheckpointHealthSource(
	opts LocalCheckpointHealthOptions, files *LocalBackupFiles,
) (BackupHealthSource, error) {
	if opts.CheckpointMaxAge == 0 {
		opts.CheckpointMaxAge = DefaultLocalCheckpointMaxAge
	}
	if opts.RestoreTestMaxAge == 0 {
		opts.RestoreTestMaxAge = DefaultLocalRestoreTestMaxAge
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	switch {
	case files == nil:
		return nil, errors.New("local checkpoint health: nil backup files")
	case files.checkpointPath == "":
		return nil, errors.New("local checkpoint health: empty checkpoint path")
	case files.restoreTestPath == "":
		return nil, errors.New("local checkpoint health: empty restore-test path")
	case opts.Artifacts == nil:
		return nil, errors.New("local checkpoint health: nil artifact store")
	case opts.CheckpointMaxAge < 0:
		return nil, errors.New("local checkpoint health: negative checkpoint max age")
	case opts.RestoreTestMaxAge < 0:
		return nil, errors.New("local checkpoint health: negative restore-test max age")
	}
	return &localCheckpointHealthSource{
		files:             files,
		artifacts:         opts.Artifacts,
		approvedRecipes:   backupApprovedRecipes(opts.ApprovedRecipes),
		payloadExtractors: maps.Clone(opts.PayloadExtractors),
		checkpointMaxAge:  opts.CheckpointMaxAge,
		restoreTestMaxAge: opts.RestoreTestMaxAge,
		now:               opts.Now,
	}, nil
}

type backupDatabaseSnapshot struct {
	state                   ServerState
	schemaVersion           int
	digests                 []domain.Digest
	closureGap              error
	fileDigest              domain.Digest
	restoreCheckpointDigest domain.Digest
	generatedAt             time.Time
	restoredAt              time.Time
}

type backupDatabaseReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

func unhealthyBackupHealth() domain.BackupHealth {
	return domain.BackupHealth{
		Encryption:         domain.BackupHealthUnhealthy,
		CheckpointCurrency: domain.BackupHealthUnhealthy,
		ArtifactClosure:    domain.BackupHealthUnhealthy,
		RestoreTestAge:     domain.BackupHealthUnhealthy,
	}
}

func (s *localCheckpointHealthSource) BackupHealth(
	ctx context.Context, current BackupHealthContext,
) (domain.BackupHealth, error) {
	s.files.mu.RLock()
	defer s.files.mu.RUnlock()

	health := unhealthyBackupHealth()
	checkpoint, found, err := inspectBackupDatabase(
		ctx, s.files.checkpointPath, true, s.approvedRecipes, s.payloadExtractors)
	if err != nil {
		return domain.BackupHealth{}, fmt.Errorf("local checkpoint health: %w", err)
	}
	if !found {
		return health, nil
	}
	now := s.now()
	checkpointAge := now.Sub(checkpoint.generatedAt)
	if checkpoint.schemaVersion == current.SchemaVersion &&
		checkpoint.state.SyncEpoch == current.SyncEpoch &&
		!checkpoint.generatedAt.IsZero() &&
		checkpointAge >= 0 && checkpointAge <= s.checkpointMaxAge {
		health.CheckpointCurrency = domain.BackupHealthHealthy
	}

	closed := checkpoint.closureGap == nil && !s.files.liveClosureGap.Load()
	for _, digest := range checkpoint.digests {
		verified, err := s.artifacts.Verify(digest)
		if err != nil {
			return domain.BackupHealth{}, fmt.Errorf("local checkpoint health: artifact %s: %w", digest, err)
		}
		if !verified {
			closed = false
		}
	}
	if closed {
		health.ArtifactClosure = domain.BackupHealthHealthy
	}

	restored, found, err := inspectBackupDatabase(
		ctx, s.files.restoreTestPath, false, nil, nil)
	if err != nil {
		return domain.BackupHealth{}, fmt.Errorf("local checkpoint health: restore test: %w", err)
	}
	if found {
		restoreTestAge := now.Sub(restored.restoredAt)
		if restoreTestAge >= 0 && restoreTestAge <= s.restoreTestMaxAge &&
			restored.schemaVersion == checkpoint.schemaVersion &&
			restored.restoreCheckpointDigest == checkpoint.fileDigest {
			health.RestoreTestAge = domain.BackupHealthHealthy
		}
	}
	return health, nil
}

func inspectBackupDatabase(
	ctx context.Context, path string, collectDigests bool,
	approvedRecipes map[domain.Digest]bool,
	payloadExtractors map[string]BackupPayloadDigestExtractor,
) (backupDatabaseSnapshot, bool, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return backupDatabaseSnapshot{}, false, nil
	case err != nil:
		return backupDatabaseSnapshot{}, false, fmt.Errorf("stat %s: %w", path, err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0:
		return backupDatabaseSnapshot{}, false, nil
	}

	q := url.Values{"mode": []string{"ro"}}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return backupDatabaseSnapshot{}, false, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()

	fileDigest, err := localBackupFileDigest(path)
	if err != nil {
		return backupDatabaseSnapshot{}, false, fmt.Errorf("hash %s: %w", path, err)
	}
	snapshot, err := inspectBackupDB(
		ctx, db, fileDigest, collectDigests, approvedRecipes, payloadExtractors)
	if err != nil {
		return backupDatabaseSnapshot{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	return snapshot, true, nil
}

func inspectBackupDB(
	ctx context.Context,
	db backupDatabaseReader,
	fileDigest domain.Digest,
	collectDigests bool,
	approvedRecipes map[domain.Digest]bool,
	payloadExtractors map[string]BackupPayloadDigestExtractor,
) (backupDatabaseSnapshot, error) {
	snapshot := backupDatabaseSnapshot{fileDigest: fileDigest}
	if err := db.QueryRowContext(ctx,
		`SELECT sync_epoch, revision FROM server_state WHERE id = 1`).
		Scan(&snapshot.state.SyncEpoch, &snapshot.state.Revision); err != nil {
		return backupDatabaseSnapshot{}, fmt.Errorf("server state: %w", err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).
		Scan(&snapshot.schemaVersion); err != nil {
		return backupDatabaseSnapshot{}, fmt.Errorf("schema version: %w", err)
	}
	if snapshot.schemaVersion >= localBackupMarkerSchemaVersion {
		var err error
		var generatedAt string
		err = db.QueryRowContext(ctx,
			`SELECT generated_at
			   FROM local_backup_checkpoint_marker WHERE id = 1`).
			Scan(&generatedAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return backupDatabaseSnapshot{}, fmt.Errorf("checkpoint marker: %w", err)
		default:
			snapshot.generatedAt, err = parseTime(generatedAt)
			if err != nil {
				return backupDatabaseSnapshot{}, fmt.Errorf("checkpoint marker time: %w", err)
			}
		}

		var restoredAt string
		err = db.QueryRowContext(ctx,
			`SELECT checkpoint_digest, restored_at
			   FROM local_backup_restore_marker WHERE id = 1`).
			Scan(&snapshot.restoreCheckpointDigest, &restoredAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return backupDatabaseSnapshot{}, fmt.Errorf("restore marker: %w", err)
		default:
			snapshot.restoredAt, err = parseTime(restoredAt)
			if err != nil {
				return backupDatabaseSnapshot{}, fmt.Errorf("restore marker time: %w", err)
			}
		}
	}
	if collectDigests {
		closure, err := checkpointArtifactDigests(
			ctx, db, approvedRecipes, payloadExtractors)
		if err != nil {
			return backupDatabaseSnapshot{}, fmt.Errorf("artifact closure: %w", err)
		}
		snapshot.digests, snapshot.closureGap = closure.digests, closure.gap
	}
	return snapshot, nil
}

func checkpointArtifactDigests(
	ctx context.Context,
	db backupDatabaseReader,
	approvedRecipes map[domain.Digest]bool,
	payloadExtractors map[string]BackupPayloadDigestExtractor,
) (artifactClosure, error) {
	digests := make(map[domain.Digest]struct{})
	sqlTx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return artifactClosure{}, err
	}
	defer func() { _ = sqlTx.Rollback() }()
	readTx := &ReadTx{tx: sqlTx, approvedRecipes: approvedRecipes}

	artifactIDs, err := checkpointIDs[domain.ArtifactID](
		ctx, sqlTx, `SELECT id FROM artifacts ORDER BY id`)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, id := range artifactIDs {
		artifact, err := readTx.GetArtifact(ctx, id)
		if err != nil {
			return artifactClosure{}, err
		}
		digests[artifact.Digest] = struct{}{}
	}

	conversations, err := readTx.ListConversations(ctx)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, snapshotted := range conversations {
		conversation := snapshotted.Value
		for _, message := range conversation.Messages {
			for _, digest := range message.Attachments {
				digests[digest] = struct{}{}
			}
		}
	}

	admissionRows, err := sqlTx.QueryContext(ctx, listExecutionAdmissionsSQL)
	if err != nil {
		return artifactClosure{}, err
	}
	for admissionRows.Next() {
		admission, err := scanExecutionAdmissionRecord(admissionRows)
		if err != nil {
			_ = admissionRows.Close()
			return artifactClosure{}, err
		}
		if admission.StageInputs == nil {
			continue
		}
		stageInputs := admission.StageInputs
		digests[stageInputs.SpecificationDigest] = struct{}{}
		digests[stageInputs.PromptPackageDigest] = struct{}{}
		digests[stageInputs.PolicyDigest] = struct{}{}
		if stageInputs.VendorInstructions != nil &&
			stageInputs.VendorInstructions.Digest != nil {
			digests[*stageInputs.VendorInstructions.Digest] = struct{}{}
		}
		if stageInputs.ConversationDigest != nil {
			digests[*stageInputs.ConversationDigest] = struct{}{}
		}
		for _, digest := range stageInputs.PriorArtifactDigests {
			digests[digest] = struct{}{}
		}
		for _, digest := range stageInputs.ImageInputDigests {
			digests[digest] = struct{}{}
		}
		for _, attachment := range stageInputs.Attachments {
			digests[attachment.Digest] = struct{}{}
		}
	}
	if err := errors.Join(admissionRows.Err(), admissionRows.Close()); err != nil {
		return artifactClosure{}, err
	}

	attachmentTaskIDs, err := checkpointIDs[domain.TaskID](
		ctx, sqlTx, `SELECT DISTINCT task_id FROM task_attachments ORDER BY task_id`)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, taskID := range attachmentTaskIDs {
		attachments, err := readTx.TaskAttachments(ctx, taskID)
		if err != nil {
			return artifactClosure{}, err
		}
		for _, attachment := range attachments {
			digests[attachment.Digest] = struct{}{}
		}
	}

	reviewRows, err := sqlTx.QueryContext(ctx,
		`SELECT body_digest, body FROM codex_review_requests ORDER BY invocation_id`)
	if err != nil {
		return artifactClosure{}, err
	}
	for reviewRows.Next() {
		var bodyDigest string
		var body []byte
		if err := reviewRows.Scan(&bodyDigest, &body); err != nil {
			_ = reviewRows.Close()
			return artifactClosure{}, err
		}
		if bodyDigest != codexReviewBodyDigest(body) {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request body digest is invalid")
		}
		if err := rejectBackupDuplicateJSONKeys(body); err != nil {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is ambiguous")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is invalid")
		}
		var instructionRaw json.RawMessage
		for key, raw := range fields {
			if strings.EqualFold(key, "instructions") {
				instructionRaw = raw
			}
		}
		if instructionRaw == nil {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is invalid")
		}
		if bytes.Equal(bytes.TrimSpace(instructionRaw), []byte("null")) {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is null")
		}
		var request exec.ReviewRequest
		if err := strictjson.Decode(
			body, &request, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
		); err != nil || request.Validate() != nil {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is invalid")
		}
		instructions := request.Instructions
		if instructions.CompositionVersion != exec.ReviewInstructionCompositionVersion ||
			!contentaddr.Valid(string(instructions.ResultDigest)) {
			_ = reviewRows.Close()
			return artifactClosure{}, errors.New("codex review request instruction closure is invalid")
		}
		if instructions.HostDigest != nil {
			if !contentaddr.Valid(string(*instructions.HostDigest)) {
				_ = reviewRows.Close()
				return artifactClosure{}, errors.New("codex review host instruction closure is invalid")
			}
			digests[*instructions.HostDigest] = struct{}{}
		}
		priorPath := ""
		for _, source := range instructions.RepositorySources {
			if !fs.ValidPath(source.Path) || source.Path == "." ||
				priorPath >= source.Path || !contentaddr.Valid(string(source.Digest)) {
				_ = reviewRows.Close()
				return artifactClosure{}, errors.New("codex review repository instruction closure is invalid")
			}
			priorPath = source.Path
			digests[source.Digest] = struct{}{}
		}
		digests[instructions.ResultDigest] = struct{}{}
	}
	if err := errors.Join(reviewRows.Err(), reviewRows.Close()); err != nil {
		return artifactClosure{}, err
	}

	items, err := readTx.ListAttentionItems(ctx)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, snapshotted := range items {
		item := snapshotted.Value
		for _, artifact := range item.EvidenceSnapshot {
			digests[artifact.Digest] = struct{}{}
		}
		for _, claim := range item.AgentClaims {
			if claim.Text == nil {
				digests[claim.Digest] = struct{}{}
			}
		}
	}

	commandIDs, err := checkpointIDs[string](
		ctx, sqlTx, `SELECT command_id FROM commands ORDER BY command_id`)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, commandID := range commandIDs {
		command, inline, _, err := readTx.getStoredCommandSnapshot(ctx, commandID)
		if err != nil {
			return artifactClosure{}, err
		}
		for _, digest := range command.ArtifactDigests {
			if _, carriedInline := inline[digest]; !carriedInline {
				digests[digest] = struct{}{}
			}
		}
		for _, digest := range command.Attachments {
			digests[digest] = struct{}{}
		}
	}

	outbox, err := outboxArtifactDigests(ctx, readTx, payloadExtractors)
	if err != nil {
		return artifactClosure{}, err
	}
	for _, digest := range outbox.digests {
		digests[digest] = struct{}{}
	}

	out := make([]domain.Digest, 0, len(digests))
	for digest := range digests {
		out = append(out, digest)
	}
	return artifactClosure{digests: out, gap: outbox.gap}, nil
}

func outboxArtifactDigests(
	ctx context.Context,
	tx *ReadTx,
	payloadExtractors map[string]BackupPayloadDigestExtractor,
) (artifactClosure, error) {
	keys, err := checkpointIDs[string](
		ctx, tx.tx, `SELECT idempotency_key FROM outbox ORDER BY id`)
	if err != nil {
		return artifactClosure{}, err
	}
	closure := artifactClosure{}
	for _, key := range keys {
		entry, err := tx.GetOutbox(ctx, key)
		if err != nil {
			closure.recordGap(fmt.Errorf("outbox backup references: %w", err))
			continue
		}
		extract := payloadExtractors[entry.Kind]
		if extract == nil {
			closure.recordGap(fmt.Errorf(
				"outbox %q backup references: unregistered kind %q", key, entry.Kind))
			continue
		}
		references, err := extract(entry)
		if err != nil {
			closure.recordGap(fmt.Errorf("outbox %q backup references: %w", key, err))
			continue
		}
		if slices.Contains(references, "") {
			closure.recordGap(fmt.Errorf("outbox %q backup references: empty digest", key))
			continue
		}
		closure.digests = append(closure.digests, references...)
	}
	return closure, nil
}

func checkpointIDs[T ~string](
	ctx context.Context, tx *sql.Tx, query string,
) ([]T, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []T{}
	for rows.Next() {
		var id T
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func localBackupFileDigest(path string) (domain.Digest, error) {
	file, err := os.Open(path) //nolint:gosec // validated owner-only backup path
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Format(hash.Sum(nil))), nil
}
