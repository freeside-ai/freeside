package ward

import (
	"bufio"
	"bytes"
	"slices"
	"sort"
	"strings"
)

const fixedContainerPathEnv = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func validateAgentSpec(
	cfg Config,
	spec ContainerSpec,
	names handoffNames,
	leasedCredentialTarget string,
	leasedCredentialWritable bool,
	statePolicy LaunchStatePolicy,
	hasPrompt bool,
	hasInputs bool,
	hasBuildCache bool,
) error {
	workspaceVolume := names.Workspace
	for _, e := range spec.Env {
		if envInherits(e) {
			return failf(CheckControlPlaneIsolation,
				"agent environment contains a host-inheriting entry; every variable must be key=value with a non-empty key")
		}
	}
	if spec.NetworkDisabled || spec.Network == "" || !cliSafe(spec.Network) {
		return failf(CheckControlPlaneIsolation, "agent spec does not declare one enforceable provider network")
	}
	envByKey, ok := environmentByKey(append([]string{fixedContainerPathEnv}, spec.Env...))
	if !ok {
		return failf(CheckControlPlaneIsolation, "agent environment contains a duplicate or malformed key")
	}
	if err := checkWriterBuildCacheEnv(envByKey, hasBuildCache); err != nil {
		return err
	}

	seenTargets := make(map[string]bool, len(spec.Mounts))
	workspaceMounts := 0
	instructionMounts := 0
	liveReadMounts := 0
	leasedMounts := 0
	stateMounts := 0
	promptCount := 0
	inputsCount := 0
	buildCacheCount := 0
	stateVolumes := map[string]bool{
		names.ConfigRoot:     true,
		names.Continuity:     true,
		names.SessionScratch: true,
	}
	for _, m := range spec.Mounts {
		if m.Target == PromptFileTarget || m.Source == names.Prompt {
			if !hasPrompt || m.Target != PromptFileTarget || m.Source != names.Prompt ||
				m.Type != MountVolume || !m.ReadOnly ||
				m.Target == cfg.WorkspaceTarget || strings.HasPrefix(m.Target, cfg.WorkspaceTarget+"/") ||
				strings.HasPrefix(cfg.WorkspaceTarget, m.Target+"/") {
				return failf(CheckControlPlaneIsolation, "prompt mount does not match its protected topology")
			}
			promptCount++
			continue
		}
		if hasPrompt && (strings.HasPrefix(m.Target, PromptFileTarget+"/") || strings.HasPrefix(PromptFileTarget, m.Target+"/")) {
			return failf(CheckControlPlaneIsolation, "mount overlaps the protected prompt")
		}
		if m.Target == InputFilesTarget || m.Source == names.Inputs {
			if !hasInputs || m.Target != InputFilesTarget || m.Source != names.Inputs ||
				m.Type != MountVolume || !m.ReadOnly ||
				m.Target == cfg.WorkspaceTarget || strings.HasPrefix(m.Target, cfg.WorkspaceTarget+"/") ||
				strings.HasPrefix(cfg.WorkspaceTarget, m.Target+"/") {
				return failf(CheckControlPlaneIsolation, "input mount does not match its protected topology")
			}
			inputsCount++
			continue
		}
		if hasInputs && (strings.HasPrefix(m.Target, InputFilesTarget+"/") || strings.HasPrefix(InputFilesTarget, m.Target+"/")) {
			return failf(CheckControlPlaneIsolation, "mount overlaps the protected inputs")
		}
		if m.Target == WriterBuildCacheTarget || m.Source == names.BuildCache {
			if !hasBuildCache || m.Target != WriterBuildCacheTarget || m.Source != names.BuildCache ||
				m.Type != MountVolume || m.ReadOnly ||
				m.Target == cfg.WorkspaceTarget || strings.HasPrefix(m.Target, cfg.WorkspaceTarget+"/") ||
				strings.HasPrefix(cfg.WorkspaceTarget, m.Target+"/") {
				return failf(CheckControlPlaneIsolation, "build-cache mount does not match its protected topology")
			}
			buildCacheCount++
			continue
		}
		if hasBuildCache && (strings.HasPrefix(m.Target, WriterBuildCacheTarget+"/") || strings.HasPrefix(WriterBuildCacheTarget, m.Target+"/")) {
			return failf(CheckControlPlaneIsolation, "mount overlaps the build cache")
		}
		if m.Target == LiveReadMountTarget || m.Source == names.LiveRead {
			if m.Target != LiveReadMountTarget || m.Source != names.LiveRead ||
				m.Type != MountVolume || !m.ReadOnly ||
				!cliSafe(m.Source) || !cliSafe(m.Target) || !cleanAbs(m.Target) ||
				m.Target == cfg.WorkspaceTarget || strings.HasPrefix(m.Target, cfg.WorkspaceTarget+"/") ||
				strings.HasPrefix(cfg.WorkspaceTarget, m.Target+"/") {
				return failf(CheckControlPlaneIsolation, "live-read mount does not match its protected topology")
			}
			liveReadMounts++
			continue
		}
		if strings.HasPrefix(m.Target, LiveReadMountTarget+"/") || strings.HasPrefix(LiveReadMountTarget, m.Target+"/") {
			return failf(CheckControlPlaneIsolation, "mount overlaps the protected live-read directory")
		}
		if !m.Type.valid() {
			return failf(CheckControlPlaneIsolation, "agent spec carries an unknown mount type")
		}
		if m.Type == MountBind {
			return failf(CheckControlPlaneIsolation, "agent spec carries a host bind")
		}
		if !cliSafe(m.Source) {
			return failf(CheckCredentialSeparation, "agent mount source carries a CLI delimiter")
		}
		if !cliSafe(m.Target) {
			return failf(CheckCredentialSeparation, "agent mount target carries a CLI delimiter")
		}
		if !cleanAbs(m.Target) {
			return failf(CheckCredentialSeparation, "agent mount target is not a clean absolute non-root path")
		}
		if seenTargets[m.Target] {
			return failf(CheckCredentialSeparation, "agent spec repeats a mount target")
		}
		seenTargets[m.Target] = true

		if m.Target != claudeInstructionMountTarget &&
			(strings.HasPrefix(m.Target, claudeInstructionMountTarget+"/") ||
				strings.HasPrefix(claudeInstructionMountTarget, m.Target+"/")) {
			return failf(CheckCredentialSeparation,
				"agent mount overlaps the vendor-instruction directory")
		}
		if m.Target == cfg.WorkspaceTarget {
			workspaceMounts++
			if m.Source != workspaceVolume {
				return failf(CheckCredentialSeparation, "workspace target mounts the wrong volume")
			}
			if m.ReadOnly {
				return failf(CheckCredentialSeparation,
					"workspace mount is read-only; the writer needs read-write")
			}
			continue
		}
		if m.Target == claudeInstructionMountTarget {
			instructionMounts++
			if m.Source == workspaceVolume {
				return failf(CheckCredentialSeparation,
					"vendor-instruction mount reuses the workspace volume")
			}
			if !m.ReadOnly {
				return failf(CheckControlPlaneIsolation,
					"vendor-instruction mount is not read-only")
			}
			continue
		}
		if statePolicy == LaunchStateClaudeClean {
			switch m.Target {
			case ClaudeConfigRootTarget:
				stateMounts++
				if m.Source != names.ConfigRoot || !m.ReadOnly {
					return failf(CheckControlPlaneIsolation,
						"Claude config root does not use the expected read-only volume")
				}
				continue
			case ClaudeContinuityTarget:
				stateMounts++
				if m.Source != names.Continuity || m.ReadOnly {
					return failf(CheckControlPlaneIsolation,
						"Claude continuity does not use the expected read-write volume")
				}
				continue
			case ClaudeSessionScratchTarget:
				stateMounts++
				if m.Source != names.SessionScratch || m.ReadOnly {
					return failf(CheckControlPlaneIsolation,
						"Claude session scratch does not use the expected read-write volume")
				}
				continue
			}
			if strings.HasPrefix(m.Target, ClaudeConfigRootTarget+"/") ||
				strings.HasPrefix(ClaudeConfigRootTarget, m.Target+"/") {
				return failf(CheckControlPlaneIsolation,
					"agent mount overlaps the Claude config root outside an allowed state target")
			}
		}

		if strings.HasPrefix(m.Target, cfg.WorkspaceTarget+"/") {
			return failf(CheckCredentialSeparation, "credential mount is inside the workspace")
		}
		if m.Source == workspaceVolume {
			return failf(CheckCredentialSeparation, "credential mount reuses the workspace volume")
		}
		if stateVolumes[m.Source] {
			return failf(CheckCredentialSeparation,
				"credential mount reuses a lifecycle-scoped state volume")
		}
		if leasedCredentialTarget != "" && m.Target == leasedCredentialTarget {
			leasedMounts++
			if m.ReadOnly == leasedCredentialWritable {
				return failf(CheckCredentialSeparation,
					"leased credential mount read-only bit disagrees with the admitted lease")
			}
			continue
		}
		if !m.ReadOnly {
			return failf(CheckCredentialSeparation, "credential mount is not read-only")
		}
	}
	if workspaceMounts != 1 {
		return failf(CheckCredentialSeparation, "agent spec does not carry exactly one workspace mount")
	}
	if (hasPrompt && promptCount != 1) || (!hasPrompt && promptCount != 0) {
		return failf(CheckControlPlaneIsolation, "agent spec does not carry its exact prompt topology")
	}
	if (hasInputs && inputsCount != 1) || (!hasInputs && inputsCount != 0) {
		return failf(CheckControlPlaneIsolation, "agent spec does not carry its exact input topology")
	}
	if (hasBuildCache && buildCacheCount != 1) || (!hasBuildCache && buildCacheCount != 0) {
		return failf(CheckControlPlaneIsolation, "agent spec does not carry its exact build-cache topology")
	}
	if instructionMounts != 1 {
		return failf(CheckControlPlaneIsolation,
			"agent spec does not carry exactly one vendor-instruction mount")
	}
	if liveReadMounts != 1 {
		return failf(CheckControlPlaneIsolation,
			"agent spec does not carry exactly one live-read mount")
	}
	if leasedCredentialTarget != "" && leasedMounts != 1 {
		return failf(CheckCredentialSeparation, "agent spec does not carry the leased credential mount")
	}
	if statePolicy == LaunchStateClaudeClean && stateMounts != 3 {
		return failf(CheckControlPlaneIsolation,
			"agent spec does not carry the complete Claude launch-state topology")
	}
	return nil
}

