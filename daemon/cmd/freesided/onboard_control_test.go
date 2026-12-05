package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	onboardTestRegID        = int64(91)
	onboardTestInstID       = int64(777)
	onboardTestAccountID    = int64(42)
	onboardTestServedRepoID = int64(44)
	onboardTestNewRepoID    = int64(55)
	onboardTestNoImgRepoID  = int64(66)
	onboardTestReviewDigest = "sha256:review"
	onboardTestBaseImage    = "ghcr.io/example/agent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	onboardTestBaseBuildRef = "local/agent:test"
	onboardTestRecipeBody   = `{"commands":[["go","test","./..."]],"capture":"none"}`
)

// onboardGitHubFixture stands in for GitHub's App, installation-grant, token,
// and workflow-audit endpoints so in-daemon and stopped-daemon onboarding can
// execute full flows with no external network calls.
type onboardGitHubFixture struct {
	mu          sync.Mutex
	grantedIDs  []int64
	reposByID   map[int64]onboardGitHubRepo
	reposByName map[string]onboardGitHubRepo
	server      *httptest.Server
}

type onboardGitHubRepo struct {
	id     int64
	owner  string
	name   string
	branch string
	tipSHA string
}

func newOnboardGitHubFixture(t *testing.T, grantedIDs []int64, repos ...onboardGitHubRepo) *onboardGitHubFixture {
	t.Helper()
	f := &onboardGitHubFixture{
		grantedIDs:  slices.Clone(grantedIDs),
		reposByID:   map[int64]onboardGitHubRepo{},
		reposByName: map[string]onboardGitHubRepo{},
	}
	for _, repo := range repos {
		f.reposByID[repo.id] = repo
		f.reposByName[repo.owner+"/"+repo.name] = repo
	}
	f.server = httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(f.handle)))
	t.Cleanup(f.server.Close)
	return f
}

func (f *onboardGitHubFixture) setGranted(ids ...int64) {
	f.mu.Lock()
	f.grantedIDs = slices.Clone(ids)
	f.mu.Unlock()
}

func (f *onboardGitHubFixture) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	granted := slices.Clone(f.grantedIDs)
	reposByID := maps.Clone(f.reposByID)
	reposByName := maps.Clone(f.reposByName)
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id":                   onboardTestInstID,
			"app_id":               onboardTestRegID,
			"target_id":            onboardTestAccountID,
			"repository_selection": "selected",
			"account":              map[string]any{"login": "example", "id": onboardTestAccountID},
		}})
		return
	case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", onboardTestInstID):
		var req struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Permissions) == 0 {
			req.Permissions = map[string]string{"metadata": "read"}
		}
		resp := map[string]any{
			"token":                "ghs_test_onboarding_token",
			"expires_at":           time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			"permissions":          req.Permissions,
			"repository_selection": "selected",
		}
		if len(req.RepositoryIDs) > 0 {
			var list []map[string]any
			for _, id := range req.RepositoryIDs {
				repo := reposByID[id]
				list = append(list, map[string]any{
					"id":        repo.id,
					"name":      repo.name,
					"full_name": repo.owner + "/" + repo.name,
				})
			}
			resp["repositories"] = list
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(resp)
		return
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		var list []map[string]any
		for _, id := range granted {
			list = append(list, map[string]any{"id": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count":  len(list),
			"repositories": list,
		})
		return
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/repos/") {
		rest := strings.TrimPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) == 3 {
			full := parts[0] + "/" + parts[1]
			repo, ok := reposByName[full]
			if ok {
				f.handleRepoAudit(w, r, repo, parts[2])
				return
			}
		}
	}
	http.NotFound(w, r)
}

func (f *onboardGitHubFixture) handleRepoAudit(w http.ResponseWriter, r *http.Request, repo onboardGitHubRepo, suffix string) {
	const wfYAML = "name: ci\non: [pull_request]\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
	switch suffix {
	case "git/ref/heads/" + repo.branch:
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"sha":%q}}`, repo.branch, repo.tipSHA)
	case "actions/permissions/workflow":
		_, _ = io.WriteString(w, `{"default_workflow_permissions":"read","can_approve_pull_request_reviews":false}`)
	case "actions/permissions":
		_, _ = io.WriteString(w, `{"enabled":true,"allowed_actions":"all"}`)
	case "actions/workflows":
		_, _ = io.WriteString(w, `{"total_count":1,"workflows":[{"path":".github/workflows/ci.yml","state":"active"}]}`)
	case "git/trees/" + repo.tipSHA:
		_, _ = io.WriteString(w, `{"truncated":false,"tree":[{"path":".github/workflows/ci.yml","type":"blob","sha":"wf-blob"}]}`)
	case "contents/.github/workflows/ci.yml":
		encoded := base64.StdEncoding.EncodeToString([]byte(wfYAML))
		_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q,"sha":"wf-blob","path":".github/workflows/ci.yml"}`, encoded)
	case "environments":
		_, _ = io.WriteString(w, `{"total_count":0,"environments":[]}`)
	case "actions/runners":
		_, _ = io.WriteString(w, `{"total_count":0,"runners":[]}`)
	case "branches/" + repo.branch + "/protection":
		_, _ = io.WriteString(w, `{"required_status_checks":{"contexts":["ci"]},"enforce_admins":{"enabled":true}}`)
	case "rulesets":
		_, _ = io.WriteString(w, `[]`)
	default:
		http.NotFound(w, r)
	}
}

type fakeOnboardImageBuilder struct {
	st         *store.Store
	stderr     io.Writer
	beforeDone func(ctx context.Context, stderr io.Writer) error
}

func (b fakeOnboardImageBuilder) Build(ctx context.Context, req projectimage.Request) (domain.ProjectImage, error) {
	if b.stderr != nil {
		_, _ = fmt.Fprintf(b.stderr, "project-image: building %s at %s\n", req.Repository, req.CommitSHA)
	}
	if b.beforeDone != nil {
		if err := b.beforeDone(ctx, b.stderr); err != nil {
			return domain.ProjectImage{}, err
		}
	}
	imageName := req.ImageName
	if imageName == "" {
		imageName = "project"
	}
	registry := strings.TrimSuffix(req.Registry, "/")
	if registry == "" {
		registry = "ghcr.io/example"
	}
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository:         req.Repository,
		RepositoryID:       req.RepositoryID,
		CommitSHA:          req.CommitSHA,
		RecipeDigest:       verify.RecipeDigest(req.Recipe),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       req.BaseImageRef,
		ImageRef: domain.ImageRef(
			registry + "/" + imageName + "@sha256:" + strings.Repeat("d", 64),
		),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("1", 64),
			PackageLockSHA256: strings.Repeat("2", 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		return domain.ProjectImage{}, err
	}
	if err := b.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(ctx, image)
	}); err != nil {
		return domain.ProjectImage{}, err
	}
	return image, nil
}

// daemonOnboardFixture composes an executing prod's control socket, database
// lock, App authority writer lock, store, janitor, scheduler, rebuild gate,
// and OnboardHost against a local fake GitHub server.
type daemonOnboardFixture struct {
	root       string
	dbPath     string
	stateDir   string
	credsDir   string
	tempDir    string
	container  string
	recipePath string
	sourceDir  string
	commitSHA  string

	st            *store.Store
	dbLock        *daemonlock.Lock
	authorityLock *publish.AuthorityWriterLock
	authority     *publish.InstallationAuthorityStore
	keystore      *publish.Keystore
	janitor       *publish.InstallationJanitor
	sched         *scheduler.Scheduler
	running       *engine.RunningWork
	memory        *engine.DaemonMemory
	rebuild       *engine.ProjectImageRebuild
	host          *daemoncompose.OnboardHost
	pairing       *pairingControl
	github        *onboardGitHubFixture
}

type daemonOnboardOptions struct {
	stopped       bool
	env           environment
	noHost        bool
	noRebuild     bool
	credsDir      string
	servedRepos   []int64
	quarantined   bool
	builderHook   func(ctx context.Context, stderr io.Writer) error
	storeOpts     store.Options
	extraRepos    []onboardGitHubRepo
	readinessGate engine.ProjectReadinessGate
	onboardDeps   onboardControlDeps
	wrapControl   func(http.Handler) http.Handler // wraps every control-socket request
	sourceDir     string
	commitSHA     string
	recipePath    string
}

func newDaemonOnboardFixture(t *testing.T, opts daemonOnboardOptions) *daemonOnboardFixture {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "daemon", "freeside.db")
	stateDir := filepath.Join(root, "state")
	credsDir := opts.credsDir
	if credsDir == "" {
		credsDir = filepath.Join(root, "credentials")
	}
	tempDir := filepath.Join(root, "rebuild-temp")
	for _, dir := range []string{filepath.Dir(dbPath), stateDir, credsDir, tempDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	containerBin := filepath.Join(root, "bin", "container")
	if err := os.MkdirAll(filepath.Dir(containerBin), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, containerBin, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	recipePath := opts.recipePath
	if recipePath == "" {
		recipePath = filepath.Join(root, "verify.json")
		if err := os.WriteFile(recipePath, []byte(onboardTestRecipeBody), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sourceDir, commitSHA := opts.sourceDir, opts.commitSHA
	if sourceDir == "" {
		sourceDir = filepath.Join(root, "source")
		if err := os.MkdirAll(filepath.Join(sourceDir, ".freeside"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourceDir, ".freeside", "verify.json"), []byte(onboardTestRecipeBody), 0o600); err != nil {
			t.Fatal(err)
		}
		deputyTestGit(t, sourceDir, "init", "-q")
		deputyTestGit(t, sourceDir, "add", ".")
		deputyTestGit(t, sourceDir, "commit", "-qm", "recipe")
		commitSHA = strings.TrimSpace(deputyTestGit(t, sourceDir, "rev-parse", "HEAD"))
	}

	seedTemplateStore(t, dbPath)
	var dbLock *daemonlock.Lock
	if !opts.stopped {
		var err error
		dbLock, err = daemonlock.Acquire(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dbLock.Close() })
	}
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, opts.storeOpts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authorityLock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authorityLock.Close() })
	authority, err := publish.NewInstallationAuthorityStore(authorityLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(authorityLock, credsDir)
	if err != nil {
		t.Fatal(err)
	}
	app := publish.AppCredentials{
		Owner: "example", OwnerID: onboardTestAccountID, Visibility: publish.AppVisibilityPublic,
		AppID: onboardTestRegID, Name: "Freeside Example", Slug: "freeside-example",
		ClientID: "Iv1.example", Key: setupTestKey(t),
	}
	if err := ks.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
		t.Fatal(err)
	}
	if err := authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations = []publish.TrustedInstallationRecord{{
			InstallationID: onboardTestInstID,
			Account:        "example",
			AccountID:      onboardTestAccountID,
			RepositoryIDs:  []int64{onboardTestServedRepoID},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if opts.quarantined {
		if err := authority.RecordInstallationQuarantine(publish.InstallationRemovalRecord{
			RegistrationID: onboardTestRegID, InstallationID: onboardTestInstID, AccountID: onboardTestAccountID,
			Reason: publish.InstallationRemovalGrantDrift, RequestedAt: time.Now().UTC(),
			ObservedRepositoryIDs: []int64{onboardTestServedRepoID, onboardTestNewRepoID},
		}); err != nil {
			t.Fatal(err)
		}
	}

	repos := append([]onboardGitHubRepo{
		{id: onboardTestServedRepoID, owner: "example", name: "served", branch: "main", tipSHA: commitSHA},
		{id: onboardTestNewRepoID, owner: "example", name: "second", branch: "main", tipSHA: commitSHA},
		{id: onboardTestNoImgRepoID, owner: "example", name: "noimg", branch: "main", tipSHA: commitSHA},
	}, opts.extraRepos...)
	github := newOnboardGitHubFixture(t, []int64{onboardTestServedRepoID}, repos...)

	if opts.stopped {
		return &daemonOnboardFixture{
			root: root, dbPath: dbPath, stateDir: stateDir, credsDir: credsDir,
			tempDir: tempDir, container: containerBin, recipePath: recipePath,
			sourceDir: sourceDir, commitSHA: commitSHA,
			st: st, authorityLock: authorityLock, authority: authority,
			keystore: ks, github: github,
		}
	}

	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	janitor, err := publish.NewInstallationJanitor(
		ks, github.server.Client(), github.server.URL, authority, authority, recorder, recorder,
		time.Now, daemoncompose.DefaultJanitorRemovalBound,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := janitor.RunScheduledPass(t.Context()); err != nil {
		t.Fatal(err)
	}

	sched, err := scheduler.New(st, domain.ModeUnattended, func() time.Time { return time.Now().UTC() },
		map[domain.ScheduleKind]scheduler.Registration{
			domain.ScheduleInstallationPoll: daemoncompose.InstallPollRegistration(authority, janitor),
		})
	if err != nil {
		t.Fatal(err)
	}
	schedCtx, cancelSched := context.WithCancel(t.Context())
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		_ = sched.Run(schedCtx, 50*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancelSched()
		<-schedDone
	})

	running := engine.NewRunningWork()
	memory := &engine.DaemonMemory{
		Store: st,
		Bound: ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone},
		Now:   time.Now,
	}
	var rebuild *engine.ProjectImageRebuild
	if !opts.noRebuild {
		rebuild = &engine.ProjectImageRebuild{
			BuildLimit: 1,
			Memory:     memory,
			Inputs:     projectimage.BuildInputs{BaseBuildRef: onboardTestBaseBuildRef},
		}
	}

	served := opts.servedRepos
	if served == nil {
		served = []int64{onboardTestServedRepoID}
	}
	var host *daemoncompose.OnboardHost
	if !opts.noHost {
		hostTemp := tempDir
		if opts.noRebuild {
			hostTemp = ""
		}
		host = daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
			Store:          st,
			Authority:      authority,
			Keystore:       ks,
			Janitor:        janitor,
			Rebuild:        rebuild,
			Running:        running,
			Memory:         memory,
			StateDir:       stateDir,
			CredentialsDir: credsDir,
			ContainerPath:  containerBin,
			TempDir:        hostTemp,
			ServedRepos:    served,
			Client:         github.server.Client(),
			APIBase:        github.server.URL,
			RemoteBase:     "https://github.com",
			NewBuilder: func(_ publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error) {
				return fakeOnboardImageBuilder{st: st, stderr: stderr, beforeDone: opts.builderHook}, nil
			},
		})
		host.SetScheduler(sched)
		t.Cleanup(func() { _ = host.Close(context.Background()) })
	}

	env := opts.env
	if env == "" {
		env = environmentProd
	}
	pairing, err := newPairingControl(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	pairing.onboardDeps = opts.onboardDeps
	pairing.configure("http://127.0.0.1:0", func(context.Context) (string, domain.PairingCode, error) {
		return "", domain.PairingCode{}, errors.New("unused")
	})
	socket := pairingControlSocket{
		pairing:     pairing,
		environment: env,
		execution:   executionClaude,
	}
	socket.RegisterRoutes(daemoncompose.ControlRouteInputs{
		Store:                st,
		Running:              running,
		Execution:            daemoncompose.ExecutionConfigured,
		RepositoryIDs:        served,
		ProjectReadinessGate: opts.readinessGate,
		Onboard:              host,
	})
	if opts.wrapControl != nil {
		pairing.server.Handler = opts.wrapControl(pairing.server.Handler)
	}
	if err := pairing.publish(); err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = pairing.Serve()
	}()
	t.Cleanup(func() {
		_ = pairing.Close()
		<-serveDone
	})

	return &daemonOnboardFixture{
		root: root, dbPath: dbPath, stateDir: stateDir, credsDir: credsDir,
		tempDir: tempDir, container: containerBin, recipePath: recipePath,
		sourceDir: sourceDir, commitSHA: commitSHA,
		st: st, dbLock: dbLock, authorityLock: authorityLock, authority: authority,
		keystore: ks, janitor: janitor, sched: sched, running: running, memory: memory,
		rebuild: rebuild, host: host, pairing: pairing, github: github,
	}
}

