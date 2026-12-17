package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	prelaunchWindowCredentialExpiry = "credential_expiry" //nolint:gosec // G101: a check name, not a credential
	prelaunchWindowUsage            = "usage_windows"
	prelaunchWindowProjectImage     = "project_image"
	prelaunchWindowMacosExecutor    = "macos_executor"
)

type prelaunchWindow struct {
	now, until      time.Time
	inspectExecutor func(macverify.InstallSpec) ([]macverify.Finding, error)
}

func skipWindow(record *prelaunchRecord, window *prelaunchWindow, why string) {
	if window == nil {
		return
	}
	for _, name := range []string{
		prelaunchWindowCredentialExpiry, prelaunchWindowUsage, prelaunchWindowProjectImage, prelaunchWindowMacosExecutor,
	} {
		record.skip(prelaunchGroupWindow, name, why)
	}
}

func checkPrelaunchWindow(
	ctx context.Context, record *prelaunchRecord, st *store.Store, settings loadedDeputySettings,
	taskLines prelaunchTaskLines, window prelaunchWindow,
) {
	if taskLines.treeErr != nil {
		record.skip(prelaunchGroupWindow, prelaunchWindowCredentialExpiry, "the agent tree must be readable first")
		record.skip(prelaunchGroupWindow, prelaunchWindowUsage, "the agent tree must be readable first")
	} else {
		var policy *domain.RoutingPolicy
		err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			policy, err = currentRoutingPolicyOrNil(ctx, tx)
			return err
		})
		if err != nil {
			for _, name := range []string{prelaunchWindowCredentialExpiry, prelaunchWindowUsage} {
				record.fail(prelaunchGroupWindow, name, "the routing-policy read failed: "+err.Error(),
					"restore the database, or use a fresh root")
			}
		} else {
			roles := prelaunchRunRoles(taskLines, policy)
			checkPrelaunchCredentialExpiry(ctx, record, st, roles, prelaunchAttemptBudget(settings), window)
			checkPrelaunchUsageWindows(ctx, record, st, roles, window)
		}
	}
	checkPrelaunchProjectImageUpkeep(ctx, record, st, settings)
	checkPrelaunchMacosExecutor(ctx, record, st, settings, window)
}

type prelaunchRole struct {
	label      string
	role       domain.RoleName
	selections []domain.TaskLineSelection
	lineup     *domain.TaskLineSelection
}

func prelaunchRunRoles(in prelaunchTaskLines, policy *domain.RoutingPolicy) []prelaunchRole {
	operator := map[domain.RoleName]domain.TaskLineSelection{}
	for _, line := range in.lines {
		if line.Selection != nil {
			operator[line.Role] = *line.Selection
		}
	}
	var roles []prelaunchRole
	for _, line := range in.tree.Lineup {
		lineup := line.Selection.TaskLineSelection()
		base, qualifier, qualified := strings.Cut(line.Key, ".")
		role := domain.RoleName(base)
		switch {
		case qualified && strings.HasPrefix(qualifier, "shadow."):
			continue
		case qualified:
			roles = append(roles, prelaunchRole{label: line.Key, role: role, selections: []domain.TaskLineSelection{lineup}})
			continue
		}
		if _, pinned := operator[role]; pinned {
			continue
		}
		order := prelaunchRoleOrder(policy, role)
		if len(order) == 0 {
			roles = append(roles, prelaunchRole{label: line.Key, role: role, selections: []domain.TaskLineSelection{lineup}})
			continue
		}
		selections := make([]domain.TaskLineSelection, 0, len(order))
		for _, enrollment := range order {
			selection := lineup
			selection.EnrollmentID = enrollment
			selections = append(selections, selection)
		}
		roles = append(roles, prelaunchRole{label: line.Key, role: role, selections: selections, lineup: &lineup})
	}
	for role, selection := range operator {
		roles = append(roles, prelaunchRole{label: string(role), role: role, selections: []domain.TaskLineSelection{selection}})
	}
	slices.SortFunc(roles, func(a, b prelaunchRole) int { return strings.Compare(a.label, b.label) })
	return roles
}

