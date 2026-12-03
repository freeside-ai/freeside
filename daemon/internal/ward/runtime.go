package ward

import (
	"context"
	"io"
)

// MountType is the kind of a container mount as the runtime reports it. Only
// named volumes are ever allowed by the gate; every other kind (a host bind,
// or any kind this vocabulary does not know) fails verification, so an
// unknown runtime mount kind fails closed. The zero value "" is invalid by
// design.
type MountType string

const (
	// MountVolume is a named volume managed by the container runtime. It is the
	// only mount kind the gate ever allows.
	MountVolume MountType = "volume"
	// MountBind is a host path bind (virtiofs on Apple container). It is no
	// longer a valid gate mount: Apple container 1.1.0 rejects single-file bind
	// sources, so the Codex review topology moved its two files onto a
	// read-only named volume (#591), and no ward role emits a bind. The constant
	// remains only so a runtime that reports a bind decodes to this value and
	// fails valid() closed, and so the conformance and runtime layers can refuse
	// it by name as defense in depth.
	MountBind MountType = "bind"
)

// AllMountTypes lists every valid MountType; it drives table-driven tests
// and is the single place a new mount type is registered. MountBind is
// deliberately absent: it is a reject-only decode target, never a valid mount.
var AllMountTypes = []MountType{MountVolume}

func (m MountType) valid() bool {
	switch m {
	case MountVolume:
		return true
	default:
		return false
	}
}

// ContainerState is a container's observed lifecycle state. The gate treats
// exactly StateStopped as proof the VM is gone (spike: a stopped writer
// releases its volume attachment); any other value, known or not, is "not
// stopped", so an unknown state fails closed into a timeout. The zero value
// "" is invalid by design.
type ContainerState string

const (
	// StateRunning: the container's VM is live.
	StateRunning ContainerState = "running"
	// StateStopped: no VM holds the container's attachments. Apple container
	// reports created-but-never-started containers as stopped too; both mean
	// no live VM.
	StateStopped ContainerState = "stopped"
)

// AllContainerStates lists every valid ContainerState; it drives
// table-driven tests and is the single place a new state is registered.
var AllContainerStates = []ContainerState{StateRunning, StateStopped}

func (s ContainerState) valid() bool {
	switch s {
	case StateRunning, StateStopped:
		return true
	default:
		return false
	}
}

// Mount is one container mount, in both the specs the gate generates and the
// reports the runtime returns. Source is the volume name for MountVolume and
// the host path for MountBind.
type Mount struct {
	Type     MountType `json:"type"`
	Source   string    `json:"source"`
	Target   string    `json:"target"`
	ReadOnly bool      `json:"read_only"`
	// AccessConflict marks a decoded inspect mount whose options claimed both
	// ro and rw: contradictory evidence that proves neither access. It is never
	// set on a gate-generated spec, so a conflicting realized mount cannot match
	// the clean spec under sameMounts, and the exporter allowlist rejects it
	// explicitly. Decode-time evidence, not part of the seam contract, so it is
	// unserialized and stays out of the spec goldens.
	AccessConflict bool `json:"-"`
}

// Label is one metadata label on a container or volume. A slice of labels,
// sorted by key, stands in for a map so generated specs stay deterministic
// and golden-pinnable.
type Label struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ContainerSpec is the gate-generated creation request for a container. It
// deliberately cannot express SSH forwarding, published sockets or ports, or
// host binds beyond Mounts: what the vocabulary cannot say, the runtime is
// never asked for (checks 2 and 4 then verify the runtime didn't add any).
type ContainerSpec struct {
	Name            string   `json:"name"`
	Image           string   `json:"image"`
	Command         []string `json:"command"`
	Env             []string `json:"env"`
	Mounts          []Mount  `json:"mounts"`
	Labels          []Label  `json:"labels"`
	Network         string   `json:"network,omitempty"`
	NetworkDisabled bool     `json:"network_disabled"`
	// Size is the declared CPU cap and memory limit; the runtime refuses a
	// spec without one.
	Size ContainerSize `json:"size"`
	// Terminal gives the init process a pseudo-terminal, for a guest whose
	// operator types into it through AttachedRuntime.StartAttached. Only the
	// Antigravity sign-in guest sets it; omitempty keeps every other role's
	// spec golden unchanged.
	Terminal bool `json:"terminal,omitempty"`
}

