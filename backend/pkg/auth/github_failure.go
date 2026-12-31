package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
)

// Never retain upstream response bodies or transport errors in a shared failure.
type githubFailure struct {
	status  int
	message string
	retryAt time.Time
}

func (e *githubFailure) Error() string { return e.message }

// GitHubUnavailable maps transport and malformed response failures to a safe retryable error.
func GitHubUnavailable(err error) error {
	status := http.StatusServiceUnavailable
	message := "GitHub authentication temporarily unavailable"
	if os.IsTimeout(err) {
		status = http.StatusGatewayTimeout
		message = "GitHub authentication timed out"
	}
	return &githubFailure{status, message, time.Now().Add(10 * time.Second)}
}

// GitHubResponseError classifies a GitHub authentication response, consuming only error bodies.
func GitHubResponseError(resp *http.Response) error {
	code := resp.StatusCode
	if code >= 200 && code < 300 {
		return nil
	}
	now := time.Now()
	var retry time.Time
	raw := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil {
		retry = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(raw); err == nil {
		retry = date
	}
	remaining := resp.Header.Get("X-RateLimit-Remaining")
	reset, _ := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	failure := &githubFailure{503, "GitHub authentication temporarily unavailable", now.Add(10 * time.Second)}
	switch code {
	case 401:
		failure = &githubFailure{401, "Authentication required", time.Time{}}
	case 403, 429:
		limited := code == 429 || remaining == "0" || !retry.IsZero()
		if !limited {
			var body struct{ Message string }
			if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&body) == nil {
				limited = strings.Contains(strings.ToLower(body.Message), "rate limit")
			}
		}
		if !limited {
			failure = &githubFailure{403, "GitHub access denied", time.Time{}}
			break
		}
		if remaining == "0" && reset > now.Unix() && reset > retry.Unix() {
			retry = time.Unix(reset, 0)
		}
		if !retry.After(now) {
			retry = now.Add(time.Minute)
		}
		failure = &githubFailure{429, "GitHub API rate limit exceeded", retry}
	default:
		if code == 504 || code == 408 {
			failure.status = 504
			failure.message = "GitHub authentication timed out"
		}
		if retry.After(now) {
			failure.retryAt = retry
		}
	}
	log.Printf("GitHub auth upstream_status=%d result=%d exhausted=%t reset=%d retry_at=%v", code, failure.status, remaining == "0", reset, failure.retryAt)
	return fmt.Errorf("GitHub HTTP %d: %w", code, failure)
}

// GitHubHTTPError preserves the normal unauthorized path (including its abuse limiter).
func GitHubHTTPError(c echo.Context, err error) *echo.HTTPError {
	var failure *githubFailure
	if !errors.As(err, &failure) || failure.status == 401 {
		return nil
	}
	message := failure.message
	if !failure.retryAt.IsZero() {
		seconds := max(1, int(math.Ceil(time.Until(failure.retryAt).Seconds())))
		c.Response().Header().Set("Retry-After", strconv.Itoa(seconds))
		message += fmt.Sprintf(". Retry after %s", failure.retryAt.UTC().Format(time.RFC3339))
	}
	return echo.NewHTTPError(failure.status, message)
}
