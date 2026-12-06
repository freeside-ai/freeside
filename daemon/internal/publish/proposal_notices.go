package publish

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type proposalNotices struct {
	prefix     string
	transient  []string
	resolution string
	now        func() time.Time

	mu      sync.Mutex
	held    map[domain.ProposalInstanceID]map[string]bool
	driving map[domain.ProposalInstanceID]map[string]bool
}

type filingNotice struct {
	instanceID domain.ProposalInstanceID
	code       string
}

type filingRef struct {
	instanceID domain.ProposalInstanceID
	projectID  domain.ProjectID
	subject    domain.Subject
}

func newProposalNotices(prefix string, transient []string, resolution string, now func() time.Time) *proposalNotices {
	return &proposalNotices{
		prefix: prefix, transient: transient, resolution: resolution, now: now,
		held:    map[domain.ProposalInstanceID]map[string]bool{},
		driving: map[domain.ProposalInstanceID]map[string]bool{},
	}
}

func (n *proposalNotices) startPass(present map[domain.ProposalInstanceID]bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id := range n.held {
		if !present[id] && n.driving[id] == nil {
			delete(n.held, id)
		}
	}
}

func (n *proposalNotices) begin(id domain.ProposalInstanceID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.driving[id] = map[string]bool{}
}

func (n *proposalNotices) hold(id domain.ProposalInstanceID, code string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.driving[id] == nil {
		n.driving[id] = map[string]bool{}
	}
	n.driving[id][code] = true
}

func (n *proposalNotices) finish(id domain.ProposalInstanceID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.held[id] = n.driving[id]
	delete(n.driving, id)
}

func (n *proposalNotices) holding(notice filingNotice) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.held[notice.instanceID][notice.code] || n.driving[notice.instanceID][notice.code]
}

func (n *proposalNotices) put(ctx context.Context, tx *store.WriteTx, ref filingRef, code, reason string) error {
	if err := tx.RequireProposalWorkflowOpen(ctx, ref.instanceID); errors.Is(err, store.ErrTaskWorkflowClosed) {
		return nil
	}
	return n.observe(ctx, tx, ref, code, reason)
}

func (n *proposalNotices) observe(ctx context.Context, tx *store.WriteTx, ref filingRef, code, reason string) error {
	first := n.prefix + string(ref.instanceID) + "/" + code
	id := domain.ItemID(first)
	for occurrence := 2; ; occurrence++ {
		existing, err := tx.GetAttentionItem(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			return err
		}
		if existing.Status == domain.StatusOpen || !slices.Contains(n.transient, code) {
			return nil
		}
		id = domain.ItemID(first + "/" + strconv.Itoa(occurrence))
	}
	names, err := tx.DisplayNamesFor(ctx, ref.projectID, ref.subject)
	if err != nil {
		return err
	}
	createdAt := n.now().UTC()
	advisory := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: ref.projectID, Subject: ref.subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic:  &domain.HealthDiagnostic{Code: code, Impairs: domain.ImpairedCapabilityNone},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt, DisplayNames: names, Status: domain.StatusOpen, Posture: &advisory,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}

func (n *proposalNotices) resolveCleared(ctx context.Context, st *store.Store) error {
	var cleared []domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		cleared, err = n.cleared(ctx, tx)
		return err
	}); err != nil || len(cleared) == 0 {
		return err
	}
	return st.Write(ctx, func(tx *store.WriteTx) error {
		cleared, err := n.cleared(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		for _, item := range cleared {
			item.ItemVersion++
			item, err := item.ConcludeByDaemon(domain.ConcludedByDaemon, n.now().UTC(), n.resolution, nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
}

func (n *proposalNotices) cleared(ctx context.Context, tx *store.ReadTx) ([]domain.AttentionItem, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return nil, err
	}
	var cleared []domain.AttentionItem
	for _, item := range items {
		if err := tx.RequireItemWorkflowOpen(ctx, item); errors.Is(err, store.ErrTaskWorkflowClosed) {
			continue
		} else if err != nil {
			return nil, err
		}
		if notice, ok := n.transientNotice(item); ok && !n.holding(notice) {
			cleared = append(cleared, item)
		}
	}
	return cleared, nil
}

func (n *proposalNotices) transientNotice(item domain.AttentionItem) (filingNotice, bool) {
	rest, ok := strings.CutPrefix(string(item.ID), n.prefix)
	if !ok {
		return filingNotice{}, false
	}
	for _, code := range n.transient {
		if at := strings.LastIndex(rest, "/"+code); at >= 0 {
			return filingNotice{domain.ProposalInstanceID(rest[:at]), code}, true
		}
	}
	return filingNotice{}, false
}
