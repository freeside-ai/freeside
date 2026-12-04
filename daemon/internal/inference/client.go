package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// Config binds the inference boundary once at daemon composition.
type Config struct {
	Logger     *slog.Logger
	StatePath  string
	AnchorPath string
	// Roles resolves each call's role through the lineup. Nil is the
	// explicit inference-down state: every call returns its site fallback.
	Roles RoleSource
	// Health hears which roles could not be admitted. Nil reports nothing.
	Health   HealthReporter
	Sites    []Site
	Advisory AdvisoryWriter
	Now      func() time.Time
}

// AdvisoryWriter deliberately exposes only the append boundary. Inference
// code cannot read advisory output back into a later policy-affecting call.
type AdvisoryWriter interface {
	Append(context.Context, advisory.Entry) error
	Prune(context.Context) error
}

// Client validates and accounts every daemon-side inference call.
type Client struct {
	logger     *slog.Logger
	roles      RoleSource
	health     HealthReporter
	callLaunch domain.CallLaunch
	sites      map[string]Site
	siteRoles  map[string]domain.RoleName
	ledger     *ledger
	advisory   AdvisoryWriter
	now        func() time.Time
	slots      *callSlots
}

// New constructs a client. A nil RoleSource, or a resolved role with a nil
// Driver, is permitted and represents the explicit inference-down state;
// every such call returns its site fallback.
func New(cfg Config) (*Client, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.AnchorPath == "" && cfg.StatePath != "" {
		cfg.AnchorPath = cfg.StatePath + ".anchor"
	}
	if cfg.Advisory == nil {
		return nil, errors.New("invalid inference composition")
	}
	callLaunch, err := domain.NewCallLaunch()
	if err != nil {
		return nil, err
	}
	sites := make(map[string]Site, len(cfg.Sites))
	siteRoles := make(map[string]domain.RoleName, len(cfg.Sites))
	var sharedBudget *Budget
	for _, site := range cfg.Sites {
		if err := site.validate(); err != nil || sites[site.ID].ID != "" {
			return nil, errors.New("invalid inference site registry")
		}
		// Every site belongs to exactly one role (plan §5.13); a site no
		// role names has no line to look up and cannot be registered.
		role, ok := domain.RoleForSite(site.ID)
		if !ok {
			return nil, errors.New("invalid inference site registry")
		}
		siteRoles[site.ID] = role
		if sharedBudget == nil {
			budget := site.Budget
			sharedBudget = &budget
		} else if site.Budget.Window != sharedBudget.Window ||
			site.Budget.Project != sharedBudget.Project || site.Budget.Global != sharedBudget.Global ||
			site.Budget.MaxCallsPerRoot != sharedBudget.MaxCallsPerRoot ||
			site.Budget.MaxStarvationPerRoot != sharedBudget.MaxStarvationPerRoot {
			return nil, errors.New("inference sites disagree on shared cumulative budgets")
		}
		site.Fields = append([]FieldPolicy(nil), site.Fields...)
		if site.Annotation != nil {
			annotation := *site.Annotation
			annotation.Materiality = append([]string(nil), annotation.Materiality...)
			annotation.Confidence = append([]string(nil), annotation.Confidence...)
			annotation.ReducesWork = append([]AnnotationOutput(nil), annotation.ReducesWork...)
			annotation.SeverityMappings = append([]SeverityMapping(nil), annotation.SeverityMappings...)
			annotation.NormalizedSeverityCeilings = append(
				[]SeverityCeiling(nil), annotation.NormalizedSeverityCeilings...,
			)
			annotation.SecondAdjudicationRules = append([]SecondAdjudicationRule(nil), annotation.SecondAdjudicationRules...)
			site.Annotation = &annotation
		}
		if site.Adjudication != nil {
			adjudication := *site.Adjudication
			adjudication.GoalRelationships = append([]string(nil), adjudication.GoalRelationships...)
			adjudication.ProposedCompatibilities = append(
				[]string(nil), adjudication.ProposedCompatibilities...,
			)
			adjudication.Routes = append([]string(nil), adjudication.Routes...)
			adjudication.Rows = make([]AdjudicationRow, len(adjudication.Rows))
			for index, row := range site.Adjudication.Rows {
				adjudication.Rows[index] = row
				if row.ProposedCompatibility != nil {
					compatibility := *row.ProposedCompatibility
					adjudication.Rows[index].ProposedCompatibility = &compatibility
				}
			}
			adjudication.Confidence = append([]string(nil), adjudication.Confidence...)
			adjudication.ReducesWork = append([]string(nil), adjudication.ReducesWork...)
			adjudication.SeverityMappings = append(
				[]SeverityMapping(nil), adjudication.SeverityMappings...,
			)
			adjudication.NormalizedSeverityCeilings = append(
				[]SeverityCeiling(nil), adjudication.NormalizedSeverityCeilings...,
			)
			adjudication.SecondAdjudicationRules = append(
				[]SecondAdjudicationRule(nil), adjudication.SecondAdjudicationRules...,
			)
			site.Adjudication = &adjudication
		}
		if site.DriftAudit != nil {
			driftAudit := *site.DriftAudit
			driftAudit.Verdicts = append([]string(nil), driftAudit.Verdicts...)
			driftAudit.Confidence = append([]string(nil), driftAudit.Confidence...)
			driftAudit.ReducesWork = append([]string(nil), driftAudit.ReducesWork...)
			driftAudit.SeverityMappings = append([]SeverityMapping(nil), driftAudit.SeverityMappings...)
			driftAudit.NormalizedSeverityCeilings = append(
				[]SeverityCeiling(nil), driftAudit.NormalizedSeverityCeilings...,
			)
			driftAudit.SecondAdjudicationRules = append(
				[]SecondAdjudicationRule(nil), driftAudit.SecondAdjudicationRules...,
			)
			site.DriftAudit = &driftAudit
		}
		sites[site.ID] = site
	}
	ledger, err := openLedger(cfg.StatePath, cfg.AnchorPath, cfg.Now)
	if err != nil {
		return nil, err
	}
	if cause := ledger.disabledCause(); cause != nil {
		cfg.Logger.Warn("inference ledger disabled; every judgment call returns its fail-safe", "error", cause)
	}
	return &Client{
		logger: cfg.Logger,
		roles:  cfg.Roles, health: cfg.Health, callLaunch: callLaunch,
		sites: sites, siteRoles: siteRoles, ledger: ledger, advisory: cfg.Advisory,
		now: cfg.Now, slots: newCallSlots(),
	}, nil
}

