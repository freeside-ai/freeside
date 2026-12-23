package inference

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type (
	taskOwnerKey struct{}
	taskOwner    struct {
		Task domain.TaskID `json:"task"`
		Run  domain.RunID  `json:"run"`
	}
)

func WithTaskOwner(ctx context.Context, task domain.TaskID, run domain.RunID) context.Context {
	return context.WithValue(ctx, taskOwnerKey{}, taskOwner{Task: task, Run: run})
}

type taskJudgmentRecord struct {
	Owner     taskOwner `json:"owner"`
	Site      string    `json:"site"`
	Joined    bool      `json:"joined"`
	Quiescent bool      `json:"quiescent"`
}

type TaskJudgments struct {
	root   string
	driver Driver
	mu     sync.Mutex
}

func NewTaskJudgments(root string, driver Driver) (*TaskJudgments, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("task judgments need an absolute ownership directory")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.Join(err, errors.New("task judgment root must be a private directory"))
	}
	return &TaskJudgments{root: root, driver: driver}, nil
}

func (j *TaskJudgments) Complete(ctx context.Context, req Request, secret Secret) (Response, error) {
	if j.driver == nil {
		return Response{}, errors.New("task judgments have no driver: judgments are off")
	}
	owner, bound := ctx.Value(taskOwnerKey{}).(taskOwner)
	if !bound {
		return j.driver.Complete(ctx, req, secret)
	}
	j.mu.Lock()
	registered := false
	defer func() {
		if !registered {
			j.mu.Unlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	recordID, err := newTaskJudgmentRecordID()
	if err != nil {
		return Response{}, err
	}
	dir := filepath.Join(j.root, judgmentKey(string(owner.Run)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Response{}, err
	}
	path := filepath.Join(dir, judgmentKey(recordID)+".json")
	entry := taskJudgmentRecord{Owner: owner, Site: req.SiteID}
	write := func() error {
		body, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		return atomicfile.WriteFile(path, body, 0o600)
	}
	if err := write(); err != nil {
		return Response{}, err
	}
	registered = true
	j.mu.Unlock()
	var response Response
	if proven, ok := j.driver.(interface {
		CompleteAndConfirm(context.Context, Request, Secret) (Response, bool, error)
	}); ok {
		response, entry.Quiescent, err = proven.CompleteAndConfirm(ctx, req, secret)
	} else {
		response, err = j.driver.Complete(ctx, req, secret)
	}
	entry.Joined = true
	return response, errors.Join(err, write())
}

func (j *TaskJudgments) ConfirmRun(ctx context.Context, task domain.TaskID, run domain.RunID) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(j.root, judgmentKey(string(run))))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(j.root, judgmentKey(string(run)), entry.Name()))
		var record taskJudgmentRecord
		if err != nil {
			return err
		}
		if err := json.Unmarshal(body, &record); err != nil {
			return err
		}
		if record.Owner.Task != task || record.Owner.Run != run || record.Site == "" || !record.Joined || !record.Quiescent {
			return errors.New("task judgment has no matching native-process quiescence proof")
		}
	}
	return nil
}

func newTaskJudgmentRecordID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("generate task judgment record id: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
}

func judgmentKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
