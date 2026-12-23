package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	modelsPath        = "/backend-api/codex/models?client_version="
	maxProviderModels = 8 << 20
	maxModelSession   = 4 << 20
	maxVersionOutput  = 4 << 10
)

var (
	errModelProvider = errors.New("the Codex provider did not return its model list. Check connectivity and the subscription sign-in, then retry")
	errModelSession  = errors.New("the Codex CLI's model list session did not finish. Check the pinned CLI version and retry")
	clientVersion    = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,64}$`)
)

type ModelLister struct {
	CLI           string
	SHA256        string
	ScratchParent string
}

func (l ModelLister) Supported() bool { return UsageReader(l).Supported() }

func (l ModelLister) List(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string) (runnerio.ModelReport, error) {
	return l.list(ctx, snapshot, account, &modelRelay{})
}

func (l ModelLister) list(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string, relay *modelRelay) (runnerio.ModelReport, error) {
	var version, transcript []byte
	status := 0
	err := UsageReader(l).session(ctx, snapshot, account, &relay.usageRelay, relay, func(ctx context.Context, root string) error {
		if err := stageHome(root, &relay.usageRelay, snapshot, fmt.Sprintf("openai_base_url=%q\n", relay.url()+"/backend-api/codex")); err != nil {
			return err
		}
		output := procbound.NewTailBuffer(maxVersionOutput)
		cmd := usageCommand(ctx, root, relay.host, "--version")
		cmd.Stdout = output
		if procbound.Run(cmd, 0) != nil {
			return errUsageLaunch
		}
		version = output.Bytes()
		var err error
		transcript, status, err = runModelList(usageCommand(ctx, root, relay.host, "app-server"))
		return err
	})
	switch {
	case errors.Is(err, errUsageNetwork):
		return runnerio.ModelReport{}, errModelProvider
	case err != nil:
		return runnerio.ModelReport{}, err
	}
	return credential.DecodeCodexModelReport(transcript, version, status, runnerio.CodexAuthSubscription, snapshot.Reveal())
}

func runModelList(cmd *exec.Cmd) (transcript []byte, status int, err error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, 0, errUsageLaunch
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, errUsageLaunch
	}
	defer func() { _ = out.Close() }()
	if cmd.Start() != nil {
		return nil, 0, errUsageLaunch
	}
	defer procbound.Reap(cmd)
	transcript, err = modelListExchange(in, out)
	if err != nil {
		procbound.Reap(cmd)
	}
	_ = cmd.Wait()
	return transcript, cmd.ProcessState.ExitCode(), err
}

func modelListExchange(in io.WriteCloser, out io.Reader) ([]byte, error) {
	var transcript bytes.Buffer
	scanner := bufio.NewScanner(io.LimitReader(out, maxModelSession+1))
	scanner.Buffer(nil, maxModelSession)
	answer := func(id int) (cursor string, answered bool) {
		for scanner.Scan() {
			transcript.Write(scanner.Bytes())
			transcript.WriteByte('\n')
			var msg struct {
				ID     *int    `json:"id"`
				Method *string `json:"method"`
				Result struct {
					NextCursor *string `json:"nextCursor"`
				} `json:"result"`
			}
			if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Method != nil || msg.ID == nil || *msg.ID != id {
				continue
			}
			if msg.Result.NextCursor != nil {
				cursor = *msg.Result.NextCursor
			}
			return cursor, true
		}
		return "", false
	}
	if _, err := fmt.Fprintln(in, credential.CodexModelListInitialize); err != nil {
		return nil, errModelSession
	}
	if _, answered := answer(1); answered {
		if _, err := fmt.Fprintln(in, credential.CodexModelListInitialized); err != nil {
			return nil, errModelSession
		}
		cursor := ""
		for id := 2; id <= credential.CodexModelListMaxPages+1; id++ {
			request, err := modelListRequest(id, cursor)
			if err != nil {
				return nil, err
			}
			if _, err := fmt.Fprintln(in, request); err != nil {
				return nil, errModelSession
			}
			var answered bool
			if cursor, answered = answer(id); !answered || cursor == "" {
				break
			}
		}
	}
	if in.Close() != nil {
		return nil, errModelSession
	}
	answer(0)
	if scanner.Err() != nil || transcript.Len() > maxModelSession {
		return nil, errModelSession
	}
	return transcript.Bytes(), nil
}

func modelListRequest(id int, cursor string) (string, error) {
	params := map[string]any{"limit": credential.CodexModelListPageLimit}
	if cursor != "" {
		params["cursor"] = cursor
	}
	request, err := json.Marshal(map[string]any{"id": id, "method": "model/list", "params": params})
	return string(request), err
}

type modelRelay struct {
	usageRelay
	once sync.Once
	body []byte
	err  error
}

func (r *modelRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	version, ok := strings.CutPrefix(req.RequestURI, r.prefix+modelsPath)
	if !ok || !clientVersion.MatchString(version) || !r.admits(req) {
		r.deny(w, req)
		return
	}
	r.once.Do(func() {
		r.claim()
		client := http.Header{}
		for _, name := range []string{"User-Agent", "Originator"} {
			if value := req.Header.Get(name); value != "" {
				client.Set(name, value)
			}
		}
		r.body, r.err = r.fetchModels(req.Context(), modelsPath+version, client)
	})
	r.answer(w, r.body, r.err)
}

func (r *modelRelay) fetchModels(ctx context.Context, target string, client http.Header) ([]byte, error) {
	resp, err := r.send(ctx, target, client)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, errModelProvider
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProviderModels+1))
	if err != nil || len(body) > maxProviderModels {
		return nil, errModelProvider
	}
	return body, nil
}
