package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const HandBackLabelRemovalKind = "publish.hand_back_label_removal"

type handBackLabelRemoval struct {
	ItemID   domain.ItemID `json:"item_id"`
	RunID    domain.RunID  `json:"run_id"`
	Repo     string        `json:"repo"`
	PRNumber int           `json:"pr_number"`
}

func HandBackLabelRemovalKey(item domain.ItemID) string {
	return "hand-back-label-removal/" + string(item)
}

func HandBackLabelBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	var r handBackLabelRemoval
	if entry.Kind != HandBackLabelRemovalKind ||
		strictjson.Decode(entry.Payload, &r, strictjson.RejectInvalidUTF8, strictjson.NoLimit) != nil ||
		r.ItemID == "" || r.RunID == "" || r.PRNumber < 1 || entry.IdempotencyKey != HandBackLabelRemovalKey(r.ItemID) {
		return nil, errors.New("hand-back label: invalid removal record")
	}
	if _, err := parseRepo(r.Repo); err != nil {
		return nil, errors.New("hand-back label: invalid repository")
	}
	return nil, nil
}

type HandBackLabelRemover struct {
	ClearInternal func(context.Context, domain.ReadyItemPRBinding, store.RepairSlot) error
	store         *store.Store
	forge         *forge
	labels        HandBackLabelLookup
	projects      keyedrun.Group[domain.ProjectID]
}

type HandBackLabelLookup func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) (string, error)

func NewHandBackLabelRemover(
	s *store.Store, tokens TokenSource, client *http.Client, baseURL string, labels HandBackLabelLookup,
) (*HandBackLabelRemover, error) {
	if s == nil || tokens == nil || client == nil || strings.TrimSpace(baseURL) == "" || labels == nil {
		return nil, errors.New("hand-back label: nil or empty dependency")
	}
	return &HandBackLabelRemover{
		store: s, forge: newForge(tokens, client, strings.TrimRight(baseURL, "/")), labels: labels,
	}, nil
}

