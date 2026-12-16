package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

const DefaultBusyTimeout = 5 * time.Second

type Options struct {
	BusyTimeout time.Duration

	ExclusiveLocking bool

	ApprovedRecipes map[domain.Digest]bool

	ServedBranches []ServedBranch

	RecommendationRules map[domain.Digest]domain.DaemonPolicyRule

	AdmissionFloors map[domain.OperatingMode]domain.CapabilitySnapshot

	ApprovedCredentialModes []domain.CredentialMode

	BackupEncryptionWaiverRepositoryID *int64

	BackupHealthSource BackupHealthSource

	VerificationFloorRegistryGeneration uint64

	WaiverGrantApprovals map[domain.WaiverGrantingAuthority]map[domain.Digest]bool

	TrustedRequirementSets map[domain.Digest][]domain.RequirementDefinition
}

type Store struct {
	reuseAttentionCheck                 bool
	db                                  *sql.DB
	readyItemCreated                    chan struct{}
	revisionMu                          sync.Mutex
	revisionChanged                     chan struct{}
	approvedRecipes                     map[domain.Digest]bool
	servedBranches                      map[ServedBranch]bool
	admissionPolicy                     domain.AdmissionPolicy
	backupHealthSource                  BackupHealthSource
	verificationFloorRegistryGeneration uint64
	waiverGrantApprovals                map[domain.WaiverGrantingAuthority]map[domain.Digest]bool
	requirementSets                     map[domain.Digest]map[domain.RequirementKey]domain.RequirementDefinition
	recommendationRules                 map[domain.Digest]domain.DaemonPolicyRule
	txStats                             *txStatsRecorder
}

func Open(ctx context.Context, path string, opts Options) (*Store, error) {
	verificationGeneration, err := resolveVerificationFloorRegistryGeneration(
		opts.VerificationFloorRegistryGeneration,
		domain.CurrentVerificationFloorRegistryGeneration,
	)
	if err != nil {
		return nil, err
	}
	requirementSets, err := resolveTrustedRequirementSets(verificationGeneration, opts.TrustedRequirementSets)
	if err != nil {
		return nil, err
	}
	db, err := openDB(path, opts)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, db, migrations.FS); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := seedEpoch(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return newStore(db, opts, verificationGeneration, requirementSets), nil
}

