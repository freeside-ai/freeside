package ward

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

type stubRuntime struct{}

var _ Runtime = stubRuntime{}

func (stubRuntime) CreateNetwork(context.Context, string, []Label) error { return nil }
func (stubRuntime) DeleteNetwork(context.Context, string) error          { return nil }
func (stubRuntime) ListNetworks(context.Context) ([]NetworkSummary, error) {
	return nil, nil
}

func (stubRuntime) InspectNetwork(context.Context, string) (NetworkReport, error) {
	return NetworkReport{}, nil
}
func (stubRuntime) CreateVolume(context.Context, string, int64, []Label) error { return nil }
func (stubRuntime) DeleteVolume(context.Context, string) error                 { return nil }
func (stubRuntime) ListVolumes(context.Context) ([]VolumeSummary, error)       { return nil, nil }
func (stubRuntime) InspectVolume(context.Context, string) (VolumeSummary, error) {
	return VolumeSummary{}, nil
}
func (stubRuntime) CreateContainer(context.Context, ContainerSpec) error { return nil }
func (stubRuntime) StartContainer(context.Context, string) error         { return nil }
func (stubRuntime) StopContainer(context.Context, string) error          { return nil }
func (stubRuntime) Inspect(context.Context, string) (InspectReport, error) {
	return InspectReport{}, nil
}
func (stubRuntime) BootLog(context.Context, string) ([]byte, error)            { return nil, nil }
func (stubRuntime) DeleteContainer(context.Context, string) error              { return nil }
func (stubRuntime) ListContainers(context.Context) ([]ContainerSummary, error) { return nil, nil }
func (stubRuntime) ExportRootFS(context.Context, string, io.Writer, int64) error {
	return nil
}
func (stubRuntime) CopyIntoContainer(context.Context, string, string, string) error { return nil }
func (stubRuntime) ExecRead(context.Context, string, []string, int) ([]byte, error) {
	return nil, nil
}

func (stubRuntime) Stats(context.Context, string) (ContainerStats, error) {
	return ContainerStats{}, errors.New("stats not supported by stubRuntime")
}

type fakeCtr struct {
	spec     ContainerSpec
	started  bool
	stopped  bool
	inspects int
	created  string
}

type fakeVol struct {
	labels  []Label
	created string
}

type fakeNetwork struct {
	labels  []Label
	created string
}

type fakeRuntime struct {
	t  *testing.T
	mu sync.Mutex

	calls                  []string
	nets                   map[string]*fakeNetwork
	vols                   map[string]*fakeVol
	ctrs                   map[string]*fakeCtr
	copies                 []fakeCopy
	volBase                map[string]string
	volTree                map[string]string
	volAgents              map[string]string
	snapshotFiles          map[string]map[string][]byte
	instructionState       map[string][]byte
	promptState            map[string][]byte
	inputListing           map[string][]string
	stateManifest          map[string]stateManifestKind
	staged                 map[string]string
	baseProofPath          string
	credProofPath          string
	writerOutcomeProofPath string
	writerStatus           int
	failureTranscript      []byte
	failureDescriptor      []byte
	credState              map[string]string
	observerProof          func(id string, proof []byte) []byte
	credTokenCopy          map[string][]byte
	copySeedsNothing       bool
	seq                    int

	runningInspects               map[string]int
	exportTarPath                 string
	exportTarPathFor              map[string]string
	blockDelete                   string
	blockInspect                  string
	blockStart                    string
	createThenFail                string
	afterAmbiguousContainerCreate func()
	createVolumeThenFail          bool
	createNetworkThenFail         bool

	onCreateVolume      func(name string) error
	onCreateNetwork     func(name string) error
	onDeleteNetwork     func(name string) (skipRemoval bool, err error)
	onInspectNetwork    func(name string, n NetworkReport) (NetworkReport, error)
	onListNetworks      func(list []NetworkSummary) ([]NetworkSummary, error)
	onDeleteVolume      func(name string) (skipRemoval bool, err error)
	onInspectVolume     func(name string, v VolumeSummary) (VolumeSummary, error)
	onCreateContainer   func(spec ContainerSpec) error
	onStart             func(id string) error
	onStop              func(id string) error
	onInspect           func(id string, rep InspectReport) (InspectReport, error)
	onDeleteContainer   func(id string) (skipRemoval bool, err error)
	onListContainers    func(list []ContainerSummary) ([]ContainerSummary, error)
	onListVolumes       func(list []VolumeSummary) ([]VolumeSummary, error)
	onExport            func(id string, dest io.Writer) error
	onExecRead          func(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error)
	onStats             func(id string) (ContainerStats, error)
	onCopyIntoContainer func(id, hostDir, targetDir string) error
	bootLogs            map[string][]byte
	bootLogErr          error
	bootLogReads        []string
}

