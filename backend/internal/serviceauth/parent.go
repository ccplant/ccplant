package serviceauth

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
)

// ParentRequest is the sole runtime authority of a verified parent proxy.
// The forwarded scope narrows the signed operation to one session.
type ParentRequest struct {
	Method, URI, SessionID, User, Team string
}

func (p Principal) Parent() (ParentRequest, bool) {
	if p.Kind() != ParentProxy || p.request.parent == nil {
		return ParentRequest{}, false
	}
	return *p.request.parent, true
}

// AuthenticateParent verifies the existing parent protocol. A verified but
// unsupported request must not fall through to interactive authentication.
func AuthenticateParent(r *http.Request, secret, sessionID string) (context.Context, bool) {
	ctx := r.Context()
	sig := r.Header.Get("X-Hub-Signature-256")
	ts := r.Header.Get(hmacutil.TimestampHeader)
	if secret == "" || sig == "" || hmacutil.ValidateTimestamp(ts) != nil {
		return ctx, false
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return ctx, false
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	uri := r.URL.RequestURI()
	if !hmacutil.Verify([]byte(secret), hmacutil.BuildMessage(r.Method, uri, ts, body), sig) {
		return ctx, false
	}
	user, team := r.Header.Get("X-Forwarded-User"), r.Header.Get("X-Forwarded-Team")
	if ctx.Err() != nil || ctx.Done() == nil || ctx.Value(requestKey{}) != nil {
		return ctx, true
	}
	if len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("X-Hub-Signature-256")) != 1 || len(r.Header.Values(hmacutil.TimestampHeader)) != 1 {
		return ctx, true
	}
	if len(r.Header.Values("X-Forwarded-User")) != 1 || len(r.Header.Values("X-Forwarded-Team")) > 1 {
		return ctx, true
	}
	if user == "" || user == "anonymous" || strings.TrimSpace(user) != user || strings.TrimSpace(team) != team || strings.ContainsAny(user+team, ",\r\n") {
		return ctx, true
	}
	if sessionID == "" || sessionID == "." || sessionID == ".." || strings.ContainsAny(sessionID, "/\\?#%") {
		return ctx, true
	}
	path := "/sessions/" + sessionID
	switch r.Method {
	case http.MethodPost:
		path += "/resume"
	case http.MethodDelete:
		if len(body) != 0 {
			return ctx, true
		}
	default:
		return ctx, true
	}
	if uri != path && uri != "/api/v1"+path {
		return ctx, true
	}
	target := ParentRequest{r.Method, uri, sessionID, user, team}
	p := Principal{&requestKeyID{kind: ParentProxy, done: ctx.Done(), parent: &target}}
	return context.WithValue(ctx, requestKey{}, p), true
}
