package provisioner

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionProcessEnvironmentExcludesProvisionerAPIKey(t *testing.T) {
	env := sessionProcessEnvironment(
		[]string{"AGENTAPI_KEY=parent-secret", "PROVISIONER_TOKEN=provisioner-secret", "SESSION_CONTROL_TOKEN=session-secret", "NETWORK_FILTER_CONTROL_TOKEN=filter-secret", "REMOVE_ME=parent", "PATH=/bin"},
		[]string{"REMOVE_ME"},
		map[string]string{
			"AGENTAPI_KEY":                  "overlay-secret",
			"PROVISIONER_TOKEN":             "overlay-provisioner-secret",
			"SESSION_CONTROL_TOKEN":         "overlay-session-secret",
			"NETWORK_FILTER_CONTROL_TOKEN":  "overlay-filter-secret",
			"NETWORK_FILTER_CONTROL_SOCKET": "/run/nfa/control.sock",
			"AGENTAPI_PROXY_ENDPOINT":       "http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock",
		},
	)

	require.Contains(t, env, "PATH=/bin")
	require.Contains(t, env, "AGENTAPI_PROXY_ENDPOINT=http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock")
	require.NotContains(t, env, "AGENTAPI_KEY=parent-secret")
	require.NotContains(t, env, "AGENTAPI_KEY=overlay-secret")
	require.NotContains(t, env, "PROVISIONER_TOKEN=provisioner-secret")
	require.NotContains(t, env, "SESSION_CONTROL_TOKEN=session-secret")
	require.NotContains(t, env, "NETWORK_FILTER_CONTROL_TOKEN=filter-secret")
	require.NotContains(t, env, "PROVISIONER_TOKEN=overlay-provisioner-secret")
	require.NotContains(t, env, "SESSION_CONTROL_TOKEN=overlay-session-secret")
	require.NotContains(t, env, "NETWORK_FILTER_CONTROL_TOKEN=overlay-filter-secret")
	require.NotContains(t, env, "NETWORK_FILTER_CONTROL_SOCKET=/run/nfa/control.sock")
	require.NotContains(t, env, "REMOVE_ME=parent")
}
