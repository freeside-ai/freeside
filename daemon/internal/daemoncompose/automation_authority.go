package daemoncompose

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxContentBytes = 1 << 20

type AutomationController struct {
	maintenance  *hostMaintenance
	active       sync.Map
	runningBuild domain.Digest
	st           *store.Store
	now          func() time.Time
	root         string
	session      string
	probe        func(context.Context, string, domain.AutomationHolder) (publish.AutomationProbe, error)
	mode         domain.OperatingMode
	mu           sync.Mutex
	reader       func() *publish.AutomationReader
	transports   []automationTransport
	cleanup      func() *cleanupForge
	merger       func(domain.AutomationHolder) *publish.LandingMerger
	mint         func(context.Context, string, domain.AutomationHolder, domain.AutomationAction) (publish.InstallationToken, error)
}

func installedAutomation(st *store.Store, cfg StartOptions) *AutomationController {
	a := &AutomationController{st: st, now: nowOrWallClock(cfg.Now), session: rand.Text()}
	a.transports = []automationTransport{cleanupTransport{a}}
	if cfg.ReadinessEnvironment != "prod" || !filepath.IsAbs(cfg.StateDir) {
		return a
	}
	a.root = filepath.Join(cfg.StateDir, "automation")
	if cfg.StoredExecution != nil {
		a.mode = cfg.StoredExecution.Launch.OperatingMode
	} else if cfg.Claude != nil {
		a.mode = cfg.Claude.OperatingMode
	}
	return a
}

func (a *AutomationController) bindForge(late *StartupBindings) {
	a.reader = func() *publish.AutomationReader {
		if c := late.claude.Load(); c != nil {
			return c.automationReader
		}
		return nil
	}
	a.cleanup = func() *cleanupForge {
		c := late.claude.Load()
		if c == nil || c.automationMinter == nil {
			return nil
		}
		git, ok := c.publicationTransport.(*engine.GitPublicationTransport)
		if !ok {
			return nil
		}
		return &cleanupForge{reader: c.cleanupReader, writer: gitHubCleanupWriter, remove: git.DeleteBranch}
	}
	a.merger = func(h domain.AutomationHolder) *publish.LandingMerger {
		c := late.claude.Load()
		if c == nil || c.automationMinter == nil {
			return nil
		}
		reads := publish.NewLandingReadTokenSource(c.automationMinter, time.Now, h)
		rules := publish.NewLandingRulesTokenSource(c.automationMinter, time.Now, h)
		return publish.NewLandingMerger(reads, rules, &http.Client{Timeout: 30 * time.Second}, DefaultGitHubAPIBase)
	}
	a.probe = func(ctx context.Context, repo string, h domain.AutomationHolder) (publish.AutomationProbe, error) {
		c := late.claude.Load()
		if c == nil || c.automationMinter == nil {
			return publish.AutomationProbe{}, domain.ErrAutomationUnsupported
		}
		return c.automationMinter.ProbeAutomation(ctx, repo, h)
	}
	a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		c := late.claude.Load()
		if c == nil || c.automationMinter == nil {
			return publish.InstallationToken{}, domain.ErrAutomationUnsupported
		}
		return c.automationMinter.MintAutomation(ctx, repo, h, action)
	}
}

type automationConsent struct {
	Enrollment             engine.AutomationEnrollment
	Administrator, Machine ed25519.PublicKey
	SyncEpoch              string
	Devices                []domain.DeviceID
}

type automationChallenge struct {
	Repair                            repairTransfer
	Scope                             domain.AutomationScope
	Session, Nonce, SyncEpoch         string
	Build, Consent, Snapshot, Payload domain.Digest
	Revision, SnapshotRevision        int64
	Operation                         string
}

type automationDecision struct {
	Landing                                *engine.LandingInventory `json:",omitempty"`
	Repair                                 *repairObservation       `json:",omitempty"`
	Restoration                            *restorationEvidence     `json:",omitempty"`
	SharedAccounts                         []int64
	Challenge                              automationChallenge
	Designation                            domain.AutomationHolder
	Exclusive, Admitted, InventoryComplete bool
	Epoch, Fence                           int64
	Expires                                time.Time
	Transfer, SharedTransfer               domain.Digest
	Snapshot                               domain.AutomationSnapshot
	Grants                                 []domain.AutomationGrant
	RepairSlots                            []engine.AutomationRelease
	Exclusions                             []string
	Probe                                  publish.AutomationProbe
	Effect                                 *automationAuthorization
}

