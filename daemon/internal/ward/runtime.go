package ward

import (
	"context"
	"io"
)

type MountType string

const (
	MountVolume MountType = "volume"
	MountBind   MountType = "bind"
)

var AllMountTypes = []MountType{MountVolume}

func (m MountType) valid() bool {
	switch m {
	case MountVolume:
		return true
	default:
		return false
	}
}

type ContainerState string

const (
	StateRunning ContainerState = "running"
	StateStopped ContainerState = "stopped"
)

var AllContainerStates = []ContainerState{StateRunning, StateStopped}

func (s ContainerState) valid() bool {
	switch s {
	case StateRunning, StateStopped:
		return true
	default:
		return false
	}
}

type Mount struct {
	Type           MountType `json:"type"`
	Source         string    `json:"source"`
	Target         string    `json:"target"`
	ReadOnly       bool      `json:"read_only"`
	AccessConflict bool      `json:"-"`
}

type Label struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ContainerSpec struct {
	Name            string        `json:"name"`
	Image           string        `json:"image"`
	Command         []string      `json:"command"`
	Env             []string      `json:"env"`
	Mounts          []Mount       `json:"mounts"`
	Labels          []Label       `json:"labels"`
	Network         string        `json:"network,omitempty"`
	NetworkDisabled bool          `json:"network_disabled"`
	Size            ContainerSize `json:"size"`
	Terminal        bool          `json:"terminal,omitempty"`
}

type InspectReport struct {
	ID                      string
	ImageReference          string
	Command                 []string
	WorkingDirectory        string
	State                   ContainerState
	CreationDate            string
	AllowlistFieldsObserved bool
	Mounts                  []Mount
	Env                     []string
	SSH                     bool
	PublishedSockets        []string
	PublishedPorts          []string
	Networks                []string
	NetworkAttachmentCount  int
	NetworksObserved        bool
	Labels                  []Label
	LabelsObserved          bool
	CPUs                    int
	MemoryBytes             int64
	ResourcesObserved       bool
	Terminal                bool
	TerminalObserved        bool
}

type AttachedRuntime interface {
	Runtime
	StartAttached(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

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

type NetworkSummary struct {
	Name           string
	Mode           NetworkMode
	Labels         []Label
	LabelsObserved bool
	CreationDate   string
}

type NetworkReport struct {
	NetworkSummary
	IPv4Gateway string
	IPv4Subnet  string
}

type VolumeSummary struct {
	Name           string
	Labels         []Label
	LabelsObserved bool
	CreationDate   string
}

type ContainerSummary struct {
	ID             string
	State          ContainerState
	Labels         []Label
	LabelsObserved bool
	CreationDate   string
}

type ContainerStats struct {
	ID                  string
	MemoryUsageBytes    uint64
	MemoryLimitBytes    uint64
	BlockReadBytes      uint64
	CPUUsageUsec        uint64
	MemoryUsageObserved bool
	MemoryLimitObserved bool
	BlockReadObserved   bool
	CPUUsageObserved    bool
}

type Runtime interface {
	CreateNetwork(ctx context.Context, name string, labels []Label) error
	DeleteNetwork(ctx context.Context, name string) error
	ListNetworks(ctx context.Context) ([]NetworkSummary, error)
	InspectNetwork(ctx context.Context, name string) (NetworkReport, error)
	CreateVolume(ctx context.Context, name string, sizeMB int64, labels []Label) error
	DeleteVolume(ctx context.Context, name string) error
	ListVolumes(ctx context.Context) ([]VolumeSummary, error)
	InspectVolume(ctx context.Context, name string) (VolumeSummary, error)
	CreateContainer(ctx context.Context, spec ContainerSpec) error
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (InspectReport, error)
	BootLog(ctx context.Context, id string) ([]byte, error)
	Stats(ctx context.Context, id string) (ContainerStats, error)
	DeleteContainer(ctx context.Context, id string) error
	ListContainers(ctx context.Context) ([]ContainerSummary, error)
	ExportRootFS(ctx context.Context, id string, dest io.Writer, maxBytes int64) error
	CopyIntoContainer(ctx context.Context, id, hostDir, targetDir string) error
	ExecRead(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error)
}