func prelaunchRoleOrder(policy *domain.RoutingPolicy, role domain.RoleName) []domain.ClientEnrollmentID {
	if policy == nil {
		return nil
	}
	for _, ordered := range policy.Roles {
		if ordered.Role == role && !ordered.AgentsForm() {
			return ordered.Enrollments
		}
	}
	return nil
}

func prelaunchCandidates(ctx context.Context, tx *store.ReadTx, role prelaunchRole) ([]domain.TaskLineSelection, error) {
	if role.lineup == nil {
		return role.selections, nil
	}
	var resolved []domain.TaskLineSelection
	for _, selection := range role.selections {
		enrollment, err := tx.GetClientEnrollment(ctx, selection.EnrollmentID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if identity.Enabled && domain.ValidateEnrollmentIdentityBinding(identity, enrollment) == nil {
			resolved = append(resolved, selection)
		}
	}
	if len(resolved) == 0 {
		return []domain.TaskLineSelection{*role.lineup}, nil
	}
	return resolved, nil
}

func prelaunchAttemptBudget(settings loadedDeputySettings) time.Duration {
	const seedTimeout, exporterTimeout, slack = 5 * time.Minute, 5 * time.Minute, 15 * time.Minute
	writerStop := settings.stopTime
	if writerStop == 0 {
		writerStop = ward.DefaultWriterStopTimeout
	}
	return writerStop + exporterTimeout + 6*seedTimeout + slack
}

func prelaunchExpiryRule(
	role domain.RoleName, enrollment domain.ClientEnrollment, budget time.Duration,
) (added, margin time.Duration, checked bool) {
	switch {
	case role == domain.RoleReviewer || role == domain.RoleShadowReviewer:
		return 0, 0, enrollment.RefreshStrategy != domain.RefreshOnDemand
	case role.LaunchShape() == domain.LaunchShapeWard:
		return budget, daemoncompose.AgentExpiryMargin, true
	default:
		return 0, daemoncompose.AgentExpiryMargin, true
	}
}

func formatPrelaunchTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func checkPrelaunchCredentialExpiry(
	ctx context.Context, record *prelaunchRecord, st *store.Store, roles []prelaunchRole, budget time.Duration,
	window prelaunchWindow,
) {
	stops := map[domain.ClientEnrollmentID]string{}
	refused := map[domain.ClientEnrollmentID]string{}
	notes := map[string]map[domain.ClientEnrollmentID]bool{}
	note := func(kind string, id domain.ClientEnrollmentID) {
		if notes[kind] == nil {
			notes[kind] = map[domain.ClientEnrollmentID]bool{}
		}
		notes[kind][id] = true
	}
	var earliest string
	var earliestAt time.Time
	stopsFrom := func(at time.Time) string {
		if !at.After(window.now) {
			return "from the start"
		}
		return "from " + formatPrelaunchTime(at)
	}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		for _, role := range roles {
			candidates, err := prelaunchCandidates(ctx, tx, role)
			if err != nil {
				return err
			}
			for _, selection := range candidates {
				id := selection.EnrollmentID
				enrollment, err := tx.GetClientEnrollment(ctx, id)
				if errors.Is(err, store.ErrNotFound) {
					note("not yet enrolled, which the deputy's start does from the lineup", id)
					continue
				}
				if err != nil {
					return err
				}
				generation, err := tx.CurrentEnrollmentGenerationOn(ctx, id, domain.DaemonHostID)
				if errors.Is(err, store.ErrNotFound) {
					refused[id] = string(id) + ": no credential generation is recorded"
					continue
				}
				if err != nil {
					return err
				}
				added, margin, checked := prelaunchExpiryRule(role.role, enrollment, budget)
				if !checked {
					note("review enrollments their review source refreshes under its lease, so review admission "+
						"reads no expiry", id)
					continue
				}
				err = domain.ValidateGenerationExpiryMargin(enrollment, generation, window.until.Add(added), margin)
				switch {
				case errors.Is(err, domain.ErrGenerationExpiryInsufficient):
					if _, failed := stops[id]; !failed {
						expiry := *generation.TokenExpiry
						stops[id] = fmt.Sprintf("%s expires %s, so %s admission stops starting runs on it %s", id,
							formatPrelaunchTime(expiry), role.label, stopsFrom(expiry.Add(-added-margin)))
					}
				case err != nil:
					refused[id] = string(id) + ": " + err.Error()
				case !enrollment.AuthMethod.ExpiryObservable():
					note("setup-token enrollments record no expiry", id)
				default:
					if last := generation.TokenExpiry.Add(-added - margin); earliest == "" || last.Before(earliestAt) {
						earliestAt = last
						earliest = fmt.Sprintf("the earliest, %s, expires %s and is admitted for %s until %s", id,
							formatPrelaunchTime(*generation.TokenExpiry), role.label, formatPrelaunchTime(last))
					}
				}
			}
		}
		return nil
	})
	sorted := func(m map[domain.ClientEnrollmentID]string) string {
		return strings.Join(slices.Sorted(maps.Values(m)), "; ")
	}
	until := formatPrelaunchTime(window.until)
	switch {
	case err != nil:
		record.fail(prelaunchGroupWindow, prelaunchWindowCredentialExpiry, "the store read failed: "+err.Error(),
			"restore the database, or use a fresh root")
	case len(stops) != 0 || len(refused) != 0:
		var reasons []string
		if len(stops) != 0 {
			reasons = append(reasons, "credentials that stop being admitted before the window ends "+until+": "+sorted(stops))
		}
		if len(refused) != 0 {
			reasons = append(reasons, "enrollments admission refuses from the start: "+sorted(refused))
		}
		record.fail(prelaunchGroupWindow, prelaunchWindowCredentialExpiry, strings.Join(reasons, "; "),
			"for an expiring Codex subscription credential, run freesided renew-codex; for one with no generation, "+
				"run codex login then freesided enroll-codex; then rerun prelaunch")
	default:
		evidence := []string{"every run credential is admitted until the window ends " + until}
		if earliest != "" {
			evidence = append(evidence, earliest)
		}
		for _, kind := range slices.Sorted(maps.Keys(notes)) {
			ids := slices.Sorted(maps.Keys(notes[kind]))
			names := make([]string, len(ids))
			for i, id := range ids {
				names[i] = string(id)
			}
			evidence = append(evidence, kind+": "+strings.Join(names, ", "))
		}
		record.pass(prelaunchGroupWindow, prelaunchWindowCredentialExpiry, strings.Join(evidence, "; "))
	}
}