type fakeCopy struct {
	id, hostDir, targetDir string
}

func newFakeRuntime(t *testing.T) *fakeRuntime {
	t.Helper()
	return &fakeRuntime{ //nolint:gosec // credProofPath is a proof-file path, not a credential
		t:                      t,
		nets:                   map[string]*fakeNetwork{},
		vols:                   map[string]*fakeVol{},
		ctrs:                   map[string]*fakeCtr{},
		volBase:                map[string]string{},
		volTree:                map[string]string{},
		volAgents:              map[string]string{},
		snapshotFiles:          map[string]map[string][]byte{},
		instructionState:       map[string][]byte{},
		promptState:            map[string][]byte{},
		inputListing:           map[string][]string{},
		stateManifest:          map[string]stateManifestKind{},
		staged:                 map[string]string{},
		baseProofPath:          "/handoff-base.txt",
		credProofPath:          "/handoff-cred.txt",
		writerOutcomeProofPath: writerOutcomeProofPath,
		credState:              map[string]string{},
		runningInspects:        map[string]int{},
		exportTarPath:          buildTar(t, fixtureArchive(t)),
	}
}

func (f *fakeRuntime) CreateNetwork(ctx context.Context, name string, labels []Label) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("create-network %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onCreateNetwork != nil {
		if err := f.onCreateNetwork(name); err != nil {
			return err
		}
	}
	if _, duplicate := f.nets[name]; duplicate {
		return fmt.Errorf("network %q already exists", name)
	}
	f.nets[name] = &fakeNetwork{labels: labels, created: f.nextCreated()}
	if f.createNetworkThenFail {
		return errors.New("ambiguous network create failure")
	}
	return nil
}

func (f *fakeRuntime) DeleteNetwork(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("delete-network %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onDeleteNetwork != nil {
		skip, err := f.onDeleteNetwork(name)
		if err != nil || skip {
			return err
		}
	}
	if _, ok := f.nets[name]; !ok {
		return fmt.Errorf("network %q not found", name)
	}
	delete(f.nets, name)
	return nil
}

func (f *fakeRuntime) ListNetworks(ctx context.Context) ([]NetworkSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list-networks")
	if err := f.checkCtx(ctx); err != nil {
		return nil, err
	}
	out := make([]NetworkSummary, 0, len(f.nets))
	for name, network := range f.nets {
		out = append(out, NetworkSummary{Name: name, Mode: NetworkHostOnly, Labels: network.labels, LabelsObserved: true, CreationDate: network.created})
	}
	if f.onListNetworks != nil {
		return f.onListNetworks(out)
	}
	return out, nil
}

func (f *fakeRuntime) InspectNetwork(ctx context.Context, name string) (NetworkReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inspect-network %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return NetworkReport{}, err
	}
	network, ok := f.nets[name]
	if !ok {
		return NetworkReport{}, fmt.Errorf("network %q not found", name)
	}
	report := NetworkReport{
		NetworkSummary: NetworkSummary{Name: name, Mode: NetworkHostOnly, Labels: network.labels, LabelsObserved: true, CreationDate: network.created},
		IPv4Gateway:    "127.0.0.1",
		IPv4Subnet:     "127.0.0.0/24",
	}
	if f.onInspectNetwork != nil {
		return f.onInspectNetwork(name, report)
	}
	return report, nil
}

func (c *fakeCtr) rwVolume() (string, bool) {
	for _, m := range c.spec.Mounts {
		if m.Type == MountVolume && !m.ReadOnly {
			return m.Source, true
		}
	}
	return "", false
}

