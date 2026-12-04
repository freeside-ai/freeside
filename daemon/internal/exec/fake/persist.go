package fake

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	stageStateFile  = "stage_state.json"
	reviewStateFile = "review_state.json"
)

type stageState struct {
	Scripts   map[domain.InvocationID]StageScript      `json:"scripts"`
	Committed map[domain.InvocationID]exec.StageResult `json:"committed"`
	Intents   map[domain.InvocationID]exec.StartSpec   `json:"intents"`
}

type reviewState struct {
	Scripts   map[domain.InvocationID]ReviewScript       `json:"scripts"`
	Committed map[domain.InvocationID]exec.ReviewResult  `json:"committed"`
	Failed    map[domain.InvocationID]bool               `json:"failed"`
	Rejected  map[domain.InvocationID]bool               `json:"rejected"`
	Intents   map[domain.InvocationID]exec.ReviewRequest `json:"intents"`
}

func loadStageState(dir string) (stageState, error) {
	st := stageState{}
	if err := loadState(dir, stageStateFile, &st, false); err != nil {
		return stageState{}, err
	}
	if st.Scripts == nil {
		st.Scripts = map[domain.InvocationID]StageScript{}
	}
	if st.Committed == nil {
		st.Committed = map[domain.InvocationID]exec.StageResult{}
	}
	if st.Intents == nil {
		st.Intents = map[domain.InvocationID]exec.StartSpec{}
	}
	return st, nil
}

func loadReviewState(dir string) (reviewState, error) {
	st := reviewState{}
	if err := loadState(dir, reviewStateFile, &st, true); err != nil {
		return reviewState{}, err
	}
	if st.Scripts == nil {
		st.Scripts = map[domain.InvocationID]ReviewScript{}
	}
	if st.Committed == nil {
		st.Committed = map[domain.InvocationID]exec.ReviewResult{}
	}
	if st.Failed == nil {
		st.Failed = map[domain.InvocationID]bool{}
	}
	if st.Rejected == nil {
		st.Rejected = map[domain.InvocationID]bool{}
	}
	if st.Intents == nil {
		st.Intents = map[domain.InvocationID]exec.ReviewRequest{}
	}
	return st, nil
}

func loadState(dir, name string, v any, strict bool) error {
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path) //nolint:gosec // path is a caller-controlled fixture/daemon dir
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("fake: read state %s: %w", path, err)
	}
	decode := json.Unmarshal
	if strict {
		decode = func(b []byte, v any) error {
			return strictjson.Decode(b, v, strictjson.TolerateInvalidUTF8, strictjson.NoLimit)
		}
	}
	if err := decode(b, v); err != nil {
		return fmt.Errorf("fake: parse state %s: %w", path, err)
	}
	return nil
}

func atomicWrite(dir, name string, v any) error {
	if err := makeStateDirectory(dir); err != nil {
		return fmt.Errorf("fake: create state dir %s: %w", dir, err)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("fake: marshal %s: %w", name, err)
	}
	b = append(b, '\n')

	if err := atomicfile.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		return fmt.Errorf("fake: persist %s: %w", name, err)
	}
	return nil
}

func makeStateDirectory(path string) error {
	return makeStateDirectoryWithSync(path, atomicfile.SyncDir)
}

func makeStateDirectoryWithSync(path string, syncDir func(string) error) error {
	var missing []string
	var existing string
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", current)
			}
			existing = current
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		if parent := filepath.Dir(current); parent == current {
			return fmt.Errorf("no existing ancestor for %s", path)
		}
	}
	if err := syncDir(filepath.Dir(existing)); err != nil {
		return err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o750); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, statErr := os.Stat(missing[i])
			if statErr != nil {
				return statErr
			}
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", missing[i])
			}
		}
		if err := syncDir(filepath.Dir(missing[i])); err != nil {
			return err
		}
	}
	return nil
}
