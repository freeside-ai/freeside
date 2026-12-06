package projectimage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	PreparationPath   = "/usr/local/bin/freeside-project-prepare"
	NPMCachePath      = "/opt/freeside/npm-cache"
	GoModuleCachePath = "/opt/freeside/go-mod-cache"
	SwiftMirrorsPath  = "/opt/freeside/swiftpm-mirrors"
	ScratchDirPrefix  = "freeside-project-image-"

	maxRecipeBytes   = 1 << 20
	maxManifestBytes = 32 << 20
)

var unsupportedInputNames = []string{"npm-shrinkwrap.json", ".npmrc"}

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	commitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	imageNamePattern  = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)
	refTagPattern     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	networkFailure    = regexp.MustCompile(`(?i)(EAI_AGAIN|ENOTFOUND|ECONNREFUSED|ETIMEDOUT|request to https://registry)`)
	goOfflineRefusal  = regexp.MustCompile(`(module lookup disabled by GOPROXY=off|dial tcp|no such host)`)
)

var ErrInvalidRequest = errors.New("invalid project-image build request")

var ErrProofFailed = errors.New("project-image proof failed")

var ErrInstallFailed = errors.New("project-image dependency install failed")

type Request struct {
	Repository        string
	RepositoryID      int64
	CommitSHA         string
	SourceDir         string
	GoModuleDir       string
	SwiftPackageDir   string
	Recipe            []byte
	BaseImageRef      domain.ImageRef
	BaseBuildRef      string
	Registry          string
	LocalRegistryPort int
	ImageName         string
	RefTag            string
	DNS               []string
	BuildProxy        string
}

func NormalizeRequest(request Request) Request {
	if request.ImageName == "" {
		replacer := strings.NewReplacer("/", "-", "_", "-", ".", "-")
		request.ImageName = "freeside-project-" + replacer.Replace(strings.ToLower(request.Repository))
	}
	if request.RefTag == "" {
		request.RefTag = "v1"
	}
	return request
}

type Options struct {
	GitPath            string
	ContainerPath      string
	TempDir            string
	Log                io.Writer
	Tokens             publish.TokenSource
	CredentialDir      string
	DatabasePath       string
	Record             func(context.Context, domain.ProjectImage) error
	LookupRecordedRef  func(context.Context, string) (bool, error)
	LookupRecordedBase func(context.Context, string) (bool, error)
	Registry           RegistryMemory
	ManageBuilder      bool
	LogDir             string
	Heartbeat          time.Duration
}

type Builder struct {
	source             source
	resolver           repositoryResolver
	backend            backend
	record             func(context.Context, domain.ProjectImage) error
	lookupRecordedRef  func(context.Context, string) (bool, error)
	lookupRecordedBase func(context.Context, string) (bool, error)
	databasePath       string
	tempDir            string
	log                io.Writer
	logDir             string
	heartbeat          time.Duration
}

type source interface {
	Fetch(context.Context, string, int64, string, string) error
	Copy(context.Context, string, string, string) error
}

type backend interface {
	ImageDigest(context.Context, string) (string, error)
	PinBase(context.Context, string, string, string) error
	RemoveImage(context.Context, string) error
	Build(context.Context, buildSpec) error
	CheckProvenance(context.Context, string, provenanceSpec) error
	CheckAllowlist(context.Context, string) error
	Run(context.Context, runSpec) (runResult, error)
	Publish(context.Context, publishSpec) (publication, error)
}

type buildSpec struct {
	AgentBase    bool
	ContextDir   string
	LocalRef     string
	BaseRef      string
	BaseDigest   string
	Repository   string
	RepositoryID int64
	CommitSHA    string
	RecipeDigest domain.Digest
	DNS          []string
	BuildProxy   string
	Output       io.Writer
}

type provenanceSpec struct {
	ImageDigest                 string
	BaseBuildRef                string
	BaseDigest                  string
	Repository                  string
	RepositoryID                int64
	CommitSHA                   string
	RecipeDigest                domain.Digest
	Layout                      domain.ProjectImageInputLayout
	NodeVersion                 string
	NodeToolchainArchiveSHA256  string
	PackageJSONSHA256           string
	PackageLockSHA256           string
	GoVersion                   string
	GoToolchainArchiveSHA256    string
	GolangciLintVersion         string
	GolangciLintArchiveSHA256   string
	VacuumVersion               string
	VacuumArchiveSHA256         string
	ShellcheckVersion           string
	ShellcheckArchiveSHA256     string
	PythonVersion               string
	PythonArchiveSHA256         string
	ProcpsVersion               string
	ProcpsArchiveSHA256         string
	Libproc2ArchiveSHA256       string
	GoModSHA256                 string
	GoSumSHA256                 string
	SwiftVersion                string
	SwiftToolchainArchiveSHA256 string
	SwiftAptSnapshot            string
	SwiftAptPackages            string
	PackageSwiftSHA256          string
	PackageResolvedSHA256       string
}