func OpenReadOnly(ctx context.Context, path string, opts Options) (*Store, error) {
	verificationGeneration, err := resolveVerificationFloorRegistryGeneration(
		opts.VerificationFloorRegistryGeneration,
		domain.CurrentVerificationFloorRegistryGeneration,
	)
	if err != nil {
		return nil, err
	}
	requirementSets, err := resolveTrustedRequirementSets(verificationGeneration, opts.TrustedRequirementSets)
	if err != nil {
		return nil, err
	}
	db, err := openReadOnlyDB(path, opts)
	if err != nil {
		return nil, err
	}
	if err := requireHead(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	opts.ExclusiveLocking = false
	return newStore(db, opts, verificationGeneration, requirementSets), nil
}

func OpenExisting(ctx context.Context, path string, opts Options) (*Store, error) {
	verificationGeneration, err := resolveVerificationFloorRegistryGeneration(
		opts.VerificationFloorRegistryGeneration,
		domain.CurrentVerificationFloorRegistryGeneration,
	)
	if err != nil {
		return nil, err
	}
	requirementSets, err := resolveTrustedRequirementSets(verificationGeneration, opts.TrustedRequirementSets)
	if err != nil {
		return nil, err
	}
	db, err := openExistingDB(path, opts)
	if err != nil {
		return nil, err
	}
	if err := requireHead(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return newStore(db, opts, verificationGeneration, requirementSets), nil
}

func MigrateExisting(ctx context.Context, path string, opts Options) (*Store, error) {
	verificationGeneration, err := resolveVerificationFloorRegistryGeneration(
		opts.VerificationFloorRegistryGeneration,
		domain.CurrentVerificationFloorRegistryGeneration,
	)
	if err != nil {
		return nil, err
	}
	requirementSets, err := resolveTrustedRequirementSets(verificationGeneration, opts.TrustedRequirementSets)
	if err != nil {
		return nil, err
	}
	db, err := openExistingDB(path, opts)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, db, migrations.FS); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := seedEpoch(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return newStore(db, opts, verificationGeneration, requirementSets), nil
}

type SchemaMismatchError struct {
	Database, Binary int
}

func (e *SchemaMismatchError) Error() string {
	return fmt.Sprintf("database schema version %d is not binary schema version %d", e.Database, e.Binary)
}

func newStore(
	db *sql.DB,
	opts Options,
	verificationGeneration uint64,
	requirementSets map[domain.Digest]map[domain.RequirementKey]domain.RequirementDefinition,
) *Store {
	approvedRecipes := maps.Clone(opts.ApprovedRecipes)
	if approvedRecipes == nil {
		approvedRecipes = map[domain.Digest]bool{}
	}
	approvedRecipes[domain.EffectProposalRecipeDigest] = true
	servedBranches := make(map[ServedBranch]bool, len(opts.ServedBranches))
	for _, branch := range opts.ServedBranches {
		if branch.RepositoryID > 0 && branch.Branch != "" {
			servedBranches[branch] = true
		}
	}
	return &Store{
		reuseAttentionCheck:                 opts.ExclusiveLocking,
		db:                                  db,
		readyItemCreated:                    make(chan struct{}, 1),
		approvedRecipes:                     approvedRecipes,
		servedBranches:                      servedBranches,
		admissionPolicy:                     cloneAdmissionPolicy(opts),
		backupHealthSource:                  opts.BackupHealthSource,
		verificationFloorRegistryGeneration: verificationGeneration,
		waiverGrantApprovals:                cloneWaiverGrantApprovals(opts.WaiverGrantApprovals),
		requirementSets:                     requirementSets,
		recommendationRules:                 maps.Clone(opts.RecommendationRules),
		txStats:                             newTxStatsRecorder(),
	}
}

func resolveTrustedRequirementSets(
	generation uint64,
	configured map[domain.Digest][]domain.RequirementDefinition,
) (map[domain.Digest]map[domain.RequirementKey]domain.RequirementDefinition, error) {
	out := make(map[domain.Digest]map[domain.RequirementKey]domain.RequirementDefinition, len(configured)+1)
	for setDigest, definitions := range configured {
		out[setDigest] = requirementDefinitionsByKey(definitions)
	}
	productionDigest, err := domain.ProductionRequirementSetDigest(generation)
	if err != nil {
		return nil, err
	}
	out[productionDigest] = requirementDefinitionsByKey(domain.ProductionRequirementDefinitions())
	return out, nil
}

func requirementDefinitionsByKey(definitions []domain.RequirementDefinition) map[domain.RequirementKey]domain.RequirementDefinition {
	byKey := make(map[domain.RequirementKey]domain.RequirementDefinition, len(definitions))
	for _, definition := range definitions {
		byKey[definition.Key] = definition
	}
	return byKey
}

func cloneWaiverGrantApprovals(in map[domain.WaiverGrantingAuthority]map[domain.Digest]bool) map[domain.WaiverGrantingAuthority]map[domain.Digest]bool {
	out := make(map[domain.WaiverGrantingAuthority]map[domain.Digest]bool, len(in))
	for authority, grants := range in {
		out[authority] = maps.Clone(grants)
	}
	return out
}

func resolveVerificationFloorRegistryGeneration(configured, compiled uint64) (uint64, error) {
	if configured == 0 {
		return compiled, nil
	}
	if configured < compiled {
		return 0, fmt.Errorf("verification floor registry generation: %w", domain.ErrVerificationFloorRegressed)
	}
	return configured, nil
}

func (s *Store) RevisionChanged() <-chan struct{} {
	s.revisionMu.Lock()
	defer s.revisionMu.Unlock()
	if s.revisionChanged == nil {
		s.revisionChanged = make(chan struct{})
	}
	return s.revisionChanged
}

func (s *Store) signalRevisionChanged() {
	s.revisionMu.Lock()
	defer s.revisionMu.Unlock()
	if s.revisionChanged != nil {
		close(s.revisionChanged)
		s.revisionChanged = nil
	}
}

func (s *Store) ReadyItemCreated() <-chan struct{} {
	return s.readyItemCreated
}

func (s *Store) VerificationFloorRegistryGeneration() uint64 {
	return s.verificationFloorRegistryGeneration
}

func cloneAdmissionPolicy(opts Options) domain.AdmissionPolicy {
	policy := domain.AdmissionPolicy{}
	if opts.AdmissionFloors != nil {
		policy.Floors = make(map[domain.OperatingMode]domain.CapabilitySnapshot, len(opts.AdmissionFloors))
		for mode, floor := range opts.AdmissionFloors {
			policy.Floors[mode] = floor.Clone()
		}
	}
	policy.ApprovedCredentialModes = slices.Clone(opts.ApprovedCredentialModes)
	if opts.BackupEncryptionWaiverRepositoryID != nil {
		waiver := *opts.BackupEncryptionWaiverRepositoryID
		policy.BackupEncryptionWaiverRepositoryID = &waiver
	}
	return policy
}

func openDB(path string, opts Options) (*sql.DB, error) {
	return openWritableDB(path, opts, false)
}

func openExistingDB(path string, opts Options) (*sql.DB, error) {
	return openWritableDB(path, opts, true)
}

func openWritableDB(path string, opts Options, requireExisting bool) (*sql.DB, error) {
	busyTimeout := opts.BusyTimeout
	switch {
	case busyTimeout == 0:
		busyTimeout = DefaultBusyTimeout
	case busyTimeout < 0:
		return nil, fmt.Errorf("open %s: negative BusyTimeout %v", path, busyTimeout)
	case busyTimeout < time.Millisecond:
		return nil, fmt.Errorf("open %s: BusyTimeout %v is below the 1ms pragma resolution", path, busyTimeout)
	}
	q := url.Values{}
	if opts.ExclusiveLocking {
		q.Add("_pragma", "locking_mode(EXCLUSIVE)")
	}
	if requireExisting {
		q.Add("mode", "rw")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	q.Add("_txlock", "immediate")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "cache_size(-65536)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	escaped := (&url.URL{Path: path}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+escaped+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func openReadOnlyDB(path string, opts Options) (*sql.DB, error) {
	busyTimeout := opts.BusyTimeout
	switch {
	case busyTimeout == 0:
		busyTimeout = DefaultBusyTimeout
	case busyTimeout < 0:
		return nil, fmt.Errorf("open %s read-only: negative BusyTimeout %v", path, busyTimeout)
	case busyTimeout < time.Millisecond:
		return nil, fmt.Errorf("open %s read-only: BusyTimeout %v is below the 1ms pragma resolution", path, busyTimeout)
	}
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "cache_size(-65536)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	escaped := (&url.URL{Path: path}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+escaped+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open %s read-only: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func CurrentSchemaVersion() (int, error) {
	history, err := loadMigrationHistory(migrations.FS)
	return history.head(), err
}

func (s *Store) Close() error {
	return s.db.Close()
}

type Pragmas struct {
	JournalMode string
	Synchronous int
	ForeignKeys bool
	BusyTimeout time.Duration
	LockingMode string
	CacheSize   int
	TempStore   int
}

func (s *Store) Pragmas(ctx context.Context) (Pragmas, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return Pragmas{}, fmt.Errorf("pragmas: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return connPragmas(ctx, conn)
}

func connPragmas(ctx context.Context, conn *sql.Conn) (Pragmas, error) {
	var (
		p              Pragmas
		foreignKeys    int
		busyTimeoutMS  int64
		singleValueRow = func(query string, dst any) error {
			return conn.QueryRowContext(ctx, query).Scan(dst)
		}
	)
	if err := singleValueRow(`PRAGMA journal_mode`, &p.JournalMode); err != nil {
		return Pragmas{}, fmt.Errorf("pragma journal_mode: %w", err)
	}
	if err := singleValueRow(`PRAGMA synchronous`, &p.Synchronous); err != nil {
		return Pragmas{}, fmt.Errorf("pragma synchronous: %w", err)
	}
	if err := singleValueRow(`PRAGMA foreign_keys`, &foreignKeys); err != nil {
		return Pragmas{}, fmt.Errorf("pragma foreign_keys: %w", err)
	}
	if err := singleValueRow(`PRAGMA busy_timeout`, &busyTimeoutMS); err != nil {
		return Pragmas{}, fmt.Errorf("pragma busy_timeout: %w", err)
	}
	if err := singleValueRow(`PRAGMA locking_mode`, &p.LockingMode); err != nil {
		return Pragmas{}, fmt.Errorf("pragma locking_mode: %w", err)
	}
	if err := singleValueRow(`PRAGMA cache_size`, &p.CacheSize); err != nil {
		return Pragmas{}, fmt.Errorf("pragma cache_size: %w", err)
	}
	if err := singleValueRow(`PRAGMA temp_store`, &p.TempStore); err != nil {
		return Pragmas{}, fmt.Errorf("pragma temp_store: %w", err)
	}
	p.ForeignKeys = foreignKeys == 1
	p.BusyTimeout = time.Duration(busyTimeoutMS) * time.Millisecond
	return p, nil
}