func checkWriterBuildCacheEnv(envByKey map[string]string, hasBuildCache bool) error {
	for _, want := range writerBuildCacheEnv {
		key, _, _ := strings.Cut(want, "=")
		got, present := envByKey[key]
		if !hasBuildCache {
			if present {
				return failf(CheckControlPlaneIsolation, "cold agent environment carries build-cache variable %s", key)
			}
			continue
		}
		if !present || got != want {
			return failf(CheckControlPlaneIsolation, "seeded agent environment omits or alters %s", key)
		}
	}
	return nil
}

func verifyAgentAllowlist(rep InspectReport, spec ContainerSpec, buildCacheVolume string) error {
	if rep.ID != spec.Name {
		return failf(CheckControlPlaneIsolation, "agent inspection identified the wrong container")
	}
	if !rep.AllowlistFieldsObserved {
		return failf(CheckControlPlaneIsolation, "agent inspection omitted required configuration")
	}
	if rep.State != StateStopped {
		return failf(CheckControlPlaneIsolation, "agent was not observed stopped before execution")
	}
	if !sameImage(spec.Image, rep.ImageReference) {
		return failf(CheckControlPlaneIsolation, "agent inspection reported the wrong image")
	}
	if rep.WorkingDirectory != "/" {
		return failf(CheckControlPlaneIsolation, "agent working directory is not the fixed image root")
	}
	if !slices.Equal(rep.Command, spec.Command) {
		return failf(CheckControlPlaneIsolation, "agent inspection reported the wrong command")
	}
	expectedEnv := append([]string{fixedContainerPathEnv}, spec.Env...)
	if !sameEnvironment(rep.Env, expectedEnv) {
		return failf(CheckControlPlaneIsolation, "agent inspection reported a different environment")
	}
	repEnvByKey, ok := environmentByKey(rep.Env)
	if !ok {
		return failf(CheckControlPlaneIsolation, "agent inspection reported a malformed environment")
	}
	hasBuildCache := buildCacheVolume != ""
	if err := checkWriterBuildCacheEnv(repEnvByKey, hasBuildCache); err != nil {
		return err
	}
	if !sameMounts(rep.Mounts, spec.Mounts) {
		return failf(CheckCredentialSeparation, "agent inspection reported a different mount topology")
	}
	buildCacheMounts := 0
	for _, m := range rep.Mounts {
		if m.Target != WriterBuildCacheTarget && (buildCacheVolume == "" || m.Source != buildCacheVolume) {
			continue
		}
		if !hasBuildCache || m.Target != WriterBuildCacheTarget || m.Source != buildCacheVolume ||
			m.Type != MountVolume || m.ReadOnly || m.AccessConflict {
			return failf(CheckControlPlaneIsolation, "agent inspection reported an unapproved build-cache mount")
		}
		buildCacheMounts++
	}
	if (hasBuildCache && buildCacheMounts != 1) || (!hasBuildCache && buildCacheMounts != 0) {
		return failf(CheckControlPlaneIsolation, "agent inspection does not match its build-cache topology")
	}
	if rep.SSH {
		return failf(CheckControlPlaneIsolation, "agent has SSH forwarding configured")
	}
	if len(rep.PublishedSockets) > 0 || len(rep.PublishedPorts) > 0 {
		return failf(CheckControlPlaneIsolation, "agent has a publication configured")
	}
	if !rep.NetworksObserved || !slices.Equal(rep.Networks, []string{spec.Network}) {
		return failf(CheckControlPlaneIsolation, "agent inspection reported a different network attachment")
	}
	if !realizedSize(rep, spec.Size) {
		return failf(CheckControlPlaneIsolation, "agent inspection reported a different CPU or memory size")
	}
	return nil
}

