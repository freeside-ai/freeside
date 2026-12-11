package ward

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestValidateAgentSpecViolations(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	liveReadIndex := func(s *ContainerSpec) int {
		i := slices.IndexFunc(s.Mounts, func(m Mount) bool {
			return m.Target == LiveReadMountTarget
		})
		if i < 0 {
			panic("spec has no live-read mount at " + LiveReadMountTarget)
		}
		return i
	}

	cases := []struct {
		name      string
		mutate    func(*ContainerSpec)
		wantCheck Check
	}{
		{
			"unknown mount type",
			func(s *ContainerSpec) { s.Mounts[1].Type = "tmpfs" },
			CheckControlPlaneIsolation,
		},
		{
			"zero-value mount type",
			func(s *ContainerSpec) { s.Mounts[1].Type = "" },
			CheckControlPlaneIsolation,
		},
		{
			"host bind mount",
			func(s *ContainerSpec) {
				s.Mounts = append(s.Mounts, Mount{
					Type: MountBind, Source: "/Users/owner/.ssh", Target: "/ssh", ReadOnly: true,
				})
			},
			CheckControlPlaneIsolation,
		},
		{
			"host bind of the container CLI",
			func(s *ContainerSpec) {
				s.Mounts = append(s.Mounts, Mount{
					Type: MountBind, Source: "/usr/local/bin/container", Target: "/usr/local/bin/container",
				})
			},
			CheckControlPlaneIsolation,
		},
		{
			"relative mount target",
			func(s *ContainerSpec) { s.Mounts[1].Target = "credentials" },
			CheckCredentialSeparation,
		},
		{
			"root mount target",
			func(s *ContainerSpec) { s.Mounts[1].Target = "/" },
			CheckCredentialSeparation,
		},
		{
			"uncleaned mount target",
			func(s *ContainerSpec) { s.Mounts[1].Target = "/credentials/../etc" },
			CheckCredentialSeparation,
		},
		{
			"duplicate mount target",
			func(s *ContainerSpec) { s.Mounts[1].Target = s.Mounts[0].Target },
			CheckCredentialSeparation,
		},
		{
			"workspace mount wrong volume",
			func(s *ContainerSpec) { s.Mounts[0].Source = "other-volume" },
			CheckCredentialSeparation,
		},
		{
			"workspace mount read-only",
			func(s *ContainerSpec) { s.Mounts[0].ReadOnly = true },
			CheckCredentialSeparation,
		},
		{
			"credential inside workspace",
			func(s *ContainerSpec) { s.Mounts[1].Target = cfg.WorkspaceTarget + "/creds" },
			CheckCredentialSeparation,
		},
		{
			"credential reuses workspace volume",
			func(s *ContainerSpec) { s.Mounts[1].Source = names.Workspace },
			CheckCredentialSeparation,
		},
		{
			"credential mount read-write",
			func(s *ContainerSpec) { s.Mounts[1].ReadOnly = false },
			CheckCredentialSeparation,
		},
		{
			"instruction mount read-write",
			func(s *ContainerSpec) { s.Mounts[2].ReadOnly = false },
			CheckControlPlaneIsolation,
		},
		{
			"instruction mount inside workspace",
			func(s *ContainerSpec) { s.Mounts[2].Target = cfg.WorkspaceTarget + "/.claude" },
			CheckCredentialSeparation,
		},
		{
			"instruction mount reuses workspace volume",
			func(s *ContainerSpec) { s.Mounts[2].Source = names.Workspace },
			CheckCredentialSeparation,
		},
		{
			"instruction mount missing",
			func(s *ContainerSpec) { s.Mounts = s.Mounts[:2] },
			CheckControlPlaneIsolation,
		},
		{
			"second instruction mount",
			func(s *ContainerSpec) { s.Mounts = append(s.Mounts, s.Mounts[2]) },
			CheckCredentialSeparation,
		},
		{
			"no workspace mount",
			func(s *ContainerSpec) { s.Mounts = s.Mounts[1:] },
			CheckCredentialSeparation,
		},
		{
			"host-inheriting bare env key",
			func(s *ContainerSpec) { s.Env = append(s.Env, "GITHUB_TOKEN") },
			CheckControlPlaneIsolation,
		},
		{
			"empty env key",
			func(s *ContainerSpec) { s.Env = append(s.Env, "=orphan-value") },
			CheckControlPlaneIsolation,
		},
		{
			"comma injected into credential volume name",
			func(s *ContainerSpec) { s.Mounts[1].Source = "cred,readonly=false" },
			CheckCredentialSeparation,
		},
		{
			"comma injected into credential target",
			func(s *ContainerSpec) { s.Mounts[1].Target = "/creds,type=tmpfs" },
			CheckCredentialSeparation,
		},
		{
			"control character in mount target",
			func(s *ContainerSpec) { s.Mounts[1].Target = "/creds\nevil" },
			CheckCredentialSeparation,
		},
		{
			"live-read mount read-write",
			func(s *ContainerSpec) { s.Mounts[liveReadIndex(s)].ReadOnly = false },
			CheckControlPlaneIsolation,
		},
		{
			"live-read volume mounted at another target",
			func(s *ContainerSpec) { s.Mounts[liveReadIndex(s)].Target = "/elsewhere" },
			CheckControlPlaneIsolation,
		},
		{
			"wrong volume at live-read target",
			func(s *ContainerSpec) { s.Mounts[liveReadIndex(s)].Source = "other-volume" },
			CheckControlPlaneIsolation,
		},
		{
			"mount nested under live-read target",
			func(s *ContainerSpec) {
				s.Mounts = append(s.Mounts, Mount{
					Type:     MountVolume,
					Source:   "extra-volume",
					Target:   LiveReadMountTarget + "/x",
					ReadOnly: true,
				})
			},
			CheckControlPlaneIsolation,
		},
		{
			"live-read mount missing",
			func(s *ContainerSpec) {
				i := liveReadIndex(s)
				s.Mounts = slices.Delete(s.Mounts, i, i+1)
			},
			CheckControlPlaneIsolation,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
			tc.mutate(&spec)
			err := validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false, false)
			if !errors.Is(err, ErrConformance) {
				t.Fatalf("validateAgentSpec = %v, want ErrConformance", err)
			}
			var cf *ConformanceFailure
			if !errors.As(err, &cf) {
				t.Fatalf("error %v is not a *ConformanceFailure", err)
			}
			if cf.Check != tc.wantCheck {
				t.Errorf("Check = %q, want %q (reason: %s)", cf.Check, tc.wantCheck, cf.Reason)
			}
		})
	}
}