func (f *daemonOnboardFixture) baseArgs(repo string, repoID int64) []string {
	return []string{
		repo,
		"-db", f.dbPath,
		"-state-dir", f.stateDir,
		"-credentials-dir", f.credsDir,
		"-registration-id", strconv.FormatInt(onboardTestRegID, 10),
		"-repository-id", strconv.FormatInt(repoID, 10),
		"-account", "example",
		"-account-id", strconv.FormatInt(onboardTestAccountID, 10),
		"-installation-id", strconv.FormatInt(onboardTestInstID, 10),
		"-commit", f.commitSHA,
		"-base-ref", "main",
		"-base-image", onboardTestBaseImage,
		"-base-build-ref", onboardTestBaseBuildRef,
		"-registry", "ghcr.io/example",
		"-image-name", "project",
		"-review-config-digest", onboardTestReviewDigest,
		"-recipe", f.recipePath,
	}
}

func (f *daemonOnboardFixture) noImageArgs(repo string, repoID int64, project string) []string {
	return []string{
		repo,
		"-db", f.dbPath,
		"-state-dir", f.stateDir,
		"-credentials-dir", f.credsDir,
		"-registration-id", strconv.FormatInt(onboardTestRegID, 10),
		"-repository-id", strconv.FormatInt(repoID, 10),
		"-commit", f.commitSHA,
		"-base-ref", "main",
		"-review-config-digest", onboardTestReviewDigest,
		"-no-image",
		"-project", project,
		"-source", f.sourceDir,
	}
}

func (f *daemonOnboardFixture) recoverArgs(repo string, repoID int64) []string {
	return []string{
		repo,
		"-db", f.dbPath,
		"-state-dir", f.stateDir,
		"-credentials-dir", f.credsDir,
		"-registration-id", strconv.FormatInt(onboardTestRegID, 10),
		"-repository-id", strconv.FormatInt(repoID, 10),
		"-account", "example",
		"-account-id", strconv.FormatInt(onboardTestAccountID, 10),
		"-commit", f.commitSHA,
		"-base-ref", "main",
		"-base-image", onboardTestBaseImage,
		"-base-build-ref", onboardTestBaseBuildRef,
		"-review-config-digest", onboardTestReviewDigest,
		"-recipe", f.recipePath,
		"-recover-installation", strconv.FormatInt(onboardTestInstID, 10),
	}
}

// runStopped executes args against a stopped-daemon store/authority using the
// real stopped-daemon onboard environment wired to the local fake GitHub server
// and fake image builder.
func runStoppedOnboard(
	ctx context.Context,
	st *store.Store,
	authority *publish.InstallationAuthorityStore,
	ks *publish.Keystore,
	github *onboardGitHubFixture,
	args []string,
	stdout, stderr io.Writer,
) (err error) {
	cfg, err := parseOnboardConfig(args, stderr)
	if err != nil {
		return err
	}
	defer func() { err = withIntentRecovery(err, args) }()
	recipe, err := readOnboardRecipe(ctx, cfg)
	if err != nil {
		return err
	}
	if cfg.NoImage {
		if err := operations.CheckNoImageProject(
			ctx, st, cfg.Project, cfg.Repository, cfg.RepositoryID, cfg.BaseRef,
		); err != nil {
			return err
		}
	}
	env := newStoppedDaemonOnboardEnv(
		st, authority, ks,
		github.server.Client(), github.server.URL, "https://github.com",
		stdout, stderr,
	)
	env.newBuilder = func(_ onboardConfig, st *store.Store, _ publish.TokenSource, buildStderr io.Writer) (operations.ProjectImageBuilder, error) {
		return fakeOnboardImageBuilder{st: st, stderr: buildStderr}, nil
	}
	return runOnboardWithEnv(ctx, cfg, args, recipe, env)
}

func (f *daemonOnboardFixture) run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if f.pairing != nil {
		return runOnboardCommand(ctx, args, stdout, stderr)
	}
	return runStoppedOnboard(ctx, f.st, f.authority, f.keystore, f.github, args, stdout, stderr)
}

type onboardIntentOutput struct {
	Status          string                        `json:"status"`
	Pending         publish.PendingEnvelopeRecord `json:"pending"`
	InstallationURL string                        `json:"installation_url"`
	Next            string                        `json:"next"`
}

func decodeNormalizedIntent(t *testing.T, raw []byte) onboardIntentOutput {
	t.Helper()
	var got onboardIntentOutput
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode intent output: %v (%s)", err, string(raw))
	}
	got.Pending.ExpiresAt = time.Time{}
	return got
}

func decodeNormalizedOnboardResult(t *testing.T, raw []byte) (rawResult, normalized operations.OnboardResult) {
	t.Helper()
	if err := json.Unmarshal(raw, &rawResult); err != nil {
		t.Fatalf("decode onboard result: %v (%s)", err, string(raw))
	}
	normalized = rawResult
	if normalized.Installation.Pending != nil {
		pending := *normalized.Installation.Pending
		pending.ExpiresAt = time.Time{}
		normalized.Installation.Pending = &pending
		// ApprovalDigest hashes Installation.Pending.ExpiresAt, so normalize
		// it alongside the timestamp when a pending envelope is bound.
		normalized.ApprovalDigest = ""
	}
	normalized.Review.Approved.Audit.Audit.AuditedAt = time.Time{}
	normalized.Review.Observed.Audit.Audit.AuditedAt = time.Time{}
	return rawResult, normalized
}

func normalizedAuthority(t *testing.T, authority *publish.InstallationAuthorityStore) publish.InstallationAuthority {
	t.Helper()
	snap, err := authority.InstallationAuthority(t.Context(), onboardTestRegID)
	if err != nil {
		t.Fatalf("InstallationAuthority: %v", err)
	}
	if snap.Pending != nil {
		pending := *snap.Pending
		pending.ExpiresAt = time.Time{}
		snap.Pending = &pending
	}
	return snap
}

