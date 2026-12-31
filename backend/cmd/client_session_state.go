package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionstate"
)

var backupSessionStateCmd = &cobra.Command{Use: "backup-session-state", Short: "Back up ACP state through the proxy", Args: cobra.NoArgs, RunE: runBackupSessionState}
var scheduleSessionSuspendCmd = &cobra.Command{Use: "schedule-session-suspend", Short: "Schedule persisted session suspension", Args: cobra.NoArgs, RunE: runScheduleSessionSuspend}

func runScheduleSessionSuspend(_ *cobra.Command, _ []string) error {
	proxy := strings.TrimRight(os.Getenv("PROVISIONER_PROXY_URL"), "/")
	token := os.Getenv("PROVISIONER_TOKEN")
	id := sessionStateRuntimeID()
	if proxy == "" || token == "" || id == "" {
		return fmt.Errorf("PROVISIONER_PROXY_URL, PROVISIONER_TOKEN and AGENTAPI_SESSION_ID are required")
	}
	req, err := internalRequest(http.MethodPost, proxy+"/internal/session-state/"+id+"/suspend", token, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("schedule session suspend failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func runBackupSessionState(_ *cobra.Command, _ []string) error {
	proxy := strings.TrimRight(os.Getenv("SESSION_STATE_PROXY_URL"), "/")
	if proxy == "" {
		proxy = strings.TrimRight(os.Getenv("PROVISIONER_PROXY_URL"), "/")
	}
	token := os.Getenv("PROVISIONER_TOKEN")
	id := sessionStateRuntimeID()
	agentType := os.Getenv("AGENTAPI_AGENT_TYPE")
	if proxy == "" || token == "" || id == "" {
		return fmt.Errorf("PROVISIONER_PROXY_URL, PROVISIONER_TOKEN and AGENTAPI_SESSION_ID are required")
	}
	complete, err := sessionRestoreCompleted(id)
	if err != nil {
		return fmt.Errorf("check session restore completion: %w", err)
	}
	if !complete {
		return fmt.Errorf("session state backup rejected: restore has not completed")
	}
	cwd, err := sessionStateCWD()
	if err != nil {
		return err
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/agentapi"
	}
	var runtime *sessionsettings.ParentRuntimeConfig
	if os.Getenv("CCPLANT_RUNTIME_FROM_STDIN") == "1" {
		runtime = &sessionsettings.ParentRuntimeConfig{}
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 16384)).Decode(runtime); err != nil {
			return fmt.Errorf("runtime identity unavailable")
		}
		snapshot := os.Getenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID")
		if _, err := runtime.PersistenceURL(snapshot); snapshot == "" || err != nil {
			return fmt.Errorf("invalid snapshot runtime")
		}
		token = runtime.Token
	}
	if volumePath := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_STATE_VOLUME_PATH")); volumePath != "" {
		acpID, err := sessionstate.ReadSessionID(cwd)
		if err != nil {
			return err
		}
		if snapshotID := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID")); snapshotID != "" {
			// Pin the complete snapshot before releasing the volume lock. An
			// autosave can replace the path while the template is uploading.
			archive, err := openVolumeArchive(volumePath, func(w io.Writer) error {
				return sessionstate.Pack(w, agentType, acpID, home, cwd)
			})
			if err != nil {
				return err
			}
			defer func() { _ = archive.Close() }()
			return uploadVolumeTemplateSnapshot(proxy, token, id, snapshotID, archive, runtime)
		}
		return writeSessionStateVolume(volumePath, agentType, acpID, home, cwd)
	}
	client := sessionStateHTTPClient()
	strict := os.Getenv("AGENTAPI_REQUIRE_SESSION_STATE_BACKUP") == "1"
	snapshotID := strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID"))
	// Multipart transfer is backed by the execution plane's ordinary session
	// store and is keyed by the runtime session ID. Template snapshots instead
	// stream through the authenticated manager endpoint so it can forward the
	// archive to the parent API's immutable Workspace store under snapshotID.
	if snapshotID == "" {
		direct, err := beginDirectUpload(client, proxy, token, id)
		if err == nil && direct != nil {
			if err := uploadSessionStateDirect(context.Background(), client, proxy, token, id, agentType, readACPSessionID(cwd), home, cwd, *direct); err != nil {
				if strict {
					return fmt.Errorf("session state backup required before suspend: %w", err)
				}
				_, _ = fmt.Fprintf(os.Stderr, "session state backup skipped: direct persistence transfer failed: %v\n", err)
			}
			return nil
		}
		if err != nil {
			if strict {
				return fmt.Errorf("session state backup required before suspend: %w", err)
			}
			_, _ = fmt.Fprintf(os.Stderr, "session state backup skipped: persistence backend is unavailable: %v\n", err)
			return nil
		}
	}
	bodyReader, bodyWriter := io.Pipe()
	go func() {
		bodyWriter.CloseWithError(sessionstate.Pack(bodyWriter, agentType, readACPSessionID(cwd), home, cwd))
	}()
	uploadURL, err := sessionStateUploadURL(proxy, id, snapshotID)
	if runtime != nil {
		uploadURL, err = runtime.PersistenceURL(snapshotID)
	}
	if err != nil {
		_ = bodyReader.Close()
		return err
	}
	req, err := http.NewRequest(http.MethodPut, uploadURL, bodyReader)
	if err != nil {
		_ = bodyReader.Close()
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/zstd")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		if snapshotID != "" {
			return fmt.Errorf("template snapshot upload failed: HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusServiceUnavailable {
			if strict {
				return fmt.Errorf("session state backup required before suspend: persistence backend is unavailable")
			}
			_, _ = fmt.Fprintln(os.Stderr, "session state backup skipped: persistence backend is unavailable")
			return nil
		}
		return fmt.Errorf("session state backup failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func sessionStateHTTPClient() *http.Client {
	// Session state endpoints are exposed by the in-cluster control plane.
	// Workload proxy variables point at the local agent and can turn an
	// otherwise valid snapshot upload into an unrelated HTTP 404.
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}}
}