func TestValidateAgentSpecInstructionPathOverlaps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		config func(*Config)
		mutate func(*ContainerSpec)
	}{
		{
			"workspace is instruction ancestor",
			func(cfg *Config) { cfg.WorkspaceTarget = "/root" },
			func(*ContainerSpec) {},
		},
		{
			"workspace is instruction descendant",
			func(cfg *Config) { cfg.WorkspaceTarget = "/root/.claude/workspace" },
			func(*ContainerSpec) {},
		},
		{
			"credential is instruction ancestor",
			func(*Config) {},
			func(spec *ContainerSpec) { spec.Mounts[1].Target = "/root" },
		},
		{
			"credential is instruction descendant",
			func(*Config) {},
			func(spec *ContainerSpec) { spec.Mounts[1].Target = "/root/.claude/credentials" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			tc.config(&cfg)
			hs := testHandoffSpec()
			names := namesFor(hs.RunID)
			spec := buildAgentSpec(
				cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false,
			)
			tc.mutate(&spec)

			err := validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false, false)
			wantCheckFailure(t, err, CheckCredentialSeparation)
		})
	}
}

func TestValidateAgentSpecLeasedViolations(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	names := namesFor(hs.RunID)
	target := hs.leasedCredentialTarget()

	cases := []struct {
		name   string
		mutate func(*ContainerSpec)
	}{
		{"leased mount missing", func(s *ContainerSpec) {
			s.Mounts = append(s.Mounts[:1], s.Mounts[2:]...)
		}},
		{"second writable mount beside the leased one", func(s *ContainerSpec) {
			s.Mounts = append(s.Mounts, Mount{
				Type: MountVolume, Source: "other-cred", Target: "/other-credentials",
			})
		}},
		{"leased mount inside the workspace", func(s *ContainerSpec) {
			s.Mounts[1].Target = cfg.WorkspaceTarget + "/creds"
		}},
		{"leased mount reuses the workspace volume", func(s *ContainerSpec) {
			s.Mounts[1].Source = names.Workspace
		}},
		{"leased mount flips the admitted read-only bit", func(s *ContainerSpec) {
			s.Mounts[1].ReadOnly = !s.Mounts[1].ReadOnly
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
			tc.mutate(&spec)
			err := validateAgentSpec(cfg, spec, names, target, hs.leasedCredentialWritable(), hs.Agent.LaunchState, false, false, false)
			if !errors.Is(err, ErrConformance) {
				t.Fatalf("validateAgentSpec = %v, want ErrConformance", err)
			}
			var cf *ConformanceFailure
			if !errors.As(err, &cf) {
				t.Fatalf("error %v is not a *ConformanceFailure", err)
			}
			if cf.Check != CheckCredentialSeparation {
				t.Errorf("Check = %q, want %q (reason: %s)", cf.Check, CheckCredentialSeparation, cf.Reason)
			}
		})
	}
}