// SupportsSite reports whether the composition registered siteID. Callers use
// it to keep optional inference sites fail-safe when a narrower registry is
// deliberately composed.
func (c *Client) SupportsSite(siteID string) bool {
	if c == nil {
		return false
	}
	_, ok := c.sites[siteID]
	return ok
}

// admittedCall is a role admitted for one call: the admission, the identity
// the ledger stamps, and the means to make the call.
type admittedCall struct {
	identity   callIdentity
	producer   string
	prompt     RolePrompt
	driver     Driver
	credential Secret
	// launch is the model and effort the driver passes for the admitted agent.
	launch domain.AgentLaunchSelection
	// pool is the usage pool the call draws on and maxCalls that pool's call
	// limit per site, as the source read them for this admission.
	pool     domain.UsagePoolID
	maxCalls int
}

// admit resolves the site's role and runs the wardless admission on what the
// source returned. The source's answer is input, not a verdict: the prompt
// bytes are held to the digest the line names, and the admission class
// re-checks the agent, the launch proof, and the credential window against
// this call's deadline. Any failure is the role being unbound.
func (c *Client) admit(ctx context.Context, site Site, role domain.RoleName) (admittedCall, error) {
	return admitRole(ctx, c.roles, c.callLaunch, c.now(), site, role)
}