// TestOnboardRunsInExecutingProdMatchesStoppedDaemon exercises every form of
// freesided onboard over a live executing prod's control socket (intent,
// -replace-intent, -resume, -approve with image build, -no-image, and
// -recover-installation), running the exact same sequence from the same
// starting state against a stopped daemon and comparing each form's decoded
// stdout plus the resulting authority entry, active trust profiles, admitted
// image, and recipe binding (normalizing only timestamps).
func TestOnboardRunsInExecutingProdMatchesStoppedDaemon(t *testing.T) {
	t.Parallel()
	// Use a daemon-opened store carrying ApprovedRecipes, AdmissionFloors, and
	// ApprovedCredentialModes to confirm onboarding writes succeed on the
	// daemon's real store options.
	approvedRecipe := verify.RecipeDigest([]byte(onboardTestRecipeBody))
	live := newDaemonOnboardFixture(t, daemonOnboardOptions{
		storeOpts: store.Options{
			ApprovedRecipes: map[domain.Digest]bool{approvedRecipe: true},
			AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeUnattended: daemoncompose.AdmissionCapabilitySnapshot(domain.ModeUnattended),
			},
			ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		},
	})
	stopped := newDaemonOnboardFixture(t, daemonOnboardOptions{
		stopped:    true,
		sourceDir:  live.sourceDir,
		commitSHA:  live.commitSHA,
		recipePath: live.recipePath,
	})

	runBothIntent := func(label string, liveArgs, stoppedArgs []string) onboardIntentOutput {
		t.Helper()
		var liveOut, liveErr, stoppedOut, stoppedErr bytes.Buffer
		if err := live.run(t.Context(), liveArgs, &liveOut, &liveErr); err != nil {
			t.Fatalf("%s (in-daemon): %v (stderr: %s)", label, err, liveErr.String())
		}
		if err := stopped.run(t.Context(), stoppedArgs, &stoppedOut, &stoppedErr); err != nil {
			t.Fatalf("%s (stopped): %v (stderr: %s)", label, err, stoppedErr.String())
		}
		gotLive := decodeNormalizedIntent(t, liveOut.Bytes())
		gotStopped := decodeNormalizedIntent(t, stoppedOut.Bytes())
		if !reflect.DeepEqual(gotLive, gotStopped) {
			t.Fatalf("%s decoded stdout differs:\nin-daemon: %+v\nstopped:   %+v", label, gotLive, gotStopped)
		}
		return gotLive
	}

	runBothResult := func(label string, liveArgs, stoppedArgs []string) (operations.OnboardResult, operations.OnboardResult, string) {
		t.Helper()
		var liveOut, liveErr, stoppedOut, stoppedErr bytes.Buffer
		if err := live.run(t.Context(), liveArgs, &liveOut, &liveErr); err != nil {
			t.Fatalf("%s (in-daemon): %v (stderr: %s)", label, err, liveErr.String())
		}
		if err := stopped.run(t.Context(), stoppedArgs, &stoppedOut, &stoppedErr); err != nil {
			t.Fatalf("%s (stopped): %v (stderr: %s)", label, err, stoppedErr.String())
		}
		rawLive, normLive := decodeNormalizedOnboardResult(t, liveOut.Bytes())
		rawStopped, normStopped := decodeNormalizedOnboardResult(t, stoppedOut.Bytes())
		if !reflect.DeepEqual(normLive, normStopped) {
			t.Fatalf("%s decoded stdout differs:\nin-daemon: %+v\nstopped:   %+v", label, normLive, normStopped)
		}
		return rawLive, rawStopped, liveErr.String()
	}

	// 1. First run records an intent on both sides.
	liveArgs := live.baseArgs("example/second", onboardTestNewRepoID)
	stoppedArgs := stopped.baseArgs("example/second", onboardTestNewRepoID)
	intent1 := runBothIntent("first intent", liveArgs, stoppedArgs)
	if intent1.Status != "installation_pending" ||
		intent1.Pending.DurableIntentRevision <= 0 ||
		!slices.Equal(intent1.Pending.ExpectedRepositoryIDs, []int64{onboardTestServedRepoID, onboardTestNewRepoID}) {
		t.Fatalf("first intent = %+v", intent1)
	}

	// 2. -replace-intent bumps the revision identically on both sides.
	intent2 := runBothIntent("-replace-intent",
		append(slices.Clone(liveArgs), "-replace-intent"),
		append(slices.Clone(stoppedArgs), "-replace-intent"),
	)
	if intent2.Status != "installation_pending" ||
		intent2.Pending.DurableIntentRevision != intent1.Pending.DurableIntentRevision+1 {
		t.Fatalf("replace-intent = %+v, want revision %d", intent2, intent1.Pending.DurableIntentRevision+1)
	}

	// 3. Grant lands on both GitHub stand-ins; -resume resolves through the
	// daemon's scheduler + janitor and matches the stopped-daemon review.
	live.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	stopped.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	reviewResult, stoppedReviewResult, liveReviewErr := runBothResult("-resume review",
		append(slices.Clone(liveArgs), "-resume"),
		append(slices.Clone(stoppedArgs), "-resume"),
	)
	if reviewResult.Status != "review_required" || reviewResult.ApprovalDigest == "" || stoppedReviewResult.ApprovalDigest == "" {
		t.Fatalf("review results = (%+v, %+v), want review_required with approval_digest", reviewResult, stoppedReviewResult)
	}
	if !strings.Contains(liveReviewErr, "onboard: waiting for the installation grant") ||
		!strings.Contains(liveReviewErr, "pending installation intent expires") {
		t.Fatalf("review stderr = %q, want wait and intent expiry notices", liveReviewErr)
	}

	// 4. -approve (flags-first order) promotes the installation, runs the gated
	// image build, and activates the trust profile identically on both sides.
	liveFlagsFirst := append(slices.Clone(liveArgs[1:]), "-resume", "-approve", string(reviewResult.ApprovalDigest), liveArgs[0])
	stoppedFlagsFirst := append(slices.Clone(stoppedArgs[1:]), "-resume", "-approve", string(stoppedReviewResult.ApprovalDigest), stoppedArgs[0])
	approveResult, _, liveApproveErr := runBothResult("-approve", liveFlagsFirst, stoppedFlagsFirst)
	if approveResult.Status != "complete" || approveResult.ProjectImage == nil ||
		approveResult.Profile.RepositoryID != onboardTestNewRepoID {
		t.Fatalf("approve result = %+v, want complete with project image", approveResult)
	}
	if !strings.Contains(liveApproveErr, "project-image: building example/second") {
		t.Fatalf("approve stderr = %q, want streamed build notice", liveApproveErr)
	}

	// 5. -no-image review + approve on a trusted repository matches on both
	// sides and writes the same recipe_binding setting with no image built.
	for _, f := range []*daemonOnboardFixture{live, stopped} {
		f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID, onboardTestNoImgRepoID)
		if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
			doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{
				onboardTestServedRepoID, onboardTestNewRepoID, onboardTestNoImgRepoID,
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	liveNoImgArgs := live.noImageArgs("example/noimg", onboardTestNoImgRepoID, "project-noimg")
	stoppedNoImgArgs := stopped.noImageArgs("example/noimg", onboardTestNoImgRepoID, "project-noimg")
	noImgReview, stoppedNoImgReview, _ := runBothResult("-no-image review", liveNoImgArgs, stoppedNoImgArgs)
	noImgApprove, _, _ := runBothResult("-no-image approve",
		append(slices.Clone(liveNoImgArgs), "-approve", string(noImgReview.ApprovalDigest)),
		append(slices.Clone(stoppedNoImgArgs), "-approve", string(stoppedNoImgReview.ApprovalDigest)),
	)
	if noImgApprove.Status != "complete" || noImgApprove.ProjectImage != nil ||
		noImgApprove.RecipeBinding == nil || noImgApprove.RecipeBinding.ProjectID != "project-noimg" {
		t.Fatalf("-no-image approve = %+v", noImgApprove)
	}

	// Compare final durable records: authority entry, active trust profiles,
	// admitted image, and recipe binding.
	liveAuth := normalizedAuthority(t, live.authority)
	stoppedAuth := normalizedAuthority(t, stopped.authority)
	if !reflect.DeepEqual(liveAuth, stoppedAuth) {
		t.Fatalf("final authority differs:\nin-daemon: %+v\nstopped:   %+v", liveAuth, stoppedAuth)
	}
	for _, repo := range []string{"example/second", "example/noimg"} {
		var liveProfile, stoppedProfile domain.AutomationTrustProfile
		if err := live.st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			liveProfile, err = tx.LatestTrustProfile(t.Context(), repo)
			return err
		}); err != nil {
			t.Fatalf("live LatestTrustProfile(%s): %v", repo, err)
		}
		if err := stopped.st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			stoppedProfile, err = tx.LatestTrustProfile(t.Context(), repo)
			return err
		}); err != nil {
			t.Fatalf("stopped LatestTrustProfile(%s): %v", repo, err)
		}
		if !reflect.DeepEqual(liveProfile, stoppedProfile) {
			t.Fatalf("active trust profile for %s differs:\nin-daemon: %+v\nstopped:   %+v", repo, liveProfile, stoppedProfile)
		}
	}
	var liveImages, stoppedImages []domain.ProjectImage
	if err := live.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		liveImages, err = tx.ListProjectImages(t.Context(), onboardTestNewRepoID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := stopped.st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		stoppedImages, err = tx.ListProjectImages(t.Context(), onboardTestNewRepoID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(liveImages) != 1 || !reflect.DeepEqual(liveImages, stoppedImages) {
		t.Fatalf("admitted project images differ:\nin-daemon: %+v\nstopped:   %+v", liveImages, stoppedImages)
	}
	readBinding := func(st *store.Store) *domain.RecipeBinding {
		t.Helper()
		var rec domain.ProjectSettingsRecord
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			rec, err = tx.ProjectSettingsRecord(t.Context(), "project-noimg")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		binding, err := rec.RecipeBinding()
		if err != nil || binding == nil {
			t.Fatalf("RecipeBinding = %+v, %v", binding, err)
		}
		return binding
	}
	liveBinding := readBinding(live.st)
	stoppedBinding := readBinding(stopped.st)
	if !reflect.DeepEqual(liveBinding, stoppedBinding) || liveBinding.RepositoryID != onboardTestNoImgRepoID {
		t.Fatalf("recipe_binding differs:\nin-daemon: %+v\nstopped:   %+v", liveBinding, stoppedBinding)
	}

	// 6. -recover-installation on a quarantined installation matches on both sides.
	t.Run("recover-installation", func(t *testing.T) {
		t.Parallel()
		liveRec := newDaemonOnboardFixture(t, daemonOnboardOptions{
			quarantined: true,
			servedRepos: []int64{999},
			sourceDir:   live.sourceDir,
			commitSHA:   live.commitSHA,
			recipePath:  live.recipePath,
		})
		stoppedRec := newDaemonOnboardFixture(t, daemonOnboardOptions{
			stopped:     true,
			quarantined: true,
			servedRepos: []int64{999},
			sourceDir:   live.sourceDir,
			commitSHA:   live.commitSHA,
			recipePath:  live.recipePath,
		})
		var liveOut, stoppedOut bytes.Buffer
		if err := liveRec.run(t.Context(), liveRec.recoverArgs("example/second", onboardTestNewRepoID), &liveOut, io.Discard); err != nil {
			t.Fatalf("-recover-installation (in-daemon): %v", err)
		}
		if err := stoppedRec.run(t.Context(), stoppedRec.recoverArgs("example/second", onboardTestNewRepoID), &stoppedOut, io.Discard); err != nil {
			t.Fatalf("-recover-installation (stopped): %v", err)
		}
		gotLive := decodeNormalizedIntent(t, liveOut.Bytes())
		gotStopped := decodeNormalizedIntent(t, stoppedOut.Bytes())
		if !reflect.DeepEqual(gotLive, gotStopped) {
			t.Fatalf("-recover-installation decoded stdout differs:\nin-daemon: %+v\nstopped:   %+v", gotLive, gotStopped)
		}
		if gotLive.Status != "installation_pending" ||
			gotLive.Pending.InstallationID == nil || *gotLive.Pending.InstallationID != 0 ||
			gotLive.InstallationURL != "https://github.com/apps/freeside-example/installations/new" {
			t.Fatalf("-recover-installation result = %+v", gotLive)
		}
		liveRecAuth := normalizedAuthority(t, liveRec.authority)
		stoppedRecAuth := normalizedAuthority(t, stoppedRec.authority)
		if !reflect.DeepEqual(liveRecAuth, stoppedRecAuth) {
			t.Fatalf("-recover-installation authority differs:\nin-daemon: %+v\nstopped:   %+v", liveRecAuth, stoppedRecAuth)
		}
	})
}

type onboardWriteSnapshot struct {
	auth            map[string][32]byte
	creds           map[string][32]byte
	pendingRev      int64
	trustProfiles   int
	projectImages   int
	workflowAudits  int
	projectSettings int
}

func captureOnboardWriteSnapshot(
	t *testing.T, f *daemonOnboardFixture, repoName string, repoID int64, projectID domain.ProjectID,
) onboardWriteSnapshot {
	t.Helper()
	snap := onboardWriteSnapshot{
		auth:  treeDigests(t, f.stateDir),
		creds: treeDigests(t, f.credsDir),
	}
	if auth, err := f.authority.InstallationAuthority(t.Context(), onboardTestRegID); err == nil && auth.Pending != nil {
		snap.pendingRev = auth.Pending.DurableIntentRevision
	}
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		profiles, err := tx.ListTrustProfiles(t.Context(), repoName)
		if err != nil {
			return err
		}
		snap.trustProfiles = len(profiles)
		images, err := tx.ListProjectImages(t.Context(), repoID)
		if err != nil {
			return err
		}
		snap.projectImages = len(images)
		audits, err := tx.ListWorkflowAudits(t.Context(), repoName)
		if err != nil {
			return err
		}
		snap.workflowAudits = len(audits)
		if projectID != "" {
			revs, err := tx.ProjectSettingsRevisions(t.Context(), projectID)
			if err != nil {
				return err
			}
			snap.projectSettings = len(revs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return snap
}

func assertOnboardWroteNothing(
	t *testing.T, f *daemonOnboardFixture, before onboardWriteSnapshot,
	repoName string, repoID int64, projectID domain.ProjectID,
) {
	t.Helper()
	after := captureOnboardWriteSnapshot(t, f, repoName, repoID, projectID)
	if !maps.Equal(before.auth, after.auth) {
		t.Fatalf("refused onboard mutated App authority files")
	}
	if !maps.Equal(before.creds, after.creds) {
		t.Fatalf("refused onboard mutated credentials directory")
	}
	if before.pendingRev != after.pendingRev {
		t.Fatalf("refused onboard changed pending intent revision from %d to %d", before.pendingRev, after.pendingRev)
	}
	if before.trustProfiles != after.trustProfiles {
		t.Fatalf("refused onboard added trust profiles for %s: %d -> %d", repoName, before.trustProfiles, after.trustProfiles)
	}
	if before.projectImages != after.projectImages {
		t.Fatalf("refused onboard added project images for repo %d: %d -> %d", repoID, before.projectImages, after.projectImages)
	}
	if before.workflowAudits != after.workflowAudits {
		t.Fatalf("refused onboard added workflow audits for %s: %d -> %d", repoName, before.workflowAudits, after.workflowAudits)
	}
	if before.projectSettings != after.projectSettings {
		t.Fatalf("refused onboard added project settings revisions for %s: %d -> %d", projectID, before.projectSettings, after.projectSettings)
	}
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetSchedule(t.Context(), installPollScheduleID(onboardTestRegID))
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused onboard armed poll schedule (err=%v)", err)
	}
}

// TestOnboardInDaemonRefusalsWriteNothing proves every pre-flight refusal on
// /onboard writes nothing to the store, authority directory, or credentials
// directory and tells the operator what to do.
func TestOnboardInDaemonRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	altDir := t.TempDir()
	otherTool := filepath.Join(t.TempDir(), "other-tool")
	execfixture.Write(t, otherTool, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	for _, tc := range []struct {
		name      string
		opts      daemonOnboardOptions
		repoName  string
		repoID    int64
		projectID domain.ProjectID
		mutate    func(t *testing.T, f *daemonOnboardFixture)
		editArgs  func(t *testing.T, f *daemonOnboardFixture, args []string) []string
		want      []string
	}{
		{
			name: "prod running without driver",
			opts: daemonOnboardOptions{noHost: true},
			want: []string{"stop the daemon first", ".daemon.lock is held", "without execution", "stop-and-start"},
		},
		{
			name: "non-prod daemon has no /onboard route",
			opts: daemonOnboardOptions{env: environmentDev},
			want: []string{"stop the daemon first"},
		},
		{
			name:     "repository already served by daemon",
			repoName: "example/served",
			repoID:   onboardTestServedRepoID,
			editArgs: func(_ *testing.T, f *daemonOnboardFixture, _ []string) []string {
				return f.baseArgs("example/served", onboardTestServedRepoID)
			},
			want: []string{"already served", "stop-and-start"},
		},
		{
			name: "mismatched -state-dir",
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				i := slices.Index(args, "-state-dir")
				args[i+1] = altDir
				return args
			},
			want: []string{"-state-dir", "stop-and-start"},
		},
		{
			name: "mismatched explicit -credentials-dir",
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				i := slices.Index(args, "-credentials-dir")
				args[i+1] = altDir
				return args
			},
			want: []string{"-credentials-dir", "stop-and-start"},
		},
		{
			name: "defaulted -credentials-dir disagrees with custom daemon credentials dir",
			opts: daemonOnboardOptions{credsDir: filepath.Join(altDir, "custom-creds")},
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				i := slices.Index(args, "-credentials-dir")
				return append(args[:i], args[i+2:]...)
			},
			want: []string{"-credentials-dir", "stop-and-start"},
		},
		{
			name: "mismatched -git",
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				return append(args, "-git", otherTool)
			},
			want: []string{"-git", "stop-and-start"},
		},
		{
			name: "mismatched -container",
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				return append(args, "-container", otherTool)
			},
			want: []string{"-container", "stop-and-start"},
		},
		{
			name: "mismatched -temp-dir",
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				return append(args, "-temp-dir", altDir)
			},
			want: []string{"-temp-dir", "stop-and-start"},
		},
		{
			name: "non-regular -recipe FIFO",
			editArgs: func(t *testing.T, _ *daemonOnboardFixture, args []string) []string {
				fifo := filepath.Join(t.TempDir(), "recipe.fifo")
				if err := syscall.Mkfifo(fifo, 0o600); err != nil {
					t.Fatal(err)
				}
				i := slices.Index(args, "-recipe")
				args[i+1] = fifo
				return args
			},
			want: []string{"-recipe", "regular file", "stop-and-start"},
		},
		{
			name: "-recipe under /dev/fd",
			editArgs: func(t *testing.T, f *daemonOnboardFixture, args []string) []string {
				file, err := os.Open(f.recipePath)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = file.Close() })
				i := slices.Index(args, "-recipe")
				args[i+1] = fmt.Sprintf("/dev/fd/%d", file.Fd())
				return args
			},
			want: []string{"-recipe", "/dev", "regular file", "stop-and-start"},
		},
		{
			name: "execution pause in force",
			mutate: func(t *testing.T, f *daemonOnboardFixture) {
				if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
					_, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
						Section: domain.InstanceSectionExecutionPause,
						Value:   json.RawMessage(`{"state":"requested"}`),
						SetBy:   "cli:test",
					}, time.Now().UTC())
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"stop-and-start"},
		},
		{
			name: "update drain in force",
			mutate: func(t *testing.T, f *daemonOnboardFixture) {
				drain := engine.UpdateDrain{
					Store: f.st,
					Build: domain.Digest("sha256:" + strings.Repeat("b", 64)),
				}
				if _, err := drain.Request(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"stop-and-start"},
		},
		{
			name: "image approval with no image-build wiring",
			opts: daemonOnboardOptions{noRebuild: true},
			editArgs: func(_ *testing.T, _ *daemonOnboardFixture, args []string) []string {
				return append(args, "-approve", "sha256:0123456789abcdef")
			},
			want: []string{"no image-build wiring", "stop-and-start"},
		},
		{
			name:      "no-image project bound to another repository",
			repoName:  "example/noimg",
			repoID:    onboardTestNoImgRepoID,
			projectID: "project-bound",
			mutate: func(t *testing.T, f *daemonOnboardFixture) {
				if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
					_, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
						ProjectID: "project-bound",
						Section:   domain.ProjectSectionRepository,
						Value: json.RawMessage(fmt.Sprintf(
							`{"repo":"example/served","repository_id":%d,"base_ref":"main"}`,
							onboardTestServedRepoID,
						)),
						SetBy: "cli:test",
					}, time.Now().UTC())
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
			editArgs: func(_ *testing.T, f *daemonOnboardFixture, _ []string) []string {
				return f.noImageArgs("example/noimg", onboardTestNoImgRepoID, "project-bound")
			},
			want: []string{"project-bound", "example/served"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDaemonOnboardFixture(t, tc.opts)
			if tc.mutate != nil {
				tc.mutate(t, f)
			}
			repoName, repoID := tc.repoName, tc.repoID
			if repoName == "" {
				repoName, repoID = "example/second", onboardTestNewRepoID
			}
			args := f.baseArgs(repoName, repoID)
			if tc.editArgs != nil {
				args = tc.editArgs(t, f, slices.Clone(args))
			}
			before := captureOnboardWriteSnapshot(t, f, repoName, repoID, tc.projectID)
			var out bytes.Buffer
			err := runOnboardCommand(t.Context(), args, &out, io.Discard)
			if err == nil {
				t.Fatalf("refused onboard succeeded with output: %s", out.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err.Error(), want)
				}
			}
			assertOnboardWroteNothing(t, f, before, repoName, repoID, tc.projectID)
		})
	}

	// Confirm that when Rebuild == nil, review and -no-image still succeed.
	t.Run("no image-build wiring still allows intent recording", func(t *testing.T) {
		t.Parallel()
		f := newDaemonOnboardFixture(t, daemonOnboardOptions{noRebuild: true})
		var out bytes.Buffer
		if err := runOnboardCommand(t.Context(), f.baseArgs("example/second", onboardTestNewRepoID), &out, io.Discard); err != nil {
			t.Fatalf("intent recording without rebuild: %v", err)
		}
		if !strings.Contains(out.String(), `"installation_pending"`) {
			t.Fatalf("output = %s, want installation_pending", out.String())
		}
	})
}

