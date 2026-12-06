package cordon

import (
	"path/filepath"
	"slices"
)

func LaunchPath(agentCLIDir, home string) []string {
	dirs := []string{
		agentCLIDir,
		"/opt/homebrew/bin",
		"/opt/homebrew/opt/rustup/bin",
		filepath.Join(home, ".cargo", "bin"),
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "share", "mise", "shims"),
		"/usr/bin", "/bin", "/usr/sbin", "/sbin",
	}
	var path []string
	for _, dir := range dirs {
		if !slices.Contains(path, dir) {
			path = append(path, dir)
		}
	}
	return path
}