func admitRole(
	ctx context.Context, roles RoleSource, launch domain.CallLaunch, now time.Time, site Site, role domain.RoleName,
) (admittedCall, error) {
	resolved, err := roles.ResolveRole(ctx, role)
	if err != nil {
		return admittedCall{}, err
	}
	prompt := resolved.Prompt
	if prompt.Name == "" || resolved.Line.PromptName != prompt.Name {
		return admittedCall{}, fmt.Errorf("role %s: the lineup names prompt %q, the daemon resolves %q",
			role, resolved.Line.PromptName, prompt.Name)
	}
	if actual := domain.Digest(contentaddr.Sum(prompt.Body)); actual != prompt.Digest {
		return admittedCall{}, fmt.Errorf("role %s: prompt %s resolves to %s, its bytes hash to %s",
			role, prompt.Name, prompt.Digest, actual)
	}
	if !resolved.CredentialSource.valid() {
		return admittedCall{}, fmt.Errorf("role %s: credential source %q is unknown", role, resolved.CredentialSource)
	}
	if resolved.UsagePool == "" || resolved.MaxCallsPerSite < 1 {
		return admittedCall{}, fmt.Errorf("role %s: usage pool %q with call limit %d cannot place a call",
			role, resolved.UsagePool, resolved.MaxCallsPerSite)
	}
	admission, err := domain.AdmitWardlessRole(domain.WardlessAdmissionInput{
		Role: role, Line: resolved.Line, LineupRevision: resolved.LineupRevision,
		Selection: resolved.Selection, Route: resolved.Route, Adapter: resolved.Adapter,
		PromptDigest: prompt.Digest, Enrollment: resolved.Enrollment, Generation: resolved.Generation,
		Deadline: now.UTC().Add(site.Timeout), ExpiryMargin: resolved.ExpiryMargin,
		LaunchProof: resolved.LaunchProof,
	})
	if err != nil {
		return admittedCall{}, err
	}
	selection, adapter := resolved.Selection, resolved.Adapter
	// A call's treatment is a run's with the call launch in the launch
	// position (plan §5.4), so it is the same at every site of a selection.
	treatment, err := domain.SelectionTreatmentDigest(resolved.Route, adapter, launch.Digest, selection)
	if err != nil {
		return admittedCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	// What the launch passes is the ward admission's derivation, so a call
	// and a run read one native-default rule.
	model, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	// A call launch always passes a model, and nothing in the daemon supplies
	// one for the native-default id. A ward launch on that id passes no
	// model; a call has no such launch.
	if model == "" {
		return admittedCall{}, fmt.Errorf(
			"role %s: the line names the native-default model, and a judgment call needs a line that names one", role)
	}
	// The call record names its requested effort as a Freeside level. Every
	// audited call adapter drives claude_code, whose native efforts carry
	// the level names, so an effort that names no level has no record.
	requested := domain.EffortLevel(selection.Effort)
	if !slices.Contains(domain.AllEffortLevels, requested) {
		return admittedCall{}, fmt.Errorf("role %s: effort %q names no effort level the call record can carry",
			role, selection.Effort)
	}
	effective := nativeEffort
	if effective == "" {
		effective = string(domain.EffortHarnessDefault)
	}
	// ResolveAgentSelection held the model and effort to launch option
	// values; this keeps a role unbound here, where it is reported, instead
	// of failing every call at the driver with nothing said.
	if !ValidLaunchValue(model) || !ValidLaunchValue(nativeEffort) {
		return admittedCall{}, fmt.Errorf("role %s: model %q or effort %q cannot be passed to a launch as one option value",
			role, model, nativeEffort)
	}
	lineage := domain.LineageGroupOf(adapter.ClientKind, selection.ModelID)
	identity := callIdentity{
		Admission: admission, TreatmentDigest: treatment, SiteContractDigest: site.ContractDigest(),
		CredentialSource: resolved.CredentialSource,
		RequestedModelID: selection.ModelID, RequestedEffort: requested,
		EffectiveEffort: effective,
	}
	if role.JudgesWrittenWork() {
		// Recorded, never enforced (plan revision 65): the call runs whatever
		// the relation is.
		for _, writer := range domain.WritingRoles {
			identity.Independence = append(identity.Independence, independenceEntry{
				WritingRole: writer,
				Lineage:     domain.CompareLineage(lineage, resolved.WriterLineage[writer]),
			})
		}
	}
	return admittedCall{
		identity: identity, producer: resolved.Route.ServiceOperator + "/" + selection.ModelID,
		prompt: prompt, driver: resolved.Driver, credential: resolved.Credential,
		launch: domain.AgentLaunchSelection{RouteModelID: model, RequestedEffort: requested, NativeEffort: nativeEffort},
		pool:   resolved.UsagePool, maxCalls: resolved.MaxCallsPerSite,
	}, nil
}

// Call enforces the site allowlist, sensitivity declaration, the role's
// admission through the lineup, redaction, cumulative budgets, output bounds,
// schema, producer label, and audit sample.
func (c *Client) Call(ctx context.Context, siteID, project, root string, fields map[string]InputField) (result CallResult, err error) {
	defer func() {
		if !result.Fallback {
			return
		}
		level := slog.LevelWarn
		if result.Reason == FallbackRoleOff || result.Reason == FallbackRoleSourceAbsent {
			level = slog.LevelDebug
		}
		attrs := []any{
			"site", siteID, "project", project, "root_lineage", root,
			"producer", result.Producer, "reason", result.Reason,
		}
		if result.DriverCause != "" {
			attrs = append(attrs, "driver_cause", string(result.DriverCause))
		}
		if result.Identity != nil {
			attrs = append(attrs, "record_id", result.Identity.RecordID)
		}
		c.logger.Log(ctx, level, "judgment call fell back", attrs...)
	}()
	site, ok := c.sites[siteID]
	if !ok || project == "" || root == "" {
		return CallResult{}, errors.New("unknown or unscoped inference call")
	}
	allowed := make(map[string]Sensitivity, len(site.Fields))
	for _, policy := range site.Fields {
		allowed[policy.Name] = policy.Sensitivity
	}
	for name, field := range fields {
		maximum, permitted := allowed[name]
		if !permitted || !field.Sensitivity.valid() || field.Sensitivity != maximum {
			return fallback(site, unboundProducer, FallbackFieldPolicyRejected), nil
		}
		if !utf8.ValidString(field.Value) {
			return fallback(site, unboundProducer, FallbackFieldNotUTF8), nil
		}
	}
	if len(fields) != len(site.Fields) {
		return fallback(site, unboundProducer, FallbackFieldAllowlistIncomplete), nil
	}
	if c.roles == nil {
		return fallback(site, unboundProducer, FallbackRoleSourceAbsent), nil
	}
	role := c.siteRoles[site.ID]
	// A call takes a place at its site on the pool it draws on, waiting its
	// turn when the pool's call limit is reached, and never falls back
	// because another task is calling. The wait comes before the ledger
	// reservation and the deadline, so neither counts it. Admission computes
	// the credential window from now, so a call that waited is admitted
	// again; if that admission names another pool, the call gives its place
	// back and waits there.
	var (
		held     *callSlotKey
		prepared preparedCall
	)
	releaseHeld := func() {
		if held != nil {
			c.slots.release(*held)
			held = nil
		}
	}
	for {
		var refused *CallResult
		prepared, refused = c.prepare(ctx, site, role, fields)
		if refused != nil {
			releaseHeld()
			return *refused, nil
		}
		key := callSlotKey{pool: prepared.admitted.pool, site: site.ID}
		if held != nil && *held == key {
			break
		}
		releaseHeld()
		waited, err := c.slots.acquire(ctx, key, prepared.admitted.maxCalls)
		if err != nil {
			// A caller that ends while it waits gets what a canceled call
			// gets: there is no record, since none was reserved.
			if errors.Is(err, context.DeadlineExceeded) {
				return fallback(site, prepared.admitted.producer, FallbackDeadlineExceeded), nil
			}
			return fallback(site, prepared.admitted.producer, FallbackDriverFailed), nil
		}
		held = &key
		if !waited {
			break
		}
	}
	key, admitted, outbound, digest := *held, prepared.admitted, prepared.outbound, prepared.digest
	record, err := c.ledger.reserveCall(site, project, root, admitted.producer, digest, admitted.identity)
	c.reportLedger(ctx)
	if err != nil {
		c.slots.release(key)
		reason := FallbackLedgerUnavailable
		if errors.Is(err, errBudgetExhausted) {
			reason = FallbackBudgetExhausted
		}
		return fallback(site, admitted.producer, reason), nil
	}
	identity := &CallIdentity{
		RecordID: record.ID, Role: role, AgentDigest: admitted.identity.Admission.AgentDigest,
		PromptDigest:       admitted.identity.Admission.PromptDigest,
		TreatmentDigest:    admitted.identity.TreatmentDigest,
		SiteContractDigest: admitted.identity.SiteContractDigest,
	}
	fail := func(reason FallbackReason) CallResult {
		result := fallback(site, admitted.producer, reason)
		result.Identity = identity
		return result
	}
	// Only the outer call can produce and settle this record's audit. Release
	// its retention protection when that path returns, even if a provider that
	// ignored cancellation remains orphaned in the background.
	defer c.ledger.releaseCall(record.ID)
	callCtx, cancel := context.WithTimeout(ctx, site.Timeout)
	defer cancel()
	type completion struct {
		response Response
		err      error
	}
	completed := make(chan completion)
	abandoned := make(chan struct{})
	request := Request{
		SiteID: site.ID, InputDigest: digest, Fields: cloneStrings(outbound),
		MaxOutput: site.MaxOutputBytes, MaxComputeUnits: site.MaxComputeUnits,
		RolePrompt: bytes.Clone(admitted.prompt.Body), RolePromptDigest: admitted.prompt.Digest,
		Model: admitted.launch.RouteModelID, NativeEffort: admitted.launch.NativeEffort,
	}
	go func() {
		response, err := admitted.driver.Complete(callCtx, request, admitted.credential)
		select {
		case completed <- completion{response: response, err: err}:
		case <-abandoned:
			// An abandoned call keeps its place until the provider call ends.
			c.slots.release(key)
		}
	}()
	var response Response
	select {
	case result := <-completed:
		defer c.slots.release(key)
		if result.err != nil {
			if errors.Is(result.err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				return fail(FallbackDeadlineExceeded), nil
			}
			failed := fail(FallbackDriverFailed)
			failed.DriverCause = driverFailureCause(result.err)
			return failed, nil
		}
		response = result.response
	case <-callCtx.Done():
		close(abandoned)
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return fail(FallbackDeadlineExceeded), nil
		}
		return fail(FallbackDriverFailed), nil
	}
	if len(response.Output) > site.MaxOutputBytes || response.ComputeUnits < 0 ||
		response.ComputeUnits > site.MaxComputeUnits || !response.Observed.valid() {
		return fail(FallbackResponseExceededContract), nil
	}
	// The observation is recorded for every answer within the contract,
	// whether or not its output then passes the schema: what answered is a
	// fact about the call, not about the answer's quality.
	if err := c.ledger.recordObserved(record.ID, observedFrom(response.Observed)); err != nil {
		return fail(FallbackCallRecordPersistenceFailed), err
	}
	if err := site.ValidateOutput(response.Output); err != nil {
		result := fail(FallbackOutputSchemaRejected)
		var refusal *authorOutputRefusal
		if site.ID == PublicationAuthorExplainSiteID && errors.As(err, &refusal) {
			result.AuthorOutputRefusalReason = refusal.reason
		}
		return result, nil
	}
	result = CallResult{
		Output: bytes.Clone(response.Output), Producer: admitted.producer, InputDigest: digest, Identity: identity,
	}
	if err := c.audit(ctx, site, record, result); err != nil {
		return fail(FallbackAuditPersistenceFailed), err
	}
	return result, nil
}

