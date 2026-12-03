// Command freeside-project-image manually exercises the reusable project-image
// builder that freesided onboard will later invoke directly.
//
// With -reuse-if-admissible and -source, it first looks for an image already
// recorded in -db that serves the request, and returns it without building.
// The checks mirror onboarding's reuse of an admitted image: the same
// repository, recipe, base, preparation command, toolchain directories, and
// destination; this binary's toolchain and preparation sources; admissibility
// at -commit over the inputs read from -source; and the image still present in
// the local container store at its recorded digest. Any failed check refuses
// that candidate and the next older one is tried; with none left it builds as
// it would without the flag. In that mode the last stderr line on success is
// image_source=reused or image_source=built, so a script can tell which ran.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type stringList []string

func (v *stringList) String() string { return fmt.Sprint([]string(*v)) }

func (v *stringList) Set(value string) error {
	if value == "" {
		return fmt.Errorf("value must not be empty")
	}
	*v = append(*v, value)
	return nil
}

type config struct {
	DBPath            string
	Repository        string
	RepositoryID      int64
	CommitSHA         string
	RecipePath        string
	BaseImageRef      string
	BaseBuildRef      string
	Registry          string
	LocalRegistryPort int
	ImageName         string
	RefTag            string
	GitPath           string
	ContainerPath     string
	TempDir           string
	DNS               []string
	BuildProxy        string
	GoModuleDir       string
	SwiftPackageDir   string
	ReuseIfAdmissible bool
	SourceDir         string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freeside-project-image:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	cfg, err := parseConfig(args, stderr)
	if err != nil {
		return err
	}
	recipe, err := os.ReadFile(cfg.RecipePath)
	if err != nil {
		return fmt.Errorf("read recipe: %w", err)
	}
	s, err := openProjectImageStore(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer s.Close() //nolint:errcheck // primary command error wins
	request := projectimage.Request{
		Repository: cfg.Repository, RepositoryID: cfg.RepositoryID,
		CommitSHA: cfg.CommitSHA, Recipe: recipe,
		BaseImageRef: domain.ImageRef(cfg.BaseImageRef), BaseBuildRef: cfg.BaseBuildRef,
		Registry: cfg.Registry, LocalRegistryPort: cfg.LocalRegistryPort,
		ImageName: cfg.ImageName, RefTag: cfg.RefTag, DNS: cfg.DNS,
		BuildProxy: cfg.BuildProxy, GoModuleDir: cfg.GoModuleDir, SwiftPackageDir: cfg.SwiftPackageDir,
	}
	if cfg.ReuseIfAdmissible {
		var images []domain.ProjectImage
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var listErr error
			images, listErr = tx.ListProjectImages(ctx, cfg.RepositoryID)
			return listErr
		}); err != nil {
			return fmt.Errorf("list recorded project images: %w", err)
		}
		probe := reuseProbe{
			baseInputs: func(probeCtx context.Context, layout domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
				return projectimage.ObserveBaseInputs(probeCtx, cfg.GitPath, cfg.SourceDir, cfg.CommitSHA, layout)
			},
			localDigest: func(probeCtx context.Context, ref string) (string, error) {
				return projectimage.InspectImageDigest(probeCtx, cfg.ContainerPath, ref)
			},
		}
		if image := admissibleImage(ctx, images, request, probe, stderr); image != nil {
			if err := json.NewEncoder(stdout).Encode(image); err != nil {
				return fmt.Errorf("write result: %w", err)
			}
			_, err := fmt.Fprintln(stderr, "image_source=reused")
			return err
		}
	}
	builder, err := projectimage.New(projectimage.Options{
		GitPath: cfg.GitPath, ContainerPath: cfg.ContainerPath,
		TempDir: cfg.TempDir, Log: stderr, DatabasePath: cfg.DBPath,
		Record: func(recordCtx context.Context, image domain.ProjectImage) error {
			return s.WriteInternal(recordCtx, func(tx *store.InternalTx) error {
				return tx.RecordProjectImage(recordCtx, image)
			})
		},
		LookupRecordedRef: func(lookupCtx context.Context, ref string) (bool, error) {
			recorded := false
			err := s.Read(lookupCtx, func(tx *store.ReadTx) error {
				images, listErr := tx.ListProjectImages(lookupCtx, cfg.RepositoryID)
				if listErr != nil {
					return listErr
				}
				for _, image := range images {
					if string(image.ImageRef) == ref {
						recorded = true
						return nil
					}
				}
				return nil
			})
			return recorded, err
		},
	})
	if err != nil {
		return err
	}
	image, err := builder.Build(ctx, request)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(image); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	if cfg.ReuseIfAdmissible {
		_, err := fmt.Fprintln(stderr, "image_source=built")
		return err
	}
	return nil
}

