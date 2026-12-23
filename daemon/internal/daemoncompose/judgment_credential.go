package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrJudgmentCredentialUnavailable = errors.New(
	"the stored credential of the line's enrollment could not be read; the log names the cause, " +
		"and the next call reads it again")

type judgmentCredentialRead func(
	ctx context.Context, enrollment domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error)

type JudgmentCredentials struct {
	read   judgmentCredentialRead
	logger *slog.Logger

	reading chan struct{}
	held    map[domain.ClientEnrollmentID]HeldJudgmentCredential
}

type HeldJudgmentCredential struct {
	Ordinal int
	Token   inference.Secret
}

func NewJudgmentCredentials(read judgmentCredentialRead, logger *slog.Logger) *JudgmentCredentials {
	return &JudgmentCredentials{
		read: read, logger: logger, reading: make(chan struct{}, 1),
		held: map[domain.ClientEnrollmentID]HeldJudgmentCredential{},
	}
}

func (c *JudgmentCredentials) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "judgmentCredentials([REDACTED])")
}

func (c *JudgmentCredentials) Token(
	ctx context.Context, enrollment domain.ClientEnrollmentID, ordinal int,
) (inference.Secret, error) {
	if c == nil || c.read == nil {
		return "", ErrJudgmentCredentialUnavailable
	}
	select {
	case c.reading <- struct{}{}:
	default:
		select {
		case c.reading <- struct{}{}:
		case <-ctx.Done():
			return "", c.unavailable(enrollment, ordinal, ctx.Err())
		}
	}
	defer func() { <-c.reading }()
	if held, ok := c.held[enrollment]; ok {
		if held.Ordinal == ordinal {
			return held.Token, nil
		}
		if held.Ordinal < ordinal {
			delete(c.held, enrollment)
		}
	}
	stored, err := c.read(ctx, enrollment, ordinal)
	if err != nil {
		return "", c.unavailable(enrollment, ordinal, err)
	}
	token := inference.Secret(stored.Reveal())
	if token == "" {
		return "", ErrJudgmentCredentialUnavailable
	}
	c.held[enrollment] = HeldJudgmentCredential{Ordinal: ordinal, Token: token}
	return token, nil
}

func (c *JudgmentCredentials) unavailable(enrollment domain.ClientEnrollmentID, ordinal int, cause error) error {
	if c.logger != nil {
		c.logger.Warn("judgment credential not read; the role is unbound until a read succeeds",
			"enrollment", enrollment, "generation", ordinal, "error", cause)
	}
	return ErrJudgmentCredentialUnavailable
}

func productionJudgmentCredentials(
	st *store.Store, hostTokens *claudetoken.Store, logger *slog.Logger,
) *JudgmentCredentials {
	utcNow := func() time.Time { return time.Now().UTC() }
	return NewJudgmentCredentials(hostTokenReader(st, hostTokens, utcNow, logger).Read, logger)
}
