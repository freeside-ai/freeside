package ward

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

// AuthStoreLeaser is ward's seam to the store's per-identity auth-store
// mutation lease (plan §5.4). The gate acquires, re-verifies, and releases
// the lease itself, so the mutation window brackets the writer's actual
// runtime rather than a caller's estimate of it. The store-backed
// implementation is wired by the daemon (the ConformanceRecorder posture:
// domain and store must not import ward, so ward declares the interface it
// needs); the signatures mirror the store's lease methods one-for-one, so
// that adapter is a transaction wrapper and nothing else.
// ErrLeaseWindowEnded reports a release refused because the window is
// already over: released, expired past its bound, or taken over by a later
// holder with a bumped fence. AuthStoreLeaser implementations map the
// store's not-held and outside-window release refusals to this sentinel
// (errors.Is), so the gate can treat an already-ended window as nothing left
// to release — the case every crash recovery that outlives the window hits —
// while any other release failure stays a loud teardown problem.
var ErrLeaseWindowEnded = errors.New("auth store mutation lease window already ended")

type AuthStoreLeaser interface {
	// GetIdentity reconstructs the current trusted identity declaration. A
	// refresh transaction re-gates the lease requirement, refresh strategy,
	// and read-only snapshot support instead of trusting launch configuration.
	GetIdentity(ctx context.Context, id domain.AuthIdentityID) (domain.AuthIdentity, error)
	// AuthStoreVolume returns the trusted volume binding for the store the
	// holder mounts under this identity. Handoff compares it with the one
	// writable credential mount before opening a mutation window. A holder
	// admitted with an agent binding (§5.4) mounts the enrollment generation
	// it was admitted against; every other holder reads the identity's
	// interim binding.
	AuthStoreVolume(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID) (string, error)
	// Acquire takes or converges on the identity's lease for holder, with
	// the given window. A live lease held by anyone else refuses; re-acquire
	// by the same holder returns the existing lease unchanged, without
	// extending it.
	Acquire(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	// Get reconstructs the identity's current lease row; liveness is the
	// caller's HeldAt question, never the row's claim.
	Get(ctx context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error)
	// Renew extends the exact live holder/fence window. It must refuse an
	// expired or superseded generation rather than reacquiring it.
	Renew(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	// Release ends the lease the caller holds, identified by holder and
	// fence; a non-holder or a left-behind fence is refused.
	Release(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, releasedAt time.Time) error
}

// AuthStoreReadHolder is the shared read-hold seam beside AuthStoreLeaser
// (#1585). A handoff whose one identity-bound credential mount is read-only
// reads the auth store without writing it, so it takes a read hold instead of
// the exclusive mutation lease: read holds share with each other and exclude
// the lease in both directions. Ward type-asserts the configured
// AuthStoreLeaser to this interface and fails closed when it is missing, so
// leasers that only serve writable mounts need not implement it. The
// signatures mirror the store's read-hold methods one-for-one.
type AuthStoreReadHolder interface {
	// AcquireRead opens holder's shared read window, from now until
	// expiresAt. A live mutation lease refuses, and so does a live window
	// the same holder already holds: a read hold never converges.
	AcquireRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		now, expiresAt time.Time) (domain.AuthStoreReadHold, error)
	// GetRead reconstructs holder's current read hold row; liveness is the
	// caller's HeldAt question.
	GetRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID) (domain.AuthStoreReadHold, error)
	// ReleaseRead ends the window holder opened at acquiredAt. A window that
	// is already over (missing, replaced, expired) maps to
	// ErrLeaseWindowEnded, as the lease release does.
	ReleaseRead(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		acquiredAt, releasedAt time.Time) error
}

// AuthStoreLeaseMutationGuard is the stronger store-backed boundary used for
// host filesystem mutations. The implementation holds the store's write
// transaction from exact holder/fence authentication through mutation, so an
// expired lease cannot transfer to a successor in the final syscall window.
// The callback must be short and local: provider and other network I/O never
// belongs inside this critical section.
type AuthStoreLeaseMutationGuard interface {
	WithHeldLeaseMutation(
		ctx context.Context, lease domain.AuthStoreMutationLease,
		now func() time.Time, mutation func() error,
	) error
}