func TestVerifyCredProof(t *testing.T) {
	t.Parallel()
	const nonce = "00000000000000000000000000000000"
	digest := strings.Repeat("ab", 32)
	valid := "nonce=" + nonce + "\ncred_tree=" + digest + "\n"

	got, err := verifyCredProof([]byte(valid), nonce, CredentialManifestOpaque)
	if err != nil || got != digest {
		t.Fatalf("verifyCredProof(valid) = %q, %v; want digest, nil", got, err)
	}
	if _, err := verifyCredProof(
		[]byte("cred_tree="+digest+"\r\nnonce="+nonce+"\r\n"),
		nonce,
		CredentialManifestOpaque,
	); err != nil {
		t.Fatalf("verifyCredProof(reordered CRLF) = %v, want nil", err)
	}

	cases := []struct {
		name  string
		proof string
	}{
		{"empty", ""},
		{"missing digest", "nonce=" + nonce + "\n"},
		{"missing nonce", "cred_tree=" + digest + "\n"},
		{"wrong nonce", "nonce=ffffffffffffffffffffffffffffffff\ncred_tree=" + digest + "\n"},
		{"repeated nonce", "nonce=" + nonce + "\nnonce=" + nonce + "\ncred_tree=" + digest + "\n"},
		{"repeated digest", valid + "cred_tree=" + digest + "\n"},
		{"unknown key", valid + "extra=1\n"},
		{"not key=value", valid + "garbage\n"},
		{"short digest", "nonce=" + nonce + "\ncred_tree=" + strings.Repeat("ab", 20) + "\n"},
		{"uppercase digest", "nonce=" + nonce + "\ncred_tree=" + strings.ToUpper(digest) + "\n"},
		{"digest with suffix", "nonce=" + nonce + "\ncred_tree=" + digest + "x\n"},
		{"nonce with prefix", "nonce=x" + nonce + "\ncred_tree=" + digest + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := verifyCredProof(
				[]byte(tc.proof),
				nonce,
				CredentialManifestOpaque,
			)
			if !errors.Is(err, ErrConformance) {
				t.Fatalf("verifyCredProof = %v, want ErrConformance", err)
			}
			var cf *ConformanceFailure
			if !errors.As(err, &cf) {
				t.Fatalf("error %v is not a *ConformanceFailure", err)
			}
			if cf.Check != CheckAuthStoreMutationLease {
				t.Errorf("Check = %q, want %q", cf.Check, CheckAuthStoreMutationLease)
			}
			if strings.Contains(cf.Reason, nonce) || strings.Contains(cf.Reason, digest) {
				t.Errorf("failure reason echoes proof content: %s", cf.Reason)
			}
		})
	}

	setupTokenValid := valid + "cred_manifest=setup_token\n"
	if got, err := verifyCredProof(
		[]byte(setupTokenValid),
		nonce,
		CredentialManifestSetupToken,
	); err != nil || got != digest {
		t.Fatalf("verifyCredProof(valid setup token) = %q, %v; want digest, nil", got, err)
	}
	for _, proof := range []string{
		valid,
		valid + "cred_manifest=invalid\n",
		setupTokenValid + "cred_manifest=setup_token\n",
	} {
		if _, err := verifyCredProof(
			[]byte(proof),
			nonce,
			CredentialManifestSetupToken,
		); !errors.Is(err, ErrConformance) {
			t.Errorf("verifyCredProof(setup-token malformed) = %v, want ErrConformance", err)
		}
	}
	if _, err := verifyCredProof(
		[]byte(setupTokenValid),
		nonce,
		CredentialManifestOpaque,
	); !errors.Is(err, ErrConformance) {
		t.Errorf("verifyCredProof(opaque with manifest) = %v, want ErrConformance", err)
	}
}

