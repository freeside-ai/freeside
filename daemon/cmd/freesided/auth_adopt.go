package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

const maxAdoptPromptBytes = 4 << 20

type authAdoptDeps struct {
	observeVolume func(containerBin, exporterImage string) func(context.Context, string) (domain.Digest, error)
	runtime       func(containerBin string) ward.Runtime
	now           func() time.Time
}

func productionAuthAdoptDeps() authAdoptDeps {
	return authAdoptDeps{
		observeVolume: func(bin, image string) func(context.Context, string) (domain.Digest, error) {
			return ward.ObserveSetupTokenVolume(ward.NewCLIRuntime(bin), image, nil)
		},
		runtime: func(bin string) ward.Runtime { return ward.NewCLIRuntime(bin) },
		now:     func() time.Time { return time.Now().UTC() },
	}
}

type authAdoptConfig struct {
	DBPath          string
	ApprovedRecipes digestSetFlag

	AuthIdentityID, ReviewAuthIdentityID              string
	CostOwner, ReviewCostOwner, ShadowReviewCostOwner string

	ClaudeAccount, ContainerBin, ExporterImage                          string
	AuthStoreRoot                                                       string
	SecondAuthIdentityID, SecondCostOwner, SecondClaudeAccount          string
	AntigravityAuthIdentityID, AntigravityCostOwner, AntigravityAccount string
	AntigravityHomeVolume, AntigravityRoute                             string

	ClaudeRoute, CodexRoute, ReviewModel                                string
	ReviewHarness                                                       domain.HarnessClientKind
	TermsBasisDate                                                      string
	PricingRevision, OfferNotAfter                                      string
	ReviewEffort, ShadowReviewEffort                                    domain.EffortLevel
	ShadowReviewModel                                                   string
	PromptPackage, SpecificationPromptPackage, RemediationPromptPackage string
	Writers                                                             map[domain.RoleName]agentbaseline.Selection
	SpecifierEscalatedModel                                             string
	SpecifierEscalatedEffort                                            domain.EffortLevel
	JudgmentModel                                                       string
	JudgmentEffort                                                      domain.EffortLevel
	JudgmentPublicationAuthorPrompt                                     string
	PatchPath                                                           string
	RetireUnadoptable                                                   string
}

type authAdoptStatus string

const (
	authAdoptAdopted     authAdoptStatus = "adopted"
	authAdoptReused      authAdoptStatus = "reused"
	authAdoptUnadoptable authAdoptStatus = "unadoptable"
)

type authAdoptIdentity struct {
	AuthIdentityID domain.AuthIdentityID     `json:"auth_identity_id"`
	Client         domain.HarnessClientKind  `json:"harness_client"`
	Status         authAdoptStatus           `json:"status"`
	EnrollmentID   domain.ClientEnrollmentID `json:"enrollment_id,omitempty"`
	Generation     int                       `json:"generation,omitempty"`
	Reason         string                    `json:"reason,omitempty"`
	Enabled        bool                      `json:"enabled,omitempty"`
	Disabled       bool                      `json:"disabled,omitempty"`
	Retired        bool                      `json:"retired,omitempty"`
	StoppedTasks   []domain.TaskID           `json:"stopped_tasks,omitempty"`
}

type authAdoptReport struct {
	Identities     []authAdoptIdentity `json:"identities"`
	Patch          string              `json:"patch,omitempty"`
	LineupRevision domain.Digest       `json:"lineup_revision,omitempty"`
}

const authAdoptRoute = "/auth/adopt"

func serveAuthAdopt(
	execution executionMode, deps authAdoptDeps,
) func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		if execution != executionDisabled {
			return errors.New("auth adopt: this daemon runs a driver; run freesided execution pause, then rerun it")
		}
		if deps.now == nil {
			deps = productionAuthAdoptDeps()
		}
		return runAuthAdoptCommand(ctx, args, stdout, stderr, deps)
	}
}

func runAuthAdoptCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, deps authAdoptDeps,
) (err error) {
	cfg, err := parseAuthAdoptConfig(args, stderr, deps.now())
	if err != nil {
		return err
	}
	prompts, err := readAdoptPrompts(cfg)
	if err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath,
		store.Options{ApprovedRecipes: cfg.ApprovedRecipes}, storeMigrating)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		if err := requireDaemonAdoptPaths(cfg); err != nil {
			client.Close()
			return err
		}
		return callCommand(ctx, client, authAdoptRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	st := handle.store
	adapters, err := wardstore.New(st)
	if err != nil {
		return err
	}

	claudeID := domain.AuthIdentityID(cfg.AuthIdentityID)
	reviewID := domain.AuthIdentityID(cfg.ReviewAuthIdentityID)
	claudeIdentity, err := adoptableIdentity(ctx, adapters, claudeID, cfg.CostOwner)
	if err != nil {
		return err
	}
	var reviewIdentity domain.AuthIdentity
	if reviewID != claudeID {
		if reviewIdentity, err = adoptableIdentity(ctx, adapters, reviewID, cfg.ReviewCostOwner); err != nil {
			return err
		}
	}
	secondID := domain.AuthIdentityID(cfg.SecondAuthIdentityID)
	var secondIdentity domain.AuthIdentity
	if secondID != "" {
		if secondIdentity, err = adoptableIdentity(ctx, adapters, secondID, cfg.SecondCostOwner); err != nil {
			return err
		}
		if err := refuseSharedVolume(ctx, st, secondIdentity); err != nil {
			return err
		}
	}
	antigravityID := domain.AuthIdentityID(cfg.AntigravityAuthIdentityID)
	var antigravityIdentity domain.AuthIdentity
	if antigravityID != "" {
		if antigravityIdentity, err = antigravityAdoptionIdentity(ctx, adapters, cfg); err != nil {
			return err
		}
		if err := refuseClaimedHomeVolume(ctx, st, antigravityID, cfg.AntigravityHomeVolume); err != nil {
			return err
		}
	}

	shared := func(identity domain.AuthIdentity, client domain.HarnessClientKind, route, owner string) ward.AuthAdoptionConfig {
		return ward.AuthAdoptionConfig{
			Identity:     identity,
			EnrollmentID: domain.ClientEnrollmentID(string(identity.ID) + "/" + string(client)),
			Route:        route, CostOwner: owner,
			Store: adapters.Adoption, AuthStoreLeaser: adapters.Leaser, Now: deps.now,
		}
	}
	reportOut := stdout
	if cfg.PatchPath == "-" {
		reportOut = stderr
	}
	var report authAdoptReport
	claude, claudeErr := ward.AdoptClaudeAuth(ctx, ward.ClaudeAuthAdoptionConfig{
		AuthAdoptionConfig: shared(claudeIdentity, domain.HarnessClientClaudeCode, cfg.ClaudeRoute, cfg.CostOwner),
		AccountBinding:     cfg.ClaudeAccount,
		ObserveVolume:      deps.observeVolume(cfg.ContainerBin, cfg.ExporterImage),
	})
	claudeEntry, err := adoptReportEntry(claudeIdentity, domain.HarnessClientClaudeCode, claude, claudeErr)
	if err != nil {
		return err
	}
	report.Identities = append(report.Identities, claudeEntry)
	if err := retireUnadoptable(ctx, st, cfg, &report.Identities[0], deps.now()); err != nil {
		return errors.Join(err, writeAdoptReport(reportOut, report))
	}

	var codexEnrollment, claudeReviewEnrollment *domain.ClientEnrollment
	adoptReview := func(result ward.AuthAdoptionResult, adoptErr error) (*domain.ClientEnrollment, error) {
		entry, err := adoptReportEntry(reviewIdentity, cfg.ReviewHarness, result, adoptErr)
		if err != nil {
			return nil, errors.Join(err, writeAdoptReport(reportOut, report))
		}
		report.Identities = append(report.Identities, entry)
		if err := retireUnadoptable(ctx, st, cfg, &report.Identities[1], deps.now()); err != nil {
			return nil, errors.Join(err, writeAdoptReport(reportOut, report))
		}
		if adoptErr != nil {
			return nil, nil
		}
		return &result.Enrollment, nil
	}
	switch {
	case reviewID == claudeID && cfg.ReviewHarness == domain.HarnessClientClaudeCode:
		if claudeErr == nil {
			claudeReviewEnrollment = &claude.Enrollment
		}
	case reviewID == claudeID:
	case cfg.ReviewHarness == domain.HarnessClientClaudeCode:
		review, reviewErr := ward.AdoptClaudeAuth(ctx, ward.ClaudeAuthAdoptionConfig{
			AuthAdoptionConfig: shared(reviewIdentity, domain.HarnessClientClaudeCode, cfg.ClaudeRoute, cfg.ReviewCostOwner),
			ObserveVolume:      deps.observeVolume(cfg.ContainerBin, cfg.ExporterImage),
		})
		if claudeReviewEnrollment, err = adoptReview(review, reviewErr); err != nil {
			return err
		}
	default:
		codex, codexErr := ward.AdoptCodexAuth(ctx, ward.CodexAuthAdoptionConfig{
			AuthAdoptionConfig: shared(reviewIdentity, domain.HarnessClientCodexCLI, cfg.CodexRoute, cfg.ReviewCostOwner),
			AuthStoreRoot:      cfg.AuthStoreRoot,
		})
		if codexEnrollment, err = adoptReview(codex, codexErr); err != nil {
			return err
		}
	}
	if codexEnrollment != nil || claudeReviewEnrollment != nil {
		prompts[domain.RoleReviewer] = reviewPrompt()
	}
	var secondEnrollment *domain.ClientEnrollment
	var secondErr error
	if secondID != "" {
		var second ward.AuthAdoptionResult
		second, secondErr = ward.AdoptClaudeAuth(ctx, ward.ClaudeAuthAdoptionConfig{
			AuthAdoptionConfig: shared(secondIdentity, domain.HarnessClientClaudeCode, cfg.ClaudeRoute, cfg.SecondCostOwner),
			AccountBinding:     cfg.SecondClaudeAccount,
			ObserveVolume:      deps.observeVolume(cfg.ContainerBin, cfg.ExporterImage),
		})
		entry, err := adoptReportEntry(secondIdentity, domain.HarnessClientClaudeCode, second, secondErr)
		if err != nil {
			return errors.Join(err, writeAdoptReport(reportOut, report))
		}
		report.Identities = append(report.Identities, entry)
		if secondErr == nil {
			secondEnrollment = &second.Enrollment
		}
	}
	var antigravityErr error
	if antigravityID != "" {
		var antigravity ward.AuthAdoptionResult
		antigravity, antigravityErr = ward.AdoptAntigravityAuth(ctx, ward.AntigravityAuthAdoptionConfig{
			AuthAdoptionConfig: shared(antigravityIdentity, domain.HarnessClientAntigravityCLI,
				cfg.AntigravityRoute, cfg.AntigravityCostOwner),
			AccountBinding: cfg.AntigravityAccount, Volume: cfg.AntigravityHomeVolume,
			Runtime: deps.runtime(cfg.ContainerBin), SignIns: adapters.Antigravity,
		})
		entry, err := adoptReportEntry(antigravityIdentity, domain.HarnessClientAntigravityCLI, antigravity, antigravityErr)
		if err != nil {
			return errors.Join(err, writeAdoptReport(reportOut, report))
		}
		report.Identities = append(report.Identities, entry)
	}
	if claudeErr != nil {
		return errors.Join(
			writeAdoptReport(reportOut, report),
			fmt.Errorf("auth identity %s is unadoptable, so no tree patch was emitted", claudeID),
		)
	}
	if secondErr != nil {
		return errors.Join(
			writeAdoptReport(reportOut, report),
			fmt.Errorf("auth identity %s is unadoptable, so no tree patch was emitted", secondID),
		)
	}
	if antigravityErr != nil {
		return errors.Join(
			writeAdoptReport(reportOut, report),
			fmt.Errorf("auth identity %s is unadoptable, so no tree patch was emitted", antigravityID),
		)
	}

	var specifierEscalated *agentbaseline.Selection
	if cfg.SpecifierEscalatedModel != "" {
		specifierEscalated = &agentbaseline.Selection{
			Model: cfg.SpecifierEscalatedModel, Effort: cfg.SpecifierEscalatedEffort,
		}
	}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: claude.Enrollment, CodexEnrollment: codexEnrollment,
		ClaudeReviewEnrollment: claudeReviewEnrollment,
		SecondClaudeEnrollment: secondEnrollment,
		ReviewModel:            cfg.ReviewModel, ReviewEffort: cfg.ReviewEffort,
		ShadowReviewModel: cfg.ShadowReviewModel, ShadowReviewEffort: cfg.ShadowReviewEffort,
		Writers: cfg.Writers, SpecifierEscalated: specifierEscalated,
		JudgmentModel: cfg.JudgmentModel, JudgmentEffort: cfg.JudgmentEffort,
		TermsBasisDate: cfg.TermsBasisDate, Prompts: prompts,
	})
	if err != nil {
		return err
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		return err
	}
	if report.LineupRevision, err = agenttree.Revision(files); err != nil {
		return err
	}
	patch, err := agenttree.Patch(agenttree.Files{}, files)
	if err != nil {
		return err
	}
	if cfg.PatchPath == "-" {
		report.Patch = "stdout"
		if _, err := stdout.Write(patch); err != nil {
			return fmt.Errorf("write tree patch: %w", err)
		}
		return writeAdoptReport(reportOut, report)
	}
	if err := os.WriteFile(cfg.PatchPath, patch, 0o600); err != nil {
		return fmt.Errorf("write tree patch: %w", err)
	}
	report.Patch = cfg.PatchPath
	return writeAdoptReport(reportOut, report)
}