// preparedCall is a call admitted and checked up to its ledger reservation:
// the admission and the redacted request body it sends.
type preparedCall struct {
	admitted admittedCall
	outbound map[string]string
	digest   string
}

// prepare admits the site's role and builds the redacted request, or returns
// the fallback that ends the call first. It runs again after a wait, so the
// admission, redaction, and driver are the ones the call runs with.
func (c *Client) prepare(
	ctx context.Context, site Site, role domain.RoleName, fields map[string]InputField,
) (preparedCall, *CallResult) {
	refuse := func(producer string, reason FallbackReason) (preparedCall, *CallResult) {
		result := fallback(site, producer, reason)
		return preparedCall{}, &result
	}
	admitted, err := c.admit(ctx, site, role)
	switch {
	case errors.Is(err, ErrRoleOff):
		c.reportResolved(ctx, role)
		return refuse(unboundProducer, FallbackRoleOff)
	case err != nil:
		if c.health != nil {
			c.health.RoleUnbound(ctx, role, err.Error())
		}
		return refuse(unboundProducer, FallbackRoleUnbound)
	}
	c.reportResolved(ctx, role)
	outbound := make(map[string]string, len(fields))
	for name, field := range fields {
		value := field.Value
		if secret := admitted.credential.Reveal(); secret != "" {
			value = redactCredential(value, secret)
		}
		outbound[name] = value
	}
	body, err := json.Marshal(outbound)
	if err != nil || len(body) > site.MaxInputBytes {
		return refuse(admitted.producer, FallbackInputTooLarge)
	}
	if admitted.driver == nil {
		return refuse(admitted.producer, FallbackDriverAbsent)
	}
	return preparedCall{admitted: admitted, outbound: outbound, digest: contentaddr.Sum(body)}, nil
}

