package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os/exec"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
)

const reseedWalkthrough = `reseed it as "Reseed A Pinned Image That Stopped Resolving" in docs/production-walkthrough.md describes`

func CheckImageInStore(ctx context.Context, containerBin, ref string) error {
	_, err := projectimage.InspectImageDigest(ctx, containerBin, ref)
	return err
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