func sessionStateUploadURL(proxy, runtimeID, snapshotID string) (string, error) {
	target := strings.TrimRight(proxy, "/") + "/internal/session-state/" + url.PathEscape(runtimeID)
	if snapshotID == "" {
		return target, nil
	}
	if !strings.HasPrefix(snapshotID, "tpl_") {
		return "", fmt.Errorf("invalid template snapshot ID")
	}
	return target + "?snapshot_id=" + url.QueryEscape(snapshotID), nil
}

func sessionStateRuntimeID() string {
	if allocatedID := strings.TrimSpace(os.Getenv("AGENTAPI_ALLOCATED_SESSION_ID")); allocatedID != "" {
		return allocatedID
	}
	return strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_ID"))
}

func sessionRestoreCompleted(sessionID string) (bool, error) {
	return sessionRestoreCompletedInDir(os.TempDir(), sessionID)
}

func sessionRestoreCompletedInDir(dir, sessionID string) (bool, error) {
	markerPath := filepath.Join(dir, "agentapi-session-restore-complete-"+sessionID)
	if _, err := os.Stat(markerPath); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	// Direct allocation exposes the allocated runtime ID to this process while
	// provisioning records completion under the public proxy ID. Each workload
	// Pod owns one provisioner, so exactly one completion marker is unambiguous.
	matches, err := filepath.Glob(filepath.Join(dir, "agentapi-session-restore-complete-*"))
	return len(matches) == 1, err
}

func uploadVolumeTemplateSnapshot(proxy, token, runtimeID, snapshotID string, archive io.Reader, runtime ...*sessionsettings.ParentRuntimeConfig) error {
	if !strings.HasPrefix(snapshotID, "tpl_") {
		return fmt.Errorf("invalid template snapshot ID")
	}
	var err error
	target := proxy + "/internal/session-state/" + url.PathEscape(runtimeID) + "?snapshot_id=" + url.QueryEscape(snapshotID)
	if len(runtime) > 0 && runtime[0] != nil {
		target, err = runtime[0].PersistenceURL(snapshotID)
		if err != nil {
			return err
		}
	}
	req, err := internalRequest(http.MethodPut, target, token, archive)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/zstd")
	// SESSION_STATE_PROXY_URL is an in-cluster control endpoint. Workload HTTP
	// proxy variables target the local agent and must not intercept snapshots.
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("template snapshot upload failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

func writeSessionStateVolume(path, agentType, acpSessionID, home, cwd string) error {
	pack := sessionstate.Pack
	if volumeHoldsWorkspace(path, cwd) && strings.TrimSpace(os.Getenv("AGENTAPI_SESSION_TEMPLATE_SNAPSHOT_ID")) == "" {
		pack = sessionstate.PackConversation
	}
	return publishVolumeArchive(path, func(w io.Writer) error { return pack(w, agentType, acpSessionID, home, cwd) })
}

func publishVolumeArchive(path string, write func(io.Writer) error) error {
	archive, err := openVolumeArchive(path, write)
	if err != nil {
		return err
	}
	return archive.Close()
}

func openVolumeArchive(path string, write func(io.Writer) error) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	release, err := sessionstate.LockVolume(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer release()
	if err := sessionstate.RemoveStaleVolumeTemps(filepath.Dir(path)); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "remove stale session state temporary archives: %v\n", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), sessionstate.VolumeTempPattern)
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return nil, err
	}
	return os.Open(path)
}

func volumeHoldsWorkspace(archivePath, cwd string) bool {
	dir := filepath.Dir(archivePath)
	if filepath.Base(dir) != ".agentapi" {
		return false
	}
	rel, err := filepath.Rel(filepath.Dir(dir), cwd)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// sessionStateCWD prefers the provisioner's canonical clone path over the
// hook runner's process directory. ACP hook implementations do not all invoke
// commands from the session workspace.
func sessionStateCWD() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cloneDir := strings.TrimSpace(os.Getenv("AGENTAPI_CLONE_DIR"))
	if cloneDir == "" {
		return cwd, nil
	}
	if info, statErr := os.Stat(filepath.Join(cloneDir, ".git")); statErr == nil && (info.IsDir() || info.Mode().IsRegular()) {
		return cloneDir, nil
	}
	return cwd, nil
}

