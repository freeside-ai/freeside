package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	deputyOwnerNote           = "freesided deputy"
	deputyPreflightFailedCode = "deputy_preflight_failed"
	deputyReleaseTimeout      = 2 * time.Minute
)

const (
	prelaunchRecordName      = "prelaunch.json"
	prelaunchRecordVersion   = "freeside-prelaunch-v1"
	prelaunchOwnerNote       = "freesided prelaunch"
	prelaunchAcquisitionName = "prelaunch-rig-acquisition.json"
	prelaunchSubmissionID    = "prelaunch"
	prelaunchFirstStart      = "run `freesided auth prepare -db <root>/daemon/freeside.db -create -settings <root>/daemon/settings.json -out <root>/daemon` " +
		"to adopt the agent tree, then review and commit the patch it emits and set agent_tree.commit to that commit; see docs/production-walkthrough.md, The First Start"
)

var (
	errPrelaunchUsage  = errors.New("usage")
	errPrelaunchFailed = errors.New("a prelaunch check failed")
)

func runPrelaunchMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runPrelaunchCommand(ctx, args, os.Stdout, os.Stderr, productionPrelaunchHost()); err != nil {
		fmt.Fprintln(os.Stderr, "freesided prelaunch:", err)
		if errors.Is(err, errPrelaunchUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

type prelaunchGroup string

const (
	prelaunchGroupSettings    prelaunchGroup = "settings"
	prelaunchGroupImages      prelaunchGroup = "images"
	prelaunchGroupInputs      prelaunchGroup = "inputs"
	prelaunchGroupAgentTree   prelaunchGroup = "agent_tree"
	prelaunchGroupState       prelaunchGroup = "state"
	prelaunchGroupRig         prelaunchGroup = "rig"
	prelaunchGroupComposition prelaunchGroup = "composition"
	prelaunchGroupLive        prelaunchGroup = "live"
	prelaunchGroupWindow      prelaunchGroup = "window"
)

var AllPrelaunchGroups = []prelaunchGroup{
	prelaunchGroupSettings, prelaunchGroupImages, prelaunchGroupAgentTree, prelaunchGroupInputs, prelaunchGroupState,
	prelaunchGroupWindow, prelaunchGroupRig, prelaunchGroupComposition, prelaunchGroupLive,
}

func (g prelaunchGroup) valid() bool {
	switch g {
	case prelaunchGroupSettings, prelaunchGroupImages, prelaunchGroupInputs, prelaunchGroupAgentTree, prelaunchGroupState,
		prelaunchGroupWindow, prelaunchGroupRig, prelaunchGroupComposition, prelaunchGroupLive:
		return true
	default:
		return false
	}
}

type prelaunchPrerequisite string

const (
	prelaunchNeedsAgentTree    prelaunchPrerequisite = "agent_tree"
	prelaunchNeedsTrustProfile prelaunchPrerequisite = "trust_profile"
	prelaunchNeedsNoImage      prelaunchPrerequisite = "no_image_project"
)

var AllPrelaunchPrerequisites = []prelaunchPrerequisite{
	prelaunchNeedsAgentTree, prelaunchNeedsTrustProfile, prelaunchNeedsNoImage,
}

func (p prelaunchPrerequisite) valid() bool {
	switch p {
	case prelaunchNeedsAgentTree, prelaunchNeedsTrustProfile, prelaunchNeedsNoImage:
		return true
	default:
		return false
	}
}

type prelaunchRecord struct {
	Version        string                `json:"version"`
	SettingsDigest *domain.Digest        `json:"settings_digest"`
	DaemonBuild    string                `json:"daemon_build"`
	CheckedAt      time.Time             `json:"checked_at"`
	Until          *time.Time            `json:"until,omitempty"`
	Passed         bool                  `json:"passed"`
	ManifestDigest *domain.Digest        `json:"manifest_digest"`
	FirstMissing   *prelaunchMissing     `json:"first_missing"`
	Checks         []prelaunchCheck      `json:"checks"`
	HealthItems    []prelaunchHealthItem `json:"health_items"`
	LineupProbe    *lineupProbeRecord    `json:"lineup_probe"`
	Issue          *prelaunchIssue       `json:"issue"`
	RoutingPolicy  *domain.RoutingPolicy `json:"routing_policy"`
}

type prelaunchIssue struct {
	URL      string `json:"url"`
	Readable bool   `json:"readable"`
	State    string `json:"state"`
}

type prelaunchCheck struct {
	Group    prelaunchGroup    `json:"group"`
	Name     string            `json:"name"`
	Status   compositionStatus `json:"status"`
	Evidence string            `json:"evidence"`
	Fix      string            `json:"fix,omitempty"`
}

type prelaunchMissing struct {
	Prerequisite prelaunchPrerequisite `json:"prerequisite"`
	Evidence     string                `json:"evidence"`
	Fix          string                `json:"fix"`
}

type prelaunchHealthItem struct {
	ID                  domain.ItemID   `json:"id"`
	RequestedDecision   []domain.Action `json:"requested_decision"`
	OperatorStop        bool            `json:"operator_stop"`
	ClosesOnDeputyStart bool            `json:"closes_on_deputy_start"`
}

func closesOnDeputyStart(item systemHealthItem) bool {
	if daemoncompose.IsWriterRoleItem(item.ID) || daemoncompose.IsExecutionConfigurationItem(item.ID) {
		return true
	}
	return item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == deputyPreflightFailedCode
}

func (r *prelaunchRecord) add(group prelaunchGroup, name string, status compositionStatus, evidence, fix string) {
	r.Checks = append(r.Checks, prelaunchCheck{Group: group, Name: name, Status: status, Evidence: evidence, Fix: fix})
}

func (r *prelaunchRecord) pass(group prelaunchGroup, name, evidence string) {
	r.add(group, name, compositionPassed, evidence, "")
}

func (r *prelaunchRecord) fail(group prelaunchGroup, name, evidence, fix string) {
	r.add(group, name, compositionFailed, evidence, fix)
}

func (r *prelaunchRecord) skip(group prelaunchGroup, name, why string) {
	r.add(group, name, compositionNotRun, why, "")
}

func (r *prelaunchRecord) status(name string) compositionStatus {
	for _, check := range r.Checks {
		if check.Name == name && check.Group != prelaunchGroupComposition {
			return check.Status
		}
	}
	return ""
}

type prelaunchHost struct {
	authorityLock   func(stateDir string) (*publish.AuthorityWriterLock, error)
	rig             rigHost
	preflight       preflightEnvironment
	leaseRoot       string
	now             func() time.Time
	build           string
	preLease        func(loadedDeputySettings, deputyPaths) (deputyHomes, error)
	prodAuthority   func(ctx context.Context, homes deputyHomes, settings loadedDeputySettings, tokenFile, leaseRoot string) error
	prober          func(settings *loadedDeputySettings, stateRoot, tokenFile string) (lineupProber, error)
	inspectImage    func(ctx context.Context, ref string) error
	readIssue       func(ctx context.Context, cfg preflightConfig, now time.Time, number int) (prelaunchIssueObservation, error)
	inspectExecutor func(macverify.InstallSpec) ([]macverify.Finding, error)
}

type prelaunchIssueObservation struct {
	Status      int
	State       string
	PullRequest bool
}

func productionPrelaunchHost() prelaunchHost {
	return prelaunchHost{
		authorityLock: acquireAppAuthority,
		rig:           newProductionRigHost(),
		preflight:     newProductionPreflightEnvironment(),
		now:           func() time.Time { return time.Now().UTC() },
		build:         buildVersion(),
		preLease: func(settings loadedDeputySettings, paths deputyPaths) (deputyHomes, error) {
			return deputyPreLeaseChecks(settings, paths, readTailscaleIPs)
		},
		prodAuthority: func(
			ctx context.Context, homes deputyHomes, settings loadedDeputySettings, tokenFile, leaseRoot string,
		) error {
			return checkProdAppAuthority(ctx, deputyEnvironment, homes.home, homes.account, tokenFile, leaseRoot,
				settings.Prod.InstalledDaemon)
		},
		prober: func(settings *loadedDeputySettings, stateRoot, tokenFile string) (lineupProber, error) {
			return newProductionLineupProber(settings, stateRoot, tokenFile, deputyContainerBin)
		},
		inspectImage: func(ctx context.Context, ref string) error {
			return daemoncompose.CheckImageInStore(ctx, deputyContainerBin, ref)
		},
		readIssue:       readPrelaunchIssue,
		inspectExecutor: inspectPrelaunchExecutor,
	}
}

type prelaunchConfig struct {
	Root, TaskPath, PolicyPath, PublicationPath, WorkUnitPath string
	TaskLines                                                 taskLineFlag
	NoLive                                                    bool
	Until                                                     *time.Time
}

func parsePrelaunchConfig(args []string, stderr io.Writer) (prelaunchConfig, error) {
	flags := flag.NewFlagSet("freesided prelaunch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg prelaunchConfig
	flags.StringVar(&cfg.Root, "root", "", "standing deputy root; settings are read from <root>/daemon/settings.json (required)")
	flags.StringVar(&cfg.TaskPath, "task", "", "the task file the run will submit (required)")
	flags.StringVar(&cfg.PolicyPath, "policy", "", "the resolved policy file the run will submit (required)")
	flags.StringVar(&cfg.PublicationPath, "publication", "", "the publication file the run will submit (required)")
	flags.StringVar(&cfg.WorkUnitPath, "work-unit", "", "the work-unit declaration the run will submit")
	flags.Var(&cfg.TaskLines, "task-line", "a task line the run will submit, as role=enrollment/model/effort (repeatable)")
	flags.BoolVar(&cfg.NoLive, "no-live", false, "skip the live checks: the target-issue read and the lineup probe")
	flags.Func("until", "the end of the unattended window, as an RFC 3339 time; adds the window checks", func(text string) error {
		until, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return err
		}
		until = until.UTC()
		cfg.Until = &until
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return prelaunchConfig{}, fmt.Errorf("%w: %w", errPrelaunchUsage, err)
	}
	switch {
	case flags.NArg() != 0:
		return prelaunchConfig{}, fmt.Errorf("%w: unexpected arguments: %v", errPrelaunchUsage, flags.Args())
	case cfg.Root == "" || !filepath.IsAbs(cfg.Root):
		return prelaunchConfig{}, fmt.Errorf("%w: -root must name an absolute directory", errPrelaunchUsage)
	case cfg.TaskPath == "" || cfg.PolicyPath == "" || cfg.PublicationPath == "":
		return prelaunchConfig{}, fmt.Errorf("%w: -task, -policy, and -publication are required", errPrelaunchUsage)
	}
	return cfg, nil
}

func runPrelaunchCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, host prelaunchHost,
) error {
	cfg, err := parsePrelaunchConfig(args, stderr)
	if err != nil {
		return err
	}
	if cfg.Until != nil && !cfg.Until.After(host.now()) {
		return fmt.Errorf("%w: -until %s is not after the check's clock", errPrelaunchUsage, cfg.Until.Format(time.RFC3339))
	}
	stateRoot, err := filepath.EvalSymlinks(filepath.Join(cfg.Root, "daemon"))
	if err != nil {
		return fmt.Errorf("%w: resolve state root: %w", errPrelaunchUsage, err)
	}
	paths := newDeputyPaths(stateRoot)
	record := evaluatePrelaunch(ctx, cfg, paths, host)
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if err := atomicfile.WriteFile(filepath.Join(stateRoot, prelaunchRecordName), body, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", prelaunchRecordName, err)
	}
	if _, err := stdout.Write(body); err != nil {
		return err
	}
	if record.Passed {
		return nil
	}
	for _, check := range record.Checks {
		if check.Status == compositionFailed {
			_, _ = fmt.Fprintf(stderr, "%s %s: %s; fix: %s\n", check.Group, check.Name, check.Evidence, check.Fix)
		}
	}
	if missing := record.FirstMissing; missing != nil {
		_, _ = fmt.Fprintf(stderr, "first missing: %s: %s; fix: %s\n", missing.Prerequisite, missing.Evidence, missing.Fix)
	}
	return fmt.Errorf("%w; see %s", errPrelaunchFailed, filepath.Join(stateRoot, prelaunchRecordName))
}

type prelaunchInputs struct {
	identity    compositionIdentity
	policy      domain.ResolvedPolicy
	source      domain.ArtifactID
	sourceIssue string
}

type prelaunchState struct {
	present       bool
	read          bool
	trustRead     bool
	trustProfile  bool
	projectRead   bool
	projectImage  domain.ImageRef
	recipeUnbound bool
}

func evaluatePrelaunch(ctx context.Context, cfg prelaunchConfig, paths deputyPaths, host prelaunchHost) prelaunchRecord {
	now := host.now()
	record := prelaunchRecord{
		Version: prelaunchRecordVersion, DaemonBuild: host.build, CheckedAt: now, Until: cfg.Until,
		Checks: []prelaunchCheck{}, HealthItems: []prelaunchHealthItem{},
	}
	var window *prelaunchWindow
	if cfg.Until != nil {
		window = &prelaunchWindow{now: now, until: *cfg.Until, inspectExecutor: host.inspectExecutor}
	}
	settings, err := loadDeputySettings(paths.Settings)
	if err != nil {
		record.fail(prelaunchGroupSettings, "settings", err.Error(), "correct "+paths.Settings)
		for _, image := range prelaunchImages(loadedDeputySettings{}) {
			record.skip(prelaunchGroupImages, image.check, "the settings must load first")
		}
		record.skip(prelaunchGroupAgentTree, "agent_tree", "the settings must load first")
		for _, name := range []string{"submission", "task_lines", "duplicate_source"} {
			record.skip(prelaunchGroupInputs, name, "the settings must load first")
		}
		for _, name := range []string{"state_database", "system_health", "routing_policy", "identities"} {
			record.skip(prelaunchGroupState, name, "the settings must load first")
		}
		skipWindow(&record, window, "the settings must load first")
		skipLeaseBound(&record, "the settings must load first", cfg.NoLive)
		return record
	}
	digest := settings.Digest
	record.SettingsDigest = &digest
	homes, preLeaseErr := host.preLease(settings, paths)
	if preLeaseErr != nil {
		record.fail(prelaunchGroupSettings, "settings", preLeaseErr.Error(), "correct "+paths.Settings+
			" or the files and paths it names")
	} else {
		record.pass(prelaunchGroupSettings, "settings", "settings "+string(settings.Digest)+
			" pass the deputy's checks before its lease")
	}
	checkPrelaunchImages(ctx, &record, settings, host)

	tree, treeMissing, treeErr := checkPrelaunchAgentTree(ctx, &record, settings, paths)
	inputs := checkPrelaunchInputs(ctx, &record, cfg, settings)
	state := checkPrelaunchState(ctx, &record, settings, paths, inputs, prelaunchTaskLines{cfg.TaskLines, tree, treeErr}, window)

	var manifest *compositionManifest
	if preLeaseErr != nil {
		skipLeaseBound(&record, "the settings must pass the deputy's checks first", cfg.NoLive)
	} else {
		manifest = runPrelaunchUnderLease(ctx, &record, cfg, settings, paths, homes, inputs, state, host, now)
	}
	record.FirstMissing = firstPrelaunchMissing(record, treeMissing, settings, paths, state, manifest)
	record.Passed = record.FirstMissing == nil && !slices.ContainsFunc(record.Checks, func(c prelaunchCheck) bool {
		return c.Status == compositionFailed
	})
	return record
}

type prelaunchImage struct{ check, key, ref string }

func prelaunchImages(settings loadedDeputySettings) []prelaunchImage {
	return []prelaunchImage{
		{"exporter_image", "images.exporter", settings.Images.Exporter},
		{"implementer_image", "images.agent", settings.Images.Agent},
		{"reviewer_image", "images.review", settings.Images.Review},
	}
}

func checkPrelaunchImages(ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, host prelaunchHost) {
	for _, image := range prelaunchImages(settings) {
		if err := host.inspectImage(ctx, image.ref); err != nil {
			evidence, fix := daemoncompose.ImageStoreFailure(image.ref, err)
			record.fail(prelaunchGroupImages, image.check, image.key+" "+evidence+": "+err.Error(), fix)
			continue
		}
		record.pass(prelaunchGroupImages, image.check, image.key+" "+image.ref+" is in the local container store")
	}
}

func skipLeaseBound(record *prelaunchRecord, why string, noLive bool) {
	record.skip(prelaunchGroupRig, "app_authority_lock", why)
	skipUnderAuthorityLock(record, why, noLive)
}

func skipUnderAuthorityLock(record *prelaunchRecord, why string, noLive bool) {
	record.skip(prelaunchGroupRig, "rig_lease", why)
	skipUnderLease(record, why, noLive)
}

func skipUnderLease(record *prelaunchRecord, why string, noLive bool) {
	record.skip(prelaunchGroupRig, "installed_daemon", why)
	record.skip(prelaunchGroupComposition, "composition", why)
	record.skip(prelaunchGroupInputs, "launch_binding", why)
	if noLive {
		why = "-no-live"
	}
	record.skip(prelaunchGroupLive, "target_issue", why)
	record.skip(prelaunchGroupLive, "lineup_probe", why)
}

func checkPrelaunchInputs(
	ctx context.Context, record *prelaunchRecord, cfg prelaunchConfig, settings loadedDeputySettings,
) *prelaunchInputs {
	fix := "correct the task, policy, publication, or work-unit file before submission"
	if _, err := domain.CanonicalTaskLineChoices(cfg.TaskLines); err != nil {
		record.fail(prelaunchGroupInputs, "submission", "--task-line: "+err.Error(), "name each role once, as role=enrollment/model/effort")
		return nil
	}
	identity, err := inspectCompositionIdentity(ctx, preflightConfig{
		SubmissionID: prelaunchSubmissionID,
		TaskPath:     cfg.TaskPath, PolicyPath: cfg.PolicyPath,
		PublicationPath: cfg.PublicationPath, WorkUnitPath: cfg.WorkUnitPath,
		ProjectID: settings.Repository.Project, AllowedPaths: settings.Repository.AllowedPaths,
	})
	var policy domain.ResolvedPolicy
	if err == nil {
		policy, err = checkSubmittedPolicy(cfg.PolicyPath, identity.ImplementationRunID)
	}
	var source domain.Artifact
	var sourceIssue string
	if err == nil {
		source, sourceIssue, err = prelaunchSourceArtifact(cfg.TaskPath, identity.SourceDigest)
	}
	if err != nil {
		record.fail(prelaunchGroupInputs, "submission", err.Error(), fix)
		return nil
	}
	record.pass(prelaunchGroupInputs, "submission", "the inputs pass submit's checks for a new submission to project "+
		string(settings.Repository.Project))
	return &prelaunchInputs{identity: identity, policy: policy, source: source.ID, sourceIssue: sourceIssue}
}

func prelaunchSourceArtifact(taskPath string, digest domain.Digest) (domain.Artifact, string, error) {
	task, err := readSubmissionFile(taskPath)
	if err != nil {
		return domain.Artifact{}, "", err
	}
	if task.digest != digest {
		return domain.Artifact{}, "", errors.New("the task file changed while it was checked")
	}
	artifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, task.digest, domain.EvidenceMediaTextMarkdown, int64(len(task.body)))
	return artifact, engine.TaskSourceIssue(task.body), err
}

func checkSubmittedPolicy(policyPath string, runID domain.RunID) (domain.ResolvedPolicy, error) {
	policyFile, err := readSubmissionFile(policyPath)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policyFile.body, &keys); err != nil {
		return domain.ResolvedPolicy{}, err
	}
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	policy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if _, err := runnerio.ResolveLaunchSizes(policy.Keys, runnerio.LaunchBound{}); err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if _, err := specify.ParsePolicy(policy); err != nil {
		return domain.ResolvedPolicy{}, fmt.Errorf("validate specification policy: %w", err)
	}
	return policy, nil
}

