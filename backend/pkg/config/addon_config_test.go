package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeAddonConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func TestLoadConfigAddons(t *testing.T) {
	clearAGENTAPIEnvVars(t)
	loaded, err := LoadConfig(writeAddonConfig(t, `
addons:
  repository-review:
    enabled: true
    display_name: Repository review
    publisher: ccplant
    ui_origin: https://repository-review.addons.example.net
    access: authenticated
    icon_url: /assets/addons/repository-review.svg
    capabilities:
      - schedules.read
      - schedules.create
      - schedules.openchat
      - webhooks.read
      - session-profiles.read
    tag_policy:
      required:
        environment: staging
      visible_keys: [environment, repository]
`))
	require.NoError(t, err)
	addon := loaded.Addons["repository-review"]
	require.Equal(t, "https://repository-review.addons.example.net", addon.UIOrigin)
	require.Equal(t, []string{"schedules.read", "schedules.create", "schedules.openchat", "webhooks.read", "session-profiles.read"}, addon.Capabilities)
	require.Equal(t, map[string]string{"environment": "staging"}, addon.TagPolicy.Required)
	require.Equal(t, []string{"environment", "repository"}, addon.TagPolicy.VisibleKeys)
}

func TestLoadConfigRejectsUnsafeAddonConfiguration(t *testing.T) {
	clearAGENTAPIEnvVars(t)
	tests := map[string]string{
		"invalid name":          `addons: {"../escape": {enabled: true, display_name: Bad, ui_origin: https://bad.example.net}}`,
		"origin path":           `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net/app}}`,
		"noncanonical origin":   `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://BAD.example.net:443}}`,
		"unicode origin":        `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://例.example.net}}`,
		"invalid port":          `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net:99999}}`,
		"insecure origin":       `addons: {bad: {enabled: true, display_name: Bad, ui_origin: http://bad.example.net}}`,
		"remote icon":           `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net, icon_url: https://bad.example.net/icon.svg}}`,
		"unknown capability":    `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net, capabilities: [admin.all]}}`,
		"duplicate capability":  `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net, capabilities: [schedules.read, schedules.read]}}`,
		"duplicate origin":      `addons: {one: {enabled: true, display_name: One, ui_origin: https://same.example.net}, two: {enabled: true, display_name: Two, ui_origin: https://same.example.net}}`,
		"reserved tag":          `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net, tag_policy: {required: {ccplant.io/addon: attacker}}}}`,
		"duplicate visible tag": `addons: {bad: {enabled: true, display_name: Bad, ui_origin: https://bad.example.net, tag_policy: {visible_keys: [repository, repository]}}}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := LoadConfig(writeAddonConfig(t, body))
			require.Error(t, err)
		})
	}
}

func TestLoadConfigRejectsLoopbackHTTPAddon(t *testing.T) {
	clearAGENTAPIEnvVars(t)
	_, err := LoadConfig(writeAddonConfig(t, `addons: {dev: {enabled: true, display_name: Dev, ui_origin: http://localhost:4173}}`))
	require.Error(t, err)
}

func TestLoadConfigAddonsFromEnvironment(t *testing.T) {
	clearAGENTAPIEnvVars(t)
	t.Setenv("AGENTAPI_ADDONS", `{"review":{"enabled":true,"display_name":"Review","ui_origin":"https://review.example.com","capabilities":["schedules.read"]}}`)
	loaded, err := LoadConfig("")
	require.NoError(t, err)
	addon := loaded.Addons["review"]
	require.True(t, addon.Enabled)
	require.Equal(t, "https://review.example.com", addon.UIOrigin)
}
