package codex

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const usagePath = "/backend-api/wham/usage"

var (
	errUsageNetwork = errors.New("cannot reach the Codex usage provider. Check connectivity and retry")
	errUsageRefresh = errors.New("the Codex CLI attempted to renew its sign-in. Wait for credential renewal before retrying")
	errUsageTimeout = errors.New("the Codex provider request timed out. Check connectivity and retry")
)

type usageRelay struct {
	host, prefix               string
	tokens                     *runnerio.CodexAuthTokens
	transport                  http.RoundTripper
	mu                         sync.Mutex
	requested, refresh, denied bool
	failure                    error
}

func (r *usageRelay) url() string { return "http://" + r.host + r.prefix }

func (r *usageRelay) listen(ctx context.Context, serve http.Handler) (*http.Server, error) {
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errUsageNetwork
	}
	r.host = listener.Addr().String()
	ipv6, err := config.Listen(ctx, "tcp6", net.JoinHostPort("::1", strings.TrimPrefix(r.host, "127.0.0.1:")))
	if err != nil {
		_ = listener.Close()
		return nil, errUsageNetwork
	}
	r.prefix = "/" + rand.Text()
	server := &http.Server{
		Handler: serve, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: usageDeadline,
		MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	server.SetKeepAlivesEnabled(false)
	go func() { _ = server.Serve(listener) }()
	go func() { _ = server.Serve(ipv6) }()
	return server, nil
}

func (r *usageRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.RequestURI != r.prefix+usagePath || !r.admits(req) || !r.claim() {
		r.deny(w, req)
		return
	}
	body, err := r.fetch(req.Context())
	r.answer(w, body, err)
}

func (r *usageRelay) admits(req *http.Request) bool {
	return req.Method == http.MethodGet && req.Host == r.host && req.ContentLength == 0 && len(req.TransferEncoding) == 0 &&
		req.Header.Get("ChatGPT-Account-ID") == *r.tokens.AccountID
}

func (r *usageRelay) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.requested {
		return false
	}
	r.requested = true
	return true
}

func (r *usageRelay) deny(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.denied = true
	if strings.HasSuffix(req.URL.Path, "/oauth/token") || strings.EqualFold(req.Host, "auth.openai.com:443") {
		r.refresh = true
	}
	r.mu.Unlock()
	w.WriteHeader(http.StatusForbidden)
}

func (r *usageRelay) answer(w http.ResponseWriter, body []byte, err error) {
	if err != nil {
		r.mu.Lock()
		r.failure = err
		r.mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

type usageConn struct {
	net.Conn
	deadline time.Time
}

func (c usageConn) Write(p []byte) (int, error) {
	if !time.Now().UTC().Before(c.deadline) {
		return 0, context.DeadlineExceeded
	}
	return c.Conn.Write(p)
}

func usageHTTPTransport(deadline time.Time) *http.Transport {
	dialer := net.Dialer{Deadline: deadline.UTC()}
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return usageConn{Conn: conn, deadline: deadline}, nil
		},
	}
}

func (r *usageRelay) send(ctx context.Context, target string, client http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com"+target, nil)
	if err != nil {
		return nil, errUsageNetwork
	}
	req.Header = client
	req.Header.Set("Authorization", "Bearer "+r.tokens.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", *r.tokens.AccountID)
	req.Header.Set("Accept", "application/json")
	if usageExpired(ctx) {
		return nil, errUsageTimeout
	}
	transport := r.transport
	if transport == nil {
		deadline, ok := ctx.Deadline()
		if !ok {
			return nil, errUsageTimeout
		}
		transport = usageHTTPTransport(deadline)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errUsageTimeout
		}
		return nil, errUsageNetwork
	}
	return resp, nil
}

func (r *usageRelay) fetch(ctx context.Context) ([]byte, error) {
	resp, err := r.send(ctx, usagePath, http.Header{"User-Agent": {"freeside-usage/1"}})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBytes+1))
		if err != nil || len(body) > maxUsageBytes {
			return nil, errUsageReply
		}
		return body, nil
	case http.StatusTooManyRequests:
		return nil, &runnerio.UsageThrottleError{RetryAfter: usageRetryAfter(resp.Header.Get("Retry-After"), time.Now()), Detail: "Retry Codex usage after the provider delay."}
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("the Codex provider refused the usage request. Check the subscription sign-in")
	}
	return nil, errUsageNetwork
}

func usageRetryAfter(value string, now time.Time) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return time.Minute
}

func (r *usageRelay) verdict(protocolErr error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var throttle *runnerio.UsageThrottleError
	if r.refresh && errors.As(r.failure, &throttle) {
		return &runnerio.UsageThrottleError{RetryAfter: throttle.RetryAfter, Detail: errUsageRefresh.Error()}
	}
	switch {
	case r.refresh:
		return errUsageRefresh
	case r.failure != nil:
		return r.failure
	case protocolErr != nil:
		return protocolErr
	case !r.requested:
		return errUsageNetwork
	default:
		return nil
	}
}