func (c *fakeCtr) observedVolume(proofPath string) (string, bool) {
	writesProof := false
	for _, arg := range c.spec.Command {
		if strings.Contains(arg, proofPath) {
			writesProof = true
			break
		}
	}
	if !writesProof {
		return "", false
	}
	for _, m := range c.spec.Mounts {
		if m.Type == MountVolume && m.ReadOnly {
			return m.Source, true
		}
	}
	return "", false
}

func (c *fakeCtr) mountShadows(target string) bool {
	for _, m := range c.spec.Mounts {
		if target == m.Target || strings.HasPrefix(target, m.Target+"/") {
			return true
		}
	}
	return false
}

func (c *fakeCtr) ownershipToken() string {
	for _, l := range c.spec.Labels {
		if l.Key == ownershipLabelKey {
			return l.Value
		}
	}
	return ""
}

func credProofFor(nonce, digest string) []byte {
	return fmt.Appendf(nil, "%s=%s\n%s=%s\n",
		credProofNonceKey, nonce, credProofTreeKey, digest)
}

func credStateDigest(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func baseProofFor(nonce, sha, tree string) []byte {
	return fmt.Appendf(nil, "%s=%s\n%s=present\n%s=yes\n%s=%s\n%s=clean\n%s=absent\n%s=absent\n%s=%s\n",
		baseProofNonceKey, nonce, baseProofGitDirKey, baseProofDetachedKey,
		baseProofSHAKey, sha, baseProofWorktreeKey, baseProofReplacementsKey, baseProofIrregularKey,
		baseProofTreeKey, tree)
}

func baseProofForAbsentGitDir(nonce string) []byte {
	return fmt.Appendf(nil, "%s=%s\n%s=absent\n%s=no\n%s=none\n%s=error\n%s=error\n%s=absent\n%s=none\n",
		baseProofNonceKey, nonce, baseProofGitDirKey, baseProofDetachedKey,
		baseProofSHAKey, baseProofWorktreeKey, baseProofReplacementsKey, baseProofIrregularKey,
		baseProofTreeKey)
}

func snapshotProofFor(nonce string, files map[string][]byte) []byte {
	for _, provider := range allReviewProviders() {
		if instr, ok := files[provider.snapshotInstructionName()]; ok && len(files) == 1 {
			instrSum := sha256.Sum256(instr)
			return fmt.Appendf(nil, "nonce=%s\nvalid=valid\ninstr=sha256:%x\n", nonce, instrSum)
		}
		auth, hasAuth := files[provider.snapshotCredentialName()]
		instr, hasInstr := files[provider.snapshotInstructionName()]
		if !hasAuth || !hasInstr || len(files) != 2 {
			continue
		}
		authSum := sha256.Sum256(auth)
		instrSum := sha256.Sum256(instr)
		return fmt.Appendf(nil, "nonce=%s\nvalid=valid\nauth=sha256:%x\ninstr=sha256:%x\n", nonce, authSum, instrSum)
	}
	return fmt.Appendf(nil, "nonce=%s\nvalid=invalid\nauth=sha256:\ninstr=sha256:\n", nonce)
}

func writeProofTar(w io.Writer, absolutePath string, proof []byte) error {
	return writeFilesTar(w, tarFile{absolutePath, proof})
}

type tarFile struct {
	absolutePath string
	body         []byte
}

func writeFilesTar(w io.Writer, files ...tarFile) error {
	tw := tar.NewWriter(w)
	for _, file := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     strings.TrimPrefix(file.absolutePath, "/"),
			Typeflag: tar.TypeReg,
			Mode:     0o600,
			Size:     int64(len(file.body)),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(file.body); err != nil {
			return err
		}
	}
	return tw.Close()
}

func (f *fakeRuntime) nextCreated() string {
	f.seq++
	return fmt.Sprintf("fake-created-%d", f.seq)
}

var _ Runtime = (*fakeRuntime)(nil)

func (f *fakeRuntime) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeRuntime) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeRuntime) callIndex(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, c := range f.calls {
		if c == s {
			return i
		}
	}
	return -1
}