func TestValidateAgentSpecRedactsMalformedEnv(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	const secret = "secret-fixture-value"
	for _, entry := range []string{
		"github_pat_" + secret,
		"=" + secret,
	} {
		t.Run(redactPath(entry), func(t *testing.T) {
			spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
			spec.Env = append(spec.Env, entry)
			err := validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false, false)
			if !errors.Is(err, ErrConformance) {
				t.Fatalf("validateAgentSpec = %v, want ErrConformance", err)
			}
			if strings.Contains(err.Error(), entry) || strings.Contains(err.Error(), secret) {
				t.Errorf("failure reason leaked malformed environment entry: %v", err)
			}
		})
	}
}

func agentReport(spec ContainerSpec) InspectReport {
	return InspectReport{
		ID:                      spec.Name,
		ImageReference:          spec.Image,
		Command:                 append([]string(nil), spec.Command...),
		WorkingDirectory:        "/",
		State:                   StateStopped,
		AllowlistFieldsObserved: true,
		NetworksObserved:        true,
		Networks:                []string{spec.Network},
		Mounts:                  append([]Mount(nil), spec.Mounts...),
		Env:                     append([]string{fixedContainerPathEnv}, spec.Env...),
		CPUs:                    spec.Size.CPUs,
		MemoryBytes:             int64(spec.Size.MemoryMiB) << 20,
		ResourcesObserved:       true,
	}
}

func TestVerifyAgentAllowlistViolations(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
	if err := verifyAgentAllowlist(agentReport(spec), spec, ""); err != nil {
		t.Fatalf("conforming report: %v, want nil", err)
	}
	agentImageName, agentImageDigest, _ := strings.Cut(spec.Image, "@")

	tagged := agentReport(spec)
	tagged.ImageReference = agentImageName + ":v1@" + agentImageDigest
	if err := verifyAgentAllowlist(tagged, spec, ""); err != nil {
		t.Fatalf("tag-normalized reference: %v, want nil", err)
	}
	permuted := agentReport(spec)
	slices.Reverse(permuted.Env)
	if err := verifyAgentAllowlist(permuted, spec, ""); err != nil {
		t.Fatalf("permuted environment: %v, want nil", err)
	}

	cases := []struct {
		name   string
		mutate func(*InspectReport)
	}{
		{"wrong identity", func(r *InspectReport) { r.ID = "other-agent" }},
		{"required field omitted", func(r *InspectReport) { r.AllowlistFieldsObserved = false }},
		{"running before approval", func(r *InspectReport) { r.State = StateRunning }},
		{"unknown state", func(r *InspectReport) { r.State = "unknown" }},
		{"resources unobserved", func(r *InspectReport) { r.ResourcesObserved = false }},
		{"runtime default cpus", func(r *InspectReport) { r.CPUs = 4; r.MemoryBytes = 1 << 30 }},
		{"different cpus", func(r *InspectReport) { r.CPUs++ }},
		{"different memory", func(r *InspectReport) { r.MemoryBytes += 1 << 20 }},
		{"wrong image name", func(r *InspectReport) {
			r.ImageReference = "example.test/other@" + agentImageDigest
		}},
		{"wrong image digest", func(r *InspectReport) {
			r.ImageReference = agentImageName + "@sha256:" + strings.Repeat("2", 64)
		}},
		{"reference missing digest", func(r *InspectReport) { r.ImageReference = agentImageName }},
		{"workspace working directory", func(r *InspectReport) { r.WorkingDirectory = "/workspace" }},
		{"wrong command", func(r *InspectReport) { r.Command = append(r.Command, "--drift") }},
		{"different environment", func(r *InspectReport) { r.Env = append(r.Env, "HOST_TOKEN=inert") }},
		{"missing environment", func(r *InspectReport) { r.Env = r.Env[1:] }},
		{"duplicate environment key", func(r *InspectReport) { r.Env = append(r.Env, "AGENT_MODE=other") }},
		{"extra host bind", func(r *InspectReport) {
			r.Mounts = append(r.Mounts, Mount{Type: MountBind, Source: "/", Target: "/host"})
		}},
		{"missing credential mount", func(r *InspectReport) { r.Mounts = r.Mounts[:1] }},
		{"credential mount access conflict", func(r *InspectReport) { r.Mounts[1].AccessConflict = true }},
		{"ssh forwarding", func(r *InspectReport) { r.SSH = true }},
		{"published socket", func(r *InspectReport) { r.PublishedSockets = []string{"/tmp/agent.sock"} }},
		{"published port", func(r *InspectReport) { r.PublishedPorts = []string{"8080"} }},
		{"networks omitted", func(r *InspectReport) { r.NetworksObserved = false }},
		{"network missing", func(r *InspectReport) { r.Networks = nil }},
		{"wrong network", func(r *InspectReport) { r.Networks = []string{"default"} }},
		{"extra network", func(r *InspectReport) { r.Networks = append(r.Networks, "default") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := agentReport(spec)
			tc.mutate(&rep)
			if err := verifyAgentAllowlist(rep, spec, ""); !errors.Is(err, ErrConformance) {
				t.Fatalf("verifyAgentAllowlist = %v, want ErrConformance", err)
			}
		})
	}
}

