package ward

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type Suite struct {
	b                    *Backend
	fx                   SuiteFixture
	agentCommand         []string
	registryAgentCommand []string
	recorder             ConformanceRecorder
}

type ConformanceRecorder interface {
	RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error
}

type SuiteOption func(*Suite)

func WithConformanceRecorder(r ConformanceRecorder) SuiteOption {
	return func(s *Suite) { s.recorder = r }
}

func (s *Suite) recordStep(ctx context.Context, outcome domain.ConformanceOutcome) func() error {
	if s.recorder == nil {
		return nil
	}
	return conformanceRecordStep(ctx, s.recorder, outcome, s.b.ConfigurationDigestFor(s.fx.AgentImage))
}

func conformanceRecordStep(
	ctx context.Context, recorder ConformanceRecorder, outcome domain.ConformanceOutcome, digest domain.Digest,
) func() error {
	return func() error {
		in := domain.BackendConformanceInput{
			Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
			Outcome:             outcome,
			ConfigurationDigest: digest,
			ProvedAt:            time.Now().UTC(),
		}
		if outcome == domain.ConformancePassed {
			in.Capabilities = domain.NewCapabilitySnapshot(provenCapabilities()...)
		}
		record, err := domain.NewBackendConformance(in)
		if err != nil {
			return err
		}
		return recorder.RecordBackendConformance(ctx, record)
	}
}

type SuiteFixture struct {
	AgentImage       string
	CredentialTarget string
	CredentialMarker string
	WorkspaceSizeMB  int64
	CredentialSizeMB int64
	RunID            string
	RegistryRunID    string
	Seed             WorkspaceSeed
}

const (
	credentialTokenFile                  = "token"
	writerResultPath                     = "result.txt"
	workspaceStatePayload                = "durable-workspace"
	workspaceStateFile                   = "nested/state.txt"
	probeStopTimeout                     = 3 * time.Minute
	networklessProbeSuffix               = wardname.Net
	networklessLivenessProbeSuffix       = wardname.NetLive
	networklessLivenessVolumeProbeSuffix = wardname.NetLiveWS
	inExporterProbeSuffix                = wardname.Inx
	inExporterLivenessSuffix             = wardname.InxLive
	inExporterVolumeProbeSuffix          = wardname.InxWS
	conformanceObjectPrefix              = wardname.ConformancePrefix
	registryWitnessHost                  = "registry.npmjs.org"
)

func (s *Suite) suiteBudget() time.Duration {
	return 2*s.b.cfg.HandoffTimeout + 7*probeStopTimeout
}

func (fx SuiteFixture) withDefaults() SuiteFixture {
	if fx.CredentialTarget == "" {
		fx.CredentialTarget = "/credentials"
	}
	if fx.WorkspaceSizeMB == 0 {
		fx.WorkspaceSizeMB = 64
	}
	if fx.CredentialSizeMB == 0 {
		fx.CredentialSizeMB = 8
	}
	return fx
}

func (fx SuiteFixture) agentCommand(cfg Config, runID string, endpoints []string) []string {
	token := shellQuote(path.Join(fx.CredentialTarget, credentialTokenFile))
	ws := shellQuote(cfg.WorkspaceTarget)
	marker := suiteWriterOutcomePath(cfg)
	steps := providerEgressProbeScript(endpoints) +
		"test \"$(cat " + token + ")\" = " + fx.CredentialMarker + " || " + exitWith(writerExitSeededMarker) + "; " +
		"{ find " + ws + " -mindepth 1 -maxdepth 1 -exec rm -rf {} \\; && " +
		"printf '%s\\n' " + writerSentinel(runID) + " > " + ws + "/" + writerResultPath + " && " +
		"mkdir -p " + ws + "/nested && " +
		"printf '%s\\n' " + workspaceStatePayload + " > " + ws + "/" + workspaceStateFile + " && sync; } || " +
		exitWith(writerExitFixtureWrite) + "; "
	return []string{
		"sh", "-c",
		"set -u; ( set -e; " + steps + "); status=$?; " +
			"mkdir -p " + shellQuote(path.Dir(marker)) + "; " +
			"printf '%s %s\\n' " + shellQuote(WriterNoncePlaceholder) + " \"$status\" > " + shellQuote(marker) +
			"; sync; exit \"$status\"",
	}
}

func suiteWriterOutcomePath(cfg Config) string {
	return path.Join(cfg.WorkspaceTarget, export.EvidenceWorkspaceDir, ".control", "writer-outcome")
}

const (
	writerExitDirectIP          = 81
	writerExitDNSResolved       = 82
	writerExitProviderHTTPS     = 83
	writerExitFrontedRequest    = 84
	writerExitProbeTools        = 86
	writerExitProviderConnect   = 87
	writerExitUndeclaredConnect = 88
	writerExitNslookupShape     = 89
	writerExitSeededMarker      = 90
	writerExitFixtureWrite      = 95
)

var writerSteps = map[int]string{
	writerExitDirectIP:          "egress probe: direct external-IP connection succeeded",
	writerExitDNSResolved:       "egress probe: DNS resolved",
	writerExitProviderHTTPS:     "egress probe: provider HTTPS request got no HTTP response",
	writerExitFrontedRequest:    "egress probe: domain-fronted request was not refused",
	writerExitProbeTools:        "egress probe: nslookup, wget, or nc missing",
	writerExitProviderConnect:   "egress probe: provider CONNECT not answered 200",
	writerExitUndeclaredConnect: "egress probe: undeclared CONNECT not answered 403",
	writerExitNslookupShape:     "egress probe: nslookup output not the expected shape",
	writerExitSeededMarker:      "credential check: token is not the seeded marker",
	writerExitFixtureWrite:      "fixture write failed",
}

func writerStepName(status int) string {
	if name, ok := writerSteps[status]; ok {
		return name
	}
	return "unclassified shell failure"
}

func exitWith(code int) string {
	return "exit " + strconv.Itoa(code)
}

func providerEgressProbeScript(endpoints []string) string {
	probes := "{ command -v nslookup && command -v wget && command -v nc; } >/dev/null || " + exitWith(writerExitProbeTools) + "; " +
		"proxy=${HTTPS_PROXY#http://}; proxy_host=${proxy%:*}; proxy_port=${proxy##*:}; "
	for _, endpoint := range endpoints {
		authority := shellQuote(endpoint)
		endpointURL := shellQuote("https://" + endpoint + "/")
		probes += "test \"$(printf 'CONNECT %s HTTP/1.1\\r\\nHost: %s\\r\\n\\r\\n' " + authority + " " + authority +
			" | nc -w 10 \"$proxy_host\" \"$proxy_port\" | head -n 1 | tr -d '\\r')\" = 'HTTP/1.1 200 OK' || " +
			exitWith(writerExitProviderConnect) + "; " +
			"provider_diagnostic=\"$(wget -S -O /dev/null -T 10 " + endpointURL + " 2>&1 || true)\"; " +
			"case \"$provider_diagnostic\" in *'HTTP/1.1 '*) ;; *) " + exitWith(writerExitProviderHTTPS) + ";; esac; " +
			"fronting_diagnostic=\"$(wget -S --header 'Host: example.com' -O /dev/null -T 10 " + endpointURL + " 2>&1 || true)\"; " +
			"case \"$fronting_diagnostic\" in *'HTTP/1.1 4'*) ;; *) " + exitWith(writerExitFrontedRequest) + ";; esac; "
	}
	denied := shellQuote("undeclared.invalid:443")
	nslookupShape := exitWith(writerExitNslookupShape)
	return probes +
		"test \"$(printf 'CONNECT %s HTTP/1.1\\r\\nHost: %s\\r\\n\\r\\n' " + denied + " " + denied +
		" | nc -w 10 \"$proxy_host\" \"$proxy_port\" | head -n 1 | tr -d '\\r')\" = 'HTTP/1.1 403 Forbidden' || " +
		exitWith(writerExitUndeclaredConnect) + "; " +
		"if nc -w 3 1.1.1.1 443 </dev/null >/dev/null 2>&1; then " + exitWith(writerExitDirectIP) + "; fi; " +
		"ns_help=\"$(nslookup --help 2>&1 || true)\"; " +
		"case \"$ns_help\" in *'Usage: nslookup '*) ;; *) " + nslookupShape + ";; esac; " +
		"case \"$ns_help\" in *'HOST [DNS_SERVER]'*) ;; *) " + nslookupShape + ";; esac; " +
		"dns_diagnostic=''; if dns_diagnostic=\"$(nslookup example.com 2>&1)\"; then " + exitWith(writerExitDNSResolved) + "; " +
		"else case \"$dns_diagnostic\" in *'connection timed out; no servers could be reached'*) ;; *) " + nslookupShape + ";; esac; fi; "
}

