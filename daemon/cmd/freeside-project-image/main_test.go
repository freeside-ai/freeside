package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestProjectImageStoreBirthMintsTopicKey(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st, err := openProjectImageStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open project-image store: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close project-image store: %v", err)
	}
	info, err := os.Stat(dbPath + topicstore.KeySuffix)
	if err != nil {
		t.Fatalf("stat project-image topic key: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != sha256.Size {
		t.Fatalf("project-image topic key mode/size = %v/%d, want regular 0600/%d",
			info.Mode(), info.Size(), sha256.Size)
	}
}

func validArgs() []string {
	return []string{
		"-db", "/tmp/project-image.db",
		"-repository", "freeasinbird/gh-imgup",
		"-repository-id", "1278475858",
		"-commit", "6ab4e3dff2be53f74bde9b8b3150290775152f9f",
		"-recipe", "/tmp/recipe.json",
		"-base-image", "example.test/base@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"-base-build-ref", "base:local",
		"-local-registry-port", "5100",
	}
}

func TestParseConfig(t *testing.T) {
	args := append(validArgs(), "-dns", "1.1.1.1", "-dns", "8.8.8.8")
	cfg, err := parseConfig(args, new(bytes.Buffer))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RepositoryID != 1278475858 || cfg.LocalRegistryPort != 5100 ||
		len(cfg.DNS) != 2 || cfg.DNS[1] != "8.8.8.8" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseConfigAcceptsBothToolchainDirectories(t *testing.T) {
	args := append(validArgs(), "-go-module-dir", "daemon", "-swift-package-dir", "app")
	cfg, err := parseConfig(args, new(bytes.Buffer))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GoModuleDir != "daemon" || cfg.SwiftPackageDir != "app" {
		t.Fatalf("GoModuleDir, SwiftPackageDir = %q, %q, want daemon, app", cfg.GoModuleDir, cfg.SwiftPackageDir)
	}
}

func TestImageCheckerFailsWhenCleanupInspectionFails(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required by the image checker")
	}
	stateDir := t.TempDir()
	fakeContainer := filepath.Join(t.TempDir(), "container")
	fake := `#!/usr/bin/env bash
set -euo pipefail
case "$1" in
create)
	shift
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--cidfile) cidfile="$2"; shift 2 ;;
		--label) token="${2#*=}"; shift 2 ;;
		*) shift ;;
		esac
	done
	printf '%s\n' "$token" >"${FAKE_STATE}/token"
	printf '0\n' >"${FAKE_STATE}/inspects"
	printf 'probe-id\n' >"$cidfile"
	;;
inspect)
	count=$(cat "${FAKE_STATE}/inspects")
	count=$((count + 1))
	printf '%s\n' "$count" >"${FAKE_STATE}/inspects"
	if [ "$count" -gt 1 ]; then
		exit 17
	fi
	token=$(cat "${FAKE_STATE}/token")
	printf '[{"id":"probe-id","configuration":{"id":"probe-id","labels":{"ai.freeside.project-image.owner":"%s"},"image":{"reference":"project:test"},"initProcess":{"environment":["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"],"workingDirectory":"/","executable":"sh","arguments":["-c","true"]},"ssh":false,"publishedPorts":[],"publishedSockets":[],"networks":[],"mounts":[]}}]\n' "$token"
	;;
delete)
	touch "${FAKE_STATE}/deleted"
	;;
*)
	exit 2
	;;
esac
`
	execfixture.Write(t, fakeContainer, []byte(fake), 0o700)
	checker := filepath.Join("..", "..", "..", "scripts", "check-agent-image.sh")
	command := exec.CommandContext(t.Context(), "bash", checker, "project:test", fakeContainer) //nolint:gosec // fixed shell and checker with a test-owned fake runtime path
	command.Env = append(os.Environ(), "FAKE_STATE="+stateDir, "TMPDIR="+t.TempDir())
	output, err := command.CombinedOutput()
	if err == nil ||
		!strings.Contains(string(output), "could not inspect probe container probe-id for cleanup") {
		t.Fatalf("checker = %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "deleted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checker deleted an unverifiable probe: %v", err)
	}
}

func TestParseConfigRejectsMissingInputsAndPositionals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing db", validArgs()[2:], "-db is required"},
		{"missing repository id", append(validArgs()[:4], validArgs()[6:]...), "-repository-id must be positive"},
		{"positional", append(validArgs(), "extra"), "unexpected positional"},
		{"loopback registry", append(validArgs()[:14], "-registry", "127.0.0.1:5100"), "-local-registry-port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig(tc.args, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseConfig = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParseConfigReuseFlags(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"reuse without source", []string{"-reuse-if-admissible"}, "-reuse-if-admissible requires -source"},
		{"source without reuse", []string{"-source", "/tmp/checkout"}, "-source requires -reuse-if-admissible"},
		{"both", []string{"-reuse-if-admissible", "-source", "/tmp/checkout"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseConfig(append(validArgs(), tc.extra...), new(bytes.Buffer))
			if tc.want == "" {
				if err != nil || !cfg.ReuseIfAdmissible || cfg.SourceDir != "/tmp/checkout" {
					t.Fatalf("parseConfig = %+v, %v", cfg, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseConfig = %v, want %q", err, tc.want)
			}
		})
	}
}

const (
	reuseRecipe      = `{"commands":[["npm","run","lint"],["npm","test"]],"capture":"none"}`
	reuseOtherRecipe = `{"commands":[["npm","test"]],"capture":"none"}`
	reuseRunCommit   = "6ab4e3dff2be53f74bde9b8b3150290775152f9f"
	reuseBuildCommit = "1111111111111111111111111111111111111111"
	reuseBaseImage   = "example.test/base@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var (
	reuseDigest      = "sha256:" + strings.Repeat("c", 64)
	reusePackageJSON = strings.Repeat("1", 64)
	reusePackageLock = strings.Repeat("2", 64)
)

func reuseRequest() projectimage.Request {
	return projectimage.Request{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: reuseRunCommit, Recipe: []byte(reuseRecipe),
		BaseImageRef: reuseBaseImage, BaseBuildRef: "base:local",
		LocalRegistryPort: 5099, ImageName: "freeside-project-x",
	}
}

// reuseFixture is an npm image built at another commit than the request's,
// so AdmissibleAt compares its baked inputs rather than accepting it by
// commit.
func reuseFixture(digest string) domain.ProjectImage {
	return domain.ProjectImage{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: reuseBuildCommit, RecipeDigest: verify.RecipeDigest([]byte(reuseRecipe)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       reuseBaseImage,
		ImageRef:           domain.ImageRef("127.0.0.1:5099/freeside-project-x@" + digest),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: reusePackageJSON, PackageLockSHA256: reusePackageLock,
			PreparationDigest: projectimage.PreparationDigest(),
		},
	}
}

func reuseInputs() domain.ProjectImageBaseInputs {
	return domain.ProjectImageBaseInputs{
		CommitSHA: reuseRunCommit, PackageJSONSHA256: reusePackageJSON, PackageLockSHA256: reusePackageLock,
	}
}

// refDigestProbe reads the commit's inputs as inputs and reports each
// reference's own digest as the one the local store holds.
func refDigestProbe(inputs domain.ProjectImageBaseInputs) reuseProbe {
	return reuseProbe{
		baseInputs: func(context.Context, domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
			return inputs, nil
		},
		localDigest: func(_ context.Context, ref string) (string, error) {
			_, digest, _ := strings.Cut(ref, "@")
			return digest, nil
		},
	}
}

func TestAdmissibleImage(t *testing.T) {
	otherDigest := domain.Digest("sha256:" + strings.Repeat("e", 64))
	for _, tc := range []struct {
		name    string
		image   func(*domain.ProjectImage)
		request func(*projectimage.Request)
		inputs  func(*domain.ProjectImageBaseInputs)
		probe   func(*reuseProbe)
		reason  string
	}{
		{name: "admissible"},
		{
			name: "repository", request: func(r *projectimage.Request) { r.Repository = "freeasinbird/other" },
			reason: "built for repository",
		},
		{
			name: "recipe", request: func(r *projectimage.Request) { r.Recipe = []byte(reuseOtherRecipe) },
			reason: "bakes recipe",
		},
		{name: "base image", request: func(r *projectimage.Request) {
			r.BaseImageRef = "example.test/base@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
		}, reason: "built on base"},
		{
			name: "preparation command", image: func(i *domain.ProjectImage) { i.PreparationCommand = []string{"/bin/true"} },
			reason: "preparation command",
		},
		{
			name: "go module directory", request: func(r *projectimage.Request) { r.GoModuleDir = "daemon" },
			reason: "Go module directory",
		},
		{
			name: "no environment", image: func(i *domain.ProjectImage) { i.Environment = nil },
			reason: "toolchain and preparation sources",
		},
		{
			name: "preparation digest", image: func(i *domain.ProjectImage) { i.Environment.PreparationDigest = otherDigest },
			reason: "toolchain and preparation sources",
		},
		{
			name: "port", request: func(r *projectimage.Request) { r.LocalRegistryPort = 5100 },
			reason: "requested destination",
		},
		{
			name: "image name", request: func(r *projectimage.Request) { r.ImageName = "freeside-project-y" },
			reason: "requested destination",
		},
		{name: "changed package.json", inputs: func(in *domain.ProjectImageBaseInputs) {
			in.PackageJSONSHA256 = strings.Repeat("9", 64)
		}, reason: "package.json at the base differs"},
		{name: "unsupported input", inputs: func(in *domain.ProjectImageBaseInputs) {
			in.UnsupportedInputs = []string{".npmrc"}
		}, reason: "unsupported"},
		{
			name: "different verify.json", inputs: func(in *domain.ProjectImageBaseInputs) { in.RecipeDigest = otherDigest },
			reason: "different verification recipe",
		},
		{name: "unreadable commit", probe: func(p *reuseProbe) {
			p.baseInputs = func(context.Context, domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
				return domain.ProjectImageBaseInputs{}, errors.New("bad object")
			}
		}, reason: "cannot read commit"},
		{name: "local image missing", probe: func(p *reuseProbe) {
			p.localDigest = func(context.Context, string) (string, error) { return "", errors.New("not found") }
		}, reason: "cannot inspect the local image"},
		{name: "local digest differs", probe: func(p *reuseProbe) {
			p.localDigest = func(context.Context, string) (string, error) { return "sha256:" + strings.Repeat("d", 64), nil }
		}, reason: "local container store holds digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := reuseFixture(reuseDigest)
			request := reuseRequest()
			inputs := reuseInputs()
			if tc.image != nil {
				tc.image(&image)
			}
			if tc.request != nil {
				tc.request(&request)
			}
			if tc.inputs != nil {
				tc.inputs(&inputs)
			}
			probe := refDigestProbe(inputs)
			if tc.probe != nil {
				tc.probe(&probe)
			}
			var log bytes.Buffer
			got := admissibleImage(t.Context(), []domain.ProjectImage{image}, request, probe, &log)
			if tc.reason == "" {
				if got == nil || got.ImageRef != image.ImageRef || log.Len() != 0 {
					t.Fatalf("admissibleImage = %v, log %q; want the fixture", got, log.String())
				}
				return
			}
			want := "freeside-project-image: not reusing " + string(image.ImageRef) + ": "
			if got != nil || !strings.HasPrefix(log.String(), want) || !strings.Contains(log.String(), tc.reason) ||
				strings.Count(log.String(), "\n") != 1 {
				t.Fatalf("admissibleImage = %v, log %q; want a refusal naming %q", got, log.String(), tc.reason)
			}
		})
	}
}

func TestAdmissibleImagePrefersNewest(t *testing.T) {
	older := reuseFixture(reuseDigest)
	newer := reuseFixture("sha256:" + strings.Repeat("d", 64))
	probe := refDigestProbe(reuseInputs())

	got := admissibleImage(t.Context(), []domain.ProjectImage{older, newer}, reuseRequest(), probe, io.Discard)
	if got == nil || got.ImageRef != newer.ImageRef {
		t.Fatalf("admissibleImage = %v, want the newer %s", got, newer.ImageRef)
	}

	newer.PreparationCommand = []string{"/bin/true"}
	var log bytes.Buffer
	got = admissibleImage(t.Context(), []domain.ProjectImage{older, newer}, reuseRequest(), probe, &log)
	if got == nil || got.ImageRef != older.ImageRef || !strings.Contains(log.String(), string(newer.ImageRef)) {
		t.Fatalf("admissibleImage = %v, log %q; want the older %s after refusing the newer",
			got, log.String(), older.ImageRef)
	}
}

// TestRunReusesRecordedImage drives the binary's reuse path end to end over a
// real checkout and database, with a fake container runtime that only answers
// image inspection: any build attempt would fail.
func TestRunReusesRecordedImage(t *testing.T) {
	checkout := t.TempDir()
	packageJSON := []byte(`{"name":"x"}` + "\n")
	packageLock := []byte(`{"lockfileVersion":3}` + "\n")
	if err := os.WriteFile(filepath.Join(checkout, "package.json"), packageJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "package-lock.json"), packageLock, 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", append([]string{"-C", checkout}, args...)...) //nolint:gosec // fixed git with test arguments
		command.Env = append(gitenv.Scrubbed(),
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "seed")
	commit := git("rev-parse", "HEAD")

	image := reuseFixture(reuseDigest)
	image.Environment.PackageJSONSHA256 = fmt.Sprintf("%x", sha256.Sum256(packageJSON))
	image.Environment.PackageLockSHA256 = fmt.Sprintf("%x", sha256.Sum256(packageLock))
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: image.Repository, RepositoryID: image.RepositoryID, CommitSHA: image.CommitSHA,
		RecipeDigest: image.RecipeDigest, PreparationCommand: image.PreparationCommand,
		BaseImageRef: image.BaseImageRef, ImageRef: image.ImageRef, Environment: image.Environment,
	})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st, err := openProjectImageStore(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(t.Context(), image)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	recipePath := filepath.Join(t.TempDir(), "recipe.json")
	if err := os.WriteFile(recipePath, []byte(reuseRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeContainer := filepath.Join(t.TempDir(), "container")
	execfixture.Write(t, fakeContainer, []byte(`#!/bin/sh
if [ "$1 $2" = "image inspect" ]; then
	printf '[{"configuration":{"name":"%s","descriptor":{"digest":"%s"}}}]\n' "$3" "${3#*@}"
	exit 0
fi
echo "unexpected container call: $*" >&2
exit 2
`), 0o700)

	var stdout, stderr bytes.Buffer
	err = run(t.Context(), []string{
		"-db", dbPath, "-repository", image.Repository, "-repository-id", "1278475858",
		"-commit", commit, "-recipe", recipePath,
		"-base-image", reuseBaseImage, "-base-build-ref", "base:local",
		"-local-registry-port", "5099", "-image-name", "freeside-project-x",
		"-container", fakeContainer, "-reuse-if-admissible", "-source", checkout,
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run = %v\nstderr:\n%s", err, stderr.String())
	}
	var got domain.ProjectImage
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.ID != image.ID {
		t.Fatalf("stdout = %q (%v), want image %s", stdout.String(), err, image.ID)
	}
	if lines := strings.Split(strings.TrimSpace(stderr.String()), "\n"); lines[len(lines)-1] != "image_source=reused" {
		t.Fatalf("stderr = %q, want image_source=reused last", stderr.String())
	}
}
