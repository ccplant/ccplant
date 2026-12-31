//go:build e2e

package api_test

import "testing"

func TestManagerAllocationOpenAPI(t *testing.T) {
	type operation struct {
		OperationID string `json:"operationId"`
	}
	var spec struct {
		Paths map[string]struct {
			Get  operation `json:"get"`
			Post operation `json:"post"`
		} `json:"paths"`
	}
	request(t, client(t), "GET", "/public/openapi.json", nil, &spec, 200)
	if _, ok := spec.Paths["/internal/external-session-manager/allocations/next"]; ok {
		t.Error("OpenAPI advertises the unsupported External Session Manager allocation path")
	}
	if spec.Paths["/available-session-pools"].Get.OperationID != "listAvailableSessionPools" {
		t.Error("expected GET /available-session-pools with operationId listAvailableSessionPools")
	}
	if spec.Paths["/start"].Post.OperationID != "createSession" {
		t.Error("expected POST /start with operationId createSession")
	}
}