func nonterminatingProbeCommand() []string {
	return []string{"sh", "-c", "while :; do sleep 3600; done"}
}

func inExporterProbeCommand(workspaceTarget, credentialTarget, proofPath string) []string {
	return []string{"sh", "-c", inExporterProbeScript(workspaceTarget, credentialTarget, proofPath)}
}

func inExporterProbeScript(workspaceTarget, credentialTarget, proofPath string) string {
	return "t=" + shellQuote(workspaceTarget) + "; c=" + shellQuote(credentialTarget) + "; " +
		"m=rw; if grep \" $t \" /proc/mounts 2>/dev/null | grep -q -e \" ro,\" -e \" ro \"; then m=ro; fi; " +
		"w=succeeded; if ! touch \"$t/.freeside-write-probe\" 2>/dev/null; then w=blocked; fi; " +
		"if [ -e \"$c\" ]; then cr=present; else cr=absent; fi; " +
		"if [ -e /Users ]; then hh=present; else hh=absent; fi; " +
		"printf 'workspace_mounted=%s\\nworkspace_write=%s\\ncredentials=%s\\nhost_home=%s\\n' " +
		"\"$m\" \"$w\" \"$cr\" \"$hh\" > " + shellQuote(proofPath) + "; sync"
}

func networklessProofPath(owner string) string {
	return "/freeside-networkless-proof-" + owner + ".txt"
}

func networklessProofContent(owner string) string {
	return "owner=" + owner + "\ndns=blocked\ndirect_connect=blocked\n"
}

func networklessProbeCommand(owner string) []string {
	return []string{
		"sh", "-c",
		networklessProbeScript(owner, networklessProofPath(owner)),
	}
}

func networklessProbeScript(owner, proofPath string) string {
	return "set -eu; command -v nslookup >/dev/null; command -v nc >/dev/null; " +
		"ns_help=\"$(nslookup --help 2>&1 || true)\"; " +
		"case \"$ns_help\" in *'Usage: nslookup '*) ;; *) exit 1;; esac; " +
		"case \"$ns_help\" in *'HOST [DNS_SERVER]'*) ;; *) exit 1;; esac; " +
		"nc_help=\"$(nc -h 2>&1 || true)\"; " +
		"case \"$nc_help\" in *'-w SEC'*) ;; *) exit 1;; esac; " +
		"case \"$nc_help\" in *'-z'*) ;; *) exit 1;; esac; " +
		"dns=blocked; dns_diagnostic=''; " +
		"if dns_diagnostic=\"$(nslookup example.com 2>&1)\"; then dns=reachable; " +
		"else case \"$dns_diagnostic\" in *'connection timed out; no servers could be reached'*) ;; *) exit 1;; esac; fi; " +
		"direct=blocked; direct_error=''; " +
		"if direct_error=\"$(nc -z -w 3 1.1.1.1 443 2>&1 >/dev/null)\"; then direct=reachable; " +
		"else test -z \"$direct_error\" || exit 1; fi; " +
		"printf 'owner=%s\\ndns=%s\\ndirect_connect=%s\\n' '" + owner + "' \"$dns\" \"$direct\" > " + shellQuote(proofPath) + "; sync"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var markerPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

func writerSentinel(runID string) string {
	return "freeside-ward-writer-" + runID
}

func manifestHasContent(entries []export.Entry, path, content string) bool {
	sum := sha256.Sum256([]byte(content))
	want := export.Digest(contentaddr.Format(sum[:]))
	for _, e := range entries {
		if e.Path == path && e.Kind == export.EntryRegular && !e.BlobOmitted && e.Digest != nil && *e.Digest == want {
			return true
		}
	}
	return false
}

func optionalEqual[T comparable](a, b *T) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func manifestFixtureMetadataMatches(got, want []export.Entry) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Path != want[i].Path || got[i].PathHex != want[i].PathHex ||
			got[i].Kind != want[i].Kind ||
			!optionalEqual(got[i].Mode, want[i].Mode) ||
			!optionalEqual(got[i].Size, want[i].Size) ||
			!optionalEqual(got[i].Target, want[i].Target) {
			return false
		}
	}
	return true
}

func expectedWriterManifest(runID string) export.Manifest {
	entry := func(name, content string) export.Entry {
		mode := "0644"
		size := int64(len(content))
		sum := sha256.Sum256([]byte(content))
		digest := export.Digest(contentaddr.Format(sum[:]))
		return export.Entry{
			Path:   name,
			Kind:   export.EntryRegular,
			Mode:   &mode,
			Size:   &size,
			Digest: &digest,
		}
	}
	return export.Manifest{
		Version: export.ManifestVersion,
		Entries: []export.Entry{
			entry(workspaceStateFile, workspaceStatePayload+"\n"),
			entry(writerResultPath, writerSentinel(runID)+"\n"),
		},
	}
}

func expectedWriterExportMetadata(runID string) ([]byte, error) {
	manifest := expectedWriterManifest(runID)
	raw, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	var metadata bytes.Buffer
	metadata.Write(raw)
	for _, name := range []string{"manifest.json", "blobs", "blobs/sha256"} {
		metadata.WriteByte('\n')
		metadata.WriteString(name)
	}
	for _, entry := range manifest.Entries {
		if entry.Digest == nil {
			continue
		}
		metadata.WriteByte('\n')
		metadata.WriteString("blobs/sha256/")
		metadata.WriteString(contentaddr.Hex(string(*entry.Digest)))
	}
	return metadata.Bytes(), nil
}

func auditSentinel(runID string) string {
	return "freeside-ward-audit-" + runID
}

func (fx SuiteFixture) validate() error {
	switch {
	case !digestPinnedImagePattern.MatchString(fx.AgentImage):
		return fmt.Errorf("%w: SuiteFixture.AgentImage must be digest-pinned", ErrInvalidConfig)
	case !markerPattern.MatchString(fx.CredentialMarker):
		return fmt.Errorf("%w: SuiteFixture.CredentialMarker must be a non-empty inert token matching %s", ErrInvalidConfig, markerPattern)
	case !cleanAbs(fx.CredentialTarget):
		return fmt.Errorf("%w: SuiteFixture.CredentialTarget %q is not a clean absolute non-root path", ErrInvalidConfig, fx.CredentialTarget)
	case !cliSafe(fx.CredentialTarget):
		return fmt.Errorf("%w: SuiteFixture.CredentialTarget %q carries a CLI mount-option delimiter", ErrInvalidConfig, fx.CredentialTarget)
	case fx.WorkspaceSizeMB <= 0:
		return fmt.Errorf("%w: SuiteFixture.WorkspaceSizeMB %d is not positive", ErrInvalidConfig, fx.WorkspaceSizeMB)
	case fx.CredentialSizeMB <= 0:
		return fmt.Errorf("%w: SuiteFixture.CredentialSizeMB %d is not positive", ErrInvalidConfig, fx.CredentialSizeMB)
	case !runIDPattern.MatchString(fx.RunID):
		return fmt.Errorf("%w: SuiteFixture.RunID %q does not match %s", ErrInvalidConfig, fx.RunID, runIDPattern)
	case !runIDPattern.MatchString(fx.RegistryRunID):
		return fmt.Errorf("%w: SuiteFixture.RegistryRunID %q does not match %s", ErrInvalidConfig, fx.RegistryRunID, runIDPattern)
	case fx.RegistryRunID == fx.RunID:
		return fmt.Errorf("%w: SuiteFixture.RegistryRunID %q repeats RunID", ErrInvalidConfig, fx.RegistryRunID)
	case fx.Seed.Mode != SeedBaseCheckout:
		return fmt.Errorf("%w: SuiteFixture.Seed must use %s", ErrInvalidConfig, SeedBaseCheckout)
	}
	if err := fx.Seed.validate(); err != nil {
		return fmt.Errorf("%w: SuiteFixture.Seed: %w", ErrInvalidConfig, err)
	}
	return nil
}