func realizedSize(rep InspectReport, size ContainerSize) bool {
	return rep.ResourcesObserved &&
		rep.CPUs == size.CPUs &&
		rep.MemoryBytes == int64(size.MemoryMiB)<<20
}

func sameEnvironment(got, want []string) bool {
	gotByKey, gotOK := environmentByKey(got)
	wantByKey, wantOK := environmentByKey(want)
	if !gotOK || !wantOK || len(gotByKey) != len(wantByKey) {
		return false
	}
	for key, value := range wantByKey {
		if gotByKey[key] != value {
			return false
		}
	}
	return true
}

func environmentByKey(entries []string) (map[string]string, bool) {
	result := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return nil, false
		}
		if _, duplicate := result[key]; duplicate {
			return nil, false
		}
		result[key] = entry
	}
	return result, true
}

func sameImage(expected, observed string) bool {
	expName, expDigest, expOK := splitImageRef(expected)
	obsName, obsDigest, obsOK := splitImageRef(observed)
	return expOK && obsOK && expName == obsName && expDigest == obsDigest
}

func sameMounts(got, want []Mount) bool {
	if len(got) != len(want) {
		return false
	}
	counts := make(map[Mount]int, len(want))
	for _, m := range want {
		counts[m]++
	}
	for _, m := range got {
		if counts[m] == 0 {
			return false
		}
		counts[m]--
	}
	return true
}