// OutputScanner is check 7's §5.4 scanning hook: it inspects the verified
// export directory and returns an error to block the handoff. Scanning
// policy (what counts as a leak) is gauntlet territory; the gate only
// guarantees the hook runs on every export and that any error fails closed,
// so no output reaches the gauntlet worker unscanned.
type OutputScanner interface {
	// Scan examines dir (the extracted, digest-verified handoff output). A
	// non-nil error fails the handoff's export_verification check. Policy
	// refusals wrap ErrOutputScanRefused; other errors remain retryable when
	// retaining failed-writer diagnostics.
	Scan(ctx context.Context, dir string) error
}

// ErrOutputScanRefused identifies content that scanning policy forbids
// retaining, as distinct from an operational failure to examine the content.
var ErrOutputScanRefused = errors.New("output scan refused content")

// OutputScanRefusal is the refusal a scanner returns to say what it matched
// without the match: Rule is a credentialpattern rule ID (such as
// pem_private_key) and File is the matched file's slash-separated path
// relative to the scanned directory. It matches ErrOutputScanRefused.
//
// The export gate reads only these two fields, never Error(), and checks
// both before a refusal reason names them: Rule must be a known rule ID and
// File a member of the verified export's layout. A scanner's error text may
// quote the secret it found, so no other error reaches a reason.
type OutputScanRefusal struct {
	Rule string
	File string
}

func (r *OutputScanRefusal) Error() string {
	return fmt.Sprintf("%v: credential rule %s matched exported %s", ErrOutputScanRefused, r.Rule, r.File)
}

// Unwrap keeps errors.Is(err, ErrOutputScanRefused) true for a typed refusal.
func (r *OutputScanRefusal) Unwrap() error { return ErrOutputScanRefused }

// ErrInvalidConfig is the class sentinel for a Config that cannot gate
// anything; New wraps it with the specific violation.
var ErrInvalidConfig = errors.New("invalid ward backend config")

// DefaultWriterStopTimeout is the WriterStopTimeout withDefaults applies when a
// caller leaves it zero. It is exported so a pre-run gate (freesided submit) can
// resolve a zero override to the same effective budget the daemon will use.
const DefaultWriterStopTimeout = 10 * time.Minute

// DefaultStallInterval is the StallInterval withDefaults applies when a
// caller leaves it unset.
const DefaultStallInterval = 5 * time.Minute

