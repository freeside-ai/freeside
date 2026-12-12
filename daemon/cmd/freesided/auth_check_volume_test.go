package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestAuthCheckVolume(t *testing.T) {
	t.Parallel()
	const sentinel = "CHECKVOLUMESENTINEL7f3a9c"
	token, err := runnerio.NewSetupToken([]byte("sk-ant-oat01-" + sentinel + strings.Repeat("x", runnerio.MinSetupTokenBytes)))
	if err != nil {
		t.Fatal(err)
	}
	read := ward.SetupTokenRead{Token: token}
	const image = "registry.example/exporter@sha256:" +
		"0000000000000000000000000000000000000000000000000000000000000000"
	valid := []string{"-exporter-image", image, "-auth-volume", "v"}
	hostState, damagedState, emptyState := t.TempDir(), t.TempDir(), t.TempDir()
	writeHostSetupToken(t, hostState, "v", []byte(token.Reveal()))
	writeHostSetupToken(t, damagedState, "v", []byte(token.Reveal()))
	damagedFile := filepath.Join(daemoncompose.ClaudeTokenStoreDir(damagedState), "v.token")
	if err := os.WriteFile(damagedFile, []byte("other bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	withState := func(dir string) []string { return append(slices.Clone(valid), "-state-dir", dir) }

	cases := []struct {
		name      string
		args      []string
		lookErr   error
		readErr   error
		wantRead  bool
		wantOut   string
		wantInErr []string
	}{
		{name: "valid token", args: valid, wantRead: true, wantOut: `{"volume":"v","ok":true}` + "\n"},
		{
			name: "valid host entry needs no container", args: withState(hostState),
			lookErr: errors.New("not found"), wantOut: `{"volume":"v","ok":true}` + "\n",
		},
		{
			name: "damaged host entry falls back to the volume", args: withState(damagedState),
			wantRead: true, wantOut: `{"volume":"v","ok":true}` + "\n",
		},
		{
			name: "neither host entry nor volume", args: withState(emptyState), wantRead: true,
			readErr:   fmt.Errorf("credential volume %q: %w", "v", ward.ErrCredentialStoreAbsent),
			wantInErr: []string{"entry is absent", "credential store is absent", "auth add"},
		},
		{
			name: "damaged host entry and no volume", args: withState(damagedState), wantRead: true,
			readErr:   fmt.Errorf("credential volume %q: %w", "v", ward.ErrCredentialStoreAbsent),
			wantInErr: []string{"entry is damaged", "credential store is absent"},
		},
		{
			name: "absent volume", args: valid, wantRead: true,
			readErr:   fmt.Errorf("credential volume %q: %w", "v", ward.ErrCredentialStoreAbsent),
			wantInErr: []string{`credential volume "v"`, "credential store is absent", "auth add", "Enroll An Agent Credential"},
		},
		{
			name: "invalid token", args: valid, wantRead: true,
			readErr:   errors.New("stored credential is not a setup token"),
			wantInErr: []string{`"v" holds no valid Claude setup token`, "not a setup token", "Enroll An Agent Credential"},
		},
		{
			name: "container CLI missing", args: valid, lookErr: errors.New("not found"),
			wantInErr: []string{"find container CLI"},
		},
		{name: "missing volume", args: []string{"-exporter-image", image}, wantInErr: []string{"-auth-volume is required"}},
		{name: "missing image", args: []string{"-auth-volume", "v"}, wantInErr: []string{"-exporter-image is required"}},
		{name: "stray argument", args: append(append([]string{}, valid...), "extra"), wantInErr: []string{"unexpected arguments"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotBin, gotImage, gotVolume string
			called := false
			deps := authCheckVolumeDeps{
				lookPath: func(file string) (string, error) { return "/resolved/" + file, tc.lookErr },
				readSetupToken: func(_ context.Context, bin, img, vol string) (ward.SetupTokenRead, error) {
					called = true
					gotBin, gotImage, gotVolume = bin, img, vol
					return read, tc.readErr
				},
			}
			var stdout, stderr bytes.Buffer
			err := runAuthCheckVolumeCommand(context.Background(), tc.args, &stdout, &stderr, deps)
			if called != tc.wantRead {
				t.Fatalf("reader called = %v, want %v", called, tc.wantRead)
			}
			if called && (gotBin != "/resolved/container" || gotImage != image || gotVolume != "v") {
				t.Fatalf("reader got (%q, %q, %q)", gotBin, gotImage, gotVolume)
			}
			if stdout.String() != tc.wantOut {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantOut)
			}
			if (err == nil) != (len(tc.wantInErr) == 0) {
				t.Fatalf("err = %v", err)
			}
			for _, want := range tc.wantInErr {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("err %q lacks %q", err, want)
				}
			}
			for name, s := range map[string]string{"stdout": stdout.String(), "stderr": stderr.String()} {
				if strings.Contains(s, sentinel) {
					t.Fatalf("%s carries the token", name)
				}
			}
			if err != nil && strings.Contains(err.Error(), sentinel) {
				t.Fatal("error carries the token")
			}
		})
	}
}