func verifyExporterAllowlist(cfg Config, rep InspectReport, exporterID, workspaceVolume string) error {
	if rep.ID != exporterID {
		return failf(CheckExporterAllowlist, "exporter inspection identified the wrong container")
	}
	if !rep.AllowlistFieldsObserved {
		return failf(CheckExporterAllowlist, "exporter inspection omitted required configuration")
	}
	if !sameImage(cfg.ExporterImage, rep.ImageReference) {
		return failf(CheckExporterAllowlist, "exporter inspection reported the wrong image")
	}
	if !slices.Equal(rep.Command, cfg.ExporterCommand) {
		return failf(CheckExporterAllowlist, "exporter inspection reported the wrong command")
	}
	if rep.WorkingDirectory != "/" {
		return failf(CheckExporterAllowlist, "exporter working directory is not the fixed image root")
	}
	if rep.State != StateStopped {
		return failf(CheckExporterAllowlist, "exporter was not observed stopped before execution")
	}
	if n := len(rep.Mounts); n != 1 {
		return failf(CheckExporterAllowlist, "exporter does not carry exactly one persistent mount")
	}
	m := rep.Mounts[0]
	switch {
	case m.AccessConflict:
		return failf(CheckExporterAllowlist, "exporter workspace mount reports contradictory ro/rw access")
	case m.Type != MountVolume:
		return failf(CheckExporterAllowlist, "exporter persistent mount is not a volume")
	case m.Source != workspaceVolume:
		return failf(CheckExporterAllowlist, "exporter mounts the wrong volume")
	case m.Target != cfg.WorkspaceTarget:
		return failf(CheckExporterAllowlist, "exporter mounts the workspace at the wrong target")
	case !m.ReadOnly:
		return failf(CheckExporterAllowlist, "exporter workspace mount is not read-only")
	}
	if rep.SSH {
		return failf(CheckExporterAllowlist, "exporter has SSH forwarding configured")
	}
	if n := len(rep.PublishedSockets); n > 0 {
		return failf(CheckExporterAllowlist, "exporter publishes %d sockets, want 0", n)
	}
	if n := len(rep.PublishedPorts); n > 0 {
		return failf(CheckExporterAllowlist, "exporter publishes %d ports, want 0", n)
	}
	if !rep.NetworksObserved {
		return failf(CheckExporterAllowlist, "exporter inspection omitted network attachments")
	}
	if rep.NetworkAttachmentCount != 0 {
		return failf(CheckExporterAllowlist, "exporter has %d network attachments, want 0", rep.NetworkAttachmentCount)
	}
	if !sameEnvironment(rep.Env, []string{fixedContainerPathEnv}) {
		return failf(CheckExporterAllowlist, "exporter environment does not match the fixed PATH allowlist")
	}
	return nil
}

