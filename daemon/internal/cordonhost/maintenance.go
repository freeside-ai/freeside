package cordonhost

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const maintenanceVersion = 1

type maintenanceBody struct {
	Challenge string                    `json:"challenge"`
	Request   domain.MaintenanceRequest `json:"request"`
}

type maintenanceResultBody struct {
	Request domain.Digest            `json:"request"`
	Result  domain.MaintenanceResult `json:"result"`
}

type MaintenanceAuthority interface {
	Current(context.Context, domain.Digest) (MaintenanceProof, error)
}

type MaintenanceDispatch interface {
	MaintenanceAuthority
	StartMaintenance(func() error) error
}

func startMaintenance(ctx context.Context, q domain.MaintenanceRequest, authority MaintenanceAuthority, start func([]byte) error) error {
	begin := func() error {
		data, err := authorizeMaintenance(ctx, q, authority)
		if err != nil {
			return err
		}
		return start(data)
	}
	if dispatch, ok := authority.(MaintenanceDispatch); ok && q.Apply != nil {
		return dispatch.StartMaintenance(begin)
	}
	return begin()
}

type MaintenanceProof struct {
	Control        domain.AutomationControl
	Snapshot       domain.AutomationSnapshot
	Grant          domain.AutomationGrant
	Live           domain.AutomationProof
	Occurrence     domain.AutomationOccurrence
	Intent         domain.AutomationIntent
	VerifiedBundle []byte
}

func authorizeMaintenance(ctx context.Context, q domain.MaintenanceRequest, authority MaintenanceAuthority) ([]byte, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	a := q.Apply
	if a == nil {
		return nil, nil
	}
	if authority == nil {
		return nil, domain.ErrAutomationUnsupported
	}
	p, err := authority.Current(ctx, a.Attempt)
	if err != nil {
		return nil, err
	}
	i := a.Intent
	live := p.Live
	occurrence, err := domain.AutomationDigest(p.Occurrence)
	if err != nil || occurrence != a.Effect.Occurrence || p.Occurrence.Validate() != nil ||
		!a.Effect.Maintenance.Matches(p.Occurrence) || a.Effect.Head != p.Occurrence.Event.Merge.HeadSHA ||
		p.Occurrence.Snapshot != live.AdmittedSnapshot ||
		p.Grant.Holder.Scope != q.Scope.Scope || p.Grant.Holder.Generation != a.Generation ||
		p.Intent != i || i.Grant != live.Grant || i.ControlRevision != live.ControlRevision ||
		i.Epoch != live.Epoch || i.Fence != live.Fence || live.Now.Before(i.Started) ||
		p.Grant.Match(p.Control, p.Snapshot, a.Effect, live) != nil || !q.Bundle().Matches(p.VerifiedBundle) {
		return nil, domain.ErrAutomationDenied
	}
	return p.VerifiedBundle, ctx.Err()
}

type MaintenanceRegistry interface {
	Discover(context.Context, domain.MaintenanceScope) (domain.MaintenanceDiscovery, error)
	AdmitOnce(context.Context, domain.MaintenanceApply) error
}

type MaintenanceOperations interface {
	Inspect(context.Context, domain.MaintenanceProbe) (domain.MaintenanceInspection, error)
	HasPrerequisites(context.Context, domain.MaintenanceRegistration, []string) (bool, error)
	CompareAndApply(context.Context, domain.MaintenanceApply, []byte) (domain.MaintenanceOutcome, error)
}

type MaintenanceGate struct {
	Host          domain.ExecutionHostID
	Registry      MaintenanceRegistry
	Operations    MaintenanceOperations
	LookupAccount func() (Account, error)
}

func (g *MaintenanceGate) enabled(account Account) bool {
	if g == nil || g.Host == "" || g.Registry == nil || g.Operations == nil {
		return false
	}
	lookup := g.LookupAccount
	if lookup == nil {
		lookup = launcherAccount
	}
	actual, err := lookup()
	return err == nil && actual == account
}

func maintenanceAccount(q domain.MaintenanceRequest) Account {
	return Account{Name: q.Scope.Name, UID: q.Scope.UID}
}

func (g *MaintenanceGate) Local(ctx context.Context, q domain.MaintenanceRequest, authority MaintenanceAuthority) (domain.MaintenanceResult, error) {
	if !g.enabled(maintenanceAccount(q)) || g.Host != domain.DaemonHostID || q.Scope.Host != g.Host {
		return domain.MaintenanceResult{}, domain.ErrAutomationUnsupported
	}
	if q.Apply == nil {
		return g.run(ctx, q, nil)
	}
	var result domain.MaintenanceResult
	var runErr error
	done := make(chan struct{})
	err := startMaintenance(ctx, q, authority, func(data []byte) error {
		go func() {
			defer close(done)
			result, runErr = g.run(ctx, q, data)
		}()
		return nil
	})
	if err != nil {
		return domain.MaintenanceResult{}, err
	}
	<-done
	return result, runErr
}