func (f *fakeRuntime) checkCtx(ctx context.Context) error { return ctx.Err() }

func (f *fakeRuntime) CreateVolume(ctx context.Context, name string, _ int64, labels []Label) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("create-volume %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onCreateVolume != nil {
		if err := f.onCreateVolume(name); err != nil {
			return err
		}
	}
	if _, dup := f.vols[name]; dup {
		return fmt.Errorf("volume %q already exists", name)
	}
	f.vols[name] = &fakeVol{labels: labels, created: f.nextCreated()}
	if f.createVolumeThenFail {
		return fmt.Errorf("create of volume %q reported failure after the volume was made", name)
	}
	return nil
}

func (f *fakeRuntime) DeleteVolume(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("delete-volume %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onDeleteVolume != nil {
		skip, err := f.onDeleteVolume(name)
		if err != nil || skip {
			return err
		}
	}
	if _, ok := f.vols[name]; !ok {
		return fmt.Errorf("volume %q not found", name)
	}
	delete(f.vols, name)
	return nil
}

func (f *fakeRuntime) ListVolumes(ctx context.Context) ([]VolumeSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list-volumes")
	if err := f.checkCtx(ctx); err != nil {
		return nil, err
	}
	out := make([]VolumeSummary, 0, len(f.vols))
	for name, v := range f.vols {
		out = append(out, VolumeSummary{Name: name, Labels: v.labels, LabelsObserved: true, CreationDate: v.created})
	}
	if f.onListVolumes != nil {
		return f.onListVolumes(out)
	}
	return out, nil
}

func (f *fakeRuntime) InspectVolume(ctx context.Context, name string) (VolumeSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inspect-volume %s", name)
	if err := f.checkCtx(ctx); err != nil {
		return VolumeSummary{}, err
	}
	v, ok := f.vols[name]
	var sum VolumeSummary
	if ok {
		sum = VolumeSummary{Name: name, Labels: v.labels, LabelsObserved: true, CreationDate: v.created}
	}
	if f.onInspectVolume != nil {
		return f.onInspectVolume(name, sum)
	}
	if !ok {
		return VolumeSummary{}, fmt.Errorf("volume %q not found", name)
	}
	return sum, nil
}

func (f *fakeRuntime) CreateContainer(ctx context.Context, spec ContainerSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("create-container %s", spec.Name)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onCreateContainer != nil {
		if err := f.onCreateContainer(spec); err != nil {
			return err
		}
	}
	if err := spec.Size.Validate(); err != nil {
		return fmt.Errorf("refusing to create container %q: %w", spec.Name, err)
	}
	for _, m := range spec.Mounts {
		if m.Type != MountVolume {
			return fmt.Errorf("container %q rejects non-volume mount type %q at %q", spec.Name, m.Type, m.Target)
		}
	}
	if _, dup := f.ctrs[spec.Name]; dup {
		return fmt.Errorf("container %q already exists", spec.Name)
	}
	f.ctrs[spec.Name] = &fakeCtr{spec: spec, created: f.nextCreated()}
	if f.createThenFail == spec.Name {
		if f.afterAmbiguousContainerCreate != nil {
			f.afterAmbiguousContainerCreate()
		}
		return fmt.Errorf("create of %q reported failure after the container was made", spec.Name)
	}
	return nil
}