// TestOnboardInDaemonLetsOtherProjectsWorkAndHoldsNewProject proves that while
// an in-daemon onboarding approval is running its image build:
//   - a served project's task keeps running;
//   - new work for a served project starts;
//   - RestartReadiness sees the onboarding build as an image_build blocker;
//   - the running daemon refuses/holds submissions for the newly onboarded
//     project until a start serves it.
func TestOnboardInDaemonLetsOtherProjectsWorkAndHoldsNewProject(t *testing.T) {
	t.Parallel()
	const (
		servedProject = domain.ProjectID("project-served")
		newProject    = domain.ProjectID("project-second")
	)
	buildEntered := make(chan struct{})
	releaseBuild := make(chan struct{})
	readinessGate := func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) error {
		if project == servedProject {
			return nil
		}
		return &domain.ProjectNotReadyError{
			ProjectID: project,
			Reason:    "this daemon evaluates readiness only for [project-served]",
		}
	}
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{
		readinessGate: readinessGate,
		builderHook: func(ctx context.Context, _ io.Writer) error {
			close(buildEntered)
			select {
			case <-releaseBuild:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	// Pre-trust repo 55 so we go straight to review -> approve -> blocked image build.
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	driver, err := execfake.NewStageDriverAt(filepath.Join(f.root, "fake-driver"))
	if err != nil {
		t.Fatal(err)
	}
	attention := signet.NewService(f.st, signet.WithRunningWork(f.running.Counts))
	if err := f.st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: "device-test", DisplayName: "Test device", Status: domain.DeviceActive, PairedAt: time.Now().UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	workflow, err := engine.New(f.st, attention, driver,
		engine.WithRunningWork(f.running),
		engine.WithProjectReadinessGate(readinessGate),
	)
	if err != nil {
		t.Fatal(err)
	}
	submitWork := func(t *testing.T, project domain.ProjectID, runID domain.RunID) {
		t.Helper()
		run, err := workflow.StartFakeRun(t.Context(), engine.FakeRunSpec{
			RunID: runID, ProjectID: project,
			SpecDigest:   domain.Digest("sha256:" + strings.Repeat("1", 64)),
			PolicyDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
		})
		if err != nil {
			t.Fatalf("StartFakeRun %s: %v", runID, err)
		}
		approvalID := domain.ItemID("approval-" + string(run.ID))
		snap, err := attention.GetAttentionItem(t.Context(), approvalID)
		if err != nil {
			t.Fatalf("GetAttentionItem %s: %v", approvalID, err)
		}
		if _, err := attention.Submit(t.Context(), signet.ClientCommand{
			CommandID:             "cmd-approve-" + string(run.ID),
			DeviceID:              "device-test",
			ExpectedEntityVersion: snap.EntityVersion,
			Payload: signet.DecisionPayload{
				ItemID:      approvalID,
				ItemVersion: snap.Item.ItemVersion,
				Action:      domain.ActionApprove,
			},
		}); err != nil {
			t.Fatalf("approve %s: %v", approvalID, err)
		}
		if _, err := workflow.Reconcile(t.Context()); err != nil {
			t.Fatalf("Reconcile after approval %s: %v", runID, err)
		}
		feedbackID := domain.ItemID("feedback-" + string(run.ID))
		fbSnap, err := attention.GetAttentionItem(t.Context(), feedbackID)
		if err != nil {
			t.Fatalf("GetAttentionItem %s: %v", feedbackID, err)
		}
		driver.Script(domain.InvocationID("inv-cmd-discuss-"+string(run.ID)), execfake.StageScript{
			RunningInspects: 100, Outcome: execfake.OutcomeComplete,
		})
		if _, err := attention.Submit(t.Context(), signet.ClientCommand{
			CommandID:             "cmd-discuss-" + string(run.ID),
			DeviceID:              "device-test",
			ExpectedEntityVersion: fbSnap.EntityVersion,
			Payload: signet.DecisionPayload{
				ItemID:      feedbackID,
				ItemVersion: fbSnap.Item.ItemVersion,
				Action:      domain.ActionDiscuss,
				Message:     "proceed with stage work",
			},
		}); err != nil {
			t.Fatalf("discuss %s: %v", feedbackID, err)
		}
	}
	findAttemptInvocation := func(t *testing.T, runID domain.RunID) (domain.InvocationID, bool) {
		t.Helper()
		var run domain.Run
		if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			run, err = tx.GetRun(t.Context(), runID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, stage := range run.Stages {
			if len(stage.Attempts) > 0 {
				return stage.Attempts[0].InvocationID, true
			}
		}
		return "", false
	}

	// Submit and start Task A on the served project.
	runA := domain.RunID("run-served-a")
	submitWork(t, servedProject, runA)
	if _, err := workflow.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile A: %v", err)
	}
	invA, ok := findAttemptInvocation(t, runA)
	if !ok {
		t.Fatal("Task A did not start before onboarding")
	}
	driver.Script(invA, execfake.StageScript{RunningInspects: 100, Outcome: execfake.OutcomeComplete})
	if _, started := driver.StartSpec(invA); !started {
		t.Fatalf("Task A invocation %s did not start in driver", invA)
	}

	// Run review, then launch -approve whose build blocks on releaseBuild.
	args := f.baseArgs("example/second", onboardTestNewRepoID)
	var reviewOut bytes.Buffer
	if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
		t.Fatalf("review: %v", err)
	}
	var review operations.OnboardResult
	if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	approveDone := make(chan error, 1)
	go func() {
		approveDone <- runOnboardCommand(
			t.Context(), append(slices.Clone(args), "-approve", string(review.ApprovalDigest)),
			io.Discard, io.Discard,
		)
	}()
	<-buildEntered

	// While onboarding's image build is in progress:
	// 1. RestartReadiness counts image_build so a pause or update drain waits.
	readiness, err := attention.RestartReadiness(t.Context())
	if err != nil {
		t.Fatalf("RestartReadiness: %v", err)
	}
	if readiness.Ready || !slices.ContainsFunc(readiness.Blockers, func(b domain.RestartBlocker) bool {
		return b.Kind == domain.RestartBlockerImageBuild && b.Count == 1
	}) {
		t.Fatalf("RestartReadiness during onboarding build = %+v, want image_build count 1", readiness)
	}

	// 2. Task A keeps running and NEW Task B for the served project starts.
	runB := domain.RunID("run-served-b")
	submitWork(t, servedProject, runB)
	if _, err := workflow.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile during onboarding build: %v", err)
	}
	invB, ok := findAttemptInvocation(t, runB)
	if !ok {
		t.Fatal("Task B on served project did not start while onboarding build was running")
	}
	if _, started := driver.StartSpec(invB); !started {
		t.Fatalf("Task B invocation %s did not start in driver during onboarding build", invB)
	}
	inspA, err := driver.Inspect(t.Context(), invA)
	if err != nil || inspA.Status != "running" {
		t.Fatalf("Task A status during onboarding build = %+v, %v; want running", inspA, err)
	}

	// 3. Submitting work for the unserved new project is held before AND after
	// onboarding completes (until a restart serves it).
	runNew := domain.RunID("run-new-early")
	submitWork(t, newProject, runNew)
	if _, err := workflow.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile new project during build: %v", err)
	}
	if invNew, started := findAttemptInvocation(t, runNew); started {
		t.Fatalf("unserved new project started invocation %s while onboarding was in progress", invNew)
	}

	close(releaseBuild)
	if err := <-approveDone; err != nil {
		t.Fatalf("onboarding approve: %v", err)
	}
	if _, err := workflow.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile new project after onboarding: %v", err)
	}
	if invNew, started := findAttemptInvocation(t, runNew); started {
		t.Fatalf("unserved new project started invocation %s before a daemon restart served it", invNew)
	}
}

// TestOnboardInDaemonStreamsStderrAndCancelsOnInterrupt proves stderr notices
// reach the CLI while onboarding is still running and canceling the CLI
// cancels the in-daemon command.
func TestOnboardInDaemonStreamsStderrAndCancelsOnInterrupt(t *testing.T) {
	t.Parallel()
	buildEntered := make(chan struct{})
	handlerCanceled := make(chan struct{})
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{
		builderHook: func(ctx context.Context, _ io.Writer) error {
			close(buildEntered)
			<-ctx.Done()
			close(handlerCanceled)
			return ctx.Err()
		},
	})
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	args := f.baseArgs("example/second", onboardTestNewRepoID)
	var reviewOut bytes.Buffer
	if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
		t.Fatalf("review: %v", err)
	}
	var review operations.OnboardResult
	if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
		t.Fatal(err)
	}

	cliCtx, cancelCLI := context.WithCancel(t.Context())
	defer cancelCLI()
	stderrCh := make(chan string, 8)
	stderrWriter := channelWriter{ch: stderrCh}
	done := make(chan error, 1)
	go func() {
		done <- runOnboardCommand(cliCtx, append(slices.Clone(args), "-approve", string(review.ApprovalDigest)), io.Discard, stderrWriter)
	}()

	<-buildEntered
	// The build notice must arrive on CLI stderr while the build is still blocked.
	var gotNotice string
	for !strings.Contains(gotNotice, "project-image: building example/second") {
		gotNotice += <-stderrCh
	}

	cancelCLI()
	<-handlerCanceled
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted runOnboardCommand = %v, want context.Canceled", err)
	}
}