func checkPrelaunchAgentTree(
	ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, paths deputyPaths,
) (agenttree.Tree, bool, error) {
	checkout, commit := settings.AgentTree.Checkout, settings.AgentTree.Commit
	failed := func(err error, evidence string) (agenttree.Tree, bool, error) {
		record.fail(prelaunchGroupAgentTree, "agent_tree", evidence, prelaunchFirstStart)
		return agenttree.Tree{}, true, err
	}
	unreadable := func(err error, evidence string) (agenttree.Tree, bool, error) {
		record.fail(prelaunchGroupAgentTree, "agent_tree", evidence,
			"make agent_tree.checkout and "+paths.StateRoot+" readable, then rerun prelaunch")
		return agenttree.Tree{}, false, err
	}
	scratch, err := os.MkdirTemp("", "freesided-prelaunch-tree-")
	if err != nil {
		return unreadable(err, "could not create a scratch directory: "+err.Error())
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	files, err := agenttree.ReadCommit(ctx, checkout, filepath.Join(scratch, "read"), commit)
	if err != nil {
		return failed(err, fmt.Sprintf("agent_tree.commit %s does not hold a readable agent tree in %s: %v", commit, checkout, err))
	}
	tree, err := agenttree.Parse(files)
	if err != nil {
		return failed(err, fmt.Sprintf("the agent tree at %s does not parse: %v", commit, err))
	}
	revision, err := agenttree.Revision(files)
	if err != nil {
		return failed(err, fmt.Sprintf("the agent tree at %s has no revision: %v", commit, err))
	}
	if info, err := os.Stat(paths.Patch); err == nil {
		matches, err := agentTreeMatches(ctx, paths.Patch, checkout, commit, filepath.Join(scratch, "compare"))
		switch {
		case err != nil:
			return unreadable(err, fmt.Sprintf("could not compare %s with %s: %v", paths.Patch, commit, err))
		case !matches:
			err := errors.New("agent tree differs from the emitted patch")
			return failed(err, fmt.Sprintf("the agent tree at %s is not the tree in %s, which auth prepare wrote at %s; "+
				"if the settings changed since, the next auth prepare emits a new one", commit, paths.Patch,
				info.ModTime().UTC().Format(time.RFC3339)))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return unreadable(err, "could not read "+paths.Patch+": "+err.Error())
	}
	record.pass(prelaunchGroupAgentTree, "agent_tree", fmt.Sprintf("agent_tree.commit %s holds lineup revision %s with %d lineup lines",
		commit, revision, len(tree.Lineup)))
	return tree, false, nil
}

type prelaunchTaskLines struct {
	lines   []domain.TaskLineChoice
	tree    agenttree.Tree
	treeErr error
}

func checkPrelaunchTaskLines(ctx context.Context, record *prelaunchRecord, st *store.Store, in prelaunchTaskLines) {
	const name = "task_lines"
	switch {
	case len(in.lines) == 0:
		record.pass(prelaunchGroupInputs, name, "no task lines")
		return
	case in.treeErr != nil:
		record.skip(prelaunchGroupInputs, name, "the agent tree must be readable first")
		return
	}
	adopted := map[string]bool{}
	for _, line := range in.tree.Lineup {
		adopted[line.Selection.Names.Enrollment] = true
	}
	var refused []string
	for _, line := range in.lines {
		text := string(line.Role) + "=" + line.Selection.Text()
		var err error
		if st != nil {
			err = engine.CheckTaskLineSelection(ctx, st, in.tree, agentbaseline.RoleLaunch, line.Role, *line.Selection)
		}
		switch {
		case (st == nil || errors.Is(err, store.ErrNotFound)) && adopted[string(line.Selection.EnrollmentID)]:
		case st == nil || errors.Is(err, store.ErrNotFound):
			refused = append(refused, text+" (no enrollment the store holds or the lineup names)")
		case err != nil:
			refused = append(refused, text+" ("+err.Error()+")")
		}
	}
	if len(refused) != 0 {
		record.fail(prelaunchGroupInputs, name, "task lines that do not resolve: "+strings.Join(refused, ", "),
			"select an enrollment the lineup at agent_tree.commit names, and a model and effort it offers")
		return
	}
	record.pass(prelaunchGroupInputs, name, fmt.Sprintf("each of %d task lines resolves or is on an enrollment the lineup names", len(in.lines)))
}

func checkPrelaunchState(
	ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, paths deputyPaths,
	inputs *prelaunchInputs, taskLines prelaunchTaskLines, window *prelaunchWindow,
) prelaunchState {
	skipState := func(why string) {
		record.skip(prelaunchGroupState, "system_health", why)
		record.skip(prelaunchGroupState, "routing_policy", why)
		record.skip(prelaunchGroupState, "identities", why)
		if inputs == nil {
			why = "the inputs must pass first"
		}
		record.skip(prelaunchGroupInputs, "duplicate_source", why)
	}
	skipRest := func(why string) {
		if len(taskLines.lines) != 0 && taskLines.treeErr == nil {
			record.skip(prelaunchGroupInputs, "task_lines", "the database must open first")
		} else {
			checkPrelaunchTaskLines(ctx, record, nil, taskLines)
		}
		skipState(why)
		skipWindow(record, window, "the database must open first")
	}
	if _, err := os.Stat(paths.DB); errors.Is(err, fs.ErrNotExist) {
		record.skip(prelaunchGroupState, "state_database", "fresh root; freesided auth prepare -create creates the database")
		checkPrelaunchTaskLines(ctx, record, nil, taskLines)
		skipState("fresh root; no task holds the source")
		skipWindow(record, window, "fresh root; freesided auth prepare -create creates the database")
		return prelaunchState{}
	}
	state := prelaunchState{present: true}
	lock, err := daemonlock.Acquire(paths.DB)
	if err != nil {
		record.fail(prelaunchGroupState, "state_database", "a daemon holds this root, or its lock is unreadable: "+err.Error(),
			"stop the daemon on this root; prelaunch runs before the deputy starts")
		skipRest("the database must open first")
		return state
	}
	defer func() { _ = lock.Close() }()
	st, err := store.OpenReadOnly(ctx, paths.DB, store.Options{
		ApprovedRecipes: settings.storeRecipes(),
	})
	if mismatch := (*store.SchemaMismatchError)(nil); errors.As(err, &mismatch) {
		record.fail(prelaunchGroupState, "state_database", err.Error(),
			"the deputy's start on this build migrates it, one-way; to recover a lease on it first, run "+
				"`freesided rig recover -state-root "+paths.StateRoot+" -confirm`: "+olderSchemaRecovery(mismatch))
		skipRest("the database must open first")
		return state
	}
	if err != nil {
		record.fail(prelaunchGroupState, "state_database", "the database could not be opened read-only: "+err.Error(),
			"restore the database, or use a fresh root")
		skipRest("the database must open first")
		return state
	}
	defer func() { _ = st.Close() }()
	record.pass(prelaunchGroupState, "state_database", "opened read-only at this build's schema")
	state.read = true
	checkPrelaunchTaskLines(ctx, record, st, taskLines)
	checkPrelaunchHealth(ctx, record, st)
	checkPrelaunchRouting(ctx, record, st)
	checkPrelaunchIdentities(ctx, record, st, settings, &state)
	checkPrelaunchDuplicateSource(ctx, record, st, settings.Repository.Project, inputs)
	if window != nil {
		checkPrelaunchWindow(ctx, record, st, settings, taskLines, *window)
	}
	return state
}

func checkPrelaunchDuplicateSource(
	ctx context.Context, record *prelaunchRecord, st *store.Store, project domain.ProjectID, inputs *prelaunchInputs,
) {
	const name = "duplicate_source"
	if inputs == nil {
		record.skip(prelaunchGroupInputs, name, "the inputs must pass first")
		return
	}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		return refuseUnfinishedDuplicate(ctx, tx, project, inputs.source)
	})
	var duplicate duplicateSourceError
	switch {
	case errors.As(err, &duplicate) && duplicate.replaceable:
		record.fail(prelaunchGroupInputs, name, err.Error(),
			"submit with `--replace "+string(duplicate.task)+"`, which abandons that task in the same write, or submit other work")
	case errors.Is(err, errDuplicateSource):
		record.fail(prelaunchGroupInputs, name, err.Error(), "finish or abandon that task, or submit other work")
	case err != nil:
		record.fail(prelaunchGroupInputs, name, "the store read failed: "+err.Error(), "restore the database, or use a fresh root")
	default:
		record.pass(prelaunchGroupInputs, name, "no unfinished task in project "+string(project)+" holds the source")
	}
}