type automationAttestation struct {
	Decision               automationDecision
	Administrator, Machine []byte
}

type automationAdmission struct {
	automationDecision
	consent          automationConsent
	handover, shared engine.AutomationHandover
}

func (a *AutomationController) openFile(path string, read func(io.Reader) error) error {
	if !filepath.IsAbs(a.root) {
		return domain.ErrAutomationUnsupported
	}
	root, err := os.OpenRoot(a.root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return domain.ErrAutomationDenied
		}
		return domain.ErrAutomationUnsupported
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return domain.ErrAutomationDenied
		}
		if _, statErr := root.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			return domain.ErrAutomationDenied
		}
		return domain.ErrAutomationUnsupported
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return domain.ErrAutomationDenied
	}
	return read(f)
}

func (a *AutomationController) readFile(path string, out any) error {
	return a.openFile(path, func(r io.Reader) error {
		return strictjson.DecodeReader(r, out, strictjson.RejectInvalidUTF8, 8<<20)
	})
}

func (a *AutomationController) readContent(dir string, id domain.Digest) ([]byte, error) {
	if !contentaddr.Valid(string(id)) {
		return nil, domain.ErrAutomationDenied
	}
	var raw []byte
	err := a.openFile(filepath.Join(dir, contentaddr.Hex(string(id))), func(r io.Reader) error {
		var err error
		raw, err = io.ReadAll(io.LimitReader(r, maxContentBytes+1))
		if err != nil || len(raw) > maxContentBytes || contentaddr.Sum(raw) != string(id) {
			return domain.ErrAutomationDenied
		}
		return nil
	})
	return raw, err
}

func (a *AutomationController) consent(s domain.AutomationScope) (automationConsent, error) {
	var c automationConsent
	if a.root == "" || s.Validate() != nil {
		return c, domain.ErrAutomationUnsupported
	}
	path := fmt.Sprintf("%d-%s.json", s.RepositoryID, s.Role)
	if err := a.readFile(path, &c); err != nil {
		return c, err
	}
	if c.Enrollment.Holder.Scope != s || c.Enrollment.Holder.Validate() != nil || c.SyncEpoch == "" ||
		len(c.Administrator) != ed25519.PublicKeySize || len(c.Machine) != ed25519.PublicKeySize || bytes.Equal(c.Machine, c.Administrator) {
		return c, domain.ErrAutomationDenied
	}
	return c, nil
}

