package macverify

import "io/fs"

const unsetID = -1

type Account struct {
	Name       string
	UID        int
	PrimaryGID int
	Home       string
	Shell      string
	Password   string
	Hidden     bool
}

type Group struct {
	Name    string
	GID     int
	Members []string
}

type FileKind string

const (
	FileMissing FileKind = "missing"
	FileDir     FileKind = "directory"
	FileRegular FileKind = "regular file"
	FileOther   FileKind = "other"
)

type FileInfo struct {
	Kind FileKind
	UID  int
	GID  int
	Mode fs.FileMode
}

type ServiceRun struct {
	Running      bool
	Runs         int
	LastExitCode int
}

type Host interface {
	Privileged() bool

	User(name string) (Account, bool, error)
	UserNameByID(uid int) (string, bool, error)
	UsersWithPrimaryGroup(gid int) ([]string, error)
	Group(name string) (Group, bool, error)
	GroupNameByID(gid int) (string, bool, error)
	CreateGroup(name string, gid int) error
	WriteUser(a Account) error
	DeleteUser(name string) error
	DeleteGroup(name string) error
	ReapUser(uid int) error
	ClearUserFlags(name, path string) error

	Stat(path string) (FileInfo, error)
	ReadFile(path string) ([]byte, error)
	ReadDir(path string) ([]string, error)
	WriteFile(path string, data []byte, uid, gid int, mode fs.FileMode) error
	Mkdir(path string, uid, gid int, mode fs.FileMode) error
	SetOwnerMode(path string, uid, gid int, mode fs.FileMode) error
	RemoveAll(path string) error
	RemoveEmptyDir(path string) (bool, error)

	CheckSudoers(content []byte) error

	ServiceLoaded(label string) (bool, error)
	BootstrapService(plistPath string) error
	ServiceRunState(label string) (ServiceRun, error)
	BootoutService(label string) error

	AnchorRules(anchor string) ([]string, error)
	LoadAnchor(anchor, path string) error
	FlushAnchor(anchor string) error
	PacketFilterEnabled() (bool, error)
	EnablePacketFilter() error
}
