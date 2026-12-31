package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

// StockMetadata deliberately omits the runtime credential and startup
// settings. It must never race the runner client as a second provisioner.
func stockMetadataOnly(s *sessionsettings.SessionSettings) bool {
	return s != nil && s.ParentRuntime != nil && s.ParentRuntime.Enabled && s.ParentRuntime.Token == ""
}

// Keep the proof outside the repository, in the .session-state-* namespace
// excluded from workspace snapshots. Hold a separate lock for the entire
// assignment so a replacement waits for the old Pod to release the volume
// without blocking checkpoint writers.
func lockRunnerVolume() (string, func(), error) {
	volume := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH"))
	dir := filepath.Join(filepath.Dir(volume), ".session-state-runner")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", nil, errors.New("invalid runner state directory")
	}
	release, err := sessionstate.LockVolume(dir)
	return filepath.Join(dir, "allocation.json"), release, err
}

func saveRunnerRecovery(path, runner string, claim *runnerClaimResponse) error {
	a := claim.Allocation
	r := sessionsettings.RunnerRecovery{AllocationID: a.AllocationID, SessionID: a.SessionID,
		ManagerID: a.ManagerID, RunnerID: runner, Generation: a.Generation}
	r.Sign(claim.RuntimeToken)
	if r.Proof == "" || claim.Settings.Session.ID != a.SessionID {
		return errors.New("incomplete runner allocation")
	}
	file, err := os.CreateTemp(filepath.Dir(path), "allocation-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	err = json.NewEncoder(file).Encode(r)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func readRunnerRecovery(path, runner string, mounted *sessionsettings.SessionSettings) (sessionsettings.RunnerRecovery, error) {
	var r sessionsettings.RunnerRecovery
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return r, err
	}
	defer func() { _ = f.Close() }()
	const maxBytes = 4096
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return r, errors.New("invalid runner recovery file")
	}
	body, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	m := mounted.ParentRuntime
	if err != nil || json.Unmarshal(body, &r) != nil || r.Proof == "" || r.AllocationID == "" ||
		r.RunnerID != runner || r.SessionID == "" || r.SessionID != mounted.Session.ID || r.SessionID != m.SessionID ||
		r.ManagerID == "" || r.ManagerID != m.ManagerID || r.Generation <= 0 || r.Generation != m.Generation ||
		r.SessionID == "." || r.SessionID == ".." || strings.ContainsAny(r.SessionID, "/\\") {
		return r, errors.New("runner recovery does not match mounted assignment")
	}
	return r, nil
}

// Only send the two credentials to the configured parent. Neither the
// projected metadata nor the volume is trusted to select an endpoint.
func fetchRunnerRecovery(ctx context.Context, client *http.Client, cfg PullClientConfig, r sessionsettings.RunnerRecovery) (*runnerClaimResponse, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	parent := &http.Client{Transport: client.Transport, Timeout: 30 * time.Second, CheckRedirect: denyPersistenceRedirect}
	endpoint := cfg.ProxyURL + "/internal/session-runners/allocations/" + url.PathEscape(r.SessionID) + "/recover"
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		authorizeRunnerRequest(req, cfg)
		resp, err := parent.Do(req)
		if err != nil || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			if resp != nil {
				_ = resp.Body.Close()
			}
			log.Printf("[SESSION_RUNNER] Recovery unavailable; retrying current assignment")
			sleepOrDone(ctx, 5*time.Second)
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("runner recovery rejected (HTTP %d)", resp.StatusCode)
		}
		var claim runnerClaimResponse
		if err := json.NewDecoder(resp.Body).Decode(&claim); err != nil {
			return nil, errors.New("invalid runner recovery response")
		}
		a, s := claim.Allocation, claim.Settings
		if s == nil || a.SessionID != r.SessionID || a.ManagerID != r.ManagerID || a.Generation != r.Generation ||
			a.AllocationID != r.AllocationID || !r.Valid(claim.RuntimeToken) || s.Session.ID != r.SessionID || !protectedConversationVolume(s) {
			return nil, errors.New("parent returned a different runner assignment")
		}
		applyRunnerClaimParent(&claim, cfg.ProxyURL)
		// Resume only this volume's existing conversation. A missing snapshot
		// must not silently start a fresh session or replay startup actions.
		s.Session.ResumeFrom = r.SessionID
		s.Session.PersistenceEnabled = true
		s.InitialMessage, s.WebhookPayload, s.Startup.PreScript = "", "", ""
		return &claim, nil
	}
	return nil, ctx.Err()
}

func recoverStockRunner(ctx context.Context, srv *Server, client *http.Client, cfg PullClientConfig, mounted *sessionsettings.SessionSettings) error {
	path, release, err := lockRunnerVolume()
	if err != nil {
		return err
	}
	defer release()
	r, err := readRunnerRecovery(path, cfg.RunnerID, mounted)
	if err != nil {
		return err
	}
	if !srv.claimProvisioning() {
		return fmt.Errorf("runner provisioning is already %s", srv.GetStatus())
	}
	claim, err := fetchRunnerRecovery(ctx, client, cfg, r)
	if err != nil {
		return err
	}
	if claim.Settings.Session.AgentType != mounted.Session.AgentType {
		return errors.New("runner agent type changed")
	}
	log.Printf("[SESSION_RUNNER] Recovered current assignment from parent")
	go runDirectRuntimeClient(ctx, client.Transport, claim.Settings.ParentRuntime, cfg.RunnerID, srv.port, srv)
	srv.runProvision(ctx, claim.Settings)
	<-ctx.Done()
	return ctx.Err()
}