func (f *fakeRuntime) StartContainer(ctx context.Context, id string) error {
	f.mu.Lock()
	f.record("start-container %s", id)
	if err := f.checkCtx(ctx); err != nil {
		f.mu.Unlock()
		return err
	}
	if f.blockStart == id {
		f.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	defer f.mu.Unlock()
	if f.onStart != nil {
		if err := f.onStart(id); err != nil {
			return err
		}
	}
	c, ok := f.ctrs[id]
	if !ok {
		return fmt.Errorf("container %q not found", id)
	}
	c.started = true
	if strings.HasSuffix(id, "-cfg-seed") {
		if volume, ok := c.rwVolume(); ok {
			if c.spec.Mounts[0].Target == claudeConfigRootVolumeTarget {
				f.stateManifest[volume] = stateManifestConfigRoot
			} else {
				f.stateManifest[volume] = stateManifestEmpty
			}
		}
	}
	return nil
}

func (f *fakeRuntime) StopContainer(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("stop-container %s", id)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onStop != nil {
		if err := f.onStop(id); err != nil {
			return err
		}
	}
	c, ok := f.ctrs[id]
	if !ok {
		return fmt.Errorf("container %q not found", id)
	}
	c.stopped = true
	return nil
}

func (f *fakeRuntime) state(c *fakeCtr, name string) ContainerState {
	if !c.started || c.stopped {
		return StateStopped
	}
	running := 1
	if n, ok := f.runningInspects[name]; ok {
		running = n
	}
	if c.inspects > running {
		return StateStopped
	}
	return StateRunning
}

func (f *fakeRuntime) Inspect(ctx context.Context, id string) (InspectReport, error) {
	f.mu.Lock()
	f.record("inspect %s", id)
	if err := f.checkCtx(ctx); err != nil {
		f.mu.Unlock()
		return InspectReport{}, err
	}
	c, ok := f.ctrs[id]
	if !ok {
		f.mu.Unlock()
		return InspectReport{}, fmt.Errorf("container %q not found", id)
	}
	block := f.blockInspect == id && c.started
	if block {
		f.mu.Unlock()
		<-ctx.Done()
		return InspectReport{}, ctx.Err()
	}
	defer f.mu.Unlock()
	if c.started && !c.stopped {
		c.inspects++
	}
	rep := InspectReport{
		ID:                      id,
		Command:                 append([]string(nil), c.spec.Command...),
		WorkingDirectory:        "/",
		State:                   f.state(c, id),
		CreationDate:            c.created,
		AllowlistFieldsObserved: true,
		Mounts:                  append([]Mount(nil), c.spec.Mounts...),
		Env:                     append([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}, c.spec.Env...),
		Labels:                  append([]Label(nil), c.spec.Labels...),
		LabelsObserved:          true,
		NetworksObserved:        true,
		CPUs:                    c.spec.Size.CPUs,
		MemoryBytes:             int64(c.spec.Size.MemoryMiB) << 20,
		ResourcesObserved:       true,
	}
	if c.spec.Network != "" {
		rep.Networks = []string{c.spec.Network}
	} else if !c.spec.NetworkDisabled {
		rep.Networks = []string{"default"}
	}
	rep.NetworkAttachmentCount = len(rep.Networks)
	rep.ImageReference = c.spec.Image
	if f.onInspect != nil {
		return f.onInspect(id, rep)
	}
	return rep, nil
}

func (f *fakeRuntime) BootLog(ctx context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bootLogReads = append(f.bootLogReads, id)
	if err := f.checkCtx(ctx); err != nil {
		return nil, err
	}
	if f.bootLogErr != nil {
		return nil, f.bootLogErr
	}
	if _, ok := f.ctrs[id]; !ok {
		return nil, fmt.Errorf("container %q not found", id)
	}
	return f.bootLogs[id], nil
}

func (f *fakeRuntime) DeleteContainer(ctx context.Context, id string) error {
	f.mu.Lock()
	f.record("delete-container %s", id)
	block := f.blockDelete == id
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onDeleteContainer != nil {
		skip, err := f.onDeleteContainer(id)
		if err != nil || skip {
			return err
		}
	}
	c, ok := f.ctrs[id]
	if !ok {
		return fmt.Errorf("container %q not found", id)
	}
	if f.state(c, id) == StateRunning {
		return fmt.Errorf("container %q is running", id)
	}
	delete(f.ctrs, id)
	delete(f.staged, id)
	return nil
}

func (f *fakeRuntime) ListContainers(ctx context.Context) ([]ContainerSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list-containers")
	if err := f.checkCtx(ctx); err != nil {
		return nil, err
	}
	out := make([]ContainerSummary, 0, len(f.ctrs))
	for name, c := range f.ctrs {
		out = append(out, ContainerSummary{
			ID: name, State: f.state(c, name), Labels: append([]Label(nil), c.spec.Labels...), LabelsObserved: true,
			CreationDate: c.created,
		})
	}
	if f.onListContainers != nil {
		return f.onListContainers(out)
	}
	return out, nil
}

func (f *fakeRuntime) CopyIntoContainer(ctx context.Context, id, hostDir, targetDir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("copy %s %s %s", id, hostDir, targetDir)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onCopyIntoContainer != nil {
		if err := f.onCopyIntoContainer(id, hostDir, targetDir); err != nil {
			return err
		}
	}
	c, ok := f.ctrs[id]
	if !ok {
		return fmt.Errorf("container %q not found", id)
	}
	if !c.started || c.stopped {
		return fmt.Errorf("invalidState: container %q is not running", id)
	}
	f.copies = append(f.copies, fakeCopy{id: id, hostDir: hostDir, targetDir: targetDir})
	if c.mountShadows(targetDir) || f.copySeedsNothing {
		return nil
	}

	if _, staged := f.staged[id]; !staged {
		f.staged[id] = hostDir
		return nil
	}
	src, ok := f.staged[id]
	if !ok {
		return nil
	}
	vol, ok := f.ctrs[id].rwVolume()
	if !ok {
		return nil
	}
	if c.spec.Mounts[0].Target == codexReviewSnapshotSeedTarget {
		files := map[string][]byte{}
		entries, dirErr := os.ReadDir(src)
		if dirErr == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					files[entry.Name()+"/"] = nil
					continue
				}
				body, readErr := os.ReadFile(filepath.Join(src, entry.Name())) //nolint:gosec // test fixture path
				if readErr == nil {
					files[entry.Name()] = append([]byte(nil), body...)
				}
			}
		}
		f.snapshotFiles[vol] = files
		return nil
	}
	if c.spec.Mounts[0].Target == inputVolumeTarget {
		f.inputListing[vol] = inputListingOfArchive(f.t, filepath.Join(src, inputArchiveName))
		return nil
	}
	if c.spec.Mounts[0].Target == promptVolumeTarget {
		body, err := os.ReadFile(filepath.Join(src, "prompt.txt")) //nolint:gosec // test-owned snapshot
		if err == nil {
			f.promptState[vol] = bytes.Clone(body)
		}
		return nil
	}
	head, err := os.ReadFile(filepath.Join(src, ".git", "HEAD")) //nolint:gosec // test fixture path
	if err != nil {
		body, readErr := os.ReadFile(filepath.Join(src, instructionFileName)) //nolint:gosec // test fixture path
		switch {
		case readErr == nil:
			f.instructionState[vol] = make([]byte, len(body))
			copy(f.instructionState[vol], body)
		case errors.Is(readErr, os.ErrNotExist):
			f.instructionState[vol] = nil
		}
		return nil
	}
	f.volBase[vol] = strings.TrimSpace(string(head))
	f.volTree[vol] = digestOfDir(f.t, src)
	f.volAgents[vol] = agentsEntryOfDir(src)
	return nil
}

