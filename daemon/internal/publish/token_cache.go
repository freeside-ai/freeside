package publish

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

type tokenCache struct {
	now func() time.Time

	mu      sync.Mutex
	tokens  map[tokenCacheKey]*InstallationToken
	minting map[tokenCacheKey]chan struct{}
}

func newTokenCache(now func() time.Time) *tokenCache {
	return &tokenCache{
		now: now, tokens: map[tokenCacheKey]*InstallationToken{}, minting: map[tokenCacheKey]chan struct{}{},
	}
}

func (*tokenCache) Format(f fmt.State, _ rune) {
	io.WriteString(f, "publish.tokenCache") //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (c *tokenCache) get(
	ctx context.Context, key tokenCacheKey, mint func() (InstallationToken, error),
) (InstallationToken, error) {
	for {
		c.mu.Lock()
		if tok, ok := c.tokens[key]; ok && tok.ExpiresAt.After(c.now().Add(tokenExpirySkew)) {
			c.mu.Unlock()
			return *tok, nil
		}
		if running, ok := c.minting[key]; ok {
			c.mu.Unlock()
			select {
			case <-running:
				continue
			case <-ctx.Done():
				return InstallationToken{}, ctx.Err()
			}
		}
		done := make(chan struct{})
		c.minting[key] = done
		c.mu.Unlock()

		tok, err := mint()

		c.mu.Lock()
		delete(c.minting, key)
		if err == nil {
			c.tokens[key] = &tok
		}
		close(done)
		c.mu.Unlock()
		return tok, err
	}
}
