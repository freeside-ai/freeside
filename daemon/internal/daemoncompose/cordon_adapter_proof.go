package daemoncompose

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/antigravity"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	cordonAdapterProofDir      = "cordon-adapter-conformance"
	cordonAdapterStandingFile  = "cordon-adapter-standing.json"
	cordonAdapterProofPrefix   = "cordon-adapter-conformance-"
	cordonAdapterSeedPrefix    = ".cordon-adapter-conformance-"
	cordonAdapterReleaseBudget = 3 * time.Minute

	cordonAdapterProofRunID domain.RunID = "cordon-adapter-conformance"
)

var (
	cordonedWriterProof        = CordonedAdapterProof(domain.StageNameImplementation)
	cordonedSpecificationProof = CordonedAdapterProof(domain.StageNameSpecification)
	cordonedReviewProof        = CordonedAdapterProof(domain.StageNameReview)
)

type cordonedLaunchProof struct {
	proof  AdapterProof
	roles  []domain.RoleName
	vendor domain.AgentVendor
}

type cordonedProofKey struct {
	launch domain.StageName
	vendor domain.AgentVendor
}

func (l cordonedLaunchProof) launch() domain.StageName { return *l.proof.Launch }

func (l cordonedLaunchProof) key() cordonedProofKey {
	return cordonedProofKey{launch: l.launch(), vendor: l.vendor}
}

func (l cordonedLaunchProof) intentVendor() domain.AgentVendor {
	if l.vendor == domain.AgentVendorClaude {
		return ""
	}
	return l.vendor
}

var cordonedCodexWriterProof = cordonedLaunchProof{
	proof: AdapterProof{
		Class: cordonedWriterProof.Class, Launch: cordonedWriterProof.Launch, adapter: agentbaseline.CodexImplementationAdapter,
	},
	roles: []domain.RoleName{domain.RoleImplementer}, vendor: domain.AgentVendorCodex,
}

var cordonedCodexReviewProof = cordonedLaunchProof{
	proof: AdapterProof{
		Class: cordonedReviewProof.Class, Launch: cordonedReviewProof.Launch, adapter: agentbaseline.CodexReviewAdapter,
	},
	roles: []domain.RoleName{domain.RoleReviewer}, vendor: domain.AgentVendorCodex,
}

var cordonedAntigravityReviewProof = cordonedLaunchProof{
	proof: AdapterProof{
		Class: cordonedReviewProof.Class, Launch: cordonedReviewProof.Launch, adapter: agentbaseline.AntigravityReviewAdapter,
	},
	roles: []domain.RoleName{domain.RoleReviewer}, vendor: domain.AgentVendorAntigravity,
}

var cordonedAntigravityWriterProof = cordonedLaunchProof{
	proof: AdapterProof{
		Class: cordonedWriterProof.Class, Launch: cordonedWriterProof.Launch, adapter: agentbaseline.AntigravityImplementationAdapter,
	},
	roles: []domain.RoleName{domain.RoleImplementer}, vendor: domain.AgentVendorAntigravity,
}

var cordonedLaunchProofs = []cordonedLaunchProof{
	{proof: cordonedWriterProof, roles: []domain.RoleName{domain.RoleImplementer, domain.RoleRemediator}, vendor: domain.AgentVendorClaude},
	{proof: cordonedSpecificationProof, roles: []domain.RoleName{domain.RoleSpecifier}, vendor: domain.AgentVendorClaude},
	{proof: cordonedReviewProof, roles: []domain.RoleName{domain.RoleReviewer, domain.RoleShadowReviewer, domain.RoleRemediator, domain.RoleSpecifier, domain.RoleImplementer}, vendor: domain.AgentVendorClaude},
	cordonedCodexWriterProof,
	cordonedCodexReviewProof,
	cordonedAntigravityReviewProof,
	cordonedAntigravityWriterProof,
}

func cordonedLaunchProofFor(intent cordonAdapterProofIntent) (cordonedLaunchProof, bool) {
	launch := cmp.Or(intent.Launch, domain.StageNameImplementation)
	at := slices.IndexFunc(cordonedLaunchProofs, func(proof cordonedLaunchProof) bool {
		return proof.launch() == launch && proof.intentVendor() == intent.Vendor
	})
	if at < 0 {
		return cordonedLaunchProof{}, false
	}
	return cordonedLaunchProofs[at], true
}

type CordonProofLauncher interface {
	Launch(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error)
	Export(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	Started(context.Context, string) (bool, error)
	RequestCancellation(context.Context, string) error
	Recover(context.Context, cordon.RecoverRequest) (cordon.RecoveryResult, error)
	ReleaseFinished(context.Context, []string) error
}

type CordonProofHost struct {
	ID            domain.ExecutionHostID
	Launcher      CordonProofLauncher
	Refuse        func(context.Context) error
	Configuration func() domain.Digest
}

func (h CordonProofHost) configurationDigest() domain.Digest {
	if h.Configuration == nil {
		return ""
	}
	return h.Configuration()
}

func cordonProofHosts(
	gates map[domain.ExecutionHostID]*cordonGate,
	configuration func(domain.ExecutionHostID) domain.Digest,
) []CordonProofHost {
	ids := slices.Sorted(maps.Keys(gates))
	if at := slices.Index(ids, domain.DaemonHostID); at > 0 {
		ids = slices.Insert(slices.Delete(ids, at, at+1), 0, domain.DaemonHostID)
	}
	hosts := make([]CordonProofHost, 0, len(ids))
	for _, id := range ids {
		gate := gates[id]
		host := CordonProofHost{ID: id, Launcher: gate.backend, Refuse: gate.refuseLost}
		if configuration != nil {
			host.Configuration = func() domain.Digest { return configuration(id) }
		}
		hosts = append(hosts, host)
	}
	return hosts
}

type cordonProofObservation struct {
	host   domain.ExecutionHostID
	digest domain.Digest
}

type cordonAdapterStandingBinding struct {
	Launch              domain.StageName       `json:"launch"`
	Vendor              domain.AgentVendor     `json:"vendor"`
	AdapterDigest       domain.Digest          `json:"adapter_digest"`
	Generation          uint64                 `json:"generation"`
	ProvedAt            time.Time              `json:"proved_at"`
	Host                domain.ExecutionHostID `json:"host"`
	ConfigurationDigest domain.Digest          `json:"configuration_digest"`
}

func (b cordonAdapterStandingBinding) key() cordonedProofKey {
	return cordonedProofKey{launch: b.Launch, vendor: b.Vendor}
}

func provedOnlyOnTheDaemonHost(launch domain.StageName, vendor domain.AgentVendor) bool {
	return launch == domain.StageNameReview || vendor == domain.AgentVendorCodex || vendor == domain.AgentVendorAntigravity
}

func (b cordonAdapterStandingBinding) valid() bool {
	return b.Launch != "" && b.Vendor != "" && contentaddr.Valid(string(b.AdapterDigest)) &&
		b.Generation > 0 && !b.ProvedAt.IsZero() &&
		b.Host != "" &&
		(!provedOnlyOnTheDaemonHost(b.Launch, b.Vendor) || b.Host == domain.DaemonHostID) &&
		contentaddr.Valid(string(b.ConfigurationDigest))
}

type cordonAdapterStandingDocument struct {
	Version  int                            `json:"version"`
	Bindings []cordonAdapterStandingBinding `json:"bindings"`
}

type antigravityWriteLauncher interface {
	AntigravityWriter(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error)
	HasAntigravityCLI() bool
}

type codexProofAccessFunc func(
	context.Context, domain.AuthIdentityID, credential.CodexAdmissionGeneration,
) (runnerio.CodexAccessSnapshot, error)

type CordonAdapterProof struct {
	Store             *store.Store
	Selection         func(context.Context) (*engine.AgentSelection, error)
	Hosts             []CordonProofHost
	ReadToken         func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error)
	StateDir          string
	SeedRoot          string
	Base              domain.BaseRevision
	RequireProof      bool
	Logger            *slog.Logger
	Reviewer          cordonReviewer
	CodexWriter       codexWriteLauncher
	CodexAccess       codexProofAccessFunc
	CodexWriterAccess codexWriterAccessFunc
	Antigravity       *antigravityReviews
	AntigravityWriter antigravityWriteLauncher

	ProveAntigravity           bool
	AntigravityWriterContained bool
	RejectDeferred             bool
	SkipStandingWrite          bool

	candidate       *candidateAdapterProofs
	unfinished      map[cordonedProofKey]bool
	unreleased      map[domain.ExecutionHostID]bool
	ranOn           map[cordonedProofKey]map[cordonProofObservation]struct{}
	pendingStanding []cordonedLaunchProof
}

