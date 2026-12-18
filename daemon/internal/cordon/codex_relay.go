package cordon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const (
	codexUpstream         = "https://chatgpt.com/backend-api/codex"
	codexRelayName        = "freeside_relay"
	codexRefreshVariable  = "CODEX_REFRESH_TOKEN_URL_OVERRIDE"
	maxCodexRelayRequest  = 64 << 20
	codexRelayHeaderLimit = 10 * time.Second
)

var codexRelayPaths = []string{"/responses", "/responses/compact"}

type codexRelayRequest struct {
	Upstream string `json:"upstream"`
}

func validCodexUpstream(upstream string) bool {
	if upstream == codexUpstream {
		return true
	}
	u, err := url.Parse(upstream)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Port() != "" &&
		u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.String() == upstream
}

type codexRelay struct {
	url, host, prefix string
	upstream          *url.URL
	token, account    string
	server            *http.Server
	proxy             *httputil.ReverseProxy
}

func startCodexRelay(l layout, upstream string, listen func() (net.Listener, error)) (*codexRelay, error) {
	body, err := takeStagedCredential(l)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	auth, expires, err := runnerio.InspectCodexHostAuth(runnerio.CodexAuthSubscription, body)
	if err != nil {
		return nil, fmt.Errorf("cordon: the staged access snapshot: %w", err)
	}
	tokens := auth.Tokens
	if *tokens.RefreshToken != "" || tokens.AccountID == nil || *tokens.AccountID == "" {
		return nil, errors.New("cordon: the staged access snapshot is not access-only with an account")
	}
	up, err := url.Parse(upstream)
	if err != nil || !validCodexUpstream(upstream) {
		return nil, fmt.Errorf("cordon: the Codex relay's upstream %q is not one Freeside sends a token to", upstream)
	}
	visible, err := codexRelayAuth(*tokens.AccountID, codexPlan(tokens.IDToken), *expires, time.Now())
	if err != nil {
		return nil, err
	}
	if err := writeExclusive(filepath.Join(l.codexHome, "auth.json"), visible); err != nil {
		return nil, err
	}
	ln, err := listen()
	if err != nil {
		return nil, fmt.Errorf("cordon: listen for the Codex relay: %w", err)
	}
	r := &codexRelay{
		host: ln.Addr().String(), prefix: "/" + rand.Text(), upstream: up,
		token: tokens.AccessToken, account: *tokens.AccountID,
	}
	r.url = "http://" + r.host + r.prefix
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	r.proxy = &httputil.ReverseProxy{
		Rewrite:        r.rewrite,
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: func(resp *http.Response) error { resp.Header.Del("Set-Cookie"); return nil },
		ErrorHandler:   func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
		ErrorLog:       log.New(io.Discard, "", 0),
	}
	r.server = &http.Server{Handler: r, ReadHeaderTimeout: codexRelayHeaderLimit, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = r.server.Serve(ln) }()
	return r, nil
}

func listenLoopback() (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(context.Background(), "tcp4", "127.0.0.1:0")
}

func takeStagedCredential(l layout) ([]byte, error) {
	f, err := os.OpenFile(l.codexAuth, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("cordon: open the staged access snapshot: %w", err), dropStagedCredential(l))
	}
	body, err := readStaged(f)
	if dropErr := dropStagedCredential(l); dropErr != nil {
		clear(body)
		return nil, errors.Join(err, dropErr)
	}
	return body, err
}

func readStaged(f *os.File) ([]byte, error) {
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > runnerio.MaxCodexAuthSnapshotBytes {
		return nil, errors.New("cordon: the staged access snapshot is not a regular file of a snapshot's size")
	}
	body, err := io.ReadAll(io.LimitReader(f, runnerio.MaxCodexAuthSnapshotBytes+1))
	if err != nil || len(body) > runnerio.MaxCodexAuthSnapshotBytes {
		clear(body)
		return nil, errors.New("cordon: read the staged access snapshot")
	}
	return body, nil
}

func (r *codexRelay) close() { _ = r.server.Close() }

func (r *codexRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	suffix, ok := strings.CutPrefix(req.URL.Path, r.prefix)
	if req.Method != http.MethodPost || !ok || !slices.Contains(codexRelayPaths, suffix) || req.Host != r.host ||
		req.URL.RawQuery != "" || req.Header.Get("Upgrade") != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, maxCodexRelayRequest)
	r.proxy.ServeHTTP(w, req)
}

func (r *codexRelay) rewrite(pr *httputil.ProxyRequest) {
	pr.Out.URL = &url.URL{Scheme: r.upstream.Scheme, Host: r.upstream.Host, Path: r.upstream.Path + strings.TrimPrefix(pr.In.URL.Path, r.prefix)}
	pr.Out.Host = ""
	pr.Out.Header.Del("Cookie")
	pr.Out.Header.Set("Authorization", "Bearer "+r.token)
	pr.Out.Header.Set("ChatGPT-Account-ID", r.account)
}

func (r *codexRelay) argv(argv []string) ([]string, error) {
	if len(argv) == 0 || argv[len(argv)-1] != "-" {
		return nil, errors.New("cordon: a Codex launch's arguments must end with the prompt on standard input")
	}
	return slices.Concat(argv[:len(argv)-1], codexProviderArgs(codexRelayName, r.url), []string{"-"}), nil
}

func (r *codexRelay) env(env []string) []string {
	return append(slices.Clone(env), codexRefreshVariable+"="+r.url+"/oauth/token")
}

func codexProviderArgs(name, baseURL string) []string {
	return []string{
		"-c", "model_provider=" + strconv.Quote(name),
		"-c", "model_providers." + name + `={name=` + strconv.Quote(name) + `,base_url=` + strconv.Quote(baseURL) +
			`,wire_api="responses",requires_openai_auth=true,supports_websockets=false}`,
	}
}

func codexPlan(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Auth struct {
			Plan string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Auth.Plan
}

func codexRelayAuth(account, plan string, expires, now time.Time) ([]byte, error) {
	body, _, err := codexAuthFile(account, plan, expires, now, rand.Text())
	return body, err
}

func codexAuthFile(account, plan string, expires, now time.Time, signature string) (body []byte, token string, err error) {
	jwt := func(claims map[string]any) (string, error) {
		header, err := json.Marshal(map[string]string{"alg": "none"})
		if err != nil {
			return "", err
		}
		payload, err := json.Marshal(claims)
		if err != nil {
			return "", err
		}
		enc := base64.RawURLEncoding
		return enc.EncodeToString(header) + "." + enc.EncodeToString(payload) + "." + enc.EncodeToString([]byte(signature)), nil
	}
	auth := map[string]any{"chatgpt_account_id": account}
	if plan != "" {
		auth["chatgpt_plan_type"] = plan
	}
	exp := expires.Unix()
	id, err := jwt(map[string]any{"exp": exp, "https://api.openai.com/auth": auth})
	if err != nil {
		return nil, "", err
	}
	token, err = jwt(map[string]any{"exp": exp, "https://api.openai.com/auth": auth})
	if err != nil {
		return nil, "", err
	}
	body, err = json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil, "auth_mode": "chatgpt", "last_refresh": now.UTC().Format(time.RFC3339),
		"tokens": map[string]any{"id_token": id, "access_token": token, "refresh_token": "", "account_id": account},
	})
	return body, token, err
}
