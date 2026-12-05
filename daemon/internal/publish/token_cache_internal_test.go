package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

var tokenCacheNow = time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)

func tokenCacheToken(value string) InstallationToken {
	return InstallationToken{Token: Secret(value), ExpiresAt: tokenCacheNow.Add(time.Hour), Repo: "evidence-repo"}
}

func TestTokenCacheKeepsCachedTokensOutOfEveryRendering(t *testing.T) {
	t.Parallel()
	const value = "ghs_" + "TOKENCACHETOKENCACHE"
	cache := newTokenCache(func() time.Time { return tokenCacheNow })
	key := tokenCacheKey{registrationID: 1, installationID: 2, repositoryID: 3}
	if _, err := cache.get(context.Background(), key, func() (InstallationToken, error) {
		return tokenCacheToken(value), nil
	}); err != nil {
		t.Fatal(err)
	}
	type holder struct{ cache *tokenCache }
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t"} {
		for name, v := range map[string]any{"cache": cache, "holder": holder{cache}} {
			if rendered := fmt.Sprintf(verb, v); strings.Contains(rendered, value) ||
				strings.Contains(rendered, fmt.Sprintf("%x", value)) {
				t.Errorf("%s %s leaks the cached token: %s", name, verb, rendered)
			}
		}
	}
	if got := fmt.Sprintf("%v", cache); got != "publish.tokenCache" {
		t.Errorf("cache renders as %q, want publish.tokenCache", got)
	}
}

func TestTokenCacheConvergesConcurrentCallersOnOneMint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache := newTokenCache(func() time.Time { return tokenCacheNow })
		key := tokenCacheKey{registrationID: 1, installationID: 2, repositoryID: 3}
		release := make(chan struct{})
		first := make(chan InstallationToken)
		go func() {
			tok, err := cache.get(context.Background(), key, func() (InstallationToken, error) {
				<-release
				return tokenCacheToken("first"), nil
			})
			if err != nil {
				t.Error(err)
			}
			first <- tok
		}()
		synctest.Wait()
		second := make(chan InstallationToken)
		secondMints := 0
		go func() {
			tok, err := cache.get(context.Background(), key, func() (InstallationToken, error) {
				secondMints++
				return tokenCacheToken("second"), nil
			})
			if err != nil {
				t.Error(err)
			}
			second <- tok
		}()
		synctest.Wait()
		close(release)
		if got := (<-first).Token.Reveal(); got != "first" {
			t.Errorf("first caller token = %q, want first", got)
		}
		if got := (<-second).Token.Reveal(); got != "first" {
			t.Errorf("waiting caller token = %q, want the first caller's mint", got)
		}
		if secondMints != 0 {
			t.Errorf("waiting caller minted %d times, want 0", secondMints)
		}
	})
}

func TestTokenCacheMintHoldsNoLockAndDelaysNoOtherKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache := newTokenCache(func() time.Time { return tokenCacheNow })
		slow := tokenCacheKey{registrationID: 1, installationID: 2, repositoryID: 3}
		other := tokenCacheKey{registrationID: 1, installationID: 2, repositoryID: 4}
		tok, err := cache.get(context.Background(), slow, func() (InstallationToken, error) {
			if !cache.mu.TryLock() {
				return InstallationToken{}, errors.New("cache mutex is held across the mint")
			}
			cache.mu.Unlock()
			nested, err := cache.get(context.Background(), other, func() (InstallationToken, error) {
				return tokenCacheToken("other"), nil
			})
			if err != nil || nested.Token.Reveal() != "other" {
				return InstallationToken{}, fmt.Errorf("other key during a mint = %q, %w", nested.Token.Reveal(), err)
			}
			return tokenCacheToken("slow"), nil
		})
		if err != nil || tok.Token.Reveal() != "slow" {
			t.Fatalf("slow key = %q, %v", tok.Token.Reveal(), err)
		}
	})
}

func TestTokenCacheWaiterMintsItselfWhenTheMintItAwaitedFailed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache := newTokenCache(func() time.Time { return tokenCacheNow })
		key := tokenCacheKey{registrationID: 1, installationID: 2, repositoryID: 3}
		release := make(chan struct{})
		firstErr := make(chan error)
		go func() {
			_, err := cache.get(context.Background(), key, func() (InstallationToken, error) {
				<-release
				return InstallationToken{}, errors.New("mint failed")
			})
			firstErr <- err
		}()
		synctest.Wait()
		second := make(chan InstallationToken)
		go func() {
			tok, err := cache.get(context.Background(), key, func() (InstallationToken, error) {
				return tokenCacheToken("second"), nil
			})
			if err != nil {
				t.Error(err)
			}
			second <- tok
		}()
		synctest.Wait()
		close(release)
		if err := <-firstErr; err == nil {
			t.Error("failed mint returned no error")
		}
		if got := (<-second).Token.Reveal(); got != "second" {
			t.Errorf("waiting caller token = %q, want its own mint", got)
		}
	})
}