// RoleCheck is one judgment role's standing admission result.
type RoleCheck struct {
	Role domain.RoleName
	// Off reports a role this configuration deliberately leaves off.
	Off bool
	// Err is why no call for the role can be admitted now; nil when the role
	// is admitted or off.
	Err error
}

// roleSite is one site and the role that calls it.
type roleSite struct {
	site Site
	role domain.RoleName
}

// checkRoleSites admits each role once per site, in site order, and returns
// the roles' results in domain.AllRoleNames order.
func checkRoleSites(
	ctx context.Context, roles RoleSource, launch domain.CallLaunch, now time.Time, sites []roleSite,
) []RoleCheck {
	slices.SortFunc(sites, func(a, b roleSite) int { return strings.Compare(a.site.ID, b.site.ID) })
	checks := map[domain.RoleName]RoleCheck{}
	for _, entry := range sites {
		// A role's sites differ only in their deadline; its first failure is
		// the role's result.
		if prior, seen := checks[entry.role]; seen && (prior.Off || prior.Err != nil) {
			continue
		}
		check := RoleCheck{Role: entry.role}
		if _, err := admitRole(ctx, roles, launch, now, entry.site, entry.role); errors.Is(err, ErrRoleOff) {
			check.Off = true
		} else if err != nil {
			check.Err = err
		}
		checks[entry.role] = check
	}
	out := make([]RoleCheck, 0, len(checks))
	for _, role := range domain.AllRoleNames {
		if check, ok := checks[role]; ok {
			out = append(out, check)
		}
	}
	return out
}

