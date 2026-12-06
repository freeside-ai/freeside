package signet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const channelNtfy = "ntfy"

var ErrChannelRejected = errors.New("channel did not accept the notification")

type ChannelRejectionError struct {
	Status int
}

func (e *ChannelRejectionError) Error() string {
	return fmt.Sprintf("ntfy returned status %d", e.Status)
}

func (e *ChannelRejectionError) Is(target error) bool { return target == ErrChannelRejected }

var ErrChannelUnreachable = errors.New("channel could not be reached")

type ChannelTransportError struct {
	Kind string
}

func (e *ChannelTransportError) Error() string { return "ntfy " + e.Kind }

func (e *ChannelTransportError) Is(target error) bool { return target == ErrChannelUnreachable }

func transportFailure(err error) *ChannelTransportError {
	var (
		timeout net.Error
		dns     *net.DNSError
		cert    *tls.CertificateVerificationError
		op      *net.OpError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return &ChannelTransportError{Kind: "request canceled"}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return &ChannelTransportError{Kind: "request timed out"}
	case errors.As(err, &dns):
		return &ChannelTransportError{Kind: "name lookup failed"}
	case errors.As(err, &cert):
		return &ChannelTransportError{Kind: "TLS certificate not verified"}
	case errors.As(err, &op):
		return &ChannelTransportError{Kind: "connection failed"}
	}
	return &ChannelTransportError{Kind: "request failed"}
}

type NtfyConfig struct {
	BaseURL  string
	Client   *http.Client
	Token    Secret
	TopicKey []byte
}

func WithNtfy(cfg NtfyConfig) Option {
	return func(s *Service) { s.ntfy = &ntfyChannel{cfg: cfg} }
}

type ntfyChannel struct {
	cfg NtfyConfig
}

type NtfySubscription struct {
	ServerURL string `json:"server_url"`
	Topic     string `json:"topic"`
}

func (c *ntfyChannel) validate() error {
	base, err := parseHTTPURL(c.cfg.BaseURL)
	if err != nil {
		return fmt.Errorf("ntfy base URL: %w", err)
	}
	if len(c.cfg.TopicKey) < sha256.Size {
		return fmt.Errorf("ntfy topic key is %d bytes, want at least %d", len(c.cfg.TopicKey), sha256.Size)
	}
	if base.Scheme != "https" && !isLoopbackHost(base.Hostname()) {
		return errors.New("ntfy capability topic over cleartext non-loopback HTTP")
	}
	return nil
}

func (s *Service) ntfySubscription(id domain.DeviceID) (NtfySubscription, error) {
	if s.ntfy == nil {
		return NtfySubscription{}, errors.New("ntfy subscription: channel is not configured")
	}
	if err := s.ntfy.validate(); err != nil {
		return NtfySubscription{}, fmt.Errorf("ntfy subscription: %w", err)
	}
	base, _ := parseHTTPURL(s.ntfy.cfg.BaseURL)
	return NtfySubscription{
		ServerURL: strings.TrimRight(base.String(), "/"),
		Topic:     s.ntfy.topic(id),
	}, nil
}

func parseHTTPURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid URL syntax")
	}
	if u.User != nil {
		return nil, errors.New("URL must not include userinfo")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("URL is not an absolute http(s) URL")
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return nil, errors.New("URL port is outside 1-65535")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("URL port is empty")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("URL must not include a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, errors.New("URL must not include a fragment")
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *ntfyChannel) topic(id domain.DeviceID) string {
	mac := hmac.New(sha256.New, c.cfg.TopicKey)
	mac.Write([]byte(id))
	return "fs-" + hex.EncodeToString(mac.Sum(nil))[:32]
}

type notification struct {
	topic    string
	title    string
	body     string
	click    string
	priority domain.Priority
}

const notificationLinkScheme = "freeside"

const inboxLink = notificationLinkScheme + "://inbox"

func attentionItemLink(id domain.ItemID, attempt int) string {
	return notificationLinkScheme + "://attention/items/" + url.PathEscape(string(id)) +
		"?channel=" + url.QueryEscape(channelNtfy) + "&attempt=" + strconv.Itoa(attempt)
}

func (c *ntfyChannel) notificationFor(item domain.AttentionItem, device domain.DeviceID, attempt int) notification {
	return notification{
		topic:    c.topic(device),
		title:    "Attention needed",
		body:     strings.ReplaceAll(string(item.Type), "_", " "),
		click:    attentionItemLink(item.ID, attempt),
		priority: item.Priority,
	}
}

func (c *ntfyChannel) publish(ctx context.Context, n notification) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.cfg.BaseURL, "/")+"/"+url.PathEscape(n.topic), strings.NewReader(n.body))
	if err != nil {
		return fmt.Errorf("ntfy: %w", &ChannelTransportError{Kind: "request could not be built"})
	}
	req.Header.Set("Title", n.title)
	req.Header.Set("Click", n.click)
	req.Header.Set("Priority", ntfyPriority(n.priority))
	if token := c.cfg.Token.Reveal(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.publishClient().Do(req)
	if err != nil {
		return fmt.Errorf("ntfy: %w", transportFailure(err))
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("ntfy: %w", &ChannelRejectionError{Status: resp.StatusCode})
	}
	return nil
}

func (c *ntfyChannel) publishClient() *http.Client {
	client := http.Client{Timeout: 30 * time.Second}
	if c.cfg.Client != nil {
		client = *c.cfg.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4096))
	_ = body.Close()
}

func ntfyPriority(p domain.Priority) string {
	switch p {
	case domain.PriorityLow:
		return "low"
	case domain.PriorityNormal:
		return "default"
	case domain.PriorityHigh:
		return "high"
	case domain.PriorityUrgent:
		return "urgent"
	}
	return "default"
}