func requireDaemonAdoptPaths(cfg authAdoptConfig) error {
	if cfg.PatchPath == "-" {
		return errors.New("auth adopt through the running daemon: pass -patch <absolute file path>")
	}
	for _, path := range []struct{ flag, value string }{
		{"patch", cfg.PatchPath},
		{"prompt-package", cfg.PromptPackage},
		{"specification-prompt-package", cfg.SpecificationPromptPackage},
		{"remediation-prompt-package", cfg.RemediationPromptPackage},
		{"judgment-publication-author-prompt", cfg.JudgmentPublicationAuthorPrompt},
		{"auth-store-root", cfg.AuthStoreRoot},
	} {
		if path.value != "" && !filepath.IsAbs(path.value) {
			return fmt.Errorf("auth adopt through the running daemon: -%s must be an absolute path", path.flag)
		}
	}
	return nil
}

func writeAdoptReport(out io.Writer, report authAdoptReport) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("write adoption report: %w", err)
	}
	return nil
}

func retireUnadoptable(
	ctx context.Context, st *store.Store, cfg authAdoptConfig, entry *authAdoptIdentity, now time.Time,
) error {
	if cfg.RetireUnadoptable == "" || string(entry.AuthIdentityID) != cfg.RetireUnadoptable {
		return nil
	}
	if entry.Status != authAdoptUnadoptable {
		return fmt.Errorf("auth identity %s is %s, and -retire-unadoptable retires only an unadoptable identity",
			entry.AuthIdentityID, entry.Status)
	}
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		identity, err := tx.GetAuthIdentity(ctx, entry.AuthIdentityID)
		if err != nil || !identity.Enabled {
			return err
		}
		identity.Enabled = false
		return tx.RecordAuthIdentity(ctx, identity, now)
	})
	if err != nil {
		return fmt.Errorf("retire auth identity %s: %w", entry.AuthIdentityID, err)
	}
	entry.Retired = true
	entry.StoppedTasks, err = stopRetiredTasks(ctx, st, entry.AuthIdentityID, now)
	if err != nil {
		return fmt.Errorf("retire auth identity %s: %w", entry.AuthIdentityID, err)
	}
	return nil
}

