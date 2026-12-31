package app

import (
	"net/http"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/di"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

func TestSettingsManagersRoutePrecedesNamedSettings(t *testing.T) {
	// Enable the production settings routes without performing storage operations.
	server := &Server{
		config:    &config.Config{},
		container: &di.Container{},
		settingsRepo: struct {
			repositories.SettingsRepository
		}{},
	}
	e := echo.New()
	if err := NewRouter(e, server).registerConditionalRoutes(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/settings/managers": "/settings/managers",
		"/settings/alice":    "/settings/:name",
	} {
		ctx := e.NewContext(nil, nil)
		e.Router().Find(http.MethodGet, path, ctx)
		if ctx.Path() != want {
			t.Errorf("GET %s matched %q, want %q", path, ctx.Path(), want)
		}
	}
}