// reuseProbe reads the two facts reuse needs from outside the database: the
// commit's image inputs under an image's layout, and the digest the local
// container store holds for a reference.
type reuseProbe struct {
	baseInputs  func(context.Context, domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error)
	localDigest func(context.Context, string) (string, error)
}

// admissibleImage returns the newest of images (in recorded order, oldest
// first) that serves request, or nil when none does. It logs one line per
// refused candidate, naming the image and the reason.
func admissibleImage(
	ctx context.Context, images []domain.ProjectImage, request projectimage.Request,
	probe reuseProbe, log io.Writer,
) *domain.ProjectImage {
	for i := len(images) - 1; i >= 0; i-- {
		image := images[i]
		if err := reuseRefusal(ctx, image, request, probe); err != nil {
			fmt.Fprintf(log, "freeside-project-image: not reusing %s: %v\n", image.ImageRef, err) //nolint:errcheck // best-effort diagnostic
			continue
		}
		return &image
	}
	return nil
}

// reuseRefusal says why image does not serve request, or nil when it does.
// The checks follow onboarding's servingImage, which reuses an admitted
// image on the same terms, and add the local store check because a rehearsal
// runs the image from this host's container store.
func reuseRefusal(
	ctx context.Context, image domain.ProjectImage, request projectimage.Request, probe reuseProbe,
) error {
	if image.Repository != request.Repository {
		return fmt.Errorf("built for repository %s, not %s", image.Repository, request.Repository)
	}
	if recipe := verify.RecipeDigest(request.Recipe); image.RecipeDigest != recipe {
		return fmt.Errorf("bakes recipe %s, not %s", image.RecipeDigest, recipe)
	}
	if image.BaseImageRef != request.BaseImageRef {
		return fmt.Errorf("built on base %s, not %s", image.BaseImageRef, request.BaseImageRef)
	}
	if !slices.Equal(image.PreparationCommand, []string{projectimage.PreparationPath}) {
		return fmt.Errorf("runs preparation command %q, not %q",
			image.PreparationCommand, projectimage.PreparationPath)
	}
	layout := image.InputLayout()
	if layout.GoModuleDir != request.GoModuleDir || layout.SwiftPackageDir != request.SwiftPackageDir {
		return fmt.Errorf("bakes Go module directory %q and Swift package directory %q; the request declares %q and %q",
			layout.GoModuleDir, layout.SwiftPackageDir, request.GoModuleDir, request.SwiftPackageDir)
	}
	// AdmissibleAt accepts any image at its own build commit, and a retry at
	// the same commit is the common case, so this binary's sources are
	// checked here too.
	if image.Environment == nil || image.Environment.PreparationDigest != projectimage.PreparationDigest() {
		return fmt.Errorf("not built with this binary's toolchain and preparation sources")
	}
	if err := projectimage.ValidatePublishedRef(request, image.ImageRef); err != nil {
		return fmt.Errorf("not at the requested destination: %w", err)
	}
	inputs, err := probe.baseInputs(ctx, layout)
	if err != nil {
		return fmt.Errorf("cannot read commit %s's image inputs: %w", request.CommitSHA, err)
	}
	if err := image.AdmissibleAt(inputs, projectimage.PreparationDigest()); err != nil {
		return err
	}
	_, want, _ := strings.Cut(string(image.ImageRef), "@")
	got, err := probe.localDigest(ctx, string(image.ImageRef))
	if err != nil {
		return fmt.Errorf("cannot inspect the local image: %w", err)
	}
	if got != want {
		return fmt.Errorf("the local container store holds digest %s, not %s", got, want)
	}
	return nil
}

func openProjectImageStore(ctx context.Context, path string) (*store.Store, error) {
	s, _, err := topicstore.Open(ctx, path, store.Options{})
	return s, err
}

