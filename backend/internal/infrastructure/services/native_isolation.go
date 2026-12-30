package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/nativeisolation"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

// NativeIsolation is operator policy. Allocation settings cannot choose a
// helper, a relay destination, or the trusted execution path.
type NativeIsolation struct {
	Helper, Upstream, ManagerID string
	Callbacks, Egress           http.Handler
}

const isolatedRuntimeEndpoint = "http://127.0.0.1:9080"

type isolatedSession struct {
	claim    *ProvisionRequest
	revision string
	lease    *nativeisolation.Lease
	token    string
	parent   *sessionsettings.ParentRuntimeConfig
	storage  *nativeStorageRelay
}

var isolatedID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,96}$")

func (m *NativeSessionManager) reconcileIsolation() error {
	if !filepath.IsAbs(m.isolation.Helper) || m.isolation.Callbacks == nil {
		return errors.New("isolation requires an absolute helper socket and callback handler")
	}
	if err := nativeisolation.Check(m.isolation.Helper); err != nil {
		return fmt.Errorf("native isolation helper not idle: %w", err)
	}
	dir := filepath.Join(m.stateDir, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	marker := filepath.Join(m.stateDir, "isolated")
	if data, err := os.ReadFile(marker); os.IsNotExist(err) {
		if len(entries) != 0 {
			return errors.New("isolation requires a fresh state directory")
		}
		return os.WriteFile(marker, []byte(m.isolation.Helper), 0600)
	} else if err != nil || string(data) != m.isolation.Helper {
		return errors.New("cannot change helper for isolated state")
	}
	// There is no reattachment: Check requires all previous leases drained.
	for _, entry := range entries {
		if !entry.IsDir() || !isolatedID.MatchString(entry.Name()) {
			return errors.New("unexpected isolated state")
		}
		if err = m.recordDeletion(entry.Name()); err != nil {
			return err
		}
		if err = os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (m *NativeSessionManager) createIsolated(ctx context.Context, id string, req *entities.RunServerRequest) (entities.Session, error) {
	if !isolatedID.MatchString(id) || req.ProvisionSettings == nil {
		return nil, errors.New("invalid isolated allocation")
	}
	settings := *req.ProvisionSettings
	if settings.Docker != nil && settings.Docker.Enabled || settings.Session.PersistenceEnabled {
		return nil, errors.New("isolated sessions do not support session persistence or Docker")
	}
	iso := &isolatedSession{token: "L_" + rand.Text()}
	if m.isolation.Egress != nil {
		iso.token = "E_" + rand.Text()
	}
	if settings.ParentRuntime != nil {
		p := *settings.ParentRuntime
		if settings.Session.ID == "" {
			settings.Session.ID = p.SessionID
		}
		if !p.Enabled || p.Endpoint != m.isolation.Upstream || p.ManagerID != m.isolation.ManagerID || p.ManagerID == "" || p.Token == "" || p.Generation < 1 || !isolatedID.MatchString(p.SessionID) || p.SessionID != settings.Session.ID {
			return nil, errors.New("invalid isolated runtime allocation")
		}
		iso.parent = &p
		local := p
		local.Endpoint = isolatedRuntimeEndpoint
		local.Token = iso.token
		local.CheckpointToken = ""
		settings.ParentRuntime = &local
	}
	if len(settings.Storages) > 0 {
		if err := iso.configureStorage(&settings); err != nil {
			return nil, err
		}
	}
	copyReq := *req
	copyReq.ProvisionSettings = &settings
	now := time.Now().UTC()
	lifetime, cancel := context.WithCancel(context.Background())
	s := &NativeSession{
		id:        id,
		isolation: iso,
		request:   &copyReq,
		rootDir: filepath.Join(m.stateDir,
			"sessions",
			id),
		agentSocket:     "isolated",
		agentPort:       9000,
		provisionerPort: 9001,
		startedAt:       now,
		updatedAt:       now,
		lastMessageAt:   now,
		status:          "creating",
		description:     req.InitialMessage,
		cancel:          cancel,
	}
	published := false
	defer func() {
		if !published {
			cancel()
		}
	}()
	// Exclusive mkdir persists the reservation before the helper sees a request.
	m.mu.Lock()
	if _, err := os.Lstat(m.deletionFence(id)); !os.IsNotExist(err) {
		m.mu.Unlock()
		return nil, errors.New("isolated runner fenced")
	}
	err := os.Mkdir(s.rootDir, 0700)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer func() {
		if !published {
			_ = os.RemoveAll(s.rootDir)
		}
	}()
	if err = os.Mkdir(filepath.Join(s.rootDir, "runtime"), 0700); err != nil {
		return nil, err
	}
	if err = m.persistSessionLocked(s); err != nil {
		return nil, err
	}
	claim := &ProvisionRequest{RequestID: id + "-provision-" + rand.Text(), SessionID: id, Type: provisionRequestType, Settings: &settings, Status: "pending", UpdatedAt: now}
	lease, err := nativeisolation.Prepare(m.isolation.Helper, id, iso.token, m.isolatedHandler(s, claim.RequestID))
	if err != nil {
		return nil, err
	}
	iso.lease = lease
	if iso.parent != nil {
		iso.claim, iso.revision = claim, claim.RequestID
	}
	s.agentTransport = isolatedTransport{lease.Runtime}
	m.mu.Lock()
	if _, err = os.Lstat(m.deletionFence(id)); !os.IsNotExist(err) || ctx.Err() != nil {
		m.mu.Unlock()
		lease.Abort()
		return nil, errors.New("isolated allocation cancelled")
	}
	if err = lease.Commit(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.sessions[id] = s
	m.provisionRequests[id] = claim
	published = true
	m.mu.Unlock()
	if err = lease.WaitStarted(); err != nil {
		return nil, errors.Join(err, m.DeleteSession(id))
	}
	go func() { <-lease.Done; _ = m.DeleteSession(id) }()
	go m.watchNativeSession(lifetime, s)
	if lifetime.Err() != nil {
		return nil, errors.New("isolated allocation revoked")
	}
	return s, nil
}

// Never forward ESM signatures, manager credentials, cookies or request
// trailers to a session, even if an authenticated proxy request carries them.
type isolatedTransport struct{ http.RoundTripper }

func (t isolatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	out := r.Clone(r.Context())
	out.Header = relayHeaders(r)
	out.Trailer = nil
	out.URL.Scheme = "https"
	out.URL.Host = "native-agent"
	out.Host = "native-agent"
	return t.RoundTripper.RoundTrip(out)
}
func relayHeaders(r *http.Request) http.Header {
	h := http.Header{}
	for _, k := range []string{"Content-Type", "Content-Encoding", "Accept", "Last-Event-ID"} {
		if v := r.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	return h
}

func (m *NativeSessionManager) isolatedHandler(s *NativeSession, revision string) http.Handler {
	egress := nativeisolation.WithSessionLimit(m.isolation.Egress)
	id := s.id
	prov := "/internal/session-provisioners/" + id + "/provision-requests"
	control := "/internal/session-control/" + id
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deny := func() { http.Error(w, "isolated route denied", http.StatusForbidden) }
		m.mu.RLock()
		active := m.sessions[id] == s && m.provisionRequests[id] != nil
		m.mu.RUnlock()
		if active && s.isolation.storage != nil && strings.HasPrefix(r.URL.Path, "/storages/") {
			s.isolation.storage.ServeHTTP(w, r)
			return
		}
		if !active || r.URL.RawPath != "" || r.URL.EscapedPath() != r.URL.Path {
			deny()
			return
		}
		if r.URL.Path == nativeisolation.EgressPath && egress != nil {
			egress.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+s.isolation.token {
			deny()
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		route := r.Method + " " + r.URL.Path
		switch route {
		case "POST /_native/start":
			switch s.Status() {
			case "creating", "starting", "provisioning":
				w.WriteHeader(http.StatusNoContent)
			default:
				deny()
			}
		case "GET " + prov:
			if r.URL.Query().Get("pod_name") != id {
				deny()
				return
			}
			m.isolation.Callbacks.ServeHTTP(w, r)
		case "POST /internal/session-provisioners/connect", "POST " + prov + "/" + revision + "/status", "GET " + control + "/commands", "POST " + control + "/events":
			m.isolation.Callbacks.ServeHTTP(w, r)
		default:
			forwardRuntime(w, r, s.isolation.parent, id)
		}
	})
}

func forwardRuntime(w http.ResponseWriter, r *http.Request, p *sessionsettings.ParentRuntimeConfig, runner string) {
	deny := func() { http.Error(w, "runtime route denied", http.StatusForbidden) }
	if p == nil {
		deny()
		return
	}
	base := "/internal/session-runtime/" + p.SessionID
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["generation"]) != 1 || q.Get("generation") != strconv.FormatInt(p.Generation, 10) {
		deny()
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST " + base + "/status":
		if len(q) != 1 {
			deny()
			return
		}
	case "GET " + base + "/requests", "POST " + base + "/frames":
		if len(q["instance_id"]) != 1 || q.Get("instance_id") != runner {
			deny()
			return
		}
		for k, vs := range q {
			if len(vs) != 1 || !slices.Contains([]string{"generation", "instance_id", "after", "wait", "count"}, k) {
				deny()
				return
			}
		}
	default:
		deny()
		return
	}
	dest, err := url.Parse(p.Endpoint)
	if err != nil || dest.Host == "" || dest.User != nil || dest.RawQuery != "" || dest.Scheme != "https" && dest.Scheme != "http" {
		deny()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	proxy := httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(dest)
		pr.Out.Header = relayHeaders(r)
		pr.Out.Trailer = nil
		pr.Out.Header.Set("Authorization", "Bearer "+p.Token)
		pr.Out.URL.RawQuery = q.Encode()
	}}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}
func (m *NativeSessionManager) NativeIsolationEnabled() bool { return m.isolation != nil }

// Caller holds the manager lock. The runner claims its own pod, while the
// settings identify the public session routed through the local relay.
func (m *NativeSessionManager) matchesIsolatedClaim(p *ProvisionRequest, runner, id, pod string) bool {
	s := m.sessions[runner]
	if s == nil || s.isolation == nil || s.id != runner {
		return false
	}
	iso := s.isolation
	parent := iso.parent
	if parent == nil {
		return iso.claim == nil && (p.Settings == nil || p.Settings.ParentRuntime == nil) && p.matchesClaim(runner, id, pod)
	}
	if !isolatedID.MatchString(runner) || pod != runner || id == "" || iso.revision != id ||
		iso.claim != p || p.RequestID != id || p.SessionID != runner || p.ClaimedBy != pod || p.Status != "claimed" {
		return false
	}
	if iso.lease == nil || iso.lease.Done == nil {
		return false
	}
	select {
	case <-iso.lease.Done:
		return false
	default:
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch s.status {
	case "creating", "starting", "provisioning":
	default:
		return false
	}
	if !parent.Enabled || !isolatedID.MatchString(parent.SessionID) ||
		parent.Generation < 1 || parent.ManagerID == "" || parent.ManagerID != m.isolation.ManagerID ||
		parent.Endpoint == "" || parent.Endpoint != m.isolation.Upstream || parent.Token == "" {
		return false
	}
	if p.Settings == nil || p.Settings.Session.ID != parent.SessionID ||
		s.request == nil || s.request.ProvisionSettings != p.Settings {
		return false
	}
	local := p.Settings.ParentRuntime
	return local != nil && local.Enabled && local.SessionID == parent.SessionID &&
		local.Generation == parent.Generation && local.ManagerID == parent.ManagerID &&
		local.Endpoint == isolatedRuntimeEndpoint && local.CheckpointToken == "" &&
		iso.token != "" && local.Token == iso.token
}
