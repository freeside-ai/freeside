package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type ServerState struct {
	SyncEpoch string
	Revision  int64
}

type ReadTx struct {
	reuseAttentionCheck                 bool
	tx                                  *sql.Tx
	initialAttemptAuthorities           map[initialAttemptAuthorityKey]bool
	publicationSuccessorReads           map[string]domain.PublicationSuccessor
	taskReads                           map[domain.TaskID]Snapshotted[domain.Task]
	subjectTasks                        map[domain.RunID]subjectTaskBinding
	attentionDetails                    map[domain.ItemID]attentionDetail
	checkedClosures                     []TaskWorkflowClosure
	projectNames                        map[domain.ProjectID]domain.DisplayName
	reviewValidation                    reviewValidationState
	readyItemPRBindingReads             int
	approvedRecipes                     map[domain.Digest]bool
	servedBranches                      map[ServedBranch]bool
	recipeScope                         map[domain.Digest]bool
	adoptions                           *[]domain.ImagePolicyAdoption
	baseRecipes                         map[domain.Digest]bool
	admissionPolicy                     domain.AdmissionPolicy
	backupHealthSource                  BackupHealthSource
	backupHealthEvaluated               bool
	backupHealth                        *domain.BackupHealth
	backupHealthErr                     error
	verificationFloorRegistryGeneration uint64
	waiverGrantApprovals                map[domain.WaiverGrantingAuthority]map[domain.Digest]bool
	requirementSets                     map[domain.Digest]map[domain.RequirementKey]domain.RequirementDefinition
	recommendationRules                 map[domain.Digest]domain.DaemonPolicyRule
	authorizedReviewRecipes             map[domain.Digest]bool
}

func (tx *ReadTx) AuthorizeIndependentReviewRecipe(recipe domain.Digest) {
	if tx.authorizedReviewRecipes == nil {
		tx.authorizedReviewRecipes = map[domain.Digest]bool{}
	}
	tx.authorizedReviewRecipes[recipe] = true
}

type InternalTx struct {
	ReadTx
}

type WriteTx struct {
	InternalTx
	asOfRevision               int64
	readyItemCreated           bool
	workflowClosures           []TaskWorkflowClosure
	workflowMembershipCaptured bool
}