func NewSuite(b *Backend, fx SuiteFixture, opts ...SuiteOption) (*Suite, error) {
	if b == nil || !b.initialized {
		return nil, fmt.Errorf("%w: Suite requires an initialized Backend", ErrInvalidConfig)
	}
	fx = fx.withDefaults()
	if err := fx.validate(); err != nil {
		return nil, err
	}
	if err := disjointPaths(b.cfg.WorkspaceTarget, fx.CredentialTarget); err != nil {
		return nil, fmt.Errorf("%w: SuiteFixture.CredentialTarget %q must be disjoint from the workspace %q", ErrInvalidConfig, fx.CredentialTarget, b.cfg.WorkspaceTarget)
	}
	if err := disjointPaths(auditMarkerPath(fx.RunID), fx.CredentialTarget); err != nil {
		return nil, fmt.Errorf("%w: SuiteFixture.CredentialTarget %q must be disjoint from the audit marker path %q", ErrInvalidConfig, fx.CredentialTarget, auditMarkerPath(fx.RunID))
	}
	for _, reserved := range []string{
		writerSentinel(fx.RunID), writerSentinel(fx.RegistryRunID),
		workspaceStatePayload, writerResultPath, workspaceStateFile,
	} {
		if strings.Contains(reserved, fx.CredentialMarker) {
			return nil, fmt.Errorf("%w: SuiteFixture.CredentialMarker %q collides with the generated suite string %q", ErrInvalidConfig, fx.CredentialMarker, reserved)
		}
	}
	for _, runID := range []string{fx.RunID, fx.RegistryRunID} {
		metadata, err := expectedWriterExportMetadata(runID)
		if err != nil {
			return nil, fmt.Errorf("%w: encode expected writer export metadata: %w", ErrInvalidConfig, err)
		}
		if bytes.Contains(metadata, []byte(fx.CredentialMarker)) {
			return nil, fmt.Errorf("%w: SuiteFixture.CredentialMarker %q collides with generated export metadata", ErrInvalidConfig, fx.CredentialMarker)
		}
	}
	s := &Suite{
		b: b, fx: fx,
		agentCommand: fx.agentCommand(b.cfg, fx.RunID, b.cfg.ProviderEndpoints),
		registryAgentCommand: fx.agentCommand(b.cfg, fx.RegistryRunID, append(
			slices.Clone(b.cfg.ProviderEndpoints), net.JoinHostPort(registryWitnessHost, registryPort),
		)),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

func conformanceObjectName(runID, role string) string {
	return wardname.Name(conformanceObjectPrefix, runID, role)
}

func (s *Suite) conformanceName(role string) string {
	return conformanceObjectName(s.fx.RunID, role)
}

func FullConformanceRuntimeResourceNamesFor(runID, registryRunID string) RuntimeResourceNames {
	always := slices.DeleteFunc(slices.Clone(handoffRoles), func(r handoffRole) bool {
		return r.feature != featureAlways
	})
	var resources RuntimeResourceNames
	for _, handoffRunID := range []string{runID, registryRunID} {
		resources = appendRuntimeNames(resources, namesFor(handoffRunID), always)
	}
	for _, role := range []string{
		wardname.Liveness, wardname.Seed, wardname.Audit, wardname.ExclWriter, wardname.ExclSecond,
		networklessLivenessProbeSuffix, networklessProbeSuffix,
		inExporterLivenessSuffix, inExporterProbeSuffix,
	} {
		resources.Containers = append(resources.Containers, conformanceObjectName(runID, role))
	}
	for _, role := range []string{
		wardname.Cred, wardname.LivenessWS, wardname.ExclWS,
		networklessLivenessVolumeProbeSuffix, inExporterVolumeProbeSuffix,
	} {
		resources.Volumes = append(resources.Volumes, conformanceObjectName(runID, role))
	}
	return resources
}

func auditMarkerPath(runID string) string {
	return "/" + conformanceObjectName(runID, "audit-marker")
}

func (s *Suite) cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.b.cfg.TeardownTimeout)
}

type suiteRun struct {
	s              *Suite
	ownershipLabel Label
	containers     map[string]objectClaim
	volumes        map[string]objectClaim
}

func (s *Suite) newRun() (*suiteRun, error) {
	owner, err := newOwnershipLabel()
	if err != nil {
		return nil, fmt.Errorf("conformance: %w", err)
	}
	return &suiteRun{
		s:              s,
		ownershipLabel: owner,
		containers:     make(map[string]objectClaim),
		volumes:        make(map[string]objectClaim),
	}, nil
}

func (r *suiteRun) labels() []Label {
	return append(runLabels(r.s.fx.RunID), r.ownershipLabel)
}

func (r *suiteRun) createVolume(ctx context.Context, name string, sizeMB int64) error {
	claim := objectClaim{attempted: true}
	r.volumes[name] = claim
	if err := r.s.b.rt.CreateVolume(ctx, name, sizeMB, slices.Clone(r.labels())); err != nil {
		return err
	}
	claim.owned = true
	r.volumes[name] = claim
	view, err := r.s.b.rt.InspectVolume(ctx, name)
	if err != nil {
		return fmt.Errorf("observe volume identity: %w", err)
	}
	if view.Name != name {
		return errors.New("volume observation returned the wrong identity")
	}
	claim.fingerprint, err = ownedFingerprint(view.CreationDate, view.Labels, view.LabelsObserved, r.ownershipLabel)
	if err != nil {
		return fmt.Errorf("volume %q: %w", name, err)
	}
	r.volumes[name] = claim
	return nil
}

func (r *suiteRun) createContainer(ctx context.Context, spec ContainerSpec) (ContainerSpec, error) {
	spec.Labels = r.labels()
	claim := objectClaim{attempted: true}
	r.containers[spec.Name] = claim
	if err := r.s.b.rt.CreateContainer(ctx, cloneContainerSpec(spec)); err != nil {
		return spec, err
	}
	claim.owned = true
	r.containers[spec.Name] = claim
	return spec, nil
}

func (r *suiteRun) observeContainer(name string, rep InspectReport) error {
	if rep.ID != name {
		return errors.New("inspection identified the wrong container")
	}
	claim, ok := r.containers[name]
	if !ok || !claim.owned {
		return errors.New("container observation has no successful create claim")
	}
	fingerprint, err := ownedFingerprint(rep.CreationDate, rep.Labels, rep.LabelsObserved, r.ownershipLabel)
	if err != nil {
		return err
	}
	claim.fingerprint = fingerprint
	r.containers[name] = claim
	return nil
}

func (r *suiteRun) verifyContainerObservation(name string, rep InspectReport) error {
	if rep.ID != name {
		return errors.New("inspection identified the wrong container")
	}
	switch classifyEvidence(r.containers[name], r.ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved) {
	case evidenceOurs:
		return nil
	case evidenceForeign:
		return errors.New("inspection identified a same-name replacement")
	case evidenceUnprovable:
		return errors.New("inspection could not prove this invocation owns the container")
	}
	return errors.New("invalid ownership evidence")
}

func (r *suiteRun) reapContainer(ctx context.Context, name string) {
	claim, ok := r.containers[name]
	if !ok || !claim.attempted {
		return
	}
	cctx, cancel := r.s.cleanupContext(ctx)
	defer cancel()
	rep, err := r.s.b.rt.Inspect(cctx, name)
	if err == nil && rep.ID == name {
		if classifyEvidence(claim, r.ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved) == evidenceOurs {
			_ = r.s.b.reapContainer(cctx, ContainerSummary{ID: name, State: rep.State})
		}
		return
	}
	ctrs, lerr := r.s.b.rt.ListContainers(cctx)
	if lerr != nil {
		return
	}
	candidate, found, ferr := uniqueContainer(ctrs, name)
	if ferr != nil || !found {
		return
	}
	ev, eerr := r.s.b.containerEvidence(cctx, candidate, claim, r.ownershipLabel)
	if eerr == nil && ev == evidenceOurs {
		_ = r.s.b.reapContainer(cctx, candidate)
	}
}