// TestOnboardInDaemonShutdownCancelsAndJoinsBeforeUnlock proves that stopping
// or restarting the daemon mid-command cancels the onboarding command and
// waits for it to return before releasing the App authority writer lock, and
// that a rerun afterwards completes cleanly.
func TestOnboardInDaemonShutdownCancelsAndJoinsBeforeUnlock(t *testing.T) {
	t.Parallel()
	buildEntered := make(chan struct{})
	releaseHandler := make(chan struct{})
	handlerSawCancel := make(chan struct{})
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{
		builderHook: func(ctx context.Context, _ io.Writer) error {
			close(buildEntered)
			<-ctx.Done()
			close(handlerSawCancel)
			<-releaseHandler
			return ctx.Err()
		},
	})
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	args := f.baseArgs("example/second", onboardTestNewRepoID)
	var reviewOut bytes.Buffer
	if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
		t.Fatalf("review: %v", err)
	}
	var review operations.OnboardResult
	if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, shellCancel := context.WithCancel(t.Context())
	defer shellCancel()
	shell := daemonshell.New(daemonshell.Parts{
		Lock:          f.dbLock,
		Store:         f.st,
		Listener:      listener,
		Server:        &http.Server{Handler: http.NewServeMux(), ReadHeaderTimeout: time.Second},
		Pairing:       f.pairing,
		SessionCloser: f.host,
		AppAuthority:  f.authorityLock,
		Cancel:        shellCancel,
	})

	approveArgs := append(slices.Clone(args), "-approve", string(review.ApprovalDigest))
	cmdDone := make(chan error, 1)
	go func() {
		cmdDone <- runOnboardCommand(t.Context(), approveArgs, io.Discard, io.Discard)
	}()
	<-buildEntered

	// Trigger daemon shutdown (identical to a stop or pause-triggered restart).
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- shell.Close()
	}()

	// The running command is canceled, yet the writer lock stays held until
	// the command actually returns.
	<-handlerSawCancel
	if _, err := publish.AcquireAuthorityWriterLock(f.stateDir); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		t.Fatalf("AcquireAuthorityWriterLock while command still unwinding = %v, want ErrAuthorityWriterLockHeld", err)
	}
	select {
	case err := <-closeDone:
		t.Fatalf("shell.Close returned (%v) before onboarding command returned", err)
	default:
	}

	close(releaseHandler)
	if err := <-closeDone; err != nil {
		t.Fatalf("shell.Close: %v", err)
	}
	if err := <-cmdDone; err == nil {
		t.Fatal("command canceled by daemon shutdown unexpectedly succeeded")
	}

	// Once shell.Close returns, both locks are released and rerunning the
	// interrupted approval on the stopped store/authority completes cleanly.
	reacquiredDBLock, err := daemonlock.Acquire(f.dbPath)
	if err != nil {
		t.Fatalf("daemonlock.Acquire after shell.Close: %v", err)
	}
	t.Cleanup(func() { _ = reacquiredDBLock.Close() })
	reopenedSt, _, err := openStoreWithTopicKey(t.Context(), f.dbPath, store.Options{})
	if err != nil {
		t.Fatalf("reopen store after shell.Close: %v", err)
	}
	t.Cleanup(func() { _ = reopenedSt.Close() })
	reacquiredAuthLock, err := publish.AcquireAuthorityWriterLock(f.stateDir)
	if err != nil {
		t.Fatalf("AcquireAuthorityWriterLock after shell.Close: %v", err)
	}
	t.Cleanup(func() { _ = reacquiredAuthLock.Close() })
	reopenedAuth, err := publish.NewInstallationAuthorityStore(reacquiredAuthLock)
	if err != nil {
		t.Fatalf("NewInstallationAuthorityStore after shell.Close: %v", err)
	}
	reopenedKS, err := publish.NewKeystore(reacquiredAuthLock, f.credsDir)
	if err != nil {
		t.Fatalf("NewKeystore after shell.Close: %v", err)
	}
	var rerunOut bytes.Buffer
	if err := runStoppedOnboard(t.Context(), reopenedSt, reopenedAuth, reopenedKS, f.github, approveArgs, &rerunOut, io.Discard); err != nil {
		t.Fatalf("stopped rerun after daemon shutdown: %v", err)
	}
	var rerunResult operations.OnboardResult
	if err := json.Unmarshal(rerunOut.Bytes(), &rerunResult); err != nil {
		t.Fatalf("decode rerun result: %v", err)
	}
	if rerunResult.Status != "complete" || rerunResult.ProjectImage == nil ||
		rerunResult.Profile.RepositoryID != onboardTestNewRepoID {
		t.Fatalf("rerun result = %+v, want complete with project image", rerunResult)
	}
	if err := reopenedSt.Read(t.Context(), func(tx *store.ReadTx) error {
		profile, err := tx.LatestTrustProfile(t.Context(), "example/second")
		if err != nil {
			return err
		}
		if profile.ProfileDigest != rerunResult.Profile.ProfileDigest {
			return fmt.Errorf("active profile digest = %s, want %s", profile.ProfileDigest, rerunResult.Profile.ProfileDigest)
		}
		return nil
	}); err != nil {
		t.Fatalf("active trust profile after rerun: %v", err)
	}
}

// TestOnboardInDaemonShutdownUnblocksStoppedReaderClient proves that when a
// client sends /onboard and stops reading (filling the socket buffer),
// OnboardHost.Close bounds the stalled socket write and returns cleanly
// instead of hanging shutdown behind the client, and that a failed stream
// write cancels the running command.
func TestOnboardInDaemonShutdownUnblocksStoppedReaderClient(t *testing.T) {
	t.Parallel()
	buildEntered := make(chan struct{})
	writeErrCh := make(chan error, 1)
	ctxErrCh := make(chan error, 1)
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{
		builderHook: func(ctx context.Context, stderr io.Writer) error {
			close(buildEntered)
			// Write more stderr than a Unix socket buffer holds; with a client
			// that never reads, this blocks inside the kernel write until
			// Close sets the write deadline.
			_, wErr := stderr.Write(bytes.Repeat([]byte("x"), 4<<20))
			writeErrCh <- wErr
			ctxErrCh <- ctx.Err()
			return errors.Join(wErr, ctx.Err())
		},
	})
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	args := f.baseArgs("example/second", onboardTestNewRepoID)
	var reviewOut bytes.Buffer
	if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
		t.Fatalf("review: %v", err)
	}
	var review operations.OnboardResult
	if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
		t.Fatal(err)
	}

	canonicalDB, err := canonicalDatabasePath(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	approveArgs, err := absolutizeOnboardArgs(append(slices.Clone(args), "-approve", string(review.ApprovalDigest)), canonicalDB)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(approveArgs)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(controlEnvelope{DBPath: canonicalDB, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}

	conn, err := net.Dial("unix", f.pairing.listener.Addr().String())
	if err != nil {
		t.Fatalf("dial control socket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	rawReq := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: daemon-control\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		onboardRoute, len(body), body,
	)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatalf("write raw request: %v", err)
	}

	// Never read from conn. Once the builder enters its >socket-buffer write,
	// Close must cancel, enforce the write deadline, and return.
	<-buildEntered
	if err := f.host.Close(context.Background()); err != nil {
		t.Fatalf("host.Close: %v", err)
	}
	if wErr := <-writeErrCh; wErr == nil {
		t.Fatal("stalled stderr write unexpectedly succeeded")
	}
	if cErr := <-ctxErrCh; cErr == nil {
		t.Fatal("command context was not canceled after failed stderr write / Close")
	}

	// Also prove directly that any failed stream write cancels the command even
	// before daemon shutdown runs.
	t.Run("failed write cancels command", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream := &onboardStreamWriter{
			w:      failingWriter{err: errors.New("broken pipe")},
			cancel: cancel,
		}
		if _, err := stream.Write([]byte("progress\n")); err == nil {
			t.Fatal("Write to failing writer succeeded")
		}
		if ctx.Err() == nil {
			t.Fatal("failed stream write did not cancel command context")
		}
	})
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// TestOnboardInDaemonCancelSlowUnwindDeliversFinalError proves a canceled
// command whose builder unwinds past the initial cancellation write grace still
// delivers its final error (both when it writes post-cancel stderr and when it
// writes nothing to stderr before returning) instead of dropping the stream
// with unexpected EOF.
func TestOnboardInDaemonCancelSlowUnwindDeliversFinalError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		writeStderr bool
	}{
		{name: "with post-cancel stderr", writeStderr: true},
		{name: "without post-cancel stderr", writeStderr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const grace = 50 * time.Millisecond
			buildEntered := make(chan struct{})
			sawCancel := make(chan struct{})
			releaseBuild := make(chan struct{})
			deadlineCh := make(chan time.Time, 16)
			var recordDeadlines atomic.Bool

			f := newDaemonOnboardFixture(t, daemonOnboardOptions{
				onboardDeps: onboardControlDeps{
					cancelWriteGrace: grace,
					setWriteDeadline: func(rc *http.ResponseController, deadline time.Time) error {
						err := rc.SetWriteDeadline(deadline)
						if recordDeadlines.Load() {
							select {
							case deadlineCh <- deadline:
							default:
							}
						}
						return err
					},
				},
				builderHook: func(ctx context.Context, stderr io.Writer) error {
					close(buildEntered)
					<-ctx.Done()
					close(sawCancel)
					<-releaseBuild
					if tc.writeStderr {
						if _, err := io.WriteString(stderr, "project-image: teardown complete\n"); err != nil {
							return fmt.Errorf("post-cancel stderr write failed: %w", err)
						}
					}
					return ctx.Err()
				},
			})
			f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
			if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
				doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			args := f.baseArgs("example/second", onboardTestNewRepoID)
			var reviewOut bytes.Buffer
			if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
				t.Fatalf("review: %v", err)
			}
			var review operations.OnboardResult
			if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
				t.Fatal(err)
			}

			var approveOut, approveErr bytes.Buffer
			cmdDone := make(chan error, 1)
			go func() {
				cmdDone <- runOnboardCommand(
					t.Context(),
					append(slices.Clone(args), "-approve", string(review.ApprovalDigest)),
					&approveOut, &approveErr,
				)
			}()
			<-buildEntered
			recordDeadlines.Store(true)

			closeDone := make(chan error, 1)
			go func() {
				closeDone <- f.host.Close(context.Background())
			}()
			<-sawCancel

			// Observe the AfterFunc's exact write deadline and hold the builder until
			// it has passed on the socket clock before releasing teardown.
			afterFuncDeadline := <-deadlineCh
			for {
				rem := time.Until(afterFuncDeadline)
				if rem < 0 {
					break
				}
				timer := time.NewTimer(rem + time.Millisecond)
				<-timer.C
			}
			close(releaseBuild)

			if err := <-closeDone; err != nil {
				t.Fatalf("host.Close: %v", err)
			}
			cmdErr := <-cmdDone
			if cmdErr == nil {
				t.Fatal("canceled onboarding command unexpectedly succeeded")
			}
			if !strings.Contains(cmdErr.Error(), "build project image") ||
				!strings.Contains(cmdErr.Error(), "context canceled") {
				t.Fatalf("CLI error = %q, want command's own canceled build error", cmdErr.Error())
			}
			if tc.writeStderr && !strings.Contains(approveErr.String(), "project-image: teardown complete") {
				t.Fatalf("CLI stderr = %q, want post-cancel teardown stderr", approveErr.String())
			}
			select {
			case refreshed := <-deadlineCh:
				if !refreshed.After(afterFuncDeadline) {
					t.Fatalf("refreshed write deadline %v was not after initial deadline %v", refreshed, afterFuncDeadline)
				}
			default:
				t.Fatal("post-cancel stream write did not set a fresh write deadline")
			}
		})
	}
}

func TestOnboardWriteDeadlineSerializesCancelAndClose(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	now := base
	var canceled atomic.Bool
	var recorded []time.Time
	d := newOnboardWriteDeadline(
		canceled.Load,
		50*time.Millisecond,
		func(deadline time.Time) error {
			recorded = append(recorded, deadline)
			return nil
		},
		func() time.Time { return now },
	)

	// Before cancellation, each beforeWrite refreshes to now + onboardStreamWriteTimeout.
	d.beforeWrite()
	now = base.Add(10 * time.Second)
	d.beforeWrite()
	if len(recorded) != 2 ||
		!recorded[0].Equal(base.Add(onboardStreamWriteTimeout)) ||
		!recorded[1].Equal(base.Add(10*time.Second+onboardStreamWriteTimeout)) {
		t.Fatalf("pre-cancel recorded deadlines = %v, want [%v %v]",
			recorded, base.Add(onboardStreamWriteTimeout), base.Add(10*time.Second+onboardStreamWriteTimeout))
	}

	// Once canceled, a post-cancel beforeWrite sets a fresh grace deadline and a
	// late onCancel does not overwrite it.
	recorded = nil
	canceled.Store(true)
	now = base.Add(200 * time.Millisecond)
	d.beforeWrite()
	now = base.Add(10 * time.Millisecond)
	d.onCancel()
	if len(recorded) != 1 || !recorded[0].Equal(base.Add(250*time.Millisecond)) {
		t.Fatalf("recorded deadlines = %v, want single [%v]", recorded, base.Add(250*time.Millisecond))
	}

	// Closing blocks any further updates from onCancel or beforeWrite.
	d.close()
	now = base.Add(400 * time.Millisecond)
	d.onCancel()
	d.beforeWrite()
	if len(recorded) != 1 {
		t.Fatalf("deadlines after close = %v, want unchanged length 1", recorded)
	}

	// A pre-cancel beforeWrite must not prevent onCancel from shortening the
	// deadline to the cancel grace, and a subsequent write stays on grace.
	var shortened []time.Time
	var canceled2 atomic.Bool
	now2 := base
	d2 := newOnboardWriteDeadline(
		canceled2.Load,
		50*time.Millisecond,
		func(deadline time.Time) error {
			shortened = append(shortened, deadline)
			return nil
		},
		func() time.Time { return now2 },
	)
	d2.beforeWrite()
	now2 = base.Add(time.Second)
	d2.onCancel()
	now2 = base.Add(2 * time.Second)
	d2.beforeWrite()
	if len(shortened) != 3 ||
		!shortened[0].Equal(base.Add(onboardStreamWriteTimeout)) ||
		!shortened[1].Equal(base.Add(time.Second+50*time.Millisecond)) ||
		!shortened[2].Equal(base.Add(2*time.Second+50*time.Millisecond)) {
		t.Fatalf("shortened deadlines = %v, want [%v %v %v]",
			shortened,
			base.Add(onboardStreamWriteTimeout),
			base.Add(time.Second+50*time.Millisecond),
			base.Add(2*time.Second+50*time.Millisecond))
	}
}