func (s *Store) Write(ctx context.Context, fn func(*WriteTx) error) error {
	tx, finish, err := s.begin(ctx, TxKindWrite, nil, 0)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	committed := false
	defer func() { finish(committed) }()
	defer func() { _ = tx.Rollback() }()

	var current int64
	if err := tx.QueryRowContext(ctx,
		`SELECT revision FROM server_state WHERE id = 1`).Scan(&current); err != nil {
		return fmt.Errorf("read server_state: %w", err)
	}
	wtx := &WriteTx{
		InternalTx:   InternalTx{ReadTx: s.newReadTx(tx)},
		asOfRevision: current + 1,
	}
	if err := fn(wtx); err != nil {
		return err
	}
	if err := wtx.validateClosedWorkflowMembership(ctx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE server_state SET revision = revision + 1 WHERE id = 1`); err != nil {
		return fmt.Errorf("increment revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	s.signalRevisionChanged()
	if wtx.readyItemCreated {
		select {
		case s.readyItemCreated <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *Store) WriteInternal(ctx context.Context, fn func(*InternalTx) error) error {
	tx, finish, err := s.begin(ctx, TxKindWriteInternal, nil, 0)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	committed := false
	defer func() { finish(committed) }()
	defer func() { _ = tx.Rollback() }()

	if err := fn(&InternalTx{ReadTx: s.newReadTx(tx)}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	return nil
}

func (s *Store) Read(ctx context.Context, fn func(*ReadTx) error) error {
	return s.read(ctx, TxKindRead, nil, fn)
}

func (s *Store) ReadWithRecipeScope(ctx context.Context, recipes []domain.Digest, fn func(*ReadTx) error) error {
	setup := func(tx *ReadTx) {
		approved := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true}
		scope := map[domain.Digest]bool{}
		for _, recipe := range recipes {
			scope[recipe] = true
			if s.approvedRecipes[recipe] {
				approved[recipe] = true
			}
		}
		tx.approvedRecipes, tx.recipeScope = approved, scope
	}
	return s.read(ctx, TxKindReadWithRecipeScope, setup, fn)
}

func (s *Store) read(ctx context.Context, kind TxKind, setup func(*ReadTx), fn func(*ReadTx) error) error {
	tx, finish, err := s.begin(ctx, kind, nil, 1)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	committed := false
	defer func() { finish(committed) }()
	defer func() { _ = tx.Rollback() }()
	readTx := s.newReadTx(tx)
	readTx.reuseAttentionCheck = s.reuseAttentionCheck
	readTx.initialAttemptAuthorities = make(map[initialAttemptAuthorityKey]bool)
	readTx.publicationSuccessorReads = make(map[string]domain.PublicationSuccessor)
	readTx.taskReads = make(map[domain.TaskID]Snapshotted[domain.Task])
	readTx.subjectTasks = make(map[domain.RunID]subjectTaskBinding)
	readTx.projectNames = make(map[domain.ProjectID]domain.DisplayName)
	readTx.reviewValidation.marks = newReviewValidationMarks()
	if setup != nil {
		setup(&readTx)
	}
	if err := fn(&readTx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	return nil
}

func (s *Store) ReadUsage(ctx context.Context, fn func(*UsageReadTx) error) error {
	tx, finish, err := s.begin(ctx, TxKindReadUsage, &sql.TxOptions{ReadOnly: true}, 0)
	if err != nil {
		return fmt.Errorf("begin usage read: %w", err)
	}
	committed := false
	defer func() { finish(committed) }()
	defer func() { _ = tx.Rollback() }()
	if err := fn(&UsageReadTx{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit usage read: %w", err)
	}
	committed = true
	return nil
}

func (s *Store) newReadTx(tx *sql.Tx) ReadTx {
	return ReadTx{
		tx: tx, approvedRecipes: s.approvedRecipes, servedBranches: s.servedBranches,
		admissionPolicy: s.admissionPolicy, backupHealthSource: s.backupHealthSource,
		verificationFloorRegistryGeneration: s.verificationFloorRegistryGeneration,
		waiverGrantApprovals:                s.waiverGrantApprovals,
		requirementSets:                     s.requirementSets,
		recommendationRules:                 s.recommendationRules,
	}
}

func (tx *ReadTx) ServerState(ctx context.Context) (ServerState, error) {
	var state ServerState
	err := tx.tx.QueryRowContext(ctx,
		`SELECT sync_epoch, revision FROM server_state WHERE id = 1`).
		Scan(&state.SyncEpoch, &state.Revision)
	if err != nil {
		return ServerState{}, fmt.Errorf("read server_state: %w", err)
	}
	return state, nil
}

func (s *Store) ServerState(ctx context.Context) (ServerState, error) {
	var state ServerState
	err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		state, err = tx.ServerState(ctx)
		return err
	})
	return state, err
}

func (s *Store) NewEpoch(ctx context.Context) (ServerState, error) {
	epoch, err := randomEpoch()
	if err != nil {
		return ServerState{}, err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE server_state SET sync_epoch = ? WHERE id = 1`, epoch); err != nil {
		return ServerState{}, fmt.Errorf("set sync_epoch: %w", err)
	}
	s.signalRevisionChanged()
	return s.ServerState(ctx)
}

func seedEpoch(ctx context.Context, db *sql.DB) error {
	epoch, err := randomEpoch()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE server_state SET sync_epoch = ? WHERE id = 1 AND sync_epoch = ''`, epoch); err != nil {
		return fmt.Errorf("seed sync_epoch: %w", err)
	}
	return nil
}

func randomEpoch() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate epoch: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