type prelaunchHold struct {
	until   time.Time
	known   bool
	pool    domain.UsagePoolID
	windows []string
}

func checkPrelaunchUsageWindows(
	ctx context.Context, record *prelaunchRecord, st *store.Store, roles []prelaunchRole, window prelaunchWindow,
) {
	var blocked, resumes []string
	read := 0
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		for _, role := range roles {
			candidates, err := prelaunchCandidates(ctx, tx, role)
			if err != nil {
				return err
			}
			var holds []prelaunchHold
			open := false
			for _, selection := range candidates {
				hold, held, found, err := prelaunchSelectionHold(ctx, tx, selection, window.now)
				if err != nil {
					return err
				}
				if found {
					read++
				}
				if !held {
					open = true
					break
				}
				holds = append(holds, hold)
			}
			if open {
				continue
			}
			first := slices.MinFunc(holds, func(a, b prelaunchHold) int {
				switch {
				case a.known && !b.known:
					return -1
				case !a.known && b.known:
					return 1
				default:
					return a.until.Compare(b.until)
				}
			})
			if first.known && first.until.Before(window.until) {
				resumes = append(resumes, fmt.Sprintf("%s resumes at %s on pool %s", role.label,
					formatPrelaunchTime(first.until), first.pool))
				continue
			}
			var held []string
			for _, hold := range holds {
				reset := "at no recorded time"
				if hold.known {
					reset = formatPrelaunchTime(hold.until)
				}
				held = append(held, fmt.Sprintf("pool %s (%s) resets %s", hold.pool, strings.Join(hold.windows, ", "), reset))
			}
			blocked = append(blocked, role.label+": "+strings.Join(held, "; "))
		}
		return nil
	})
	switch {
	case err != nil:
		record.fail(prelaunchGroupWindow, prelaunchWindowUsage, "the store read failed: "+err.Error(),
			"restore the database, or use a fresh root")
	case len(blocked) != 0:
		record.fail(prelaunchGroupWindow, prelaunchWindowUsage, "roles held from the start by exhausted usage windows "+
			"that do not reset before the window ends "+formatPrelaunchTime(window.until)+": "+strings.Join(blocked, "; "),
			"end the window before the reset, or route the role to an enrollment on another pool with "+
				"`freesided routing set`")
	case read == 0:
		record.pass(prelaunchGroupWindow, prelaunchWindowUsage, "no usage reading is recorded for the run's pools")
	default:
		evidence := "no role the run launches is held past the window's end by an exhausted usage window"
		if len(resumes) != 0 {
			evidence += "; held now, the quota park resumes the work: " + strings.Join(resumes, ", ")
		}
		record.pass(prelaunchGroupWindow, prelaunchWindowUsage, evidence)
	}
}

