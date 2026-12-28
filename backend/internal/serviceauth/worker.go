// Package serviceauth authenticates internal services independently of users.
// There is deliberately no context setter or caller-selected service kind.
package serviceauth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
)

type Kind uint8

const (
	Worker Kind = iota + 1
	SlackWorker
	ParentProxy
)

type requestKey struct{}
type Principal struct {
	request *requestKeyID
}
type requestKeyID struct {
	parent *ParentRequest
	kind   Kind
	done   <-chan struct{}
}

func (p Principal) Kind() Kind {
	if p.request == nil {
		return 0
	}
	return p.request.kind
}

func FromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil || ctx.Err() != nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(requestKey{}).(Principal)
	if !ok || p.request == nil {
		return Principal{}, false
	}
	select {
	case <-p.request.done:
		return Principal{}, false
	default:
		return p, true
	}
}

func (p Principal) Matches(ctx context.Context) bool {
	current, ok := FromContext(ctx)
	return ok && p == current
}

// Workers is constructed once from trusted server configuration.
type Workers struct{ control, slack string }

func NewWorkers(control, slack string) Workers { return Workers{control, slack} }

func (w Workers) accepts(r *http.Request, expected string) bool {
	if r == nil || r.Context().Err() != nil || strings.TrimSpace(expected) == "" || w.control == w.slack {
		return false
	}
	values := r.Header.Values(echo.HeaderAuthorization)
	if len(values) != 1 {
		return false
	}
	provided, ok := strings.CutPrefix(values[0], "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (w Workers) AcceptsControl(r *http.Request) bool { return w.accepts(r, w.control) }
func (w Workers) Control(next echo.HandlerFunc) echo.HandlerFunc {
	return w.authenticate(Worker, w.control, next)
}
func (w Workers) Slack(next echo.HandlerFunc) echo.HandlerFunc {
	return w.authenticate(SlackWorker, w.slack, next)
}
func (w Workers) authenticate(kind Kind, expected string, next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		r := c.Request()
		if !w.accepts(r, expected) || r.Context().Value(requestKey{}) != nil {
			return c.NoContent(http.StatusUnauthorized)
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		p := Principal{&requestKeyID{kind: kind, done: ctx.Done()}}
		c.SetRequest(r.WithContext(context.WithValue(ctx, requestKey{}, p)))
		c.Response().Header().Set("Cache-Control", "no-store")
		return next(c)
	}
}