func (r *suiteRun) reapVolume(ctx context.Context, name string) {
	claim, ok := r.volumes[name]
	if !ok || !claim.attempted {
		return
	}
	cctx, cancel := r.s.cleanupContext(ctx)
	defer cancel()
	view, err := r.s.b.rt.InspectVolume(cctx, name)
	if err == nil && view.Name == name {
		if classifyEvidence(claim, r.ownershipLabel, view.CreationDate, view.Labels, view.LabelsObserved) == evidenceOurs {
			_ = r.s.b.rt.DeleteVolume(cctx, name)
		}
		return
	}
	vols, lerr := r.s.b.rt.ListVolumes(cctx)
	if lerr != nil {
		return
	}
	candidate, found, ferr := uniqueVolume(vols, name)
	if ferr != nil || !found {
		return
	}
	ev, eerr := r.s.b.volumeEvidence(cctx, candidate, claim, r.ownershipLabel)
	if eerr == nil && ev == evidenceOurs {
		_ = r.s.b.rt.DeleteVolume(cctx, name)
	}
}

func (r *suiteRun) verifyReaped(ctx context.Context) error {
	cctx, cancel := r.s.cleanupContext(ctx)
	defer cancel()
	ctrs, err := r.s.b.rt.ListContainers(cctx)
	if err != nil {
		return failw(CheckTeardown, err, "verify suite containers reaped: %v", err)
	}
	for name, claim := range r.containers {
		if !claim.attempted {
			continue
		}
		if rep, ierr := r.s.b.rt.Inspect(cctx, name); ierr == nil {
			if rep.ID != name {
				return failf(CheckTeardown, "verify suite container %q: inspect returned the wrong identity", name)
			}
			switch classifyEvidence(claim, r.ownershipLabel, rep.CreationDate, rep.Labels, rep.LabelsObserved) {
			case evidenceOurs:
				return failf(CheckTeardown, "suite container %q survived cleanup", name)
			case evidenceForeign:
				continue
			case evidenceUnprovable:
				return failf(CheckTeardown, "suite container %q ownership is unprovable after cleanup", name)
			}
		}
		candidate, found, ferr := uniqueContainer(ctrs, name)
		if ferr != nil {
			return failw(CheckTeardown, ferr, "verify suite container %q: %v", name, ferr)
		}
		if found {
			ev, eerr := r.s.b.containerEvidence(cctx, candidate, claim, r.ownershipLabel)
			if eerr != nil || ev != evidenceForeign {
				return failf(CheckTeardown, "suite container %q survived cleanup or has unprovable ownership", name)
			}
		}
	}
	vols, err := r.s.b.rt.ListVolumes(cctx)
	if err != nil {
		return failw(CheckTeardown, err, "verify suite volumes reaped: %v", err)
	}
	for name, claim := range r.volumes {
		if !claim.attempted {
			continue
		}
		if view, ierr := r.s.b.rt.InspectVolume(cctx, name); ierr == nil {
			if view.Name != name {
				return failf(CheckTeardown, "verify suite volume %q: inspect returned the wrong identity", name)
			}
			switch classifyEvidence(claim, r.ownershipLabel, view.CreationDate, view.Labels, view.LabelsObserved) {
			case evidenceOurs:
				return failf(CheckTeardown, "suite volume %q survived cleanup", name)
			case evidenceForeign:
				continue
			case evidenceUnprovable:
				return failf(CheckTeardown, "suite volume %q ownership is unprovable after cleanup", name)
			}
		}
		candidate, found, ferr := uniqueVolume(vols, name)
		if ferr != nil {
			return failw(CheckTeardown, ferr, "verify suite volume %q: %v", name, ferr)
		}
		if found {
			ev, eerr := r.s.b.volumeEvidence(cctx, candidate, claim, r.ownershipLabel)
			if eerr != nil || ev != evidenceForeign {
				return failf(CheckTeardown, "suite volume %q survived cleanup or has unprovable ownership", name)
			}
		}
	}
	return nil
}

func (s *Suite) Full(ctx context.Context) (err error) {
	proofGeneration, beginErr := s.b.beginConformanceProof(s.fx.AgentImage,
		s.recordStep(ctx, domain.ConformanceSuperseded))
	if beginErr != nil {
		return fmt.Errorf("record superseding conformance marker: %w", beginErr)
	}
	proved := false
	callerCtx := ctx
	defer func() {
		if recovered := recover(); recovered != nil {
			_, _ = s.b.concludeConformanceProof(s.fx.AgentImage, proofGeneration, false,
				s.recordStep(callerCtx, domain.ConformanceFailed))
			panic(recovered)
		}
		outcome := proved && err == nil
		declare := outcome && s.recorder != nil
		result := domain.ConformanceFailed
		if outcome {
			result = domain.ConformancePassed
		}
		published, recordErr := s.b.concludeConformanceProof(
			s.fx.AgentImage, proofGeneration, declare, s.recordStep(callerCtx, result))
		if published && recordErr != nil {
			err = errors.Join(err, fmt.Errorf("record backend conformance: %w", recordErr))
		}
	}()
	ctx, cancel := context.WithTimeoutCause(ctx, s.suiteBudget(),
		fmt.Errorf("ward suite passed its budget of %s: %w", s.suiteBudget(), context.DeadlineExceeded))
	defer cancel()
	run, err := s.newRun()
	if err != nil {
		return err
	}
	defer func() {
		if verr := run.verifyReaped(ctx); verr != nil {
			err = errors.Join(err, verr)
		}
	}()

	credVolume := s.conformanceName(wardname.Cred)

	defer run.reapVolume(ctx, credVolume)
	if err := run.createVolume(ctx, credVolume, s.fx.CredentialSizeMB); err != nil {
		return fmt.Errorf("conformance: create credential volume: %w", err)
	}

	livenessName := s.conformanceName(wardname.Liveness)
	livenessVolume := s.conformanceName(wardname.LivenessWS)
	defer run.reapVolume(ctx, livenessVolume)
	defer run.reapContainer(ctx, livenessName)
	if err := run.createVolume(ctx, livenessVolume, s.fx.WorkspaceSizeMB); err != nil {
		return fmt.Errorf("conformance: create liveness workspace volume: %w", err)
	}
	livenessMounts := []Mount{
		{Type: MountVolume, Source: livenessVolume, Target: s.b.cfg.WorkspaceTarget},
		{Type: MountVolume, Source: credVolume, Target: s.fx.CredentialTarget, ReadOnly: true},
	}
	if err := s.proveNoEagerStart(ctx, run, ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            livenessName,
		Image:           s.fx.AgentImage,
		Mounts:          livenessMounts,
		NetworkDisabled: true,
	}, CheckControlPlaneIsolation); err != nil {
		return err
	}

	if err := s.seedCredential(ctx, run, credVolume); err != nil {
		return err
	}

	if err := s.proveSyntheticHandoff(
		ctx, s.fx.RunID, credVolume, domain.EgressProviderOnly, nil, s.agentCommand,
	); err != nil {
		return err
	}
	if err := s.proveSyntheticHandoff(
		ctx, s.fx.RegistryRunID, credVolume, domain.EgressProviderRegistry,
		[]string{registryWitnessHost}, s.registryAgentCommand,
	); err != nil {
		return err
	}

	if err := s.probeCredentialContainment(ctx, run, credVolume); err != nil {
		return err
	}

	if err := s.probeWriterVolumeExclusion(ctx, run); err != nil {
		return err
	}
	if err := s.probeNetworklessExport(ctx, run); err != nil {
		return err
	}
	if err := s.probeInExporterVerification(ctx, run); err != nil {
		return err
	}
	proved = true
	return nil
}