func checkPrelaunchHealth(ctx context.Context, record *prelaunchRecord, st *store.Store) {
	health, err := readSystemHealthFrom(ctx, st)
	if err != nil {
		record.fail(prelaunchGroupState, "system_health", "the system-health read failed: "+err.Error(),
			"run `freesided inspect health` on this root and resolve what it names")
		return
	}
	unknown := len(health.RefusedRows)
	for _, item := range health.Items {
		switch {
		case item.Admission == nil:
			unknown++
		case *item.Admission == systemHealthHolds:
			record.HealthItems = append(record.HealthItems, prelaunchHealthItem{
				ID: item.ID, RequestedDecision: item.RequestedDecision, OperatorStop: health.OperatorStop != nil,
				ClosesOnDeputyStart: closesOnDeputyStart(item),
			})
		}
	}
	fix := "resolve it in a paired client at the pairing checkpoint"
	if len(record.HealthItems) != 0 && health.OperatorStop == nil &&
		!slices.ContainsFunc(record.HealthItems, func(item prelaunchHealthItem) bool { return !item.ClosesOnDeputyStart }) {
		fix = "these items close on the next deputy start whose stored composition passes: start " +
			"`freesided deputy -root <root> -listen <host:port> -prod-daemon <path>` once on this root, then rerun prelaunch"
	}
	switch {
	case health.AdmissionError != nil:
		record.fail(prelaunchGroupState, "system_health", "admission could not be evaluated: "+health.AdmissionError.Message,
			"run `freesided inspect health` on this root")
	case len(record.HealthItems) != 0:
		ids := make([]string, 0, len(record.HealthItems))
		for _, item := range record.HealthItems {
			ids = append(ids, string(item.ID))
		}
		record.fail(prelaunchGroupState, "system_health", "open items hold unattended admission: "+strings.Join(ids, ", "), fix)
	case unknown != 0:
		record.fail(prelaunchGroupState, "system_health",
			fmt.Sprintf("%d open items or rows could not be read for admission", unknown),
			"run `freesided inspect health` on this root")
	case health.OperatorStop != nil:
		record.fail(prelaunchGroupState, "system_health", "an operator stop is in force: "+health.OperatorStop.Reason, fix)
	default:
		record.pass(prelaunchGroupState, "system_health", fmt.Sprintf(
			"no open item holds unattended admission at revision %d", health.AsOfRevision))
	}
}

