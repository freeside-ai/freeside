package projectimage

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runPrepareChecksOutsideTheRoom(
	t *testing.T, script string, manifests, present []string, kind string,
) (int, string) {
	t.Helper()
	root := t.TempDir()
	seed := t.TempDir()
	for _, name := range manifests {
		for _, path := range []string{filepath.Join(root, name), filepath.Join(seed, filepath.Base(name))} {
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("manifest\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range present {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		var err error
		switch kind {
		case "file":
			err = os.WriteFile(path, []byte("entry\n"), 0o600)
		case "directory":
			err = os.Mkdir(path, 0o750)
		case "dangling link":
			err = os.Symlink(filepath.Join(root, "missing-target"), path)
		default:
			t.Fatalf("unknown entry kind %q", kind)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	local := strings.NewReplacer(
		"/usr/bin/busybox cmp", "cmp",
		"/opt/freeside/project-seed/", seed+"/",
	).Replace(script)
	command := exec.CommandContext(t.Context(), "/bin/sh", "-s")
	command.Dir = root
	command.Stdin = strings.NewReader("set -eu\n" + local + "exit 0\n")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stderr.String()
	default:
		t.Fatal(err)
		return 0, ""
	}
}

func TestGoPreparationRefusesEachUnsupportedEntryTheGateNames(t *testing.T) {
	t.Parallel()
	manifests := []string{"tool/go.mod", "tool/go.sum"}
	if code, stderr := runPrepareChecksOutsideTheRoom(t, goPrepareChecks("tool"), manifests, nil, ""); code != 0 {
		t.Fatalf("preparation of a clean module = exit %d, %s", code, stderr)
	}
	for _, kind := range preparationEntryKinds {
		for _, entry := range goUnsupportedEntries("tool") {
			code, stderr := runPrepareChecksOutsideTheRoom(t, goPrepareChecks("tool"), manifests, []string{entry}, kind)
			if code != 42 || !strings.Contains(stderr, "unsupported Go input "+entry) {
				t.Errorf("preparation with %s as a %s = exit %d, %q; want exit 42 naming it", entry, kind, code, stderr)
			}
		}
	}
}

func TestSwiftPreparationRefusesEachUnsupportedEntryTheGateNames(t *testing.T) {
	t.Parallel()
	manifests := []string{"app/Package.swift", "app/Package.resolved"}
	for _, kind := range preparationEntryKinds {
		for _, entry := range append(swiftUnsupportedEntries("app"), "app/Package@swift-5.9.swift") {
			code, stderr := runPrepareChecksOutsideTheRoom(t, swiftPrepareBody("app"), manifests, []string{entry}, kind)
			if code != 42 || !strings.Contains(stderr, "unsupported Swift input "+entry) {
				t.Errorf("preparation with %s as a %s = exit %d, %q; want exit 42 naming it", entry, kind, code, stderr)
			}
		}
	}
	body := swiftPrepareBody("app")
	preflight, _, found := strings.Cut(body, "manifest=$(")
	if !found {
		t.Fatal("the Swift preparation no longer reads its manifest after the input checks")
	}
	if code, stderr := runPrepareChecksOutsideTheRoom(t, preflight, manifests, nil, ""); code != 0 {
		t.Fatalf("input checks of a clean package = exit %d, %s", code, stderr)
	}
}

var preparationEntryKinds = []string{"file", "directory", "dangling link"}