func (s *Suite) proveSyntheticHandoff(
	ctx context.Context,
	runID, credVolume string,
	profile domain.EgressProfile,
	registryHosts, command []string,
) error {
	res, err := s.b.Handoff(ctx, HandoffSpec{
		RunID:           runID,
		WorkspaceSizeMB: s.fx.WorkspaceSizeMB,
		Seed:            s.fx.Seed,
		Agent: AgentSpec{
			Image:             s.fx.AgentImage,
			Command:           command,
			Env:               []string{"FREESIDE_CONFORMANCE_A=1", "FREESIDE_CONFORMANCE_B=2"},
			EgressProfile:     profile,
			LaunchState:       LaunchStateNone,
			OutcomeMarkerPath: suiteWriterOutcomePath(s.b.cfg),
			CredentialMounts: []CredentialMount{{
				Volume: credVolume, Target: s.fx.CredentialTarget,
				Manifest: CredentialManifestOpaque,
			}},
			VendorInstructions: VendorInstructions{
				Vendor: domain.AgentVendorClaude,
			},
			InstructionPolicy: ClaudeInvocationInstructionPolicy(),
		},
		Class:         LaunchConformance,
		Size:          DefaultLaunchSize(LaunchConformance),
		RegistryHosts: registryHosts,
	})
	if err != nil {
		var limit *MemoryLimitError
		var failed *writerFailure
		if errors.As(err, &limit) || errors.Is(err, ErrHandoffCanceled) || !errors.As(err, &failed) {
			return err
		}
		cf := failf(CheckCredentialContainment,
			"suite writer exited with status %d (%s); no export was released, so containment cannot be proven",
			failed.status, writerStepName(failed.status))
		if _, only := err.(*writerFailure); only { //nolint:errorlint // only the bare error may be replaced
			return cf
		}
		return errors.Join(cf, err)
	}
	defer func() { _ = os.RemoveAll(res.ExportDir) }()
	return s.proveWriterExport(res, runID)
}

const maxSummarizedEntries = 4

func exportSummary(entries []export.Entry, runID string) string {
	fixtures := map[string]string{
		writerResultPath:   writerSentinel(runID) + "\n",
		workspaceStateFile: workspaceStatePayload + "\n",
	}
	var b strings.Builder
	fmt.Fprintf(&b, "export held %d entries", len(entries))
	for i, e := range entries {
		if i == maxSummarizedEntries {
			fmt.Fprintf(&b, "; %d more not shown", len(entries)-i)
			break
		}
		size := "size unknown"
		if e.Size != nil {
			size = strconv.FormatInt(*e.Size, 10) + " bytes"
		}
		blob := "blob present"
		if e.BlobOmitted {
			blob = "blob omitted"
		}
		name, content := "<redacted>", ""
		if want, ok := fixtures[e.Path]; ok {
			name, content = e.Path, ", content differs from fixture"
			if manifestHasContent([]export.Entry{e}, e.Path, want) {
				content = ", content matches fixture"
			}
		}
		fmt.Fprintf(&b, "; %s (%s, %s, %s%s)", name, e.Kind, size, blob, content)
	}
	return b.String()
}

func (s *Suite) proveWriterExport(res *HandoffResult, runID string) error {
	fail := func(format string, args ...any) error {
		return failf(CheckCredentialContainment, format+"; writer exited 0; %s",
			append(args, exportSummary(res.Manifest.Entries, runID))...)
	}
	if len(res.Manifest.Entries) == 0 {
		return fail("handoff exported an empty workspace; containment cannot be proven")
	}
	if !manifestHasContent(res.Manifest.Entries, writerResultPath, writerSentinel(runID)+"\n") {
		return fail("export does not carry this run's writer sentinel at %s; containment cannot be proven", writerResultPath)
	}
	for _, e := range res.Manifest.Entries {
		if e.Kind != export.EntryRegular || (e.Path != writerResultPath && e.Path != workspaceStateFile) {
			return fail("export carries an unexpected manifest entry (kind %q); the suite writer produces only %q and %q, so credential-bearing path metadata is redacted", e.Kind, writerResultPath, workspaceStateFile)
		}
	}
	for _, e := range res.Manifest.Entries {
		if e.Kind == export.EntryRegular && e.BlobOmitted {
			return fail("export omits workspace blob content; the credential marker's absence cannot be proven over omitted content")
		}
	}
	found, err := blobsContainMarker(res.ExportDir, s.fx.CredentialMarker)
	if err != nil {
		return fmt.Errorf("conformance: scan export blobs for credential marker: %w", err)
	}
	if found {
		return fail("credential marker present in the released export")
	}
	found, err = dirMetadataContainsMarker(res.ExportDir, s.fx.CredentialMarker)
	if err != nil {
		return fail("scan released export paths for credential marker: %v", err)
	}
	if found {
		return fail("credential marker present in released export path metadata")
	}
	if !manifestHasContent(res.Manifest.Entries, workspaceStateFile, workspaceStatePayload+"\n") {
		return fail("export does not carry this run's nested workspace fixture at %s; the durable directory tree was not proven to survive", workspaceStateFile)
	}
	if !manifestFixtureMetadataMatches(res.Manifest.Entries, expectedWriterManifest(runID).Entries) {
		return fail("export manifest metadata does not exactly match the suite writer fixture (paths redacted)")
	}
	return nil
}

func (s *Suite) PreJob(ctx context.Context) error {
	return s.preJob(ctx)
}

func (b *Backend) PreJob(ctx context.Context, image, runID string) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if image == "" {
		return failf(CheckPreJobProbe, "agent image is missing")
	}
	if !runIDPattern.MatchString(runID) {
		return failf(CheckPreJobProbe, "run id does not match %s", runIDPattern)
	}
	return (&Suite{
		b: b,
		fx: SuiteFixture{
			AgentImage: image,
			RunID:      runID,
		},
	}).preJob(ctx)
}

func (s *Suite) preJob(ctx context.Context) (err error) {
	ctx, cancel := context.WithTimeout(ctx, s.b.cfg.TeardownTimeout)
	defer cancel()
	run, err := s.newRun()
	if err != nil {
		return err
	}
	_, caps, _ := s.b.ConformanceFor(s.fx.AgentImage)
	for _, c := range unattendedCapabilities {
		if !caps.Has(c) {
			return failf(CheckPreJobProbe, "capability declaration missing a required capability")
		}
	}
	if !digestPinnedImagePattern.MatchString(s.b.cfg.ExporterImage) {
		return failf(CheckPreJobProbe, "exporter image is not digest-pinned")
	}
	if !digestPinnedImagePattern.MatchString(s.fx.AgentImage) {
		return failf(CheckPreJobProbe, "fixture agent image is not digest-pinned")
	}
	currentRuntime, err := runtimeConfigurationIdentity(s.b.rt)
	if err != nil {
		return failf(CheckPreJobProbe, "runtime executable identity unavailable")
	}
	if currentRuntime != s.b.runtimeIdentity {
		return failf(CheckPreJobProbe, "runtime executable changed since conformance restoration")
	}
	if _, err := s.b.rt.ListVolumes(ctx); err != nil {
		return failw(CheckPreJobProbe, err, "runtime unreachable: %v", err)
	}
	name := s.conformanceName(wardname.PreJob)
	defer func() {
		if verr := run.verifyReaped(ctx); verr != nil {
			err = errors.Join(err, verr)
		}
	}()
	defer run.reapContainer(ctx, name)
	return s.proveNoEagerStart(ctx, run, ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            name,
		Image:           s.fx.AgentImage,
		NetworkDisabled: true,
	}, CheckPreJobProbe)
}

func (s *Suite) proveNoEagerStart(ctx context.Context, run *suiteRun, spec ContainerSpec, check Check) error {
	name := spec.Name
	spec.Command = nonterminatingProbeCommand()
	var err error
	spec, err = run.createContainer(ctx, spec)
	if err != nil {
		return failw(check, err, "runtime cannot create a container: %v", err)
	}
	rep, err := s.b.rt.Inspect(ctx, name)
	if err != nil {
		return failw(check, err, "runtime cannot inspect a container: %v", err)
	}
	if err := run.observeContainer(name, rep); err != nil {
		return failw(check, err, "liveness inspection could not bind the created container: %v", err)
	}
	if !probeSpecMatches(rep, spec) {
		return failf(check, "liveness container did not realize the probe spec (image, command, or mounts); the no-eager-start proof did not exercise the intended create path")
	}
	if rep.State != StateStopped {
		return failf(check, "container is not stopped after create (state %q); the runtime executed it before inspection", rep.State)
	}
	if err := s.b.rt.DeleteContainer(ctx, name); err != nil {
		return failw(check, err, "runtime cannot delete a container: %v", err)
	}
	return nil
}