type runSpec struct {
	ImageRef    string
	Workspace   string
	Argv        []string
	MaskedCache string
	Output      io.Writer
}

type runResult struct {
	Output    []byte
	ExitCode  int
	Truncated bool
}

type publishSpec struct {
	LocalRef          string
	Digest            string
	ImageName         string
	RefTag            string
	Registry          string
	LocalRegistryPort int
	RefRecorded       func(context.Context, string) (bool, error)
}

type publication struct {
	Ref         domain.ImageRef
	recordBuild func(databasePath string) error
	cleanup     func(context.Context) error
	discard     func(context.Context) error
	release     func() error
}

func New(opts Options) (*Builder, error) {
	runner := execRunner{}
	git, err := resolveExecutable(opts.GitPath, "git")
	if err != nil {
		return nil, err
	}
	container, err := resolveExecutable(opts.ContainerPath, "container")
	if err != nil {
		return nil, err
	}
	if opts.Record == nil {
		return nil, fmt.Errorf("project image recorder is required: %w", ErrInvalidRequest)
	}
	dbPath, err := resolveDatabasePath(opts.DatabasePath)
	if err != nil {
		return nil, err
	}
	if opts.Tokens != nil {
		if err := privateCredentialDir(opts.CredentialDir); err != nil {
			return nil, err
		}
	}
	return &Builder{
		source:   gitSource{gitPath: git, runner: runner, tokens: opts.Tokens, credentialDir: opts.CredentialDir},
		resolver: defaultRepositoryResolver(opts.Tokens),
		backend: appleBackend{
			containerPath: container, runner: runner, registryMemory: opts.Registry, manageBuilder: opts.ManageBuilder,
		},
		record:             opts.Record,
		lookupRecordedRef:  opts.LookupRecordedRef,
		lookupRecordedBase: opts.LookupRecordedBase,
		databasePath:       dbPath,
		tempDir:            opts.TempDir,
		log:                opts.Log,
		logDir:             opts.LogDir,
		heartbeat:          opts.Heartbeat,
	}, nil
}

func newBuilder(src source, images backend, tempDir string) *Builder {
	return &Builder{
		source: src, resolver: trustedRepositoryResolver{},
		backend: images, record: func(context.Context, domain.ProjectImage) error {
			return nil
		}, tempDir: tempDir,
	}
}