// InspectReport is the runtime's observed configuration and state for one
// container; checks 1-4 consume it to approve writer/exporter topology and
// observe stopped state.
type InspectReport struct {
	ID string
	// ImageReference is the runtime's full image reference, carrying the
	// pinned @sha256 digest (e.g. "repo/name@sha256:..."). On Apple container
	// 1.1.0 an image pulled by a tag+digest reference is reported with the tag
	// dropped and the pinned digest kept; the descriptor's resolved digest is a
	// different, arch-dependent value and is deliberately not carried, since it
	// is unpredictable from the spec and is not the digest trust binds to.
	ImageReference   string
	Command          []string
	WorkingDirectory string
	State            ContainerState
	// CreationDate is the runtime's reported creation instant, used as an
	// opaque per-object identity fingerprint: two same-name observations with
	// different values are different objects. It is compared only for
	// equality, never parsed (parsing could normalize distinct raw values
	// into a false match). Empty means the runtime did not report it.
	CreationDate string
	// AllowlistFieldsObserved records whether inspect exposed every image,
	// process, environment, SSH, and publication field pre-start approval
	// consumes.
	AllowlistFieldsObserved bool
	// Mounts are the persistent mounts the runtime will realize. An
	// implementation maps unknown mount kinds to an invalid MountType rather
	// than dropping them, so verification sees and rejects them.
	Mounts []Mount
	// Env is the container's full process environment.
	Env []string
	// SSH reports whether SSH agent forwarding is configured.
	SSH bool
	// PublishedSockets and PublishedPorts list configured host publications.
	PublishedSockets []string
	PublishedPorts   []string
	// Networks is the exact configured runtime network attachment set.
	// NetworksObserved distinguishes an explicit empty array (the networkless
	// proof) from an omitted field that proves nothing.
	Networks               []string
	NetworkAttachmentCount int
	NetworksObserved       bool
	Labels                 []Label
	// LabelsObserved distinguishes an explicitly empty label set from an
	// omitted runtime field when inspect is used as ownership evidence.
	LabelsObserved bool
	// CPUs and MemoryBytes are the realized CPU cap and memory limit.
	// ResourcesObserved distinguishes reported values from omitted fields.
	CPUs              int
	MemoryBytes       int64
	ResourcesObserved bool
	// Terminal is whether the init process has a pseudo-terminal.
	// TerminalObserved distinguishes a reported false from an omitted field.
	Terminal         bool
	TerminalObserved bool
}