// TestOnboardInDaemonRefusesConcurrentCommand proves at most one onboarding
// command runs in the daemon at a time, including while a canceled command is
// still unwinding, and that refused concurrent commands write nothing.
func TestOnboardInDaemonRefusesConcurrentCommand(t *testing.T) {
	t.Parallel()
	buildEntered := make(chan struct{})
	sawCancel := make(chan struct{})
	releaseUnwind := make(chan struct{})
	var calls atomic.Int32
	var controlRequests sync.WaitGroup
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{
		builderHook: func(ctx context.Context, _ io.Writer) error {
			if calls.Add(1) > 1 {
				return nil
			}
			close(buildEntered)
			<-ctx.Done()
			close(sawCancel)
			<-releaseUnwind
			return ctx.Err()
		},
		wrapControl: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				controlRequests.Add(1)
				defer controlRequests.Done()
				next.ServeHTTP(w, r)
			})
		},
	})
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	args := f.baseArgs("example/second", onboardTestNewRepoID)
	var reviewOut bytes.Buffer
	if err := runOnboardCommand(t.Context(), args, &reviewOut, io.Discard); err != nil {
		t.Fatalf("review: %v", err)
	}
	var review operations.OnboardResult
	if err := json.Unmarshal(reviewOut.Bytes(), &review); err != nil {
		t.Fatal(err)
	}

	cli1Ctx, cancelCLI1 := context.WithCancel(t.Context())
	defer cancelCLI1()
	cmd1Done := make(chan error, 1)
	go func() {
		cmd1Done <- runOnboardCommand(cli1Ctx, append(slices.Clone(args), "-approve", string(review.ApprovalDigest)), io.Discard, io.Discard)
	}()
	<-buildEntered

	// While command 1 runs, a second command is refused and writes nothing.
	secondArgs := f.baseArgs("example/noimg", onboardTestNoImgRepoID)
	before := captureOnboardWriteSnapshot(t, f, "example/noimg", onboardTestNoImgRepoID, "")
	err := runOnboardCommand(t.Context(), secondArgs, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "another onboarding command is running") ||
		!strings.Contains(err.Error(), "wait for it") || !strings.Contains(err.Error(), "interrupt it") {
		t.Fatalf("concurrent onboard error = %v, want busy refusal naming wait or interrupt", err)
	}
	assertOnboardWroteNothing(t, f, before, "example/noimg", onboardTestNoImgRepoID, "")

	// Interrupting command 1 still refuses a rerun until command 1 unwinds.
	cancelCLI1()
	<-sawCancel
	err = runOnboardCommand(t.Context(), secondArgs, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "another onboarding command is running") {
		t.Fatalf("onboard during unwind error = %v, want busy refusal", err)
	}
	assertOnboardWroteNothing(t, f, before, "example/noimg", onboardTestNoImgRepoID, "")

	// Once command 1 finishes unwinding, a new command runs cleanly.
	close(releaseUnwind)
	if err := <-cmd1Done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled command 1 = %v, want context.Canceled", err)
	}
	// A canceled client returns without waiting for the daemon, which frees the
	// onboarding slot only as command 1's handler returns.
	controlRequests.Wait()
	var outAfter bytes.Buffer
	if err := runOnboardCommand(t.Context(), secondArgs, &outAfter, io.Discard); err != nil {
		t.Fatalf("onboard after first unwound: %v", err)
	}
	if !strings.Contains(outAfter.String(), `"installation_pending"`) {
		t.Fatalf("output after unwind = %s, want installation_pending", outAfter.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestAwaitDaemonTrustedInstallationBoundsBlockedPass proves -install-wait
// bounds the daemon's trusted-installation wait even while an in-flight
// janitor pass is blocked on a slow GitHub call.
func TestAwaitDaemonTrustedInstallationBoundsBlockedPass(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	stateDir := filepath.Join(root, "state")
	credsDir := filepath.Join(root, "credentials")
	for _, dir := range []string{stateDir, credsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authorityLock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authorityLock.Close() })
	authority, err := publish.NewInstallationAuthorityStore(authorityLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(authorityLock, credsDir)
	if err != nil {
		t.Fatal(err)
	}
	app := publish.AppCredentials{
		Owner: "example", OwnerID: onboardTestAccountID, Visibility: publish.AppVisibilityPublic,
		AppID: onboardTestRegID, Name: "Freeside Example", Slug: "freeside-example",
		ClientID: "Iv1.example", Key: setupTestKey(t),
	}
	if err := ks.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
		t.Fatal(err)
	}
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		passEntered := make(chan struct{})
		var enteredOnce sync.Once
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				enteredOnce.Do(func() { close(passEntered) })
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}
		janitor, err := publish.NewInstallationJanitor(
			ks, client, "https://api.github.test", authority, authority, recorder, recorder,
			time.Now, daemoncompose.DefaultJanitorRemovalBound,
		)
		if err != nil {
			t.Fatal(err)
		}
		host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
			Store:     st,
			Authority: authority,
			Keystore:  ks,
			Janitor:   janitor,
			Now:       time.Now,
		})
		defer func() { _ = host.Close(context.Background()) }()

		const wait = 5 * time.Second
		env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
		started := time.Now()
		err = env.withTrusted(t.Context(), onboardConfig{
			RegistrationID: onboardTestRegID,
			RepositoryID:   onboardTestNewRepoID,
			InstallWait:    wait,
		}, onboardTestInstID, func(onboardJanitor) error {
			t.Fatal("withTrusted ran callback despite blocked janitor pass")
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("withTrusted err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(started); elapsed != wait {
			t.Fatalf("withTrusted elapsed = %s, want %s", elapsed, wait)
		}
		select {
		case <-passEntered:
		default:
			t.Fatal("janitor pass never started during wait")
		}
	})
}

// TestOnboardInDaemonPendingWaitExpiresWithoutScheduler proves the daemon's
// pending-installation wait ends itself with expiredWaitError once the pending
// envelope's ExpiresAt passes, even when nothing drives the daemon's scheduler
// loop so the schedule row stays armed.
func TestOnboardInDaemonPendingWaitExpiresWithoutScheduler(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	stateDir := filepath.Join(root, "state")
	credsDir := filepath.Join(root, "credentials")
	for _, dir := range []string{stateDir, credsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authorityLock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authorityLock.Close() })
	authority, err := publish.NewInstallationAuthorityStore(authorityLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(authorityLock, credsDir)
	if err != nil {
		t.Fatal(err)
	}
	app := publish.AppCredentials{
		Owner: "example", OwnerID: onboardTestAccountID, Visibility: publish.AppVisibilityPublic,
		AppID: onboardTestRegID, Name: "Freeside Example", Slug: "freeside-example",
		ClientID: "Iv1.example", Key: setupTestKey(t),
	}
	if err := ks.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
		t.Fatal(err)
	}
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		const wait = 5 * time.Second
		if _, err := operations.BeginInstallation(t.Context(), authority, operations.InstallationIntentRequest{
			RegistrationID: onboardTestRegID,
			Account:        "example",
			AccountID:      onboardTestAccountID,
			InstallationID: 0,
			RepositoryID:   onboardTestNewRepoID,
			ExpiresAt:      time.Now().UTC().Add(wait),
		}, time.Now); err != nil {
			t.Fatalf("BeginInstallation: %v", err)
		}
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader("[]")),
				}, nil
			}),
		}
		janitor, err := publish.NewInstallationJanitor(
			ks, client, "https://api.github.test", authority, authority, recorder, recorder,
			time.Now, daemoncompose.DefaultJanitorRemovalBound,
		)
		if err != nil {
			t.Fatal(err)
		}
		// Construct a real scheduler so ArmInstallationPoll writes the armed
		// schedule row, but never run its loop so nothing marks it expired.
		sched, err := scheduler.New(st, domain.ModeUnattended, func() time.Time { return time.Now().UTC() },
			map[domain.ScheduleKind]scheduler.Registration{
				domain.ScheduleInstallationPoll: daemoncompose.InstallPollRegistration(authority, janitor),
			})
		if err != nil {
			t.Fatal(err)
		}
		host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
			Store:     st,
			Authority: authority,
			Keystore:  ks,
			Janitor:   janitor,
			Now:       time.Now,
		})
		host.SetScheduler(sched)
		defer func() { _ = host.Close(context.Background()) }()

		env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
		// Safety outer timeout ensures an unbounded wait fails quickly instead
		// of spinning through the test timeout.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		started := time.Now()
		err = env.withPending(ctx, onboardConfig{
			RegistrationID: onboardTestRegID,
			RepositoryID:   onboardTestNewRepoID,
		}, func(onboardJanitor) error {
			t.Fatal("withPending ran callback after pending intent expired")
			return nil
		})
		var expired *operations.ExpiredIntentError
		if !errors.As(err, &expired) {
			t.Fatalf("withPending err = %v, want *operations.ExpiredIntentError", err)
		}
		if !strings.Contains(err.Error(), "the janitor's last pass listed") {
			t.Fatalf("withPending err = %q, want expiredWaitError janitor listing", err.Error())
		}
		if elapsed := time.Since(started); elapsed != wait {
			t.Fatalf("withPending elapsed = %s, want %s", elapsed, wait)
		}
		var schedule domain.Schedule
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var readErr error
			schedule, readErr = tx.GetSchedule(t.Context(), installPollScheduleID(onboardTestRegID))
			return readErr
		}); err != nil {
			t.Fatalf("GetSchedule: %v", err)
		}
		if schedule.Status != domain.ScheduleArmed {
			t.Fatalf("schedule status = %s, want armed (undriven scheduler)", schedule.Status)
		}
	})
}

type onboardWaitTestState struct {
	st        *store.Store
	authority *publish.InstallationAuthorityStore
	ks        *publish.Keystore
	recorder  *publish.StoreRecorder
}

func newOnboardWaitTestState(t *testing.T, trustNewRepo bool) onboardWaitTestState {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	stateDir := filepath.Join(root, "state")
	credsDir := filepath.Join(root, "credentials")
	for _, dir := range []string{stateDir, credsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authorityLock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authorityLock.Close() })
	authority, err := publish.NewInstallationAuthorityStore(authorityLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(authorityLock, credsDir)
	if err != nil {
		t.Fatal(err)
	}
	app := publish.AppCredentials{
		Owner: "example", OwnerID: onboardTestAccountID, Visibility: publish.AppVisibilityPublic,
		AppID: onboardTestRegID, Name: "Freeside Example", Slug: "freeside-example",
		ClientID: "Iv1.example", Key: setupTestKey(t),
	}
	if err := ks.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
		t.Fatal(err)
	}
	if trustNewRepo {
		if err := authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
			doc.Registrations[0].TrustedInstallations = []publish.TrustedInstallationRecord{{
				InstallationID: onboardTestInstID,
				Account:        "example",
				AccountID:      onboardTestAccountID,
				RepositoryIDs:  []int64{onboardTestNewRepoID},
			}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	return onboardWaitTestState{st: st, authority: authority, ks: ks, recorder: recorder}
}

func newOnboardWaitTransport(
	granted *atomic.Bool,
	onList func(),
) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			jsonResp := func(status int, body string) *http.Response {
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
				onList()
				if !granted.Load() {
					return jsonResp(http.StatusOK, `[]`), nil
				}
				return jsonResp(http.StatusOK, fmt.Sprintf(
					`[{"id":%d,"app_id":%d,"target_id":%d,"repository_selection":"selected","account":{"login":"example","id":%d}}]`,
					onboardTestInstID, onboardTestRegID, onboardTestAccountID, onboardTestAccountID,
				)), nil
			case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", onboardTestInstID):
				return jsonResp(http.StatusCreated, fmt.Sprintf(
					`{"token":"ghs_test_wait_token","expires_at":%q,"permissions":{"metadata":"read"},"repository_selection":"selected"}`,
					time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
				)), nil
			case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
				return jsonResp(http.StatusOK, fmt.Sprintf(
					`{"total_count":1,"repositories":[{"id":%d}]}`, onboardTestNewRepoID,
				)), nil
			case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
				return jsonResp(http.StatusNoContent, ""), nil
			default:
				return jsonResp(http.StatusNotFound, `{"message":"not found"}`), nil
			}
		}),
	}
}

// TestOnboardInDaemonTrustedWaitThrottlesPasses proves the daemon's trusted
// wait requests its first janitor pass immediately (throttled at
// installPollInterval), spaces every later pass by at least
// onboardDaemonPassRetryInterval, and finishes without another pass when
// readiness arrives between passes.
func TestOnboardInDaemonTrustedWaitThrottlesPasses(t *testing.T) {
	t.Parallel()
	t.Run("long wait spaces later passes", func(t *testing.T) {
		t.Parallel()
		state := newOnboardWaitTestState(t, true)
		synctest.Test(t, func(t *testing.T) {
			var (
				granted   atomic.Bool
				passMu    sync.Mutex
				passTimes []time.Time
			)
			client := newOnboardWaitTransport(&granted, func() {
				passMu.Lock()
				passTimes = append(passTimes, time.Now())
				passMu.Unlock()
			})
			janitor, err := publish.NewInstallationJanitor(
				state.ks, client, "https://api.github.test", state.authority, state.authority,
				state.recorder, state.recorder, time.Now, daemoncompose.DefaultJanitorRemovalBound,
			)
			if err != nil {
				t.Fatal(err)
			}
			host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
				Store:     state.st,
				Authority: state.authority,
				Keystore:  state.ks,
				Janitor:   janitor,
				Now:       time.Now,
			})
			defer func() { _ = host.Close(context.Background()) }()

			// Run a prior pass and sleep past installPollInterval but under
			// onboardDaemonPassRetryInterval so the wait's first pass proves it
			// keeps installPollInterval throttling instead of waiting 15s.
			if err := host.RequestJanitorPass(t.Context(), installPollInterval); err != nil {
				t.Fatalf("warm-up pass: %v", err)
			}
			time.Sleep(5 * time.Second)
			passMu.Lock()
			passTimes = nil
			passMu.Unlock()

			const wait = 50 * time.Second
			env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
			started := time.Now()
			err = env.withTrusted(t.Context(), onboardConfig{
				RegistrationID: onboardTestRegID,
				RepositoryID:   onboardTestNewRepoID,
				InstallWait:    wait,
			}, onboardTestInstID, func(onboardJanitor) error {
				t.Fatal("withTrusted ran callback while repository was ungranted")
				return nil
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("withTrusted err = %v, want context.DeadlineExceeded", err)
			}
			if elapsed := time.Since(started); elapsed != wait {
				t.Fatalf("withTrusted elapsed = %s, want %s", elapsed, wait)
			}

			passMu.Lock()
			got := slices.Clone(passTimes)
			passMu.Unlock()
			if len(got) != 4 {
				t.Fatalf("requested passes during %s wait = %d (%v), want 4", wait, len(got), got)
			}
			if offset := got[0].Sub(started); offset != 0 {
				t.Fatalf("first pass offset = %s, want 0 (immediate)", offset)
			}
			for i := 1; i < len(got); i++ {
				if gap := got[i].Sub(got[i-1]); gap < onboardDaemonPassRetryInterval {
					t.Fatalf("gap between pass %d and %d = %s, want >= %s", i, i+1, gap, onboardDaemonPassRetryInterval)
				}
			}
		})
	})

	t.Run("readiness between passes ends wait without another pass", func(t *testing.T) {
		t.Parallel()
		state := newOnboardWaitTestState(t, true)
		synctest.Test(t, func(t *testing.T) {
			var (
				granted      atomic.Bool
				inDaemonPass atomic.Bool
				passMu       sync.Mutex
				waitPasses   []time.Time
				daemonPasses []time.Time
			)
			client := newOnboardWaitTransport(&granted, func() {
				passMu.Lock()
				if inDaemonPass.Load() {
					daemonPasses = append(daemonPasses, time.Now())
				} else {
					waitPasses = append(waitPasses, time.Now())
				}
				passMu.Unlock()
			})
			janitor, err := publish.NewInstallationJanitor(
				state.ks, client, "https://api.github.test", state.authority, state.authority,
				state.recorder, state.recorder, time.Now, daemoncompose.DefaultJanitorRemovalBound,
			)
			if err != nil {
				t.Fatal(err)
			}
			host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
				Store:     state.st,
				Authority: state.authority,
				Keystore:  state.ks,
				Janitor:   janitor,
				Now:       time.Now,
			})
			defer func() { _ = host.Close(context.Background()) }()

			const arriveAt = 5 * time.Second
			schedPassErr := make(chan error, 1)
			go func() {
				time.Sleep(arriveAt)
				granted.Store(true)
				inDaemonPass.Store(true)
				err := janitor.RunScheduledPass(t.Context())
				inDaemonPass.Store(false)
				schedPassErr <- err
			}()

			env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
			started := time.Now()
			runCalled := false
			err = env.withTrusted(t.Context(), onboardConfig{
				RegistrationID: onboardTestRegID,
				RepositoryID:   onboardTestNewRepoID,
				InstallWait:    time.Minute,
			}, onboardTestInstID, func(j onboardJanitor) error {
				runCalled = true
				if !j.AllowsRepository(onboardTestRegID, onboardTestInstID, onboardTestNewRepoID) {
					t.Fatal("janitor did not allow repository inside withTrusted callback")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("withTrusted: %v", err)
			}
			if err := <-schedPassErr; err != nil {
				t.Fatalf("simulated daemon janitor pass: %v", err)
			}
			if !runCalled {
				t.Fatal("withTrusted did not run callback")
			}
			if elapsed := time.Since(started); elapsed < arriveAt || elapsed > arriveAt+200*time.Millisecond {
				t.Fatalf("withTrusted elapsed = %s, want within 200ms of %s", elapsed, arriveAt)
			}
			passMu.Lock()
			gotWait := slices.Clone(waitPasses)
			gotDaemon := slices.Clone(daemonPasses)
			passMu.Unlock()
			if len(gotWait) != 1 || gotWait[0].Sub(started) != 0 {
				t.Fatalf("wait-requested passes = %v, want single immediate pass at %v", gotWait, started)
			}
			if len(gotDaemon) != 1 {
				t.Fatalf("simulated daemon passes = %d, want 1", len(gotDaemon))
			}
		})
	})
}