func verifySeedRoleAllowlist(
	rep InspectReport,
	spec ContainerSpec,
	volume, target string,
	c Check,
) error {
	if len(spec.Mounts) != 1 {
		return failf(c, "seeding container spec does not carry exactly one mount")
	}
	if rep.ID != spec.Name {
		return failf(c, "seeding container inspection identified the wrong container")
	}
	if !rep.AllowlistFieldsObserved {
		return failf(c, "seeding container inspection omitted required configuration")
	}
	if !sameImage(spec.Image, rep.ImageReference) {
		return failf(c, "seeding container inspection reported the wrong image")
	}
	if !slices.Equal(rep.Command, spec.Command) {
		return failf(c, "seeding container inspection reported the wrong command")
	}
	if rep.WorkingDirectory != "/" {
		return failf(c, "seeding container working directory is not the fixed image root")
	}
	if rep.State != StateStopped {
		return failf(c, "seeding container was not observed stopped before execution")
	}
	if n := len(rep.Mounts); n != 1 {
		return failf(c, "seeding container does not carry exactly one persistent mount")
	}
	m := rep.Mounts[0]
	switch {
	case m.AccessConflict:
		return failf(c, "seeding container workspace mount reports contradictory ro/rw access")
	case m.Type != MountVolume:
		return failf(c, "seeding container persistent mount is not a volume")
	case m.Source != volume:
		return failf(c, "seeding container mounts the wrong volume")
	case m.Target != target:
		return failf(c, "seeding container mounts the volume at the wrong target")
	case m.ReadOnly != spec.Mounts[0].ReadOnly:
		return failf(c, "seeding container workspace mount access does not match its approved access")
	}
	if rep.SSH {
		return failf(c, "seeding container has SSH forwarding configured")
	}
	if n := len(rep.PublishedSockets); n > 0 {
		return failf(c, "seeding container publishes %d sockets, want 0", n)
	}
	if n := len(rep.PublishedPorts); n > 0 {
		return failf(c, "seeding container publishes %d ports, want 0", n)
	}
	if !rep.NetworksObserved {
		return failf(c, "seeding container inspection omitted network attachments")
	}
	if rep.NetworkAttachmentCount != 0 {
		return failf(c, "seeding container has %d network attachments, want 0", rep.NetworkAttachmentCount)
	}
	if !sameEnvironment(rep.Env, []string{fixedContainerPathEnv}) {
		return failf(c, "seeding container environment does not match the fixed PATH allowlist")
	}
	return nil
}