// AttachedRuntime is a Runtime that can start a created container with the
// caller's streams attached to its init process. It sits beside Runtime, not
// in it, so the many runtimes that never attach don't grow a method; only the
// Antigravity guests use it.
type AttachedRuntime interface {
	Runtime
	// StartAttached starts a created container, relays stdin to its init
	// process when stdin is non-nil, and relays its output to stdout and
	// stderr until it exits. A nil writer discards that stream. It returns
	// the init process's exit status; an error means no status was observed,
	// so the caller must not read one. When a stream is an *os.File the
	// runtime CLI receives the descriptor itself, so an operator's terminal
	// reaches the guest with no Freeside code reading what is typed.
	StartAttached(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

// NetworkMode is the runtime-observed reachability class of a managed
// network. The provider-only gate accepts only host_only; nat would restore
// unrestricted external egress. The zero value is invalid by design.
type NetworkMode string

const (
	NetworkHostOnly NetworkMode = "host_only"
	NetworkNAT      NetworkMode = "nat"
)

var AllNetworkModes = []NetworkMode{NetworkHostOnly, NetworkNAT}

func (m NetworkMode) valid() bool {
	switch m {
	case NetworkHostOnly, NetworkNAT:
		return true
	default:
		return false
	}
}

// NetworkSummary is the ownership evidence available from a complete runtime
// network listing.
type NetworkSummary struct {
	Name           string
	Mode           NetworkMode
	Labels         []Label
	LabelsObserved bool
	CreationDate   string
}

// NetworkReport adds the host gateway the daemon-side CONNECT proxy binds to.
type NetworkReport struct {
	NetworkSummary
	IPv4Gateway string
	IPv4Subnet  string
}

// VolumeSummary identifies one named volume and its labels.
type VolumeSummary struct {
	Name   string
	Labels []Label
	// LabelsObserved distinguishes an explicitly empty label set from an
	// omitted runtime field that cannot prove or disprove ownership.
	LabelsObserved bool
	// CreationDate has the same opaque-fingerprint meaning as on
	// InspectReport; empty means unobserved.
	CreationDate string
}

// ContainerSummary identifies one container in a full listing.
type ContainerSummary struct {
	ID     string
	State  ContainerState
	Labels []Label
	// LabelsObserved has the same trust-boundary meaning as on VolumeSummary.
	LabelsObserved bool
	// CreationDate has the same opaque-fingerprint meaning as on
	// InspectReport; empty means unobserved.
	CreationDate string
}

// Runtime is the seam between the gate and the container runtime. The real
// implementation (CLIRuntime) shells out to Apple container; tests script a
// fake. The gate trusts nothing a Runtime returns: every security-relevant
// answer is re-verified against the generated allowlist or the observed
// state, and a Runtime error always fails the gate closed.
//
// Destructive operations (StopContainer, DeleteContainer, DeleteVolume) are
// name-addressed: the runtime offers no immutable object identity and no
// conditional delete, so an implementation cannot prove the object it acts
// on is the one previously observed. The gate therefore never issues a
// destructive call without fresh same-object evidence (its unpredictable
// ownership label, with the CreationDate fingerprint vetoing replacements),
// and the residual
// window between that verification and the call is an accepted limitation
// recorded in the package documentation.
type Runtime interface {
	// CreateNetwork creates a host-only managed network.
	CreateNetwork(ctx context.Context, name string, labels []Label) error
	// DeleteNetwork deletes the named network.
	DeleteNetwork(ctx context.Context, name string) error
	// ListNetworks returns every managed network.
	ListNetworks(ctx context.Context) ([]NetworkSummary, error)
	// InspectNetwork returns the observed configuration and gateway of one
	// managed network.
	InspectNetwork(ctx context.Context, name string) (NetworkReport, error)
	// CreateVolume creates the named volume with the given size and labels.
	CreateVolume(ctx context.Context, name string, sizeMB int64, labels []Label) error
	// DeleteVolume deletes the named volume.
	DeleteVolume(ctx context.Context, name string) error
	// ListVolumes returns every volume the runtime knows.
	ListVolumes(ctx context.Context) ([]VolumeSummary, error)
	// InspectVolume returns the observed summary of one named volume. It is
	// the volume analogue of Inspect: a per-object observation for identity
	// and ownership evidence when the full listing is unavailable or a fresh
	// fingerprint is needed.
	InspectVolume(ctx context.Context, name string) (VolumeSummary, error)
	// CreateContainer creates (without starting) a container from spec.
	CreateContainer(ctx context.Context, spec ContainerSpec) error
	// StartContainer starts a created container.
	StartContainer(ctx context.Context, id string) error
	// StopContainer stops a running container. The gate never uses it on the
	// happy path (the writer must be observed to stop on its own); teardown
	// uses it to reap a hung container after the gate already failed.
	StopContainer(ctx context.Context, id string) error
	// Inspect returns the observed configuration and state of a container.
	Inspect(ctx context.Context, id string) (InspectReport, error)
	// BootLog returns a container's boot log, which carries the guest kernel's
	// messages (a memory-limit kill among them). Ward reads it only to name a
	// failure, never to grant anything.
	BootLog(ctx context.Context, id string) ([]byte, error)
	// DeleteContainer deletes a stopped container.
	DeleteContainer(ctx context.Context, id string) error
	// ListContainers returns every container the runtime knows, including
	// stopped ones (container list --all).
	ListContainers(ctx context.Context) ([]ContainerSummary, error)
	// ExportRootFS streams the stopped container's root filesystem as a tar
	// archive. The caller owns the Writer so it can enforce host-side limits
	// while bytes cross the Runtime boundary. maxBytes lets Runtime
	// implementations apply the same cap to internal materialization when
	// their underlying API exposes a sound mechanism for doing so.
	ExportRootFS(ctx context.Context, id string, dest io.Writer, maxBytes int64) error
	// CopyIntoContainer copies hostDir into the container's own root
	// filesystem at targetDir, which must not exist yet: the runtime creates
	// it as a copy of hostDir rather than nesting hostDir beneath it.
	//
	// This is the only host-to-guest data path besides argv and env, and it
	// widens nothing: it names an existing container the gate already
	// inspected and approved, so it cannot introduce a mount, a network, or a
	// process the allowlist never saw. Host binds stay refused everywhere.
	//
	// targetDir is a root-filesystem path and never a mount target. On Apple
	// container 1.1.0 a copy whose destination lies inside a mounted volume
	// writes nothing and still succeeds, so seeding a volume means copying to
	// the container's own filesystem and letting its gate-authored command
	// move the tree onto the mount.
	//
	// A nil return is not evidence the bytes arrived, for the same reason and
	// generally: the gate proves the result by observing it afterwards.
	CopyIntoContainer(ctx context.Context, id, hostDir, targetDir string) error
	// ExecRead runs argv as root in the running container id and returns its
	// stdout, refusing output past maxBytes rather than truncating it. It
	// adds no environment, mount, writable path, or network, attaches no
	// stdin or terminal, and returns no stderr, which can carry guest bytes.
	// Its only caller is the live transcript read (live_transcript.go),
	// whose argv is a fixed, gate-authored read of one root-only file; the
	// bytes it returns are untrusted.
	ExecRead(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error)
}