type directUpload struct {
	UploadID string `json:"upload_id"`
	PartSize int64  `json:"part_size"`
}
type uploadedPart struct {
	Number int32  `json:"number"`
	ETag   string `json:"etag"`
}

func internalRequest(method, url, token string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, url, body)
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, err
}

func beginDirectUpload(client *http.Client, proxy, token, id string) (*directUpload, error) {
	req, err := internalRequest(http.MethodPost, proxy+"/internal/session-state/"+id+"/uploads", token, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotImplemented {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("begin upload HTTP %d", resp.StatusCode)
	}
	var result directUpload
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if result.UploadID == "" || result.PartSize < 5<<20 {
		return nil, fmt.Errorf("invalid multipart response")
	}
	return &result, nil
}

func uploadSessionStateDirect(ctx context.Context, client *http.Client, proxy, token, id, agentType, acpID, home, cwd string, upload directUpload) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, writer := io.Pipe()
	go func() { writer.CloseWithError(sessionstate.Pack(writer, agentType, acpID, home, cwd)) }()
	type job struct {
		number int32
		data   []byte
	}
	jobs := make(chan job, 2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var parts []uploadedPart
	var firstErr error
	worker := func() {
		defer wg.Done()
		for job := range jobs {
			if ctx.Err() != nil {
				continue
			}
			etag, err := uploadDirectPart(ctx, client, proxy, token, id, upload.UploadID, job.number, job.data)
			mu.Lock()
			if err != nil && firstErr == nil {
				firstErr = err
				cancel()
			} else if err == nil {
				parts = append(parts, uploadedPart{Number: job.number, ETag: etag})
			}
			mu.Unlock()
		}
	}
	for range 2 {
		wg.Add(1)
		go worker()
	}
	var number int32 = 1
	for {
		buf := make([]byte, upload.PartSize)
		n, readErr := io.ReadFull(reader, buf)
		if n > 0 {
			select {
			case jobs <- job{number: number, data: buf[:n]}:
				number++
			case <-ctx.Done():
			}
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = readErr
			}
			mu.Unlock()
			cancel()
			break
		}
	}
	close(jobs)
	wg.Wait()
	mu.Lock()
	err := firstErr
	mu.Unlock()
	if err != nil {
		abortDirectUpload(client, proxy, token, id, upload.UploadID)
		return err
	}
	if len(parts) == 0 {
		abortDirectUpload(client, proxy, token, id, upload.UploadID)
		return fmt.Errorf("empty snapshot")
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].Number < parts[j].Number })
	payload, _ := json.Marshal(map[string]any{"parts": parts})
	req, err := internalRequest(http.MethodPost, proxy+"/internal/session-state/"+id+"/uploads/"+upload.UploadID+"/complete", token, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("complete upload HTTP %d", resp.StatusCode)
	}
	return nil
}

func uploadDirectPart(ctx context.Context, client *http.Client, proxy, token, id, uploadID string, number int32, data []byte) (string, error) {
	req, err := internalRequest(http.MethodGet, proxy+"/internal/session-state/"+id+"/uploads/"+uploadID+"/parts/"+strconv.Itoa(int(number)), token, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	var signed struct {
		URL string `json:"url"`
	}
	if resp.StatusCode == http.StatusOK {
		err = json.NewDecoder(resp.Body).Decode(&signed)
	} else {
		err = fmt.Errorf("presign part HTTP %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if err != nil {
		return "", err
	}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.URL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	put.ContentLength = int64(len(data))
	result, err := objectStorageClient(signed.URL, client.Timeout).Do(put)
	if err != nil {
		return "", err
	}
	defer func() { _ = result.Body.Close() }()
	if result.StatusCode/100 != 2 {
		return "", fmt.Errorf("upload part HTTP %d", result.StatusCode)
	}
	return result.Header.Get("ETag"), nil
}

func objectStorageClient(rawURL string, timeout time.Duration) *http.Client {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return &http.Client{Timeout: timeout}
	}
	hostname := parsed.Hostname()
	if strings.Contains(hostname, ".") && !strings.HasSuffix(hostname, ".svc") && !strings.HasSuffix(hostname, ".cluster.local") {
		return &http.Client{Timeout: timeout}
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Client{Timeout: timeout}
	}
	direct := transport.Clone()
	direct.Proxy = nil
	return &http.Client{Timeout: timeout, Transport: direct}
}

func abortDirectUpload(client *http.Client, proxy, token, id, uploadID string) {
	req, err := internalRequest(http.MethodDelete, proxy+"/internal/session-state/"+id+"/uploads/"+uploadID, token, nil)
	if err == nil {
		resp, callErr := client.Do(req)
		if callErr == nil {
			_ = resp.Body.Close()
		}
	}
}

func readACPSessionID(cwd string) string {
	data, _ := os.ReadFile(filepath.Join(cwd, ".acp-session-id"))
	return strings.TrimSpace(string(data))
}
