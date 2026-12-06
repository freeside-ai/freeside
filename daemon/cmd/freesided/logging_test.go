package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestNewLoggerAcceptsTheDocumentedLevels(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"debug", "info", "warn", "error", "DEBUG", "Info"} {
		if _, err := newLogger(&bytes.Buffer{}, level); err != nil {
			t.Errorf("newLogger(%q): %v", level, err)
		}
	}
	if _, err := newLogger(&bytes.Buffer{}, "verbose"); err == nil {
		t.Error("newLogger accepted an unknown level; an unparsed flag must not fall back silently")
	}
	if _, err := newLogger(&bytes.Buffer{}, defaultLogLevel); err != nil {
		t.Fatalf("the documented default %q does not parse: %v", defaultLogLevel, err)
	}
}

func TestNoCredentialReachesALogRecord(t *testing.T) {
	t.Parallel()
	const token = "ghs_" + "liveinstallationtokenvalue"
	secret := publish.Secret(token)

	var out bytes.Buffer
	logger, err := newLogger(&out, defaultLogLevel)
	if err != nil {
		t.Fatalf("newLogger: %v", err)
	}
	wrapped := fmt.Errorf("refresh installation token %s: %w", secret, errors.New("401 unauthorized"))
	logger.Error("active resource observation failed", "error", wrapped)
	logger.Error("credential attribute", "token", secret)
	logger.Error("credential struct", "auth", struct {
		Token publish.Secret
	}{Token: secret})

	rendered := out.String()
	if strings.Contains(rendered, token) {
		t.Fatalf("a credential value reached the log output:\n%s", rendered)
	}
	if strings.Count(rendered, "[REDACTED]") != 3 {
		t.Fatalf("want a redaction marker in each of the three records, got:\n%s", rendered)
	}
}
