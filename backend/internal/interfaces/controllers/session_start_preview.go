package controllers

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

var previewSecretKeys = map[string]struct{}{
	"api_key": {}, "token": {}, "access_token": {}, "refresh_token": {}, "password": {},
	"secret": {}, "credential": {}, "credentials": {}, "content": {}, "github_token": {},
	"webhook_payload": {}, "hmac_secret": {}, "authorized_team_capability_token": {},
}

// redactSessionStartPreview converts a typed value to its public preview form.
// Environment and header values are always secret because their names are user-defined.
func redactSessionStartPreview(input interface{}) (interface{}, []string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	var value interface{}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, nil, err
	}
	redactions := make([]string, 0)
	settings, _ := input.(*sessionsettings.SessionSettings)
	redactMountedRouting := settings != nil && settings.CompatibleAPISecretMounted
	redactPreviewNode(value, "", false, redactMountedRouting, &redactions)
	sort.Strings(redactions)
	return value, redactions, nil
}

func redactPreviewNode(value interface{}, path string, redactValues, redactMountedRouting bool, redactions *[]string) {
	switch node := value.(type) {
	case map[string]interface{}:
		for key, child := range node {
			childPath := path + "/" + escapeJSONPointer(key)
			keyLower := strings.ToLower(key)
			_, secretKey := previewSecretKeys[keyLower]
			containerSecrets := keyLower == "env" || keyLower == "environment" || keyLower == "headers"
			if redactValues || secretKey || (redactMountedRouting && isMountedRoutingPath(childPath)) {
				node[key] = "<redacted>"
				*redactions = append(*redactions, childPath)
				continue
			}
			redactPreviewNode(child, childPath, containerSecrets, redactMountedRouting, redactions)
		}
	case []interface{}:
		for index, child := range node {
			redactPreviewNode(child, fmt.Sprintf("%s/%d", path, index), redactValues, redactMountedRouting, redactions)
		}
	}
}

func isMountedRoutingPath(path string) bool {
	switch path {
	case "/codex_connection/base_url", "/codex_connection/endpoint_path",
		"/claude_connection/base_url", "/claude_connection/endpoint_path",
		"/pi/connection/base_url", "/pi/connection/endpoint_path",
		"/pi/models_json/providers/ccplant/baseUrl":
		return true
	default:
		return false
	}
}

func escapeJSONPointer(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "~", "~0"), "/", "~1")
}