func (b *Builder) Build(
	ctx context.Context,
	request Request,
) (result domain.ProjectImage, err error) {
	normalized, recipe, recipeDigest, err := validateRequest(request)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	progress, err := startProgress(b.log, b.logDir, b.heartbeat, normalized.ImageName)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	defer progress.finish()
	scratch, err := os.MkdirTemp(b.tempDir, ScratchDirPrefix+"*")
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("create project-image scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // private scratch, best-effort after all handles close

	sourceStep := progress.begin("source materialization", normalized.Repository+" at "+normalized.CommitSHA)
	repositoryDir, err := b.materializeRepository(ctx, normalized, scratch)
	if err != nil {
		sourceStep.end(err)
		return domain.ProjectImage{}, err
	}
	sourceDir := filepath.Join(scratch, "source")
	err = b.source.Copy(ctx, repositoryDir, normalized.CommitSHA, sourceDir)
	sourceStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("materialize source tree: %w", err)
	}
	contextDir := filepath.Join(scratch, "context")
	layout, err := createBuildContext(contextDir, sourceDir, normalized, recipeDigest)
	if err != nil {
		return domain.ProjectImage{}, err
	}
	environment, err := bakedEnvironment(contextDir, layout)
	if err != nil {
		return domain.ProjectImage{}, err
	}

	baseDigest := imageDigest(normalized.BaseImageRef)
	observedBase, err := b.backend.ImageDigest(ctx, normalized.BaseBuildRef)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("inspect build-time base %q: %w", normalized.BaseBuildRef, err)
	}
	if observedBase != baseDigest {
		return domain.ProjectImage{}, fmt.Errorf(
			"build-time base %q resolves to %s, expected %s",
			normalized.BaseBuildRef, observedBase, baseDigest)
	}
	baseToken, err := randomToken()
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("generate private base reference: %w", err)
	}
	privateBaseRef := normalized.ImageName + ":freeside-base-" + baseToken
	if err := b.backend.PinBase(
		ctx, normalized.BaseBuildRef, privateBaseRef, baseDigest,
	); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("pin build-time base: %w", err)
	}
	basePinned := true
	defer func() {
		if !basePinned {
			return
		}
		if releaseErr := b.backend.RemoveImage(context.WithoutCancel(ctx), privateBaseRef); releaseErr != nil {
			result = domain.ProjectImage{}
			err = errors.Join(err, fmt.Errorf("release private base reference: %w", releaseErr))
		}
	}()

	localRef := normalized.ImageName + ":" + filepath.Base(scratch) + "-" + strconv.Itoa(os.Getpid())
	buildStep := progress.beginCommand("container build", fmt.Sprintf(
		"%s from %s at %s", localRef, normalized.Repository, normalized.CommitSHA))
	err = b.backend.Build(ctx, buildSpec{
		ContextDir: contextDir, LocalRef: localRef,
		BaseRef: privateBaseRef, BaseDigest: baseDigest,
		Repository: normalized.Repository, RepositoryID: normalized.RepositoryID,
		CommitSHA: normalized.CommitSHA, RecipeDigest: recipeDigest,
		DNS:        append([]string{}, normalized.DNS...),
		BuildProxy: normalized.BuildProxy,
		Output:     buildStep.writer(),
	})
	buildStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("build project image%s: %w", buildStep.noteSuffix(), err)
	}
	defer func() {
		if removeErr := b.backend.RemoveImage(context.WithoutCancel(ctx), localRef); removeErr != nil {
			result = domain.ProjectImage{}
			err = errors.Join(err, fmt.Errorf("remove local project image: %w", removeErr))
		}
	}()
	provenanceStep := progress.begin("provenance", "")
	localDigest, err := b.backend.ImageDigest(ctx, localRef)
	if err != nil {
		provenanceStep.end(err)
		return domain.ProjectImage{}, fmt.Errorf("inspect built image: %w", err)
	}
	if !validDigest(localDigest) {
		err = fmt.Errorf("built image reported digest %q: %w", localDigest, ErrProofFailed)
		provenanceStep.end(err)
		return domain.ProjectImage{}, err
	}
	provenance := expectedProvenance(provenanceSpec{
		ImageDigest:  localDigest,
		BaseBuildRef: privateBaseRef, BaseDigest: baseDigest,
		Repository:   normalized.Repository,
		RepositoryID: normalized.RepositoryID, CommitSHA: normalized.CommitSHA,
		RecipeDigest: recipeDigest, Layout: layout,
	}, environment)
	err = b.backend.CheckProvenance(ctx, localRef, provenance)
	provenanceStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("local image provenance: %w", proofFailure(err))
	}
	if err := b.backend.RemoveImage(context.WithoutCancel(ctx), privateBaseRef); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("release private base reference: %w", err)
	}
	basePinned = false
	allowlistStep := progress.begin("allowlist", "")
	err = b.backend.CheckAllowlist(ctx, localRef)
	allowlistStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("local image allowlist: %w", proofFailure(err))
	}
	if err := b.proveOffline(
		ctx, progress, repositoryDir, normalized.CommitSHA, localRef,
		recipe.ProofCommands(), scratch, layout,
	); err != nil {
		return domain.ProjectImage{}, err
	}

	publishStep := progress.begin("publish", "")
	published, err := b.backend.Publish(ctx, publishSpec{
		LocalRef: localRef, Digest: localDigest, ImageName: normalized.ImageName,
		RefTag: normalized.RefTag, Registry: normalized.Registry,
		LocalRegistryPort: normalized.LocalRegistryPort,
		RefRecorded:       b.lookupRecordedRef,
	})
	publishStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("publish project image: %w", err)
	}
	defer func() {
		if published.release == nil {
			return
		}
		if releaseErr := published.release(); releaseErr != nil {
			result = domain.ProjectImage{}
			err = errors.Join(err, fmt.Errorf("release project-image publication: %w", releaseErr))
		}
	}()
	defer func() {
		if published.cleanup == nil {
			return
		}
		if cleanupErr := published.cleanup(context.WithoutCancel(ctx)); cleanupErr != nil {
			result = domain.ProjectImage{}
			err = errors.Join(err, fmt.Errorf("clean unpublished project image: %w", cleanupErr))
		}
	}()
	defer func() {
		if published.discard == nil {
			return
		}
		if discardErr := published.discard(context.WithoutCancel(ctx)); discardErr != nil {
			result = domain.ProjectImage{}
			err = errors.Join(err, fmt.Errorf("discard unpublished project image: %w", discardErr))
		}
	}()
	ref := published.Ref
	if err := ValidatePublishedRef(normalized, ref); err != nil ||
		imageDigest(ref) != localDigest {
		return domain.ProjectImage{}, fmt.Errorf(
			"published reference %q does not match the approved destination and built digest %s: %w",
			ref, localDigest, ErrProofFailed)
	}
	publishedAllowlistStep := progress.begin("published allowlist", "")
	err = b.backend.CheckAllowlist(ctx, string(ref))
	publishedAllowlistStep.end(err)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("published image allowlist: %w", proofFailure(err))
	}

	result, err = domain.NewProjectImage(domain.ProjectImageInput{
		Repository: normalized.Repository, RepositoryID: normalized.RepositoryID,
		CommitSHA: normalized.CommitSHA, RecipeDigest: recipeDigest,
		PreparationCommand: []string{PreparationPath},
		BaseImageRef:       normalized.BaseImageRef, ImageRef: ref,
		Environment: &environment,
	})
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("construct project-image result: %w", err)
	}
	if published.recordBuild != nil {
		if err := published.recordBuild(b.databasePath); err != nil {
			return domain.ProjectImage{}, fmt.Errorf("record loopback registry build: %w", err)
		}
	}
	if err := b.record(ctx, result); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("record project image: %w", err)
	}
	published.cleanup = nil
	published.discard = nil
	return result, nil
}

