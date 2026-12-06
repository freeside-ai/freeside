package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	store    *store.Store
	forge    *forge
	labels   HandBackLabelLookup
	projects keyedrun.Group[domain.ProjectID]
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
		ready domain.ReadyItemPRBinding
		label string
		due   bool
	)
	if err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if ready, due, err = tx.HandBackReadyBinding(ctx, runID); err != nil || !due {
			return err
		}
		_, err = tx.GetOutbox(ctx, HandBackLabelRemovalKey(ready.ItemID))
		if !errors.Is(err, store.ErrNotFound) {
			due = false
			return err
		}
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		if label, err = r.labels(ctx, tx, run.ProjectID); err != nil {
			return err
		}
		if label == "" {
			due = false
			return nil
		}
		return ValidateLabelName(label)
	}); err != nil || !due {
		return err
	}
	return r.removeFor(ctx, ready, label)
}

func (r *HandBackLabelRemover) removeFor(ctx context.Context, ready domain.ReadyItemPRBinding, label string) error {
	repo, err := parseRepo(ready.Repo)
	if err != nil {
		return err
	}
	if err := r.forge.removeLabel(ctx, repo, ready.PRNumber, label); err != nil {
		return err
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
		_, err = HandBackLabelBackupPayloadDigests(row)
		return err
	})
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