func inputListingOfArchive(t *testing.T, path string) []string {
	t.Helper()
	archive, err := os.Open(path) //nolint:gosec // test-owned snapshot
	if err != nil {
		t.Fatalf("open staged input archive: %v", err)
	}
	defer archive.Close() //nolint:errcheck // read-only test fixture
	lines := []string{"d ."}
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return lines
		}
		if err != nil {
			t.Fatalf("read staged input archive: %v", err)
		}
		name := "./" + strings.TrimSuffix(hdr.Name, "/")
		switch hdr.Typeflag {
		case tar.TypeDir:
			lines = append(lines, "d "+name)
		case tar.TypeReg:
			hash := sha256.New()
			if _, err := io.Copy(hash, tr); err != nil { //nolint:gosec // archive the test's own gate staged
				t.Fatalf("read staged input %s: %v", hdr.Name, err)
			}
			lines = append(lines, fmt.Sprintf("f %x %s", hash.Sum(nil), name))
		default:
			lines = append(lines, "x "+name)
		}
	}
}

func agentsEntryOfDir(root string) string {
	info, err := os.Lstat(filepath.Join(root, ".agents"))
	switch {
	case err != nil:
		return codexWorkspaceAgentsAbsent
	case info.Mode()&fs.ModeSymlink != 0 || !info.IsDir():
		return "other"
	default:
		return codexWorkspaceAgentsDir
	}
}