func verifyCredentialObserverAllowlist(rep InspectReport, spec ContainerSpec) error {
	if len(spec.Mounts) != 1 {
		return failf(CheckAuthStoreMutationLease, "credential observer spec does not carry exactly one mount")
	}
	if rep.ID != spec.Name {
		return failf(CheckAuthStoreMutationLease, "credential observer inspection identified the wrong container")
	}
	if !rep.AllowlistFieldsObserved {
		return failf(CheckAuthStoreMutationLease, "credential observer inspection omitted required configuration")
	}
	if !sameImage(spec.Image, rep.ImageReference) {
		return failf(CheckAuthStoreMutationLease, "credential observer inspection reported the wrong image")
	}
	if !slices.Equal(rep.Command, spec.Command) {
		return failf(CheckAuthStoreMutationLease, "credential observer inspection reported the wrong command")
	}
	if rep.WorkingDirectory != "/" {
		return failf(CheckAuthStoreMutationLease, "credential observer working directory is not the fixed image root")
	}
	if rep.State != StateStopped {
		return failf(CheckAuthStoreMutationLease, "credential observer was not observed stopped before execution")
	}
	if n := len(rep.Mounts); n != 1 {
		return failf(CheckAuthStoreMutationLease, "credential observer does not carry exactly one persistent mount")
	}
	m := rep.Mounts[0]
	switch {
	case m.AccessConflict:
		return failf(CheckAuthStoreMutationLease, "credential observer mount reports contradictory ro/rw access")
	case m.Type != MountVolume:
		return failf(CheckAuthStoreMutationLease, "credential observer persistent mount is not a volume")
	case m.Source != spec.Mounts[0].Source:
		return failf(CheckAuthStoreMutationLease, "credential observer mounts the wrong volume")
	case m.Target != spec.Mounts[0].Target:
		return failf(CheckAuthStoreMutationLease, "credential observer mounts the volume at the wrong target")
	case !m.ReadOnly:
		return failf(CheckAuthStoreMutationLease, "credential observer mount is not read-only")
	}
	if rep.SSH {
		return failf(CheckAuthStoreMutationLease, "credential observer has SSH forwarding configured")
	}
	if n := len(rep.PublishedSockets); n > 0 {
		return failf(CheckAuthStoreMutationLease, "credential observer publishes %d sockets, want 0", n)
	}
	if n := len(rep.PublishedPorts); n > 0 {
		return failf(CheckAuthStoreMutationLease, "credential observer publishes %d ports, want 0", n)
	}
	if !rep.NetworksObserved {
		return failf(CheckAuthStoreMutationLease, "credential observer inspection omitted network attachments")
	}
	if rep.NetworkAttachmentCount != 0 {
		return failf(CheckAuthStoreMutationLease, "credential observer has %d network attachments, want 0", rep.NetworkAttachmentCount)
	}
	if !sameEnvironment(rep.Env, []string{fixedContainerPathEnv}) {
		return failf(CheckAuthStoreMutationLease, "credential observer environment does not match the fixed PATH allowlist")
	}
	return nil
}

type credProof struct {
	tree          string
	tokenDigest   string
	tokenLengthOK bool
}

func verifyCredProof(
	data []byte,
	nonce string,
	manifest CredentialManifestPolicy,
) (string, error) {
	proof, err := parseCredProof(data, nonce, manifest, false)
	return proof.tree, err
}

func parseCredProof(
	data []byte,
	nonce string,
	manifest CredentialManifestPolicy,
	integrity bool,
) (credProof, error) {
	fail := func(format string, args ...any) (credProof, error) {
		return credProof{}, failf(CheckAuthStoreMutationLease, format, args...)
	}
	seen := map[string]bool{}
	var (
		proof        credProof
		lengthAbsent bool
	)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fail("credential proof carries a line that is not key=value")
		}
		if seen[key] {
			return fail("credential proof repeats a required key")
		}
		seen[key] = true
		integrityKey := key == credProofTokenDigestKey || key == credProofTokenLengthKey
		if integrityKey && !integrity {
			return fail("credential proof carries an unknown key")
		}
		switch key {
		case credProofNonceKey:
			if value != nonce {
				return fail("credential proof reports an unexpected value for a required key")
			}
		case credProofTreeKey:
			if !sha256HexPattern.MatchString(value) {
				return fail("credential proof reports a value that is not a tree digest")
			}
			proof.tree = value
		case credProofManifestKey:
			if manifest != CredentialManifestSetupToken || value != "setup_token" {
				return fail("credential proof reports an unexpected value for a required key")
			}
		case credProofTokenDigestKey:
			switch {
			case value == credProofTokenAbsent:
			case sha256HexPattern.MatchString(value):
				proof.tokenDigest = value
			default:
				return fail("credential proof reports a value that is not a token digest")
			}
		case credProofTokenLengthKey:
			switch value {
			case credProofTokenLengthOK:
				proof.tokenLengthOK = true
			case credProofTokenLengthShort:
			case credProofTokenAbsent:
				lengthAbsent = true
			default:
				return fail("credential proof reports an unexpected value for a required key")
			}
		default:
			return fail("credential proof carries an unknown key")
		}
	}
	if err := sc.Err(); err != nil {
		return fail("credential proof unreadable")
	}
	required := []string{credProofNonceKey, credProofTreeKey}
	if manifest == CredentialManifestSetupToken {
		required = append(required, credProofManifestKey)
	}
	if integrity {
		required = append(required, credProofTokenDigestKey, credProofTokenLengthKey)
	}
	for _, key := range required {
		if !seen[key] {
			return fail("credential proof omits a required key")
		}
	}
	if integrity && (proof.tokenDigest == "") != lengthAbsent {
		return fail("credential proof reports contradictory token facts")
	}
	return proof, nil
}