func prelaunchSelectionHold(
	ctx context.Context, tx *store.ReadTx, selection domain.TaskLineSelection, now time.Time,
) (hold prelaunchHold, held, found bool, err error) {
	enrollment, err := tx.GetClientEnrollment(ctx, selection.EnrollmentID)
	if errors.Is(err, store.ErrNotFound) {
		return prelaunchHold{}, false, false, nil
	}
	if err != nil {
		return prelaunchHold{}, false, false, err
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return prelaunchHold{}, false, false, err
	}
	pool := identity.EffectiveUsagePool()
	observation, err := tx.GetPoolUsageObservation(ctx, pool)
	if errors.Is(err, store.ErrNotFound) {
		return prelaunchHold{}, false, false, nil
	}
	if err != nil {
		return prelaunchHold{}, false, false, err
	}
	marks := observation.ExhaustedMarksForModel(selection.ModelID, now)
	if len(marks) == 0 {
		return prelaunchHold{}, false, true, nil
	}
	hold = prelaunchHold{pool: pool, known: true}
	for _, mark := range marks {
		hold.windows = append(hold.windows, mark.Window+" "+string(mark.Source))
		resetsAt := mark.ResetsAt
		if resetsAt == nil {
			resetsAt = observation.ReadingReset(mark.Window, now)
		}
		switch {
		case resetsAt == nil:
			hold.known = false
		case resetsAt.After(hold.until):
			hold.until = *resetsAt
		}
	}
	return hold, true, true, nil
}

