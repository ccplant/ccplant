package services

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// Only the manager holds the parent API key. The isolated provisioner can
// synchronize its assigned object prefixes over the existing lease channel.
type nativeStorageRelay struct {
	endpoint, key, token string
	attachments          []sessionsettings.StorageAttachment
}

func (s *isolatedSession) configureStorage(settings *sessionsettings.SessionSettings) error {
	if runtime.GOOS != "linux" || s.parent == nil || settings.BrokerCredential() == "" {
		return errors.New("isolated storage requires a Linux parent allocation and storage credential")
	}
	for _, a := range settings.Storages {
		if a.Kind != string(entities.StorageKindObjectSnapshot) || a.Managed || !isolatedID.MatchString(a.StorageID) ||
			!strings.HasPrefix(a.MountPath, "/home/agentapi/") || path.Clean(a.MountPath) != a.MountPath ||
			a.StoragePath != "" && (entities.ValidateStoragePath(a.StoragePath) != nil || strings.SplitN(a.StoragePath, "/", 2)[0] == ".ccplant") {
			return errors.New("unsupported isolated storage attachment")
		}
	}
	upstream, err := url.Parse(s.parent.Endpoint)
	if err != nil || upstream.Host == "" || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" || (upstream.Scheme != "https" && upstream.Scheme != "http") {
		return errors.New("invalid storage upstream")
	}
	s.storage = &nativeStorageRelay{
		endpoint:    strings.TrimRight(upstream.String(), "/"),
		key:         settings.BrokerCredential(),
		token:       rand.Text(),
		attachments: settings.Storages,
	}
	settings.Env = maps.Clone(settings.Env)
	if settings.Env == nil {
		settings.Env = make(map[string]string)
	}
	settings.BrokerIdentity = ""
	settings.Env["AGENTAPI_KEY"] = s.storage.token
	settings.Env["AGENTAPI_PROXY_ENDPOINT"] = isolatedRuntimeEndpoint
	return nil
}

func (s *nativeStorageRelay) allows(id, file string, write bool) bool {
	if file != "" && entities.ValidateStoragePath(file) != nil {
		return false
	}
	for _, a := range s.attachments {
		if a.StorageID != id || write && a.ReadOnly {
			continue
		}
		if file == "" {
			return !write
		}
		if a.StoragePath != "" {
			if strings.HasPrefix(file, a.StoragePath+"/") {
				return true
			}
			continue
		}
		// Root attachments exclude namespaces reserved for managed session state.
		switch strings.SplitN(file, "/", 2)[0] {
		case "workspace", "session-state", ".ccplant":
			continue
		}
		return true
	}
	return false
}

func (s *nativeStorageRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	deny := func() { http.Error(w, "storage route denied", http.StatusForbidden) }
	prefix, ok := strings.CutPrefix(r.URL.Path, "/storages/")
	if !ok || r.Header.Get("Authorization") != "Bearer "+s.token {
		deny()
		return
	}
	id, rest, ok := strings.Cut(prefix, "/")
	list := rest == "files"
	file, fileRoute := strings.CutPrefix(rest, "files/")
	if list {
		file = ""
	}
	if !ok || !list && (!fileRoute || file == "") || !s.allows(id, file, r.Method != http.MethodGet) {
		deny()
		return
	}
	query := ""
	switch {
	case list && r.Method == http.MethodGet && r.URL.RawQuery == "include_deleted=true":
		query = "?include_deleted=true"
	case !list && (r.Method == http.MethodGet || r.Method == http.MethodDelete) && r.URL.RawQuery == "":
	case !list && r.Method == http.MethodPut:
		mode, err := strconv.ParseUint(strings.TrimPrefix(r.URL.RawQuery, "mode="), 8, 9)
		if err != nil || !strings.HasPrefix(r.URL.RawQuery, "mode=") {
			deny()
			return
		}
		query = "?mode=" + strconv.FormatUint(mode, 8)
	default:
		deny()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	const limit = 64 << 20
	var body io.Reader
	if r.Method == http.MethodPut {
		body = http.MaxBytesReader(w, r.Body, limit)
	}
	// Rebuild the request; never relay caller headers, query parameters or redirects.
	target := s.endpoint + (&url.URL{Path: r.URL.Path}).EscapedPath() + query
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		deny()
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		http.Error(w, "storage unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		http.Error(w, "storage request failed", resp.StatusCode)
		return
	}
	if !list {
		w.WriteHeader(resp.StatusCode)
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, io.LimitReader(resp.Body, limit))
		}
		return
	}
	// The parent lists the entire storage. Do not disclose unrelated names.
	var manifest struct {
		Revision int64                  `json:"revision"`
		Files    []entities.StorageFile `json:"files"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(&manifest) != nil {
		http.Error(w, "invalid storage manifest", http.StatusBadGateway)
		return
	}
	filtered := manifest.Files[:0]
	for _, entry := range manifest.Files {
		if entry.Path != "" && s.allows(id, entry.Path, false) {
			filtered = append(filtered, entry)
		}
	}
	manifest.Files = filtered
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(manifest)
}