// Config parameterizes the backend. The exporter image is the unit's seam
// with the gauntlet lane: the pinned image carries the trusted export helper
// (check 6), while everything the gate enforces about the exporter (checks 4,
// 5, 7) comes from here.
type Config struct {
	// AgentImage is the digest-pinned writer image ConfigurationDigest
	// names: the attended composition's static image. Ward proves each
	// writer image a suite fixture names (#3211), so an unattended
	// composition admits other images too. It is optional for one-shot
	// library users that never restore or run production conformance.
	AgentImage string
	// ProviderEndpoints is the exact CONNECT authority allowlist for
	// provider_only writer egress, and the part of the provider_registry
	// allowlist that does not come from the run's declared registry set.
	// Each entry is a canonical lowercase TLS DNS-name:port pair; no
	// wildcard, IP literal, or implicit port is allowed. Suite.Full requires
	// matching TLS SNI and an HTTP response from every entry, plus rejection
	// of its alternate-Host fronting witness.
	ProviderEndpoints []string
	// EgressProxyTimeout bounds CONNECT request parsing and upstream dialing.
	// Defaults to 15 seconds.
	EgressProxyTimeout time.Duration
	// EgressDialContext is an injectable upstream dialer for conformance tests.
	// Nil uses net.Dialer; production callers leave it nil.
	EgressDialContext dialContextFunc
	// EgressLookupIP is an injectable resolver for declared registry hosts
	// under provider_registry, for conformance tests. Nil resolves the host
	// as a rooted name with the system resolver; production callers leave
	// it nil.
	EgressLookupIP lookupIPFunc
	// ExporterImage is the digest-pinned exporter image reference
	// ("repo/name@sha256:..."). A tag-only reference is refused: the exporter
	// is trusted compute, and trust binds to bytes, not a movable tag.
	ExporterImage string
	// ExporterCommand is the argv the exporter runs: the in-exporter
	// verification probes plus the trusted export helper. It must write the
	// check-5 proof file to ProofPath and the §5.6 manifest and blobs under
	// HandoffDir on the exporter's root filesystem.
	ExporterCommand []string
	// WorkspaceTarget is where the workspace volume mounts in both the agent
	// (read-write) and the exporter (read-only). Defaults to "/workspace",
	// the export helper's default input.
	WorkspaceTarget string
	// HandoffDir is where the exporter leaves the manifest and blobs on its
	// root filesystem. Defaults to "/handoff", the export helper's default
	// output.
	HandoffDir string
	// ProofPath is where the exporter writes the check-5 proof file on its
	// root filesystem. Defaults to "/handoff-proof.txt".
	ProofPath string
	// SeedRoot is the daemon-owned directory every seed source must resolve
	// under. It has no default: a backend that was never told where the
	// daemon's checkouts live cannot seed at all, which is the correct state
	// for a backend nobody configured for real work. An arbitrary host path is
	// never accepted, because a seed source is copied into a volume the writer
	// then holds read-write.
	SeedRoot string
	// ExportRoot is the daemon-owned durable directory for verified handoff
	// payloads after the exporter VM stops. Production must place it outside
	// volatile temporary storage so a completed journal remains recoverable
	// across a host reboot. On startup, the sweep removes a handoff export
	// directory under this root only when its run's valid, closed journal
	// record names another directory or none (SweepUnnamedExports). Tests and
	// one-shot callers default to os.TempDir.
	ExportRoot string
	// SeedStageDir is where the seeder receives the staged checkout on its own
	// root filesystem, before it copies the tree onto the workspace volume.
	// Defaults to "/seed".
	//
	// It must be disjoint from WorkspaceTarget, and that is a correctness
	// requirement rather than tidiness: on Apple container 1.1.0 a
	// `container copy` whose destination lies inside a mounted volume writes
	// nothing and still reports success, so staging into the mount would seed
	// an empty workspace with no error anywhere. validate() enforces the
	// disjointness; the observer catches the result if it ever slips.
	SeedStageDir string
	// SeedReadyDir is where the seeder receives the sentinel that says the
	// staged checkout is complete. Defaults to "/seed-ready".
	//
	// It is a second, separate copy rather than a marker inside the tree
	// because a directory copy is not atomic: a marker written as part of the
	// same copy could become visible before the rest of the tree, and the
	// seeder would copy a partial checkout onto the workspace.
	SeedReadyDir string
	// BaseProofPath is where the observer writes the seeded-base proof file on
	// its root filesystem. Defaults to "/handoff-base.txt".
	BaseProofPath string
	// CredProofPath is where the credential-store observer writes its digest
	// proof file on its own root filesystem. Defaults to "/handoff-cred.txt".
	// It is distinct from BaseProofPath so the two observer roles stay
	// distinguishable by the proof they produce.
	CredProofPath string
	// SeedTimeout bounds each seeding runtime call and the wait for the seeder
	// and observer to reach observed state stopped. Defaults to 5 minutes.
	SeedTimeout time.Duration
	// MaxSeedBytes and MaxSeedEntries cap the host checkout the gate is willing
	// to stage. The seed lands twice (the seeder's root filesystem, then the
	// workspace volume), so an unbounded source would exhaust both. Default to
	// 512 MiB and 100,000 entries.
	MaxSeedBytes   int64
	MaxSeedEntries int
	// WriterStopTimeout bounds the wait for the agent container to reach
	// observed state stopped. Defaults to 10 minutes.
	WriterStopTimeout time.Duration
	// StallInterval is how long a running writer may go without a provider
	// response byte before its handoff's Stall hook reports it stalled. The
	// report is advisory and never moves WriterStopTimeout; an interval at
	// or above WriterStopTimeout never fires. Defaults to 5 minutes.
	StallInterval time.Duration
	// ExporterTimeout bounds the wait for the exporter container to reach
	// observed state stopped. Defaults to 5 minutes.
	ExporterTimeout time.Duration
	// TeardownTimeout bounds teardown, which runs detached from the caller's
	// cancellation. Without its own deadline a wedged runtime call could keep
	// a cancelled Handoff from ever returning. Defaults to 2 minutes.
	TeardownTimeout time.Duration
	// HandoffTimeout is the overall wall-clock budget for one Handoff. The
	// per-operation timeouts above only start once their own runtime call
	// returns, so a runtime that wedges inside a side-effecting call (for
	// example after launching the credential-bearing agent VM but before
	// StartContainer returns) would otherwise leave the gate blocked and the VM
	// live indefinitely. This bounds every side-effecting call from one place;
	// teardown detaches from it (context.WithoutCancel) and reaps what it
	// interrupts. Defaults to WriterStopTimeout + ExporterTimeout +
	// 6*SeedTimeout + 15 minutes: the four seed operations plus the two
	// credential observers a leased run adds, each riding the SeedTimeout
	// per-operation bound.
	HandoffTimeout time.Duration
	// PollInterval is the state-poll spacing. Defaults to 500ms.
	PollInterval time.Duration
	// MaxExportBytes caps the bytes extracted from the exported archive's
	// handoff output (a tar-bomb guard on the daemon host; the export
	// helper's own blob limits bound the honest case well below this).
	// Defaults to 2 GiB.
	MaxExportBytes int64
	// MaxArchiveBytes caps the stopped container's full rootfs tar while the
	// Runtime streams it onto the host. It is distinct from MaxExportBytes
	// because the pinned exporter's base image is present in the archive too.
	// Defaults to 4 GiB.
	MaxArchiveBytes int64
	// MaxExportEntries caps filesystem objects under HandoffDir before any
	// archive-derived path is created on the host. Defaults to 10,000;
	// the exporter's blob-count budget (export.DefaultMaxBlobs) keeps an
	// export under it, so only the evidence channel can still overrun it.
	MaxExportEntries int
	// MaxManifestBytes caps the manifest.json read into the daemon heap
	// during verification. The per-file extraction budget (MaxExportBytes)
	// alone lets a hostile manifest grow to the full export budget, so an
	// unbounded read would load it all before JSON validation can reject it;
	// blobless entries (symlinks, submodules) evade MaxExportEntries yet each
	// still occupies a manifest record, so the manifest is not otherwise
	// bounded. Sits far above any honest §5.6 manifest and far below
	// MaxExportBytes. Defaults to 64 MiB.
	MaxManifestBytes int64
	// Scanner is the required check-7 scanning hook.
	Scanner OutputScanner
	// AuthStoreLeaser acquires and releases §5.4 auth-store mutation leases.
	// It is required only by handoffs whose spec carries an AuthStoreLease
	// claim; a leased handoff under a nil leaser fails closed.
	AuthStoreLeaser AuthStoreLeaser
	// InputBlobs supplies the bytes of a handoff's operator input files.
	// It is required only by handoffs whose spec carries Agent.Inputs; such a
	// handoff under a nil source fails closed before any runtime object.
	InputBlobs InputBlobSource
	// Journal durably records each handoff for restart-safe recovery. Nil
	// preserves the one-shot semantics exactly: nothing is recorded, a
	// crash strands objects as before, and Recover has nothing to work
	// from. Requiring a journal is the caller's operating-mode policy, not
	// the gate's.
	Journal HandoffJournal
	// Logger receives one structured record per launch (class, declared
	// size, how it ended, any memory-limit kill), the evidence sizes are
	// tuned from. Nil discards the records.
	Logger *slog.Logger
	// ReleaseRuntimeResources withdraws the rig grant for a handoff or
	// review namespace once the run's journal record is closed. Nil (no rig)
	// releases nothing. A failed release is logged and never changes the
	// run's outcome; the names stay bound.
	ReleaseRuntimeResources RuntimeResourceReleaser
	// Now supplies the current instant for lease windows and release stamps;
	// tests inject a fixed clock. Nil defaults to time.Now.
	Now func() time.Time
	// Sleep waits between state polls; tests inject a recording stub. Nil
	// defaults to a context-aware real sleep.
	Sleep              func(context.Context, time.Duration) error
	checkSeedWorkspace func(context.Context, string, int) error
	// readEgressAllowlist reads back the started proxy's table; tests script
	// it to model a proxy that realized another allowlist than the one
	// requested. Nil reads the proxy.
	readEgressAllowlist func(*connectProxy) (providers, registries []string)
	// listenEgressProxy supplies a TCP-addressed listener for tests. Nil
	// opens the real provider proxy listener.
	listenEgressProxy func() (net.Listener, error)
}

