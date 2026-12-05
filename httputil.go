package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errNotFound = errors.New("not found")

// userAgent identifies the tool to web services. MusicBrainz and the Internet
// Archive ask for contact information; set it with setContact.
var userAgent = "flac2alac/" + version

func setContact(contact string) {
	userAgent = "flac2alac/" + version
	if c := strings.TrimSpace(contact); c != "" {
		userAgent += " ( " + c + " )"
	}
}

// errThrottled reports that a service refused requests (403 or 429), which
// means we must back off instead of retrying.
type errThrottled struct {
	Status     int
	RetryAfter time.Duration
}

func (e *errThrottled) Error() string {
	return fmt.Sprintf("refused by server (HTTP %d)", e.Status)
}

func retryAfter(h http.Header) time.Duration {
	if secs, err := strconv.Atoi(h.Get("Retry-After")); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		return time.Until(t)
	}
	return 0
}

// rateLimiter spaces requests at least interval apart (shared across goroutines).
type rateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func (r *rateLimiter) wait(ctx context.Context) error {
	if r == nil || r.interval <= 0 {
		return ctx.Err()
	}
	r.mu.Lock()
	now := time.Now()
	t := r.next
	if t.Before(now) {
		t = now
	}
	r.next = t.Add(r.interval)
	r.mu.Unlock()

	d := time.Until(t)
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type httpGetter struct {
	client  *http.Client
	limiter *rateLimiter
	// retryDelay is the base back-off delay for 429/503/network errors.
	retryDelay time.Duration
	attempts   int
	// failFast returns errThrottled on 429 instead of retrying.
	failFast bool
}

func newHTTPGetter(interval time.Duration) *httpGetter {
	return &httpGetter{
		client:     &http.Client{Timeout: 2 * time.Minute},
		limiter:    &rateLimiter{interval: interval},
		retryDelay: 2 * time.Second,
		attempts:   6,
	}
}

// get performs a GET with rate limiting and retries, returning up to maxBytes of the body.
// Transient failures (network errors, 429, 5xx) are retried with exponential
// back-off, honoring Retry-After when the server sends it. 403 (and 429 when
// failFast is set) returns *errThrottled immediately.
func (g *httpGetter) get(ctx context.Context, url, accept string, maxBytes int64) ([]byte, error) {
	var lastErr error
	var wait time.Duration
	for i := 0; i < max(g.attempts, 1); i++ {
		if i > 0 {
			if wait <= 0 {
				wait = g.retryDelay << (i - 1)
			}
			wait = min(wait, 30*time.Second)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			wait = 0
		}
		if err := g.limiter.wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := g.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return nil, errNotFound
		case resp.StatusCode == http.StatusForbidden,
			resp.StatusCode == http.StatusTooManyRequests && g.failFast:
			return nil, &errThrottled{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header)}
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
			wait = retryAfter(resp.Header)
			continue
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
		}
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if int64(len(body)) > maxBytes {
			return nil, fmt.Errorf("GET %s: response larger than %d bytes", url, maxBytes)
		}
		return body, nil
	}
	return nil, lastErr
}

func (g *httpGetter) getJSON(ctx context.Context, url string, out any) error {
	body, err := g.get(ctx, url, "application/json", 32<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding %s: %w", url, err)
	}
	return nil
}
