package controllers

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type sessionShareLookup struct {
	repositories.ShareRepository
	share *entities.SessionShare
}

func (r sessionShareLookup) Runtime(req *http.Request, id string, g auth.ShareLookupGrant) (auth.ShareRuntimeGrant, bool) {
	if id != r.share.SessionID() {
		return auth.ShareRuntimeGrant{}, false
	}
	return g.Runtime(req, r.share)
}

func TestSessionShareRuntimePermissions(t *testing.T) {
	const sessionID = "shared-session"
	const teamID = "team-a"
	read := entities.PermissionSessionRead
	update := entities.PermissionSessionUpdate
	member := entities.NewServiceAccountUser("member", teamID, []entities.Permission{read, update})
	outsider := entities.NewServiceAccountUser("outsider", "team-b", []entities.Permission{read, update})
	viewer := entities.NewServiceAccountUser("viewer", teamID, []entities.Permission{read})
	prompt := `{"jsonrpc":"2.0","id":1,"Method":"session/cancel","method":"session/prompt","params":{"sessionId":"agent","prompt":[]}}`
	cases := []struct {
		name               string
		user               *entities.User
		mode               entities.SessionShareMode
		method, path, body string
		allowed            bool
	}{
		{"member can read", member, entities.ShareReadOnly, http.MethodGet, "/messages", "", true},
		{"member cannot write in read only", member, entities.ShareReadOnly, http.MethodPost, "/rpc", prompt, false},
		{"member can prompt", member, entities.ShareReadWrite, http.MethodPost, "/rpc", prompt, true},
		{"read only credential cannot prompt", viewer, entities.ShareReadWrite, http.MethodPost, "/rpc", prompt, false},
		{"other team cannot read", outsider, entities.ShareReadOnly, http.MethodGet, "/messages", "", false},
		{"anonymous cannot read", nil, entities.ShareReadOnly, http.MethodGet, "/messages", "", false},
		{"legacy link grants no canonical access", member, "", http.MethodGet, "/messages", "", false},
		{"administrative route stays restricted", member, entities.ShareReadWrite, http.MethodGet, "/herdr/events", "", false},
		{"other RPC methods stay restricted", member, entities.ShareReadWrite, http.MethodPost, "/rpc", `{"jsonrpc":"2.0","method":"session/cancel"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			share := entities.NewSessionShare(sessionID, "owner")
			share.Mode, share.TeamID = tc.mode, teamID
			controller := NewShareController(nil, sessionShareLookup{share: share})
			ctx := echo.New().NewContext(httptest.NewRequest(tc.method, "/"+sessionID+tc.path, strings.NewReader(tc.body)), httptest.NewRecorder())
			if tc.user != nil {
				authenticateShareTest(t, ctx, tc.user)
			}
			if got := controller.allowsRuntime(ctx, sessionID); got != tc.allowed {
				t.Fatalf("allowed = %v, want %v", got, tc.allowed)
			}
			if tc.allowed && tc.path == "/rpc" {
				body, err := io.ReadAll(ctx.Request().Body)
				if err != nil || strings.Contains(string(body), "session/cancel") {
					t.Fatalf("runtime received an unauthorized field: %s, err: %v", body, err)
				}
			}
			expired := time.Now().Add(-time.Minute)
			share.SetExpiresAt(&expired)
			if controller.sharedMode(ctx, sessionID).Valid() {
				t.Fatal("expired grant still provides access")
			}
		})
	}
}

func TestSharedRuntimeHonorsSessionRestartHold(t *testing.T) {
	store := &restartStoreStub{cfg: core.Configuration{
		SessionID: "shared", UserID: "owner", Scope: "user", Phase: "paused",
	}}
	controller := NewSessionController(nil, nil, WithSessionRunnerStore(store))
	share := entities.NewSessionShare("shared", "owner")
	share.TeamID, share.Mode = "team-a", entities.ShareReadOnly
	controller.SetShareController(NewShareController(nil, sessionShareLookup{share: share}))

	e := echo.New()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/shared/messages", nil), httptest.NewRecorder())
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("shared")
	authenticateShareTest(t, ctx, entities.NewServiceAccountUser("member", "team-a", []entities.Permission{
		entities.PermissionSessionRead,
	}))
	if err := controller.RouteToSession(ctx); err == nil || err.(*echo.HTTPError).Code != http.StatusLocked {
		t.Fatalf("runtime should reach the paused state check, got %v", err)
	}

	ctx.SetRequest(httptest.NewRequest(http.MethodPost, "/shared/rpc", nil))
	if err := controller.RouteToSession(ctx); err == nil || err.(*echo.HTTPError).Code != http.StatusForbidden {
		t.Fatalf("read-only grant must not reach the runtime write path, got %v", err)
	}

	ctx.SetRequest(httptest.NewRequest(http.MethodDelete, "/sessions/shared", nil))
	if err := controller.DeleteSession(ctx); err == nil || err.(*echo.HTTPError).Code != http.StatusForbidden {
		t.Fatalf("shared grant must not authorize lifecycle operations, got %v", err)
	}
}

func authenticateShareTest(t *testing.T, c echo.Context, u *entities.User) {
	t.Helper()
	c.Request().Header.Set("X-API-Key", "test-share")
	service := &MockAuthService{validateAPIKey: func(context.Context, string) (*entities.User, error) { return u, nil }}
	if err := auth.AuthMiddleware(&config.Config{}, service)(func(echo.Context) error { return nil })(c); err != nil {
		t.Fatal(err)
	}
}

func TestShareRevokeDeniedBeforeSessionLookup(t *testing.T) {
	actor := entities.NewServiceAccountUser("recipient", "team-a", []entities.Permission{entities.PermissionShareView, entities.PermissionSharePrompt})
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodDelete, "/sessions/private/share", nil), httptest.NewRecorder())
	ctx.SetParamNames("sessionId")
	ctx.SetParamValues("private")
	authenticateShareTest(t, ctx, actor)
	// No session or share repository should be consulted for this credential.
	err := NewShareController(nil, nil).DeleteShare(ctx)
	if e, ok := err.(*echo.HTTPError); !ok || e.Code != http.StatusForbidden {
		t.Fatalf("revoke without permission returned %v, want 403", err)
	}
}
