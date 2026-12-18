package codex

import (
	"fmt"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

const sandboxOff = "danger-full-access"

func CordonReviewArgs(model, effort, checkout, schema string) ([]string, error) {
	if err := reviewjournal.ValidateCodexReviewModelConfiguration(model, effort); err != nil {
		return nil, err
	}
	for _, path := range []string{checkout, schema} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, fmt.Errorf("codex review path %q is not clean and absolute", path)
		}
	}
	args := []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", sandboxOff, "-C", checkout,
		"-m", model, "-c", `model_reasoning_effort="` + effort + `"`,
		"-c", "project_doc_max_bytes=0", "--ignore-user-config", "--ignore-rules",
		"--disable", "apps", "-c", `web_search="disabled"`, "-c", "skills.include_instructions=false",
		"--output-schema", schema,
	}
	return args, cordon.CheckCodexArgs(args)
}

func CordonWriteArgs(model, effort string) ([]string, error) {
	if err := reviewjournal.ValidateCodexReviewModelConfiguration(model, effort); err != nil {
		return nil, err
	}
	args := []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", sandboxOff,
		"-m", model, "-c", `model_reasoning_effort="` + effort + `"`,
		"--ignore-user-config", "--ignore-rules",
	}
	return args, cordon.CheckCodexArgs(args)
}
