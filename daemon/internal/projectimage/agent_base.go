package projectimage

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const AgentBaseImageName = "freeside-agent-claude"

const claudeVersionArg = "CLAUDE_CODE_VERSION"

const maxContainerfileBytes = 64 << 10

var ErrAgentBaseSource = errors.New("agent base source is not buildable")

var claudeVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`)

func AgentBaseLocalTag(ref domain.ImageRef) string {
	hex := contentaddr.Hex(imageDigest(ref))
	if hex == "" {
		return ""
	}
	return AgentBaseImageName + ":admitted-" + hex[:12]
}

type AgentBaseSource struct {
	TreeSHA       string
	ClaudeVersion string
}

func ReadAgentBaseSource(ctx context.Context, gitPath, checkoutDir, commitSHA string) (AgentBaseSource, error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return AgentBaseSource{}, fmt.Errorf("read agent base source at %s: %w", commitSHA, err)
	}
	defer reader.Close()
	tree, present, err := reader.TreeAt(ctx, commitSHA, domain.AgentBaseSourceDir)
	if err != nil {
		return AgentBaseSource{}, fmt.Errorf("read agent base source at %s: %w", commitSHA, err)
	}
	if !present {
		return AgentBaseSource{}, fmt.Errorf("%s holds no %s: %w", commitSHA, domain.AgentBaseSourceDir, ErrAgentBaseSource)
	}
	containerfile, present, err := reader.ReadFile(
		ctx, commitSHA, domain.AgentBaseSourceDir+"/Containerfile", maxContainerfileBytes)
	if err != nil {
		return AgentBaseSource{}, fmt.Errorf("read agent base Containerfile at %s: %w", commitSHA, err)
	}
	if !present {
		return AgentBaseSource{}, fmt.Errorf("%s holds no %s/Containerfile: %w",
			commitSHA, domain.AgentBaseSourceDir, ErrAgentBaseSource)
	}
	version, err := checkAgentBaseContainerfile(containerfile)
	if err != nil {
		return AgentBaseSource{}, fmt.Errorf("agent base Containerfile at %s: %w", commitSHA, err)
	}
	return AgentBaseSource{TreeSHA: tree, ClaudeVersion: version}, nil
}

var parserDirective = regexp.MustCompile(`(?i)^#\s*(syntax|escape)\s*=`)

func checkAgentBaseContainerfile(content []byte) (string, error) {
	globals := map[string]string{}
	stages := map[string]bool{}
	pinnedImage := func(image string) error {
		if stages[strings.ToLower(image)] {
			return nil
		}
		resolved, err := resolveFromImage(image, globals)
		if err != nil {
			return err
		}
		if err := domain.ImageRef(resolved).Validate(); err != nil {
			return fmt.Errorf("image %s is not digest pinned: %w", image, ErrAgentBaseSource)
		}
		return nil
	}
	version := ""
	seenFrom := false
	lines, err := logicalLines(content)
	if err != nil {
		return "", err
	}
	for _, line := range lines {
		if parserDirective.MatchString(line) {
			return "", fmt.Errorf("the Containerfile names a parser directive: %w", ErrAgentBaseSource)
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "COPY", "ADD", "RUN":
			for _, flag := range fields[1:] {
				if !strings.HasPrefix(flag, "--") {
					break
				}
				for _, image := range flagImages(flag) {
					if err := pinnedImage(image); err != nil {
						return "", err
					}
				}
			}
		case "ARG":
			for _, declaration := range fields[1:] {
				name, value, hasDefault := strings.Cut(declaration, "=")
				if !hasDefault {
					continue
				}
				if !seenFrom {
					globals[name] = value
				}
				if name == claudeVersionArg {
					if version != "" && version != value {
						return "", fmt.Errorf("%s has two defaults, %q and %q: %w",
							claudeVersionArg, version, value, ErrAgentBaseSource)
					}
					version = value
				}
			}
		case "FROM":
			seenFrom = true
			args := fields[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "--") {
				args = args[1:]
			}
			if len(args) == 0 {
				return "", fmt.Errorf("FROM names no image: %w", ErrAgentBaseSource)
			}
			if err := pinnedImage(args[0]); err != nil {
				return "", err
			}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stages[strings.ToLower(args[2])] = true
			}
		}
	}
	if !claudeVersionPattern.MatchString(version) {
		return "", fmt.Errorf("%s default %q is not a release version: %w", claudeVersionArg, version, ErrAgentBaseSource)
	}
	return version, nil
}