func checkPrelaunchProjectImageUpkeep(
	ctx context.Context, record *prelaunchRecord, st *store.Store, settings loadedDeputySettings,
) {
	repositoryID := settings.Repository.RepositoryID
	var (
		image                domain.ProjectImage
		imageFound, tipFound bool
		observation          domain.RepositoryTipObservation
		refusal              *domain.ImageUpkeepRefusal
		pointerRecorded      bool
	)
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if _, image, pointerRecorded, err = tx.GetAdmittedImagePointer(
			ctx, repositoryID, domain.HarnessClientClaudeCode); err != nil {
			return err
		}
		imageFound = pointerRecorded
		if !imageFound {
			if image, imageFound, err = tx.GetProjectImageByRef(ctx, domain.ImageRef(settings.Images.Agent)); err != nil {
				return err
			}
		}
		if observation, tipFound, err = tx.GetRepositoryTipObservation(ctx, repositoryID); err != nil || !tipFound || !imageFound {
			return err
		}
		refusals, err := tx.ListImageUpkeepRefusals(ctx, repositoryID)
		if err != nil {
			return err
		}
		adoptions, err := tx.ListImagePolicyAdoptions(ctx, repositoryID)
		if err != nil {
			return err
		}
		for _, candidate := range slices.Backward(refusals) {
			answered := slices.ContainsFunc(adoptions, func(adoption domain.ImagePolicyAdoption) bool {
				return adoption.RefusalRecordID == candidate.ID
			})
			if candidate.TipSHA == observation.TipSHA && candidate.MeasuredFromImageID == image.ID &&
				candidate.Harness == domain.HarnessClientClaudeCode && !answered {
				refusal = &candidate
				return nil
			}
		}
		return nil
	})
	source := "images.agent"
	if pointerRecorded {
		source = "the admitted-image pointer"
	}
	switch {
	case err != nil:
		record.fail(prelaunchGroupWindow, prelaunchWindowProjectImage, "the store read failed: "+err.Error(),
			"restore the database, or use a fresh root")
	case !imageFound:
		record.skip(prelaunchGroupWindow, prelaunchWindowProjectImage, "no project image is recorded for images.agent yet")
	case !tipFound:
		record.pass(prelaunchGroupWindow, prelaunchWindowProjectImage, "no default-branch tip is recorded yet; upkeep measures "+
			"the tip once the deputy runs")
	case observation.Repository != settings.Repository.Repo || observation.Branch != settings.Repository.BaseRef:
		record.pass(prelaunchGroupWindow, prelaunchWindowProjectImage, fmt.Sprintf(
			"the recorded tip is of %s@%s, not the settings' %s@%s; upkeep measures the settings' tip once the deputy runs",
			observation.Repository, observation.Branch, settings.Repository.Repo, settings.Repository.BaseRef))
	case refusal != nil:
		record.fail(prelaunchGroupWindow, prelaunchWindowProjectImage, fmt.Sprintf(
			"image upkeep refused tip %s of %s@%s (%s, recorded %s) for image %s from %s, so attempts at that tip hold "+
				"from the start until it is answered; the tip was observed %s and the live tip may have moved since",
			observation.TipSHA, observation.Repository, observation.Branch, refusal.Class,
			formatPrelaunchTime(refusal.RecordedAt), image.ImageRef, source, formatPrelaunchTime(observation.ObservedAt)),
			imageUpkeepRefusalFix(refusal.Class))
	default:
		record.pass(prelaunchGroupWindow, prelaunchWindowProjectImage, fmt.Sprintf(
			"no upkeep refusal holds tip %s of %s@%s, observed %s, for image %s from %s", observation.TipSHA,
			observation.Repository, observation.Branch, formatPrelaunchTime(observation.ObservedAt), image.ImageRef, source))
	}
}

func imageUpkeepRefusalFix(class domain.ImageUpkeepRefusalClass) string {
	switch class {
	case domain.ImageUpkeepRefusalPolicy:
		return "answer the image-policy adoption card in a paired client"
	case domain.ImageUpkeepRefusalRepair:
		return "land the image-repair maintenance task the daemon opens for it, or fix the repository's image inputs at the tip"
	case domain.ImageUpkeepRefusalHostFault:
		return "repair the builder or container runtime the refusal names; upkeep retries the tip on its next pass"
	case domain.ImageUpkeepRefusalSwiftPackageDelta:
		return "answer the image-policy adoption card for the tip's Swift manifests in a paired client; " +
			"when no card opens, the tip carries a Swift input no image serves, so change the repository's inputs"
	case domain.ImageUpkeepRefusalGoModuleDelta, domain.ImageUpkeepRefusalUnsupportedNPMInput:
		return "change the repository's inputs or the project image so a rebuild accepts the tip; the daemon opens no task for it"
	}
	return "run `freesided inspect` on this root and answer the refusal"
}

