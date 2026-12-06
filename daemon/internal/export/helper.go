package export

const (
	HelperPath         = "/usr/local/bin/freeside-export"
	HelperWorkspaceDir = "/workspace"
	HelperHandoffDir   = "/handoff"
)

func HelperCommand() []string {
	return []string{HelperPath, "-workspace", HelperWorkspaceDir, "-out", HelperHandoffDir}
}