func exporterReport(cfg Config, exporterID, workspaceVolume string) InspectReport {
	return InspectReport{
		ID:                      exporterID,
		ImageReference:          cfg.ExporterImage,
		Command:                 append([]string(nil), cfg.ExporterCommand...),
		WorkingDirectory:        "/",
		State:                   StateStopped,
		AllowlistFieldsObserved: true,
		NetworksObserved:        true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   workspaceVolume,
			Target:   cfg.WorkspaceTarget,
			ReadOnly: true,
		}},
		Env: []string{fixedContainerPathEnv},
	}
}

func seedRoleReport(cfg Config, spec ContainerSpec) InspectReport {
	return InspectReport{
		ID:                      spec.Name,
		ImageReference:          spec.Image,
		Command:                 append([]string(nil), spec.Command...),
		WorkingDirectory:        "/",
		State:                   StateStopped,
		AllowlistFieldsObserved: true,
		NetworksObserved:        true,
		Mounts:                  append([]Mount(nil), spec.Mounts...),
		Env:                     []string{fixedContainerPathEnv},
	}
}

func TestVerifySeedRoleAllowlistViolations(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildSeederSpec(cfg, hs, names, testOwnershipLabel())

	if err := verifySeedRoleAllowlist(seedRoleReport(cfg, spec), spec, names.Workspace, cfg.WorkspaceTarget, CheckWorkspaceSeeding); err != nil {
		t.Fatalf("conforming report: %v, want nil", err)
	}
	imageName, imageDigest, _ := strings.Cut(cfg.ExporterImage, "@")

	cases := []struct {
		name   string
		mutate func(*InspectReport)
	}{
		{"wrong identity", func(r *InspectReport) { r.ID = "other-seeder" }},
		{"required field omitted", func(r *InspectReport) { r.AllowlistFieldsObserved = false }},
		{"wrong image name", func(r *InspectReport) { r.ImageReference = "example.test/other@" + imageDigest }},
		{"wrong image digest", func(r *InspectReport) {
			r.ImageReference = imageName + "@sha256:" + strings.Repeat("1", 64)
		}},
		{"reference missing digest", func(r *InspectReport) { r.ImageReference = imageName }},
		{"wrong command", func(r *InspectReport) { r.Command = []string{"sh", "-c", "cp -a / /workspace/"} }},
		{"no command", func(r *InspectReport) { r.Command = nil }},
		{"wrong working directory", func(r *InspectReport) { r.WorkingDirectory = "/root" }},
		{"already running", func(r *InspectReport) { r.State = StateRunning }},
		{"no mounts", func(r *InspectReport) { r.Mounts = nil }},
		{"extra mount", func(r *InspectReport) {
			r.Mounts = append(r.Mounts, Mount{Type: MountVolume, Source: "provider-cred", Target: "/credentials", ReadOnly: true})
		}},
		{"bind mount", func(r *InspectReport) { r.Mounts[0].Type = MountBind }},
		{"wrong volume", func(r *InspectReport) { r.Mounts[0].Source = "someone-elses-ws" }},
		{"wrong target", func(r *InspectReport) { r.Mounts[0].Target = "/elsewhere" }},
		{"contradictory access", func(r *InspectReport) { r.Mounts[0].AccessConflict = true }},
		{"read-only where read-write was approved", func(r *InspectReport) { r.Mounts[0].ReadOnly = true }},
		{"ssh forwarding", func(r *InspectReport) { r.SSH = true }},
		{"published socket", func(r *InspectReport) { r.PublishedSockets = []string{"/tmp/s"} }},
		{"published port", func(r *InspectReport) { r.PublishedPorts = []string{"8080"} }},
		{"network attachments omitted", func(r *InspectReport) { r.NetworksObserved = false }},
		{"network attached", func(r *InspectReport) { r.NetworkAttachmentCount = 1 }},
		{"extra environment", func(r *InspectReport) { r.Env = append(r.Env, "PROVIDER_TOKEN=fixture") }},
		{"no environment", func(r *InspectReport) { r.Env = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := seedRoleReport(cfg, spec)
			tc.mutate(&rep)
			err := verifySeedRoleAllowlist(rep, spec, names.Workspace, cfg.WorkspaceTarget, CheckWorkspaceSeeding)
			wantCheckFailure(t, err, CheckWorkspaceSeeding)
		})
	}
}

