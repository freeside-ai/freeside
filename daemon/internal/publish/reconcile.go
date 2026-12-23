package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
)

type Reconciler struct {
	forge *forge

	mu                 sync.Mutex
	cacheEpoch         uint64
	refs               map[string]refCacheEntry
	pulls              map[string]pullCacheEntry
	issues             map[string]issueCacheEntry
	reviewActivity     map[string]reviewActivityCacheEntry
	labelIssues        map[string]labelIssuesCacheEntry
	checkReads         map[string]checkReadCacheEntry
	testLogHostAllowed func(host string) bool
}

type refCacheEntry struct {
	etag string
	obs  RefObservation
}

type pullCacheEntry struct {
	etag string
	obs  PullObservation
}

type issueCacheEntry struct {
	etag string
	obs  IssueObservation
}

type reviewActivityCacheEntry struct {
	reviewsETag      string
	commentsETag     string
	conversationETag string
	reactionsETag    string
	reviews          []PullReview
	comments         []PullReviewComment
	conversation     []PullConversationComment
	reactions        []PullDescriptionReaction
	reactionsRefused bool
}

func refKey(repo, branch string) string {
	return repo + "\x00" + branch
}

func pullKey(repo string, number int) string {
	return fmt.Sprintf("%s\x00%d", repo, number)
}

func issueKey(repo string, number int) string {
	return fmt.Sprintf("%s\x00issue\x00%d", repo, number)
}

func reviewActivityKey(repo string, number int) string {
	return fmt.Sprintf("%s\x00review\x00%d", repo, number)
}

type labelIssuesCacheEntry struct {
	etag   string
	issues []LabelIssue
}

func labelIssuesKey(repo, label string) string {
	return fmt.Sprintf("%s\x00label\x00%s", repo, label)
}

type RefObservation struct {
	Exists      bool
	SHA         string
	NotModified bool
}

type PullObservation struct {
	Number         int
	State          string
	Title          string
	Body           string
	HeadRef        string
	HeadSHA        string
	HeadRepo       string
	BaseRef        string
	BaseRepo       string
	BaseRepoID     int64
	Merged         bool
	MergeCommitSHA string
	Labels         []string
	NotModified    bool
}

type IssueObservation struct {
	Number            int
	State             string
	ClosedByCommitSHA string
	NotModified       bool
}

type PullReviewObservation struct {
	Reviews              []PullReview
	Comments             []PullReviewComment
	ConversationComments []PullConversationComment
	Reactions            []PullDescriptionReaction
	ReactionsUnavailable bool
	NotModified          bool
}

type LabelIssuesObservation struct {
	Issues       []LabelIssue
	RepositoryID int64
	NotModified  bool
}

func NewReconciler(ts TokenSource, client *http.Client, baseURL string) *Reconciler {
	return &Reconciler{
		forge:          newForge(ts, client, baseURL),
		refs:           map[string]refCacheEntry{},
		pulls:          map[string]pullCacheEntry{},
		issues:         map[string]issueCacheEntry{},
		reviewActivity: map[string]reviewActivityCacheEntry{},
		labelIssues:    map[string]labelIssuesCacheEntry{},
		checkReads:     map[string]checkReadCacheEntry{},
	}
}