func refuseSharedVolume(ctx context.Context, st *store.Store, identity domain.AuthIdentity) error {
	volume := identity.Interim.AuthStoreVolume
	if volume == "" {
		return nil
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, other := range identities {
			if other.ID != identity.ID && other.Enabled && other.Interim.AuthStoreVolume == volume {
				return fmt.Errorf("auth identity %s records the volume auth identity %s does", identity.ID, other.ID)
			}
		}
		return nil
	})
}

func refuseClaimedHomeVolume(
	ctx context.Context, st *store.Store, identity domain.AuthIdentityID, volume string,
) error {
	return st.Read(ctx, func(tx *store.ReadTx) error {
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, other := range identities {
			if other.ID == identity {
				continue
			}
			if other.Interim.AuthStoreVolume == volume {
				return fmt.Errorf("auth identity %s records volume %s, so it can't be an Antigravity home", other.ID, volume)
			}
			enrollments, err := tx.ListClientEnrollments(ctx, other.ID)
			if err != nil {
				return err
			}
			for _, enrollment := range enrollments {
				generations, err := tx.CurrentEnrollmentGenerations(ctx, enrollment.ID)
				if err != nil {
					return err
				}
				if slices.ContainsFunc(generations, func(current domain.EnrollmentGeneration) bool {
					return current.AuthStoreVolume == volume
				}) {
					return fmt.Errorf("client enrollment %s stores its credential in volume %s, "+
						"so it can't be an Antigravity home", enrollment.ID, volume)
				}
			}
		}
		return nil
	})
}

func antigravityAdoptionIdentity(
	ctx context.Context, adapters *wardstore.Adapters, cfg authAdoptConfig,
) (domain.AuthIdentity, error) {
	id := domain.AuthIdentityID(cfg.AntigravityAuthIdentityID)
	identity, err := adoptableIdentity(ctx, adapters, id, cfg.AntigravityCostOwner)
	if errors.Is(err, store.ErrNotFound) {
		return domain.AuthIdentity{
			ID: id, Provider: domain.AuthProviderGoogle, AuthStoreMutationLease: true,
			Enabled: true, CostOwner: cfg.AntigravityCostOwner,
		}, nil
	}
	return identity, err
}

func adoptableIdentity(
	ctx context.Context, adapters *wardstore.Adapters, id domain.AuthIdentityID, costOwner string,
) (domain.AuthIdentity, error) {
	identity, err := adapters.Leaser.GetIdentity(ctx, id)
	if err != nil {
		return domain.AuthIdentity{}, err
	}
	if identity.CostOwner != "" && identity.CostOwner != costOwner {
		return domain.AuthIdentity{}, fmt.Errorf("auth identity %s has cost owner %q, not %q",
			id, identity.CostOwner, costOwner)
	}
	return identity, nil
}

func adoptReportEntry(
	identity domain.AuthIdentity, client domain.HarnessClientKind, result ward.AuthAdoptionResult, err error,
) (authAdoptIdentity, error) {
	entry := authAdoptIdentity{AuthIdentityID: identity.ID, Client: client}
	switch {
	case errors.Is(err, ward.ErrUnadoptable):
		entry.Status, entry.Reason = authAdoptUnadoptable, err.Error()
		return entry, nil
	case err != nil:
		return authAdoptIdentity{}, err
	}
	entry.Status = authAdoptAdopted
	if result.Reused {
		entry.Status = authAdoptReused
	}
	entry.EnrollmentID, entry.Generation = result.Enrollment.ID, result.Generation.Ordinal
	entry.Enabled = !result.Reused && !identity.Enabled
	entry.Disabled = result.Reused && !identity.Enabled
	return entry, nil
}

