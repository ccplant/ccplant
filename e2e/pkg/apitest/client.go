// Package apitest provides authenticated, bounded HTTP requests for black-box API tests.
package apitest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type Client struct {
	BaseURL             string
	HTTP                *http.Client
	authType, authValue string
}

func FromEnv() (*Client, error) {
	base := os.Getenv("E2E_TARGET_API_URL")
	if base == "" {
		return nil, fmt.Errorf("E2E_TARGET_API_URL is required")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid target API URL")
	}
	kind, value := os.Getenv("E2E_AUTH_TYPE"), os.Getenv("E2E_AUTH_VALUE")
	if kind != "" && kind != "none" && kind != "bearer" && kind != "api-key" {
		return nil, fmt.Errorf("unsupported authentication type")
	}
	if (kind == "bearer" || kind == "api-key") && value == "" {
		return nil, fmt.Errorf("authentication value is required")
	}
	return &Client{BaseURL: strings.TrimRight(base, "/"), authType: kind, authValue: value, HTTP: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// WithBearer returns a client for privileged verification against the same target.
func (c Client) WithBearer(token string) *Client {
	c.authType, c.authValue = "bearer", token
	return &c
}

// Do never includes response bodies, URLs or credential values in errors.
func (c *Client) Do(ctx context.Context, method, path string, input, output any, want ...int) error {
	return c.do(ctx, method, path, "", input, output, nil, want...)
}

// DoMultipartFile sends one file plus string fields without placing their
// contents in errors. It is intended for bounded black-box upload scenarios.
func (c *Client) DoMultipartFile(ctx context.Context, path string, fields map[string]string, fieldName, filename string, file io.Reader, output any, want ...int) error {
	reader, writer := io.Pipe()
	form := multipart.NewWriter(writer)
	done := make(chan error, 1)
	go func() {
		var err error
		for name, value := range fields {
			if err = form.WriteField(name, value); err != nil {
				break
			}
		}
		if err == nil {
			var part io.Writer
			part, err = form.CreateFormFile(fieldName, filename)
			if err == nil {
				_, err = io.Copy(part, file)
			}
		}
		if closeErr := form.Close(); err == nil {
			err = closeErr
		}
		_ = writer.CloseWithError(err)
		done <- err
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, reader)
	if err != nil {
		_ = reader.CloseWithError(err)
		return fmt.Errorf("invalid request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", form.FormDataContentType())
	c.applyAuthentication(req)
	res, err := c.HTTP.Do(req)
	if err != nil {
		_ = reader.CloseWithError(err)
		<-done
		return fmt.Errorf("POST request failed (transport or timeout)")
	}
	defer func() { _ = res.Body.Close() }()
	if err := <-done; err != nil {
		return fmt.Errorf("encode multipart request")
	}
	accepted := false
	for _, status := range want {
		accepted = accepted || res.StatusCode == status
	}
	if !accepted {
		return fmt.Errorf("POST returned HTTP %d; expected %v", res.StatusCode, want)
	}
	if output != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output); err != nil {
			return fmt.Errorf("invalid JSON response")
		}
	}
	return nil
}

// DoIdempotent sends a lifecycle mutation with a caller-controlled retry key.
func (c *Client) DoIdempotent(ctx context.Context, method, path, key string, input, output any, want ...int) error {
	return c.do(ctx, method, path, key, input, output, nil, want...)
}

// DoIdempotentAllowlistedMessage includes an API JSON error message only when
// it exactly matches an explicit non-secret allowlist. This keeps lifecycle
// validation failures actionable without weakening the default no-body rule.
func (c *Client) DoIdempotentAllowlistedMessage(ctx context.Context, method, path, key string, input, output any, safeMessages []string, want ...int) error {
	return c.do(ctx, method, path, key, input, output, safeMessages, want...)
}

func (c *Client) do(ctx context.Context, method, path, idempotencyKey string, input, output any, safeMessages []string, want ...int) error {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return fmt.Errorf("encode request")
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return fmt.Errorf("invalid request")
	}
	req.Header.Set("Accept", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.applyAuthentication(req)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s request failed (transport or timeout)", method)
	}
	defer res.Body.Close()
	ok := false
	for _, v := range want {
		if res.StatusCode == v {
			ok = true
		}
	}
	if !ok {
		var errorBody struct {
			Message string `json:"message"`
		}
		if len(safeMessages) > 0 && json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&errorBody) == nil {
			for _, safe := range safeMessages {
				if errorBody.Message == safe {
					return fmt.Errorf("%s returned HTTP %d; expected %v; API message: %s", method, res.StatusCode, want, safe)
				}
			}
		}
		return fmt.Errorf("%s returned HTTP %d; expected %v", method, res.StatusCode, want)
	}
	if output != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output); err != nil {
			return fmt.Errorf("invalid JSON response")
		}
	}
	return nil
}

func (c *Client) applyAuthentication(req *http.Request) {
	switch c.authType {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.authValue)
	case "api-key":
		req.Header.Set("X-API-Key", c.authValue)
	}
}

func UniqueName() string {
	var b [8]byte
	_, err := rand.Read(b[:])
	if err != nil {
		panic("cannot generate test name")
	}
	return "e2e-" + hex.EncodeToString(b[:])
}
