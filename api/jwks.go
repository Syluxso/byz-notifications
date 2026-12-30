package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/Syluxso/byz-platform/iam"
	"github.com/golang-jwt/jwt/v5"
)

// NewLazyVerifier builds an iam.Verifier whose JWKS fetch does not crash boot
// when byz-iam is temporarily unreachable during simultaneous restarts. It tries
// one non-fatal warm-up at startup, then initializes keyfunc once the JWKS
// endpoint responds 200 OK and caches it for the lifetime of ctx.
func NewLazyVerifier(ctx context.Context, opts iam.Options, logger *slog.Logger) (*iam.Verifier, error) {
	if opts.Keyfunc != nil {
		return iam.NewVerifier(ctx, opts)
	}
	jwksURL := strings.TrimSpace(opts.JWKSURL)
	if jwksURL == "" {
		return nil, errors.New("iam: JWKSURL is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	probeClient := &http.Client{Timeout: 3 * time.Second}
	var (
		mu sync.Mutex
		kf jwt.Keyfunc
	)
	load := func() (jwt.Keyfunc, error) {
		mu.Lock()
		defer mu.Unlock()
		if kf != nil {
			return kf, nil
		}
		// Probe first so we do not cache a rate-limited empty keyfunc while
		// byz-iam is still restarting.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
		if err != nil {
			return nil, fmt.Errorf("iam: jwks request %s: %w", jwksURL, err)
		}
		resp, err := probeClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("iam: jwks %s: %w", jwksURL, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("iam: jwks %s returned %d", jwksURL, resp.StatusCode)
		}
		k, err := keyfunc.NewDefaultCtx(ctx, []string{jwksURL})
		if err != nil {
			return nil, fmt.Errorf("iam: jwks %s: %w", jwksURL, err)
		}
		kf = k.Keyfunc
		return kf, nil
	}

	if _, err := load(); err != nil {
		logger.Warn("jwks unavailable at startup; will retry lazily on first request", "url", jwksURL, "err", err)
	}

	opts.Keyfunc = func(tok *jwt.Token) (any, error) {
		fn, err := load()
		if err != nil {
			return nil, err
		}
		return fn(tok)
	}
	return iam.NewVerifier(ctx, opts)
}