func checkPrelaunchRouting(ctx context.Context, record *prelaunchRecord, st *store.Store) {
	const name = "routing_policy"
	var policy *domain.RoutingPolicy
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		policy, err = currentRoutingPolicyOrNil(ctx, tx)
		return err
	}); err != nil {
		record.fail(prelaunchGroupState, name, "the routing-policy read failed: "+err.Error(),
			"restore the database, or use a fresh root")
		return
	}
	if policy == nil {
		record.pass(prelaunchGroupState, name, "no routing policy is set; the router uses the lineup")
		return
	}
	record.RoutingPolicy = policy
	record.pass(prelaunchGroupState, name, routingPolicyEvidence(*policy))
}

func routingPolicyEvidence(policy domain.RoutingPolicy) string {
	roles := make([]string, 0, len(policy.Roles))
	for _, role := range policy.Roles {
		if role.AgentsForm() {
			roles = append(roles, string(role.Role)+"=agents "+strings.Join(role.Agents, ",")+
				" (orders nothing: the router uses the lineup)")
			continue
		}
		order := make([]string, 0, len(role.Enrollments))
		for _, id := range role.Enrollments {
			order = append(order, string(id))
		}
		roles = append(roles, string(role.Role)+"="+strings.Join(order, ","))
	}
	evidence := fmt.Sprintf("revision %d: %s", policy.Revision, strings.Join(roles, "; "))
	if policy.DrainFirstAccount != nil {
		evidence += "; drain-first account " + string(*policy.DrainFirstAccount)
	}
	return evidence
}