func (b *Builder) materializeRepository(
	ctx context.Context, request Request, scratch string,
) (string, error) {
	if request.SourceDir != "" {
		return request.SourceDir, nil
	}
	if err := b.resolver.Verify(ctx, request.Repository, request.RepositoryID); err != nil {
		return "", err
	}
	repositoryDir := filepath.Join(scratch, "repository.git")
	if err := b.source.Fetch(
		ctx, request.Repository, request.RepositoryID, request.CommitSHA, repositoryDir,
	); err != nil {
		return "", fmt.Errorf("materialize %s at %s: %w", request.Repository, request.CommitSHA, err)
	}
	if err := b.resolver.Verify(ctx, request.Repository, request.RepositoryID); err != nil {
		return "", fmt.Errorf("post-fetch repository identity: %w: %w", err, ErrProofFailed)
	}
	return repositoryDir, nil
}

func ValidatePublishedRef(request Request, ref domain.ImageRef) error {
	normalized, _, _, err := validateRequest(request)
	if err != nil {
		return err
	}
	if err := ref.Validate(); err != nil {
		return fmt.Errorf("published reference %q: %w", ref, ErrProofFailed)
	}
	registry := strings.TrimSuffix(normalized.Registry, "/")
	if normalized.LocalRegistryPort != 0 {
		registry = "127.0.0.1:" + strconv.Itoa(normalized.LocalRegistryPort)
	}
	repository, _, ok := strings.Cut(string(ref), "@")
	expected := registry + "/" + normalized.ImageName
	if !ok || repository != expected {
		return fmt.Errorf(
			"published reference %q targets %q, want %q: %w",
			ref, repository, expected, ErrProofFailed,
		)
	}
	return nil
}

func expectedProvenance(spec provenanceSpec, environment domain.ProjectImageEnvironment) provenanceSpec {
	for _, member := range spec.Layout.Toolchain.Members() {
		spec = expectedMemberProvenance(spec, member, environment)
	}
	return spec
}

func expectedMemberProvenance(
	spec provenanceSpec, member domain.ProjectToolchain, environment domain.ProjectImageEnvironment,
) provenanceSpec {
	switch member {
	case domain.ProjectToolchainNPM:
		spec.NodeVersion = nodeToolchainVersion
		spec.NodeToolchainArchiveSHA256 = nodeToolchainArchiveSHA256
		spec.PackageJSONSHA256 = environment.PackageJSONSHA256
		spec.PackageLockSHA256 = environment.PackageLockSHA256
	case domain.ProjectToolchainGo:
		spec.GoVersion = goToolchainVersion
		spec.GoToolchainArchiveSHA256 = goToolchainArchiveSHA256
		spec.GolangciLintVersion = golangciLintVersion
		spec.GolangciLintArchiveSHA256 = golangciLintArchiveSHA256
		spec.VacuumVersion = vacuumVersion
		spec.VacuumArchiveSHA256 = vacuumArchiveSHA256
		spec.ShellcheckVersion = shellcheckVersion
		spec.ShellcheckArchiveSHA256 = shellcheckArchiveSHA256
		spec.PythonVersion = pythonVersion
		spec.PythonArchiveSHA256 = pythonArchiveSHA256
		spec.ProcpsVersion = procpsVersion
		spec.ProcpsArchiveSHA256 = procpsArchiveSHA256
		spec.Libproc2ArchiveSHA256 = libproc2ArchiveSHA256
		spec.GoModSHA256 = environment.GoModSHA256
		spec.GoSumSHA256 = environment.GoSumSHA256
	case domain.ProjectToolchainSwift:
		spec.SwiftVersion = swiftToolchainVersion
		spec.SwiftToolchainArchiveSHA256 = swiftToolchainArchiveSHA256
		spec.SwiftAptSnapshot = swiftAptSnapshot
		spec.SwiftAptPackages = strings.Join(swiftAptPackages, " ")
		spec.PackageSwiftSHA256 = environment.PackageSwiftSHA256
		spec.PackageResolvedSHA256 = environment.PackageResolvedSHA256
	case domain.ProjectToolchainGoSwift:
	}
	return spec
}

type maskedProbe struct {
	argv           []string
	cache          string
	networkAttempt *regexp.Regexp
}