// TestOnboardInDaemonPendingWaitThrottlesPasses proves the daemon's
// pending-installation wait requests its first janitor pass immediately
// (throttled at installPollInterval), spaces every later pass by at least
// onboardDaemonPassRetryInterval, and finishes without another pass when the
// daemon's own janitor and scheduler resolve the schedule between passes.
func TestOnboardInDaemonPendingWaitThrottlesPasses(t *testing.T) {
	t.Parallel()
	t.Run("long wait spaces later passes", func(t *testing.T) {
		t.Parallel()
		state := newOnboardWaitTestState(t, false)
		synctest.Test(t, func(t *testing.T) {
			var (
				granted   atomic.Bool
				passMu    sync.Mutex
				passTimes []time.Time
			)
			client := newOnboardWaitTransport(&granted, func() {
				passMu.Lock()
				passTimes = append(passTimes, time.Now())
				passMu.Unlock()
			})
			janitor, err := publish.NewInstallationJanitor(
				state.ks, client, "https://api.github.test", state.authority, state.authority,
				state.recorder, state.recorder, time.Now, daemoncompose.DefaultJanitorRemovalBound,
			)
			if err != nil {
				t.Fatal(err)
			}
			sched, err := scheduler.New(state.st, domain.ModeUnattended, func() time.Time { return time.Now().UTC() },
				map[domain.ScheduleKind]scheduler.Registration{
					domain.ScheduleInstallationPoll: daemoncompose.InstallPollRegistration(state.authority, janitor),
				})
			if err != nil {
				t.Fatal(err)
			}
			host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
				Store:     state.st,
				Authority: state.authority,
				Keystore:  state.ks,
				Janitor:   janitor,
				Now:       time.Now,
			})
			host.SetScheduler(sched)
			defer func() { _ = host.Close(context.Background()) }()

			// Warm up and sleep between installPollInterval and
			// onboardDaemonPassRetryInterval so the wait's first pass proves it
			// stays at installPollInterval.
			if err := host.RequestJanitorPass(t.Context(), installPollInterval); err != nil {
				t.Fatalf("warm-up pass: %v", err)
			}
			time.Sleep(5 * time.Second)
			passMu.Lock()
			passTimes = nil
			passMu.Unlock()

			const wait = 50 * time.Second
			started := time.Now()
			if _, err := operations.BeginInstallation(t.Context(), state.authority, operations.InstallationIntentRequest{
				RegistrationID: onboardTestRegID,
				Account:        "example",
				AccountID:      onboardTestAccountID,
				InstallationID: 0,
				RepositoryID:   onboardTestNewRepoID,
				ExpiresAt:      started.UTC().Add(wait),
			}, time.Now); err != nil {
				t.Fatalf("BeginInstallation: %v", err)
			}

			env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			err = env.withPending(ctx, onboardConfig{
				RegistrationID: onboardTestRegID,
				RepositoryID:   onboardTestNewRepoID,
			}, func(onboardJanitor) error {
				t.Fatal("withPending ran callback after pending intent expired")
				return nil
			})
			var expired *operations.ExpiredIntentError
			if !errors.As(err, &expired) {
				t.Fatalf("withPending err = %v, want *operations.ExpiredIntentError", err)
			}
			if elapsed := time.Since(started); elapsed != wait {
				t.Fatalf("withPending elapsed = %s, want %s", elapsed, wait)
			}

			passMu.Lock()
			got := slices.Clone(passTimes)
			passMu.Unlock()
			if len(got) != 4 {
				t.Fatalf("requested passes during %s wait = %d (%v), want 4", wait, len(got), got)
			}
			if offset := got[0].Sub(started); offset != 0 {
				t.Fatalf("first pass offset = %s, want 0 (immediate)", offset)
			}
			for i := 1; i < len(got); i++ {
				if gap := got[i].Sub(got[i-1]); gap < onboardDaemonPassRetryInterval {
					t.Fatalf("gap between pass %d and %d = %s, want >= %s", i, i+1, gap, onboardDaemonPassRetryInterval)
				}
			}
		})
	})

	t.Run("readiness between passes ends wait without another pass", func(t *testing.T) {
		t.Parallel()
		state := newOnboardWaitTestState(t, false)
		synctest.Test(t, func(t *testing.T) {
			var (
				granted      atomic.Bool
				inDaemonPass atomic.Bool
				passMu       sync.Mutex
				waitPasses   []time.Time
				daemonPasses []time.Time
			)
			client := newOnboardWaitTransport(&granted, func() {
				passMu.Lock()
				if inDaemonPass.Load() {
					daemonPasses = append(daemonPasses, time.Now())
				} else {
					waitPasses = append(waitPasses, time.Now())
				}
				passMu.Unlock()
			})
			janitor, err := publish.NewInstallationJanitor(
				state.ks, client, "https://api.github.test", state.authority, state.authority,
				state.recorder, state.recorder, time.Now, daemoncompose.DefaultJanitorRemovalBound,
			)
			if err != nil {
				t.Fatal(err)
			}
			sched, err := scheduler.New(state.st, domain.ModeUnattended, func() time.Time { return time.Now().UTC() },
				map[domain.ScheduleKind]scheduler.Registration{
					domain.ScheduleInstallationPoll: daemoncompose.InstallPollRegistration(state.authority, janitor),
				})
			if err != nil {
				t.Fatal(err)
			}
			host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
				Store:     state.st,
				Authority: state.authority,
				Keystore:  state.ks,
				Janitor:   janitor,
				Now:       time.Now,
			})
			host.SetScheduler(sched)
			defer func() { _ = host.Close(context.Background()) }()

			started := time.Now()
			if _, err := operations.BeginInstallation(t.Context(), state.authority, operations.InstallationIntentRequest{
				RegistrationID: onboardTestRegID,
				Account:        "example",
				AccountID:      onboardTestAccountID,
				InstallationID: 0,
				RepositoryID:   onboardTestNewRepoID,
				ExpiresAt:      started.UTC().Add(time.Minute),
			}, time.Now); err != nil {
				t.Fatalf("BeginInstallation: %v", err)
			}

			const arriveAt = 5 * time.Second
			schedErrCh := make(chan error, 1)
			go func() {
				time.Sleep(arriveAt)
				granted.Store(true)
				inDaemonPass.Store(true)
				passErr := janitor.RunScheduledPass(t.Context())
				inDaemonPass.Store(false)
				if passErr != nil {
					schedErrCh <- passErr
					return
				}
				schedErrCh <- sched.RunOnce(t.Context())
			}()

			env := newDaemonOnboardEnv(host, io.Discard, io.Discard)
			runCalled := false
			err = env.withPending(t.Context(), onboardConfig{
				RegistrationID: onboardTestRegID,
				RepositoryID:   onboardTestNewRepoID,
			}, func(onboardJanitor) error {
				runCalled = true
				return nil
			})
			if err != nil {
				t.Fatalf("withPending: %v", err)
			}
			if err := <-schedErrCh; err != nil {
				t.Fatalf("simulated daemon pass and scheduler run: %v", err)
			}
			if !runCalled {
				t.Fatal("withPending did not run callback")
			}
			if elapsed := time.Since(started); elapsed < arriveAt || elapsed > arriveAt+installPollInterval/2 {
				t.Fatalf("withPending elapsed = %s, want within %s of %s", elapsed, installPollInterval/2, arriveAt)
			}
			passMu.Lock()
			gotWait := slices.Clone(waitPasses)
			gotDaemon := slices.Clone(daemonPasses)
			passMu.Unlock()
			if len(gotWait) != 1 || gotWait[0].Sub(started) != 0 {
				t.Fatalf("wait-requested passes = %v, want single immediate pass at %v", gotWait, started)
			}
			if len(gotDaemon) != 1 {
				t.Fatalf("simulated daemon passes = %d, want 1", len(gotDaemon))
			}
		})
	})
}

type channelWriter struct {
	ch chan<- string
}

func (w channelWriter) Write(p []byte) (int, error) {
	w.ch <- string(p)
	return len(p), nil
}

func TestAbsolutizeOnboardArgs(t *testing.T) {
	t.Parallel()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	in := []string{
		"-db", "./local.db",
		"-state-dir=rel/state",
		"-credentials-dir", "rel/creds",
		"-recipe", "rel/verify.json",
		"-source=rel/src",
		"-temp-dir", "rel/tmp",
		"-git", "git",
		"-container", "./bin/container",
		"-go-module-dir", "daemon",
		"-swift-package-dir=app",
		"-resume",
		"example/repo",
	}
	got, err := absolutizeOnboardArgs(in, "/canonical/freeside.db")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-db", "/canonical/freeside.db",
		"-state-dir=" + filepath.Join(wd, "rel/state"),
		"-credentials-dir", filepath.Join(wd, "rel/creds"),
		"-recipe", filepath.Join(wd, "rel/verify.json"),
		"-source=" + filepath.Join(wd, "rel/src"),
		"-temp-dir", filepath.Join(wd, "rel/tmp"),
		"-git", "git",
		"-container", filepath.Join(wd, "bin/container"),
		"-go-module-dir", "daemon",
		"-swift-package-dir=app",
		"-resume",
		"example/repo",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("absolutizeOnboardArgs =\n%v\nwant\n%v", got, want)
	}
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.ch:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("onboard-pipe") }

func (l *pipeListener) dial() (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.ch <- server:
		return client, nil
	case <-l.closed:
		_ = client.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	}
}

type synctestOnboardHarness struct {
	f           *daemonOnboardFixture
	canonicalDB string
	host        *daemoncompose.OnboardHost
	ln          *pipeListener
	cleanup     func()
}

func newSynctestOnboardHarness(
	t *testing.T,
	f *daemonOnboardFixture,
	recorder *publish.StoreRecorder,
	builderHook func(ctx context.Context, stderr io.Writer) error,
) *synctestOnboardHarness {
	t.Helper()
	canonicalDB, err := canonicalDatabasePath(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ghClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			f.github.handle(rec, r)
			return rec.Result(), nil
		}),
	}
	janitor, err := publish.NewInstallationJanitor(
		f.keystore, ghClient, "https://api.github.test", f.authority, f.authority,
		recorder, recorder, time.Now, daemoncompose.DefaultJanitorRemovalBound,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := janitor.RunScheduledPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	running := engine.NewRunningWork()
	memory := &engine.DaemonMemory{
		Store: f.st,
		Bound: ward.LaunchBound{BudgetMiB: 16384, RuntimeVersion: ward.RuntimeNone},
		Now:   time.Now,
	}
	rebuild := &engine.ProjectImageRebuild{
		BuildLimit: 1,
		Memory:     memory,
		Inputs:     projectimage.BuildInputs{BaseBuildRef: onboardTestBaseBuildRef},
	}
	host := daemoncompose.NewOnboardHost(t.Context(), daemoncompose.OnboardHostConfig{
		Store:          f.st,
		Authority:      f.authority,
		Keystore:       f.keystore,
		Janitor:        janitor,
		Rebuild:        rebuild,
		Running:        running,
		Memory:         memory,
		StateDir:       f.stateDir,
		CredentialsDir: f.credsDir,
		ContainerPath:  f.container,
		TempDir:        f.tempDir,
		ServedRepos:    []int64{onboardTestServedRepoID},
		Client:         ghClient,
		APIBase:        "https://api.github.test",
		RemoteBase:     "https://github.com",
		Now:            time.Now,
		NewBuilder: func(_ publish.TokenSource, stderr io.Writer) (operations.ProjectImageBuilder, error) {
			return fakeOnboardImageBuilder{st: f.st, stderr: stderr, beforeDone: builderHook}, nil
		},
	})
	pairing := &pairingControl{dbPath: canonicalDB}
	mux := http.NewServeMux()
	pairing.registerOnboardRoute(mux, host)
	ln := newPipeListener()
	var connWG sync.WaitGroup
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: time.Second,
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				connWG.Add(1)
			case http.StateActive, http.StateIdle:
			case http.StateClosed, http.StateHijacked:
				connWG.Done()
			}
		},
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ln)
	}()
	return &synctestOnboardHarness{
		f:           f,
		canonicalDB: canonicalDB,
		host:        host,
		ln:          ln,
		cleanup: func() {
			_ = srv.Close()
			_ = ln.Close()
			<-serveDone
			connWG.Wait()
			_ = host.Close(context.Background())
		},
	}
}

