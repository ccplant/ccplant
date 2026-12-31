package provisioner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

var errStorageUnauthorized = errors.New("storage manifest unauthorized (HTTP 401)")

const storageSyncInterval = 10 * time.Second
const storageSyncMaxFileBytes = 64 << 20

type storageManifestResponse struct {
	Revision int64                 `json:"revision"`
	Files    []storageManifestFile `json:"files"`
}

type storageManifestFile struct {
	Path      string    `json:"path"`
	Digest    string    `json:"digest,omitempty"`
	Size      int64     `json:"size,omitempty"`
	Mode      uint32    `json:"mode,omitempty"`
	Deleted   bool      `json:"deleted,omitempty"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

type storageLocalFile struct {
	digest string
	mode   uint32
}

func (s *Server) storageSyncConnection(settings *sessionsettings.SessionSettings) (string, string) {
	s.mu.RLock()
	endpoint, apiKey := s.brokerURL, s.brokerKey
	s.mu.RUnlock()

	// The provision payload's API key is captured by the provisioner before it
	// is removed from settings.Env. Storage synchronization runs afterwards, so
	// it must use that in-memory credential instead of requiring the key to be
	// mounted into the agent environment.
	if endpoint != "" && apiKey != "" {
		return strings.TrimRight(endpoint, "/"), apiKey
	}

	endpoint = ""
	if settings.ParentRuntime != nil {
		endpoint = settings.ParentRuntime.Endpoint
	}
	if endpoint == "" {
		endpoint = os.Getenv("AGENTAPI_PROXY_ENDPOINT")
	}
	if endpoint == "" {
		endpoint = os.Getenv("PROVISIONER_PROXY_URL")
	}
	apiKey = ""
	if settings.Env != nil {
		apiKey = settings.BrokerCredential()
	}
	return strings.TrimRight(endpoint, "/"), apiKey
}

func (s *Server) restoreObjectStorages(ctx context.Context, settings *sessionsettings.SessionSettings) error {
	return s.restoreObjectStoragesMatching(ctx, settings, nil)
}

func (s *Server) restoreObjectStoragesMatching(ctx context.Context, settings *sessionsettings.SessionSettings, managed *bool) error {
	endpoint, apiKey := s.storageSyncConnection(settings)
	for _, storage := range settings.Storages {
		if storage.Kind != "object_snapshot" {
			continue
		}
		if managed != nil && storage.Managed != *managed {
			continue
		}
		if endpoint == "" || apiKey == "" {
			return fmt.Errorf("storage %s requires parent endpoint and API key", storage.StorageID)
		}
		if err := os.MkdirAll(storage.MountPath, 0o755); err != nil {
			return fmt.Errorf("create storage mount %s: %w", storage.MountPath, err)
		}
		for _, file := range storage.Files {
			if err := restoreStorageFile(ctx, http.DefaultClient, endpoint, apiKey, storage, file); err != nil {
				return err
			}
		}
	}
	return nil
}

func restoreStorageFile(ctx context.Context, client *http.Client, endpoint, apiKey string, storage sessionsettings.StorageAttachment, file sessionsettings.StorageFile) error {
	if storage.Managed && !managedStoragePathAllowed(storage.MountPath, file.Path) {
		return nil
	}
	target, err := safeStorageTarget(storage.MountPath, file.Path)
	if err != nil {
		return err
	}
	body, err := storageRequest(ctx, client, endpoint, apiKey, http.MethodGet, storage.StorageID, storageRemotePath(storage, file.Path), nil, 0)
	if err != nil {
		return fmt.Errorf("restore storage %s path %s: %w", storage.StorageID, file.Path, err)
	}
	defer func() { _ = body.Close() }()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".ccplant-storage-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(body, storageSyncMaxFileBytes+1)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if file.Digest != "" && hex.EncodeToString(hash.Sum(nil)) != file.Digest {
		return fmt.Errorf("storage file checksum mismatch: %s", file.Path)
	}
	mode := os.FileMode(file.Mode)
	if mode == 0 {
		mode = 0o644
	}
	if err := os.Chmod(tmpName, mode.Perm()); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}

func (s *Server) runStorageSync(ctx context.Context, settings *sessionsettings.SessionSettings) {
	endpoint, apiKey := s.storageSyncConnection(settings)
	if endpoint == "" || apiKey == "" {
		if len(settings.Storages) > 0 {
			log.Printf("[STORAGE_SYNC] Parent endpoint or API key missing; object storage sync disabled")
		}
		return
	}
	client := &http.Client{Timeout: 60 * time.Second}
	for _, storage := range settings.Storages {
		if storage.Kind != "object_snapshot" {
			continue
		}
		storage := storage
		s.agentWorkers.Add(1)
		go func() {
			defer s.agentWorkers.Done()
			runOneStorageSync(ctx, client, endpoint, apiKey, storage)
		}()
	}
}

func runOneStorageSync(ctx context.Context, client *http.Client, endpoint, apiKey string, storage sessionsettings.StorageAttachment) {
	if _, err := scanStorageTree(storage.MountPath); err != nil {
		log.Printf("[STORAGE_SYNC] Initial scan failed for %s: %v", storage.StorageID, err)
		return
	}
	// Treat the manifest restored by provisioning as the common baseline. Files
	// created locally during setup or agent startup must be uploaded on the first
	// sync even when they are not modified again afterwards.
	last := make(map[string]storageLocalFile, len(storage.Files))
	for _, file := range storage.Files {
		if !storageSyncPathAllowed(storage, file.Path) {
			continue
		}
		last[file.Path] = storageLocalFile{digest: file.Digest, mode: file.Mode}
	}
	knownRevision := storage.Revision
	syncOnce := func(syncCtx context.Context) bool {
		return syncStorageOnce(syncCtx, client, endpoint, apiKey, storage, last, &knownRevision)
	}

	delay := storageSyncInterval
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			syncOnce(flushCtx)
			cancel()
			return
		case <-timer.C:
			// The credential is fixed for this worker. Bound retries while allowing recovery.
			if syncOnce(ctx) {
				delay = min(2*delay, 5*time.Minute)
			} else {
				delay = storageSyncInterval
			}
			timer.Reset(delay)
		}
	}
}

func syncStorageOnce(ctx context.Context, client *http.Client, endpoint, apiKey string, storage sessionsettings.StorageAttachment, last map[string]storageLocalFile, knownRevision *int64) (unauthorized bool) {
	manifest, listErr := fetchStorageManifest(ctx, client, endpoint, apiKey, storage, *knownRevision)
	if listErr != nil {
		log.Printf("[STORAGE_SYNC] Manifest fetch failed for %s: %v", storage.StorageID, listErr)
		return errors.Is(listErr, errStorageUnauthorized)
	}
	current, scanErr := scanStorageTree(storage.MountPath)
	if scanErr != nil {
		log.Printf("[STORAGE_SYNC] Scan failed for %s: %v", storage.StorageID, scanErr)
		return
	}
	current = filterStorageSyncFiles(storage, current)
	remoteTouched := make(map[string]struct{})
	remoteComplete := true
	for _, remote := range manifest.Files {
		if remote.Revision <= *knownRevision {
			continue
		}
		previous, existed := last[remote.Path]
		local, existsNow := current[remote.Path]
		dirty := existed != existsNow || (existed && previous.digest != local.digest)
		// A committed tombstone is terminal. It must win over dirty local data;
		// otherwise every later PUT is rejected while the stale file survives.
		if dirty && !remote.Deleted {
			continue
		}
		target, targetErr := safeStorageTarget(storage.MountPath, remote.Path)
		if targetErr != nil {
			remoteComplete = false
			continue
		}
		if remote.Deleted {
			if removeErr := os.Remove(target); removeErr != nil && !os.IsNotExist(removeErr) {
				remoteComplete = false
				continue
			}
		} else {
			file := sessionsettings.StorageFile{Path: remote.Path, Digest: remote.Digest, Size: remote.Size, Mode: remote.Mode, Revision: remote.Revision}
			if restoreErr := restoreStorageFile(ctx, client, endpoint, apiKey, storage, file); restoreErr != nil {
				log.Printf("[STORAGE_SYNC] Pull failed for %s/%s: %v", storage.StorageID, remote.Path, restoreErr)
				remoteComplete = false
				continue
			}
		}
		remoteTouched[remote.Path] = struct{}{}
	}
	if len(remoteTouched) > 0 {
		current, _ = scanStorageTree(storage.MountPath)
		for filePath := range remoteTouched {
			if value, ok := current[filePath]; ok {
				last[filePath] = value
			} else {
				delete(last, filePath)
			}
		}
	}
	if remoteComplete {
		*knownRevision = manifest.Revision
	}
	if storage.ReadOnly {
		return
	}
	current, scanErr = scanStorageTree(storage.MountPath)
	if scanErr != nil {
		return
	}
	current = filterStorageSyncFiles(storage, current)
	paths := make([]string, 0, len(current))
	for filePath := range current {
		paths = append(paths, filePath)
	}
	sort.Strings(paths)
	for _, filePath := range paths {
		file := current[filePath]
		if previous, ok := last[filePath]; ok && previous == file {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(storage.MountPath, filepath.FromSlash(filePath)))
		if readErr != nil || len(data) > storageSyncMaxFileBytes {
			continue
		}
		body, putErr := storageRequest(ctx, client, endpoint, apiKey, http.MethodPut, storage.StorageID, storageRemotePath(storage, filePath), data, file.mode)
		if body != nil {
			_ = body.Close()
		}
		if putErr != nil {
			log.Printf("[STORAGE_SYNC] Push failed for %s/%s: %v", storage.StorageID, filePath, putErr)
			continue
		}
		last[filePath] = file
	}
	for filePath := range last {
		if _, ok := current[filePath]; ok {
			continue
		}
		body, deleteErr := storageRequest(ctx, client, endpoint, apiKey, http.MethodDelete, storage.StorageID, storageRemotePath(storage, filePath), nil, 0)
		if body != nil {
			_ = body.Close()
		}
		if deleteErr == nil {
			delete(last, filePath)
		}
	}
	return false
}

func fetchStorageManifest(ctx context.Context, client *http.Client, endpoint, apiKey string, storage sessionsettings.StorageAttachment, _ int64) (*storageManifestResponse, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/storages/"+url.PathEscape(storage.StorageID)+"/files?include_deleted=true", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusUnauthorized {
		return nil, errStorageUnauthorized
	}
	if response.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, fmt.Errorf("HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	var manifest storageManifestResponse
	if err := json.NewDecoder(response.Body).Decode(&manifest); err != nil {
		return nil, err
	}
	if storage.StoragePath != "" {
		prefix := strings.Trim(storage.StoragePath, "/") + "/"
		filtered := manifest.Files[:0]
		for _, file := range manifest.Files {
			if strings.HasPrefix(file.Path, prefix) {
				file.Path = strings.TrimPrefix(file.Path, prefix)
				filtered = append(filtered, file)
			}
		}
		manifest.Files = filtered
	} else if !storage.Managed {
		filtered := manifest.Files[:0]
		for _, file := range manifest.Files {
			if storageSyncPathAllowed(storage, file.Path) {
				filtered = append(filtered, file)
			}
		}
		manifest.Files = filtered
	}
	return &manifest, nil
}

func filterStorageSyncFiles(storage sessionsettings.StorageAttachment, files map[string]storageLocalFile) map[string]storageLocalFile {
	for filePath := range files {
		if !storageSyncPathAllowed(storage, filePath) {
			delete(files, filePath)
		}
	}
	return files
}

func storageSyncPathAllowed(storage sessionsettings.StorageAttachment, filePath string) bool {
	if !managedStoragePathAllowed(storage.MountPath, filePath) {
		return false
	}
	if storage.Managed || storage.StoragePath != "" {
		return true
	}
	return filePath != "workspace" && !strings.HasPrefix(filePath, "workspace/") && filePath != "session-state" && !strings.HasPrefix(filePath, "session-state/") && filePath != ".ccplant" && !strings.HasPrefix(filePath, ".ccplant/")
}

func storageRemotePath(storage sessionsettings.StorageAttachment, filePath string) string {
	if storage.StoragePath == "" {
		return filePath
	}
	return strings.Trim(storage.StoragePath, "/") + "/" + strings.TrimLeft(filePath, "/")
}

func storageRequest(ctx context.Context, client *http.Client, endpoint, apiKey, method, storageID, filePath string, content []byte, mode uint32) (io.ReadCloser, error) {
	segments := strings.Split(filepath.ToSlash(filePath), "/")
	for index := range segments {
		segments[index] = url.PathEscape(segments[index])
	}
	requestURL := endpoint + "/storages/" + url.PathEscape(storageID) + "/files/" + strings.Join(segments, "/")
	if method == http.MethodPut {
		requestURL += "?mode=" + strconv.FormatUint(uint64(mode), 8)
	}
	request, err := http.NewRequestWithContext(ctx, method, requestURL, bytes.NewReader(content))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	if method == http.MethodPut {
		request.Header.Set("Content-Type", "application/octet-stream")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		_ = response.Body.Close()
		return nil, fmt.Errorf("HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	return response.Body, nil
}

func scanStorageTree(root string) (map[string]storageLocalFile, error) {
	result := make(map[string]storageLocalFile)
	err := filepath.WalkDir(root, func(filePath string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, filePath)
		if err != nil || relative == "." {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".ccplant-storage" {
				return filepath.SkipDir
			}
			if filepath.Clean(root) == filepath.Join(runtimeHome, "workdir") && filepath.ToSlash(relative) == ".git/objects" {
				return filepath.SkipDir
			}
			return nil
		}
		relativeSlash := filepath.ToSlash(relative)
		if !managedStoragePathAllowed(root, relativeSlash) {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > storageSyncMaxFileBytes {
			return err
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		result[filepath.ToSlash(relative)] = storageLocalFile{digest: hex.EncodeToString(digest[:]), mode: uint32(info.Mode().Perm())}
		return nil
	})
	return result, err
}

func managedStoragePathAllowed(root, relative string) bool {
	root = filepath.Clean(root)
	switch root {
	case filepath.Join(runtimeHome, ".codex"):
		return strings.HasPrefix(relative, "sessions/") || relative == "session_index.jsonl" || (strings.HasPrefix(relative, "state_") && strings.Contains(relative, ".sqlite"))
	case filepath.Join(runtimeHome, ".claude"):
		return strings.HasPrefix(relative, "projects/")
	case filepath.Join(runtimeHome, ".session"):
		switch relative {
		case "acp-history.jsonl", "acp-history.jsonl.cursors.json", "model-connection.json":
			return true
		}
		file, ok := strings.CutPrefix(relative, "acp-history.jsonl.forks/")
		if !ok {
			return false
		}
		id, suffix, ok := strings.Cut(file, ".")
		parsed, err := uuid.Parse(id)
		return ok && err == nil && parsed.String() == id && (suffix == "id" || suffix == "jsonl" || suffix == "jsonl.cursors.json")
	case filepath.Join(runtimeHome, "workdir"):
		return relative != ".git" && !strings.HasPrefix(relative, ".git/objects/")
	default:
		return true
	}
}

func safeStorageTarget(root, relative string) (string, error) {
	if relative == "" || filepath.IsAbs(relative) || strings.Contains(relative, "\\") {
		return "", fmt.Errorf("invalid storage path %q", relative)
	}
	clean := filepath.Clean(filepath.FromSlash(relative))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("storage path escapes mount: %q", relative)
	}
	target := filepath.Join(root, clean)
	resolvedRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolvedTarget, err := filepath.Abs(target)
	if err != nil || (resolvedTarget != resolvedRoot && !strings.HasPrefix(resolvedTarget, resolvedRoot+string(filepath.Separator))) {
		return "", fmt.Errorf("storage path escapes mount: %q", relative)
	}
	return resolvedTarget, nil
}