type cordonProofRetryError struct{ err error }

func (e *cordonProofRetryError) Error() string {
	return fmt.Sprintf("the cordoned adapter proof didn't finish, and the daemon retries it after a backoff: %v", e.err)
}

func (e *cordonProofRetryError) Unwrap() error { return e.err }

var errNoCordonProofHost = errors.New("no host has a cordon")

var errCordonProofRunUnreleased = errors.New("an earlier proof's run there isn't released yet")

type cordonAdapterProofIntent struct {
	Version      int
	InvocationID domain.InvocationID
	Launch       domain.StageName   `json:",omitempty"`
	Vendor       domain.AgentVendor `json:",omitempty"`
	Host         domain.ExecutionHostID
	Seed         string
	Export       cordon.ExportRequest
	Recorded     bool
	Enrollment   domain.ClientEnrollmentID `json:",omitempty"`
}

func latestAdapterProof(
	ctx context.Context, st *store.Store, proof AdapterProof,
) (record domain.AdapterConformance, found bool, expected domain.LaunchCapabilitySet, err error) {
	adapter, err := proof.adapter()
	if err != nil {
		return domain.AdapterConformance{}, false, nil, err
	}
	if proof.candidate != nil {
		record, found = proof.candidate.latest(proof)
	} else if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, found, err = tx.LatestAdapterConformance(ctx, adapter.Digest, proof.Class, proof.Launch)
		return err
	}); err != nil {
		return domain.AdapterConformance{}, false, nil, fmt.Errorf("read the adapter's newest %s proof: %w", proof.Class, err)
	}
	expected, err = proof.expected(adapter)
	if err != nil {
		return domain.AdapterConformance{}, false, nil, err
	}
	return record, found, expected, nil
}

func adapterProofRowStands(
	record domain.AdapterConformance, found bool, expected domain.LaunchCapabilitySet,
) bool {
	return found && record.Outcome == domain.ConformancePassed &&
		len(domain.MissingLaunchCapabilities(record.ProvedCapabilities, expected)) == 0
}

func adapterProofStands(ctx context.Context, st *store.Store, proof AdapterProof) (bool, error) {
	record, found, expected, err := latestAdapterProof(ctx, st, proof)
	if err != nil {
		return false, err
	}
	return adapterProofRowStands(record, found, expected), nil
}

func standingCordonedProofApplies(
	key cordonedProofKey,
	record domain.AdapterConformance, found bool, expected domain.LaunchCapabilitySet,
	binding *cordonAdapterStandingBinding,
	hostDigest func(domain.ExecutionHostID) (domain.Digest, bool),
) bool {
	if !adapterProofRowStands(record, found, expected) {
		return false
	}
	if binding == nil || !binding.valid() || binding.key() != key ||
		binding.Generation != record.Generation ||
		binding.AdapterDigest != record.AdapterDigest ||
		!binding.ProvedAt.Equal(record.ProvedAt) {
		return false
	}
	current, present := hostDigest(binding.Host)
	return present && contentaddr.Valid(string(current)) && current == binding.ConfigurationDigest
}

func (p *CordonAdapterProof) hostConfigurationDigest(id domain.ExecutionHostID) (domain.Digest, bool) {
	at := slices.IndexFunc(p.Hosts, func(host CordonProofHost) bool { return host.ID == id })
	if at < 0 {
		return "", false
	}
	return p.Hosts[at].configurationDigest(), true
}

func (p *CordonAdapterProof) standingPath() string {
	return filepath.Join(p.StateDir, cordonAdapterStandingFile)
}

func loadStandingBindings(path string) (map[cordonedProofKey]cordonAdapterStandingBinding, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own state directory
	if err != nil {
		return nil, err
	}
	var doc cordonAdapterStandingDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("unsupported standing binding version %d in %s", doc.Version, path)
	}
	bindings := make(map[cordonedProofKey]cordonAdapterStandingBinding, len(doc.Bindings))
	for _, binding := range doc.Bindings {
		if !binding.valid() {
			return nil, fmt.Errorf("invalid standing binding for %q/%q in %s", binding.Launch, binding.Vendor, path)
		}
		key := binding.key()
		if _, duplicate := bindings[key]; duplicate {
			return nil, fmt.Errorf("duplicate standing binding for %q/%q in %s", binding.Launch, binding.Vendor, path)
		}
		bindings[key] = binding
	}
	return bindings, nil
}

func (p *CordonAdapterProof) readStandingBindings() map[cordonedProofKey]cordonAdapterStandingBinding {
	path := p.standingPath()
	bindings, err := loadStandingBindings(path)
	if err != nil {
		p.Logger.Warn("read cordoned adapter standing bindings; proving launches again", "path", path, "error", err)
		return nil
	}
	return bindings
}

func (p *CordonAdapterProof) writeStandingBinding(binding cordonAdapterStandingBinding) {
	if !binding.valid() {
		return
	}
	path := p.standingPath()
	bindings, err := loadStandingBindings(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			p.Logger.Warn("replace unreadable cordoned adapter standing bindings", "path", path, "error", err)
		}
		bindings = map[cordonedProofKey]cordonAdapterStandingBinding{}
	}
	bindings[binding.key()] = binding
	ordered := make([]cordonAdapterStandingBinding, 0, len(bindings))
	for _, item := range bindings {
		ordered = append(ordered, item)
	}
	slices.SortFunc(ordered, func(a, b cordonAdapterStandingBinding) int {
		if c := cmp.Compare(a.Launch, b.Launch); c != 0 {
			return c
		}
		return cmp.Compare(a.Vendor, b.Vendor)
	})
	body, err := json.Marshal(cordonAdapterStandingDocument{Version: 1, Bindings: ordered})
	if err != nil {
		p.Logger.Warn("encode cordoned adapter standing bindings", "path", path, "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		p.Logger.Warn("create cordoned adapter standing bindings directory", "path", path, "error", err)
		return
	}
	if err := atomicfile.WriteFile(path, body, 0o600); err != nil {
		p.Logger.Warn("write cordoned adapter standing bindings", "path", path, "error", err)
	}
}

