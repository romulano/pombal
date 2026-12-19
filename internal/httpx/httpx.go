package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"pombal/internal/core"
)

const (
	defaultUserAgent = "pombal/0.1 (+temporary-mail aggregator)"
	maxBodyBytes     = 10 << 20
)

type Client struct {
	HTTP       *http.Client
	Limiter    *rate.Limiter
	UserAgent  string
	MaxRetries int
	BaseDelay  time.Duration
}

type Options struct {
	RatePerSecond float64
	Burst         int
	Timeout       time.Duration
	UserAgent     string
}

func New(o Options) *Client {
	if o.Timeout == 0 {
		o.Timeout = 20 * time.Second
	}
	if o.UserAgent == "" {
		o.UserAgent = defaultUserAgent
	}
	var lim *rate.Limiter
	if o.RatePerSecond > 0 {
		burst := o.Burst
		if burst < 1 {
			burst = 1
		}
		lim = rate.NewLimiter(rate.Limit(o.RatePerSecond), burst)
	}
	return &Client{
		HTTP:       &http.Client{Timeout: o.Timeout},
		Limiter:    lim,
		UserAgent:  o.UserAgent,
		MaxRetries: 3,
		BaseDelay:  500 * time.Millisecond,
	}
}

type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("http %d: %s", e.Status, e.Body)
}

func (e *StatusError) Unwrap() error {
	switch {
	case e.Status == http.StatusNotFound:
		return core.ErrNotFound
	case e.Status == http.StatusTooManyRequests:
		return core.ErrRateLimited
	case e.Status >= 500:
		return core.ErrUnavailable
	}
	return nil
}

func StatusOf(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status
	}
	return 0
}

type Request struct {
	Method  string
	URL     string
	Header  http.Header
	JSON    any
	Form    []byte
	FormCT  string
	Retries *int
}

// Do sends the request, retrying on 429/5xx/network errors, and decodes a JSON
// response into out (when out is non-nil). Non-2xx responses return *StatusError.
func (c *Client) Do(ctx context.Context, r Request, out any) error {
	body, err := c.DoRaw(ctx, r)
	if err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response from %s: %w", r.URL, err)
	}
	return nil
}

func (c *Client) DoRaw(ctx context.Context, r Request) ([]byte, error) {
	var payload []byte
	contentType := ""
	switch {
	case r.JSON != nil:
		b, err := json.Marshal(r.JSON)
		if err != nil {
			return nil, err
		}
		payload, contentType = b, "application/json"
	case r.Form != nil:
		payload, contentType = r.Form, r.FormCT
	}

	retries := c.MaxRetries
	if r.Retries != nil {
		retries = *r.Retries
	}

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			delay := c.BaseDelay * time.Duration(1<<(attempt-1))
			if ra := retryAfter(lastErr); ra > 0 {
				delay = ra
			}
			if delay > 15*time.Second {
				delay = 15 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		if c.Limiter != nil {
			if err := c.Limiter.Wait(ctx); err != nil {
				return nil, err
			}
		}

		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, reader)
		if err != nil {
			return nil, err
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", c.UserAgent)
		}
		if req.Header.Get("Accept") == "" {
			req.Header.Set("Accept", "application/json")
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("%w: %v", core.ErrUnavailable, err)
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("%w: read body: %v", core.ErrUnavailable, readErr)
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return data, nil
		}
		se := &StatusError{Status: resp.StatusCode, Body: truncate(string(data), 300)}
		lastErr = &retryableError{err: se, after: parseRetryAfter(resp.Header.Get("Retry-After"))}
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return nil, se
		}
	}
	var re *retryableError
	if errors.As(lastErr, &re) {
		return nil, re.err
	}
	return nil, lastErr
}

type retryableError struct {
	err   error
	after time.Duration
}

func (e *retryableError) Error() string { return e.err.Error() }
func (e *retryableError) Unwrap() error { return e.err }

func retryAfter(err error) time.Duration {
	var re *retryableError
	if errors.As(err, &re) {
		return re.after
	}
	return 0
}

func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