func TestVerifySeedRoleAllowlistRedactsValues(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildSeederSpec(cfg, hs, names, testOwnershipLabel())
	rep := seedRoleReport(cfg, spec)
	const secret = "super-secret-fixture-value"
	rep.Env = append(rep.Env, "PROVIDER_TOKEN="+secret)

	err := verifySeedRoleAllowlist(rep, spec, names.Workspace, cfg.WorkspaceTarget, CheckWorkspaceSeeding)
	if err == nil {
		t.Fatal("extra environment accepted, want a failure")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("failure echoes the observed value: %v", err)
	}
}

func TestVerifyExporterAllowlistViolations(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	const exporter = "freeside-handoff-run-exporter"
	const ws = "freeside-handoff-run-ws"

	if err := verifyExporterAllowlist(cfg, exporterReport(cfg, exporter, ws), exporter, ws); err != nil {
		t.Fatalf("conforming report: %v, want nil", err)
	}
	exporterImageName, exporterImageDigest, _ := strings.Cut(cfg.ExporterImage, "@")

	tagged := exporterReport(cfg, exporter, ws)
	tagged.ImageReference = exporterImageName + ":v1@" + exporterImageDigest
	if err := verifyExporterAllowlist(cfg, tagged, exporter, ws); err != nil {
		t.Fatalf("tag-normalized reference: %v, want nil", err)
	}

	cases := []struct {
		name   string
		mutate func(*InspectReport)
	}{
		{"wrong identity", func(r *InspectReport) { r.ID = "other-exporter" }},
		{"required field omitted", func(r *InspectReport) { r.AllowlistFieldsObserved = false }},
		{"wrong image name", func(r *InspectReport) {
			r.ImageReference = "example.test/other@" + exporterImageDigest
		}},
		{"wrong image digest", func(r *InspectReport) {
			r.ImageReference = exporterImageName + "@sha256:" + strings.Repeat("1", 64)
		}},
		{"reference missing digest", func(r *InspectReport) { r.ImageReference = exporterImageName }},
		{"wrong executable", func(r *InspectReport) { r.Command[0] = "/bin/other" }},
		{"workspace working directory", func(r *InspectReport) { r.WorkingDirectory = "/workspace" }},
		{"extra argument", func(r *InspectReport) { r.Command = append(r.Command, "--other") }},
		{"running before execution", func(r *InspectReport) { r.State = StateRunning }},
		{"unknown state before execution", func(r *InspectReport) { r.State = "" }},
		{"no mounts", func(r *InspectReport) { r.Mounts = nil }},
		{"extra credential mount", func(r *InspectReport) {
			r.Mounts = append(r.Mounts, Mount{Type: MountVolume, Source: "cred", Target: "/credentials", ReadOnly: true})
		}},
		{"host bind instead of volume", func(r *InspectReport) { r.Mounts[0].Type = MountBind }},
		{"unknown mount type", func(r *InspectReport) { r.Mounts[0].Type = "tmpfs" }},
		{"wrong volume", func(r *InspectReport) { r.Mounts[0].Source = "other-volume" }},
		{"wrong target", func(r *InspectReport) { r.Mounts[0].Target = "/data" }},
		{"read-write workspace", func(r *InspectReport) { r.Mounts[0].ReadOnly = false }},
		{"contradictory workspace access", func(r *InspectReport) { r.Mounts[0].AccessConflict = true }},
		{"ssh forwarding", func(r *InspectReport) { r.SSH = true }},
		{"published socket", func(r *InspectReport) { r.PublishedSockets = []string{"/tmp/agent.sock"} }},
		{"published port", func(r *InspectReport) { r.PublishedPorts = []string{"8080"} }},
		{"networks omitted", func(r *InspectReport) { r.NetworksObserved = false }},
		{"network attached", func(r *InspectReport) { r.NetworkAttachmentCount = 1 }},
		{"environment credential", func(r *InspectReport) { r.Env = append(r.Env, "PROVIDER_TOKEN=inert-fixture") }},
		{"workspace in PATH", func(r *InspectReport) { r.Env = []string{"PATH=/workspace:/usr/bin:/bin"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := exporterReport(cfg, exporter, ws)
			tc.mutate(&rep)
			err := verifyExporterAllowlist(cfg, rep, exporter, ws)
			var cf *ConformanceFailure
			if !errors.As(err, &cf) || cf.Check != CheckExporterAllowlist {
				t.Fatalf("verifyExporterAllowlist = %v, want exporter_allowlist failure", err)
			}
		})
	}
}

func TestVerifyExporterAllowlistRedactsValues(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	const exporter = "freeside-handoff-run-exporter"
	const ws = "freeside-handoff-run-ws"
	rep := exporterReport(cfg, exporter, ws)
	rep.Env = append(rep.Env, "PROVIDER_TOKEN=super-secret-fixture-value")
	err := verifyExporterAllowlist(cfg, rep, exporter, ws)
	if err == nil {
		t.Fatal("want failure")
	}
	if strings.Contains(err.Error(), "super-secret-fixture-value") {
		t.Errorf("failure reason leaks the environment value: %v", err)
	}
	if strings.Contains(err.Error(), "PROVIDER_TOKEN") {
		t.Errorf("failure reason leaks the environment key: %v", err)
	}
}

func TestConformanceReasonsRedactUntrustedFields(t *testing.T) {
	t.Parallel()
	const secret = "secret-field-fixture-value"
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	agent := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
	agent.Mounts[1].Target = secret
	if err := validateAgentSpec(
		cfg, agent, names, "", false, hs.Agent.LaunchState, false, false, false,
	); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("agent conformance failure leaked or accepted an untrusted field: %v", err)
	}
	rep := exporterReport(cfg, names.Exporter, names.Workspace)
	rep.Mounts[0].Source = secret
	if err := verifyExporterAllowlist(cfg, rep, names.Exporter, names.Workspace); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("exporter conformance failure leaked or accepted an untrusted field: %v", err)
	}
}