func maskedProbes(layout domain.ProjectImageInputLayout) []maskedProbe {
	var probes []maskedProbe
	for _, member := range layout.Toolchain.Members() {
		switch member {
		case domain.ProjectToolchainNPM:
			probes = append(probes, maskedProbe{[]string{"npm", "ci", "--ignore-scripts"}, NPMCachePath, networkFailure})
		case domain.ProjectToolchainGo:
			probes = append(probes, maskedProbe{goMaskedProbe(layout.GoModuleDir), GoModuleCachePath, goOfflineRefusal})
		case domain.ProjectToolchainSwift:
			probes = append(probes, maskedProbe{
				swiftMaskedProbe(layout.SwiftPackageDir), SwiftMirrorsPath, swiftOfflineRefusal,
			})
		case domain.ProjectToolchainGoSwift:
		}
	}
	return probes
}

func (b *Builder) proveOffline(
	ctx context.Context,
	progress *buildProgress,
	sourceDir, commit, imageRef string,
	commands [][]string,
	scratch string,
	layout domain.ProjectImageInputLayout,
) error {
	preflightStep := progress.beginCommand("offline preflight", "")
	preflight, err := b.backend.Run(ctx, runSpec{ImageRef: imageRef, Argv: []string{"true"}, Output: preflightStep.writer()})
	preflightStep.end(runOutcome(preflight, err))
	if err != nil {
		return fmt.Errorf("offline preflight%s: %w", preflightStep.noteSuffix(), err)
	}
	if preflight.ExitCode != 0 {
		return fmt.Errorf("offline preflight exited %d%s", preflight.ExitCode, preflightStep.noteSuffix())
	}
	if err := b.proveRecipe(
		ctx, progress, sourceDir, commit, imageRef, commands, scratch, "positive", "",
	); err != nil {
		return err
	}

	for index, probe := range maskedProbes(layout) {
		suffix := ""
		if index > 0 {
			suffix = fmt.Sprintf("-%d", index)
		}
		negative := filepath.Join(scratch, "negative"+suffix)
		if err := b.source.Copy(ctx, sourceDir, commit, negative); err != nil {
			return fmt.Errorf("materialize negative workspace: %w", err)
		}
		probeStep := progress.beginCommand("cache-masked"+suffix+" probe", fmt.Sprintf("%q masking %s", probe.argv, probe.cache))
		result, runErr := b.backend.Run(ctx, runSpec{
			ImageRef: imageRef, Workspace: negative,
			Argv: probe.argv, MaskedCache: probe.cache, Output: probeStep.writer(),
		})
		probeStep.end(runErr)
		switch {
		case runErr != nil:
			return fmt.Errorf("cache-masked preparation could not execute%s: %w", probeStep.noteSuffix(), runErr)
		case result.ExitCode == 0:
			if err := b.proveRecipe(
				ctx, progress, sourceDir, commit, imageRef, commands, scratch, "cache-masked"+suffix, probe.cache,
			); err != nil {
				return fmt.Errorf("cache-independent verification: %w", err)
			}
		case !probe.networkAttempt.Match(result.Output):
			return fmt.Errorf("cache-masked preparation failed without a registry/network attempt (%s): %w",
				probeStep.proofOutput(result.Output), ErrProofFailed)
		}
	}
	return nil
}

func (b *Builder) proveRecipe(
	ctx context.Context,
	progress *buildProgress,
	sourceDir, commit, imageRef string,
	commands [][]string,
	scratch string,
	prefix string,
	maskedCache string,
) error {
	for index, argv := range commands {
		workspace := filepath.Join(scratch, fmt.Sprintf("%s-%d", prefix, index))
		if err := b.source.Copy(ctx, sourceDir, commit, workspace); err != nil {
			return fmt.Errorf("materialize positive workspace %d: %w", index, err)
		}
		hydrationStep := progress.beginCommand(fmt.Sprintf("%s hydration %d", prefix, index), "")
		preparation, err := b.backend.Run(ctx, runSpec{
			ImageRef: imageRef, Workspace: workspace, Argv: []string{PreparationPath}, MaskedCache: maskedCache,
			Output: hydrationStep.writer(),
		})
		hydrationStep.end(runOutcome(preparation, err))
		if err != nil {
			return fmt.Errorf("hydrate positive workspace %d%s: %w", index, hydrationStep.noteSuffix(), err)
		}
		if preparation.ExitCode != 0 {
			return fmt.Errorf("hydrate positive workspace %d exited %d (%s): %w",
				index, preparation.ExitCode, hydrationStep.proofOutput(preparation.Output), ErrProofFailed)
		}
		recipeStep := progress.beginCommand(fmt.Sprintf("%s recipe command %d", prefix, index), fmt.Sprintf("%q", argv))
		result, err := b.backend.Run(ctx, runSpec{
			ImageRef: imageRef, Workspace: workspace, Argv: append([]string{}, argv...), MaskedCache: maskedCache,
			Output: recipeStep.writer(),
		})
		recipeStep.end(runOutcome(result, err))
		if err != nil {
			return fmt.Errorf("recipe command %d %q%s: %w", index, argv[0], recipeStep.noteSuffix(), err)
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("recipe command %d %q exited %d (%s): %w",
				index, argv[0], result.ExitCode, recipeStep.proofOutput(result.Output), ErrProofFailed)
		}
	}
	return nil
}

