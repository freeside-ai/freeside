package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
)

func TestRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // G204: fixed git with test arguments
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", file)
		git("commit", "-q", "-m", file)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q")
	seed := commit("a.go", "package a\n\n// Greeting greets.\nconst Greeting = \"hello\"\n")
	commentOnly := commit("a.go", "package a\n\nconst Greeting = \"hello\"\n")
	literal := commit("a.go", "package a\n\nconst Greeting = \"hullo\"\n")
	added := commit("b.go", "package a\n")
	docSeed := commit("doc.go", "// Package a does things.\npackage a\n")
	docEdit := commit("doc.go", "// Package a does other things.\npackage a\n")

	cases := []struct {
		name       string
		flags      []string
		base, head string
		wantCode   int
		wantOut    string
		wantErr    string
	}{
		{name: "a comment-only change passes", base: seed, head: commentOnly, wantCode: 0, wantOut: "1 files compared, 0 differ\n"},
		{name: "a changed literal fails naming the file", base: commentOnly, head: literal, wantCode: 1, wantOut: "a.go: code differs: base has \"\\\"hello\\\"\" at line 3, head has \"\\\"hullo\\\"\" at line 3\n1 files compared, 1 differ\n"},
		{name: "an added file fails", base: literal, head: added, wantCode: 1, wantOut: "b.go: added\n1 files compared, 1 differ\n"},
		{name: "a run with nothing to compare fails", base: added, head: added, wantCode: 2, wantOut: ""},
		{name: "a doc.go package-doc edit fails by default", base: docSeed, head: docEdit, wantCode: 1, wantOut: "doc.go: kept comment differs: base has \"// Package a does things.\" at line 1 on its own line, indented \"\", head has \"// Package a does other things.\" at line 1 on its own line, indented \"\"\n1 files compared, 1 differ\n"},
		{name: "a doc.go package-doc edit passes with --allow-package-doc", flags: []string{"--allow-package-doc"}, base: docSeed, head: docEdit, wantCode: 0, wantOut: "1 files compared, 0 differ\n"},
		{name: "an unknown flag exits 2 with usage on stderr", flags: []string{"--unknown"}, base: docSeed, head: docEdit, wantCode: 2, wantOut: "", wantErr: "usage: freeside-comment-proof [--allow-package-doc] <base> <head> [<path>...]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			args := append(append([]string(nil), tc.flags...), tc.base, tc.head)
			code := run(args, dir, env, &stdout, &stderr)
			if code != tc.wantCode || stdout.String() != tc.wantOut || (tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr)) {
				t.Fatalf("run = %d, stdout:\n%s\nstderr:\n%s\nwant %d, stdout:\n%s\nstderr containing: %q", code, stdout.String(), stderr.String(), tc.wantCode, tc.wantOut, tc.wantErr)
			}
		})
	}
}