func (r *HandBackLabelRemover) Run(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval <= 0 {
		return errors.New("hand-back label: interval must be positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var passes sync.WaitGroup
	defer passes.Wait()
	for {
		passes.Go(func() {
			if err := r.Pass(ctx); err != nil && ctx.Err() == nil && report != nil {
				report(err)
			}
		})
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (r *HandBackLabelRemover) Pass(ctx context.Context) error {
	if err := r.pass(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("hand-back label: pass failed; retry on next sweep")
	}
	return nil
}

func (r *HandBackLabelRemover) pass(ctx context.Context) error {
	var runs []store.Snapshotted[domain.Run]
	if err := r.store.Read(ctx, func(tx *store.ReadTx) (err error) { runs, err = tx.ListRuns(ctx); return err }); err != nil {
		return err
	}
	return r.removeEach(ctx, runs, r.remove)
}

func (r *HandBackLabelRemover) removeEach(
	ctx context.Context, runs []store.Snapshotted[domain.Run], remove func(context.Context, domain.RunID) error,
) error {
	parts := keyedrun.Partition(runs, func(s store.Snapshotted[domain.Run]) domain.ProjectID { return s.Value.ProjectID })
	err := keyedrun.Run(&r.projects, parts, func(runs []store.Snapshotted[domain.Run]) error {
		var errs []error
		for _, run := range runs {
			if ctx.Err() != nil {
				break
			}
			errs = append(errs, remove(ctx, run.Value.ID))
		}
		return errors.Join(errs...)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (r *HandBackLabelRemover) remove(ctx context.Context, runID domain.RunID) error {
	var (
		ready        domain.ReadyItemPRBinding
		label        string
		due, pending bool
		eventID      string
	)
	selectRemoval := func(tx *store.ReadTx) error {
		due, pending, label, eventID = false, false, "", ""
		var err error
		var origin domain.PublicationSuccessor
		if ready, origin, err = tx.HandBackReady(ctx, runID); err != nil {
			return err
		}
		due = origin.HandsBack()
		if !due {
			pending, err = tx.ExternalRemovalPending(ctx, runID)
			if err == nil && !pending {
				_, pending, err = tx.ClosedRepair(ctx, runID)
			}
			return err
		}
		_, err = tx.GetOutbox(ctx, HandBackLabelRemovalKey(ready.ItemID))
		if !errors.Is(err, store.ErrNotFound) {
			due = false
			return err
		}
		if origin.InternalHandBack() {
			label = reworkLabel
			return nil
		}
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		if label, err = r.labels(ctx, tx, run.ProjectID); err != nil {
			return err
		}
		var original string
		original, eventID, err = tx.ExternalHandBackLabel(ctx, origin.Key())
		if err != nil {
			return err
		}
		if label == "" || label != original {
			due = false
			pending, err = tx.ExternalRemovalPending(ctx, runID)
			return err
		}
		return ValidateLabelName(label)
	}
	if err := r.store.Read(ctx, selectRemoval); err != nil || !due && !pending {
		return err
	}
	var slot store.RepairSlot
	if err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := selectRemoval(&tx.ReadTx); err != nil {
			return err
		}
		if pending {
			return tx.RetireObsoleteRemoval(ctx, runID, ready.ItemID)
		}
		if !due {
			return nil
		}
		var err error
		slot, err = tx.BeginLabelRemoval(ctx, ready, HandBackLabelRemovalKey(ready.ItemID))
		if err == nil && (slot.Occurrence != "") != (eventID == "") {
			return store.ErrStaleWrite
		}
		return err
	}); err != nil || !due {
		return err
	}
	return r.finishRemoval(ctx, ready, label, eventID, slot)
}

func (r *HandBackLabelRemover) finishRemoval(ctx context.Context, ready domain.ReadyItemPRBinding, label, eventID string, slot store.RepairSlot) error {
	repo, err := parseRepo(ready.Repo)
	if err != nil {
		return err
	}
	key := HandBackLabelRemovalKey(ready.ItemID)
	if slot.Occurrence != "" {
		if r.ClearInternal == nil || label != reworkLabel {
			return domain.ErrAutomationDenied
		}
		if err := r.ClearInternal(ctx, ready, slot); err != nil {
			return err
		}
	} else {
		read := func() (string, error) {
			return r.forge.handBackLabelEvent(ctx, repo, ready.RepositoryID, ready.PRNumber, ready.BaseRef, ready.HeadSHA, label, eventID)
		}
		latest, err := read()
		if err != nil {
			return err
		}
		if latest == eventID {
			if err := r.forge.removeLabel(ctx, repo, ready.PRNumber, label); err != nil {
				return err
			}
			if after, err := read(); err != nil || after != "" {
				return errors.Join(err, domain.ErrAutomationDenied)
			}
		}
	}
	payload, err := json.Marshal(handBackLabelRemoval{
		ItemID: ready.ItemID, RunID: ready.RunID, Repo: ready.Repo, PRNumber: ready.PRNumber,
	})
	if err != nil {
		return err
	}
	return r.store.Write(ctx, func(tx *store.WriteTx) error {
		row, _, err := tx.RecordDispatchedOutbox(ctx, HandBackLabelRemovalKey(ready.ItemID), HandBackLabelRemovalKind, payload)
		if err != nil {
			return err
		}
		if _, err = HandBackLabelBackupPayloadDigests(row); err != nil {
			return err
		}
		return tx.FinishLabelRemoval(ctx, ready, key)
	})
}

func (r *AutomationReader) HandBackLabelEvent(ctx context.Context, pull domain.PullMergeFact, label string) (string, error) {
	if r == nil {
		return "", domain.ErrAutomationUnsupported
	}
	repo, err := parseRepo(pull.Repo)
	if err != nil {
		return "", err
	}
	return r.forge.handBackLabelEvent(ctx, repo, pull.RepositoryID, pull.PRNumber, pull.BaseRef, pull.HeadSHA, label, "")
}

func (f *forge) handBackLabelEvent(ctx context.Context, repo repoRef, repositoryID int64, number int, base, head, label, removing string) (string, error) {
	s := automationScan{forge: f, repo: repo, repositoryID: repositoryID}
	var p automationPR
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo.path(), number)
	if _, _, err := s.read(ctx, path, "", nil, &p); err != nil {
		return "", err
	}
	s.ownerID = p.Base.Repo.Owner.ID
	if s.ownerID <= 0 || p.Number != number || p.Merged == nil || s.validateState(p) != nil || s.validateRefs(p) != nil {
		return "", domain.ErrAutomationDenied
	}
	if p.State != "open" || p.Head.SHA != head || p.Base.Ref != strings.TrimPrefix(base, "refs/heads/") {
		return "", domain.ErrAutomationDenied
	}
	present := slices.ContainsFunc(p.Labels, func(l struct{ Name string }) bool { return l.Name == label })
	if !present && removing == "" {
		return "", nil
	}
	var events []timelineChange
	if _, err := s.timeline(ctx, p, &events); err != nil {
		return "", err
	}
	var latest string
	applied := false
	for _, v := range events {
		if v.Label.Name == label {
			applied = v.Type == "LabeledEvent"
			if applied {
				latest = v.ID
			}
		}
	}
	if applied != present || latest == "" || !present && latest != removing || present && latest == removing && p.approved() {
		return "", domain.ErrAutomationDenied
	}
	if !present {
		return "", nil
	}
	return latest, nil
}

func (f *forge) removeLabel(ctx context.Context, repo repoRef, number int, label string) error {
	path := fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo.path(), number, url.PathEscape(label))
	resp, err := f.do(ctx, http.MethodDelete, repo, path, "", nil)
	if err != nil {
		return fmt.Errorf("remove label: %w", err)
	}
	defer drainAndClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
		return nil
	}
	return fmt.Errorf("remove label: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
}

type HandBackLabelTokenSource struct {
	minter *Minter
	now    func() time.Time
	cache  *tokenCache
}

func NewHandBackLabelTokenSource(m *Minter, now func() time.Time) *HandBackLabelTokenSource {
	return &HandBackLabelTokenSource{minter: m, now: now, cache: newTokenCache(now)}
}

func (*HandBackLabelTokenSource) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.HandBackLabelTokenSource") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (s *HandBackLabelTokenSource) Token(ctx context.Context, repo string) (InstallationToken, error) {
	if s == nil || s.minter == nil || s.now == nil {
		return InstallationToken{}, errors.New("hand-back label token: nil dependency")
	}
	binding, parsed, repositoryID, _, err := s.minter.resolveTrusted(ctx, repo)
	if err != nil {
		return InstallationToken{}, err
	}
	key := tokenCacheKey{
		registrationID: binding.RegistrationID,
		installationID: binding.InstallationID,
		repositoryID:   repositoryID,
	}
	return s.cache.get(ctx, key, func() (InstallationToken, error) {
		return s.minter.mintResolved(ctx, binding, parsed, repositoryID,
			HandBackLabelPermissions, handBackLabelPermissionScopes)
	})
}

func ValidateLabelName(label string) error {
	if label == "" || strings.TrimSpace(label) != label || !utf8.ValidString(label) ||
		utf8.RuneCountInString(label) > 50 || strings.ContainsFunc(label, unicode.IsControl) {
		return errors.New("label name is empty, too long, padded, or holds a control character")
	}
	return nil
}
