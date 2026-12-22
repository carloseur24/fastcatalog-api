package workers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type httpStatusError struct {
	status int
	body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.status, strings.TrimSpace(e.body))
}

func retryableStatus(status int, body string) bool {
	if status == http.StatusTooManyRequests || status >= 500 {
		return true
	}
	if status == http.StatusForbidden {
		for _, reason := range []string{"rateLimitExceeded", "userRateLimitExceeded", "quotaExceeded"} {
			if strings.Contains(body, reason) {
				return true
			}
		}
	}
	return false
}

func retryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		return retryableStatus(statusErr.status, statusErr.body)
	}
	var netErr interface{ Temporary() bool }
	var timeoutErr interface{ Timeout() bool }
	if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
		return true
	}
	if errors.As(err, &netErr) && netErr.Temporary() {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, fragment := range []string{"connection reset", "connection refused", "no such host", "eai_again", "timeout", "temporary failure", "network is unreachable"} {
		if strings.Contains(lower, fragment) {
			return true
		}
	}
	return false
}

// doRequest performs one HTTP request and returns the body for 2xx responses.
func doRequest(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{status: resp.StatusCode, body: string(payload)}
	}
	return payload, nil
}

func (w *Worker) request(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) ([]byte, error) {
	const attempts = 5
	base := w.RetryBase
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	if client == nil {
		client = w.httpClient
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		payload, err := doRequest(ctx, client, method, url, headers, body)
		if err == nil {
			return payload, nil
		}
		lastErr = err
		if attempt == attempts-1 || !retryableError(err) {
			break
		}
		delay := base << attempt
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		w.logger().Warn("google request retry", "method", method, "url", url, "attempt", attempt+1, "delay", delay, "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}
