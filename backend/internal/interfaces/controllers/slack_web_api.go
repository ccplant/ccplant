package controllers

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/labstack/echo/v4"
)

// Forward to Slack's fixed Web API origin. Slack issues the separate URL for
// file uploads, and clients send the file directly to that URL.
func forwardSlackWebAPI(c echo.Context, method string, query url.Values, token string) error {
	in := c.Request()
	query.Del("generation")
	query.Del("token")
	endpoint := url.URL{Scheme: "https", Host: "slack.com", Path: "/api/" + method, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(in.Context(), in.Method, endpoint.String(), in.Body)
	if err != nil {
		return echo.ErrBadRequest
	}
	req.ContentLength = in.ContentLength
	req.Header.Set("Authorization", "Bearer "+token)
	for _, name := range []string{"Accept", "Content-Type", "Content-Encoding", "User-Agent"} {
		if value := in.Header.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	resp, err := slackPostingHTTPClient.Do(req)
	if err != nil {
		return echo.ErrBadGateway
	}
	defer func() { _ = resp.Body.Close() }()
	const maxResponse = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || bytes.Contains(raw, []byte(token)) {
		return echo.ErrBadGateway
	}
	for _, name := range []string{"Retry-After", "X-Slack-Req-Id", "X-OAuth-Scopes", "X-Accepted-OAuth-Scopes"} {
		if value := resp.Header.Get(name); value != "" && !strings.Contains(value, token) {
			c.Response().Header().Set(name, value)
		}
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" || strings.Contains(contentType, token) {
		contentType = "application/octet-stream"
	}
	return c.Blob(resp.StatusCode, contentType, raw)
}