func validProof() []byte {
	return []byte("workspace_mounted=ro\nworkspace_write=blocked\ncredentials=absent\nhost_home=absent\n")
}

func TestVerifyProof(t *testing.T) {
	t.Parallel()
	if err := verifyProof(validProof()); err != nil {
		t.Fatalf("valid proof: %v, want nil", err)
	}
	shuffled := []byte("host_home=absent\r\nworkspace_write=blocked\nworkspace_mounted=ro\n\ncredentials=absent\n")
	if err := verifyProof(shuffled); err != nil {
		t.Fatalf("reordered proof: %v, want nil", err)
	}

	cases := []struct {
		name  string
		proof string
	}{
		{"empty", ""},
		{"missing key", "workspace_mounted=ro\nworkspace_write=blocked\ncredentials=absent\n"},
		{"wrong value", "workspace_mounted=rw\nworkspace_write=blocked\ncredentials=absent\nhost_home=absent\n"},
		{"credential present", "workspace_mounted=ro\nworkspace_write=blocked\ncredentials=present\nhost_home=absent\n"},
		{"write not blocked", "workspace_mounted=ro\nworkspace_write=succeeded\ncredentials=absent\nhost_home=absent\n"},
		{"unknown key", string(validProof()) + "extra=1\n"},
		{"duplicate key", string(validProof()) + "credentials=absent\n"},
		{"not key=value", "workspace_mounted\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyProof([]byte(tc.proof))
			var cf *ConformanceFailure
			if !errors.As(err, &cf) || cf.Check != CheckInExporterVerification {
				t.Fatalf("verifyProof = %v, want in_exporter_verification failure", err)
			}
		})
	}
}

func TestVerifyProofRedactsArchiveContent(t *testing.T) {
	t.Parallel()
	const secret = "secret-proof-fixture-value"
	cases := map[string]string{
		"malformed line": secret + "\n",
		"unknown key":    secret + "=value\n",
		"wrong value":    "credentials=" + secret + "\n",
	}
	for name, proof := range cases {
		t.Run(name, func(t *testing.T) {
			err := verifyProof([]byte(proof))
			if !errors.Is(err, ErrConformance) {
				t.Fatalf("verifyProof = %v, want ErrConformance", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("proof failure leaked archive content: %v", err)
			}
		})
	}
}

func TestValidateAgentSpecNoCredentials(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	hs.Agent.CredentialMounts = nil
	names := namesFor(hs.RunID)
	if err := validateAgentSpec(
		cfg,
		buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false),
		names,
		"",
		false,
		hs.Agent.LaunchState,
		false,
		false,
		false,
	); err != nil {
		t.Errorf("credential-free agent spec: %v, want nil", err)
	}
}