func checkPrelaunchIdentities(
	ctx context.Context, record *prelaunchRecord, st *store.Store, settings loadedDeputySettings, state *prelaunchState,
) {
	identities, err := deputyIdentities(settings)
	if err != nil {
		record.fail(prelaunchGroupState, "identities", err.Error(), "correct "+settings.Review.AuthSnapshot)
	}
	var differs, absent []string
	readErr := st.Read(ctx, func(tx *store.ReadTx) error {
		for _, identity := range identities {
			stored, err := tx.GetAuthIdentity(ctx, identity.ID)
			switch {
			case errors.Is(err, store.ErrNotFound):
				absent = append(absent, string(identity.ID))
			case err != nil:
				return err
			case !stored.SameFixedBindings(identity):
				differs = append(differs, string(identity.ID))
			}
		}
		profiles, err := tx.InspectLatestTrustProfiles(ctx)
		if err != nil {
			return err
		}
		state.trustRead = true
		for _, current := range profiles {
			if current.Repo == settings.Repository.Repo && current.ReconstructionError == nil &&
				current.Profile.RepositoryID == settings.Repository.RepositoryID {
				state.trustProfile = true
			}
		}
		project, err := tx.ProjectSettingsRecord(ctx, settings.Repository.Project)
		if err != nil {
			return err
		}
		binding, err := project.RecipeBinding()
		if err != nil {
			return err
		}
		image, imageSet, err := project.AgentImage()
		if err != nil {
			return err
		}
		state.projectRead, state.projectImage = true, image
		state.recipeUnbound = !imageSet && binding == nil
		return nil
	})
	switch {
	case err != nil:
	case readErr != nil:
		record.fail(prelaunchGroupState, "identities", "the store read failed: "+readErr.Error(),
			"restore the database, or use a fresh root")
	case len(differs) != 0:
		record.fail(prelaunchGroupState, "identities", "recorded identities differ from the settings: "+strings.Join(differs, ", "),
			"set the settings' agent_tree identities back to what this root recorded, or use a fresh root")
	case len(absent) != 0:
		record.skip(prelaunchGroupState, "identities", "not yet recorded: "+strings.Join(absent, ", ")+
			"; freesided auth prepare records them")
	default:
		record.pass(prelaunchGroupState, "identities", "recorded identities carry the settings' fixed bindings")
	}
}

func runPrelaunchUnderLease(
	ctx context.Context, record *prelaunchRecord, cfg prelaunchConfig, settings loadedDeputySettings,
	paths deputyPaths, homes deputyHomes, inputs *prelaunchInputs, state prelaunchState, host prelaunchHost, now time.Time,
) *compositionManifest {
	authority, err := host.authorityLock(settings.Prod.AppStateDir)
	if err != nil {
		record.fail(prelaunchGroupRig, "app_authority_lock", err.Error(),
			"pause an executing prod with freesided execution pause, or wait for the deputy run to end, then rerun prelaunch")
		skipUnderAuthorityLock(record, "the App authority writer lock could not be taken", cfg.NoLive)
		return nil
	}
	defer func() { _ = authority.Close() }()
	record.pass(prelaunchGroupRig, "app_authority_lock", "held; released when the checks end")

	lease, err := acquirePrelaunchLease(ctx, settings, paths, host)
	if err != nil {
		record.fail(prelaunchGroupRig, "rig_lease", err.Error(), prelaunchLeaseFix(err))
		skipUnderLease(record, "the rig lease could not be taken", cfg.NoLive)
		return nil
	}
	tokenFile := filepath.Join(paths.StateRoot, prelaunchAcquisitionName)
	leaseRoot := lease.Manifest().Resources.LeaseRoot
	defer func() {
		releaseErr := errors.Join(removeIfPresent(tokenFile), releasePrelaunchLease(ctx, host.rig, paths, lease))
		if releaseErr == nil {
			return
		}
		for i := range record.Checks {
			check := &record.Checks[i]
			if check.Group != prelaunchGroupRig || check.Name != "rig_lease" {
				continue
			}
			evidence := "the lease could not be released cleanly: " + releaseErr.Error()
			if check.Status == compositionFailed {
				evidence = check.Evidence + "; " + evidence
			}
			*check = prelaunchCheck{
				Group: prelaunchGroupRig, Name: "rig_lease", Status: compositionFailed, Evidence: evidence,
				Fix: "recover it with `freesided rig recover -state-root " + paths.StateRoot + " -confirm`",
			}
		}
	}()
	if err := writeDeputyAcquisition(tokenFile, lease); err != nil {
		record.fail(prelaunchGroupRig, "rig_lease", "could not write the lease token: "+err.Error(), "check "+paths.StateRoot)
		skipUnderLease(record, "the lease token could not be written", cfg.NoLive)
		return nil
	}
	record.pass(prelaunchGroupRig, "rig_lease", "acquired and idle; released when the checks end")

	if err := host.prodAuthority(ctx, homes, settings, tokenFile, leaseRoot); err != nil {
		record.fail(prelaunchGroupRig, "installed_daemon", err.Error(),
			"install the current Freeside app, so prod accepts this build's App authority formats, and keep $HOME the account's home")
	} else {
		record.pass(prelaunchGroupRig, "installed_daemon", "prod's App authority is usable under the lease")
	}

	manifest := composePrelaunchManifest(ctx, record, settings, paths, lease, authority, state, tokenFile, host, now)
	checkPrelaunchLaunchBinding(record, manifest, inputs, settings.Repository.Project)
	if cfg.NoLive {
		record.skip(prelaunchGroupLive, "target_issue", "-no-live")
		record.skip(prelaunchGroupLive, "lineup_probe", "-no-live")
	} else {
		checkPrelaunchTargetIssue(ctx, record, settings, paths, lease, authority, inputs, state, manifest, host)
		probePrelaunchLineup(ctx, record, settings, paths, tokenFile, host, now)
	}
	return manifest
}

func acquirePrelaunchLease(
	ctx context.Context, settings loadedDeputySettings, paths deputyPaths, host prelaunchHost,
) (*daemonlock.RigLease, error) {
	acquire, err := deputyRigAcquireConfig(paths, settings, host.leaseRoot, prelaunchOwnerNote)
	if err != nil {
		return nil, err
	}
	lease, err := daemonlock.AcquireRig(acquire)
	if err != nil {
		return nil, err
	}
	if err := proveRigIdle(ctx, host.rig, lease.Manifest().Resources); err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	return lease, nil
}

func prelaunchLeaseFix(err error) string {
	var stale *daemonlock.RigStaleError
	var conflict *daemonlock.RigConflictError
	switch {
	case errors.As(err, &stale):
		return "recover it with `freesided rig recover -state-root " + stale.Manifest.Resources.StateRoot + " -confirm`, then rerun prelaunch"
	case errors.As(err, &conflict):
		return "stop the holder named here; nothing may hold the rig before a launch"
	}
	return "free the listener, seed root, and database the settings name"
}

func releasePrelaunchLease(ctx context.Context, rig rigHost, paths deputyPaths, lease *daemonlock.RigLease) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deputyReleaseTimeout)
	defer cancel()
	if err := proveDeputyRigClear(cleanupCtx, rig, paths.StateRoot); err != nil {
		return errors.Join(err, lease.Abandon())
	}
	return lease.Close()
}