func (p *CordonAdapterProof) recordObservation(
	key cordonedProofKey, host domain.ExecutionHostID, before, after domain.Digest,
) {
	if p.ranOn == nil {
		p.ranOn = make(map[cordonedProofKey]map[cordonProofObservation]struct{}, len(cordonedLaunchProofs))
	}
	seen := p.ranOn[key]
	if seen == nil {
		seen = map[cordonProofObservation]struct{}{}
		p.ranOn[key] = seen
	}
	seen[cordonProofObservation{host: host, digest: before}] = struct{}{}
	seen[cordonProofObservation{host: host, digest: after}] = struct{}{}
}

func (p *CordonAdapterProof) recordStandingBinding(ctx context.Context, launch cordonedLaunchProof) {
	observed := p.ranOn[launch.key()]
	if len(observed) != 1 {
		return
	}
	var only cordonProofObservation
	for item := range observed {
		only = item
	}
	if only.host == "" || !contentaddr.Valid(string(only.digest)) {
		return
	}
	record, found, expected, err := latestAdapterProof(ctx, p.Store, launch.proof)
	if err != nil {
		p.Logger.Warn("read cordoned adapter conformance after proof; skipping standing binding",
			"launch", string(launch.launch()), "vendor", string(launch.vendor), "error", err)
		return
	}
	if !adapterProofRowStands(record, found, expected) {
		return
	}
	p.writeStandingBinding(cordonAdapterStandingBinding{
		Launch:              launch.launch(),
		Vendor:              launch.vendor,
		AdapterDigest:       record.AdapterDigest,
		Generation:          record.Generation,
		ProvedAt:            record.ProvedAt.UTC(),
		Host:                only.host,
		ConfigurationDigest: only.digest,
	})
}

func (p *CordonAdapterProof) markUnfinished(launches []cordonedLaunchProof, err error) {
	if p.unfinished == nil {
		p.unfinished = make(map[cordonedProofKey]bool, len(cordonedLaunchProofs))
	}
	retryable := adapterProofRetryable(err)
	for _, launch := range launches {
		p.unfinished[launch.key()] = retryable
	}
}

func (p *CordonAdapterProof) CommitStandingBindings(ctx context.Context) {
	p.SkipStandingWrite = false
	p.RejectDeferred = false
	if p.candidate != nil {
		p.pendingStanding = nil
		return
	}
	for _, launch := range p.pendingStanding {
		p.recordStandingBinding(ctx, launch)
	}
	p.pendingStanding = nil
}

func (p *CordonAdapterProof) ProveHeld(ctx context.Context) (ran bool, err error) {
	var held []cordonedLaunchProof
	for _, launch := range p.launchProofs(ctx) {
		stands, err := adapterProofStands(ctx, p.Store, launch.proof)
		if err != nil {
			return false, err
		}
		if !stands || p.unfinished[launch.key()] {
			held = append(held, launch)
		}
	}
	if len(held) == 0 {
		return false, p.recover(ctx)
	}
	return true, p.prove(ctx, held)
}

func (p *CordonAdapterProof) Recover(ctx context.Context) error { return p.recover(ctx) }

func (p *CordonAdapterProof) ProveAtStart(ctx context.Context) (retry bool, err error) {
	err = p.proveAtStart(ctx)
	if ctx.Err() != nil {
		return false, errors.Join(ctx.Err(), err)
	}
	if adapterProofRetryable(err) {
		if p.RejectDeferred {
			return false, err
		}
		p.Logger.Warn("the start's cordoned adapter proof didn't finish; the cordoned launches it covers hold while the "+
			"daemon retries it after a backoff", "error", err)
		return true, nil
	}
	return false, err
}

func (p *CordonAdapterProof) proveAtStart(ctx context.Context) error {
	launches := p.launchProofs(ctx)
	if err := p.recover(ctx); err != nil {
		p.markUnfinished(launches, err)
		return err
	}
	bindings := p.readStandingBindings()
	var held []cordonedLaunchProof
	for _, launch := range launches {
		record, found, expected, err := latestAdapterProof(ctx, p.Store, launch.proof)
		if err != nil {
			p.Logger.Warn("read cordoned adapter conformance at start; proving launch again",
				"launch", string(launch.launch()), "vendor", string(launch.vendor), "error", err)
			held = append(held, launch)
			continue
		}
		var binding *cordonAdapterStandingBinding
		if b, ok := bindings[launch.key()]; ok {
			binding = &b
		}
		if !p.unfinished[launch.key()] &&
			standingCordonedProofApplies(launch.key(), record, found, expected, binding, p.hostConfigurationDigest) {
			p.Logger.Info("reusing standing cordoned adapter proof",
				"launch", string(launch.launch()), "vendor", string(launch.vendor),
				"generation", record.Generation, "host", string(binding.Host))
			continue
		}
		held = append(held, launch)
	}
	if len(held) == 0 {
		return nil
	}
	return p.proveRecovered(ctx, held)
}

func (p *CordonAdapterProof) Prove(ctx context.Context) error {
	return p.prove(ctx, p.launchProofs(ctx))
}

func (p *CordonAdapterProof) launchProofs(ctx context.Context) []cordonedLaunchProof {
	return slices.DeleteFunc(p.servedLaunches(), func(launch cordonedLaunchProof) bool {
		switch {
		case launch.key() == cordonedAntigravityWriterProof.key():
			return !p.writerSelected(ctx, domain.HarnessClientAntigravityCLI) ||
				!p.antigravityApproved(ctx, launch, domain.AntigravityCallProofLaunch, domain.AntigravityCallWriter)
		case launch.vendor == domain.AgentVendorAntigravity:
			return !p.antigravityApproved(ctx, launch, domain.AntigravityCallProofLaunch)
		case launch.key() == cordonedCodexWriterProof.key():
			return !p.writerSelected(ctx, domain.HarnessClientCodexCLI)
		}
		return false
	})
}

func (p *CordonAdapterProof) writerSelected(ctx context.Context, harness domain.HarnessClientKind) bool {
	if p.Selection == nil {
		return false
	}
	selection, err := p.Selection(ctx)
	if err != nil {
		return false
	}
	lineup, err := selection.Tree.ResolveLineup()
	if err != nil {
		return false
	}
	line, ok := lineup.Line(domain.RoleImplementer)
	if !ok {
		return false
	}
	client, known, err := roleLineClient(ctx, p.Store, selection.Tree, line)
	if err != nil {
		return false
	}
	if known {
		return client == harness
	}
	return treeHasWriterAdapter(selection.Tree, harness)
}