func TestBuildCacheAgentAllowlistEnforcesSeededAndColdTopologies(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)

	seeded := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", true)
	if err := validateAgentSpec(cfg, seeded, names, "", false, hs.Agent.LaunchState, false, false, true); err != nil {
		t.Fatalf("valid seeded spec refused: %v", err)
	}
	if err := verifyAgentAllowlist(agentReport(seeded), seeded, names.BuildCache); err != nil {
		t.Fatalf("valid seeded report refused: %v", err)
	}

	if err := validateAgentSpec(cfg, seeded, names, "", false, hs.Agent.LaunchState, false, false, false); err == nil {
		t.Fatal("cold validateAgentSpec accepted a seeded build-cache mount and env")
	}
	if err := verifyAgentAllowlist(agentReport(seeded), seeded, ""); err == nil {
		t.Fatal("cold verifyAgentAllowlist accepted a seeded build-cache mount and env")
	}

	cold := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", false)
	if err := validateAgentSpec(cfg, cold, names, "", false, hs.Agent.LaunchState, false, false, true); err == nil {
		t.Fatal("seeded validateAgentSpec accepted a cold spec")
	}
	if err := verifyAgentAllowlist(agentReport(cold), cold, names.BuildCache); err == nil {
		t.Fatal("seeded verifyAgentAllowlist accepted a cold report")
	}

	for name, mutate := range map[string]func(*ContainerSpec){
		"read-only cache mount": func(s *ContainerSpec) {
			for i := range s.Mounts {
				if s.Mounts[i].Target == WriterBuildCacheTarget {
					s.Mounts[i].ReadOnly = true
				}
			}
		},
		"wrong cache volume": func(s *ContainerSpec) {
			for i := range s.Mounts {
				if s.Mounts[i].Target == WriterBuildCacheTarget {
					s.Mounts[i].Source = "stale-gocache"
				}
			}
		},
		"host bind at cache target": func(s *ContainerSpec) {
			for i := range s.Mounts {
				if s.Mounts[i].Target == WriterBuildCacheTarget {
					s.Mounts[i].Type = MountBind
				}
			}
		},
		"altered GOCACHE env": func(s *ContainerSpec) {
			for i := range s.Env {
				if strings.HasPrefix(s.Env[i], "GOCACHE=") {
					s.Env[i] = "GOCACHE=/tmp/elsewhere"
				}
			}
		},
		"altered GOLANGCI_LINT_CACHE env": func(s *ContainerSpec) {
			for i := range s.Env {
				if strings.HasPrefix(s.Env[i], "GOLANGCI_LINT_CACHE=") {
					s.Env[i] = "GOLANGCI_LINT_CACHE=/tmp/elsewhere"
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			spec := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345", true)
			mutate(&spec)
			wantCheckFailure(t,
				validateAgentSpec(cfg, spec, names, "", false, hs.Agent.LaunchState, false, false, true),
				CheckControlPlaneIsolation,
			)
			wantCheckFailure(t,
				verifyAgentAllowlist(agentReport(spec), spec, names.BuildCache),
				CheckControlPlaneIsolation,
			)
		})
	}
}

func TestVerifyCredentialObserverAllowlistRefusesWritableOrAlreadyRunObserver(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testLeasedHandoffSpec()
	names := namesFor(hs.RunID)
	spec := buildCredentialObserverSpec(cfg, hs, names.CredObsPre, testOwnershipLabel())
	if err := verifyCredentialObserverAllowlist(seedRoleReport(cfg, spec), spec); err != nil {
		t.Fatalf("conforming report: %v, want nil", err)
	}
	for name, mutate := range map[string]func(*InspectReport){
		"writable mount": func(r *InspectReport) { r.Mounts[0].ReadOnly = false },
		"running":        func(r *InspectReport) { r.State = StateRunning },
	} {
		t.Run(name, func(t *testing.T) {
			rep := seedRoleReport(cfg, spec)
			mutate(&rep)
			wantCheckFailure(t, verifyCredentialObserverAllowlist(rep, spec), CheckAuthStoreMutationLease)
		})
	}
}
