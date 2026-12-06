package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const (
	projectImageEncodingVersion            = "freeside.project-image/v1"
	projectImageEnvironmentEncodingVersion = "freeside.project-image/v2"
	projectImageEnvironmentVersion         = "freeside.project-image-environment/v1"
	projectImageGoEncodingVersion          = "freeside.project-image/v3"
	projectImageGoEnvironmentVersion       = "freeside.project-image-environment/v2"
	projectImageSwiftEncodingVersion       = "freeside.project-image/v4"
	projectImageSwiftEnvironmentVersion    = "freeside.project-image-environment/v3"
	projectImageGoSwiftEncodingVersion     = "freeside.project-image/v5"
	projectImageGoSwiftEnvironmentVersion  = "freeside.project-image-environment/v4"
)

type ProjectToolchain string

const (
	ProjectToolchainNPM     ProjectToolchain = "npm"
	ProjectToolchainGo      ProjectToolchain = "go"
	ProjectToolchainSwift   ProjectToolchain = "swift"
	ProjectToolchainGoSwift ProjectToolchain = "go+swift"
)

var AllProjectToolchains = []ProjectToolchain{
	ProjectToolchainNPM, ProjectToolchainGo, ProjectToolchainSwift, ProjectToolchainGoSwift,
}

func (t ProjectToolchain) valid() bool {
	switch t {
	case ProjectToolchainNPM, ProjectToolchainGo, ProjectToolchainSwift, ProjectToolchainGoSwift:
		return true
	default:
		return false
	}
}

func (t ProjectToolchain) Members() []ProjectToolchain {
	switch t {
	case ProjectToolchainNPM, ProjectToolchainGo, ProjectToolchainSwift:
		return []ProjectToolchain{t}
	case ProjectToolchainGoSwift:
		return []ProjectToolchain{ProjectToolchainGo, ProjectToolchainSwift}
	}
	return nil
}

func (t ProjectToolchain) Includes(member ProjectToolchain) bool {
	return slices.Contains(t.Members(), member)
}

type ProjectImageInputLayout struct {
	Toolchain       ProjectToolchain
	GoModuleDir     string
	SwiftPackageDir string
}

func (l ProjectImageInputLayout) Validate() error {
	if !l.Toolchain.valid() {
		return fmt.Errorf("project image toolchain %q: %w", l.Toolchain, ErrProjectImageInvalid)
	}
	if !ValidProjectGoModuleDir(l.GoModuleDir) ||
		(!l.Toolchain.Includes(ProjectToolchainGo) && l.GoModuleDir != "") {
		return fmt.Errorf("project image go_module_dir %q: %w", l.GoModuleDir, ErrProjectImageInvalid)
	}
	if !ValidProjectSwiftPackageDir(l.SwiftPackageDir) ||
		(!l.Toolchain.Includes(ProjectToolchainSwift) && l.SwiftPackageDir != "") {
		return fmt.Errorf("project image swift_package_dir %q: %w", l.SwiftPackageDir, ErrProjectImageInvalid)
	}
	return nil
}

var projectGoModuleDirSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func ValidProjectGoModuleDir(dir string) bool {
	if dir == "" {
		return true
	}
	if len(dir) > 255 {
		return false
	}
	for _, segment := range strings.Split(dir, "/") {
		if !projectGoModuleDirSegment.MatchString(segment) {
			return false
		}
	}
	return true
}

func ValidProjectSwiftPackageDir(dir string) bool {
	return ValidProjectGoModuleDir(dir)
}

var (
	ErrProjectImageInvalid      = errors.New("project image provenance is invalid")
	ErrProjectImageInconsistent = errors.New("project image identity does not match its content")
	ErrProjectImageIncompatible = errors.New("project image is not compatible with the run base")
)