func parseConfig(args []string, output io.Writer) (config, error) {
	flags := flag.NewFlagSet("freeside-project-image", flag.ContinueOnError)
	flags.SetOutput(output)
	var cfg config
	var dns stringList
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path for the durable build result (required)")
	flags.StringVar(&cfg.Repository, "repository", "", "canonical owner/name repository (required)")
	flags.Int64Var(&cfg.RepositoryID, "repository-id", 0, "canonical numeric GitHub repository ID (required)")
	flags.StringVar(&cfg.CommitSHA, "commit", "", "exact full lowercase commit SHA (required)")
	flags.StringVar(&cfg.RecipePath, "recipe", "", "trusted verification recipe JSON file (required)")
	flags.StringVar(&cfg.BaseImageRef, "base-image", "", "digest-pinned approved agent base (required)")
	flags.StringVar(&cfg.BaseBuildRef, "base-build-ref", "", "local base tag whose digest must match -base-image (required)")
	flags.StringVar(&cfg.Registry, "registry", "",
		"shared registry host/path destination; a loopback host is refused, use -local-registry-port")
	flags.IntVar(&cfg.LocalRegistryPort, "local-registry-port", 0,
		"managed loopback registry port retained to back the returned reference (1024-65535)")
	flags.StringVar(&cfg.ImageName, "image-name", "", "project image name (default derived from repository)")
	flags.StringVar(&cfg.RefTag, "ref-tag", "v1", "prefix for the one-shot image push tag")
	flags.StringVar(&cfg.GitPath, "git", "", "git executable (default from PATH)")
	flags.StringVar(&cfg.ContainerPath, "container", "", "Apple container executable (default from PATH)")
	flags.StringVar(&cfg.TempDir, "temp-dir", "", "bindable scratch parent (default OS temporary directory)")
	flags.Var(&dns, "dns", "build DNS server; repeatable")
	flags.StringVar(&cfg.BuildProxy, "build-proxy", "",
		"build-only HTTP proxy URL without credentials, overriding the managed build proxy")
	flags.StringVar(&cfg.GoModuleDir, "go-module-dir", "",
		"repository-relative Go module directory to build a Go image for; with -swift-package-dir, "+
			"one image bakes both toolchains "+
			"(default: Go at the root when it holds go.mod and no package.json, npm otherwise)")
	flags.StringVar(&cfg.SwiftPackageDir, "swift-package-dir", "",
		"repository-relative Swift package directory to build a Swift image for; with -go-module-dir, "+
			"one image bakes both toolchains "+
			"(default: Swift at the root when it holds Package.swift and no package.json or go.mod)")
	flags.BoolVar(&cfg.ReuseIfAdmissible, "reuse-if-admissible", false,
		"return the newest image recorded in -db that serves the request instead of building, "+
			"and build only when none does (requires -source)")
	flags.StringVar(&cfg.SourceDir, "source", "",
		"local git checkout holding -commit, read for its image inputs (only with -reuse-if-admissible)")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	if flags.NArg() != 0 {
		return config{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	cfg.DNS = append([]string{}, dns...)
	required := []struct {
		name  string
		value string
	}{
		{"-db", cfg.DBPath},
		{"-repository", cfg.Repository},
		{"-commit", cfg.CommitSHA},
		{"-recipe", cfg.RecipePath},
		{"-base-image", cfg.BaseImageRef},
		{"-base-build-ref", cfg.BaseBuildRef},
	}
	for _, field := range required {
		if field.value == "" {
			return config{}, fmt.Errorf("%s is required", field.name)
		}
	}
	if cfg.ReuseIfAdmissible && cfg.SourceDir == "" {
		return config{}, fmt.Errorf("-reuse-if-admissible requires -source")
	}
	if cfg.SourceDir != "" && !cfg.ReuseIfAdmissible {
		return config{}, fmt.Errorf("-source requires -reuse-if-admissible")
	}
	if cfg.Registry != "" {
		if err := projectimage.ValidateRegistry(cfg.Registry); err != nil {
			return config{}, fmt.Errorf("-registry: %w", err)
		}
	}
	if cfg.RepositoryID <= 0 {
		return config{}, fmt.Errorf("-repository-id must be positive")
	}
	return cfg, nil
}
