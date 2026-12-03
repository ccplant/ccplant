//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

type settingsSecretMetadata struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Keys        []string `json:"keys"`
	Version     int64    `json:"version"`
	Projections []struct {
		Key string `json:"key"`
	} `json:"projections"`
}

func TestSettingsSecretValuePatch(t *testing.T) {
	c := client(t)
	name := apitest.UniqueName()
	forbidden := []string{name + "-keep-value", name + "-old-value", name + "-remove-value", name + "-new-value", name + "-added-value"}

	var user struct {
		PrincipalID string `json:"principal_id"`
	}
	request(t, c, http.MethodGet, "/user/info", nil, &user, http.StatusOK)
	if user.PrincipalID == "" {
		t.Fatal("authenticated user must have a principal_id")
	}
	settingsName := url.PathEscape(user.PrincipalID)
	collectionPath := "/settings/" + settingsName + "/secrets"

	var createdRaw map[string]json.RawMessage
	request(t, c, http.MethodPost, collectionPath, map[string]any{
		"name": name,
		"values": map[string]string{
			"keep":    forbidden[0],
			"replace": forbidden[1],
			"remove":  forbidden[2],
		},
		"projections": []map[string]any{
			{"key": "keep", "type": "env", "env_name": "E2E_SECRET_KEEP"},
			{"key": "remove", "type": "env", "env_name": "E2E_SECRET_REMOVE"},
		},
	}, &createdRaw, http.StatusCreated)
	created := requireWriteOnlySecretResponse(t, createdRaw, forbidden...)
	if created.ID == "" || created.Version != 1 {
		t.Fatalf("created secret metadata is invalid: id=%q version=%d", created.ID, created.Version)
	}

	itemPath := collectionPath + "/" + url.PathEscape(created.ID)
	deleted := false
	t.Cleanup(func() {
		if deleted {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.Do(ctx, http.MethodDelete, itemPath, nil, nil, http.StatusNoContent, http.StatusNotFound); err != nil {
			t.Errorf("cleanup settings secret failed: %v", err)
		}
	})

	var patchedRaw map[string]json.RawMessage
	request(t, c, http.MethodPatch, itemPath+"/values", map[string]any{
		"base_version": created.Version,
		"values": map[string]any{
			"replace": forbidden[3],
			"added":   forbidden[4],
			"remove":  nil,
		},
	}, &patchedRaw, http.StatusOK)
	patched := requireWriteOnlySecretResponse(t, patchedRaw, forbidden...)
	if patched.Version != 2 {
		t.Fatalf("patched version = %d; want 2", patched.Version)
	}
	if !slices.Equal(patched.Keys, []string{"added", "keep", "replace"}) {
		t.Fatalf("patched keys = %v", patched.Keys)
	}
	if len(patched.Projections) != 1 || patched.Projections[0].Key != "keep" {
		t.Fatalf("patched projections = %+v; deleted-key projection must be removed", patched.Projections)
	}

	request(t, c, http.MethodPatch, itemPath+"/values", map[string]any{
		"base_version": created.Version,
		"values":       map[string]any{"replace": name + "-stale-value"},
	}, nil, http.StatusConflict)
	request(t, c, http.MethodPatch, itemPath+"/values", map[string]any{
		"base_version": patched.Version,
		"values":       map[string]any{"added": nil, "keep": nil, "replace": nil},
	}, nil, http.StatusBadRequest)

	var listedRaw map[string]json.RawMessage
	request(t, c, http.MethodGet, collectionPath, nil, &listedRaw, http.StatusOK)
	listedJSON, err := json.Marshal(listedRaw)
	if err != nil {
		t.Fatal("encode list response")
	}
	for _, value := range forbidden {
		if bytes.Contains(listedJSON, []byte(value)) {
			t.Fatal("settings secret list disclosed a stored value")
		}
	}
	var listed struct {
		Secrets []settingsSecretMetadata `json:"secrets"`
	}
	if err := json.Unmarshal(listedJSON, &listed); err != nil {
		t.Fatal("decode settings secret list")
	}
	found := false
	for _, secret := range listed.Secrets {
		if secret.ID == created.ID {
			found = true
			if secret.Version != patched.Version || !slices.Equal(secret.Keys, patched.Keys) {
				t.Fatalf("listed metadata does not match patch: %+v", secret)
			}
		}
	}
	if !found {
		t.Fatal("patched settings secret was not listed")
	}

	request(t, c, http.MethodDelete, itemPath, nil, nil, http.StatusNoContent)
	deleted = true
}

func requireWriteOnlySecretResponse(t *testing.T, raw map[string]json.RawMessage, forbidden ...string) settingsSecretMetadata {
	t.Helper()
	if _, exists := raw["values"]; exists {
		t.Fatal("settings secret response contains a values field")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal("encode settings secret response")
	}
	for _, value := range forbidden {
		if bytes.Contains(encoded, []byte(value)) {
			t.Fatal("settings secret response disclosed a stored value")
		}
	}
	var metadata settingsSecretMetadata
	if err := json.Unmarshal(encoded, &metadata); err != nil {
		t.Fatal("decode settings secret metadata")
	}
	return metadata
}
