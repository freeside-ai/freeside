package codex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func usageFixture(t *testing.T, life time.Duration) (runnerio.CodexAccessSnapshot, runnerio.UsageCollectionRequest) {
	t.Helper()
	jwt := func(s string) string { return "e30." + base64.RawURLEncoding.EncodeToString([]byte(s)) + ".fixture" }
	tokens := &runnerio.CodexAuthTokens{
		IDToken:     jwt(`{"https://api.openai.com/auth":{"chatgpt_user_id":"fixture","chatgpt_account_id":"synthetic","chatgpt_plan_type":"pro"}}`),
		AccessToken: jwt(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(life).Unix())), RefreshToken: new(""), AccountID: new("synthetic"),
	}
	body, err := json.Marshal(runnerio.CodexAuthFile{AuthMode: "chatgpt", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := runnerio.NewCodexAccessSnapshot(body)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, runnerio.UsageCollectionRequest{Enrollment: domain.ClientEnrollment{ID: "synthetic-enrollment", AccountBinding: "synthetic"}, Generation: 1}
}

func TestPinnedUsageLoopback(t *testing.T) {
	t.Parallel()
	cli := os.Getenv("FREESIDE_CODEX_USAGE_LIVE_CLI")
	if cli == "" {
		t.Skip("opt in with a pinned host CLI and synthetic loopback provider")
	}
	reader := UsageReader{CLI: cli, SHA256: os.Getenv("FREESIDE_CODEX_USAGE_LIVE_SHA256")}
	reset := time.Now().Add(time.Hour).Unix()
	provider := usageTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.String() != "https://chatgpt.com"+usagePath ||
			req.Header.Get("ChatGPT-Account-ID") != "synthetic" || !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer e30.") {
			t.Error("unexpected upstream request")
		}
		body := fmt.Sprintf(`{"account_id":"synthetic","user_id":"fixture","plan_type":"pro","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_after_seconds":3600,"reset_at":%d},"secondary_window":{"used_percent":5,"limit_window_seconds":604800,"reset_after_seconds":3600,"reset_at":%d}}}`, reset, reset)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	fresh, req := usageFixture(t, usageFloor+usageDeadline)
	relay := &usageRelay{transport: provider}
	result, err := reader.read(t.Context(), fresh, req, relay)
	if err != nil || len(result.Windows) != 2 || *result.Windows[0].UsedPercent != 42 || *result.Windows[1].UsedPercent != 5 ||
		*result.Windows[0].Length != 5*time.Hour || *result.Windows[1].Length != 7*24*time.Hour ||
		result.Windows[0].ResetsAt.Unix() != reset || result.Plan == nil || *result.Plan != "pro" || relay.refresh || !relay.denied {
		t.Fatalf("pinned usage: err=%v windows=%d refresh=%t denied ancillary=%t", err, len(result.Windows), relay.refresh, relay.denied)
	}
	short, _ := usageFixture(t, usageFloor-time.Second)
	if _, err := reader.read(t.Context(), short, req, &usageRelay{transport: provider}); !errors.Is(err, errUsageExpiry) {
		t.Fatal("short lifetime admitted")
	}
	reader.SHA256 = strings.Repeat("0", 64)
	if _, err := reader.read(t.Context(), fresh, req, &usageRelay{transport: provider}); !errors.Is(err, errUsagePin) {
		t.Fatal("wrong binary digest admitted")
	}
	reader.SHA256 = os.Getenv("FREESIDE_CODEX_USAGE_LIVE_SHA256")
	near, _ := usageFixture(t, 2*time.Minute)
	auth, _, err := runnerio.InspectCodexHostAuth(runnerio.CodexAuthSubscription, near.Reveal())
	if err != nil {
		t.Fatal("control credential")
	}
	control := &usageRelay{transport: provider, tokens: auth.Tokens}
	ctx, cancel := context.WithTimeout(t.Context(), usageDeadline)
	defer cancel()
	server, err := control.start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil || !reader.stageCLI(root) {
		t.Fatal("control pin")
	}
	cmd, err := prepareUsage(ctx, root, control, near)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := exchangeWithCLI(cmd)
	if server.Shutdown(ctx) != nil || err != nil || len(reply) == 0 || !control.requested || !errors.Is(control.verdict(err), errUsageRefresh) {
		t.Fatalf("near-expiry control: err=%v refresh=%t requested=%t", err, control.refresh, control.requested)
	}
	held, err := os.ReadFile(filepath.Join(root, "home", "auth.json"))
	if err != nil || !bytes.Equal(held, near.Reveal()) {
		t.Fatal("snapshot changed")
	}
	testUsageConfinement(t)
}

func testUsageConfinement(t *testing.T) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reader := UsageReader{CLI: exe, SHA256: liveFileSHA256(t, exe)}
	if !reader.stageCLI(root) {
		t.Fatal("probe pin")
	}
	decoy := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(decoy, []byte("decoy"), 0o600); err != nil {
		t.Fatal(err)
	}
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listen.Close() }()
	snapshot, _ := usageFixture(t, time.Hour)
	cmd, err := prepareUsage(t.Context(), root, &usageRelay{host: "127.0.0.1:1"}, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args[len(cmd.Args)-1] = "-test.run=^TestUsageSandboxProbe$"
	cmd.Args = append(cmd.Args, "--", "usage-probe", filepath.Join(root, "home"), decoy, listen.Addr().String())
	output, err := cmd.Output()
	if err != nil || !bytes.Contains(output, []byte("probe completed")) {
		t.Fatal("sandbox failed to confine probe", err)
	}
}

func TestUsageSandboxProbe(t *testing.T) {
	t.Parallel()
	if flag.NArg() != 4 || flag.Arg(0) != "usage-probe" {
		return
	}
	home, err := os.OpenRoot(flag.Arg(1))
	if err != nil {
		t.Fatal("cannot open test home")
	}
	defer func() { _ = home.Close() }()
	data, err := home.ReadFile("auth.json")
	if err != nil || !bytes.Contains(data, []byte(`"account_id":"synthetic"`)) {
		t.Fatal("cannot read synthetic snapshot")
	}
	if _, err := os.ReadFile(flag.Arg(2)); !errors.Is(err, os.ErrPermission) {
		t.Fatal("external read was not denied")
	}
	if err := home.Chmod("auth.json", 0o600); !errors.Is(err, os.ErrPermission) {
		t.Fatal("snapshot chmod was not denied")
	}
	if err := home.WriteFile("auth.json", nil, 0o600); !errors.Is(err, os.ErrPermission) {
		t.Fatal("snapshot write was not denied")
	}
	if err := home.Remove("auth.json"); !errors.Is(err, os.ErrPermission) {
		t.Fatal("snapshot unlink was not denied")
	}
	conn, err := net.DialTimeout("tcp", flag.Arg(3), time.Second)
	if err == nil {
		_ = conn.Close()
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal("direct TCP was not denied")
	}
	fmt.Println("probe completed")
}