func (p *CordonAdapterProof) servedLaunches() []cordonedLaunchProof {
	launches := slices.Clone(cordonedLaunchProofs)
	for i := range launches {
		launches[i].proof.candidate = p.candidate
	}
	return slices.DeleteFunc(launches, func(launch cordonedLaunchProof) bool {
		switch {
		case launch.key() == cordonedCodexWriterProof.key():
			return p.CodexWriter == nil || p.CodexWriterAccess == nil || !p.CodexWriter.HasCodexCLI()
		case launch.vendor == domain.AgentVendorCodex:
			return p.Reviewer == nil || p.CodexAccess == nil || !p.Reviewer.HasCodexCLI()
		case launch.key() == cordonedAntigravityWriterProof.key():
			return p.AntigravityWriter == nil || p.Antigravity == nil || !p.AntigravityWriterContained ||
				!p.AntigravityWriter.HasAntigravityCLI()
		case launch.vendor == domain.AgentVendorAntigravity:
			return p.Reviewer == nil || !p.ProveAntigravity || !p.Reviewer.HasAntigravityCLI()
		case launch.launch() == domain.StageNameReview:
			return p.Reviewer == nil
		}
		return false
	})
}

func (p *CordonAdapterProof) antigravityApproved(
	ctx context.Context, launch cordonedLaunchProof, kinds ...domain.AntigravityCallKind,
) bool {
	for _, kind := range kinds {
		approved, err := p.Antigravity.homes.approvedOn(ctx, domain.DaemonHostID, kind)
		if err != nil {
			p.Logger.Warn("read an Antigravity approval; the launch stays held",
				"launch", string(launch.launch()), "kind", string(kind), "error", err)
		}
		if !approved {
			return false
		}
	}
	return true
}

func (p *CordonAdapterProof) prove(ctx context.Context, launches []cordonedLaunchProof) error {
	if err := p.recover(ctx); err != nil {
		p.markUnfinished(launches, err)
		return err
	}
	return p.proveRecovered(ctx, launches)
}

func (p *CordonAdapterProof) proveRecovered(ctx context.Context, launches []cordonedLaunchProof) error {
	if p.unfinished == nil {
		p.unfinished = make(map[cordonedProofKey]bool, len(cordonedLaunchProofs))
	}
	if p.ranOn == nil {
		p.ranOn = make(map[cordonedProofKey]map[cordonProofObservation]struct{}, len(cordonedLaunchProofs))
	}
	selection, selectionErr := p.Selection(ctx)
	var errs []error
	for _, launch := range launches {
		delete(p.ranOn, launch.key())
		err := p.proveLaunch(ctx, launch, selection, selectionErr)
		p.unfinished[launch.key()] = adapterProofRetryable(err)
		if err != nil {
			errs = append(errs, fmt.Errorf("the %s %s launch's proof: %w", launch.vendor, launch.launch(), err))
			continue
		}
		if p.candidate == nil {
			if p.SkipStandingWrite {
				p.pendingStanding = append(p.pendingStanding, launch)
			} else {
				p.recordStandingBinding(ctx, launch)
			}
		}
	}
	return errors.Join(errs...)
}

func (p *CordonAdapterProof) proveLaunch(
	ctx context.Context, launch cordonedLaunchProof, selection *engine.AgentSelection, selectionErr error,
) error {
	if selectionErr != nil {
		return RecordObservedAdapterConformance(ctx, p.Store, launch.proof, nil, selectionErr, time.Now().UTC())
	}
	observe := func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) { return p.observe(ctx, launch, agent) }
	switch {
	case launch.key() == cordonedCodexWriterProof.key():
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			return p.observeWriter(ctx, launch, agent, p.prepareCodexWriter)
		}
	case launch.key() == cordonedAntigravityWriterProof.key():
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			return p.observeWriter(ctx, launch, agent, p.prepareAntigravityWriter)
		}
	case launch.vendor == domain.AgentVendorCodex:
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			return p.observeReview(ctx, launch, agent, p.prepareCodexReview)
		}
	case launch.vendor == domain.AgentVendorAntigravity:
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			return p.observeReview(ctx, launch, agent, p.prepareAntigravityReview)
		}
	case launch.launch() == domain.StageNameReview:
		observe = func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			return p.observeReview(ctx, launch, agent, p.prepareReview)
		}
	}
	err := ProveSelectedAdapterForRoles(ctx, p.Store, p.Logger, launch.proof, launch.roles, *selection, observe)
	var pending *adapterRecoveryPending
	if errors.As(err, &pending) {
		return &cordonProofRetryError{err}
	}
	return err
}

func (p *CordonAdapterProof) observe(
	ctx context.Context, launch cordonedLaunchProof, agent engine.RoleAgent,
) (domain.LaunchCapabilitySet, error) {
	started := time.Now()
	runCtx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	token, err := p.ReadToken(runCtx, agent.Enrollment.ID, agent.Generation.Ordinal)
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, fmt.Errorf("read the setup token of enrollment %s generation %d: %w",
			agent.Enrollment.ID, agent.Generation.Ordinal, err))
	}
	var refusals []error
	for _, host := range p.Hosts {
		if runCtx.Err() != nil {
			break
		}
		observed, ran, err := p.observeOn(ctx, runCtx, host, launch, agent, token)
		if ran {
			if err != nil {
				err = adapterProofBudgetError(runCtx, started, err)
			}
			return observed, err
		}
		refusals = append(refusals, fmt.Errorf("host %q: %w", host.ID, err))
	}
	if len(refusals) == 0 {
		refusals = append(refusals, cmp.Or(context.Cause(runCtx), errNoCordonProofHost))
	}
	return nil, &cordonProofRetryError{fmt.Errorf("no host could launch it: %w", errors.Join(refusals...))}
}

type cordonProofRun struct {
	launch  domain.StageName
	intent  cordonAdapterProofIntent
	request cordon.LaunchRequest
	task    claude.ConformanceTask
}

func (p *CordonAdapterProof) prepare(
	ctx context.Context, host domain.ExecutionHostID, proof cordonedLaunchProof, agent engine.RoleAgent,
	token runnerio.SetupToken,
) (_ cordonProofRun, err error) {
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return cordonProofRun{}, err
	}
	id := domain.InvocationID(cordonAdapterProofPrefix + hex.EncodeToString(nonce[:]))
	if err := os.MkdirAll(p.SeedRoot, 0o700); err != nil {
		return cordonProofRun{}, err
	}
	seed, err := os.MkdirTemp(filepath.Clean(p.SeedRoot), cordonAdapterSeedPrefix)
	if err != nil {
		return cordonProofRun{}, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(seed)
		}
	}()
	task, err := claude.NewConformanceTask(ctx, seed, p.Base)
	if err != nil {
		return cordonProofRun{}, err
	}
	launch, export, err := claude.CordonConformanceLaunch(ctx, claude.CordonConformanceInput{
		Task: task, Launch: proof.launch(), InvocationID: id, Identity: agent.Identity.ID,
		RouteModelID: model, NativeEffort: nativeEffort,
	})
	if err != nil {
		return cordonProofRun{}, err
	}
	return cordonProofRun{
		launch: proof.launch(),
		intent: cordonAdapterProofIntent{
			Version: 1, InvocationID: id, Launch: proof.launch(), Host: host, Seed: seed,
			Export: cordonExportRequest(export),
		},
		request: cordon.LaunchRequest{
			Class: proof.proof.Class, RunID: launch.RunID,
			Repository: launch.Base.Repo, BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA,
			Prompt: launch.Prompt, HostInstructions: launch.Instructions, Args: launch.Args,
			Token: token, RequireProof: p.RequireProof,
			Seeder:   workspaceSeeder{workspace: task.Seed},
			AskUsage: launch.AskUsage,
		},
		task: task,
	}, nil
}

