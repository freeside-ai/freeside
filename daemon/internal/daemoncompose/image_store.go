package daemoncompose

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os/exec"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const reseedWalkthrough = `reseed it as "Reseed A Pinned Image That Stopped Resolving" in docs/production-walkthrough.md describes`

func CheckImageInStore(ctx context.Context, containerBin, ref string) error {
	_, err := InspectImageDigest(ctx, containerBin, ref)
	return err
}

func InspectImageDigest(ctx context.Context, containerBin, ref string) (string, error) {
	name := cmp.Or(containerBin, "container")
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("resolve container executable %q: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, path, "image", "inspect", ref) //nolint:gosec // G204: operator-selected container CLI; the ref is one opaque argument
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		return "", fmt.Errorf("inspect image %s: %w\n%s", ref, err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	return inspectedImageDigest(stdout.Bytes(), ref)
}

func inspectedImageDigest(body []byte, ref string) (string, error) {
	var reports []struct {
		Configuration struct {
			Name       string `json:"name"`
			Descriptor struct {
				Digest string `json:"digest"`
			} `json:"descriptor"`
		} `json:"configuration"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		body, &reports, strictjson.RejectInvalidUTF8, strictjson.Limit(1<<20),
	); err != nil {
		return "", fmt.Errorf("decode image inspection for %q: %w", ref, err)
	}
	if len(reports) != 1 {
		return "", fmt.Errorf("inspect image %q returned %d records, want exactly one", ref, len(reports))
	}
	image := reports[0].Configuration
	unqualified := !strings.ContainsAny(ref, "/@")
	if image.Name != ref && (!unqualified || image.Name != "docker.io/library/"+ref) {
		return "", fmt.Errorf("inspect image %q returned object %q", ref, image.Name)
	}
	if !contentaddr.Valid(image.Descriptor.Digest) {
		return "", fmt.Errorf("inspect image %q returned invalid manifest digest %q", ref, image.Descriptor.Digest)
	}
	return image.Descriptor.Digest, nil
}

func ImageStoreFailure(ref string, err error) (evidence, fix string) {
	switch {
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return "the container CLI that inspects " + ref + " was not found", "install the Apple container CLI"
	case imageMissingFromStore(err):
		return ref + " is not in the local container store", reseedImageFix(ref)
	default:
		return ref + " could not be inspected", "run container image inspect " + ref +
			" to see why; start the container system with container system start if it is stopped, " +
			"and if the image is not found, " + reseedImageFix(ref)
	}
}

func imageMissingFromStore(err error) bool {
	return strings.Contains(err.Error(), "image not found")
}

func containerSystemAnswers(err error) bool {
	return err == nil || imageMissingFromStore(err)
}

func reseedImageFix(ref string) string {
	host, _, _ := strings.Cut(ref, "/")
	addr, err := netip.ParseAddrPort(host)
	if err != nil || !addr.Addr().IsLoopback() {
		return reseedWalkthrough
	}
	return fmt.Sprintf("if a registry runs on %s, run container image pull --scheme http %s; otherwise %s",
		host, ref, reseedWalkthrough)
}