func proofFailure(err error) error {
	if isRuntimeFault(err) {
		return err
	}
	return fmt.Errorf("%w: %w", err, ErrProofFailed)
}

func ValidateRegistry(registry string) error {
	if strings.HasPrefix(registry, "-") ||
		strings.HasPrefix(registry, "/") ||
		strings.HasSuffix(registry, "/") ||
		strings.ContainsAny(registry, " \t\r\n@") ||
		strings.Contains(registry, "://") {
		return fmt.Errorf("registry %q: %w", registry, ErrInvalidRequest)
	}
	hostPort, _, _ := strings.Cut(registry, "/")
	host, _, err := net.SplitHostPort(hostPort)
	if err != nil {
		host = strings.TrimSuffix(strings.TrimPrefix(hostPort, "["), "]")
	}
	if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
		return fmt.Errorf("registry %q is a loopback host; pass the port as -local-registry-port instead: %w",
			registry, ErrInvalidRequest)
	}
	return nil
}

func validateRequest(request Request) (Request, verify.Recipe, domain.Digest, error) {
	request = NormalizeRequest(request)
	if !repositoryPattern.MatchString(request.Repository) || strings.Contains(request.Repository, "..") {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("repository %q: %w", request.Repository, ErrInvalidRequest)
	}
	if request.RepositoryID <= 0 {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("repository id %d: %w", request.RepositoryID, ErrInvalidRequest)
	}
	if !domain.ValidProjectGoModuleDir(request.GoModuleDir) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("go module directory %q: %w", request.GoModuleDir, ErrInvalidRequest)
	}
	if !domain.ValidProjectSwiftPackageDir(request.SwiftPackageDir) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("swift package directory %q: %w",
			request.SwiftPackageDir, ErrInvalidRequest)
	}
	if !commitPattern.MatchString(request.CommitSHA) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("commit %q is not a full lowercase SHA-1: %w",
			request.CommitSHA, ErrInvalidRequest)
	}
	if len(request.Recipe) == 0 || len(request.Recipe) > maxRecipeBytes {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("recipe size %d: %w", len(request.Recipe), ErrInvalidRequest)
	}
	recipe, err := verify.ParseRecipe(request.Recipe)
	if err != nil {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("trusted recipe: %w: %w", err, ErrInvalidRequest)
	}
	if err := request.BaseImageRef.Validate(); err != nil {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("base image: %w: %w", err, ErrInvalidRequest)
	}
	if err := validateBaseBuildRef(request.BaseBuildRef); err != nil {
		return Request{}, verify.Recipe{}, "", err
	}
	if (request.Registry == "") == (request.LocalRegistryPort == 0) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf(
			"exactly one of registry or local registry port is required: %w", ErrInvalidRequest)
	}
	if request.Registry != "" {
		if err := ValidateRegistry(request.Registry); err != nil {
			return Request{}, verify.Recipe{}, "", err
		}
	}
	if request.LocalRegistryPort != 0 &&
		(request.LocalRegistryPort < 1024 || request.LocalRegistryPort > 65535) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("local registry port %d: %w",
			request.LocalRegistryPort, ErrInvalidRequest)
	}
	if !imageNamePattern.MatchString(request.ImageName) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("image name %q: %w", request.ImageName, ErrInvalidRequest)
	}
	if !refTagPattern.MatchString(request.RefTag) {
		return Request{}, verify.Recipe{}, "", fmt.Errorf("reference tag %q: %w", request.RefTag, ErrInvalidRequest)
	}
	if err := validateBuildDNS(request.DNS); err != nil {
		return Request{}, verify.Recipe{}, "", err
	}
	if err := ValidateBuildProxy(request.BuildProxy); err != nil {
		return Request{}, verify.Recipe{}, "", err
	}
	return request, recipe, verify.RecipeDigest(request.Recipe), nil
}

func validateBaseBuildRef(ref string) error {
	if ref == "" {
		return fmt.Errorf("base build ref is required: %w", ErrInvalidRequest)
	}
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\r\n@") || strings.Contains(ref, "://") {
		return fmt.Errorf("base build ref %q: %w", ref, ErrInvalidRequest)
	}
	return nil
}

func validateBuildDNS(servers []string) error {
	for _, dns := range servers {
		if dns == "" || strings.HasPrefix(dns, "-") || strings.ContainsAny(dns, " \t\r\n") {
			return fmt.Errorf("DNS server %q: %w", dns, ErrInvalidRequest)
		}
	}
	return nil
}

