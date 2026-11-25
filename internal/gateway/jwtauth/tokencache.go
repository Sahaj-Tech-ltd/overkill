package jwtauth

import (
	"context"
	"errors"
	"sync"
	"time"
)

// TokenCache holds one short-lived access token (Bot Framework app token,
// Google service-account token, Feishu tenant_access_token, DingTalk
// accessToken) and refreshes it Margin before it expires. Fetch returns
// the token and its lifetime. Safe for concurrent use; concurrent callers
// share one refresh.
type TokenCache struct {
	Fetch  func(ctx context.Context) (token string, ttl time.Duration, err error)
	Margin time.Duration // default 5 minutes
	Now    func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (c *TokenCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Token returns a valid token, fetching a new one when needed.
func (c *TokenCache) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	margin := c.Margin
	if margin <= 0 {
		margin = 5 * time.Minute
	}
	if c.token != "" && c.now().Add(margin).Before(c.expires) {
		return c.token, nil
	}
	if c.Fetch == nil {
		return "", errors.New("token cache: no fetch function")
	}
	tok, ttl, err := c.Fetch(ctx)
	if err != nil {
		return "", err
	}
	if tok == "" {
		return "", errors.New("token cache: empty token")
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	// A lifetime shorter than twice the margin would refetch on every
	// call; trust such tokens for half their lifetime instead.
	if ttl <= 2*margin {
		c.expires = c.now().Add(ttl / 2).Add(margin)
	} else {
		c.expires = c.now().Add(ttl)
	}
	c.token = tok
	return tok, nil
}

// Invalidate drops the cached token (after a 401 from the API).
func (c *TokenCache) Invalidate() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}
