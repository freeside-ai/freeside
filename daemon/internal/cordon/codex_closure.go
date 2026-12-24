package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrCodexClosure = errors.New("cordon: the Codex CLI's tools are not closed")

const maxCodexCatalog = 16 << 20

var codexClosureFeatures = []string{
	"apps", "image_generation", "multi_agent", "goals", "hooks", "plugins",
	"browser_use", "computer_use", "in_app_browser", "view_image",
}

const codexCommandTool = "exec_command"

var codexApprovedTools = []string{codexCommandTool, "write_stdin", "message_user.request_user_input"}

var codexRequiredArgs = []string{"--ignore-user-config", "--ignore-rules", "--ephemeral"}

func codexClosureArgs(catalog string) []string {
	args := []string{
		"-c", "model_catalog_json=" + strconv.Quote(catalog),
		"-c", "project_doc_max_bytes=0",
		"-c", "skills.include_instructions=false",
		"-c", `web_search="disabled"`,
	}
	for _, feature := range codexClosureFeatures {
		args = append(args, "--disable", feature)
	}
	return args
}

func CheckCodexArgs(args []string) error {
	_, err := codexLaunchModel(args)
	return err
}

func codexLaunchModel(args []string) (string, error) {
	if len(args) == 0 || args[0] != "exec" {
		return "", errors.New("cordon: a Codex launch runs the CLI's exec command")
	}
	for _, required := range codexRequiredArgs {
		if !slices.Contains(args, required) {
			return "", fmt.Errorf("cordon: a Codex launch needs %s", required)
		}
	}
	var models []string
	for i := 1; i < len(args); i++ {
		arg := args[i]
		value := ""
		if i+1 < len(args) {
			value = args[i+1]
		}
		if refused := codexArgRefusal(arg, value); refused != "" {
			return "", fmt.Errorf("cordon: a Codex launch can't set %s; the cordon closes the CLI's tools itself", refused)
		}
		switch arg {
		case "-m", "--model":
			if i+1 == len(args) {
				return "", errors.New("cordon: a Codex launch's model flag has no value")
			}
			models = append(models, value)
			i++
		case "-c", "--config", "--disable", "-s", "--sandbox", "-C", "--cd", "--output-schema", "--color", "-o", "--output-last-message":
			i++
		}
	}
	if len(models) != 1 || models[0] == "" || strings.HasPrefix(models[0], "-") {
		return "", errors.New("cordon: a Codex launch names exactly one model")
	}
	return models[0], nil
}

func codexArgRefusal(arg, value string) string {
	flag, inline, hasInline := strings.Cut(arg, "=")
	switch flag {
	case "--enable", "-p", "--profile", "--oss", "--local-provider", "-i", "--image",
		"--dangerously-bypass-approvals-and-sandbox", "--add-dir", "--search", "-", "--", "resume", "fork", "review":
		return flag
	case "-c", "--config":
		if hasInline {
			value = inline
		}
		key, _, _ := strings.Cut(value, "=")
		if !slices.Contains(codexAllowedConfig, key) {
			return "the setting " + strconv.Quote(key)
		}
		return ""
	}
	if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' {
		return arg
	}
	return ""
}

var codexAllowedConfig = []string{"model_reasoning_effort", "project_doc_max_bytes", "web_search", "skills.include_instructions"}

func sealCodexCatalog(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > maxCodexCatalog {
		return nil, fmt.Errorf("%w: the bundled model list is %d bytes", ErrCodexClosure, len(raw))
	}
	var catalog struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(raw, &catalog, strictjson.RejectInvalidUTF8, maxCodexCatalog); err != nil {
		return nil, fmt.Errorf("%w: read the bundled model list: %w", ErrCodexClosure, err)
	}
	models := catalog.Models
	if len(models) == 0 {
		return nil, fmt.Errorf("%w: the bundled model list names no models", ErrCodexClosure)
	}
	for _, model := range models {
		var slug string
		if strictjson.Decode(model["slug"], &slug, strictjson.RejectInvalidUTF8, maxCodexCatalog) != nil || slug == "" {
			return nil, fmt.Errorf("%w: a bundled model has no slug", ErrCodexClosure)
		}
		model["apply_patch_tool_type"] = json.RawMessage("null")
		model["experimental_supported_tools"] = json.RawMessage("[]")
		model["input_modalities"] = json.RawMessage(`["text"]`)
		model["supports_search_tool"] = json.RawMessage("false")
		model["tool_mode"] = json.RawMessage("null")
		model["multi_agent_version"] = json.RawMessage("null")
	}
	sealed, err := json.Marshal(map[string]any{"models": models})
	if err != nil {
		return nil, fmt.Errorf("%w: write the sealed model list: %w", ErrCodexClosure, err)
	}
	return sealed, nil
}

type codexSeal struct {
	once    sync.Once
	held    chan struct{}
	catalog []byte
	proven  map[string]bool
}

func (s *codexSeal) lock(ctx context.Context) error {
	s.once.Do(func() { s.held = make(chan struct{}, 1) })
	select {
	case s.held <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cordon: wait for another launch's Codex closure probe: %w", context.Cause(ctx))
	}
}

func (s *codexSeal) unlock() { <-s.held }

func (b *Backend) sealedCodexCatalog(ctx context.Context, model string) ([]byte, error) {
	if err := b.codexSeal.lock(ctx); err != nil {
		return nil, err
	}
	defer b.codexSeal.unlock()
	if b.codexSeal.catalog == nil {
		raw, err := b.codexModels(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: list the pinned CLI's bundled models: %w", ErrCodexClosure, err)
		}
		catalog, err := sealCodexCatalog(raw)
		if err != nil {
			return nil, err
		}
		b.codexSeal.catalog, b.codexSeal.proven = catalog, map[string]bool{}
	}
	if !b.codexSeal.proven[model] {
		if err := b.proveCodexClosure(ctx, bytes.Clone(b.codexSeal.catalog), model); err != nil {
			return nil, fmt.Errorf("%w: model %q: %w", ErrCodexClosure, model, err)
		}
		b.codexSeal.proven[model] = true
	}
	return bytes.Clone(b.codexSeal.catalog), nil
}

func CodexReviewLaunchDigest(args []string) domain.Digest {
	body, err := json.Marshal(slices.Concat(
		args, codexClosureArgs("<catalog>"), codexProviderArgs(codexRelayName, "<relay>"),
		[]string{"-", codexRefreshVariable, codexUpstream, reviewjournal.ReviewFindingsJSONSchema},
	))
	if err != nil {
		panic(fmt.Sprintf("marshal the Codex review launch: %v", err))
	}
	return domain.Digest(contentaddr.Sum(body))
}