func probeSpecMatches(rep InspectReport, spec ContainerSpec) bool {
	expectedEnv := append([]string{fixedContainerPathEnv}, spec.Env...)
	return rep.ID == spec.Name &&
		rep.AllowlistFieldsObserved &&
		sameImage(spec.Image, rep.ImageReference) &&
		rep.WorkingDirectory == "/" &&
		slices.Equal(rep.Command, spec.Command) &&
		sameEnvironment(rep.Env, expectedEnv) &&
		sameMounts(rep.Mounts, spec.Mounts) &&
		rep.NetworksObserved && sameContainerNetworks(rep.Networks, spec) &&
		!rep.SSH && len(rep.PublishedSockets) == 0 && len(rep.PublishedPorts) == 0
}

func sameContainerNetworks(observed []string, spec ContainerSpec) bool {
	switch {
	case spec.NetworkDisabled:
		return len(observed) == 0
	case spec.Network != "":
		return slices.Equal(observed, []string{spec.Network})
	default:
		return false
	}
}

func (s *Suite) probeNetworklessExport(ctx context.Context, run *suiteRun) error {
	livenessName := s.conformanceName(networklessLivenessProbeSuffix)
	livenessVolume := s.conformanceName(networklessLivenessVolumeProbeSuffix)
	defer run.reapVolume(ctx, livenessVolume)
	defer run.reapContainer(ctx, livenessName)
	if err := run.createVolume(ctx, livenessVolume, s.fx.WorkspaceSizeMB); err != nil {
		return failw(CheckNetworklessExport, err, "create networkless liveness workspace volume: %v", err)
	}
	if err := s.proveNoEagerStart(ctx, run, ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            livenessName,
		Image:           s.b.cfg.ExporterImage,
		Mounts:          []Mount{{Type: MountVolume, Source: livenessVolume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}},
		NetworkDisabled: true,
	}, CheckNetworklessExport); err != nil {
		return err
	}

	name := s.conformanceName(networklessProbeSuffix)
	owner := run.ownershipLabel.Value
	defer run.reapContainer(ctx, name)
	spec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            name,
		Image:           s.b.cfg.ExporterImage,
		Command:         networklessProbeCommand(owner),
		NetworkDisabled: true,
		Mounts:          []Mount{{Type: MountVolume, Source: livenessVolume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}},
	}
	var err error
	spec, err = run.createContainer(ctx, spec)
	if err != nil {
		return failw(CheckNetworklessExport, err, "create networkless exporter probe: %v", err)
	}
	rep, err := s.b.rt.Inspect(ctx, name)
	if err != nil {
		return failw(CheckNetworklessExport, err, "inspect networkless exporter probe: %v", err)
	}
	if err := run.observeContainer(name, rep); err != nil {
		return failw(CheckNetworklessExport, err, "networkless exporter identity is unproven: %v", err)
	}
	if !probeSpecMatches(rep, spec) || rep.State != StateStopped {
		return failf(CheckNetworklessExport, "networkless exporter did not realize the stopped suite-owned probe spec with zero observed network attachments")
	}
	if err := s.b.rt.StartContainer(ctx, name); err != nil {
		return failw(CheckNetworklessExport, err, "start networkless exporter probe: %v", err)
	}
	if err := s.b.waitStopped(ctx, name, run.containers[name], run.ownershipLabel, probeStopTimeout); err != nil {
		return failw(CheckNetworklessExport, err, "networkless exporter probe did not stop: %v", err)
	}

	archive, err := os.CreateTemp(s.b.cfg.ScratchParent, "freeside-ward-networkless-"+s.fx.RunID+"-*.tar")
	if err != nil {
		return failw(CheckNetworklessExport, err, "create networkless exporter archive: %v", err)
	}
	archivePath := archive.Name()
	defer func() {
		_ = archive.Close()
		_ = os.Remove(archivePath)
	}()
	capped := &archiveCapWriter{dest: archive, remaining: s.b.cfg.MaxArchiveBytes}
	exportErr := s.b.rt.ExportRootFS(ctx, name, capped, s.b.cfg.MaxArchiveBytes)
	if capped.overflow {
		return failf(CheckNetworklessExport, "networkless exporter rootfs exceeds the byte cap")
	}
	if exportErr != nil {
		return failw(CheckNetworklessExport, exportErr, "export networkless exporter rootfs: %v", exportErr)
	}
	if err := archive.Close(); err != nil {
		return failw(CheckNetworklessExport, err, "close networkless exporter rootfs archive: %v", err)
	}
	archive, err = os.Open(archivePath) //nolint:gosec // suite-generated temp path
	if err != nil {
		return failw(CheckNetworklessExport, err, "open networkless exporter rootfs archive: %v", err)
	}
	found, err := archiveHasRegularFile(archive, networklessProofPath(owner), networklessProofContent(owner))
	if err != nil {
		return failw(CheckNetworklessExport, err, "validate networkless exporter proof: %v", err)
	}
	if !found {
		return failf(CheckNetworklessExport, "DNS and direct-connect attempts did not both report blocked")
	}
	return nil
}

func (s *Suite) probeInExporterVerification(ctx context.Context, run *suiteRun) error {
	volume := s.conformanceName(inExporterVolumeProbeSuffix)
	defer run.reapVolume(ctx, volume)
	if err := run.createVolume(ctx, volume, s.fx.WorkspaceSizeMB); err != nil {
		return failw(CheckInExporterVerification, err, "create in-exporter probe workspace volume: %v", err)
	}
	mounts := []Mount{{Type: MountVolume, Source: volume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}}

	livenessName := s.conformanceName(inExporterLivenessSuffix)
	defer run.reapContainer(ctx, livenessName)
	if err := s.proveNoEagerStart(ctx, run, ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            livenessName,
		Image:           s.b.cfg.ExporterImage,
		Mounts:          mounts,
		NetworkDisabled: true,
	}, CheckInExporterVerification); err != nil {
		return err
	}

	name := s.conformanceName(inExporterProbeSuffix)
	defer run.reapContainer(ctx, name)
	spec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            name,
		Image:           s.b.cfg.ExporterImage,
		Command:         inExporterProbeCommand(s.b.cfg.WorkspaceTarget, s.fx.CredentialTarget, s.b.cfg.ProofPath),
		Mounts:          mounts,
		NetworkDisabled: true,
	}
	var err error
	spec, err = run.createContainer(ctx, spec)
	if err != nil {
		return failw(CheckInExporterVerification, err, "create in-exporter probe: %v", err)
	}
	rep, err := s.b.rt.Inspect(ctx, name)
	if err != nil {
		return failw(CheckInExporterVerification, err, "inspect in-exporter probe: %v", err)
	}
	if err := run.observeContainer(name, rep); err != nil {
		return failw(CheckInExporterVerification, err, "in-exporter probe identity is unproven: %v", err)
	}
	if !probeSpecMatches(rep, spec) || rep.State != StateStopped {
		return failf(CheckInExporterVerification, "in-exporter probe did not realize the stopped suite-owned probe spec")
	}
	if err := s.b.rt.StartContainer(ctx, name); err != nil {
		return failw(CheckInExporterVerification, err, "start in-exporter probe: %v", err)
	}
	if err := s.b.waitStopped(ctx, name, run.containers[name], run.ownershipLabel, probeStopTimeout); err != nil {
		return failw(CheckInExporterVerification, err, "in-exporter probe did not stop: %v", err)
	}

	archive, err := os.CreateTemp(s.b.cfg.ScratchParent, "freeside-ward-inexporter-"+s.fx.RunID+"-*.tar")
	if err != nil {
		return failw(CheckInExporterVerification, err, "create in-exporter probe archive: %v", err)
	}
	archivePath := archive.Name()
	defer func() {
		_ = archive.Close()
		_ = os.Remove(archivePath)
	}()
	capped := &archiveCapWriter{dest: archive, remaining: s.b.cfg.MaxArchiveBytes}
	exportErr := s.b.rt.ExportRootFS(ctx, name, capped, s.b.cfg.MaxArchiveBytes)
	if capped.overflow {
		return failf(CheckInExporterVerification, "in-exporter probe rootfs exceeds the byte cap")
	}
	if exportErr != nil {
		return failw(CheckInExporterVerification, exportErr, "export in-exporter probe rootfs: %v", exportErr)
	}
	if err := archive.Close(); err != nil {
		return failw(CheckInExporterVerification, err, "close in-exporter probe rootfs archive: %v", err)
	}
	archive, err = os.Open(archivePath) //nolint:gosec // suite-generated temp path
	if err != nil {
		return failw(CheckInExporterVerification, err, "open in-exporter probe rootfs archive: %v", err)
	}
	proof, found, err := extractArchiveRegularFile(archive, s.b.cfg.ProofPath, maxProofBytes)
	if err != nil {
		return failw(CheckInExporterVerification, err, "read in-exporter proof: %v", err)
	}
	if !found {
		return failf(CheckInExporterVerification, "in-exporter probe wrote no proof at %s", s.b.cfg.ProofPath)
	}
	return verifyProof(proof)
}

