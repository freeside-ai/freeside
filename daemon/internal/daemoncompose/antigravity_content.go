package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxPublicRepositoryAnswer = 1 << 20

var errAntigravityPrivateContent = errors.New(
	"GitHub doesn't show the repository to an anonymous reader, and Freeside has no project setting that records " +
		"its owner's choice to send private content to Google, so Antigravity can't work on it")

type publicRepositoryCheck func(ctx context.Context, repositoryID int64) error

func gitHubPublicRepositoryCheck() publicRepositoryCheck {
	return anonymousPublicRepositoryCheck(&http.Client{Timeout: 30 * time.Second}, DefaultGitHubAPIBase)
}

func anonymousPublicRepositoryCheck(client *http.Client, apiBase string) publicRepositoryCheck {
	anonymous := *client
	anonymous.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context, repositoryID int64) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			fmt.Sprintf("%s/repositories/%d", strings.TrimSuffix(apiBase, "/"), repositoryID), nil)
		if err != nil {
			return fmt.Errorf("construct the public repository request: %w", err)
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("User-Agent", "freeside-daemon")
		response, err := anonymous.Do(request)
		if err != nil {
			return fmt.Errorf("ask GitHub whether the repository is public: %w", err)
		}
		defer response.Body.Close() //nolint:errcheck // the read's error is primary
		switch response.StatusCode {
		case http.StatusOK:
		case http.StatusNotFound:
			return errAntigravityPrivateContent
		default:
			return fmt.Errorf("ask GitHub whether the repository is public: it answered %s", response.Status)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, maxPublicRepositoryAnswer+1))
		if err != nil {
			return fmt.Errorf("read whether the repository is public: %w", err)
		}
		var repository struct {
			ID      int64 `json:"id"`
			Private *bool `json:"private"`
		}
		if len(body) > maxPublicRepositoryAnswer || strictjson.RejectDuplicateJSONKeys(body) != nil ||
			json.Unmarshal(body, &repository) != nil || repository.ID != repositoryID || repository.Private == nil {
			return errors.New("GitHub's answer doesn't say whether the repository is public")
		}
		if *repository.Private {
			return errAntigravityPrivateContent
		}
		return nil
	}
}