func ValidateBuildProxy(raw string) error {
	if raw == "" {
		return nil
	}
	proxy, err := url.Parse(raw)
	if err != nil || proxy.Scheme != "http" || proxy.Host == "" ||
		proxy.User != nil || (proxy.Path != "" && proxy.Path != "/") ||
		proxy.RawQuery != "" || proxy.Fragment != "" {
		return fmt.Errorf("build proxy %q: %w", raw, ErrInvalidRequest)
	}
	return nil
}

func createBuildContext(
	contextDir, sourceDir string,
	request Request,
	recipeDigest domain.Digest,
) (domain.ProjectImageInputLayout, error) {
	layout, err := selectInputLayout(sourceDir, request.GoModuleDir, request.SwiftPackageDir)
	if err != nil {
		return domain.ProjectImageInputLayout{}, err
	}
	if err := os.Mkdir(contextDir, 0o700); err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("create image build context: %w", err)
	}
	launchers := map[string]string{}
	for _, member := range layout.Toolchain.Members() {
		switch member {
		case domain.ProjectToolchainNPM:
			launchers["toolchain-launcher"] = nodeToolchainLauncher
			err = stageNPMInputs(contextDir, sourceDir)
		case domain.ProjectToolchainGo:
			launchers["toolchain-launcher"] = goToolchainLauncher
			err = stageGoInputs(contextDir, sourceDir, layout.GoModuleDir)
		case domain.ProjectToolchainSwift:
			name := "toolchain-launcher"
			if layout.Toolchain == domain.ProjectToolchainGoSwift {
				name = swiftLauncherContextFile
			}
			launchers[name] = swiftToolchainLauncher
			err = stageSwiftInputs(contextDir, sourceDir, layout.SwiftPackageDir)
		case domain.ProjectToolchainGoSwift:
		}
		if err != nil {
			return domain.ProjectImageInputLayout{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(contextDir, "recipe.json"), request.Recipe, 0o600); err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("write trusted recipe to build context: %w", err)
	}
	if err := os.WriteFile(filepath.Join(contextDir, "prepare"), []byte(prepareScriptFor(layout)), 0o700); err != nil { //nolint:gosec // G306
		return domain.ProjectImageInputLayout{}, fmt.Errorf("write preparation helper: %w", err)
	}
	for name, launcher := range launchers {
		if err := os.WriteFile(filepath.Join(contextDir, name), []byte(launcher), 0o755); err != nil { //nolint:gosec // G306: executable fixed builder-owned helper
			return domain.ProjectImageInputLayout{}, fmt.Errorf("write toolchain launcher: %w", err)
		}
		if err := os.Chmod(filepath.Join(contextDir, name), 0o755); err != nil { //nolint:gosec // G302: public fixed launcher inside the private build context
			return domain.ProjectImageInputLayout{}, fmt.Errorf("set toolchain launcher mode: %w", err)
		}
	}
	containerfile := renderContainerfile(layout, request, recipeDigest)
	if err := os.WriteFile(filepath.Join(contextDir, "Containerfile"), []byte(containerfile), 0o600); err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("write generated Containerfile: %w", err)
	}
	return layout, nil
}

func prepareScriptFor(layout domain.ProjectImageInputLayout) string {
	switch layout.Toolchain {
	case domain.ProjectToolchainNPM:
		return prepareScript
	case domain.ProjectToolchainGo:
		return goPrepareScript(layout.GoModuleDir)
	case domain.ProjectToolchainSwift:
		return swiftPrepareScript(layout.SwiftPackageDir)
	case domain.ProjectToolchainGoSwift:
		return goSwiftPrepareScript(layout.GoModuleDir, layout.SwiftPackageDir)
	}
	return ""
}