func (g *MaintenanceGate) run(ctx context.Context, q domain.MaintenanceRequest, data []byte) (domain.MaintenanceResult, error) {
	var zero domain.MaintenanceResult
	if q.Validate() != nil || !g.enabled(maintenanceAccount(q)) || g.Host != q.Scope.Host || !q.Bundle().Matches(data) {
		return zero, domain.ErrAutomationDenied
	}
	d, err := g.Registry.Discover(ctx, q.Scope)
	if err != nil {
		return zero, err
	}
	if !d.ValidFor(q.Scope) {
		return zero, domain.ErrAutomationDenied
	}
	if q.Discover {
		return domain.MaintenanceResult{Discovery: &d}, nil
	}
	var reg domain.MaintenanceRegistration
	if q.Inspect != nil {
		reg = q.Inspect.Registration
	} else {
		reg = q.Apply.Effect.Maintenance.Registration
	}
	if !d.Complete || !slices.Contains(d.Registrations, reg) {
		return zero, domain.ErrAutomationDenied
	}
	var result domain.MaintenanceResult
	if q.Inspect != nil {
		inspection, err := g.Operations.Inspect(ctx, *q.Inspect)
		if err != nil {
			return zero, err
		}
		result.Inspection = &inspection
	} else {
		if b := q.Bundle(); b != nil {
			ok, err := g.Operations.HasPrerequisites(ctx, reg, b.Prerequisites)
			if err != nil {
				return zero, err
			}
			if !ok {
				return zero, domain.ErrAutomationDenied
			}
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if err := g.Registry.AdmitOnce(ctx, *q.Apply); err != nil {
			return zero, err
		}
		outcome, err := g.Operations.CompareAndApply(ctx, *q.Apply, data)
		if err != nil {
			return zero, err
		}
		result.Outcome = &outcome
	}
	if !result.Matches(q) {
		return zero, ErrProtocol
	}
	return result, nil
}

func (s *Server) serveMaintenance(c *connection, challenge string, body maintenanceBody) {
	q := body.Request
	if challenge == "" || challenge != body.Challenge || q.Validate() != nil || maintenanceAccount(q) != s.account || q.Scope.Host != s.maintenance.Host {
		return
	}
	var size int64
	if b := q.Bundle(); b != nil {
		size = b.Bytes
	}
	r := &chunkReader{r: c.conn, rules: treeRules{what: "maintenance bundle", refused: ErrProtocol, maxStreamBytes: size}}
	data, err := io.ReadAll(r)
	if err != nil || !r.ended {
		return
	}
	if size == 0 {
		data = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.read(c, cancel, false)
	digest, err := domain.AutomationDigest(body)
	if err != nil {
		return
	}
	result, err := s.maintenance.run(ctx, q, data)
	if err != nil {
		return
	}
	_ = c.write(frame{Kind: kindMaintenanceResult, MaintenanceResult: &maintenanceResultBody{Request: digest, Result: result}})
}

func (c *Client) Maintenance(ctx context.Context, q domain.MaintenanceRequest, authority MaintenanceAuthority) (domain.MaintenanceResult, error) {
	var zero domain.MaintenanceResult
	if q.Scope.Host == domain.DaemonHostID || q.Validate() != nil {
		return zero, domain.ErrAutomationDenied
	}
	cc, err := c.dialVersion(ctx, maintenanceVersion)
	if err != nil {
		return zero, err
	}
	defer cc.close()
	h := cc.hello
	if h.maintenanceVersion != maintenanceVersion || h.maintenanceHost != q.Scope.Host || h.Account != maintenanceAccount(q) || h.challenge == "" || !shortText(h.challenge) {
		return zero, domain.ErrAutomationUnsupported
	}
	stop := context.AfterFunc(ctx, func() { _ = cc.conn.Close() })
	defer stop()
	body := maintenanceBody{Challenge: h.challenge, Request: q}
	digest, err := domain.AutomationDigest(body)
	if err != nil {
		return zero, err
	}
	var data []byte
	err = startMaintenance(ctx, q, authority, func(verified []byte) error {
		data = verified
		if err := cc.conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			return err
		}
		if err := cc.write(frame{Kind: kindMaintenance, Maintenance: &body}); err != nil {
			return err
		}
		return cc.conn.SetWriteDeadline(time.Time{})
	})
	if err != nil {
		return zero, err
	}
	w := chunkWriter{w: cc.conn}
	if _, err := w.Write(data); err != nil {
		return zero, err
	}
	if err := w.end(); err != nil {
		return zero, err
	}
	f, err := readFrame(cc.conn, false)
	if err != nil {
		return zero, c.ended(ctx, err)
	}
	if f.Kind != kindMaintenanceResult || f.MaintenanceResult.Request != digest || !f.MaintenanceResult.Result.Matches(q) {
		return zero, ErrProtocol
	}
	return f.MaintenanceResult.Result, nil
}