func checkPrelaunchMacosExecutor(
	ctx context.Context, record *prelaunchRecord, st *store.Store, settings loadedDeputySettings, window prelaunchWindow,
) {
	const name = prelaunchWindowMacosExecutor
	if settings.MacosVerification == nil {
		record.pass(prelaunchGroupWindow, name, "no macOS executor is configured")
		return
	}
	backend, err := prelaunchMacverifyBackend(*settings.MacosVerification)
	if err != nil {
		record.fail(prelaunchGroupWindow, name, "the macos_verification settings do not build an executor, so the deputy's "+
			"start fails: "+err.Error(), "correct macos_verification in the settings")
		return
	}
	digest := backend.ConfigurationDigest()
	var (
		conformance domain.BackendConformance
		found       bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		conformance, found, err = tx.LatestBackendConformance(
			ctx, domain.DaemonHostID, domain.BackendCredentialFreeHostVerification)
		return err
	}); err != nil {
		record.fail(prelaunchGroupWindow, name, "the store read failed: "+err.Error(), "restore the database, or use a fresh root")
		return
	}
	var stops, notes []string
	spec, inspectable := prelaunchMacverifySpec(*settings.MacosVerification)
	if inspectable {
		findings, err := window.inspectExecutor(spec)
		if err != nil {
			stops = append(stops, "the install check could not run: "+err.Error())
		}
		for _, finding := range findings {
			if !finding.Healthy() {
				stops = append(stops, fmt.Sprintf("install piece %s is %s", finding.Piece, finding.State))
			}
		}
	} else {
		notes = append(notes, "the slots are not named <prefix>1 to <prefix>N, so prelaunch cannot check the install; "+
			"run freesided macverify check with the install's flags")
	}
	switch {
	case !found:
		notes = append(notes, "no conformance record yet; the deputy's start runs the full pass")
	case conformance.ConfigurationDigest != digest:
		notes = append(notes, "the latest conformance record is for another configuration; the deputy's start runs the full pass")
	case conformance.Outcome == domain.ConformanceFailed:
		stops = append(stops, "the latest conformance pass for this configuration failed")
	case conformance.Outcome != domain.ConformancePassed:
		notes = append(notes, "the latest conformance pass for this configuration did not finish; the deputy's start runs the full pass")
	}
	if len(stops) != 0 {
		record.fail(prelaunchGroupWindow, name, "the macOS executor at "+settings.MacosVerification.Root+
			" would stop every macos_host job from the start: "+strings.Join(stops, "; "),
			"repair the executor with sudo freesided macverify install, as daemon/README.md's "+
				"Install the macOS Verification Executor describes; if the install used non-default flags, "+
				"run freesided macverify check with them")
		return
	}
	evidence := "the macOS executor at " + settings.MacosVerification.Root + " shows no broken piece"
	if len(notes) != 0 {
		evidence += "; " + strings.Join(notes, "; ")
	}
	record.pass(prelaunchGroupWindow, name, evidence)
}

func prelaunchMacverifyBackend(section domain.MacosVerificationSettings) (*macverify.Backend, error) {
	cfg := daemoncompose.NewMacverifyExecutorConfig(&section, 0)
	slots := slices.Sorted(slices.Values(cfg.Slots))
	return macverify.New(macverify.Config{
		ExecutorRoot:      cfg.Root,
		SandboxProfile:    macverify.DefaultSandboxProfile(),
		PacketFilterRules: macverify.PacketFilterRules(slots),
		Slots:             slots,
		Toolchain:         macverify.Toolchain{XcodeBuild: cfg.XcodeBuild, Swift: cfg.Swift},
		PortBase:          cfg.PortBase,
	})
}

func prelaunchMacverifySpec(section domain.MacosVerificationSettings) (macverify.InstallSpec, bool) {
	cfg := daemoncompose.NewMacverifyExecutorConfig(&section, 0)
	if len(cfg.Slots) == 0 {
		return macverify.InstallSpec{}, false
	}
	prefix := strings.TrimRight(cfg.Slots[0], "0123456789")
	want := make([]string, len(cfg.Slots))
	for i := range want {
		want[i] = prefix + strconv.Itoa(i+1)
	}
	if prefix == "" || !slices.Equal(slices.Sorted(slices.Values(cfg.Slots)), slices.Sorted(slices.Values(want))) {
		return macverify.InstallSpec{}, false
	}
	spec, err := parseMacverifySpec("check", []string{
		"-root", cfg.Root, "-slots", strconv.Itoa(len(cfg.Slots)), "-slot-prefix", prefix,
		"-port-base", strconv.Itoa(cfg.PortBase),
	}, defaultMacverifyOperator())
	return spec, err == nil
}

func inspectPrelaunchExecutor(spec macverify.InstallSpec) ([]macverify.Finding, error) {
	host, err := macverify.NewSystemHost()
	if err != nil {
		return nil, err
	}
	return macverify.Inspect(spec, host)
}