func selectInputLayout(sourceDir, goModuleDir, swiftPackageDir string) (domain.ProjectImageInputLayout, error) {
	if !domain.ValidProjectGoModuleDir(goModuleDir) {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("go module directory %q: %w", goModuleDir, ErrInvalidRequest)
	}
	if !domain.ValidProjectSwiftPackageDir(swiftPackageDir) {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("swift package directory %q: %w",
			swiftPackageDir, ErrInvalidRequest)
	}
	packageJSON, err := entryExists(filepath.Join(sourceDir, "package.json"))
	if err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("inspect package.json: %w", err)
	}
	goLayout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainGo, GoModuleDir: goModuleDir}
	swiftLayout := domain.ProjectImageInputLayout{
		Toolchain: domain.ProjectToolchainSwift, SwiftPackageDir: swiftPackageDir,
	}
	switch {
	case goModuleDir != "" && swiftPackageDir != "" && packageJSON:
		return domain.ProjectImageInputLayout{}, fmt.Errorf(
			"source contains a root package.json beside the declared Go module %s and Swift package %s; "+
				"no image bakes npm beside another toolchain", goModuleDir, swiftPackageDir)
	case goModuleDir != "" && swiftPackageDir != "":
		return domain.ProjectImageInputLayout{
			Toolchain: domain.ProjectToolchainGoSwift, GoModuleDir: goModuleDir, SwiftPackageDir: swiftPackageDir,
		}, nil
	case goModuleDir != "" && packageJSON:
		return domain.ProjectImageInputLayout{}, fmt.Errorf(
			"source contains a root package.json beside the declared Go module %s; "+
				"no image bakes npm beside another toolchain",
			goModuleDir)
	case goModuleDir != "":
		return goLayout, nil
	case swiftPackageDir != "" && packageJSON:
		return domain.ProjectImageInputLayout{}, fmt.Errorf(
			"source contains a root package.json beside the declared Swift package %s; "+
				"no image bakes npm beside another toolchain",
			swiftPackageDir)
	case swiftPackageDir != "":
		return swiftLayout, nil
	case packageJSON:
		return domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}, nil
	}
	goMod, err := entryExists(filepath.Join(sourceDir, "go.mod"))
	if err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("inspect go.mod: %w", err)
	}
	if goMod {
		return goLayout, nil
	}
	packageSwift, err := entryExists(filepath.Join(sourceDir, "Package.swift"))
	if err != nil {
		return domain.ProjectImageInputLayout{}, fmt.Errorf("inspect Package.swift: %w", err)
	}
	if packageSwift {
		return swiftLayout, nil
	}
	return domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}, nil
}

func entryExists(path string) (bool, error) {
	if _, err := os.Lstat(path); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

func stageNPMInputs(contextDir, sourceDir string) error {
	for _, name := range unsupportedInputNames {
		if _, err := os.Lstat(filepath.Join(sourceDir, name)); err == nil {
			return fmt.Errorf("source contains unsupported npm input %s", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect unsupported npm input %s: %w", name, err)
		}
	}
	for _, name := range []string{"package.json", "package-lock.json"} {
		if err := copyRegularFile(
			filepath.Join(sourceDir, name), filepath.Join(contextDir, name), maxManifestBytes,
		); err != nil {
			return fmt.Errorf("copy %s from exact commit: %w", name, err)
		}
	}
	return nil
}

func bakedEnvironment(
	contextDir string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageEnvironment, error) {
	environment := domain.ProjectImageEnvironment{PreparationDigest: PreparationDigest()}
	if layout.Toolchain != domain.ProjectToolchainNPM {
		environment.Toolchain = layout.Toolchain
	}
	manifests := map[string]*string{}
	for _, member := range layout.Toolchain.Members() {
		switch member {
		case domain.ProjectToolchainNPM:
			manifests["package.json"] = &environment.PackageJSONSHA256
			manifests["package-lock.json"] = &environment.PackageLockSHA256
		case domain.ProjectToolchainGo:
			environment.GoModuleDir = layout.GoModuleDir
			manifests["go.mod"] = &environment.GoModSHA256
			manifests["go.sum"] = &environment.GoSumSHA256
		case domain.ProjectToolchainSwift:
			environment.SwiftPackageDir = layout.SwiftPackageDir
			manifests["Package.swift"] = &environment.PackageSwiftSHA256
			manifests["Package.resolved"] = &environment.PackageResolvedSHA256
		case domain.ProjectToolchainGoSwift:
		}
	}
	for name, hash := range manifests {
		content, err := os.ReadFile(filepath.Join(contextDir, name)) //nolint:gosec // G304: fixed manifest name inside the private build context
		if err != nil {
			return domain.ProjectImageEnvironment{}, fmt.Errorf("hash baked %s: %w", name, err)
		}
		*hash = manifestSHA256(content)
	}
	return environment, nil
}

func manifestSHA256(content []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func copyRegularFile(source, target string, maxBytes int64) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source is not a regular file")
	}
	if info.Size() > maxBytes {
		return fmt.Errorf("source exceeds %d-byte cap", maxBytes)
	}
	in, err := os.Open(source) //nolint:gosec // G304: source is a fixed manifest name under the exact materialized commit
	if err != nil {
		return err
	}
	defer in.Close()                                                          //nolint:errcheck // read-only source
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: target is the private generated context plus a fixed name
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(out, io.LimitReader(in, maxBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written > maxBytes {
		return fmt.Errorf("source grew beyond %d-byte cap", maxBytes)
	}
	return nil
}

func imageDigest(ref domain.ImageRef) string {
	_, digest, found := strings.Cut(string(ref), "@")
	if !found {
		return ""
	}
	return digest
}

func validDigest(digest string) bool {
	return contentaddr.Valid(digest)
}

func runOutcome(result runResult, err error) error {
	if err == nil && result.ExitCode != 0 {
		return fmt.Errorf("exited %d", result.ExitCode)
	}
	return err
}

func boundedOutput(output []byte) string {
	const limit = 2048
	if len(output) > limit {
		output = output[len(output)-limit:]
	}
	return strings.TrimSpace(string(output))
}
