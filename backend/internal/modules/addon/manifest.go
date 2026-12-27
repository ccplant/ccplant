package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
)

const AddonManifestPath = "/.well-known/ccplant-addon.json"

// AddonManifest is controlled by the addon publisher. It is never authority by
// itself: the normalized digest must be explicitly approved and persisted by
// ccplant before any permission is granted.
type AddonManifest struct {
	Version     int                     `json:"version"`
	Permissions AddonManifestPermission `json:"permissions"`
	Digest      string                  `json:"digest,omitempty"`
}

type AddonManifestPermission struct {
	Capabilities []string               `json:"capabilities"`
	TagPolicy    *config.AddonTagPolicy `json:"tag_policy,omitempty"`
}

type ManifestResolver interface {
	Resolve(context.Context, string) (*AddonManifest, error)
}

var manifestDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type manifestDiscoveryRequest struct {
	UIOrigin string `json:"ui_origin"`
	TeamID   string `json:"team_id,omitempty"`
}

func discoverManifest(ctx echo.Context, resolver ManifestResolver, op entities.Permission) error {
	ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, 4<<10)
	var request manifestDiscoveryRequest
	decoder := json.NewDecoder(ctx.Request().Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request")
	}
	origin, team := strings.TrimSpace(request.UIOrigin), strings.TrimSpace(request.TeamID)
	if (op == entities.PermissionTeamAddonDiscover) != (team != "") {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid discovery scope")
	}
	g, err := authorize(ctx.Request().Context(), op, origin, team)
	if err != nil {
		return err
	}
	if !g.allows(ctx.Request().Context(), entities.PermissionTeamAddonDiscover, entities.PermissionSystemAddonDiscover) {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	if err := validateManifestOrigin(origin); err != nil {
		return err
	}
	manifest, err := resolver.Resolve(ctx.Request().Context(), g.id)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, err.Error())
	}
	return ctx.JSON(http.StatusOK, manifest)
}

func approveManifest(ctx context.Context, resolver ManifestResolver, origin, approvedDigest string) (*AddonManifest, error) {
	if !manifestDigestPattern.MatchString(approvedDigest) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "manifest_digest is required")
	}
	manifest, err := resolver.Resolve(ctx, origin)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadGateway, err.Error())
	}
	if manifest.Digest != approvedDigest {
		return nil, echo.NewHTTPError(http.StatusConflict, "addon permissions changed before approval; review them again")
	}
	return manifest, nil
}

func validateManifestOrigin(origin string) error {
	if err := config.ValidateAddon("manifest", config.AddonConfig{Enabled: true, DisplayName: "manifest", UIOrigin: origin, Access: "authenticated"}); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return nil
}

type HTTPManifestResolver struct {
	client *http.Client
}

func NewHTTPManifestResolver() *HTTPManifestResolver {
	dialer := &net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, address := range addresses {
				if !publicAddonManifestIP(address.IP) {
					continue
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
			}
			return nil, errors.New("addon manifest host does not resolve to a public address")
		},
		TLSHandshakeTimeout: 3 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	return &HTTPManifestResolver{client: &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("addon manifest redirects are not allowed")
		},
	}}
}

func publicAddonManifestIP(ip net.IP) bool {
	return ip != nil && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func (r *HTTPManifestResolver) Resolve(ctx context.Context, origin string) (*AddonManifest, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return nil, errors.New("ui_origin must be an exact HTTPS origin")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+AddonManifestPath, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch addon permission manifest: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch addon permission manifest: unexpected status %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil {
		return nil, fmt.Errorf("read addon permission manifest: %w", err)
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("addon permission manifest exceeds 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var manifest AddonManifest
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode addon permission manifest: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return nil, err
	}
	if err := NormalizeAddonManifest(origin, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra interface{}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("addon permission manifest must contain one JSON object")
	}
	return nil
}

// NormalizeAddonManifest validates and canonicalizes every permission-bearing
// field before calculating the approval digest.
func NormalizeAddonManifest(origin string, manifest *AddonManifest) error {
	if manifest == nil || manifest.Version != 1 {
		return errors.New("addon permission manifest version must be 1")
	}
	manifest.Digest = ""
	manifest.Permissions.Capabilities = append([]string(nil), manifest.Permissions.Capabilities...)
	sort.Strings(manifest.Permissions.Capabilities)
	manifest.Permissions.TagPolicy = cloneAddonTagPolicy(manifest.Permissions.TagPolicy)
	if manifest.Permissions.TagPolicy != nil {
		sort.Strings(manifest.Permissions.TagPolicy.VisibleKeys)
	}
	configuration := config.AddonConfig{
		Enabled: true, DisplayName: "manifest", UIOrigin: strings.TrimSpace(origin), Access: "authenticated",
		Capabilities: manifest.Permissions.Capabilities, TagPolicy: manifest.Permissions.TagPolicy,
	}
	if err := config.ValidateAddon("manifest", configuration); err != nil {
		return fmt.Errorf("invalid addon permission manifest: %w", err)
	}
	manifest.Digest = config.AddonPermissionDigest(manifest.Permissions.Capabilities, manifest.Permissions.TagPolicy)
	return nil
}