func composePrelaunchManifest(
	ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, paths deputyPaths,
	lease *daemonlock.RigLease, authority *publish.AuthorityWriterLock, state prelaunchState, tokenFile string,
	host prelaunchHost, now time.Time,
) *compositionManifest {
	cfg := deputyPreflightConfig(settings, paths, lease, authority)
	cfg.AgentImage = string(state.projectImage)
	cfg.RigTokenFile = tokenFile
	manifest, err := composePreflight(ctx, cfg, host.preflight, now, host.build)
	if err != nil {
		record.fail(prelaunchGroupComposition, "composition", "the composition could not be evaluated: "+err.Error(),
			"rerun once the error's cause is fixed")
		return nil
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		record.fail(prelaunchGroupComposition, "composition", "the manifest could not be encoded: "+err.Error(), "report it")
		return nil
	}
	digest := submissionBytes(append(body, '\n')).digest
	record.ManifestDigest = &digest
	for _, check := range manifest.Checks {
		record.add(prelaunchGroupComposition, check.Name, check.Status, check.Evidence, check.Remediation)
	}
	return &manifest
}

func checkPrelaunchLaunchBinding(
	record *prelaunchRecord, manifest *compositionManifest, inputs *prelaunchInputs, project domain.ProjectID,
) {
	const name = "launch_binding"
	switch {
	case inputs == nil:
		record.skip(prelaunchGroupInputs, name, "the inputs must pass first")
		return
	case manifest == nil:
		record.skip(prelaunchGroupInputs, name, "the composition must run first")
		return
	case manifest.PublicationAuthor == nil:
		record.skip(prelaunchGroupInputs, name, "the composition resolved no App bot; see publication_authority")
		return
	}
	if err := validateLaunchComposition(*manifest, inputs.identity, project, inputs.policy); err != nil {
		record.fail(prelaunchGroupInputs, name, err.Error(), fmt.Sprintf(
			"make the publication's commit_author the run's App bot (app_slug %q, bot_user_id %d) "+
				"and keep the policy's paths inside repository.allowed_paths",
			manifest.PublicationAuthor.AppSlug, manifest.PublicationAuthor.BotUserID))
		return
	}
	record.pass(prelaunchGroupInputs, name, "the inputs bind the launch manifest as submit requires")
}

func checkPrelaunchTargetIssue(
	ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, paths deputyPaths,
	lease *daemonlock.RigLease, authority *publish.AuthorityWriterLock, inputs *prelaunchInputs, state prelaunchState, manifest *compositionManifest,
	host prelaunchHost,
) {
	const name = "target_issue"
	repo := settings.Repository.Repo
	if inputs == nil {
		record.skip(prelaunchGroupLive, name, "the inputs must pass first")
		return
	}
	if inputs.sourceIssue == "" {
		record.skip(prelaunchGroupLive, name, "the task is specification text, not an issue URL")
		return
	}
	issueRepo, numberText := splitIssueURL(inputs.sourceIssue)
	if !strings.EqualFold(issueRepo, repo) {
		record.skip(prelaunchGroupLive, name, "the issue is not in "+repo+"; the specifier reads it without the App's grant")
		return
	}
	number, err := strconv.Atoi(numberText)
	if err != nil {
		record.fail(prelaunchGroupLive, name, inputs.sourceIssue+" names no usable issue number", "choose an open issue")
		return
	}
	switch {
	case !state.trustProfile:
		record.skip(prelaunchGroupLive, name, "the state read found no active trust profile for "+repo+"; see first_missing")
		return
	case manifest == nil:
		record.skip(prelaunchGroupLive, name, "the composition must run first")
		return
	case manifest.PublicationAuthor == nil:
		record.skip(prelaunchGroupLive, name, "the composition resolved no App bot; see publication_authority")
		return
	}
	cfg := deputyPreflightConfig(settings, paths, lease, authority)
	cfg.DBPath = lease.Manifest().Resources.DatabasePath
	observed, err := host.readIssue(ctx, cfg, host.now(), number)
	issue := &prelaunchIssue{URL: inputs.sourceIssue}
	record.Issue = issue
	retry := "retry; if it persists, check the App's issues:read grant on " + repo
	if err != nil {
		record.fail(prelaunchGroupLive, name, "the issue could not be read: "+err.Error(), retry)
		return
	}
	switch observed.Status {
	case http.StatusOK:
	case http.StatusNotFound:
		record.fail(prelaunchGroupLive, name, fmt.Sprintf(
			"GitHub answered 404 for #%d of %s through the App's issues:read grant: there is no such issue, or it is a pull request, which that grant doesn't see",
			number, repo),
			"choose an open issue")
		return
	case http.StatusGone:
		record.fail(prelaunchGroupLive, name, fmt.Sprintf(
			"GitHub answered 410 for issue #%d of %s through the App's issues:read grant", number, repo),
			"install the prod App on the repository, or choose an open issue")
		return
	default:
		record.fail(prelaunchGroupLive, name, fmt.Sprintf("GitHub answered %d for issue #%d of %s", observed.Status, number, repo), retry)
		return
	}
	issue.Readable, issue.State = true, observed.State
	switch {
	case observed.PullRequest:
		record.fail(prelaunchGroupLive, name, fmt.Sprintf("#%d of %s is a pull request, not an issue", number, repo),
			"choose an open issue")
	case observed.State == "open":
		record.pass(prelaunchGroupLive, name, fmt.Sprintf(
			"issue #%d of %s is open and readable through the App's issues:read grant", number, repo))
	case observed.State == "closed":
		record.fail(prelaunchGroupLive, name, fmt.Sprintf("issue #%d of %s is closed", number, repo), "choose an open issue")
	default:
		record.fail(prelaunchGroupLive, name, fmt.Sprintf("issue #%d of %s has state %q, which is not recognized", number, repo, observed.State),
			"report it; prelaunch knows open and closed")
	}
}

func splitIssueURL(issueURL string) (repo, number string) {
	parts := strings.Split(strings.TrimPrefix(issueURL, "https://github.com/"), "/")
	return parts[0] + "/" + parts[1], parts[3]
}

func readPrelaunchIssue(
	ctx context.Context, cfg preflightConfig, now time.Time, number int,
) (prelaunchIssueObservation, error) {
	return readManagedIssue(ctx, cfg, now, number, &http.Client{Timeout: 30 * time.Second}, daemoncompose.DefaultGitHubAPIBase)
}

const prelaunchIssueResponseLimit = 1 << 20

func readManagedIssue(
	ctx context.Context, cfg preflightConfig, now time.Time, number int, client *http.Client, apiBase string,
) (prelaunchIssueObservation, error) {
	token, err := mintPrelaunchIssueToken(ctx, cfg, now, client, apiBase)
	if err != nil {
		return prelaunchIssueObservation{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/repositories/%d/issues/%d", apiBase, cfg.RepositoryID, number), nil)
	if err != nil {
		return prelaunchIssueObservation{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token.Token.Reveal())
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := noRedirect.Do(request)
	if err != nil {
		return prelaunchIssueObservation{}, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, prelaunchIssueResponseLimit))
		_ = response.Body.Close()
	}()
	if response.StatusCode != http.StatusOK {
		return prelaunchIssueObservation{Status: response.StatusCode}, nil
	}
	var decoded struct {
		Number      int              `json:"number"`
		State       string           `json:"state"`
		PullRequest *json.RawMessage `json:"pull_request"`
	}
	if err := strictjson.DecodeReaderAllowingUnknownFields(
		response.Body, &decoded, strictjson.TolerateInvalidUTF8, strictjson.Limit(prelaunchIssueResponseLimit),
	); err != nil {
		return prelaunchIssueObservation{}, fmt.Errorf("decode the issue: %w", err)
	}
	if decoded.Number != number {
		return prelaunchIssueObservation{}, fmt.Errorf("GitHub answered with issue #%d for #%d", decoded.Number, number)
	}
	return prelaunchIssueObservation{
		Status: response.StatusCode, State: decoded.State, PullRequest: decoded.PullRequest != nil,
	}, nil
}

func mintPrelaunchIssueToken(
	ctx context.Context, cfg preflightConfig, now time.Time, client *http.Client, apiBase string,
) (publish.InstallationToken, error) {
	keystore, authorityStore, selected, release, err := selectRepositoryAuthority(ctx, cfg, now)
	if err != nil {
		return publish.InstallationToken{}, err
	}
	defer release()
	lock, err := daemonlock.Acquire(cfg.DBPath)
	if err != nil {
		return publish.InstallationToken{}, err
	}
	defer lock.Close() //nolint:errcheck // acquisition succeeded; the mint's result is primary
	st, err := store.OpenExisting(ctx, cfg.DBPath, store.Options{
		ApprovedRecipes: cfg.storeRecipes(),
	})
	if err != nil {
		return publish.InstallationToken{}, err
	}
	defer st.Close() //nolint:errcheck // the mint audit transaction owns its durability result
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		return publish.InstallationToken{}, err
	}
	minter := publish.NewMinter(keystore, client, apiBase, recorder, nil, func() time.Time { return now })
	return publish.NewIssueInspectionTokenSource(minter, authorityStore, selected.AppID, cfg.RepositoryID).
		Token(ctx, cfg.Repo)
}

