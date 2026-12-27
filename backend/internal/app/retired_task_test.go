package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/di"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRetiredTaskRoutes(t *testing.T) {
	e := echo.New()
	s := &Server{config: &config.Config{}, container: &di.Container{}, persistenceClient: fake.NewSimpleClientset()}
	require.NoError(t, NewRouter(e, s).RegisterRoutes())
	for _, route := range e.Routes() {
		for _, part := range strings.Split(route.Path, "/") {
			if part == "tasks" || part == "task-groups" {
				t.Fatalf("retired route %s", route.Path)
			}
		}
	}
	for _, base := range []string{"/tasks", "/task-groups"} {
		for _, path := range []string{base, base + "/fixture", base + "/fixture/retry"} {
			for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
				require.Equal(t, http.StatusNotFound, rec.Code, "%s %s", method, path)
			}
		}
	}
}