func readAdoptPrompts(cfg authAdoptConfig) (map[domain.RoleName]agentbaseline.Prompt, error) {
	prompts := map[domain.RoleName]agentbaseline.Prompt{}
	for _, entry := range []struct {
		role       domain.RoleName
		flag, path string
	}{
		{domain.RoleSpecifier, "specification-prompt-package", cfg.SpecificationPromptPackage},
		{domain.RoleImplementer, "prompt-package", cfg.PromptPackage},
		{domain.RoleRemediator, "remediation-prompt-package", cfg.RemediationPromptPackage},
	} {
		body, err := readBoundedFile(entry.path, maxAdoptPromptBytes)
		if err != nil {
			return nil, fmt.Errorf("-%s: %w", entry.flag, err)
		}
		prompts[entry.role] = agentbaseline.Prompt{
			Name: string(entry.role), Digest: domain.Digest(contentaddr.Sum(body)),
		}
	}
	if cfg.ShadowReviewCostOwner != "" {
		prompts[domain.RoleShadowReviewer] = reviewPrompt()
	}
	if cfg.JudgmentModel == "" {
		return prompts, nil
	}
	for _, role := range agentbaseline.JudgmentRoles() {
		prompt, ok := inference.CodeOwnedRolePrompt(role)
		if !ok {
			continue
		}
		prompts[role] = agentbaseline.Prompt{Name: prompt.Name, Digest: prompt.Digest}
	}
	if cfg.JudgmentPublicationAuthorPrompt != "" {
		body, err := daemoncompose.ReadJudgmentPrompt(cfg.JudgmentPublicationAuthorPrompt)
		if err != nil {
			return nil, fmt.Errorf("-judgment-publication-author-prompt: %w", err)
		}
		prompt := inference.OperatorRolePrompt(domain.RolePublicationAuthor, body)
		prompts[domain.RolePublicationAuthor] = agentbaseline.Prompt{Name: prompt.Name, Digest: prompt.Digest}
	}
	return prompts, nil
}

func reviewPrompt() agentbaseline.Prompt {
	name, digest := reviewjournal.ProductionReviewPromptIdentity()
	return agentbaseline.Prompt{Name: name, Digest: digest}
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path) //nolint:gosec // G304: the operator names the prompt file to digest
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit || len(body) == 0 {
		return nil, fmt.Errorf("%s is empty or larger than %d bytes", path, limit)
	}
	return body, nil
}

