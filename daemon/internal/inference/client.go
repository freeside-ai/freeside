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

type Config struct {
	Logger     *slog.Logger
	StatePath  string
	AnchorPath string
	Roles      RoleSource
	Health     HealthReporter
	Sites      []Site
	Advisory   AdvisoryWriter
	Now        func() time.Time
}

type AdvisoryWriter interface {
	Append(context.Context, advisory.Entry) error
	Prune(context.Context) error
}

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

func (c *Client) SupportsSite(siteID string) bool {
	if c == nil {
		return false
	}
	_, ok := c.sites[siteID]
	return ok
}

type admittedCall struct {
	identity   callIdentity
	producer   string
	prompt     RolePrompt
	driver     Driver
	credential Secret
	launch     domain.AgentLaunchSelection
	pool       domain.UsagePoolID
	maxCalls   int
}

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
	treatment, err := domain.SelectionTreatmentDigest(resolved.Route, adapter, launch.Digest, selection)
	if err != nil {
		return admittedCall{}, fmt.Errorf("role %s: %w", role, err)
	}
	model, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	if model == "" {
		return admittedCall{}, fmt.Errorf(
			"role %s: the line names the native-default model, and a judgment call needs a line that names one", role)
	}
	requested := domain.EffortLevel(selection.Effort)
	if !slices.Contains(domain.AllEffortLevels, requested) {
		return admittedCall{}, fmt.Errorf("role %s: effort %q names no effort level the call record can carry",
			role, selection.Effort)
	}
	effective := nativeEffort
	if effective == "" {
		effective = string(domain.EffortHarnessDefault)
	}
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

func (c *Client) Call(ctx context.Context, siteID, project, root string, fields map[string]InputField) (CallResult, error) {
	if c.siteRoles[siteID] == domain.RoleAutomationAdvisor {
		return CallResult{}, ErrInvalidAdvice
	}
	return c.call(ctx, siteID, project, root, fields, nil, nil, nil)
}

func (c *Client) call(ctx context.Context, siteID, project, root string, fields map[string]InputField, launch AutomationLaunch, late func(context.Context, string, int64) error, validate func([]byte) error) (result CallResult, err error) {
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
	var tokens *int64
	fail := func(reason FallbackReason) CallResult {
		result := fallback(site, admitted.producer, reason)
		result.Identity = identity
		result.OutputTokens = tokens
		return result
	}
	releaseRecord := true
	defer func() {
		if releaseRecord {
			c.ledger.releaseCall(record.ID)
		}
	}()
	if launch != nil {
		if err := launch(ctx, admitted.identity.Admission, admitted.pool, record.ID); err != nil {
			c.slots.release(key)
			return fail(FallbackRoleUnbound), err
		}
	}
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
			defer c.slots.release(key)
			if role == domain.RoleAutomationAdvisor {
				defer c.ledger.releaseCall(record.ID)
				if observed := response.Observed; observed.measured() {
					if late != nil {
						saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
						defer cancel()
						if err := late(saveCtx, record.ID, observed.OutputTokens); err != nil {
							c.logger.Error("record late occurrence usage", "record_id", record.ID, "error", err)
						}
					}
					if err := c.ledger.recordObserved(record.ID, observedFrom(observed)); err != nil {
						c.logger.Error("record late automation usage", "record_id", record.ID, "error", err)
					}
				}
			}
		}
	}()
	var done completion
	select {
	case done = <-completed:
	case <-callCtx.Done():
		if role == domain.RoleAutomationAdvisor {
			select {
			case done = <-completed:
			case <-time.After(3 * time.Second):
				releaseRecord = false
				close(abandoned)
				return fail(FallbackDeadlineExceeded), nil
			}
		} else {
			close(abandoned)
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				return fail(FallbackDeadlineExceeded), nil
			}
			return fail(FallbackDriverFailed), nil
		}
	}
	defer c.slots.release(key)
	response := done.response
	observed := response.Observed
	if observed.measured() {
		tokens = &observed.OutputTokens
	}
	if done.err != nil || (role == domain.RoleAutomationAdvisor && callCtx.Err() != nil) {
		if tokens != nil {
			if err := c.ledger.recordObserved(record.ID, observedFrom(observed)); err != nil {
				return fail(FallbackCallRecordPersistenceFailed), err
			}
		}
		if errors.Is(done.err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return fail(FallbackDeadlineExceeded), nil
		}
		failed := fail(FallbackDriverFailed)
		failed.DriverCause = driverFailureCause(done.err)
		return failed, nil
	}
	if len(response.Output) > site.MaxOutputBytes || response.ComputeUnits < 0 ||
		response.ComputeUnits > site.MaxComputeUnits || !response.Observed.valid() {
		return fail(FallbackResponseExceededContract), nil
	}
	if role != domain.RoleAutomationAdvisor || tokens != nil {
		if err := c.ledger.recordObserved(record.ID, observedFrom(response.Observed)); err != nil {
			return fail(FallbackCallRecordPersistenceFailed), err
		}
	}
	if validate != nil && validate(response.Output) != nil {
		return fail(FallbackOutputSchemaRejected), nil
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
		OutputTokens: tokens, Output: bytes.Clone(response.Output), Producer: admitted.producer, InputDigest: digest, Identity: identity,
	}
	if err := c.audit(ctx, site, record, result); err != nil {
		return fail(FallbackAuditPersistenceFailed), err
	}
	return result, nil
}

type preparedCall struct {
	admitted admittedCall
	outbound map[string]string
	digest   string
}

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
			if role == domain.RoleAutomationAdvisor && value != field.Value {
				return refuse(admitted.producer, FallbackFieldPolicyRejected)
			}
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

type RoleCheck struct {
	Role domain.RoleName
	Off  bool
	Err  error
}

type roleSite struct {
	site Site
	role domain.RoleName
}

func checkRoleSites(
	ctx context.Context, roles RoleSource, launch domain.CallLaunch, now time.Time, sites []roleSite,
) []RoleCheck {
	slices.SortFunc(sites, func(a, b roleSite) int { return strings.Compare(a.site.ID, b.site.ID) })
	checks := map[domain.RoleName]RoleCheck{}
	for _, entry := range sites {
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
	for _, role := range domain.AllAgentRoles {
		if check, ok := checks[role]; ok {
			out = append(out, check)
		}
	}
	return out
}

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