func (r *Reconciler) ReconcileRef(ctx context.Context, repo, branch string) (RefObservation, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return RefObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if branch == "" {
		return RefObservation{}, errors.New("reconcile: empty branch")
	}
	key := refKey(repo, branch)

	r.mu.Lock()
	entry, cached := r.refs[key]
	epoch := r.cacheEpoch
	r.mu.Unlock()
	etag := ""
	if cached {
		etag = entry.etag
	}

	st, err := r.forge.getRef(ctx, ref, branch, etag)
	if err != nil {
		return RefObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if st.NotModified {
		if !cached {
			return RefObservation{}, errors.New("reconcile: 304 for a request that sent no validator")
		}
		obs := entry.obs
		obs.NotModified = true
		return obs, nil
	}

	obs := RefObservation{Exists: st.Exists, SHA: st.SHA}
	r.mu.Lock()
	if epoch == r.cacheEpoch {
		if st.Exists && st.ETag != "" {
			r.refs[key] = refCacheEntry{etag: st.ETag, obs: obs}
		} else {
			delete(r.refs, key)
		}
	}
	r.mu.Unlock()
	return obs, nil
}

func (r *Reconciler) ReconcilePull(ctx context.Context, repo string, number int) (PullObservation, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return PullObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if number <= 0 {
		return PullObservation{}, fmt.Errorf("reconcile: invalid pull number %d", number)
	}
	key := pullKey(repo, number)

	r.mu.Lock()
	entry, cached := r.pulls[key]
	epoch := r.cacheEpoch
	r.mu.Unlock()
	etag := ""
	if cached {
		etag = entry.etag
	}

	read, err := r.forge.getPR(ctx, ref, number, etag)
	if err != nil {
		return PullObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if read.NotModified {
		if !cached {
			return PullObservation{}, errors.New("reconcile: 304 for a request that sent no validator")
		}
		obs := entry.obs
		obs.NotModified = true
		return obs, nil
	}

	obs := PullObservation{
		Number:         read.PR.Number,
		State:          read.PR.State,
		Title:          read.PR.Title,
		Body:           read.PR.Body,
		HeadRef:        read.PR.HeadRef,
		HeadSHA:        read.PR.HeadSHA,
		HeadRepo:       read.PR.HeadRepo,
		BaseRef:        read.PR.BaseRef,
		BaseRepo:       read.PR.BaseRepo,
		BaseRepoID:     read.PR.BaseRepoID,
		Merged:         read.PR.Merged,
		MergeCommitSHA: read.PR.MergeCommitSHA,
		Labels:         read.PR.Labels,
	}
	r.mu.Lock()
	if epoch == r.cacheEpoch {
		if read.ETag != "" {
			r.pulls[key] = pullCacheEntry{etag: read.ETag, obs: obs}
		} else {
			delete(r.pulls, key)
		}
	}
	r.mu.Unlock()
	return obs, nil
}

func (r *Reconciler) ReconcileIssue(ctx context.Context, repo string, number int) (IssueObservation, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return IssueObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if number <= 0 {
		return IssueObservation{}, fmt.Errorf("reconcile: invalid issue number %d", number)
	}
	key := issueKey(repo, number)

	r.mu.Lock()
	entry, cached := r.issues[key]
	epoch := r.cacheEpoch
	r.mu.Unlock()
	etag := ""
	if cached {
		etag = entry.etag
	}

	read, err := r.forge.getIssue(ctx, ref, number, etag)
	if err != nil {
		return IssueObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if read.NotModified {
		if !cached {
			return IssueObservation{}, errors.New("reconcile: 304 for a request that sent no validator")
		}
		obs := entry.obs
		obs.NotModified = true
		return obs, nil
	}

	obs := IssueObservation{Number: read.Issue.Number, State: read.Issue.State}
	if read.Issue.State == "closed" {
		commit, eventNodeID, err := r.forge.issueClosingCommit(ctx, ref, number)
		if err != nil {
			return IssueObservation{}, fmt.Errorf("reconcile: %w", err)
		}
		if commit == "" {
			commit, err = r.forge.issueClosureAttribution(ctx, ref, number, eventNodeID)
			if err != nil {
				return IssueObservation{}, fmt.Errorf("reconcile: %w", err)
			}
		}
		obs.ClosedByCommitSHA = commit
	}
	r.mu.Lock()
	if epoch == r.cacheEpoch {
		if read.ETag != "" && (obs.State != "closed" || obs.ClosedByCommitSHA != "") {
			r.issues[key] = issueCacheEntry{etag: read.ETag, obs: obs}
		} else {
			delete(r.issues, key)
		}
	}
	r.mu.Unlock()
	return obs, nil
}

func (r *Reconciler) RepositoryID(ctx context.Context, repo string) (int64, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return 0, fmt.Errorf("reconcile: %w", err)
	}
	id, err := r.forge.getRepositoryID(ctx, ref)
	if err != nil {
		return 0, fmt.Errorf("reconcile: %w", err)
	}
	return id, nil
}

func (r *Reconciler) ReconcilePullReviewActivity(ctx context.Context, repo string, number int) (PullReviewObservation, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if number <= 0 {
		return PullReviewObservation{}, fmt.Errorf("reconcile: invalid pull number %d", number)
	}
	key := reviewActivityKey(repo, number)

	r.mu.Lock()
	entry := r.reviewActivity[key]
	epoch := r.cacheEpoch
	r.mu.Unlock()

	reviewsRead, err := r.forge.getPullReviews(ctx, ref, number, entry.reviewsETag)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	commentsRead, err := r.forge.getPullReviewComments(ctx, ref, number, entry.commentsETag)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	conversationRead, err := r.forge.getPullConversationComments(ctx, ref, number, entry.conversationETag)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	reactionsRead, err := r.forge.getIssueReactions(ctx, ref, number, entry.reactionsETag)
	reactionsRefused := false
	if err != nil {
		if !refusedRead(err) {
			return PullReviewObservation{}, fmt.Errorf("reconcile: %w", err)
		}
		reactionsRefused = true
	}

	reviews, reviewsETag, err := resolveListPart(reviewsRead, entry.reviewsETag, entry.reviews)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile reviews: %w", err)
	}
	comments, commentsETag, err := resolveListPart(commentsRead, entry.commentsETag, entry.comments)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile review comments: %w", err)
	}
	conversation, conversationETag, err := resolveListPart(conversationRead, entry.conversationETag, entry.conversation)
	if err != nil {
		return PullReviewObservation{}, fmt.Errorf("reconcile conversation comments: %w", err)
	}
	var reactions []PullDescriptionReaction
	reactionsETag := ""
	reactionsUnchanged := entry.reactionsRefused
	if !reactionsRefused {
		reactions, reactionsETag, err = resolveListPart(reactionsRead, entry.reactionsETag, entry.reactions)
		if err != nil {
			return PullReviewObservation{}, fmt.Errorf("reconcile reactions: %w", err)
		}
		reactionsUnchanged = reactionsRead.NotModified
	}

	obs := PullReviewObservation{
		Reviews: reviews, Comments: comments, ConversationComments: conversation, Reactions: reactions,
		ReactionsUnavailable: reactionsRefused,
		NotModified: reviewsRead.NotModified && commentsRead.NotModified &&
			conversationRead.NotModified && reactionsUnchanged,
	}
	r.mu.Lock()
	if epoch == r.cacheEpoch {
		r.reviewActivity[key] = reviewActivityCacheEntry{
			reviewsETag: reviewsETag, commentsETag: commentsETag,
			conversationETag: conversationETag, reactionsETag: reactionsETag,
			reviews: reviews, comments: comments, conversation: conversation, reactions: reactions,
			reactionsRefused: reactionsRefused,
		}
	}
	r.mu.Unlock()
	return obs, nil
}