// withDefaults returns cfg with unset optional fields filled.
func (cfg Config) withDefaults() Config {
	if cfg.ExportRoot == "" {
		cfg.ExportRoot = filepath.Clean(os.TempDir())
	}
	if cfg.WorkspaceTarget == "" {
		cfg.WorkspaceTarget = export.HelperWorkspaceDir
	}
	if cfg.HandoffDir == "" {
		cfg.HandoffDir = export.HelperHandoffDir
	}
	if cfg.ProofPath == "" {
		cfg.ProofPath = "/handoff-proof.txt"
	}
	if cfg.SeedStageDir == "" {
		cfg.SeedStageDir = "/seed"
	}
	if cfg.SeedReadyDir == "" {
		cfg.SeedReadyDir = "/seed-ready"
	}
	if cfg.BaseProofPath == "" {
		cfg.BaseProofPath = "/handoff-base.txt"
	}
	if cfg.CredProofPath == "" {
		cfg.CredProofPath = "/handoff-cred.txt"
	}
	if cfg.SeedTimeout == 0 {
		cfg.SeedTimeout = 5 * time.Minute
	}
	if cfg.EgressProxyTimeout == 0 {
		cfg.EgressProxyTimeout = 15 * time.Second
	}
	if cfg.MaxSeedBytes == 0 {
		cfg.MaxSeedBytes = 512 << 20
	}
	if cfg.MaxSeedEntries == 0 {
		cfg.MaxSeedEntries = 100_000
	}
	if cfg.WriterStopTimeout == 0 {
		cfg.WriterStopTimeout = DefaultWriterStopTimeout
	}
	if cfg.StallInterval == 0 {
		cfg.StallInterval = DefaultStallInterval
	}
	if cfg.ExporterTimeout == 0 {
		cfg.ExporterTimeout = 5 * time.Minute
	}
	if cfg.TeardownTimeout == 0 {
		cfg.TeardownTimeout = 2 * time.Minute
	}
	if cfg.HandoffTimeout == 0 {
		// A wedge backstop, not an SLA, so size it generously above the
		// bounded operations it contains plus enough slack to stream,
		// extract, hash, and scan a near-max multi-GiB export without the
		// overall budget firing on a legitimately slow run. Operators facing
		// larger scans can raise it.
		//
		// Seeding contributes four SeedTimeout-bounded operations, not two:
		// the two staged copies as well as the seeder's and observer's waits.
		// Counting only the waits would quietly spend the export slack.
		cfg.HandoffTimeout = cfg.WriterStopTimeout + cfg.ExporterTimeout + 6*cfg.SeedTimeout + 15*time.Minute
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	if cfg.MaxExportBytes == 0 {
		cfg.MaxExportBytes = 2 << 30
	}
	if cfg.MaxArchiveBytes == 0 {
		cfg.MaxArchiveBytes = 4 << 30
	}
	if cfg.MaxExportEntries == 0 {
		cfg.MaxExportEntries = 10_000
	}
	if cfg.MaxManifestBytes == 0 {
		cfg.MaxManifestBytes = export.DefaultMaxCommitPlanBytes
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	return cfg
}

// validate reports the first violation in a defaults-applied Config.
func (cfg Config) validate() error {
	switch {
	case len(cfg.ProviderEndpoints) == 0:
		return fmt.Errorf("%w: ProviderEndpoints is required for provider_only egress", ErrInvalidConfig)
	case cfg.AgentImage != "" && !digestPinnedImagePattern.MatchString(cfg.AgentImage):
		return fmt.Errorf("%w: AgentImage %q is not digest-pinned", ErrInvalidConfig, cfg.AgentImage)
	case cfg.EgressProxyTimeout < 0:
		return fmt.Errorf("%w: EgressProxyTimeout %s is negative", ErrInvalidConfig, cfg.EgressProxyTimeout)
	case cfg.ExporterImage == "":
		return fmt.Errorf("%w: ExporterImage is required", ErrInvalidConfig)
	case !digestPinnedImagePattern.MatchString(cfg.ExporterImage):
		return fmt.Errorf("%w: ExporterImage %q is not digest-pinned", ErrInvalidConfig, cfg.ExporterImage)
	case len(cfg.ExporterCommand) == 0:
		return fmt.Errorf("%w: ExporterCommand is required", ErrInvalidConfig)
	case !cleanAbs(cfg.WorkspaceTarget):
		return fmt.Errorf("%w: WorkspaceTarget %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.WorkspaceTarget)
	case !cleanAbs(cfg.HandoffDir):
		return fmt.Errorf("%w: HandoffDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.HandoffDir)
	case !cleanAbs(cfg.ProofPath):
		return fmt.Errorf("%w: ProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.ProofPath)
	case !cleanAbs(cfg.SeedStageDir):
		return fmt.Errorf("%w: SeedStageDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedStageDir)
	case !cleanAbs(cfg.SeedReadyDir):
		return fmt.Errorf("%w: SeedReadyDir %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedReadyDir)
	case !cleanAbs(cfg.BaseProofPath):
		return fmt.Errorf("%w: BaseProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.BaseProofPath)
	case !cleanAbs(cfg.CredProofPath):
		return fmt.Errorf("%w: CredProofPath %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.CredProofPath)
	case !copyPathSafe(cfg.SeedStageDir):
		return fmt.Errorf("%w: SeedStageDir %q carries a container-reference delimiter", ErrInvalidConfig, cfg.SeedStageDir)
	case !copyPathSafe(cfg.SeedReadyDir):
		return fmt.Errorf("%w: SeedReadyDir %q carries a container-reference delimiter", ErrInvalidConfig, cfg.SeedReadyDir)
	case cfg.SeedRoot != "" && !cleanAbs(cfg.SeedRoot):
		return fmt.Errorf("%w: SeedRoot %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.SeedRoot)
	case !cleanAbs(cfg.ExportRoot):
		return fmt.Errorf("%w: ExportRoot %q is not a clean absolute non-root path", ErrInvalidConfig, cfg.ExportRoot)
	case cfg.SeedTimeout < 0:
		return fmt.Errorf("%w: SeedTimeout %s is negative", ErrInvalidConfig, cfg.SeedTimeout)
	case cfg.MaxSeedBytes < 0:
		return fmt.Errorf("%w: MaxSeedBytes %d is negative", ErrInvalidConfig, cfg.MaxSeedBytes)
	case cfg.MaxSeedEntries < 0:
		return fmt.Errorf("%w: MaxSeedEntries %d is negative", ErrInvalidConfig, cfg.MaxSeedEntries)
	case cfg.MaxExportBytes < 0:
		return fmt.Errorf("%w: MaxExportBytes %d is negative", ErrInvalidConfig, cfg.MaxExportBytes)
	case cfg.MaxArchiveBytes < 0:
		return fmt.Errorf("%w: MaxArchiveBytes %d is negative", ErrInvalidConfig, cfg.MaxArchiveBytes)
	case cfg.MaxExportEntries < 0:
		return fmt.Errorf("%w: MaxExportEntries %d is negative", ErrInvalidConfig, cfg.MaxExportEntries)
	case cfg.MaxManifestBytes < 0:
		return fmt.Errorf("%w: MaxManifestBytes %d is negative", ErrInvalidConfig, cfg.MaxManifestBytes)
	case cfg.WriterStopTimeout < 0:
		return fmt.Errorf("%w: WriterStopTimeout %s is negative", ErrInvalidConfig, cfg.WriterStopTimeout)
	case cfg.StallInterval < 0:
		return fmt.Errorf("%w: StallInterval %s is negative", ErrInvalidConfig, cfg.StallInterval)
	case cfg.ExporterTimeout < 0:
		return fmt.Errorf("%w: ExporterTimeout %s is negative", ErrInvalidConfig, cfg.ExporterTimeout)
	case cfg.PollInterval < 0:
		return fmt.Errorf("%w: PollInterval %s is negative", ErrInvalidConfig, cfg.PollInterval)
	case cfg.TeardownTimeout < 0:
		return fmt.Errorf("%w: TeardownTimeout %s is negative", ErrInvalidConfig, cfg.TeardownTimeout)
	case cfg.HandoffTimeout < 0:
		return fmt.Errorf("%w: HandoffTimeout %s is negative", ErrInvalidConfig, cfg.HandoffTimeout)
	case cfg.Scanner == nil:
		return fmt.Errorf("%w: Scanner is required (check 7 scans every export)", ErrInvalidConfig)
	}
	seenEndpoints := make(map[string]struct{}, len(cfg.ProviderEndpoints))
	for _, endpoint := range cfg.ProviderEndpoints {
		canonical, err := canonicalAuthority(endpoint)
		if err != nil || canonical != endpoint {
			return fmt.Errorf("%w: ProviderEndpoints contains a non-canonical authority", ErrInvalidConfig)
		}
		if _, duplicate := seenEndpoints[endpoint]; duplicate {
			return fmt.Errorf("%w: ProviderEndpoints contains a duplicate authority", ErrInvalidConfig)
		}
		seenEndpoints[endpoint] = struct{}{}
	}
	// Every path the gate collects evidence from is on some container's own
	// root filesystem and must be disjoint from the workspace, which the agent
	// writes and which is mounted into the exporter and observer. Were
	// ProofPath, HandoffDir, or BaseProofPath nested in the workspace,
	// agent-authored files could shadow a container's own output and forge
	// check 5's proof, the seeded-base proof, or a self-consistent manifest.
	//
	// SeedStageDir and SeedReadyDir are in the same set for a second reason:
	// on Apple container 1.1.0 a `container copy` into a mounted volume writes
	// nothing and still exits 0, so a stage directory nested in the workspace
	// would silently seed nothing. The gate leans on all of this, so it is
	// asserted here rather than left to depend on the default values.
	if err := disjointPaths(cfg.WorkspaceTarget, cfg.HandoffDir, cfg.ProofPath,
		cfg.SeedStageDir, cfg.SeedReadyDir, cfg.BaseProofPath, cfg.CredProofPath); err != nil {
		return err
	}
	// WorkspaceTarget is phrased into the exporter's --mount value; a comma or
	// control character there would let the CLI parse an injected mount option.
	if !cliSafe(cfg.WorkspaceTarget) {
		return fmt.Errorf("%w: WorkspaceTarget %q carries a CLI mount-option delimiter", ErrInvalidConfig, cfg.WorkspaceTarget)
	}
	return nil
}

// disjointPaths reports the first pair among the given absolute paths where
// one equals or nests under another; the proof, handoff, and workspace paths
// must all be mutually exclusive subtrees.
func disjointPaths(paths ...string) error {
	for i := range paths {
		for j := range paths {
			if i == j {
				continue
			}
			if paths[i] == paths[j] || strings.HasPrefix(paths[j], paths[i]+"/") {
				return fmt.Errorf("%w: path %q nests under %q; workspace, handoff, proof, and seed paths must be disjoint",
					ErrInvalidConfig, paths[j], paths[i])
			}
		}
	}
	return nil
}

// sleepContext sleeps for d or until ctx is done, whichever comes first.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
