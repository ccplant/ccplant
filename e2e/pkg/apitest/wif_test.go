package apitest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestWIFTeamSettingsLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       []string
	}{
		{"existing", `{"name":"team"}`, http.StatusOK, []string{"GET"}},
		{"missing", `{"message":"Settings not found"}`, http.StatusNotFound, []string{"GET", "PUT", "DELETE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/settings/team" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				methods = append(methods, r.Method)
				if r.Method == http.MethodGet {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}
			}))
			t.Cleanup(func() {
				server.Close()
				if !slices.Equal(methods, tc.want) {
					t.Errorf("methods %v, want %v", methods, tc.want)
				}
			})
			EnsureWIFTeamSettings(t, &Client{BaseURL: server.URL, HTTP: server.Client()}, "team")
		})
	}
}