func logicalLines(content []byte) ([]string, error) {
	var (
		lines   []string
		pending []string
	)
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "#") || line == "" {
			if len(pending) == 0 {
				lines = append(lines, line)
			}
			continue
		}
		part, continued := strings.CutSuffix(line, `\`)
		pending = append(pending, part)
		if !continued {
			lines = append(lines, strings.Join(pending, " "))
			pending = nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan Containerfile: %w", err)
	}
	if len(pending) > 0 {
		lines = append(lines, strings.Join(pending, " "))
	}
	return lines, nil
}

func flagImages(flag string) []string {
	if image, ok := strings.CutPrefix(flag, "--from="); ok {
		return []string{image}
	}
	spec, ok := strings.CutPrefix(flag, "--mount=")
	if !ok {
		return nil
	}
	var images []string
	for _, option := range strings.Split(spec, ",") {
		if image, ok := strings.CutPrefix(option, "from="); ok {
			images = append(images, image)
		}
	}
	return images
}

func resolveFromImage(image string, globals map[string]string) (string, error) {
	name := ""
	switch {
	case strings.HasPrefix(image, "${") && strings.HasSuffix(image, "}"):
		name = image[2 : len(image)-1]
	case strings.HasPrefix(image, "$"):
		name = image[1:]
	default:
		if strings.Contains(image, "$") {
			return "", fmt.Errorf("FROM %s mixes text and arguments: %w", image, ErrAgentBaseSource)
		}
		return image, nil
	}
	value, ok := globals[name]
	if !ok || strings.Contains(value, "$") {
		return "", fmt.Errorf("FROM %s has no literal default before the first FROM: %w", image, ErrAgentBaseSource)
	}
	return value, nil
}

type AgentBaseRequest struct {
	SourceDir     string
	CommitSHA     string
	ClaudeVersion string
	Destination   domain.ImageRef
	DNS           []string
	BuildProxy    string
}

type AgentBase struct {
	ImageRef      domain.ImageRef
	ClaudeVersion string
	LocalTag      string
}

func (b *Builder) BuildAgentBase(ctx context.Context, request AgentBaseRequest) (result AgentBase, err error) {
	if !commitPattern.MatchString(request.CommitSHA) || request.SourceDir == "" ||
		!claudeVersionPattern.MatchString(request.ClaudeVersion) {
		return AgentBase{}, fmt.Errorf("agent base request: %w", ErrInvalidRequest)
	}
	registry, localPort, err := publishedRegistry(request.Destination)
	if err != nil {
		return AgentBase{}, err
	}
	progress, err := startProgress(b.log, b.logDir, b.heartbeat, AgentBaseImageName)
	if err != nil {
		return AgentBase{}, err
	}
	defer progress.finish()
	scratch, err := os.MkdirTemp(b.tempDir, "freeside-agent-base-*")
	if err != nil {
		return AgentBase{}, fmt.Errorf("create agent-base scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // private scratch, best-effort after all handles close

	sourceStep := progress.begin("source materialization", request.CommitSHA)
	sourceDir := filepath.Join(scratch, "source")
	err = b.source.Copy(ctx, request.SourceDir, request.CommitSHA, sourceDir)
	sourceStep.end(err)
	if err != nil {
		return AgentBase{}, fmt.Errorf("materialize agent base source: %w", err)
	}
	contextDir := filepath.Join(sourceDir, filepath.FromSlash(domain.AgentBaseSourceDir))
	containerfile, err := os.ReadFile(filepath.Join(contextDir, "Containerfile")) //nolint:gosec // G304: the build's own scratch checkout
	if err != nil {
		return AgentBase{}, fmt.Errorf("read agent base Containerfile: %w: %w", err, ErrAgentBaseSource)
	}
	pinned, err := checkAgentBaseContainerfile(containerfile)
	if err != nil {
		return AgentBase{}, err
	}
	if pinned != request.ClaudeVersion {
		return AgentBase{}, fmt.Errorf("agent base Containerfile pins Claude Code %s, not the daemon's %s: %w",
			pinned, request.ClaudeVersion, ErrAgentBaseSource)
	}

	token, err := randomToken()
	if err != nil {
		return AgentBase{}, fmt.Errorf("generate agent base build reference: %w", err)
	}
	localRef := AgentBaseImageName + ":build-" + token
	buildStep := progress.beginCommand("container build", localRef+" at "+request.CommitSHA)
	err = b.backend.Build(ctx, buildSpec{
		AgentBase: true, ContextDir: contextDir, LocalRef: localRef,
		DNS: append([]string{}, request.DNS...), BuildProxy: request.BuildProxy,
		Output: buildStep.writer(),
	})
	buildStep.end(err)
	if err != nil {
		return AgentBase{}, fmt.Errorf("build agent base%s: %w", buildStep.noteSuffix(), err)
	}
	defer func() {
		if removeErr := b.backend.RemoveImage(context.WithoutCancel(ctx), localRef); removeErr != nil {
			result = AgentBase{}
			err = errors.Join(err, fmt.Errorf("remove local agent base build: %w", removeErr))
		}
	}()
	localDigest, err := b.backend.ImageDigest(ctx, localRef)
	if err != nil {
		return AgentBase{}, fmt.Errorf("inspect built agent base: %w", err)
	}
	if !validDigest(localDigest) {
		return AgentBase{}, fmt.Errorf("built agent base reported digest %q: %w", localDigest, ErrProofFailed)
	}
	allowlistStep := progress.begin("allowlist", "")
	err = b.backend.CheckAllowlist(ctx, localRef)
	allowlistStep.end(err)
	if err != nil {
		return AgentBase{}, fmt.Errorf("agent base allowlist: %w", proofFailure(err))
	}
	probeStep := progress.begin("probe", "")
	reported, err := b.probeAgentBase(ctx, localRef, request.ClaudeVersion)
	probeStep.end(err)
	if err != nil {
		return AgentBase{}, err
	}

	publishStep := progress.begin("publish", "")
	published, err := b.backend.Publish(ctx, publishSpec{
		LocalRef: localRef, Digest: localDigest, ImageName: AgentBaseImageName,
		RefTag: "base-" + request.CommitSHA[:12], Registry: registry, LocalRegistryPort: localPort,
		RefRecorded: b.lookupRecordedBase,
	})
	publishStep.end(err)
	if err != nil {
		return AgentBase{}, fmt.Errorf("publish agent base: %w", err)
	}
	defer func() {
		if published.release == nil {
			return
		}
		if releaseErr := published.release(); releaseErr != nil {
			result = AgentBase{}
			err = errors.Join(err, fmt.Errorf("release agent base publication: %w", releaseErr))
		}
	}()
	defer func() {
		if published.cleanup == nil {
			return
		}
		if cleanupErr := published.cleanup(context.WithoutCancel(ctx)); cleanupErr != nil {
			result = AgentBase{}
			err = errors.Join(err, fmt.Errorf("clean unpublished agent base: %w", cleanupErr))
		}
	}()
	defer func() {
		if published.discard == nil {
			return
		}
		if discardErr := published.discard(context.WithoutCancel(ctx)); discardErr != nil {
			result = AgentBase{}
			err = errors.Join(err, fmt.Errorf("discard unpublished agent base: %w", discardErr))
		}
	}()
	ref := published.Ref
	repository, _, _ := strings.Cut(string(ref), "@")
	if ref.Validate() != nil || repository != publishedRepository(registry, localPort, AgentBaseImageName) ||
		imageDigest(ref) != localDigest {
		return AgentBase{}, fmt.Errorf(
			"published agent base %q is not %s at the built digest %s: %w",
			ref, AgentBaseImageName, localDigest, ErrProofFailed)
	}
	publishedAllowlistStep := progress.begin("published allowlist", "")
	err = b.backend.CheckAllowlist(ctx, string(ref))
	publishedAllowlistStep.end(err)
	if err != nil {
		return AgentBase{}, fmt.Errorf("published agent base allowlist: %w", proofFailure(err))
	}
	if published.recordBuild != nil {
		if err := published.recordBuild(b.databasePath); err != nil {
			return AgentBase{}, fmt.Errorf("record loopback registry build: %w", err)
		}
	}
	tag := AgentBaseLocalTag(ref)
	if err := b.backend.PinBase(ctx, localRef, tag, localDigest); err != nil {
		return AgentBase{}, fmt.Errorf("tag admitted agent base: %w", err)
	}
	published.cleanup = nil
	published.discard = nil
	return AgentBase{ImageRef: ref, ClaudeVersion: reported, LocalTag: tag}, nil
}

func (b *Builder) probeAgentBase(ctx context.Context, ref, want string) (string, error) {
	run, err := b.backend.Run(ctx, runSpec{ImageRef: ref, Argv: []string{"claude", "--version"}})
	if err != nil {
		return "", fmt.Errorf("probe agent base CLI version: %w", err)
	}
	fields := strings.Fields(string(run.Output))
	if run.ExitCode != 0 || len(fields) == 0 || fields[0] != want {
		return "", fmt.Errorf("agent base reports Claude Code %q (exit %d), not the pinned %s: %w",
			boundedProbeText(run.Output), run.ExitCode, want, ErrProofFailed)
	}
	settings, err := b.backend.Run(ctx, runSpec{ImageRef: ref, Argv: []string{
		"setpriv", "--reuid=1001", "--regid=1001", "--clear-groups",
		"jq", "-e", "(.enabledPlugins | length > 0) and all(.enabledPlugins[]; . == false)",
		"/etc/claude-code/managed-settings.json",
	}})
	if err != nil {
		return "", fmt.Errorf("probe agent base managed settings: %w", err)
	}
	if settings.ExitCode != 0 {
		return "", fmt.Errorf(
			"agent base managed settings are unreadable by the agent user or leave a built-in plugin enabled (exit %d): %w",
			settings.ExitCode, ErrProofFailed)
	}
	return fields[0], nil
}

func boundedProbeText(output []byte) string {
	text := strings.TrimSpace(string(output))
	if len(text) > 200 {
		return text[:200] + "..."
	}
	return text
}

func publishedRegistry(ref domain.ImageRef) (registry string, localPort int, err error) {
	if err := ref.Validate(); err != nil {
		return "", 0, fmt.Errorf("publication destination: %w: %w", err, ErrInvalidRequest)
	}
	destination, _, _ := strings.Cut(string(ref), "@")
	separator := strings.LastIndex(destination, "/")
	if separator <= 0 {
		return "", 0, fmt.Errorf("image reference %q names no registry: %w", ref, ErrInvalidRequest)
	}
	registry = destination[:separator]
	if port, local := strings.CutPrefix(registry, "127.0.0.1:"); local {
		localPort, err = strconv.Atoi(port)
		if err != nil || localPort <= 0 {
			return "", 0, fmt.Errorf("image reference %q names a bad loopback port: %w", ref, ErrInvalidRequest)
		}
		return "", localPort, nil
	}
	return registry, 0, nil
}

func publishedRepository(registry string, localPort int, name string) string {
	if localPort != 0 {
		registry = "127.0.0.1:" + strconv.Itoa(localPort)
	}
	return strings.TrimSuffix(registry, "/") + "/" + name
}