func parseAuthAdoptConfig(args []string, stderr io.Writer, now time.Time) (authAdoptConfig, error) {
	cfg := authAdoptConfig{
		ApprovedRecipes: digestSetFlag{},
		Writers:         make(map[domain.RoleName]agentbaseline.Selection, len(agentbaseline.WriterRoles)),
	}
	flags := flag.NewFlagSet("freesided auth adopt", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.Var(&cfg.ApprovedRecipes, "approved-recipe", "approved verification-recipe digest (repeatable)")
	flags.StringVar(&cfg.AuthIdentityID, "auth-identity", "",
		"the flag-era -auth-identity: the Claude identity tasks ran under (required)")
	flags.StringVar(&cfg.ReviewAuthIdentityID, "review-auth-identity", "",
		"the flag-era -review-auth-identity: the review identity (required)")
	flags.StringVar(&cfg.CostOwner, "cost-owner", "", "who pays for the implementation identity's usage (required)")
	flags.StringVar(&cfg.ReviewCostOwner, "review-cost-owner", "", "the flag-era -review-cost-owner (required)")
	flags.StringVar(&cfg.ShadowReviewCostOwner, "shadow-review-cost-owner", "",
		"the flag-era -shadow-review-cost-owner; set exactly while the shadow arm is on")
	flags.StringVar(&cfg.ClaudeAccount, "claude-account", "",
		"operator-attested subscription account the Claude setup token belongs to")
	flags.StringVar(&cfg.SecondAuthIdentityID, "second-auth-identity", "",
		"a second Claude writer identity, adopted over its own volume (optional; set with -second-cost-owner and -second-claude-account)")
	flags.StringVar(&cfg.SecondCostOwner, "second-cost-owner", "",
		"who pays for the second writer identity's usage; set with -second-auth-identity")
	flags.StringVar(&cfg.SecondClaudeAccount, "second-claude-account", "",
		"operator-attested subscription account the second identity's setup token belongs to; set with -second-auth-identity")
	flags.StringVar(&cfg.AntigravityAuthIdentityID, "antigravity-auth-identity", "",
		"a new Google identity to adopt an Antigravity home under (optional; set with the other -antigravity- flags)")
	flags.StringVar(&cfg.AntigravityCostOwner, "antigravity-cost-owner", "",
		"who pays for the Antigravity identity's usage; set with -antigravity-auth-identity")
	flags.StringVar(&cfg.AntigravityAccount, "antigravity-account", "",
		"operator's label for the Google account signed in on the home; set with -antigravity-auth-identity")
	flags.StringVar(&cfg.AntigravityHomeVolume, "antigravity-home-volume", "",
		"existing Antigravity home volume, already signed in; set with -antigravity-auth-identity")
	flags.StringVar(&cfg.AntigravityRoute, "antigravity-route", "",
		"route fragment id the Antigravity sign-in is valid for; set with -antigravity-auth-identity")
	flags.StringVar(&cfg.ContainerBin, "container-bin", "container", "Apple container CLI path")
	flags.StringVar(&cfg.ExporterImage, "exporter-image", "", "digest-pinned exporter image (required)")
	flags.StringVar(&cfg.AuthStoreRoot, "auth-store-root", "",
		"private root containing the review identity's live Codex auth store")
	flags.StringVar(&cfg.ClaudeRoute, "claude-route", agentbaseline.DefaultClaudeRoute, "route name for the Claude enrollment")
	flags.StringVar(&cfg.CodexRoute, "codex-route", agentbaseline.DefaultCodexRoute, "route name for the Codex enrollment")
	for _, role := range agentbaseline.WriterRoles {
		flags.Func(string(role)+"-model",
			fmt.Sprintf("exact Claude model id the %s's line names (required)", role),
			func(model string) error {
				selection := cfg.Writers[role]
				selection.Model = model
				cfg.Writers[role] = selection
				return nil
			})
		flags.Func(string(role)+"-effort",
			fmt.Sprintf("effort the %s asks, one of %v (required)", role, explicitEfforts),
			func(effort string) error {
				selection := cfg.Writers[role]
				selection.Effort = domain.EffortLevel(effort)
				cfg.Writers[role] = selection
				return nil
			})
	}
	flags.StringVar(&cfg.SpecifierEscalatedModel, "specifier-escalated-model", "",
		"exact Claude model id the specifier's escalated line names "+
			"(optional; set with -specifier-escalated-effort)")
	flags.StringVar((*string)(&cfg.SpecifierEscalatedEffort), "specifier-escalated-effort", "",
		fmt.Sprintf("effort the specifier's escalated counterpart asks, one of %v; set with -specifier-escalated-model",
			explicitEfforts))
	flags.StringVar((*string)(&cfg.ReviewHarness), "review-harness", string(domain.HarnessClientCodexCLI),
		"harness the reviewer runs: codex_cli adopts the review identity's Codex store, "+
			"claude_code its setup-token volume")
	flags.StringVar(&cfg.ReviewModel, "review-model", "",
		"model the reviewer line names: a Codex model, or the exact Claude model id under -review-harness claude_code")
	flags.StringVar((*string)(&cfg.ReviewEffort), "review-effort", "",
		fmt.Sprintf("effort the reviewer asks, one of %v", explicitEfforts))
	flags.StringVar(&cfg.ShadowReviewModel, "shadow-review-model", "",
		"exact Claude model id the shadow reviewer line names; set exactly while the shadow arm is on")
	flags.StringVar((*string)(&cfg.ShadowReviewEffort), "shadow-review-effort", "",
		fmt.Sprintf("effort the shadow reviewer asks, one of %v; set exactly while the shadow arm is on", explicitEfforts))
	flags.StringVar(&cfg.TermsBasisDate, "terms-basis-date", now.Format(time.DateOnly),
		"date of the operator's terms basis for both routes")
	flags.StringVar(&cfg.PricingRevision, "pricing-revision", "", "ignored: the tree carries no offers (#2599)")
	flags.StringVar(&cfg.OfferNotAfter, "offer-not-after", "", "ignored: the tree carries no offers (#2599)")
	flags.StringVar(&cfg.PromptPackage, "prompt-package", "", "the daemon's -prompt-package (required)")
	flags.StringVar(&cfg.SpecificationPromptPackage, "specification-prompt-package", "",
		"the daemon's -specification-prompt-package (required)")
	flags.StringVar(&cfg.RemediationPromptPackage, "remediation-prompt-package", "",
		"the daemon's -remediation-prompt-package (required)")
	flags.StringVar(&cfg.JudgmentModel, "judgment-model", "",
		"exact Claude model id every judgment line names and every judgment call launches with "+
			"(optional; without it the patch has no judgment lines)")
	flags.StringVar((*string)(&cfg.JudgmentEffort), "judgment-effort", "",
		fmt.Sprintf("effort every judgment call asks, one of %v; set exactly with -judgment-model", explicitEfforts))
	flags.StringVar(&cfg.JudgmentPublicationAuthorPrompt, "judgment-publication-author-prompt", "",
		"the daemon's -judgment-publication-author-prompt (optional, and needs -judgment-model; "+
			"without it the publication author gets no line)")
	flags.StringVar(&cfg.RetireUnadoptable, "retire-unadoptable", "",
		"identity to retire if this run reports it unadoptable: disable it and stop the open tasks it owns")
	flags.StringVar(&cfg.PatchPath, "patch", "-", "file to write the tree patch to, outside any checkout; - is stdout")
	if err := flags.Parse(args); err != nil {
		return authAdoptConfig{}, err
	}
	if flags.NArg() != 0 {
		return authAdoptConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	for _, required := range []struct{ name, value string }{
		{"db", cfg.DBPath},
		{"auth-identity", cfg.AuthIdentityID},
		{"review-auth-identity", cfg.ReviewAuthIdentityID},
		{"cost-owner", cfg.CostOwner},
		{"review-cost-owner", cfg.ReviewCostOwner},
		{"exporter-image", cfg.ExporterImage},
		{"prompt-package", cfg.PromptPackage},
		{"specification-prompt-package", cfg.SpecificationPromptPackage},
		{"remediation-prompt-package", cfg.RemediationPromptPackage},
	} {
		if required.value == "" {
			return authAdoptConfig{}, fmt.Errorf("-%s is required", required.name)
		}
	}
	oneIdentity := cfg.AuthIdentityID == cfg.ReviewAuthIdentityID
	if oneIdentity && cfg.ReviewCostOwner != cfg.CostOwner {
		return authAdoptConfig{}, errors.New(
			"-auth-identity and -review-auth-identity name one identity, so -review-cost-owner must equal -cost-owner")
	}
	if cfg.ShadowReviewCostOwner != "" && cfg.ShadowReviewCostOwner != cfg.CostOwner {
		return authAdoptConfig{}, errors.New(
			"-shadow-review-cost-owner must equal -cost-owner: the shadow arm runs under the implementation identity")
	}
	if err := validateReviewHarness(cfg, oneIdentity); err != nil {
		return authAdoptConfig{}, err
	}
	if err := validateAntigravityAdoption(cfg); err != nil {
		return authAdoptConfig{}, err
	}
	if err := validateSecondWriter(cfg); err != nil {
		return authAdoptConfig{}, err
	}
	if err := validateWriterSelections(cfg.Writers); err != nil {
		return authAdoptConfig{}, err
	}
	if err := validateSpecifierEscalatedSelection(
		cfg.SpecifierEscalatedModel, cfg.SpecifierEscalatedEffort, cfg.Writers[domain.RoleSpecifier],
	); err != nil {
		return authAdoptConfig{}, err
	}
	if cfg.ReviewEffort != "" {
		if err := validateExplicitEffort("review-effort", cfg.ReviewEffort); err != nil {
			return authAdoptConfig{}, err
		}
	}
	if cfg.ReviewModel != "" && !daemoncompose.ValidReviewLaunchModel(cfg.ReviewModel) {
		return authAdoptConfig{}, errors.New("-review-model cannot be passed to the review launch as one argument")
	}
	if err := validateShadowReviewSelection(cfg); err != nil {
		return authAdoptConfig{}, err
	}
	if !inference.ValidLaunchValue(cfg.JudgmentModel) {
		return authAdoptConfig{}, errors.New(
			"-judgment-model cannot be passed to a launch as one option value")
	}
	if cfg.JudgmentModel == domain.ClaudeCodeNativeDefaultRouteModelID {
		return authAdoptConfig{}, fmt.Errorf(
			"-judgment-model %s names no model: give the exact Claude model id", cfg.JudgmentModel)
	}
	if (cfg.JudgmentModel == "") != (cfg.JudgmentEffort == "") {
		return authAdoptConfig{}, errors.New(
			"-judgment-model and -judgment-effort are set together: a judgment call launches with both")
	}
	if cfg.JudgmentEffort != "" {
		if err := validateExplicitEffort("judgment-effort", cfg.JudgmentEffort); err != nil {
			return authAdoptConfig{}, err
		}
	}
	if cfg.JudgmentPublicationAuthorPrompt != "" && cfg.JudgmentModel == "" {
		return authAdoptConfig{}, errors.New(
			"-judgment-publication-author-prompt needs -judgment-model: without a model the patch has no judgment lines")
	}
	if cfg.RetireUnadoptable != "" && cfg.RetireUnadoptable != cfg.AuthIdentityID &&
		cfg.RetireUnadoptable != cfg.ReviewAuthIdentityID {
		return authAdoptConfig{}, errors.New(
			"-retire-unadoptable must name the -auth-identity or the -review-auth-identity")
	}
	if cfg.PatchPath != "-" {
		if err := refusePatchInsideCheckout(cfg.PatchPath); err != nil {
			return authAdoptConfig{}, err
		}
	}
	return cfg, nil
}

func validateReviewHarness(cfg authAdoptConfig, oneIdentity bool) error {
	switch cfg.ReviewHarness {
	case domain.HarnessClientCodexCLI:
		if !oneIdentity && (cfg.AuthStoreRoot == "" || cfg.ReviewModel == "" || cfg.ReviewEffort == "") {
			return errors.New(
				"-auth-store-root, -review-model, and -review-effort are required to adopt the review identity")
		}
		return nil
	case domain.HarnessClientClaudeCode:
		if cfg.AuthStoreRoot != "" {
			return errors.New(
				"-auth-store-root names a Codex store: a claude_code reviewer adopts its identity's setup-token volume")
		}
		if cfg.ReviewModel == "" || cfg.ReviewEffort == "" {
			return errors.New("-review-model and -review-effort are required for a claude_code reviewer")
		}
		if cfg.ReviewModel == domain.ClaudeCodeNativeDefaultRouteModelID {
			return fmt.Errorf("-review-model %s names no model: give the exact Claude model id", cfg.ReviewModel)
		}
		return nil
	case domain.HarnessClientAntigravityCLI:
	}
	return fmt.Errorf("-review-harness %q is not codex_cli or claude_code", cfg.ReviewHarness)
}

func validateSecondWriter(cfg authAdoptConfig) error {
	set := 0
	for _, value := range []string{cfg.SecondAuthIdentityID, cfg.SecondCostOwner, cfg.SecondClaudeAccount} {
		if value != "" {
			set++
		}
	}
	switch {
	case set == 0:
		return nil
	case set != 3:
		return errors.New("-second-auth-identity, -second-cost-owner, and -second-claude-account are set together or not at all")
	case cfg.SecondAuthIdentityID == cfg.AuthIdentityID:
		return errors.New("-second-auth-identity must differ from -auth-identity")
	case cfg.SecondAuthIdentityID == cfg.ReviewAuthIdentityID:
		return errors.New("-second-auth-identity must differ from -review-auth-identity")
	case cfg.SecondClaudeAccount == cfg.ClaudeAccount:
		return errors.New("-second-claude-account must differ from -claude-account")
	}
	return nil
}

func validateAntigravityAdoption(cfg authAdoptConfig) error {
	values := []string{
		cfg.AntigravityAuthIdentityID, cfg.AntigravityCostOwner, cfg.AntigravityAccount,
		cfg.AntigravityHomeVolume, cfg.AntigravityRoute,
	}
	set := 0
	for _, value := range values {
		if value != "" {
			set++
		}
	}
	switch {
	case set == 0:
		return nil
	case set != len(values):
		return errors.New("-antigravity-auth-identity, -antigravity-cost-owner, -antigravity-account, " +
			"-antigravity-home-volume, and -antigravity-route are set together or not at all")
	case slices.Contains([]string{cfg.AuthIdentityID, cfg.ReviewAuthIdentityID, cfg.SecondAuthIdentityID},
		cfg.AntigravityAuthIdentityID):
		return errors.New("-antigravity-auth-identity must differ from every other identity flag")
	}
	return nil
}

var explicitEfforts = slices.DeleteFunc(slices.Clone(domain.AllEffortLevels), func(effort domain.EffortLevel) bool {
	return effort == domain.EffortHarnessDefault
})

func validateExplicitEffort(flagName string, effort domain.EffortLevel) error {
	if !slices.Contains(explicitEfforts, effort) {
		return fmt.Errorf("-%s %q is not an effort a launch can pass: give one of %v",
			flagName, effort, explicitEfforts)
	}
	return nil
}

func validateWriterSelections(writers map[domain.RoleName]agentbaseline.Selection) error {
	for _, role := range agentbaseline.WriterRoles {
		selection := writers[role]
		if selection.Model == "" {
			return fmt.Errorf("-%s-model is required", role)
		}
		if selection.Effort == "" {
			return fmt.Errorf("-%s-effort is required", role)
		}
		if selection.Model == domain.ClaudeCodeNativeDefaultRouteModelID {
			return fmt.Errorf("-%s-model %s names no model: give the exact Claude model id", role, selection.Model)
		}
		if !validClaudeLaunchModel(selection.Model) {
			return fmt.Errorf("-%s-model cannot be passed to the writer launch as one option value", role)
		}
		if err := validateExplicitEffort(string(role)+"-effort", selection.Effort); err != nil {
			return err
		}
	}
	return nil
}

func validateSpecifierEscalatedSelection(
	model string, effort domain.EffortLevel, specifier agentbaseline.Selection,
) error {
	if model == "" && effort == "" {
		return nil
	}
	if model == "" || effort == "" {
		return errors.New("-specifier-escalated-model and -specifier-escalated-effort are set together or not at all")
	}
	if err := validateExplicitEffort("specifier-escalated-effort", effort); err != nil {
		return err
	}
	if model == domain.ClaudeCodeNativeDefaultRouteModelID {
		return fmt.Errorf("-specifier-escalated-model %s names no model: give the exact Claude model id", model)
	}
	if !validClaudeLaunchModel(model) {
		return errors.New("-specifier-escalated-model cannot be passed to the writer launch as one option value")
	}
	if (agentbaseline.Selection{Model: model, Effort: effort}) == specifier {
		return errors.New(
			"-specifier-escalated-model and -specifier-escalated-effort equal the specifier's own: escalation would change nothing")
	}
	return nil
}

func validClaudeLaunchModel(model string) bool {
	return inference.ValidLaunchValue(model) && !strings.Contains(model, ",")
}

func validateShadowReviewSelection(cfg authAdoptConfig) error {
	if cfg.ShadowReviewCostOwner == "" {
		if cfg.ShadowReviewModel != "" || cfg.ShadowReviewEffort != "" {
			return errors.New(
				"-shadow-review-model and -shadow-review-effort need -shadow-review-cost-owner: without it the patch has no shadow reviewer")
		}
		return nil
	}
	if cfg.ShadowReviewModel == "" || cfg.ShadowReviewEffort == "" {
		return errors.New(
			"-shadow-review-model and -shadow-review-effort are required with -shadow-review-cost-owner")
	}
	if err := validateExplicitEffort("shadow-review-effort", cfg.ShadowReviewEffort); err != nil {
		return err
	}
	if cfg.ShadowReviewModel == domain.ClaudeCodeNativeDefaultRouteModelID {
		return fmt.Errorf("-shadow-review-model %s names no model: give the exact Claude model id", cfg.ShadowReviewModel)
	}
	if !daemoncompose.ValidReviewLaunchModel(cfg.ShadowReviewModel) {
		return errors.New("-shadow-review-model cannot be passed to the review launch as one argument")
	}
	return nil
}

func refusePatchInsideCheckout(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("-patch: %w", err)
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return fmt.Errorf("-patch %s is inside the checkout at %s; write it outside any checkout", path, dir)
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}
