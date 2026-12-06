package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	MaxJobLogTailBytes = 4 << 20
	maxJobLogBytes     = 256 << 20
)

var ErrJobLogUnavailable = errors.New("job log unavailable")

var ErrJobLogTooLong = errors.New("job log too long")

func (r *Reconciler) ReadJobLogTail(ctx context.Context, repo string, jobID int64) ([]byte, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return nil, err
	}
	if jobID < 1 {
		return nil, fmt.Errorf("job log: job id %d", jobID)
	}
	path := "/repos/" + ref.path() + "/actions/jobs/" + strconv.FormatInt(jobID, 10) + "/logs"
	resp, err := r.forge.do(ctx, http.MethodGet, ref, path, "", nil)
	if err != nil {
		return nil, fmt.Errorf("job log: %w", err)
	}
	location := resp.Header.Get("Location")
	drainAndClose(resp.Body)
	switch resp.StatusCode {
	case http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect:
	case http.StatusNotFound, http.StatusGone:
		return nil, ErrJobLogUnavailable
	default:
		return nil, fmt.Errorf("job log: %w", &APIError{Status: resp.StatusCode, RequestPath: path})
	}
	target, err := r.jobLogTarget(location)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("job log: build download request: %w", err)
	}
	req.Header.Set("Range", "bytes=-"+strconv.Itoa(MaxJobLogTailBytes))
	download, err := r.forge.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("job log: download from %s: %w", target.Host, err)
	}
	defer drainAndClose(download.Body)
	switch download.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	case http.StatusRequestedRangeNotSatisfiable:
		return []byte{}, nil
	case http.StatusNotFound, http.StatusGone:
		return nil, ErrJobLogUnavailable
	default:
		return nil, fmt.Errorf("job log: download from %s answered %d", target.Host, download.StatusCode)
	}
	return readTail(download.Body, MaxJobLogTailBytes, maxJobLogBytes)
}

func (r *Reconciler) jobLogTarget(location string) (*url.URL, error) {
	target, err := url.Parse(location)
	if err != nil || location == "" {
		return nil, errors.New("job log: redirect carries no usable location")
	}
	if target.Scheme != "https" || target.User != nil || target.Hostname() == "" {
		return nil, fmt.Errorf("job log: redirect to a %q URL on host %q is refused", target.Scheme, target.Hostname())
	}
	allowed := publicLogHost
	if r.testLogHostAllowed != nil {
		allowed = r.testLogHostAllowed
	}
	if !allowed(target.Hostname()) {
		return nil, fmt.Errorf("job log: redirect to host %q is refused", target.Hostname())
	}
	return target, nil
}

func publicLogHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	return strings.Contains(host, ".")
}

func readTail(body io.Reader, keep, limit int) ([]byte, error) {
	tail := make([]byte, 0, keep)
	buf := make([]byte, 64<<10)
	total := 0
	for {
		n, err := body.Read(buf)
		total += n
		if total > limit {
			return nil, fmt.Errorf("job log: longer than %d bytes: %w", limit, ErrJobLogTooLong)
		}
		tail = append(tail, buf[:n]...)
		if len(tail) > keep {
			tail = append(tail[:0], tail[len(tail)-keep:]...)
		}
		if errors.Is(err, io.EOF) {
			return tail, nil
		}
		if err != nil {
			return nil, fmt.Errorf("job log: read: %w", err)
		}
	}
}