// CheckRoles admits every role the sites call, as a call at each of them
// would be admitted at now. It makes no call, reads no ledger, and reports to
// no one, so preflight can name a role the lineup cannot fill before a daemon
// starts. A site no role names is an error.
func CheckRoles(ctx context.Context, roles RoleSource, sites []Site, now time.Time) ([]RoleCheck, error) {
	launch, err := domain.NewCallLaunch()
	if err != nil {
		return nil, err
	}
	entries := make([]roleSite, 0, len(sites))
	for _, site := range sites {
		role, ok := domain.RoleForSite(site.ID)
		if !ok {
			return nil, fmt.Errorf("inference site %s belongs to no role", site.ID)
		}
		entries = append(entries, roleSite{site: site, role: role})
	}
	return checkRoleSites(ctx, roles, launch, now, entries), nil
}

// CheckRoles admits every role with a registered site as CheckRoles does and
// tells the health reporter each result, and whether the ledger is loaded.
// The daemon runs it at startup, so a role the lineup cannot fill or a
// ledger that did not load is named before a site returns its fail-safe,
// and so an item whose cause has since been fixed is resolved even while
// that item is what holds the work that would have called the role. A nil
// RoleSource has no role to check; the ledger is reported either way.
func (c *Client) CheckRoles(ctx context.Context) []RoleCheck {
	c.reportLedger(ctx)
	if c.roles == nil {
		return nil
	}
	entries := make([]roleSite, 0, len(c.sites))
	for id, site := range c.sites {
		entries = append(entries, roleSite{site: site, role: c.siteRoles[id]})
	}
	checks := checkRoleSites(ctx, c.roles, c.callLaunch, c.now(), entries)
	for _, check := range checks {
		if check.Err == nil {
			c.reportResolved(ctx, check.Role)
		} else if c.health != nil {
			c.health.RoleUnbound(ctx, check.Role, check.Err.Error())
		}
	}
	return checks
}