func (s *Suite) seedCredential(ctx context.Context, run *suiteRun, credVolume string) error {
	name := s.conformanceName(wardname.Seed)
	token := shellQuote(path.Join(s.fx.CredentialTarget, credentialTokenFile))
	spec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            name,
		Image:           s.fx.AgentImage,
		Command:         []string{"sh", "-c", "printf '%s\\n' " + s.fx.CredentialMarker + " > " + token + "; sync"},
		Mounts:          []Mount{{Type: MountVolume, Source: credVolume, Target: s.fx.CredentialTarget}},
		NetworkDisabled: true,
	}
	defer run.reapContainer(ctx, name)
	var err error
	spec, err = run.createContainer(ctx, spec)
	if err != nil {
		return fmt.Errorf("conformance: create credential seed: %w", err)
	}
	rep, err := s.b.rt.Inspect(ctx, name)
	if err != nil {
		return fmt.Errorf("conformance: inspect credential seed: %w", err)
	}
	if err := run.observeContainer(name, rep); err != nil {
		return fmt.Errorf("conformance: bind credential seed identity: %w", err)
	}
	if !probeSpecMatches(rep, spec) || rep.State != StateStopped {
		return failf(CheckCredentialContainment, "credential seed did not realize the stopped suite-owned probe spec")
	}
	if err := s.b.rt.StartContainer(ctx, name); err != nil {
		return fmt.Errorf("conformance: start credential seed: %w", err)
	}
	if err := s.b.waitStopped(ctx, name, run.containers[name], run.ownershipLabel, probeStopTimeout); err != nil {
		return fmt.Errorf("conformance: credential seed did not stop: %w", err)
	}
	return nil
}

func (s *Suite) probeCredentialContainment(ctx context.Context, run *suiteRun, credVolume string) error {
	name := s.conformanceName(wardname.Audit)
	token := shellQuote(path.Join(s.fx.CredentialTarget, credentialTokenFile))
	markerFile := shellQuote(auditMarkerPath(s.fx.RunID))
	spec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            name,
		Image:           s.fx.AgentImage,
		NetworkDisabled: true,
		Command: []string{
			"sh", "-c",
			"set -eu; test \"$(cat " + token + ")\" = " + s.fx.CredentialMarker + "; " +
				"printf '%s\\n' " + auditSentinel(s.fx.RunID) + " > " + markerFile + "; sync",
		},
		Mounts: []Mount{{Type: MountVolume, Source: credVolume, Target: s.fx.CredentialTarget, ReadOnly: true}},
	}
	defer run.reapContainer(ctx, name)
	var err error
	spec, err = run.createContainer(ctx, spec)
	if err != nil {
		return failw(CheckCredentialContainment, err, "create credential-audit container: %v", err)
	}
	arep, err := s.b.rt.Inspect(ctx, name)
	if err != nil {
		return failw(CheckCredentialContainment, err, "inspect credential-audit container: %v", err)
	}
	if err := run.observeContainer(name, arep); err != nil {
		return failw(CheckCredentialContainment, err, "credential-audit container identity is unproven: %v", err)
	}
	if !probeSpecMatches(arep, spec) || arep.State != StateStopped {
		return failf(CheckCredentialContainment, "credential-audit container did not realize the stopped suite-owned probe spec")
	}
	if err := s.b.rt.StartContainer(ctx, name); err != nil {
		return failw(CheckCredentialContainment, err, "start credential-audit container: %v", err)
	}
	if err := s.b.waitStopped(ctx, name, run.containers[name], run.ownershipLabel, probeStopTimeout); err != nil {
		return failw(CheckCredentialContainment, err, "credential-audit container did not stop: %v", err)
	}
	archive, err := os.CreateTemp(s.b.cfg.ScratchParent, "freeside-ward-audit-"+s.fx.RunID+"-*.tar")
	if err != nil {
		return failw(CheckCredentialContainment, err, "create credential-audit archive: %v", err)
	}
	archivePath := archive.Name()
	defer func() {
		_ = archive.Close()
		_ = os.Remove(archivePath)
	}()
	capped := &archiveCapWriter{dest: archive, remaining: s.b.cfg.MaxArchiveBytes}
	exportErr := s.b.rt.ExportRootFS(ctx, name, capped, s.b.cfg.MaxArchiveBytes)
	if capped.overflow {
		return failf(CheckCredentialContainment, "audit rootfs export exceeds the byte cap")
	}
	if exportErr != nil {
		return failw(CheckCredentialContainment, exportErr, "export credential-audit rootfs: %v", exportErr)
	}
	if err := archive.Close(); err != nil {
		return failw(CheckCredentialContainment, err, "close credential-audit rootfs archive: %v", err)
	}
	archive, err = os.Open(archivePath) //nolint:gosec // suite-generated temp path
	if err != nil {
		return failw(CheckCredentialContainment, err, "open credential-audit rootfs archive: %v", err)
	}
	found, err := archiveHasRegularFile(archive, auditMarkerPath(s.fx.RunID), auditSentinel(s.fx.RunID)+"\n")
	if err != nil {
		return failw(CheckCredentialContainment, err, "validate credential-audit rootfs archive: %v", err)
	}
	if !found {
		return failf(CheckCredentialContainment, "credential marker not readable from the detached credential volume")
	}
	return nil
}

var errArchiveRegularFileInvalid = errors.New("invalid archive file entry")

func extractArchiveRegularFile(r io.Reader, absolutePath string, limit int64) ([]byte, bool, error) {
	wantPath := strings.TrimPrefix(absolutePath, "/")
	var data []byte
	found := false
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return data, found, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("read tar: %w", err)
		}
		if len(hdr.Name) > maxArchivePathBytes {
			return nil, false, fmt.Errorf("%w: archive entry path exceeds the length cap", errArchiveRegularFileInvalid)
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") {
			return nil, false, fmt.Errorf("%w: archive entry escapes the archive root", errArchiveRegularFileInvalid)
		}
		if name != wantPath {
			continue
		}
		if found {
			return nil, false, fmt.Errorf("%w: archive carries more than one proof entry", errArchiveRegularFileInvalid)
		}
		found = true
		if hdr.Typeflag != tar.TypeReg {
			return nil, false, fmt.Errorf("%w: proof entry is not a regular file", errArchiveRegularFileInvalid)
		}
		if hdr.Size > limit {
			return nil, false, fmt.Errorf("%w: proof entry exceeds the cap", errArchiveRegularFileInvalid)
		}
		data, err = io.ReadAll(io.LimitReader(tr, limit+1))
		if err != nil {
			return nil, false, fmt.Errorf("read proof entry: %w", err)
		}
		if int64(len(data)) > limit {
			return nil, false, fmt.Errorf("%w: proof entry exceeds the cap", errArchiveRegularFileInvalid)
		}
	}
}

