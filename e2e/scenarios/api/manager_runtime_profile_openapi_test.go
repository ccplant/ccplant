//go:build e2e

package api_test

import "testing"

func TestManagerRuntimeProfileOpenAPI(t *testing.T) {
	var spec struct {
		Paths map[string]struct {
			Get struct {
				OperationID string `json:"operationId"`
			} `json:"get"`
		} `json:"paths"`
	}
	request(t, client(t), "GET", "/public/openapi.json", nil, &spec, 200)
	if _, ok := spec.Paths["/internal/external-session-manager/runtime-profile"]; ok {
		t.Error("OpenAPI advertises the unsupported external manager runtime profile path")
	}
	if got := spec.Paths["/session-managers/{id}"].Get.OperationID; got != "getSessionManager" {
		t.Errorf("GET /session-managers/{id} operationId = %q, want getSessionManager", got)
	}
}