func (a *AutomationController) admit(ctx context.Context, q automationChallenge) (automationAdmission, error) {
	var live automationAdmission
	c, err := a.consent(q.Scope)
	if err != nil {
		return live, err
	}
	state, err := a.st.ServerState(ctx)
	if err != nil {
		return live, err
	}
	if state.SyncEpoch != c.SyncEpoch || a.session == "" {
		return live, domain.ErrAutomationDenied
	}
	q.SyncEpoch, q.Session, q.Nonce = c.SyncEpoch, a.session, rand.Text()
	q.Consent, err = domain.AutomationDigest(c)
	if err != nil {
		return live, err
	}
	q.Build, err = ExecutableBuild()
	if err != nil || q.Build != a.runningBuild || q.Build != c.Enrollment.Build {
		return live, domain.ErrAutomationDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(a.root, "authority.sock"))
	if err != nil {
		return live, domain.ErrAutomationUnsupported
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil || json.NewEncoder(conn).Encode(q) != nil {
		return live, domain.ErrAutomationDenied
	}
	var result automationAttestation
	if strictjson.DecodeReader(conn, &result, strictjson.RejectInvalidUTF8, 8<<20) != nil {
		return live, domain.ErrAutomationDenied
	}
	d := result.Decision
	message, err := json.Marshal(d)
	if err != nil || d.Challenge != q || !ed25519.Verify(c.Administrator, message, result.Administrator) || !ed25519.Verify(c.Machine, message, result.Machine) ||
		d.Designation != c.Enrollment.Holder ||
		!a.now().Before(d.Expires) || d.Expires.After(a.now().Add(30*time.Second)) {
		return live, domain.ErrAutomationDenied
	}
	live.automationDecision, live.consent = d, c
	if !d.Exclusive || !d.Admitted || d.Epoch < 1 || d.Fence < 1 || !contentaddr.Valid(string(d.Transfer)) {
		return live, domain.ErrAutomationDenied
	}
	live.handover, err = a.transferEvidence(d.Transfer)
	if err != nil || live.handover.Next != d.Designation {
		return live, domain.ErrAutomationDenied
	}
	live.shared = live.handover
	if d.Transfer != d.SharedTransfer {
		live.shared, err = a.transferEvidence(d.SharedTransfer)
		if err != nil || !live.shared.Retains(d.Designation) {
			return live, domain.ErrAutomationDenied
		}
	}
	if q.Scope.Role == domain.LandApprovedPRs {
		if d.RepairSlots == nil {
			return live, domain.ErrAutomationDenied
		}
		for _, r := range d.RepairSlots {
			if !r.RepairSlot(live.shared.Current.Generation) {
				return live, domain.ErrAutomationDenied
			}
		}
	}
	return live, nil
}

type witnessedApproval struct {
	Holder domain.AutomationHolder
	At     time.Time
	Grant  engine.LandingGrant
}

type approvalSignatures struct {
	Administrator, Machine []byte
}

func (a *AutomationController) witnessedGrant(live automationAdmission, g engine.LandingGrant) (domain.Digest, error) {
	record := witnessedApproval{Holder: live.Designation, At: g.Event.At, Grant: g}
	id, err := domain.AutomationDigest(record)
	if err != nil {
		return "", err
	}
	var signatures approvalSignatures
	if err = a.readFile(filepath.Join("evidence", contentaddr.Hex(string(id))), &signatures); err != nil {
		return "", err
	}
	message, err := json.Marshal(record)
	if err != nil || !ed25519.Verify(live.consent.Administrator, message, signatures.Administrator) || !ed25519.Verify(live.consent.Machine, message, signatures.Machine) {
		return "", domain.ErrAutomationDenied
	}
	return id, nil
}

func (a *AutomationController) transferEvidence(id domain.Digest) (engine.AutomationHandover, error) {
	var record engine.AutomationHandover
	if !contentaddr.Valid(string(id)) {
		return record, domain.ErrAutomationDenied
	}
	if err := a.readFile(filepath.Join("evidence", contentaddr.Hex(string(id))), &record); err != nil {
		return record, err
	}
	evidence, err := record.Transfer(a.now())
	if err != nil || evidence.Exclusion != id {
		return record, domain.ErrAutomationDenied
	}
	return record, nil
}

func (a *AutomationController) checkPredecessor(latest, old domain.AutomationControl, next engine.AutomationHandover) error {
	if latest.Transfer == nil || old.Revision > 0 && old.Transfer == nil {
		return domain.ErrAutomationDenied
	}
	expected := next.Old
	matchedLatest := false
	for {
		id := next.PreviousTransfer
		if next.Previous.Generation == latest.Designation.Generation {
			if id != "" && id != latest.Transfer.Exclusion {
				return domain.ErrAutomationDenied
			}
			id = latest.Transfer.Exclusion
			matchedLatest = true
		}
		if old.Revision > 0 && next.Previous.Generation == old.Designation.Generation {
			if id != "" && id != old.Transfer.Exclusion {
				return domain.ErrAutomationDenied
			}
			id = old.Transfer.Exclusion
		}
		prior, err := a.transferEvidence(id)
		if err != nil || prior.Current != next.Previous || prior.Next.Scope.RepositoryID != latest.Designation.Scope.RepositoryID || next.Cutoff.Before(prior.Cutoff) {
			return domain.ErrAutomationDenied
		}
		if prior.Current.Generation == latest.Designation.Generation && prior.Next != latest.Designation {
			return domain.ErrAutomationDenied
		}
		if prior.Next.Scope.Role == old.Designation.Scope.Role {
			holder := prior.Next
			if prior.Standalone() {
				holder = domain.AutomationHolder{}
			}
			if expected != holder {
				return domain.ErrAutomationDenied
			}
			expected = prior.Old
		}
		if matchedLatest && (old.Revision == 0 || prior.Next == old.Designation) {
			return nil
		}
		if prior.Current.Generation <= old.Designation.Generation || prior.Current.Generation < latest.Designation.Generation && !matchedLatest {
			return domain.ErrAutomationDenied
		}
		next = prior
	}
}

func (a *AutomationController) sharedGeneration(ctx context.Context, tx *store.ReadTx, live automationAdmission) error {
	h := live.Designation
	latest, generation := live.Transfer, h.Generation
	for _, role := range domain.AllAutomationRoles {
		if role == h.Scope.Role {
			continue
		}
		other, err := tx.LatestAutomationControl(ctx, h.Scope.RepositoryID, role)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if other.Designation.Generation <= h.Generation {
			continue
		}
		if other.Transfer == nil {
			return domain.ErrAutomationDenied
		}
		latest, generation = other.Transfer.Exclusion, other.Designation.Generation
	}
	if live.shared.Current.Generation < generation || (live.shared.Current.Generation == generation && live.SharedTransfer != latest) {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (a *AutomationController) verify(ctx context.Context, tx *store.ReadTx, live automationAdmission) (engine.ProjectAuthority, []string, error) {
	s := live.Designation.Scope
	var zero engine.ProjectAuthority
	if err := tx.RequireNewWorkOpen(ctx); err != nil {
		return zero, nil, err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return zero, nil, err
	}
	c, err := a.consent(s)
	if err != nil {
		return zero, nil, err
	}
	id, err := domain.AutomationDigest(c)
	if err != nil || id != live.Challenge.Consent || c.SyncEpoch != state.SyncEpoch || !a.now().Before(live.Expires) ||
		!live.InventoryComplete || !live.Probe.Matches(live.Designation) || a.mode != domain.ModeUnattended || c.Enrollment.Bounds.Mode != a.mode {
		return zero, nil, domain.ErrAutomationDenied
	}
	if err = a.sharedGeneration(ctx, tx, live); err != nil {
		return zero, nil, err
	}
	project, err := StoredProjectAuthority(ctx, tx, s.Project)
	if err != nil {
		return zero, nil, err
	}
	profile, err := tx.LatestTrustProfile(ctx, project.Repo)
	if err != nil {
		return zero, nil, err
	}
	protected := store.LandingExclusions(profile, slices.Concat(engine.AutomationControlPaths, live.Exclusions))
	trust, err := domain.AutomationDigest(protected)
	bounds := c.Enrollment.Bounds
	if err != nil || project.RepositoryID != s.RepositoryID || profile.RepositoryID != s.RepositoryID || profile.ProfileDigest != bounds.Profile || trust != bounds.Trust ||
		(domain.ProtectedPathConfig{ExtraAutomationControlPatterns: protected}).Validate() != nil {
		return zero, nil, domain.ErrAutomationDenied
	}
	for _, subject := range []domain.Digest{bounds.Policy, bounds.Trust, bounds.Profile, live.Transfer, live.SharedTransfer} {
		revoked, err := tx.AutomationRevoked(ctx, subject)
		if err != nil {
			return zero, nil, err
		}
		if revoked {
			return zero, nil, domain.ErrAutomationDenied
		}
	}
	return project, protected, nil
}

func (a *AutomationController) checkPin(ctx context.Context, tx *store.ReadTx, live automationAdmission, p domain.AutomationSnapshot) error {
	if !live.consent.Enrollment.Covers(p, live.Snapshot) || live.handover.Standalone() {
		return domain.ErrAutomationDenied
	}
	id, err := domain.AutomationDigest(p)
	if err != nil || (live.Challenge.Snapshot != "" && id != live.Challenge.Snapshot) {
		return domain.ErrAutomationDenied
	}
	if err := tx.CheckAutomationSnapshotRevocations(ctx, p); err != nil {
		return err
	}
	targets := map[hostTarget]domain.AutomationGrantID{}
	for i, gid := range p.Grants {
		var g domain.AutomationGrant
		switch live.Challenge.Operation {
		case "preflight", "setup", "transfer":
			if len(live.Grants) != len(p.Grants) {
				return domain.ErrAutomationDenied
			}
			g = live.Grants[i]
			if id, err := g.ID(); err != nil || id != gid || g.Validate() != nil {
				return domain.ErrAutomationDenied
			}
		default:
			g, err = tx.AutomationGrant(ctx, gid)
			if err != nil {
				return err
			}
		}
		revoked, err := tx.AutomationRevoked(ctx, domain.Digest(gid))
		if err != nil {
			return err
		}
		now := a.now()
		if revoked || !p.Includes(g) || g.Bounds != live.consent.Enrollment.Bounds || now.Before(g.ValidFrom) || !now.Before(g.ValidUntil) {
			return domain.ErrAutomationDenied
		}
		if g.Host != nil {
			target := cleanupTarget("", g.Host, g.Action)
			if existing, ok := targets[target]; ok && existing != gid {
				return domain.ErrAutomationDenied
			}
			targets[target] = gid
		}
	}
	return nil
}