func probePrelaunchLineup(
	ctx context.Context, record *prelaunchRecord, settings loadedDeputySettings, paths deputyPaths,
	tokenFile string, host prelaunchHost, now time.Time,
) {
	calls, err := lineupCalls(&settings)
	if err != nil {
		record.fail(prelaunchGroupLive, "lineup_probe", err.Error(), "correct the efforts in "+paths.Settings)
		return
	}
	prober, err := host.prober(&settings, paths.StateRoot, tokenFile)
	if err != nil {
		record.fail(prelaunchGroupLive, "lineup_probe", err.Error(), "install the Apple container CLI")
		return
	}
	probe := probeLineup(ctx, calls, prober, settings.Digest, host.build, now)
	record.LineupProbe = &probe
	if _, err := writeLineupProbe(paths.StateRoot, probe); err != nil {
		record.fail(prelaunchGroupLive, "lineup_probe", err.Error(), "check "+paths.StateRoot)
		return
	}
	if failed := failedLineupCalls(probe); len(failed) != 0 {
		record.fail(prelaunchGroupLive, "lineup_probe", strings.Join(failed, "; "),
			"choose a model and effort the pinned CLI accepts for each failed role, or rebuild the image at the current pin")
		return
	}
	record.pass(prelaunchGroupLive, "lineup_probe", fmt.Sprintf("all %d lineup calls answered", len(probe.Calls)))
}

func firstPrelaunchMissing(
	record prelaunchRecord, missingTree bool, settings loadedDeputySettings, paths deputyPaths, state prelaunchState,
	manifest *compositionManifest,
) *prelaunchMissing {
	treeMissing := func(evidence string) *prelaunchMissing {
		return &prelaunchMissing{Prerequisite: prelaunchNeedsAgentTree, Evidence: evidence, Fix: prelaunchFirstStart}
	}
	switch {
	case missingTree:
		return treeMissing("agent_tree.commit holds no agent tree for these settings; see the agent_tree check")
	case record.status("agent_tree") == compositionFailed:
		return nil
	case !state.present:
		return treeMissing("the root has no database, so no agent tree has been adopted on it")
	case !state.read:
		return nil
	}
	if manifest != nil {
		for _, check := range manifest.Checks {
			if check.Name == "agent_selection" && check.Status == compositionFailed &&
				check.Remediation == agentSelectionUnresolvedFix {
				return treeMissing("the agent tree at agent_tree.commit does not bind the settings' lineup: " + check.Evidence)
			}
		}
	}
	if !state.trustRead {
		return nil
	}
	if !state.trustProfile {
		digest := "<review_configuration_digest from this record's composition>"
		if manifest != nil && manifest.ReviewConfigurationDigest != "" {
			digest = string(manifest.ReviewConfigurationDigest)
		}
		return &prelaunchMissing{
			Prerequisite: prelaunchNeedsTrustProfile,
			Evidence: fmt.Sprintf("no active trust profile binds %s (repository %d)",
				settings.Repository.Repo, settings.Repository.RepositoryID),
			Fix: fmt.Sprintf("run `freesided onboard %s -db %s ... -review-config-digest %s` once without -approve and "+
				"once with the digest it returns; see docs/production-walkthrough.md", settings.Repository.Repo, paths.DB, digest),
		}
	}
	switch project := settings.Repository.Project; {
	case !state.projectRead:
		return nil
	case state.projectImage != "":
		return &prelaunchMissing{
			Prerequisite: prelaunchNeedsNoImage,
			Evidence: fmt.Sprintf("project %s runs on project image %s, and project images are retired",
				project, state.projectImage),
			Fix: daemoncompose.ImageProjectFix(project, settings.Repository.Repo),
		}
	case state.recipeUnbound:
		return &prelaunchMissing{
			Prerequisite: prelaunchNeedsNoImage,
			Evidence:     fmt.Sprintf("project %s is not onboarded to run without a project image", project),
			Fix:          fmt.Sprintf("run `freesided onboard %s -no-image -project %s`", settings.Repository.Repo, project),
		}
	}
	return nil
}

type deputyHomes struct {
	home, account string
}

func deputyPreLeaseChecks(
	settings loadedDeputySettings, paths deputyPaths, tailscaleIPs func() ([]netip.Addr, error),
) (deputyHomes, error) {
	if err := checkDeputyDaemonSettings(settings, paths, tailscaleIPs); err != nil {
		return deputyHomes{}, fmt.Errorf("%w: %w", errDeputyUsage, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return deputyHomes{}, err
	}
	accountHome, err := currentAccountHome()
	if err != nil {
		return deputyHomes{}, err
	}
	envPaths := environmentPaths{
		DB: paths.DB, StateDir: paths.StateRoot,
		PublicationStateDir: settings.Prod.AppStateDir, PublicationCredentialsDir: settings.Prod.AppCredentialsDir,
		ReviewInputRoot: settings.Review.InputRoot, ProdAppAuthority: true,
	}
	for _, h := range []string{home, accountHome} {
		if err := checkEnvironment(deputyEnvironment, h, envPaths, settings.Listen); err != nil {
			return deputyHomes{}, err
		}
	}
	return deputyHomes{home: home, account: accountHome}, nil
}

func proveDeputyRigClear(ctx context.Context, host rigHost, stateRoot string) error {
	manifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		return err
	}
	if err := cleanupRigContainers(ctx, host, deputyContainerBin, manifest.Resources.Containers); err != nil {
		return err
	}
	return requireRigResourcesAbsent(ctx, host, deputyContainerBin, manifest.Resources,
		clearWithRigRecover("", stateRoot))
}