func digestOfDir(t *testing.T, root string) string {
	t.Helper()
	var lines, execPaths, dirPaths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		if d.IsDir() {
			dirPaths = append(dirPaths, findPath(rel))
			return nil
		}
		sum, sumErr := fileSHA256(p)
		if sumErr != nil {
			return sumErr
		}
		lines = append(lines, sum+"  ./"+filepath.ToSlash(rel))
		fi, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if fi.Mode().Perm()&0o100 != 0 {
			execPaths = append(execPaths, "./"+filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("digest fixture tree %s: %v", root, err)
	}
	return treeDigest(lines, execPaths, dirPaths)
}

func (f *fakeRuntime) ExportRootFS(ctx context.Context, id string, dest io.Writer, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("export %s", id)
	if err := f.checkCtx(ctx); err != nil {
		return err
	}
	if f.onExport != nil {
		if err := f.onExport(id, dest); err != nil {
			return err
		}
	}
	c, ok := f.ctrs[id]
	if !ok {
		return fmt.Errorf("container %q not found", id)
	}
	if vol, isObserver := c.observedVolume(f.baseProofPath); isObserver {
		proof := baseProofForAbsentGitDir(c.ownershipToken())
		if sha, seeded := f.volBase[vol]; seeded {
			proof = baseProofFor(c.ownershipToken(), sha, f.volTree[vol])
		}
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, f.baseProofPath, proof)
	}
	if vol, isObserver := c.observedVolume(codexWorkspaceProofPath); isObserver {
		proof := baseProofForAbsentGitDir(c.ownershipToken())
		if sha, seeded := f.volBase[vol]; seeded {
			proof = baseProofFor(c.ownershipToken(), sha, f.volTree[vol])
		}
		entry := f.volAgents[vol]
		if entry == "" {
			entry = codexWorkspaceAgentsAbsent
		}
		proof = append(proof, fmt.Sprintf("%s=%s\n", codexWorkspaceAgentsKey, entry)...)
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, codexWorkspaceProofPath, proof)
	}
	if _, isShadowObserver := c.observedVolume(codexShadowProofPath); isShadowObserver {
		proof := []byte(fmt.Sprintf(
			"nonce=%s\nempty=yes\ntree=%s\n", c.ownershipToken(), emptyCodexShadowDigest,
		))
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, codexShadowProofPath, proof)
	}
	if vol, isSnapshotObserver := c.observedVolume(codexReviewSnapshotProofPath); isSnapshotObserver {
		proof := snapshotProofFor(c.ownershipToken(), f.snapshotFiles[vol])
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, codexReviewSnapshotProofPath, proof)
	}
	if vol, isCredObserver := c.observedVolume(f.credProofPath); isCredObserver {
		proof := credProofFor(c.ownershipToken(), credStateDigest(f.credState[vol]))
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		copyPath := f.credProofPath + ".token"
		if body, ok := f.credTokenCopy[vol]; ok && strings.Contains(strings.Join(c.spec.Command, " "), copyPath) {
			return writeFilesTar(dest, tarFile{f.credProofPath, proof}, tarFile{copyPath, body})
		}
		return writeProofTar(dest, f.credProofPath, proof)
	}
	if vol, isInstructionObserver := c.observedVolume(instructionProofPath); isInstructionObserver {
		body, seeded := f.instructionState[vol]
		proof := instructionProofFor(c.ownershipToken(), body, seeded)
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, instructionProofPath, proof)
	}
	if vol, isStateObserver := c.observedVolume(stateProofPath); isStateObserver {
		if c.spec.Mounts[0].Target == inputVolumeTarget {
			var proof []byte
			if lines, ok := f.inputListing[vol]; ok {
				sorted := slices.Sorted(slices.Values(lines))
				sum := sha256.Sum256([]byte(strings.Join(sorted, "\n") + "\n"))
				proof = fmt.Appendf(nil, "%s %x\n", c.ownershipToken(), sum)
			}
			if f.observerProof != nil {
				proof = f.observerProof(id, proof)
			}
			return writeProofTar(dest, stateProofPath, proof)
		}
		if c.spec.Mounts[0].Target == promptVolumeTarget {
			var proof []byte
			if body, ok := f.promptState[vol]; ok {
				sum := sha256.Sum256(body)
				proof = fmt.Appendf(nil, "%s %x\n", c.ownershipToken(), sum)
			}
			if f.observerProof != nil {
				proof = f.observerProof(id, proof)
			}
			return writeProofTar(dest, stateProofPath, proof)
		}
		kind := stateManifestEmpty
		for _, arg := range c.spec.Command {
			if strings.Contains(arg, "'config_root'") {
				kind = stateManifestConfigRoot
			}
		}
		valid := kind == stateManifestEmpty
		if kind == stateManifestConfigRoot {
			valid = f.stateManifest[vol] == stateManifestConfigRoot
		}
		proof := stateProofFor(c.ownershipToken(), kind, valid)
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		return writeProofTar(dest, stateProofPath, proof)
	}
	if _, isWriterObserver := c.observedVolume(f.writerOutcomeProofPath); isWriterObserver {
		proof := fmt.Appendf(nil, "%s %d\n", c.ownershipToken(), f.writerStatus)
		if f.observerProof != nil {
			proof = f.observerProof(id, proof)
		}
		if f.failureDescriptor == nil {
			return writeProofTar(dest, f.writerOutcomeProofPath, proof)
		}
		tw := tar.NewWriter(dest)
		for _, file := range []struct {
			name string
			body []byte
		}{
			{f.writerOutcomeProofPath, proof}, {failureDescriptorProof, f.failureDescriptor}, {failureTranscriptProof, f.failureTranscript},
		} {
			if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(file.name, "/"), Mode: 0o600, Size: int64(len(file.body)), Typeflag: tar.TypeReg}); err != nil {
				return err
			}
			if _, err := tw.Write(file.body); err != nil {
				return err
			}
		}
		return tw.Close()
	}
	tarPath := f.exportTarPath
	if override, ok := f.exportTarPathFor[id]; ok {
		tarPath = override
	}
	src, err := os.Open(tarPath) //nolint:gosec // archive path scripted by the test
	if err != nil {
		return err
	}
	defer src.Close() //nolint:errcheck // read-only test fixture
	_, err = io.Copy(dest, src)
	return err
}