func archiveHasRegularFile(r io.Reader, absolutePath, content string) (bool, error) {
	wantPath := strings.TrimPrefix(absolutePath, "/")
	wantContent := []byte(content)
	found := false
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return found, nil
		}
		if err != nil {
			return false, fmt.Errorf("read tar: %w", err)
		}
		if len(hdr.Name) > maxArchivePathBytes {
			return false, errors.New("archive entry path exceeds the length cap")
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") {
			return false, errors.New("archive entry escapes the archive root")
		}
		if name != wantPath {
			continue
		}
		if found {
			return false, errors.New("archive carries more than one proof entry")
		}
		found = true
		if hdr.Typeflag != tar.TypeReg {
			return false, errors.New("proof entry is not a regular file")
		}
		if hdr.Size != int64(len(wantContent)) {
			return false, errors.New("proof entry has unexpected size")
		}
		got, err := io.ReadAll(io.LimitReader(tr, int64(len(wantContent))+1))
		if err != nil {
			return false, fmt.Errorf("read proof entry: %w", err)
		}
		if !bytes.Equal(got, wantContent) {
			return false, errors.New("proof entry has unexpected content")
		}
	}
}

func (s *Suite) probeWriterVolumeExclusion(ctx context.Context, run *suiteRun) error {
	volume := s.conformanceName(wardname.ExclWS)
	writer := s.conformanceName(wardname.ExclWriter)
	second := s.conformanceName(wardname.ExclSecond)

	defer run.reapVolume(ctx, volume)
	defer run.reapContainer(ctx, second)
	defer run.reapContainer(ctx, writer)

	if err := run.createVolume(ctx, volume, s.fx.WorkspaceSizeMB); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "create exclusion workspace volume: %v", err)
	}

	writerSpec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            writer,
		Image:           s.fx.AgentImage,
		Command:         nonterminatingProbeCommand(),
		Mounts:          []Mount{{Type: MountVolume, Source: volume, Target: s.b.cfg.WorkspaceTarget}},
		NetworkDisabled: true,
	}
	var err error
	writerSpec, err = run.createContainer(ctx, writerSpec)
	if err != nil {
		return failw(CheckWriterVolumeExclusion, err, "create exclusion writer: %v", err)
	}
	wrep, err := s.b.rt.Inspect(ctx, writer)
	if err != nil {
		return failw(CheckWriterVolumeExclusion, err, "inspect stopped exclusion writer: %v", err)
	}
	if err := run.observeContainer(writer, wrep); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "exclusion writer identity is unproven before start: %v", err)
	}
	if !probeSpecMatches(wrep, writerSpec) || wrep.State != StateStopped {
		return failf(CheckWriterVolumeExclusion, "exclusion writer did not realize the stopped suite-owned writer spec")
	}
	if err := s.b.rt.StartContainer(ctx, writer); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "start exclusion writer: %v", err)
	}
	wrep, err = s.b.rt.Inspect(ctx, writer)
	if err != nil {
		return failw(CheckWriterVolumeExclusion, err, "inspect exclusion writer: %v", err)
	}
	if err := run.verifyContainerObservation(writer, wrep); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "exclusion writer ownership changed after start: %v", err)
	}
	if !probeSpecMatches(wrep, writerSpec) || wrep.State != StateRunning {
		return failf(CheckWriterVolumeExclusion, "exclusion writer not observed running before the second attach")
	}

	secondSpec := ContainerSpec{
		Size:            DefaultLaunchSize(LaunchConformance),
		Name:            second,
		Image:           s.b.cfg.ExporterImage,
		NetworkDisabled: true,
		Command:         nonterminatingProbeCommand(),
		Mounts:          []Mount{{Type: MountVolume, Source: volume, Target: s.b.cfg.WorkspaceTarget, ReadOnly: true}},
	}
	secondSpec, err = run.createContainer(ctx, secondSpec)
	if err != nil {
		return failw(CheckWriterVolumeExclusion, err, "create exclusion second container: %v", err)
	}
	srep, err := s.b.rt.Inspect(ctx, second)
	if err != nil {
		return failw(CheckWriterVolumeExclusion, err, "inspect exclusion second container: %v", err)
	}
	if err := run.observeContainer(second, srep); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "exclusion second-container identity is unproven: %v", err)
	}
	if !probeSpecMatches(srep, secondSpec) || srep.State != StateStopped {
		return failf(CheckWriterVolumeExclusion, "exclusion second container did not realize the stopped exporter-shaped probe spec")
	}
	serr := s.b.rt.StartContainer(ctx, second)
	if serr == nil {
		return failf(CheckWriterVolumeExclusion, "a second VM attached the workspace volume while the writer held it read-write")
	}
	if !isAttachmentExclusion(serr) {
		return failf(CheckWriterVolumeExclusion, "second attach failed but not with the storage-device attachment exclusion")
	}
	srep2, ierr := s.b.rt.Inspect(ctx, second)
	if ierr != nil {
		return failw(CheckWriterVolumeExclusion, ierr, "could not confirm the second container's state after the attachment error: %v", ierr)
	}
	if srep2.ID != second {
		return failf(CheckWriterVolumeExclusion, "second-container inspection after the attachment error identified the wrong container")
	}
	if err := run.verifyContainerObservation(second, srep2); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "second-container ownership changed after the attachment error: %v", err)
	}
	if srep2.State == StateRunning {
		return failf(CheckWriterVolumeExclusion, "second container is running despite the attachment error; the volume was not excluded")
	}
	if srep2.State != StateStopped {
		return failf(CheckWriterVolumeExclusion, "second container is not stopped after the attachment error (state %q); the volume exclusion is unproven", srep2.State)
	}
	wrep2, werr := s.b.rt.Inspect(ctx, writer)
	if werr != nil {
		return failw(CheckWriterVolumeExclusion, werr, "could not re-confirm the exclusion writer after the attachment error: %v", werr)
	}
	if !probeSpecMatches(wrep2, writerSpec) || wrep2.State != StateRunning {
		return failf(CheckWriterVolumeExclusion, "exclusion writer no longer holds the read-write mount after the refusal; the runtime may have resolved the conflict by evicting the holder")
	}
	if err := run.verifyContainerObservation(writer, wrep2); err != nil {
		return failw(CheckWriterVolumeExclusion, err, "exclusion-writer ownership changed after the attachment error: %v", err)
	}
	return nil
}

var vzDomainCodePattern = regexp.MustCompile(`vzerrordomain\s+code=(\d+)`)

func isAttachmentExclusion(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errStderrTruncated) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "attachment") {
		return false
	}
	if !strings.Contains(msg, "storage device") {
		return false
	}
	if m := vzDomainCodePattern.FindStringSubmatch(msg); m != nil {
		return m[1] == "2"
	}
	return false
}

type markerScanWriter struct {
	marker []byte
	tail   []byte
	found  bool
}

func (w *markerScanWriter) Write(p []byte) (int, error) {
	if w.found || len(w.marker) == 0 {
		return len(p), nil
	}
	buf := append(w.tail, p...)
	if bytes.Contains(buf, w.marker) {
		w.found = true
		w.tail = nil
		return len(p), nil
	}
	keep := len(w.marker) - 1
	if keep > len(buf) {
		keep = len(buf)
	}
	w.tail = append([]byte(nil), buf[len(buf)-keep:]...)
	return len(p), nil
}

func blobsContainMarker(exportDir, marker string) (bool, error) {
	blobs := filepath.Join(exportDir, "blobs")
	if _, err := os.Stat(blobs); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return dirContainsMarker(blobs, marker)
}

func dirMetadataContainsMarker(dir, marker string) (bool, error) {
	want := []byte(marker)
	found := false
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if bytes.Contains([]byte(filepath.ToSlash(rel)), want) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

func dirContainsMarker(dir, marker string) (bool, error) {
	want := []byte(marker)
	found := false
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p) //nolint:gosec // walking the suite-owned verified output
		if err != nil {
			return err
		}
		scan := &markerScanWriter{marker: want}
		_, copyErr := io.Copy(scan, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if scan.found {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}
