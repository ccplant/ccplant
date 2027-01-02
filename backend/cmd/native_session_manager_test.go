package cmd

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
)

func TestNativeSessionManagerLocalURL(t *testing.T) {
	tests := []struct {
		name   string
		listen string
		want   string
	}{
		{name: "all IPv4 interfaces", listen: ":8080", want: "http://127.0.0.1:8080"},
		{name: "explicit all IPv4 interfaces", listen: "0.0.0.0:8081", want: "http://127.0.0.1:8081"},
		{name: "all IPv6 interfaces", listen: "[::]:8082", want: "http://127.0.0.1:8082"},
		{name: "explicit loopback", listen: "127.0.0.1:8083", want: "http://127.0.0.1:8083"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nativeSessionManagerLocalURL(tt.listen)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNativeSessionControlRoutesUseBearerAuthAndInternalPathsDoNotFallThrough(t *testing.T) {
	const master = "provisioner-token"
	manager, err := services.NewNativeSessionManager(filepath.Join(t.TempDir(), "state"), "http://127.0.0.1:8080", master, "", "ccplant", false)
	require.NoError(t, err)
	e := echo.New()
	registerNativeSessionControlRoutes(e, manager)

	req := httptest.NewRequest(http.MethodGet, "/internal/session-control/session-a/commands", nil)
	req.Header.Set("Authorization", "Bearer "+nativeSessionControlToken(master, "session-a"))
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusNoContent, recorder.Code)

	unknown := httptest.NewRequest(http.MethodGet, "/internal/not-a-public-session/status", nil)
	unknownRecorder := httptest.NewRecorder()
	e.ServeHTTP(unknownRecorder, unknown)
	require.Equal(t, http.StatusNotFound, unknownRecorder.Code)
}

func nativeSessionControlToken(master, sessionID string) string {
	mac := hmac.New(sha256.New, []byte(master))
	_, _ = mac.Write([]byte("session-control-auth:v1\x00"))
	_, _ = mac.Write([]byte(sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestNativeSessionManagerLocalURLRejectsInvalidListenAddress(t *testing.T) {
	_, err := nativeSessionManagerLocalURL("8080")
	require.Error(t, err)
}

func TestNativeIsolationRegistrationCannotDowngrade(t *testing.T) {
	old := nativeSessionManagerOptions
	defer func() { nativeSessionManagerOptions = old }()
	file := filepath.Join(t.TempDir(), "native.json")
	nativeSessionManagerOptions.configPath = file
	nativeSessionManagerOptions.isolationHelper = ""
	require.NoError(t, os.WriteFile(file, []byte(`{"labels":{"native_isolation":"linux-v1"}}`), 0600))
	require.ErrorContains(t, runNativeSessionManager(NativeSessionManagerCmd, nil), "requires a matching helper")
	require.NoError(t, os.WriteFile(file, []byte(`{"isolation_helper":"/run/test/helper.sock","isolation_https_hosts":["git.example.com"]}`), 0600))
	cfg, err := readNativeConfig(file)
	require.NoError(t, err)
	require.Equal(t, "/run/test/helper.sock", cfg.IsolationHelper)
	require.Equal(t, []string{"git.example.com"}, cfg.IsolationHosts)
}

func TestNativeIsolationConfigPolicy(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		trusted := nativeDaemonConfig{}
		require.NoError(t, trusted.validateIsolation(goos))
		cfg := nativeDaemonConfig{IsolationHelper: "/run/helper.sock"}
		require.Error(t, cfg.validateIsolation(goos))
		for _, policy := range []string{"", "unknown", "linux-v1", "darwin-v1"} {
			cfg.Labels = map[string]string{"native_isolation": policy}
			require.Equal(t, policy == goos+"-v1", cfg.validateIsolation(goos) == nil)
		}
		expected := map[string]string{"native_isolation": goos + "-v1"}
		require.Error(t, validateEnrollmentPolicy(expected, nil))
		require.NoError(t, validateEnrollmentPolicy(expected, expected))
		require.Error(t, validateNativeHelper(goos, "relative", nil, false))
		require.Error(t, validateNativeHelper(goos, cfg.IsolationHelper, nil, true))
		require.Equal(t, goos == "linux", validateNativeHelper(goos, cfg.IsolationHelper, []string{"example.org"}, false) == nil)
	}
	require.NoError(t, validateNativeHelper("darwin", "", nil, true))
}

func TestNativeReinstallRejectsIsolationDowngrade(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "isolated"), []byte("/run/helper.sock"), 0600))
	require.Error(t, checkNativeIsolationMarker(dir, ""))
	require.Error(t, checkNativeIsolationMarker(dir, "/other.sock"))
	require.NoError(t, checkNativeIsolationMarker(dir, "/run/helper.sock"))
}

func TestNativeDefaultHelper(t *testing.T) {
	const socket = "/run/ccplant-native/helper.sock"
	require.Equal(t, socket, defaultNativeHelper("linux"))
	require.Empty(t, defaultNativeHelper("darwin"))
	require.Empty(t, defaultNativeHelper("windows"))
	if runtime.GOOS != "linux" {
		return
	}
	require.Equal(t, socket, nativeManageOpts.isolationHelper)
	require.Equal(t, socket, nativeSessionManagerOptions.isolationHelper)
}

func TestNativeLinuxIsolationStartup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux isolation defaults")
	}
	old := nativeSessionManagerOptions
	t.Cleanup(func() { nativeSessionManagerOptions = old })
	o := &nativeSessionManagerOptions
	o.configPath = filepath.Join(t.TempDir(), "native.json")
	require.NoError(t, os.WriteFile(o.configPath, []byte("{}"), 0600))
	run := func() error { return runNativeSessionManager(NativeSessionManagerCmd, nil) }
	require.ErrorContains(t, run(), "re-enroll")
	o.allowUnisolated = true
	require.ErrorContains(t, run(), "--upstream-url")
	require.NoError(t, os.WriteFile(o.configPath, []byte(`{"isolation_helper":"/nonexistent/ccplant/helper.sock","labels":{"native_isolation":"linux-v1"}}`), 0600))
	require.ErrorContains(t, run(), "cannot disable configured isolation")
	o.allowUnisolated = false
	o.configPath = ""
	o.isolationHelper = filepath.Join(t.TempDir(), "missing.sock")
	o.stateDir = t.TempDir()
	o.upstreamURL = "http://127.0.0.1:1"
	o.connectionToken = "test"
	require.ErrorContains(t, run(), "native isolation helper not idle")
}