func verifyBaseProof(data []byte, nonce, treeDigest string, extra map[string]string) (string, error) {
	fixed := map[string]string{
		baseProofNonceKey:        nonce,
		baseProofGitDirKey:       "present",
		baseProofDetachedKey:     "yes",
		baseProofWorktreeKey:     "clean",
		baseProofReplacementsKey: "absent",
		baseProofIrregularKey:    "absent",
		baseProofTreeKey:         treeDigest,
	}
	for key, value := range extra {
		if _, exists := fixed[key]; exists || key == baseProofSHAKey {
			return "", failf(CheckObservedBaseIdentity, "base proof extra expectation collides with a base key")
		}
		fixed[key] = value
	}
	seen := map[string]bool{}
	var observed string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return "", failf(CheckObservedBaseIdentity, "base proof carries a line that is not key=value")
		}
		if seen[key] {
			return "", failf(CheckObservedBaseIdentity, "base proof repeats a required key")
		}
		seen[key] = true
		if key == baseProofSHAKey {
			if !commitSHAPattern.MatchString(value) {
				return "", failf(CheckObservedBaseIdentity, "base proof reports a value that is not a full lowercase commit SHA")
			}
			observed = value
			continue
		}
		want, known := fixed[key]
		if !known {
			return "", failf(CheckObservedBaseIdentity, "base proof carries an unknown key")
		}
		if value != want {
			return "", failf(CheckObservedBaseIdentity, "base proof reports an unexpected value for a required key")
		}
	}
	if err := sc.Err(); err != nil {
		return "", failf(CheckObservedBaseIdentity, "base proof unreadable")
	}
	required := []string{
		baseProofNonceKey, baseProofGitDirKey, baseProofDetachedKey,
		baseProofSHAKey, baseProofWorktreeKey, baseProofReplacementsKey,
		baseProofIrregularKey, baseProofTreeKey,
	}
	for key := range extra {
		required = append(required, key)
	}
	for _, key := range required {
		if !seen[key] {
			return "", failf(CheckObservedBaseIdentity, "base proof omits a required key")
		}
	}
	return observed, nil
}

var requiredProof = map[string]string{
	"workspace_mounted": "ro",
	"workspace_write":   "blocked",
	"credentials":       "absent",
	"host_home":         "absent",
}

func verifyProof(data []byte) error {
	seen := make(map[string]bool, len(requiredProof))
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return failf(CheckInExporterVerification, "proof carries a line that is not key=value")
		}
		want, known := requiredProof[key]
		if !known {
			return failf(CheckInExporterVerification, "proof carries an unknown key")
		}
		if seen[key] {
			return failf(CheckInExporterVerification, "proof repeats a required key")
		}
		seen[key] = true
		if value != want {
			return failf(CheckInExporterVerification, "proof reports an unexpected value for a required key")
		}
	}
	if err := sc.Err(); err != nil {
		return failf(CheckInExporterVerification, "proof unreadable")
	}
	keys := make([]string, 0, len(requiredProof))
	for key := range requiredProof {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !seen[key] {
			return failf(CheckInExporterVerification, "proof is missing a required key")
		}
	}
	return nil
}