func (c *Client) reportResolved(ctx context.Context, role domain.RoleName) {
	if c.health != nil {
		c.health.RoleResolved(ctx, role)
	}
}

// reportLedger tells the health reporter whether the ledger is loaded. It
// runs at the startup check and after every reservation, as the role
// reports do, so a ledger disabled by a failed persist is reported by the
// next call and the item of a ledger that loads again resolves at that
// start.
func (c *Client) reportLedger(ctx context.Context) {
	if c.health == nil {
		return
	}
	if cause := c.ledger.disabledCause(); cause != nil {
		c.health.LedgerDisabled(ctx, cause.Error())
		return
	}
	c.health.LedgerLoaded(ctx)
}

// observedFrom turns a driver's observation into the record's shape, where a
// fact the driver does not have is null and not an empty string.
func observedFrom(observed Observed) observedCall {
	optional := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	return observedCall{
		ModelID: optional(observed.ModelID), ServingOperator: optional(observed.ServingOperator),
		OutputTokens: observed.OutputTokens,
	}
}

func redactCredential(value, secret string) string {
	value = strings.ReplaceAll(value, secret, "[REDACTED]")
	encoded, err := json.Marshal(secret)
	if err != nil || len(encoded) < 2 {
		return value
	}
	escaped := string(encoded[1 : len(encoded)-1])
	return strings.ReplaceAll(value, escaped, "[REDACTED]")
}

func fallback(site Site, producer string, reason FallbackReason) CallResult {
	return CallResult{Producer: producer, Fallback: true, Reason: reason, Output: []byte(site.FailSafe)}
}

func (c *Client) audit(ctx context.Context, site Site, record callRecord, result CallResult) error {
	// The durable site-call ordinal is daemon-owned and deterministic across
	// restart; untrusted input cannot steer whether its call is sampled.
	if !record.AuditRequired {
		return nil
	}
	created := c.now().UTC()
	if err := c.advisory.Append(ctx, advisory.Entry{
		ID: record.ID, RootLineage: record.RootLineage, Site: site.ID, Producer: result.Producer, Kind: "audit_sample",
		InputDigest: result.InputDigest, Body: string(result.Output), CreatedAt: created,
		RetainUntil: created.Add(site.Retention),
	}); err != nil {
		return err
	}
	return c.ledger.completeAudit(record.ID)
}

// Maintain enforces physical retention for advisory rows and inference-call
// metadata. Maintenance failure never changes daemon workflow authority, but
// later inference calls still fail closed at their audit boundary.
func (c *Client) Maintain(ctx context.Context) error {
	return errors.Join(c.advisory.Prune(ctx), c.ledger.pruneCalls())
}

func decodeStrictObject(data []byte, dst any, max int) error {
	return strictjson.Decode(data, dst, strictjson.RejectInvalidUTF8, strictjson.Limit(max))
}

func driverFailureCause(err error) DriverFailureCause {
	var failure *DriverFailure
	if errors.As(err, &failure) && failure.Cause.valid() {
		return failure.Cause
	}
	return ""
}
