package esmcontrol

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeLifecycleQueueBinding(t *testing.T) {
	body := []byte("reference")
	cmd := Command{Method: http.MethodPost, SessionID: "s", ManagerID: "s", RemoteSessionID: "r", Path: RuntimeLifecyclePath, Body: body}
	if cmd.BindLifecycle(httptest.NewRequest(http.MethodPost, RuntimeLifecyclePath, nil)) {
		t.Fatal("ordinary request accepted")
	}
	req, err := NewLifecycleRequest(t.Context(), "s", "r", body)
	if err != nil || !cmd.BindLifecycle(req) {
		t.Fatal("direct command rejected")
	}
	cmd.ManagerID = "manager"
	if cmd.BindLifecycle(req) {
		t.Fatal("manager queue accepted")
	}
	cmd.ManagerID = "s"
	body[0] = 'X'
	if cmd.BindLifecycle(req) {
		t.Fatal("changed reference accepted")
	}
}