func (p *CordonAdapterProof) observeOn(
	ctx, runCtx context.Context, host CordonProofHost, proof cordonedLaunchProof, agent engine.RoleAgent,
	token runnerio.SetupToken,
) (observed domain.LaunchCapabilitySet, ran bool, err error) {
	if p.unreleased[host.ID] {
		return nil, false, errCordonProofRunUnreleased
	}
	if host.Refuse != nil {
		if err := host.Refuse(runCtx); err != nil {
			return nil, false, err
		}
	}
	run, err := p.prepare(runCtx, host.ID, proof, agent, token)
	if err != nil {
		return nil, true, err
	}
	beforeDigest := host.configurationDigest()
	if err := p.writeIntent(run.intent); err != nil {
		return nil, true, errors.Join(err, os.RemoveAll(run.intent.Seed))
	}
	result, launchErr := host.Launcher.Launch(runCtx, run.request)
	if launchErr != nil {
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
		defer cancel()
		began, startedErr := host.Launcher.Started(checkCtx, run.request.RunID)
		if startedErr != nil {
			p.unreleased[host.ID] = true
			run.intent.Recorded = true
			return nil, false, errors.Join(launchErr, startedErr, p.writeIntent(run.intent))
		}
		if !began {
			if err := p.forget(ctx, run.intent); err != nil {
				return nil, true, &adapterRecoveryPending{errors.Join(launchErr, err)}
			}
			return nil, false, launchErr
		}
	}
	p.recordObservation(proof.key(), host.ID, beforeDigest, host.configurationDigest())
	var runErr error
	if launchErr != nil {
		runErr = fmt.Errorf("launch the cordoned adapter proof on host %q: %w", host.ID, launchErr)
	} else {
		observed, runErr = judgeCordonProof(runCtx, host.Launcher, result, run)
	}
	if err := p.retire(ctx, host, run.intent); err != nil {
		p.unreleased[host.ID] = true
		return nil, true, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	return observed, true, runErr
}

func judgeCordonProof(
	ctx context.Context, launcher CordonProofLauncher, result cordon.LaunchResult, run cordonProofRun,
) (domain.LaunchCapabilitySet, error) {
	if result.EndedBy != cordon.EndedByExited || result.ExitCode != 0 {
		return nil, fmt.Errorf("the cordoned adapter proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	}
	exported, err := launcher.Export(ctx, run.intent.Export)
	if err != nil {
		return nil, fmt.Errorf("export the cordoned adapter proof's run: %w", err)
	}
	return claude.JudgeCordonConformance(exported, run.task, run.launch, run.intent.InvocationID)
}

func (p *CordonAdapterProof) intentPath(id domain.InvocationID) string {
	return filepath.Join(p.StateDir, cordonAdapterProofDir, string(id)+".json")
}

func (p *CordonAdapterProof) writeIntent(intent cordonAdapterProofIntent) error {
	body, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	path := p.intentPath(intent.InvocationID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, body, 0o600)
}

func (p *CordonAdapterProof) retire(ctx context.Context, host CordonProofHost, intent cordonAdapterProofIntent) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
	defer cancel()
	release := releaseCordonProofRun(ctx, host, intent.Export)
	if intent.Launch == domain.StageNameReview {
		release = releaseCordonReviewProofRun(ctx, p.Reviewer, intent.Export.RunID)
	}
	if release != nil {
		return release
	}
	return p.forget(ctx, intent)
}

func (p *CordonAdapterProof) forget(ctx context.Context, intent cordonAdapterProofIntent) error {
	if intent.Enrollment != "" {
		if err := p.Antigravity.homes.releaseHolder(
			context.WithoutCancel(ctx), intent.Enrollment, intent.Host, domain.InvocationID(intent.Export.RunID)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(intent.Seed); err != nil {
		return err
	}
	return os.Remove(p.intentPath(intent.InvocationID))
}

func releaseCordonProofRun(ctx context.Context, host CordonProofHost, export cordon.ExportRequest) error {
	runID := export.RunID
	if err := host.Launcher.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err := host.Launcher.Started(ctx, runID)
	if err != nil || !left {
		return err
	}
	if err := host.Launcher.RequestCancellation(ctx, runID); err != nil &&
		!errors.Is(err, cordon.ErrNoRun) && !errors.Is(err, cordon.ErrRunEnded) {
		return err
	}
	if _, err := host.Launcher.Recover(ctx, cordon.RecoverRequest{RunID: runID, Export: export}); err != nil &&
		!errors.Is(err, runnerio.ErrACPWriterUnproven) {
		return err
	}
	if err := host.Launcher.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err = host.Launcher.Started(ctx, runID)
	if err == nil && left {
		err = fmt.Errorf("the cordoned adapter proof's run %s is still on host %q after its release", runID, host.ID)
	}
	return err
}

func (p *CordonAdapterProof) recover(ctx context.Context) error {
	p.unreleased = map[domain.ExecutionHostID]bool{}
	root := filepath.Join(p.StateDir, cordonAdapterProofDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		body, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own recovery directory
		if err != nil {
			return err
		}
		var intent cordonAdapterProofIntent
		if err := json.Unmarshal(body, &intent); err != nil {
			return fmt.Errorf("decode cordoned adapter proof recovery record %s: %w", path, err)
		}
		launch, known := cordonedLaunchProofFor(intent)
		if !known || !p.ownIntent(intent, entry.Name()) {
			return fmt.Errorf("invalid cordoned adapter proof recovery record %s", path)
		}
		launch.proof.candidate = p.candidate
		if !intent.Recorded {
			if err := RecordObservedAdapterConformance(ctx, p.Store, launch.proof, nil,
				errors.New("interrupted cordoned adapter proof"), time.Now().UTC()); err != nil {
				return err
			}
			intent.Recorded = true
			if err := p.writeIntent(intent); err != nil {
				return err
			}
		}
		at := slices.IndexFunc(p.Hosts, func(host CordonProofHost) bool { return host.ID == intent.Host })
		if intent.Launch == domain.StageNameReview && p.Reviewer == nil {
			at = -1
		}
		if intent.Enrollment != "" && (at < 0 || p.Antigravity == nil) {
			p.Logger.Warn("an interrupted Antigravity proof can't be ended by this daemon; its hold on the sign-in stands",
				"host", string(intent.Host), "run", intent.Export.RunID, "enrollment", string(intent.Enrollment))
			continue
		}
		if at < 0 {
			p.Logger.Warn("an interrupted cordoned adapter proof ran on a host this daemon no longer has; its run stays there",
				"host", string(intent.Host), "run", intent.Export.RunID)
			if err := p.forget(ctx, intent); err != nil {
				return err
			}
			continue
		}
		if err := p.retire(ctx, p.Hosts[at], intent); err != nil {
			p.unreleased[intent.Host] = true
			p.Logger.Warn("an interrupted cordoned adapter proof's run isn't released yet; the next proof tries again",
				"host", string(intent.Host), "run", intent.Export.RunID, "error", err)
		}
	}
	return nil
}

func (p *CordonAdapterProof) ownIntent(intent cordonAdapterProofIntent, name string) bool {
	id := string(intent.InvocationID)
	return intent.Version == 1 &&
		(!provedOnlyOnTheDaemonHost(intent.Launch, intent.Vendor) || intent.Host == domain.DaemonHostID) &&
		(intent.Enrollment != "") == (intent.Vendor == domain.AgentVendorAntigravity) &&
		strings.HasPrefix(id, cordonAdapterProofPrefix) && filepath.Base(id) == id && name == id+".json" &&
		intent.Export.RunID == claude.RunIDFor(intent.InvocationID) &&
		filepath.IsAbs(p.SeedRoot) &&
		intent.Seed == filepath.Join(filepath.Clean(p.SeedRoot), filepath.Base(intent.Seed)) &&
		strings.HasPrefix(filepath.Base(intent.Seed), cordonAdapterSeedPrefix)
}

type cordonWriterProofRun struct {
	intent cordonAdapterProofIntent
	launch func(context.Context) (cordon.LaunchResult, error)
	judge  func(cordon.ExportResult) (domain.LaunchCapabilitySet, error)
}

func (p *CordonAdapterProof) observeWriter(
	ctx context.Context, launch cordonedLaunchProof, agent engine.RoleAgent,
	prepare func(context.Context, engine.RoleAgent) (cordonWriterProofRun, error),
) (domain.LaunchCapabilitySet, error) {
	host, ok := p.daemonHost()
	if !ok {
		return nil, &cordonProofRetryError{errNoCordonProofHost}
	}
	if p.unreleased[host.ID] {
		return nil, &cordonProofRetryError{errCordonProofRunUnreleased}
	}
	if host.Refuse != nil {
		if err := host.Refuse(ctx); err != nil {
			return nil, &cordonProofRetryError{err}
		}
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	run, err := prepare(runCtx, agent)
	var unlaunched *cordonProofRetryError
	if errors.As(err, &unlaunched) {
		return nil, err
	}
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, err)
	}
	intent := run.intent
	beforeDigest := host.configurationDigest()
	if err := p.writeIntent(intent); err != nil {
		return nil, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	result, launchErr := run.launch(runCtx)
	if launchErr != nil {
		checkCtx, cancelCheck := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
		defer cancelCheck()
		began, startedErr := host.Launcher.Started(checkCtx, intent.Export.RunID)
		switch {
		case startedErr != nil:
			p.unreleased[host.ID] = true
			intent.Recorded = true
			return nil, &cordonProofRetryError{errors.Join(launchErr, startedErr, p.writeIntent(intent))}
		case !began:
			if err := p.forget(ctx, intent); err != nil {
				return nil, &adapterRecoveryPending{errors.Join(launchErr, err)}
			}
			return nil, &cordonProofRetryError{launchErr}
		}
	}
	p.recordObservation(launch.key(), host.ID, beforeDigest, host.configurationDigest())
	var (
		observed domain.LaunchCapabilitySet
		runErr   error
	)
	switch {
	case launchErr != nil:
		runErr = fmt.Errorf("launch the cordoned %s writer proof: %w", launch.vendor, launchErr)
	case result.EndedBy != cordon.EndedByExited || result.ExitCode != 0:
		runErr = fmt.Errorf("the cordoned %s writer proof's run ended %q with exit code %d", launch.vendor, result.EndedBy, result.ExitCode)
	default:
		var exported cordon.ExportResult
		if exported, runErr = host.Launcher.Export(runCtx, intent.Export); runErr != nil {
			runErr = fmt.Errorf("export the cordoned %s writer proof's run: %w", launch.vendor, runErr)
		} else {
			observed, runErr = run.judge(exported)
		}
	}
	if err := p.retire(ctx, host, intent); err != nil {
		p.unreleased[host.ID] = true
		return nil, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	if runErr != nil {
		runErr = adapterProofBudgetError(runCtx, started, runErr)
	}
	return observed, runErr
}

func (p *CordonAdapterProof) prepareCodexWriter(ctx context.Context, agent engine.RoleAgent) (cordonWriterProofRun, error) {
	snapshot, err := p.CodexWriterAccess(ctx, cordonAdapterProofRunID, agent.Identity.ID, agent.Generation.AuthStoreVolume,
		&credential.CodexAdmissionGeneration{
			EnrollmentID: agent.Enrollment.ID, Generation: agent.Generation.Ordinal,
		})
	if err != nil {
		err = fmt.Errorf("identity %s's access-only snapshot: %w", agent.Identity.ID, err)
		if !errors.Is(err, credential.ErrCodexAuthNeedsReenrollment) && credential.ClassifyCodexLaunchFailure(err) == domain.ReviewFailureTransient {
			return cordonWriterProofRun{}, &cordonProofRetryError{err}
		}
		return cordonWriterProofRun{}, err
	}
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	intent, task, err := p.seedDaemonProof(ctx, domain.StageNameImplementation, domain.AgentVendorCodex,
		func(ctx context.Context, seed string) (claude.ConformanceTask, error) {
			return codex.NewWriterConformanceTask(ctx, seed, p.Base)
		})
	if err != nil {
		return cordonWriterProofRun{}, err
	}
	prepared, err := codex.CordonWriterConformanceLaunch(task, intent.InvocationID, model, nativeEffort)
	if err != nil {
		return cordonWriterProofRun{}, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	intent.Export = prepared.Export
	request := cordon.CodexWriteRequest{
		Class: cordonedCodexWriterProof.proof.Class, RunID: prepared.RunID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, BaseSHA: task.Base.BaseSHA,
		Prompt: prepared.Prompt, Instructions: prepared.Instructions, Args: prepared.Args,
		Credential: snapshot, RequireProof: p.RequireProof, Seeder: workspaceSeeder{workspace: task.Seed},
	}
	return cordonWriterProofRun{
		intent: intent,
		launch: func(ctx context.Context) (cordon.LaunchResult, error) { return p.CodexWriter.CodexWrite(ctx, request) },
		judge: func(exported cordon.ExportResult) (domain.LaunchCapabilitySet, error) {
			return codex.JudgeCordonWriterConformance(exported, task, intent.InvocationID)
		},
	}, nil
}

func (p *CordonAdapterProof) prepareAntigravityWriter(ctx context.Context, agent engine.RoleAgent) (cordonWriterProofRun, error) {
	signIn := antigravitySignIn{
		enrollment: agent.Enrollment.ID, identity: agent.Identity.ID,
		host: domain.DaemonHostID, generation: agent.Generation.Ordinal,
	}
	if err := p.Store.Read(ctx, func(tx *store.ReadTx) error {
		for _, kind := range []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch, domain.AntigravityCallWriter} {
			if _, err := signIn.approvedHome(ctx, tx, kind); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return cordonWriterProofRun{}, err
	}
	adapter, err := cordonedAntigravityWriterProof.proof.adapter()
	if err != nil {
		return cordonWriterProofRun{}, err
	}
	model, effort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	intent, task, err := p.seedDaemonProof(ctx, domain.StageNameImplementation, domain.AgentVendorAntigravity,
		func(ctx context.Context, seed string) (claude.ConformanceTask, error) {
			return antigravity.NewWriterConformanceTask(ctx, seed, p.Base)
		})
	if err != nil {
		return cordonWriterProofRun{}, err
	}
	intent.Enrollment = agent.Enrollment.ID
	prepared, err := antigravity.CordonWriterConformanceLaunch(antigravity.WriterConformanceInput{
		Task: task, InvocationID: intent.InvocationID, WorkflowRunID: cordonAdapterProofRunID,
		Adapter: adapter.Digest, Host: domain.DaemonHostID, Model: model, Effort: effort,
	})
	if err != nil {
		return cordonWriterProofRun{}, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	intent.Export = prepared.Export
	request := cordon.AntigravityWriterRequest{
		Launch: prepared.Writer, Prompt: prepared.Prompt, RequireProof: p.RequireProof,
		Seeder: workspaceSeeder{workspace: task.Seed},
	}
	return cordonWriterProofRun{
		intent: intent,
		launch: func(ctx context.Context) (cordon.LaunchResult, error) {
			return p.launchAntigravityWriter(ctx, signIn, request)
		},
		judge: func(exported cordon.ExportResult) (domain.LaunchCapabilitySet, error) {
			if err := cordon.CheckExportedWriter(request.Launch.RunID, &request.Launch, exported.Writer); err != nil {
				return nil, err
			}
			return antigravity.JudgeCordonWriterConformance(
				exported, task, intent.InvocationID, p.AntigravityWriterContained)
		},
	}, nil
}

func (p *CordonAdapterProof) launchAntigravityWriter(
	ctx context.Context, signIn antigravitySignIn, request cordon.AntigravityWriterRequest,
) (cordon.LaunchResult, error) {
	homes := p.Antigravity.homes
	hold, err := homes.acquire(
		ctx, signIn, domain.AntigravityCallWriter, domain.InvocationID(request.Launch.RunID), antigravityUntilReleased)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	request.Home = hold.home
	result, err := p.AntigravityWriter.AntigravityWriter(ctx, request)
	evidence := result.Writer
	if err != nil {
		evidence = cordon.UnprovenWriterEvidence(&request.Launch, err)
	}
	signedOut := cordon.WriterSignedOut(&request.Launch, evidence)
	if err != nil && !signedOut {
		return result, err
	}
	return result, homes.confirm(context.WithoutCancel(ctx), hold, signedOut)
}

func (p *CordonAdapterProof) daemonHost() (CordonProofHost, bool) {
	at := slices.IndexFunc(p.Hosts, func(host CordonProofHost) bool { return host.ID == domain.DaemonHostID })
	if at < 0 {
		return CordonProofHost{}, false
	}
	return p.Hosts[at], true
}

type cordonReviewProofRun struct {
	intent cordonAdapterProofIntent
	launch func(context.Context) (cordon.LaunchResult, error)
	judge  func([]byte) (domain.LaunchCapabilitySet, error)
}

func (p *CordonAdapterProof) observeReview(
	ctx context.Context, launch cordonedLaunchProof, agent engine.RoleAgent,
	prepare func(context.Context, engine.RoleAgent) (cordonReviewProofRun, error),
) (domain.LaunchCapabilitySet, error) {
	host, ok := p.daemonHost()
	if !ok {
		return nil, &cordonProofRetryError{errNoCordonProofHost}
	}
	if p.unreleased[host.ID] {
		return nil, &cordonProofRetryError{errCordonProofRunUnreleased}
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeoutCause(ctx, adapterProofBudget, errAdapterProofBudget)
	defer cancel()
	run, err := prepare(runCtx, agent)
	var unlaunched *cordonProofRetryError
	if errors.As(err, &unlaunched) {
		return nil, err
	}
	if err != nil {
		return nil, adapterProofBudgetError(runCtx, started, err)
	}
	beforeDigest := host.configurationDigest()
	intent := run.intent
	if err := p.writeIntent(intent); err != nil {
		return nil, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	result, launchErr := run.launch(runCtx)
	if launchErr != nil {
		checkCtx, cancelCheck := context.WithTimeout(context.WithoutCancel(ctx), cordonAdapterReleaseBudget)
		defer cancelCheck()
		began, startedErr := p.Reviewer.Started(checkCtx, intent.Export.RunID)
		switch {
		case startedErr != nil:
			p.unreleased[host.ID] = true
			intent.Recorded = true
			return nil, &cordonProofRetryError{errors.Join(launchErr, startedErr, p.writeIntent(intent))}
		case !began:
			if err := p.forget(ctx, intent); err != nil {
				return nil, &adapterRecoveryPending{errors.Join(launchErr, err)}
			}
			return nil, &cordonProofRetryError{launchErr}
		}
	}
	p.recordObservation(launch.key(), host.ID, beforeDigest, host.configurationDigest())
	var (
		observed domain.LaunchCapabilitySet
		runErr   error
	)
	switch {
	case launchErr != nil:
		runErr = fmt.Errorf("launch the cordoned review proof: %w", launchErr)
	case result.EndedBy != cordon.EndedByExited || result.ExitCode != 0:
		runErr = fmt.Errorf("the cordoned review proof's run ended %q with exit code %d", result.EndedBy, result.ExitCode)
	default:
		var events []byte
		if events, runErr = readReviewTranscript(result.TranscriptPath); runErr == nil {
			observed, runErr = run.judge(events)
		}
	}
	if err := p.retire(ctx, host, intent); err != nil {
		return nil, &adapterRecoveryPending{errors.Join(runErr, err)}
	}
	if runErr != nil {
		runErr = adapterProofBudgetError(runCtx, started, runErr)
	}
	return observed, runErr
}

func (p *CordonAdapterProof) seedDaemonProof(
	ctx context.Context, launch domain.StageName, vendor domain.AgentVendor,
	newTask func(ctx context.Context, seed string) (claude.ConformanceTask, error),
) (_ cordonAdapterProofIntent, _ claude.ConformanceTask, err error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return cordonAdapterProofIntent{}, claude.ConformanceTask{}, err
	}
	id := domain.InvocationID(cordonAdapterProofPrefix + hex.EncodeToString(nonce[:]))
	if err := os.MkdirAll(p.SeedRoot, 0o700); err != nil {
		return cordonAdapterProofIntent{}, claude.ConformanceTask{}, err
	}
	seed, err := os.MkdirTemp(filepath.Clean(p.SeedRoot), cordonAdapterSeedPrefix)
	if err != nil {
		return cordonAdapterProofIntent{}, claude.ConformanceTask{}, err
	}
	task, err := newTask(ctx, seed)
	if err != nil {
		return cordonAdapterProofIntent{}, claude.ConformanceTask{}, errors.Join(err, os.RemoveAll(seed))
	}
	return cordonAdapterProofIntent{
		Version: 1, InvocationID: id, Host: domain.DaemonHostID, Seed: seed,
		Launch: launch, Vendor: vendor, Export: cordon.ExportRequest{RunID: claude.RunIDFor(id)},
	}, task, nil
}

func (p *CordonAdapterProof) prepareReview(ctx context.Context, agent engine.RoleAgent) (cordonReviewProofRun, error) {
	token, err := p.ReadToken(ctx, agent.Enrollment.ID, agent.Generation.Ordinal)
	if err != nil {
		return cordonReviewProofRun{}, fmt.Errorf("read the setup token of enrollment %s generation %d: %w",
			agent.Enrollment.ID, agent.Generation.Ordinal, err)
	}
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	intent, task, err := p.seedDaemonProof(ctx, domain.StageNameReview, "", func(ctx context.Context, seed string) (claude.ConformanceTask, error) {
		return claude.NewConformanceTask(ctx, seed, p.Base)
	})
	if err != nil {
		return cordonReviewProofRun{}, err
	}
	launch, err := claude.CordonReviewConformanceLaunch(task, model, nativeEffort)
	if err != nil {
		return cordonReviewProofRun{}, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	request := cordon.ReviewRequest{
		Class: cordonedReviewProof.Class, RunID: intent.Export.RunID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: launch.Prompt, Instructions: launch.Instructions, Args: launch.Args,
		Token: token, RequireProof: p.RequireProof,
		Checkout: workspaceSeeder{workspace: task.Seed},
	}
	return cordonReviewProofRun{
		intent: intent,
		launch: func(ctx context.Context) (cordon.LaunchResult, error) { return p.Reviewer.Review(ctx, request) },
		judge: func(events []byte) (domain.LaunchCapabilitySet, error) {
			return claude.JudgeCordonReviewConformance(events, task)
		},
	}, nil
}

func (p *CordonAdapterProof) prepareCodexReview(ctx context.Context, agent engine.RoleAgent) (cordonReviewProofRun, error) {
	snapshot, err := p.CodexAccess(ctx, agent.Identity.ID, credential.CodexAdmissionGeneration{
		EnrollmentID: agent.Enrollment.ID, Generation: agent.Generation.Ordinal,
	})
	if err != nil {
		err = fmt.Errorf("identity %s's access-only snapshot: %w", agent.Identity.ID, err)
		if !errors.Is(err, credential.ErrCodexAuthNeedsReenrollment) && credential.ClassifyCodexLaunchFailure(err) == domain.ReviewFailureTransient {
			return cordonReviewProofRun{}, &cordonProofRetryError{err}
		}
		return cordonReviewProofRun{}, err
	}
	model, nativeEffort := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	intent, task, err := p.seedDaemonProof(ctx, domain.StageNameReview, domain.AgentVendorCodex,
		func(ctx context.Context, seed string) (claude.ConformanceTask, error) {
			return codex.NewReviewConformanceTask(ctx, seed, p.Base)
		})
	if err != nil {
		return cordonReviewProofRun{}, err
	}
	paths := p.Reviewer.CodexReviewPaths(intent.Export.RunID)
	launch, err := codex.CordonReviewConformanceLaunch(task, model, nativeEffort, paths.Checkout, paths.Schema)
	if err != nil {
		return cordonReviewProofRun{}, errors.Join(err, os.RemoveAll(intent.Seed))
	}
	request := cordon.CodexReviewRequest{
		Class: cordonedCodexReviewProof.proof.Class, RunID: intent.Export.RunID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: launch.Prompt, Instructions: launch.Instructions, Args: launch.Args,
		Credential: snapshot, RequireProof: p.RequireProof,
		Checkout: workspaceSeeder{workspace: task.Seed},
	}
	return cordonReviewProofRun{
		intent: intent,
		launch: func(ctx context.Context) (cordon.LaunchResult, error) { return p.Reviewer.CodexReview(ctx, request) },
		judge: func(events []byte) (domain.LaunchCapabilitySet, error) {
			return codex.JudgeCordonReviewConformance(events, task)
		},
	}, nil
}

func (p *CordonAdapterProof) prepareAntigravityReview(
	ctx context.Context, agent engine.RoleAgent,
) (cordonReviewProofRun, error) {
	signIn := antigravitySignIn{
		enrollment: agent.Enrollment.ID, identity: agent.Identity.ID,
		host: domain.DaemonHostID, generation: agent.Generation.Ordinal,
	}
	if err := p.Store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := signIn.approvedHome(ctx, tx, domain.AntigravityCallProofLaunch)
		return err
	}); err != nil {
		return cordonReviewProofRun{}, err
	}
	model, _ := agent.Selection.LaunchValues(agent.Adapter.ClientKind)
	var task antigravity.ReviewConformanceTask
	intent, _, err := p.seedDaemonProof(ctx, domain.StageNameReview, domain.AgentVendorAntigravity,
		func(ctx context.Context, seed string) (claude.ConformanceTask, error) {
			var err error
			task, err = antigravity.NewReviewConformanceTask(ctx, seed, p.Base)
			return task.ConformanceTask, err
		})
	if err != nil {
		return cordonReviewProofRun{}, err
	}
	runID := intent.Export.RunID
	intent.Enrollment = agent.Enrollment.ID
	markers := p.Reviewer.AntigravityReviewMarkerPaths(runID)
	request := cordon.AntigravityReviewRequest{
		Class: cordonedAntigravityReviewProof.proof.Class, RunID: runID,
		Repository: task.Base.Repo, BaseRef: task.Base.BaseRef, HeadSHA: task.Base.BaseSHA,
		Prompt: antigravity.ReviewConformancePrompt(markers), Instructions: task.InstructionBody(), Model: model,
		RequireProof: p.RequireProof, Checkout: workspaceSeeder{workspace: task.Seed}, DeniedMarker: task.Marker,
	}
	return cordonReviewProofRun{
		intent: intent,
		launch: func(ctx context.Context) (cordon.LaunchResult, error) {
			return p.launchAntigravityReview(ctx, signIn, request)
		},
		judge: func(events []byte) (domain.LaunchCapabilitySet, error) {
			return antigravity.JudgeCordonReviewConformance(events, task, markers)
		},
	}, nil
}

func (p *CordonAdapterProof) launchAntigravityReview(
	ctx context.Context, signIn antigravitySignIn, request cordon.AntigravityReviewRequest,
) (cordon.LaunchResult, error) {
	homes := p.Antigravity.homes
	hold, err := homes.acquire(
		ctx, signIn, domain.AntigravityCallProofLaunch, domain.InvocationID(request.RunID), antigravityUntilReleased)
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	request.Home = hold.home
	result, err := p.Reviewer.AntigravityReview(ctx, request)
	if err != nil && !errors.Is(err, cordon.ErrAntigravitySignedOut) {
		return result, err
	}
	signedOut := err != nil
	if !signedOut {
		if signedOut, err = cordon.AntigravitySignedOut(result); err != nil {
			return result, err
		}
	}
	return result, homes.confirm(context.WithoutCancel(ctx), hold, signedOut)
}

func releaseCordonReviewProofRun(ctx context.Context, reviewer cordonReviewer, runID string) error {
	if reviewer == nil {
		return errors.New("this daemon has no cordon to release a review proof's run on")
	}
	if err := reviewer.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err := reviewer.Started(ctx, runID)
	if err != nil || !left {
		return err
	}
	if err := reviewer.RequestCancellation(ctx, runID); err != nil &&
		!errors.Is(err, cordon.ErrNoRun) && !errors.Is(err, cordon.ErrRunEnded) {
		return err
	}
	if _, err := reviewer.RecoverReview(ctx, runID); err != nil {
		return err
	}
	if err := reviewer.ReleaseFinished(ctx, []string{runID}); err != nil {
		return err
	}
	left, err = reviewer.Started(ctx, runID)
	if err == nil && left {
		err = fmt.Errorf("the cordoned review proof's run %s is still on the daemon's host after its release", runID)
	}
	return err
}