func (h *synctestOnboardHarness) post(t *testing.T, args []string) (net.Conn, *http.Response, *bufio.Reader) {
	t.Helper()
	absArgs, err := absolutizeOnboardArgs(args, h.canonicalDB)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(absArgs)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(controlEnvelope{DBPath: h.canonicalDB, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := h.ln.dial()
	if err != nil {
		t.Fatalf("dial pipe: %v", err)
	}
	rawReq := fmt.Sprintf(
		"POST %s HTTP/1.1\r\nHost: daemon-control\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		onboardRoute, len(body), body,
	)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		_ = conn.Close()
		t.Fatalf("write raw request: %v", err)
	}
	br := bufio.NewReader(conn)
	req, err := http.NewRequest(http.MethodPost, "http://daemon-control"+onboardRoute, nil)
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read response headers: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		_ = conn.Close()
		t.Fatalf("POST %s HTTP %d: %s", onboardRoute, resp.StatusCode, bytes.TrimSpace(respBody))
	}
	return conn, resp, bufio.NewReader(resp.Body)
}

func (h *synctestOnboardHarness) reviewApprovalDigest(t *testing.T, args []string) domain.Digest {
	t.Helper()
	conn, resp, reader := h.post(t, args)
	defer func() {
		_ = resp.Body.Close()
		_ = conn.Close()
	}()
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var event onboardStreamEvent
			if decErr := json.Unmarshal(trimmed, &event); decErr != nil {
				t.Fatalf("decode review event: %v (%s)", decErr, trimmed)
			}
			if event.Result != nil {
				if event.Result.Error != "" {
					t.Fatalf("review failed: %s", event.Result.Error)
				}
				var review operations.OnboardResult
				if decErr := json.Unmarshal([]byte(event.Result.Output), &review); decErr != nil {
					t.Fatalf("decode review output: %v", decErr)
				}
				return review.ApprovalDigest
			}
		}
		if err != nil {
			t.Fatalf("review stream ended before result: %v", err)
		}
	}
}

func newPreTrustedStoppedFixture(t *testing.T) (*daemonOnboardFixture, *publish.StoreRecorder) {
	t.Helper()
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{stopped: true})
	f.github.setGranted(onboardTestServedRepoID, onboardTestNewRepoID)
	if err := f.authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
		doc.Registrations[0].TrustedInstallations[0].RepositoryIDs = []int64{onboardTestServedRepoID, onboardTestNewRepoID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recorder, err := publish.NewStoreRecorder(f.st)
	if err != nil {
		t.Fatal(err)
	}
	return f, recorder
}

// TestOnboardInDaemonStreamWriteDeadline proves every pre-cancel stream write
// (stderr and the final Result frame) carries a per-write 30-second deadline:
// a client that stops reading has its blocked write fail at 30 seconds, its
// command canceled, and the onboarding slot released, while a client that
// reads slowly within the per-write deadline keeps its stream across writes
// lasting well past 30 seconds total.
func TestOnboardInDaemonStreamWriteDeadline(t *testing.T) {
	t.Parallel()

	t.Run("stopped reader mid-command fails at 30s and releases slot", func(t *testing.T) {
		t.Parallel()
		f, recorder := newPreTrustedStoppedFixture(t)
		synctest.Test(t, func(t *testing.T) {
			type writeResult struct {
				writeErr error
				elapsed  time.Duration
				ctxErr   error
			}
			resCh := make(chan writeResult, 1)
			h := newSynctestOnboardHarness(t, f, recorder, func(ctx context.Context, stderr io.Writer) error {
				started := time.Now()
				_, wErr := io.WriteString(stderr, "project-image: step 1\n")
				resCh <- writeResult{
					writeErr: wErr,
					elapsed:  time.Since(started),
					ctxErr:   ctx.Err(),
				}
				return errors.Join(wErr, ctx.Err())
			})
			defer h.cleanup()

			args := f.baseArgs("example/second", onboardTestNewRepoID)
			digest := h.reviewApprovalDigest(t, args)

			conn, resp, reader := h.post(t, append(slices.Clone(args), "-approve", string(digest)))
			defer func() {
				_ = resp.Body.Close()
				_ = conn.Close()
			}()

			// Read the first stderr frame so we are mid-command, then stop reading.
			firstLine, err := reader.ReadBytes('\n')
			if err != nil || !strings.Contains(string(firstLine), "project-image: building example/second") {
				t.Fatalf("first stderr frame = (%q, %v), want build start notice", firstLine, err)
			}

			var got writeResult
			select {
			case got = <-resCh:
			case <-time.After(2 * time.Minute):
				t.Fatalf("blocked stderr write did not fail within 2m (want %s)", onboardStreamWriteTimeout)
			}
			if !errors.Is(got.writeErr, os.ErrDeadlineExceeded) {
				t.Fatalf("blocked stderr write err = %v, want os.ErrDeadlineExceeded", got.writeErr)
			}
			if got.elapsed != onboardStreamWriteTimeout {
				t.Fatalf("blocked stderr write elapsed = %s, want %s", got.elapsed, onboardStreamWriteTimeout)
			}
			if !errors.Is(got.ctxErr, context.Canceled) {
				t.Fatalf("command ctx.Err() after failed write = %v, want context.Canceled", got.ctxErr)
			}

			synctest.Wait()
			_, done, err := h.host.Begin(t.Context())
			if err != nil {
				t.Fatalf("host.Begin after blocked write timeout = %v, want slot released", err)
			}
			done()
		})
	})

	t.Run("stopped reader before result frame fails at 30s and releases slot", func(t *testing.T) {
		t.Parallel()
		f, recorder := newPreTrustedStoppedFixture(t)
		synctest.Test(t, func(t *testing.T) {
			h := newSynctestOnboardHarness(t, f, recorder, nil)
			defer h.cleanup()

			args := f.baseArgs("example/second", onboardTestNewRepoID)
			conn, resp, _ := h.post(t, args)
			defer func() {
				_ = resp.Body.Close()
				_ = conn.Close()
			}()

			// Review emits no stderr and blocks inside stream.writeResult when
			// the client stops reading after response headers.
			synctest.Wait()
			time.Sleep(onboardStreamWriteTimeout - time.Second)
			if _, _, err := h.host.Begin(t.Context()); !errors.Is(err, daemoncompose.ErrOnboardBusy) {
				t.Fatalf("host.Begin before 30s deadline = %v, want ErrOnboardBusy", err)
			}

			time.Sleep(time.Second)
			synctest.Wait()
			_, done, err := h.host.Begin(t.Context())
			if err != nil {
				t.Fatalf("host.Begin after 30s result-frame deadline = %v, want slot released", err)
			}
			done()
		})
	})

	t.Run("slow reader within per-write deadline keeps stream past 30s total", func(t *testing.T) {
		t.Parallel()
		f, recorder := newPreTrustedStoppedFixture(t)
		synctest.Test(t, func(t *testing.T) {
			h := newSynctestOnboardHarness(t, f, recorder, func(_ context.Context, stderr io.Writer) error {
				for i := 1; i <= 3; i++ {
					if _, err := fmt.Fprintf(stderr, "project-image: step %d\n", i); err != nil {
						return err
					}
				}
				return nil
			})
			defer h.cleanup()

			args := f.baseArgs("example/second", onboardTestNewRepoID)
			digest := h.reviewApprovalDigest(t, args)

			started := time.Now()
			conn, resp, reader := h.post(t, append(slices.Clone(args), "-approve", string(digest)))
			defer func() {
				_ = resp.Body.Close()
				_ = conn.Close()
			}()

			const readPause = onboardStreamWriteTimeout * 2 / 3 // 20s per frame (< 30s), > 30s total
			var stderrText strings.Builder
			var result *commandOutput
			for {
				time.Sleep(readPause)
				line, readErr := reader.ReadBytes('\n')
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var event onboardStreamEvent
					if err := json.Unmarshal(trimmed, &event); err != nil {
						t.Fatalf("decode stream event: %v (%s)", err, trimmed)
					}
					stderrText.WriteString(event.Stderr)
					if event.Result != nil {
						result = event.Result
						break
					}
				}
				if readErr != nil {
					t.Fatalf("slow reader stream ended before result: %v (stderr=%q)", readErr, stderrText.String())
				}
			}
			if result == nil || result.Error != "" {
				t.Fatalf("slow reader result = %+v, want success", result)
			}
			var got operations.OnboardResult
			if err := json.Unmarshal([]byte(result.Output), &got); err != nil {
				t.Fatalf("decode onboard result: %v", err)
			}
			if got.Status != "complete" || got.ProjectImage == nil {
				t.Fatalf("slow reader onboard result = %+v, want complete with project image", got)
			}
			for _, want := range []string{
				"project-image: building example/second",
				"project-image: step 1",
				"project-image: step 2",
				"project-image: step 3",
			} {
				if !strings.Contains(stderrText.String(), want) {
					t.Fatalf("stderr %q missing %q", stderrText.String(), want)
				}
			}
			if elapsed := time.Since(started); elapsed < 5*readPause {
				t.Fatalf("slow reader elapsed = %s, want >= %s", elapsed, 5*readPause)
			}
		})
	})
}

// TestOnboardRefusesStaleControlFileWithHeldLock proves that when the daemon
// lock is held and a stale .control.json points to an unreachable socket,
// freesided onboard includes the "stop the daemon first" instruction around
// the dial error, while a canceled context still returns that context's error.
func TestOnboardRefusesStaleControlFileWithHeldLock(t *testing.T) {
	t.Parallel()
	f := newDaemonOnboardFixture(t, daemonOnboardOptions{stopped: true})
	lock, err := daemonlock.Acquire(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })

	canonicalDB, err := canonicalDatabasePath(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	staleAddr, err := json.Marshal(pairingControlAddress{SocketPath: filepath.Join(f.root, "stale.sock")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonicalDB+".control.json", append(staleAddr, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	args := f.baseArgs("example/second", onboardTestNewRepoID)
	before := captureOnboardWriteSnapshot(t, f, "example/second", onboardTestNewRepoID, "")

	var out bytes.Buffer
	err = runOnboardCommand(t.Context(), args, &out, io.Discard)
	if err == nil {
		t.Fatalf("onboard with stale control file unexpectedly succeeded: %s", out.String())
	}
	wantPrefix := fmt.Sprintf("onboard: stop the daemon first (%s.daemon.lock is held; contact running daemon: ", f.dbPath)
	if !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
	}
	assertOnboardWroteNothing(t, f, before, "example/second", onboardTestNewRepoID, "")

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	err = runOnboardCommand(canceledCtx, args, io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled onboard with stale control file = %v, want context.Canceled", err)
	}
}

func TestOnboardRouteRefusesAnotherDatabase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		envelopeDB, argsDB func(f *daemonOnboardFixture) string
	}{
		{
			name:       "envelope names another database",
			envelopeDB: func(f *daemonOnboardFixture) string { return filepath.Join(f.root, "other.db") },
			argsDB:     func(f *daemonOnboardFixture) string { return f.dbPath },
		},
		{
			name:       "-db names another database",
			envelopeDB: func(f *daemonOnboardFixture) string { return f.dbPath },
			argsDB:     func(f *daemonOnboardFixture) string { return filepath.Join(f.root, "other.db") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDaemonOnboardFixture(t, daemonOnboardOptions{})
			canonical, err := canonicalDatabasePath(f.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			client, err := newControlClient(canonical)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			envelopeDB, err := canonicalDatabasePath(tc.envelopeDB(f))
			if err != nil {
				t.Fatal(err)
			}
			client.dbPath = envelopeDB
			args := f.baseArgs("example/second", onboardTestNewRepoID)
			args[slices.Index(args, "-db")+1] = tc.argsDB(f)
			before := captureOnboardWriteSnapshot(t, f, "example/second", onboardTestNewRepoID, "")
			var out bytes.Buffer
			err = callOnboardStream(t.Context(), client, args, &out, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "database path mismatch") {
				t.Fatalf("onboard against another database = %v (output %q), want a mismatch refusal", err, out.String())
			}
			assertOnboardWroteNothing(t, f, before, "example/second", onboardTestNewRepoID, "")
		})
	}
}

func TestCanonicalPathResolvesASymlinkedRootUnderMissingSegments(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	viaLink, err := canonicalPath(filepath.Join(link, "missing", "state"))
	if err != nil {
		t.Fatal(err)
	}
	viaReal, err := canonicalPath(filepath.Join(real, "missing", "state"))
	if err != nil {
		t.Fatal(err)
	}
	if viaLink != viaReal || filepath.Base(filepath.Dir(viaLink)) != "missing" {
		t.Fatalf("canonical paths %q and %q, want one path ending in missing/state", viaLink, viaReal)
	}
}