func instructionProofFor(nonce string, body []byte, seeded bool) []byte {
	present, digest, contents := "no", "none", "dirty"
	if seeded {
		contents = "clean"
		if body != nil {
			sum := sha256.Sum256(body)
			present = "yes"
			digest = fmt.Sprintf("%x", sum)
		}
	}
	return []byte(fmt.Sprintf(
		"nonce=%s\npresent=%s\ndigest=%s\ncontents=%s\n",
		nonce, present, digest, contents,
	))
}

func stateProofFor(
	nonce string,
	kind stateManifestKind,
	valid bool,
) []byte {
	contents := "invalid"
	if valid {
		contents = "valid"
	}
	return fmt.Appendf(
		nil,
		"nonce=%s\nkind=%s\ncontents=%s\ndigest=%s\n",
		nonce,
		kind,
		contents,
		credStateDigest(string(kind)+":"+contents),
	)
}

func (f *fakeRuntime) Stats(ctx context.Context, id string) (ContainerStats, error) {
	f.mu.Lock()
	f.record("stats %s", id)
	hook := f.onStats
	f.mu.Unlock()
	if err := f.checkCtx(ctx); err != nil {
		return ContainerStats{}, err
	}
	if hook == nil {
		return ContainerStats{}, fmt.Errorf("stats of %q not scripted", id)
	}
	return hook(id)
}

func (f *fakeRuntime) ExecRead(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error) {
	f.mu.Lock()
	f.record("exec-read %s", id)
	hook := f.onExecRead
	f.mu.Unlock()
	if err := f.checkCtx(ctx); err != nil {
		return nil, err
	}
	if hook == nil {
		return nil, fmt.Errorf("exec read of %q not scripted", id)
	}
	return hook(ctx, id, argv, maxBytes)
}