func deputyRigAcquireConfig(
	paths deputyPaths, settings loadedDeputySettings, leaseRoot, note string,
) (daemonlock.RigAcquireConfig, error) {
	currentUser, err := user.Current()
	if err != nil {
		return daemonlock.RigAcquireConfig{}, fmt.Errorf("identify rig owner user: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return daemonlock.RigAcquireConfig{}, fmt.Errorf("identify rig owner host: %w", err)
	}
	return daemonlock.RigAcquireConfig{
		Owner: daemonlock.RigOwner{
			User: currentUser.Username, Host: hostname, PID: os.Getpid(), Note: note,
		},
		StateRoot: paths.StateRoot, DatabasePath: paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: leaseRoot,
	}, nil
}

func writeDeputyAcquisition(path string, lease *daemonlock.RigLease) error {
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(body, '\n'), 0o600)
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

var deputyAgentTreePaths = []string{"policy/agents", "policy/fragments", "policy/lineup", "policy/agents.lock"}

func agentTreeMatches(ctx context.Context, patch, checkout, commit, scratch string) (bool, error) {
	const limit = 1 << 20
	format, err := runPreflightAuthorGit(ctx, checkout, limit, "rev-parse", "--show-object-format")
	if err != nil {
		return false, fmt.Errorf("read the checkout's object format: %w", err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		return false, err
	}
	if _, err := runPreflightAuthorGit(ctx, filepath.Dir(scratch), limit,
		"init", "-q", "--object-format="+strings.TrimSpace(string(format)), scratch); err != nil {
		return false, fmt.Errorf("create the scratch repository: %w", err)
	}
	if _, err := runPreflightAuthorGit(ctx, scratch, limit, "apply", "--index", patch); err != nil {
		return false, fmt.Errorf("apply the emitted patch: %w", err)
	}
	emitted, err := runPreflightAuthorGit(ctx, scratch, limit, "write-tree")
	if err != nil {
		return false, fmt.Errorf("write the emitted tree: %w", err)
	}
	want, err := runPreflightAuthorGit(ctx, scratch, limit,
		append([]string{"ls-tree", strings.TrimSpace(string(emitted)), "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, fmt.Errorf("list the emitted tree: %w", err)
	}
	have, err := runPreflightAuthorGit(ctx, checkout, limit,
		append([]string{"ls-tree", commit, "--"}, deputyAgentTreePaths...)...)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(want, have), nil
}

func deputyPreflightConfig(
	settings loadedDeputySettings, paths deputyPaths, lease *daemonlock.RigLease,
	authority *publish.AuthorityWriterLock,
) preflightConfig {
	cfg := preflightConfig{
		AuthorityLock: authority,
		RigTokenFile:  paths.Acquisition,
		ServerURL:     "http://" + lease.Manifest().Resources.ListenAddress,
		ContainerBin:  deputyContainerBin,
		ExporterImage: settings.Images.Exporter,
		ReviewImage:   settings.Images.Review,
		Repo:          settings.Repository.Repo, RepositoryCheckout: settings.Repository.Checkout,
		RepositoryID: settings.Repository.RepositoryID,
		BaseRef:      settings.Repository.BaseRef, BaseSHA: settings.Repository.BaseSHA,
		ApprovedRecipe: settings.ApprovedRecipe, RetainedRecipes: slices.Clone(settings.RetainedRecipes),
		AgentTreeCheckout: settings.AgentTree.Checkout, AgentTreeCommit: settings.AgentTree.Commit,
		AuthVolume:      settings.AgentTree.AuthVolume,
		ReviewInputRoot: settings.Review.InputRoot, ReviewAuthMode: settings.Review.AuthMode,
		ReviewAuthSnapshot: settings.Review.AuthSnapshot, ReviewInstructions: settings.Review.Instructions,
		PublicationStateDir:       settings.Prod.AppStateDir,
		PublicationCredentialsDir: settings.Prod.AppCredentialsDir,
		ReviewWorkspaceSizeMB:     unattendedReviewWorkspaceSizeMB,
		ProjectID:                 settings.Repository.Project,
		BuildProxy:                settings.Build.Proxy,
		AllowedPaths:              settings.Repository.AllowedPaths,
		Launch:                    true,
		SettingsDigest:            settings.Digest,
	}
	if settings.Cordon != nil {
		cfg.CordonCodexCLI, cfg.CordonCodexCLISHA256 = settings.Cordon.CodexCLI, settings.Cordon.CodexCLISHA256
	}
	if second := settings.AgentTree.SecondWriter; second != nil {
		cfg.SecondAuthIdentityID = domain.AuthIdentityID(second.AuthIdentity)
		cfg.SecondAuthVolume = second.AuthVolume
	}
	cfg.Judgments = deputyJudgments(settings, "")
	return cfg
}

func deputyJudgments(settings loadedDeputySettings, expectedDigest string) daemoncompose.JudgmentConfig {
	if settings.Judgment.ClaudeBin == "" {
		return daemoncompose.JudgmentConfig{}
	}
	return daemoncompose.JudgmentConfig{
		CLI:                     claudeinference.Config{Binary: settings.Judgment.ClaudeBin, SHA256: settings.Judgment.ClaudeSHA256},
		PublicationAuthorPrompt: settings.Judgment.PublicationAuthorPrompt,
		ExpectedDigest:          expectedDigest,
	}
}

func deputyClaudeDriverConfig(
	settings loadedDeputySettings, paths deputyPaths, judgmentDigest string,
) daemoncompose.ClaudeDriverConfig {
	return daemoncompose.NewClaudeDriverConfig(settings.runSettings(deputyContainerBin), daemoncompose.RunLaunch{
		StateDir: paths.StateRoot, RigTokenFile: paths.Acquisition,
		AppStateDir: settings.Prod.AppStateDir, AppCredentialsDir: settings.Prod.AppCredentialsDir,
		ListenPort: listenPort(settings.Listen), JudgmentDigest: judgmentDigest,
		ProviderEndpoints:     []string{unattendedProviderEndpoints},
		ReviewWorkspaceSizeMB: unattendedReviewWorkspaceSizeMB,
		RunConformance:        true,
		OperatingMode:         domain.ModeUnattended,
		Build:                 buildVersion(),
		LauncherBuild:         launcherBuildName(),
	})
}

func checkDeputyDaemonSettings(
	settings loadedDeputySettings, paths deputyPaths, tailscaleIPs func() ([]netip.Addr, error),
) error {
	if _, err := loadManualSubmissionConfig(settings.ManualSubmissionConfig); err != nil {
		return fmt.Errorf("settings: manual_submission_config: %w", err)
	}
	if _, err := daemonshell.ResolveListenAddress(settings.Listen, tailscaleIPs); err != nil {
		return fmt.Errorf("settings: listen: %w", err)
	}
	if err := checkDeputyWriterBackend(settings); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	cfg := deputyClaudeDriverConfig(settings, paths, "")
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("settings: Claude configuration: %w", err)
	}
	if _, err := daemoncompose.ReadPromptPackages(cfg); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

func checkDeputyWriterBackend(settings loadedDeputySettings) error {
	var project *domain.ExecutionMode
	if settings.Repository.ExecutionMode != "" {
		project = &settings.Repository.ExecutionMode
	}
	mode, err := domain.ResolveExecutionMode(project, nil, true)
	if err != nil {
		return fmt.Errorf("repository.execution_mode: %w", err)
	}
	if mode == domain.ExecutionModeCordoned && settings.Cordon == nil && settings.ExecutionHostLauncher == nil {
		return fmt.Errorf("repository.execution_mode resolves to %s, but no cordoned backend is configured: "+
			"set repository.execution_mode to %s, or configure cordon or execution_host_launcher "+
			"(a configured backend's conformance proof is still checked at start)",
			domain.ExecutionModeCordoned, domain.ExecutionModeWard)
	}
	return nil
}

func validateLaunchComposition(
	manifest compositionManifest, identity compositionIdentity,
	project domain.ProjectID, policy domain.ResolvedPolicy,
) error {
	if manifest.SettingsDigest == "" || manifest.Project == "" || manifest.PublicationAuthor == nil {
		return fmt.Errorf("passing manifest binds no submission and no launch: %w", domain.ErrParentKeyMismatch)
	}
	if project != manifest.Project {
		return fmt.Errorf("project %s is not the run's project %s: %w", project, manifest.Project, domain.ErrParentKeyMismatch)
	}
	if identity.CommitAuthor != *manifest.PublicationAuthor {
		return fmt.Errorf("publication commit_author %s[bot] (%d) is not the run's App bot %s[bot] (%d): %w",
			identity.CommitAuthor.AppSlug, identity.CommitAuthor.BotUserID,
			manifest.PublicationAuthor.AppSlug, manifest.PublicationAuthor.BotUserID, domain.ErrParentKeyMismatch)
	}
	if _, err := admissionauth.ResolvedPathAllowlist(policy, policy.Digest, manifest.AllowedPaths); err != nil {
		return fmt.Errorf("paths policy against the run's allowed paths: %w", err)
	}
	return nil
}