var (
	projectRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	projectCommitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	projectSHA256Pattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type ProjectImage struct {
	ID                 Digest                   `json:"id"`
	Repository         string                   `json:"repository"`
	RepositoryID       int64                    `json:"repository_id"`
	CommitSHA          string                   `json:"commit_sha"`
	RecipeDigest       Digest                   `json:"recipe_digest"`
	PreparationCommand []string                 `json:"preparation_command"`
	BaseImageRef       ImageRef                 `json:"base_image_ref"`
	ImageRef           ImageRef                 `json:"image_ref"`
	Environment        *ProjectImageEnvironment `json:"environment"`
}

type ProjectImageEnvironment struct {
	Toolchain             ProjectToolchain `json:"toolchain,omitempty"`
	GoModuleDir           string           `json:"go_module_dir,omitempty"`
	SwiftPackageDir       string           `json:"swift_package_dir,omitempty"`
	PackageJSONSHA256     string           `json:"package_json_sha256,omitempty"`
	PackageLockSHA256     string           `json:"package_lock_sha256,omitempty"`
	GoModSHA256           string           `json:"go_mod_sha256,omitempty"`
	GoSumSHA256           string           `json:"go_sum_sha256,omitempty"`
	PackageSwiftSHA256    string           `json:"package_swift_sha256,omitempty"`
	PackageResolvedSHA256 string           `json:"package_resolved_sha256,omitempty"`
	PreparationDigest     Digest           `json:"preparation_digest"`
}

func (e ProjectImageEnvironment) ResolvedToolchain() ProjectToolchain {
	if e.Toolchain == "" {
		return ProjectToolchainNPM
	}
	return e.Toolchain
}

type ProjectImageBaseInputs struct {
	CommitSHA             string
	PackageJSONSHA256     string
	PackageLockSHA256     string
	GoModSHA256           string
	GoSumSHA256           string
	PackageSwiftSHA256    string
	PackageResolvedSHA256 string
	RecipeDigest          Digest
	UnsupportedInputs     []string
}

type ProjectImageInput struct {
	Repository         string
	RepositoryID       int64
	CommitSHA          string
	RecipeDigest       Digest
	PreparationCommand []string
	BaseImageRef       ImageRef
	ImageRef           ImageRef
	Environment        *ProjectImageEnvironment
}

type canonicalProjectImage struct {
	Version            string   `json:"version"`
	Repository         string   `json:"repository"`
	RepositoryID       int64    `json:"repository_id"`
	CommitSHA          string   `json:"commit_sha"`
	RecipeDigest       Digest   `json:"recipe_digest"`
	PreparationCommand []string `json:"preparation_command"`
	BaseImageRef       ImageRef `json:"base_image_ref"`
	ImageRef           ImageRef `json:"image_ref"`
}

type canonicalProjectImageWithEnvironment struct {
	canonicalProjectImage
	Environment ProjectImageEnvironment `json:"environment"`
}

type canonicalProjectImageEnvironment struct {
	Version string `json:"version"`
	ProjectImageEnvironment
}

func NewProjectImage(in ProjectImageInput) (ProjectImage, error) {
	image := ProjectImage{
		Repository:         in.Repository,
		RepositoryID:       in.RepositoryID,
		CommitSHA:          in.CommitSHA,
		RecipeDigest:       in.RecipeDigest,
		PreparationCommand: append([]string{}, in.PreparationCommand...),
		BaseImageRef:       in.BaseImageRef,
		ImageRef:           in.ImageRef,
	}
	if in.Environment != nil {
		environment := *in.Environment
		image.Environment = &environment
	}
	id, err := image.ComputeID()
	if err != nil {
		return ProjectImage{}, err
	}
	image.ID = id
	if err := image.Validate(); err != nil {
		return ProjectImage{}, err
	}
	return image, nil
}

func (p ProjectImage) ComputeID() (Digest, error) {
	canonical := canonicalProjectImage{
		Version:            projectImageEncodingVersion,
		Repository:         p.Repository,
		RepositoryID:       p.RepositoryID,
		CommitSHA:          p.CommitSHA,
		RecipeDigest:       p.RecipeDigest,
		PreparationCommand: p.PreparationCommand,
		BaseImageRef:       p.BaseImageRef,
		ImageRef:           p.ImageRef,
	}
	var preimage any = canonical
	if p.Environment != nil {
		switch p.Environment.ResolvedToolchain() {
		case ProjectToolchainNPM:
			canonical.Version = projectImageEnvironmentEncodingVersion
		case ProjectToolchainGo:
			canonical.Version = projectImageGoEncodingVersion
		case ProjectToolchainSwift:
			canonical.Version = projectImageSwiftEncodingVersion
		case ProjectToolchainGoSwift:
			canonical.Version = projectImageGoSwiftEncodingVersion
		}
		preimage = canonicalProjectImageWithEnvironment{
			canonicalProjectImage: canonical, Environment: *p.Environment,
		}
	}
	body, err := json.Marshal(preimage)
	if err != nil {
		return "", fmt.Errorf("project image id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (e ProjectImageEnvironment) Digest() (Digest, error) {
	var version string
	switch e.ResolvedToolchain() {
	case ProjectToolchainNPM:
		version = projectImageEnvironmentVersion
	case ProjectToolchainGo:
		version = projectImageGoEnvironmentVersion
	case ProjectToolchainSwift:
		version = projectImageSwiftEnvironmentVersion
	case ProjectToolchainGoSwift:
		version = projectImageGoSwiftEnvironmentVersion
	}
	body, err := json.Marshal(canonicalProjectImageEnvironment{
		Version: version, ProjectImageEnvironment: e,
	})
	if err != nil {
		return "", fmt.Errorf("project image environment digest: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (e ProjectImageEnvironment) validate() error {
	if e.Toolchain == ProjectToolchainNPM || (e.Toolchain != "" && !e.Toolchain.valid()) {
		return fmt.Errorf("project image environment toolchain %q: %w",
			e.Toolchain, ErrProjectImageInvalid)
	}
	toolchain := e.ResolvedToolchain()
	if err := (ProjectImageInputLayout{
		Toolchain: toolchain, GoModuleDir: e.GoModuleDir, SwiftPackageDir: e.SwiftPackageDir,
	}).Validate(); err != nil {
		return fmt.Errorf("project image %s environment: %w", toolchain, err)
	}
	npmImage := toolchain.Includes(ProjectToolchainNPM)
	goImage := toolchain.Includes(ProjectToolchainGo)
	swiftImage := toolchain.Includes(ProjectToolchainSwift)
	for _, hash := range []struct {
		name, value string
		required    bool
	}{
		{"package_json_sha256", e.PackageJSONSHA256, npmImage},
		{"package_lock_sha256", e.PackageLockSHA256, npmImage},
		{"go_mod_sha256", e.GoModSHA256, goImage},
		{"go_sum_sha256", e.GoSumSHA256, goImage},
		{"package_swift_sha256", e.PackageSwiftSHA256, swiftImage},
		{"package_resolved_sha256", e.PackageResolvedSHA256, swiftImage},
	} {
		if hash.required && !projectSHA256Pattern.MatchString(hash.value) {
			return fmt.Errorf("project image environment %s %q: %w",
				hash.name, hash.value, ErrProjectImageInvalid)
		}
		if !hash.required && hash.value != "" {
			return fmt.Errorf("project image %s environment carries %s: %w",
				e.ResolvedToolchain(), hash.name, ErrProjectImageInvalid)
		}
	}
	if !contentaddr.Valid(string(e.PreparationDigest)) {
		return fmt.Errorf("project image environment preparation_digest %q: %w",
			e.PreparationDigest, ErrProjectImageInvalid)
	}
	return nil
}

func (p ProjectImage) InputLayout() ProjectImageInputLayout {
	if p.Environment == nil {
		return ProjectImageInputLayout{Toolchain: ProjectToolchainNPM}
	}
	return ProjectImageInputLayout{
		Toolchain:       p.Environment.ResolvedToolchain(),
		GoModuleDir:     p.Environment.GoModuleDir,
		SwiftPackageDir: p.Environment.SwiftPackageDir,
	}
}

func (e ProjectImageEnvironment) ChangedManifests(base ProjectImageBaseInputs) []string {
	type manifest struct{ name, baked, observed string }
	var manifests []manifest
	for _, member := range e.ResolvedToolchain().Members() {
		switch member {
		case ProjectToolchainNPM:
			manifests = append(manifests,
				manifest{"package.json", e.PackageJSONSHA256, base.PackageJSONSHA256},
				manifest{"package-lock.json", e.PackageLockSHA256, base.PackageLockSHA256})
		case ProjectToolchainGo:
			manifests = append(manifests,
				manifest{path.Join(e.GoModuleDir, "go.mod"), e.GoModSHA256, base.GoModSHA256},
				manifest{path.Join(e.GoModuleDir, "go.sum"), e.GoSumSHA256, base.GoSumSHA256})
		case ProjectToolchainSwift:
			manifests = append(manifests,
				manifest{path.Join(e.SwiftPackageDir, "Package.swift"), e.PackageSwiftSHA256, base.PackageSwiftSHA256},
				manifest{
					path.Join(e.SwiftPackageDir, "Package.resolved"), e.PackageResolvedSHA256,
					base.PackageResolvedSHA256,
				})
		case ProjectToolchainGoSwift:
		}
	}
	var changed []string
	for _, m := range manifests {
		if m.baked != m.observed {
			changed = append(changed, m.name)
		}
	}
	return changed
}

func (t ProjectToolchain) displayName() string {
	switch t {
	case ProjectToolchainNPM:
		return "npm"
	case ProjectToolchainGo:
		return "Go"
	case ProjectToolchainSwift:
		return "Swift"
	case ProjectToolchainGoSwift:
		return "Go and Swift"
	}
	return string(t)
}

func (p ProjectImage) AdmissibleAt(base ProjectImageBaseInputs, currentPreparation Digest) error {
	if base.CommitSHA == p.CommitSHA {
		return nil
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s (image %s built at %s, run base %s)",
			ErrProjectImageIncompatible, fmt.Sprintf(format, args...),
			p.ImageRef, p.CommitSHA, base.CommitSHA)
	}
	if p.Environment == nil {
		return refuse("the record predates environment evidence and is usable only at its " +
			"build commit; rebuild the image to reuse it across source-only commits")
	}
	if len(base.UnsupportedInputs) != 0 {
		return refuse("the base contains unsupported %s input %s",
			p.Environment.ResolvedToolchain().displayName(), strings.Join(base.UnsupportedInputs, ", "))
	}
	if changed := p.Environment.ChangedManifests(base); len(changed) != 0 {
		return refuse("%s at the base differs from the baked manifest", changed[0])
	}
	if base.RecipeDigest != "" && base.RecipeDigest != p.RecipeDigest {
		return refuse("the base declares a different verification recipe (%s) than the image baked (%s)",
			base.RecipeDigest, p.RecipeDigest)
	}
	if currentPreparation != p.Environment.PreparationDigest {
		return refuse("the image was built with different toolchain and preparation sources; "+
			"rebuild the image to reuse it (image sources %s, this binary's %q)",
			p.Environment.PreparationDigest, currentPreparation)
	}
	return nil
}

func (p ProjectImage) Validate() error {
	if !projectRepositoryPattern.MatchString(p.Repository) ||
		strings.Contains(p.Repository, "..") {
		return fmt.Errorf("project image repository %q: %w", p.Repository, ErrProjectImageInvalid)
	}
	if p.RepositoryID <= 0 {
		return fmt.Errorf("project image repository_id %d: %w", p.RepositoryID, ErrNonPositive)
	}
	if !projectCommitPattern.MatchString(p.CommitSHA) {
		return fmt.Errorf("project image commit_sha %q: %w", p.CommitSHA, ErrProjectImageInvalid)
	}
	if !contentaddr.Valid(string(p.RecipeDigest)) {
		return fmt.Errorf("project image recipe_digest %q: %w",
			p.RecipeDigest, ErrProjectImageInvalid)
	}
	if len(p.PreparationCommand) == 0 || p.PreparationCommand[0] == "" {
		return fmt.Errorf("project image preparation_command: %w", ErrEmptyField)
	}
	for index, token := range p.PreparationCommand {
		if strings.ContainsRune(token, 0) {
			return fmt.Errorf("project image preparation_command[%d] contains NUL: %w",
				index, ErrProjectImageInvalid)
		}
	}
	if err := p.BaseImageRef.Validate(); err != nil {
		return fmt.Errorf("project image base: %w", err)
	}
	if err := p.ImageRef.Validate(); err != nil {
		return fmt.Errorf("project image result: %w", err)
	}
	if p.Environment != nil {
		if err := p.Environment.validate(); err != nil {
			return err
		}
	}
	if p.ID == "" {
		return fmt.Errorf("project image id: %w", ErrEmptyID)
	}
	computed, err := p.ComputeID()
	if err != nil {
		return err
	}
	if p.ID != computed {
		return fmt.Errorf("project image %s, content resolves to %s: %w",
			p.ID, computed, ErrProjectImageInconsistent)
	}
	return nil
}