func (r *Reconciler) ReconcileLabelIssues(ctx context.Context, repo, label string) (LabelIssuesObservation, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return LabelIssuesObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	if label == "" {
		return LabelIssuesObservation{}, errors.New("reconcile: empty label")
	}
	key := labelIssuesKey(repo, label)

	r.mu.Lock()
	entry := r.labelIssues[key]
	epoch := r.cacheEpoch
	r.mu.Unlock()

	repositoryID, err := r.forge.getRepositoryID(ctx, ref)
	if err != nil {
		return LabelIssuesObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	read, err := r.forge.getLabelIssues(ctx, ref, label, entry.etag)
	if err != nil {
		return LabelIssuesObservation{}, fmt.Errorf("reconcile: %w", err)
	}
	issues, etag, err := resolveListPart(read, entry.etag, entry.issues)
	if err != nil {
		return LabelIssuesObservation{}, fmt.Errorf("reconcile label issues: %w", err)
	}
	obs := LabelIssuesObservation{Issues: issues, RepositoryID: repositoryID, NotModified: read.NotModified}
	r.mu.Lock()
	if epoch == r.cacheEpoch {
		if etag != "" {
			r.labelIssues[key] = labelIssuesCacheEntry{etag: etag, issues: issues}
		} else {
			delete(r.labelIssues, key)
		}
	}
	r.mu.Unlock()
	return obs, nil
}

func (r *Reconciler) EvictLabelIssues(repo, label string) {
	r.mu.Lock()
	r.cacheEpoch++
	delete(r.labelIssues, labelIssuesKey(repo, label))
	r.mu.Unlock()
}

func (r *Reconciler) EvictRef(repo, branch string) {
	r.mu.Lock()
	r.cacheEpoch++
	delete(r.refs, refKey(repo, branch))
	r.mu.Unlock()
}

func (r *Reconciler) EvictPull(repo string, number int) {
	r.mu.Lock()
	r.cacheEpoch++
	delete(r.pulls, pullKey(repo, number))
	r.mu.Unlock()
}

func (r *Reconciler) EvictIssue(repo string, number int) {
	r.mu.Lock()
	r.cacheEpoch++
	delete(r.issues, issueKey(repo, number))
	r.mu.Unlock()
}

func (r *Reconciler) EvictPullReviewActivity(repo string, number int) {
	r.mu.Lock()
	r.cacheEpoch++
	delete(r.reviewActivity, reviewActivityKey(repo, number))
	r.mu.Unlock()
}

func resolveListPart[E any](read listRead[E], sentETag string, cached []E) ([]E, string, error) {
	if read.NotModified {
		if sentETag == "" {
			return nil, "", errors.New("304 for a request that sent no validator")
		}
		return cached, sentETag, nil
	}
	return read.Items, read.ETag, nil
}
