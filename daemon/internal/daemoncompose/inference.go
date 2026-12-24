package daemoncompose

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

const maxJudgmentPromptBytes = 32 << 10

type JudgmentConfig struct {
	CLI                     claudeinference.Config `json:"cli"`
	PublicationAuthorPrompt string                 `json:"publication_author_prompt"`
	ExpectedDigest          string                 `json:"-"`
}

func ReadJudgmentPrompt(path string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: deployment-owned operator config path, read once at startup.
	if err != nil {
		return nil, errors.New("judgment publication-author prompt file is unavailable")
	}
	if len(data) == 0 {
		return nil, errors.New("judgment publication-author prompt file is empty")
	}
	if len(data) > maxJudgmentPromptBytes {
		return nil, errors.New("judgment publication-author prompt file exceeds the size limit")
	}
	return data, nil
}

func (cfg JudgmentConfig) withDigest() (JudgmentConfig, error) {
	cfg.ExpectedDigest = ""
	_, digest, err := ComposeJudgments(cfg)
	if err != nil {
		return JudgmentConfig{}, err
	}
	cfg.ExpectedDigest = digest
	return cfg, nil
}

func composeRuntimeJudgments(cfg JudgmentConfig) (JudgmentRuntime, error) {
	expected := cfg.ExpectedDigest
	cfg.ExpectedDigest = ""
	if cfg != (JudgmentConfig{}) && !contentaddr.Valid(expected) {
		return JudgmentRuntime{}, errors.New("judgment startup requires a configuration digest")
	}
	runtime, actual, err := ComposeJudgments(cfg)
	if err != nil {
		return JudgmentRuntime{}, err
	}
	if actual != expected {
		return JudgmentRuntime{}, errors.New("judgment configuration changed after its digest was taken")
	}
	return runtime, nil
}

func composeProductionJudgments(stateDir string, cfg JudgmentConfig) (JudgmentRuntime, *inference.TaskJudgments, error) {
	runtime, err := composeRuntimeJudgments(cfg)
	if err != nil {
		return JudgmentRuntime{}, nil, fmt.Errorf("compose subscription judgments: %w", err)
	}
	owned, err := inference.NewTaskJudgments(filepath.Join(stateDir, "task-judgments"), runtime.Driver)
	if err != nil {
		return JudgmentRuntime{}, nil, err
	}
	if runtime.Driver != nil {
		runtime.Driver = owned
	}
	return runtime, owned, nil
}

func ComposeJudgments(cfg JudgmentConfig) (JudgmentRuntime, string, error) {
	if cfg == (JudgmentConfig{}) {
		return JudgmentRuntime{}, "", nil
	}
	var authorPrompt []byte
	authorPromptDigest := ""
	if cfg.PublicationAuthorPrompt != "" {
		prompt, err := ReadJudgmentPrompt(cfg.PublicationAuthorPrompt)
		if err != nil {
			return JudgmentRuntime{}, "", err
		}
		authorPrompt = prompt
		authorPromptDigest = contentaddr.Sum(authorPrompt)
	}
	driver, err := claudeinference.New(cfg.CLI)
	if err != nil {
		return JudgmentRuntime{}, "", err
	}
	receipt, _ := json.Marshal(struct {
		Protocol                      string
		Config                        JudgmentConfig
		PublicationAuthorPromptDigest string
	}{claudeinference.Protocol, cfg, authorPromptDigest})
	return JudgmentRuntime{Driver: driver, AuthorPrompt: authorPrompt}, contentaddr.Sum(receipt), nil
}
