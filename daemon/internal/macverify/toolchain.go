package macverify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var ErrToolchainMismatch = errors.New("macverify: host toolchain differs from the configured pin")

type Toolchain struct {
	XcodeBuild string
	Swift      string
}

var (
	xcodeBuildPattern = regexp.MustCompile(`^[0-9A-Za-z]+$`)
	swiftPattern      = regexp.MustCompile(`^swiftlang-[0-9A-Za-z.]+$`)
	xcodeBuildLine    = regexp.MustCompile(`(?m)^Build version ([0-9A-Za-z]+)$`)
	swiftToken        = regexp.MustCompile(`\bswiftlang-[0-9A-Za-z.]+`)
)

func (t Toolchain) validate() error {
	if !xcodeBuildPattern.MatchString(t.XcodeBuild) {
		return fmt.Errorf("toolchain Xcode build %q is not an xcodebuild -version build number", t.XcodeBuild)
	}
	if !swiftPattern.MatchString(t.Swift) {
		return fmt.Errorf("toolchain Swift %q is not a swiftlang- token", t.Swift)
	}
	return nil
}

func (t Toolchain) String() string { return "Xcode " + t.XcodeBuild + ", " + t.Swift }

func HostToolchain(ctx context.Context) (Toolchain, error) {
	xcode, err := runToolchainProbe(ctx, "xcodebuild", "-version")
	if err != nil {
		return Toolchain{}, err
	}
	swift, err := runToolchainProbe(ctx, "swift", "--version")
	if err != nil {
		return Toolchain{}, err
	}
	build, err := parseXcodeBuild(xcode)
	if err != nil {
		return Toolchain{}, err
	}
	token, err := parseSwiftToken(swift)
	if err != nil {
		return Toolchain{}, err
	}
	return Toolchain{XcodeBuild: build, Swift: token}, nil
}

func runToolchainProbe(ctx context.Context, tool string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", append([]string{tool}, args...)...) //nolint:gosec // G204: fixed xcrun and tool names
	cmd.Env = toolEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := procbound.Run(cmd, hostToolWaitDelay); err != nil {
		return "", fmt.Errorf("read host toolchain: xcrun %s %s: %w: %s",
			tool, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

const hostToolWaitDelay = 10 * time.Second

func toolEnv() []string {
	env := []string{"PATH=" + commandPath, "LC_ALL=C"}
	for _, key := range []string{"HOME", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func parseXcodeBuild(out string) (string, error) {
	m := xcodeBuildLine.FindAllStringSubmatch(out, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("read host toolchain: xcodebuild -version printed %d build versions", len(m))
	}
	return m[0][1], nil
}

func parseSwiftToken(out string) (string, error) {
	m := swiftToken.FindAllString(out, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("read host toolchain: swift --version printed %d swiftlang- tokens", len(m))
	}
	return m[0], nil
}
