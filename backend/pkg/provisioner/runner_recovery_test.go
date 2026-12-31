package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

func recoveryFixture(t *testing.T) (*runnerClaimResponse, PullClientConfig, string) {
	t.Helper()
	t.Setenv("AGENTAPI_SESSION_STATE_VOLUME_PATH", filepath.Join(t.TempDir(), ".agentapi", "session-state.tar.zst"))
	cfg := PullClientConfig{RunnerID: "runner", RunnerToken: "runner-secret", RunnerPool: "pool"}
	claim := &runnerClaimResponse{RuntimeToken: "runtime-secret", Settings: &sessionsettings.SessionSettings{
		Env:            map[string]string{"PRIVATE": "private-setting"},
		Session:        sessionsettings.SessionMeta{ID: "public", AgentType: "codex-acp"},
		InitialMessage: "one-time", WebhookPayload: "payload",
	}}
	claim.Settings.Startup.PreScript = "one-time"
	claim.Allocation.AllocationID, claim.Allocation.SessionID = "allocation", "public"
	claim.Allocation.ManagerID, claim.Allocation.Generation = "manager", 3
	applyRunnerClaimParent(claim, "https://untrusted.invalid")
	path, release, err := lockRunnerVolume()
	require.NoError(t, err)
	defer release()
	require.NoError(t, saveRunnerRecovery(path, cfg.RunnerID, claim))
	return claim, cfg, path
}

func TestRunnerRecoveryProofBoundToAssignment(t *testing.T) {
	claim, cfg, path := recoveryFixture(t)
	mounted := claim.Settings.StockMetadata()
	require.True(t, stockMetadataOnly(mounted))
	require.False(t, stockMetadataOnly(claim.Settings))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	for _, secret := range []string{cfg.RunnerToken, claim.RuntimeToken, "one-time", "private-setting", mounted.ParentRuntime.CheckpointToken} {
		require.NotContains(t, string(raw), secret)
	}
	proof, err := readRunnerRecovery(path, cfg.RunnerID, mounted)
	require.NoError(t, err)
	require.True(t, proof.Valid(claim.RuntimeToken))
	require.False(t, proof.Valid(mounted.ParentRuntime.CheckpointToken))
	require.False(t, proof.Valid(cfg.RunnerToken))
	b, err := sessionsettings.MarshalYAML(mounted)
	require.NoError(t, err)
	require.NotContains(t, string(b), proof.Proof)
	for _, mutate := range []func(*sessionsettings.RunnerRecovery){
		func(r *sessionsettings.RunnerRecovery) { r.Generation++ },
		func(r *sessionsettings.RunnerRecovery) { r.SessionID = "other" },
		func(r *sessionsettings.RunnerRecovery) { r.RunnerID = "other" },
		func(r *sessionsettings.RunnerRecovery) { r.ManagerID = "other" },
		func(r *sessionsettings.RunnerRecovery) { r.AllocationID = "other" },
		func(r *sessionsettings.RunnerRecovery) { r.Proof = "" },
	} {
		tampered := proof
		mutate(&tampered)
		require.False(t, tampered.Valid(claim.RuntimeToken))
	}
	_, err = readRunnerRecovery(path, "another", mounted)
	require.Error(t, err)
	mounted.ParentRuntime.Generation++
	_, err = readRunnerRecovery(path, cfg.RunnerID, mounted)
	require.Error(t, err)
}

func TestRunnerRecoveryFetchUsesTrustedParentAndSuppressesReplay(t *testing.T) {
	claim, cfg, path := recoveryFixture(t)
	proof, err := readRunnerRecovery(path, cfg.RunnerID, claim.Settings.StockMetadata())
	require.NoError(t, err)
	parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var got sessionsettings.RunnerRecovery
		if req.Method != http.MethodPost || req.URL.Path != "/internal/session-runners/allocations/public/recover" ||
			req.Header.Get("Authorization") != "Bearer "+cfg.RunnerToken || req.Header.Get("X-Session-Runner-ID") != cfg.RunnerID ||
			json.NewDecoder(req.Body).Decode(&got) != nil || got != proof {
			t.Error("unexpected recovery request")
			w.WriteHeader(403)
			return
		}
		_ = json.NewEncoder(w).Encode(claim)
	}))
	defer parent.Close()
	cfg.ProxyURL = parent.URL
	result, err := fetchRunnerRecovery(t.Context(), parent.Client(), cfg, proof)
	require.NoError(t, err)
	s := result.Settings
	require.Equal(t, cfg.ProxyURL, s.ParentRuntime.Endpoint)
	require.Equal(t, claim.RuntimeToken, s.ParentRuntime.Token)
	require.Equal(t, "private-setting", s.Env["PRIVATE"])
	require.True(t, s.Session.PersistenceEnabled)
	require.Equal(t, "public", s.Session.ResumeFrom)
	require.Empty(t, s.InitialMessage)
	require.Empty(t, s.WebhookPayload)
	require.Empty(t, s.Startup.PreScript)
}

func TestRunnerRecoveryRejectsInvalidOrRevokedAssignment(t *testing.T) {
	for _, test := range []string{"missing", "corrupt", "symlink", "revoked", "redirect", "wrong token", "wrong generation", "wrong owner ID"} {
		t.Run(test, func(t *testing.T) {
			claim, cfg, path := recoveryFixture(t)
			mounted, err := sessionsettings.MarshalYAML(claim.Settings.StockMetadata())
			require.NoError(t, err)
			file := filepath.Join(t.TempDir(), "settings.yaml")
			require.NoError(t, os.WriteFile(file, mounted, 0600))
			var calls atomic.Int32
			parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if !strings.HasSuffix(req.URL.Path, "/recover") {
					t.Error("must not poll, acknowledge, report status or follow redirects")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch test {
				case "revoked":
					http.Error(w, "sensitive error body", http.StatusForbidden)
					return
				case "redirect":
					http.Redirect(w, req, "/other", http.StatusTemporaryRedirect)
					return
				case "wrong token":
					claim.RuntimeToken = "different"
				case "wrong generation":
					claim.Allocation.Generation++
				case "wrong owner ID":
					claim.Settings.Session.ID = "other"
				}
				_ = json.NewEncoder(w).Encode(claim)
			}))
			defer parent.Close()
			cfg.ProxyURL = parent.URL
			want := int32(1)
			switch test {
			case "missing":
				require.NoError(t, os.Remove(path))
				want = 0
			case "corrupt":
				require.NoError(t, os.WriteFile(path, []byte("sensitive error body"), 0600))
				want = 0
			case "symlink":
				require.NoError(t, os.Rename(path, path+".bak"))
				require.NoError(t, os.Symlink(path+".bak", path))
				want = 0
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err = runRunnerClaimClient(ctx, New(0, file), parent.Client(), cfg)
			require.Error(t, err)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			require.NotContains(t, err.Error(), "sensitive error body")
			require.Equal(t, want, calls.Load())
		})
	}
}

func TestRunnerRecoveryLockIndependentOfAutosave(t *testing.T) {
	_, _, path := recoveryFixture(t)
	_, unlock, err := lockRunnerVolume()
	require.NoError(t, err)
	defer unlock()
	available, err := sessionstate.TryRemoveStaleVolumeTemps(filepath.Dir(path))
	require.NoError(t, err)
	require.False(t, available)
	available, err = sessionstate.TryRemoveStaleVolumeTemps(filepath.Dir(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")))
	require.NoError(t, err)
	require.True(t, available)
}
