//go:build e2e

package api_test

import "testing"

func TestSlackBotOpenAPI(t *testing.T) {
	var spec struct {
		Paths map[string]struct {
			Post *struct {
				OperationID string `json:"operationId"`
			} `json:"post"`
		} `json:"paths"`
	}
	request(t, client(t), "GET", "/public/openapi.json", nil, &spec, 200)
	if spec.Paths["/hooks/slack/{id}"].Post != nil {
		t.Error("OpenAPI advertises unsupported POST /hooks/slack/{id}")
	}
	for path, want := range map[string]string{
		"/slackbots":         "createSlackBot",
		"/hooks/custom/{id}": "handleCustomWebhook",
	} {
		if post := spec.Paths[path].Post; post == nil || post.OperationID != want {
			t.Errorf("expected POST %s with operationId %s", path, want)
		}
	}
}
