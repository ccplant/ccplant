package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/ratelimit"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"github.com/takutakahashi/agentapi-proxy/pkg/config"
	"github.com/takutakahashi/agentapi-proxy/pkg/executiontoken"
	"github.com/takutakahashi/agentapi-proxy/pkg/hmacutil"
	"github.com/takutakahashi/agentapi-proxy/pkg/telemetry"
	"go.opentelemetry.io/otel/trace"
)

// authFailureLimiter throttles repeated authentication failures per client IP
// so public endpoints cannot be brute forced (ccplant-deploy#66 F2). The
// default is 30 failures per minute; 0 disables the limiter.
var authFailureLimiter = ratelimit.New(authFailureLimitFromEnv(), time.Minute)

func authFailureLimitFromEnv() int {
	raw := os.Getenv("AGENTAPI_RATE_LIMIT_AUTH_FAILURES_PER_MIN")
	if raw == "" {
		return 30
	}
	if limit, err := strconv.Atoi(raw); err == nil {
		return limit
	}
	return 30
}

// UserContext represents the authenticated user context (for legacy compatibility)
type UserContext struct {
	UserID      string
	Role        string
	Permissions []string
	APIKey      string
	AuthType    string          // "api_key" or "github_oauth"
	GitHubUser  *GitHubUserInfo // GitHub user info when using GitHub auth
	AccessToken string          // OAuth access token (not serialized)
	EnvFile     string          // Path to team-specific environment file
}

// CredentialKind records which authenticator accepted the request. Keeping it
// separate from the HTTP header prevents an API key from being reused as a
// GitHub credential by session-creation code.
type CredentialKind string

const (
	CredentialKindAPIKey CredentialKind = "api_key"
	CredentialKindGitHub CredentialKind = "github"
)

type CredentialContext struct {
	Kind         CredentialKind
	Token        string
	Provider     string
	ConnectionID string
}

const credentialContextKey = "authenticated_credential"

// AuthMiddleware creates authentication middleware using internal auth service
func AuthMiddleware(provider config.Provider, authService services.AuthService) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		authenticate := func(c echo.Context) error {
			cfg := provider.Current()
			// Store config in context for permission checks
			c.Set("config", cfg)

			// Skip auth for OPTIONS requests (CORS preflight)
			if c.Request().Method == "OPTIONS" {
				log.Printf("Skipping auth for OPTIONS request: %s", c.Request().URL.Path)
				return nil
			}

			// Skip auth for OAuth endpoints (they handle authentication themselves)
			path := c.Request().URL.Path
			if isOAuthEndpoint(path) {
				log.Printf("Skipping auth for OAuth endpoint: %s", path)
				return nil
			}

			// Skip auth for health endpoint
			if path == "/health" {
				return nil
			}

			// Skip auth for webhook receiver endpoints (they use HMAC signature verification)
			if isWebhookReceiverEndpoint(path) {
				log.Printf("Skipping auth for webhook receiver endpoint: %s", path)
				return nil
			}

			// Skip auth for public static files
			if path == "/public" || strings.HasPrefix(path, "/public/") {
				return nil
			}

			// Shared-session read routes authenticate with the unguessable share
			// token in the path and enforce read-only access in ShareController.
			if strings.HasPrefix(path, "/s/") {
				return nil
			}

			// Skip user auth for session Pod provisioner calls. These endpoints
			// perform their own internal token check in the provisioner controller.
			if isInternalTokenEndpoint(path) {
				return nil
			}
			if path == "/start" && cfg.Worker.ExecutionTokenSigningKey != "" {
				if authenticateTriggerExecution(c, cfg.Worker.ExecutionTokenSigningKey, time.Now()) {
					telemetry.SetAttributes(c.Request().Context(), telemetry.String("auth.method", "execution_token"))
					return nil
				}
			}
			if path == "/session-managers/enroll" {
				return nil
			}

			// Skip auth for HMAC-signed requests from a trusted 親プロキシ
			// This enables small-cluster mode where 親プロキシ proxies session requests to External Session Manager
			if cfg.SessionManager.HMACSecret != "" {
				if skipAuthForHMACRequest(c, cfg.SessionManager.HMACSecret) {
					telemetry.SetAttributes(c.Request().Context(), telemetry.String("auth.method", "hmac"))
					// X-Forwarded-User is mandatory — reject requests without it to prevent
					// privilege escalation via a catch-all identity.
					forwardedUserID := c.Request().Header.Get("X-Forwarded-User")
					if forwardedUserID == "" {
						return echo.NewHTTPError(http.StatusUnauthorized, "X-Forwarded-User header is required for HMAC-authenticated requests")
					}
					// X-Forwarded-Team is optional; non-empty means the session is team-scoped.
					forwardedTeamID := c.Request().Header.Get("X-Forwarded-Team")
					// Set a synthetic trusted-proxy user context with the original user's identity
					proxyUser := entities.NewServiceAccountUser(
						entities.UserID(forwardedUserID),
						forwardedTeamID,
						[]entities.Permission{
							entities.PermissionSessionCreate,
							entities.PermissionSessionRead,
							entities.PermissionSessionUpdate,
							entities.PermissionSessionDelete,
						},
					)
					c.Set("internal_user", proxyUser)
					authzCtx := buildAuthorizationContext(proxyUser)
					c.Set("authz_context", authzCtx)
					attachStoragePrincipal(c, authzCtx)
					return nil
				}
			}

			var user *entities.User
			var err error

			// Try API key authentication first
			// Always attempt API key auth if an API key is provided.
			// This allows personal API keys (loaded via bootstrap) to work
			if user, err = tryInternalAPIKeyAuth(c, cfg, authService); err == nil {
				telemetry.SetAttributes(c.Request().Context(), telemetry.String("auth.method", "api_key"))
				user = user.Clone()
				c.Set("internal_user", user)
				credential := &CredentialContext{Kind: CredentialKindAPIKey}
				if resolver, ok := authService.(interface {
					ResolveAPIKeyConnection(string) (string, string, bool)
				}); ok {
					apiKey := c.Request().Header.Get("X-API-Key")
					if apiKey == "" {
						apiKey = extractAPIKeyFromAuthHeader(c.Request().Header.Get("Authorization"))
					}
					credential.Provider, credential.ConnectionID, _ = resolver.ResolveAPIKeyConnection(apiKey)
				}
				SetCredentialContext(c, credential)
				log.Printf("API key authentication successful: user %s (type: %s)", user.ID(), user.UserType())
				// Build and store authorization context
				authzCtx := buildAuthorizationContext(user)
				applySessionTeamCapability(c, cfg, authzCtx)
				c.Set("authz_context", authzCtx)
				attachStoragePrincipal(c, authzCtx)
				return nil
			}
			// Only log when an API key was actually supplied (to avoid noise for missing API keys)
			if apiKeyHeader := c.Request().Header.Get("X-API-Key"); apiKeyHeader != "" {
				log.Printf("API key authentication failed: %v from %s", err, c.RealIP())
			}

			// Try GitHub authentication (placeholder for now)
			if cfg.Auth.GitHub != nil && cfg.Auth.GitHub.Enabled {
				if user, err = tryInternalGitHubAuth(c, cfg, authService); err == nil {
					user = user.Clone()
					user.AddPermission(entities.PermissionPersonalAPIKeyRevoke)
					c.Set("internal_user", user)
					telemetry.SetAttributes(c.Request().Context(), telemetry.String("auth.method", "github"))
					token := ExtractTokenFromHeader(c.Request().Header.Get(cfg.Auth.GitHub.TokenHeader))
					credential := &CredentialContext{Kind: CredentialKindGitHub, Token: token}
					if IsGitHubConnectionCredential(token) {
						resolver, ok := authService.(interface {
							ResolveGitHubConnectionCredential(context.Context, string) (*GitHubConnectionCredential, error)
						})
						if !ok {
							return echo.NewHTTPError(http.StatusUnauthorized, "GitHub connection authentication is unavailable")
						}
						resolved, resolveErr := resolver.ResolveGitHubConnectionCredential(c.Request().Context(), token)
						if resolveErr != nil {
							return echo.NewHTTPError(http.StatusUnauthorized, "Invalid GitHub connection credential")
						}
						credential.Token = resolved.AccessToken
						credential.ConnectionID = resolved.ConnectionID
					}
					SetCredentialContext(c, credential)
					// Build and store authorization context
					authzCtx := buildAuthorizationContext(user)
					c.Set("authz_context", authzCtx)
					attachStoragePrincipal(c, authzCtx)
					return nil
				}
				log.Printf("GitHub authentication failed: %v from %s", err, c.RealIP())
			}

			log.Printf("Authentication failed: no valid credentials provided from %s", c.RealIP())
			if !authFailureLimiter.Allow(c.RealIP()) {
				c.Response().Header().Set(echo.HeaderRetryAfter, "60")
				return echo.NewHTTPError(http.StatusTooManyRequests, "Rate limit exceeded")
			}
			return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
		}
		return func(c echo.Context) error {
			parent := trace.SpanFromContext(c.Request().Context())
			var authErr error
			telemetry.OperationVoid(c.Request().Context(), "auth.AuthMiddleware", func(ctx context.Context) {
				c.SetRequest(c.Request().WithContext(ctx))
				authErr = authenticate(c)
				if httpErr, ok := authErr.(*echo.HTTPError); ok {
					telemetry.SetAttributes(ctx, telemetry.Int64("auth.rejection_status", int64(httpErr.Code)))
				}
				// Preserve context values added by authentication, including the storage principal.
				c.SetRequest(c.Request().WithContext(trace.ContextWithSpan(c.Request().Context(), parent)))
			})
			if authErr != nil {
				return authErr
			}
			return next(c)
		}
	}
}

const sessionTeamCapabilityContext = "session-team-capability:v1\x00"
const sessionControlTokenContext = "session-control-auth:v1\x00"

func applySessionTeamCapability(c echo.Context, cfg *config.Config, authzCtx *AuthorizationContext) {
	if cfg == nil || authzCtx == nil || authzCtx.User == nil || authzCtx.User.UserType() == entities.UserTypeServiceAccount {
		return
	}
	sessionID := c.Request().Header.Get("X-CCPlant-Session-ID")
	token := c.Request().Header.Get("X-CCPlant-Session-Control-Token")
	encodedTeams := c.Request().Header.Get("X-CCPlant-Authorized-Teams")
	master := cfg.KubernetesSession.ProvisionerToken
	if sessionID == "" || token == "" || master == "" {
		return
	}
	mac := hmac.New(sha256.New, []byte(master))
	_, _ = mac.Write([]byte(sessionTeamCapabilityContext))
	_, _ = mac.Write([]byte(sessionID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(encodedTeams))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	valid := hmac.Equal([]byte(expected), []byte(token))
	if !valid && encodedTeams == "" {
		// Older settings can safely use the session-control token only to clear
		// ambient team membership. It must never authorize a non-empty team list.
		legacyMAC := hmac.New(sha256.New, []byte(master))
		_, _ = legacyMAC.Write([]byte(sessionControlTokenContext))
		_, _ = legacyMAC.Write([]byte(sessionID))
		legacyExpected := base64.RawURLEncoding.EncodeToString(legacyMAC.Sum(nil))
		valid = hmac.Equal([]byte(legacyExpected), []byte(token))
	}
	if !valid {
		return
	}
	// A valid session capability replaces the API key's ambient team scope.
	// Running sessions may only use teams explicitly snapshotted from their
	// profile when the session was launched.
	authzCtx.sessionTeamCapability = true
	authzCtx.TeamScope.IsAdmin = false
	authzCtx.TeamScope.Teams = nil
	authzCtx.TeamScope.TeamPermissions = make(map[string]TeamPermissions)
	seen := make(map[string]struct{})
	for _, teamID := range strings.Split(encodedTeams, ",") {
		teamID = strings.TrimSpace(teamID)
		if teamID == "" {
			continue
		}
		if _, ok := seen[teamID]; !ok {
			authzCtx.TeamScope.Teams = append(authzCtx.TeamScope.Teams, teamID)
			seen[teamID] = struct{}{}
		}
		authzCtx.TeamScope.TeamPermissions[teamID] = TeamPermissions{
			TeamID:    teamID,
			CanCreate: authzCtx.PersonalScope.CanCreate,
			CanRead:   authzCtx.PersonalScope.CanRead,
			CanUpdate: authzCtx.PersonalScope.CanUpdate,
			CanDelete: authzCtx.PersonalScope.CanDelete,
		}
	}
	authzCtx.User.SetResolvedTeamIDs(authzCtx.TeamScope.Teams)
}

func authenticateTriggerExecution(c echo.Context, secret string, now time.Time) bool {
	token := ExtractTokenFromHeader(c.Request().Header.Get(echo.HeaderAuthorization))
	claims, err := executiontoken.VerifyExecutionToken([]byte(secret), token, now)
	if err != nil {
		return false
	}
	user := entities.NewUser(entities.UserID(claims.UserID), entities.UserTypeRegular, claims.UserID)
	user.MarkNamedAPIToken()
	user.SetPermissions([]entities.Permission{entities.PermissionSessionStart, entities.PermissionSessionCreate, entities.PermissionSessionRead, entities.PermissionSessionPoolUse, entities.PermissionWorkspaceUse, entities.PermissionCredentialsUse, entities.PermissionSandboxPolicyAssign, entities.PermissionStorageAttach, entities.PermissionUserFileUse})
	authzCtx := buildAuthorizationContext(user)
	authzCtx.TeamScope.Teams = append([]string(nil), claims.Teams...)
	for _, teamID := range claims.Teams {
		authzCtx.TeamScope.TeamPermissions[teamID] = TeamPermissions{TeamID: teamID, CanCreate: true, CanRead: true}
	}
	c.Set("internal_user", user)
	c.Set("authz_context", authzCtx)
	c.Set("trigger_execution_claims", claims)
	attachStoragePrincipal(c, authzCtx)
	return true
}

func attachStoragePrincipal(c echo.Context, authzCtx *AuthorizationContext) {
	if authzCtx == nil || authzCtx.User == nil {
		return
	}
	principal := authzscope.Principal{
		ActorID: string(authzCtx.User.ID()), UserID: authzCtx.PersonalScope.UserID,
		TeamIDs: authzCtx.TeamScope.Teams, Admin: authzCtx.TeamScope.IsAdmin,
	}
	var permissions []entities.Permission
	for _, op := range entities.SessionPermissions() {
		if authzCtx.User.HasPermission(op) {
			permissions = append(permissions, op)
		}
	}
	for _, op := range append(append(entities.CodexPermissions(), entities.AntigravityPermissions()...), entities.MemoryPermissions()...) {
		if authzCtx.User.HasPermission(op) {
			permissions = append(permissions, op)
		}
	}
	for _, p := range append(entities.SessionPoolPermissions(), entities.LocalUserPermissions()...) {
		if authzCtx.User.HasPermission(p) {
			permissions = append(permissions, p)
		}
	}
	for _, permission := range append(append(entities.SlackIdentityPermissions(), entities.UserFilePermissions()...), entities.SharePermissions()...) {
		if authzCtx.User.HasPermission(permission) {
			permissions = append(permissions, permission)
		}
	}
	for _, permission := range append(append(entities.OneTimeSecretPermissions(), entities.SandboxPolicyPermissions()...), entities.StoragePermissions()...) {
		if authzCtx.User.HasPermission(permission) {
			permissions = append(permissions, permission)
		}
	}
	for _, permission := range append(append(entities.ProfilePermissions(), entities.WorkspacePermissions()...), entities.PermissionPersonalAPIKeyRead, entities.PermissionPersonalAPIKeyIssue, entities.PermissionPersonalAPIKeyRevoke, entities.PermissionSlackPostingConfigure) {
		if authzCtx.User.HasPermission(permission) {
			permissions = append(permissions, permission)
		}
	}
	if authzCtx.User.IsAdmin() || slices.Contains(authzCtx.User.Permissions(), entities.PermissionSessionCreate) {
		permissions = append(permissions, entities.PermissionSessionCreate)
	}
	ctx := withScopedAuthenticatedPrincipal(c.Request().Context(), principal, authzCtx.ServiceAccountTeamID() != "", permissions...)
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if ok {
		user := authzCtx.User
		actor.snapshot.sessionTeamCapability = authzCtx.sessionTeamCapability
		actor.snapshot.sessionAdmin = user.IsAdmin() || slices.Contains(user.Permissions(), entities.PermissionAdmin)
		if claims, execution := c.Get("trigger_execution_claims").(executiontoken.ExecutionClaims); execution {
			actor.snapshot.permissions = append(actor.snapshot.permissions, entities.PermissionCredentialsUse)
			if claims.TriggeredUserID != "" {
				actor.snapshot.storage.DelegatedUserIDs = []string{claims.TriggeredUserID}
			}
		} else {
			if info := user.GitHubInfo(); info != nil {
				actor.snapshot.githubTeams = slices.Clone(info.Teams())
			}
			actor.snapshot.tokenService = authzCtx.IsServiceAccount()
			actor.snapshot.tokenDelegation = user.TokenDelegationCheck()
			for _, op := range append(append(entities.WebhookPermissions(), entities.SchedulePermissions()...), entities.SlackBotPermissions()...) {
				if user.HasPermission(op) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, op)
				}
			}
			for _, op := range append(entities.RunnerPermissions(), entities.NotificationPermissions()...) {
				if user.HasPermission(op) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, op)
				}
			}
			if user.IsAdmin() || slices.Contains(user.Permissions(), entities.PermissionAdmin) {
				actor.snapshot.systemSettingsAdmin = true
				actor.snapshot.runnerAdmin = true
				for _, op := range entities.SystemSettingsPermissions() {
					if user.HasPermission(op) {
						actor.snapshot.permissions = append(actor.snapshot.permissions, op)
					}
				}
			}
			for _, p := range append(append(entities.APITokenPermissions(), entities.TeamPermissions()...), entities.MembershipPermissions()...) {
				if user.HasPermission(p) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, p)
				}
			}
			actor.snapshot.googleConnectionAdmin = user.CanAdministerGoogleConnections()
			for _, p := range user.GoogleConnectionPermissions() {
				if entities.GoogleConnectionLegacyPermission(p) != "" {
					actor.snapshot.permissions = append(actor.snapshot.permissions, p)
				}
			}
			if user.CanAdministerAudit() && !authzCtx.IsServiceAccount() {
				actor.snapshot.auditAdmin = true
				for _, p := range entities.AuditPermissions() {
					if user.HasPermission(p) {
						actor.snapshot.permissions = append(actor.snapshot.permissions, p)
					}
				}
			}
			actor.snapshot.managerAdmin = user.IsAdmin() || slices.Contains(user.Permissions(), entities.PermissionAdmin)
			for _, permission := range entities.SessionManagerPermissions() {
				if user.HasPermission(permission) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, permission)
				}
			}
			for _, permission := range entities.AddonPermissions() {
				if user.HasPermission(permission) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, permission)
				}
			}
			actor.snapshot.sandboxPolicyAdmin = user.IsAdmin()
			actor.snapshot.sandboxPolicyTeamIDs = buildAuthorizationContext(user).TeamScope.Teams
			for _, permission := range append(append(entities.CredentialPermissions(), entities.SettingsSecretPermissions()...), entities.SettingsPermissions()...) {
				if user.HasPermission(permission) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, permission)
				}
			}
			effective := user.SandboxDomainPermissions()
			for _, permission := range entities.SandboxDomainPermissions() {
				if permission == entities.PermissionSandboxPolicyDelete || permission == entities.PermissionSandboxPolicyTransfer {
					continue
				}
				if slices.Contains(effective, permission) {
					actor.snapshot.permissions = append(actor.snapshot.permissions, permission)
				}
			}
		}
		actor.snapshot.githubConnectionAdmin = user.CanAdministerGitHubConnections()
		for _, permission := range user.GitHubConnectionPermissions() {
			if entities.GitHubConnectionLegacyPermission(permission) != "" {
				actor.snapshot.permissions = append(actor.snapshot.permissions, permission)
			}
		}
	}
	c.SetRequest(c.Request().WithContext(authzscope.WithPrincipal(ctx, principal)))
}

func isInternalTokenEndpoint(path string) bool {
	return strings.HasPrefix(path, "/internal/session-provisioners") ||
		strings.HasPrefix(path, "/internal/codex-device-auth/") ||
		strings.HasPrefix(path, "/internal/antigravity-auth/") ||
		strings.HasPrefix(path, "/internal/session-control") ||
		strings.HasPrefix(path, "/internal/session-runtime") ||
		strings.HasPrefix(path, "/internal/session-allocations") ||
		strings.HasPrefix(path, "/internal/session-state") ||
		strings.HasPrefix(path, "/internal/session-runners") ||
		strings.HasPrefix(path, "/internal/session-managers/") ||
		strings.HasPrefix(path, "/internal/worker/") ||
		strings.HasPrefix(path, "/internal/slack-worker/") ||
		strings.HasPrefix(path, "/internal/external-session-manager")
}

// RequirePermission creates permission-checking middleware using internal auth service
func RequirePermission(permission entities.Permission, authService services.AuthService) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// Skip permission check for OPTIONS requests (CORS preflight)
			if c.Request().Method == "OPTIONS" {
				return next(c)
			}

			user := GetUserFromContext(c)
			if user == nil {
				log.Printf("Authorization failed: authentication required for permission %s from %s", permission, c.RealIP())
				return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
			}

			// Use internal auth service to validate permission
			if err := authService.ValidatePermission(c.Request().Context(), user, permission); err != nil {
				log.Printf("Authorization failed: user %s (type: %s) lacks permission %s: %v",
					user.ID(), user.UserType(), permission, err)
				return echo.NewHTTPError(http.StatusForbidden, "Insufficient permissions")
			}

			return next(c)
		}
	}
}

// GetUserFromContext retrieves internal user entity from Echo context
func GetUserFromContext(c echo.Context) *entities.User {
	if user := c.Get("internal_user"); user != nil {
		if userEntity, ok := user.(*entities.User); ok {
			return userEntity
		}
	}
	return nil
}

// GetAuthorizationContext retrieves the pre-built authorization context from Echo context
func GetAuthorizationContext(c echo.Context) *AuthorizationContext {
	if authzCtx := c.Get("authz_context"); authzCtx != nil {
		if ctx, ok := authzCtx.(*AuthorizationContext); ok {
			return ctx
		}
	}
	return nil
}

// GetGitHubTokenFromContext returns a token only when GitHub authentication,
// rather than API-key authentication, succeeded for this request.
func GetGitHubTokenFromContext(c echo.Context) (string, bool) {
	credential, ok := GetGitHubCredentialFromContext(c)
	if !ok {
		return "", false
	}
	return credential.Token, true
}

// GetGitHubCredentialFromContext returns the verified GitHub token and its
// connection routing metadata. ConnectionID is empty for built-in GitHub auth.
func GetGitHubCredentialFromContext(c echo.Context) (*CredentialContext, bool) {
	credential, ok := c.Get(credentialContextKey).(*CredentialContext)
	if !ok || credential == nil || credential.Kind != CredentialKindGitHub || credential.Token == "" {
		return nil, false
	}
	return credential, true
}

// SetCredentialContext records the credential accepted by an authentication
// adapter. Callers should never set a raw API key because downstream code only
// needs the GitHub token for user-scoped session enrichment.
func SetCredentialContext(c echo.Context, credential *CredentialContext) {
	c.Set(credentialContextKey, credential)
}

// GetCredentialContext returns metadata for the credential accepted for the
// current request. Controllers use this to protect the identity backing the
// active login session from being unlinked.
func GetCredentialContext(c echo.Context) (*CredentialContext, bool) {
	credential, ok := c.Get(credentialContextKey).(*CredentialContext)
	return credential, ok && credential != nil
}

// buildAuthorizationContext builds authorization context from user entity
// This function resolves all authorization information upfront to avoid redundant checks in handlers
func buildAuthorizationContext(user *entities.User) *AuthorizationContext {
	if user == nil {
		return nil
	}

	authzCtx := &AuthorizationContext{
		User: user,
	}

	// Build personal scope auth
	authzCtx.PersonalScope = PersonalScopeAuth{
		UserID:    string(user.ID()),
		CanCreate: user.HasPermission(entities.PermissionSessionCreate),
		CanRead:   user.HasPermission(entities.PermissionSessionRead),
		CanUpdate: user.HasPermission(entities.PermissionSessionUpdate),
		CanDelete: user.HasPermission(entities.PermissionSessionDelete),
	}

	// Build team scope auth
	authzCtx.TeamScope = TeamScopeAuth{
		Teams:           make([]string, 0),
		TeamPermissions: make(map[string]TeamPermissions),
		IsAdmin:         user.IsAdmin(),
	}

	// Handle service accounts specially
	if user.UserType() == entities.UserTypeServiceAccount {
		// Service accounts are tied to a specific team
		if teamID := user.TeamID(); teamID != "" {
			authzCtx.TeamScope.Teams = []string{teamID}
			authzCtx.TeamScope.TeamPermissions[teamID] = TeamPermissions{
				TeamID:    teamID,
				CanCreate: user.HasPermission(entities.PermissionSessionCreate),
				CanRead:   user.HasPermission(entities.PermissionSessionRead),
				CanUpdate: user.HasPermission(entities.PermissionSessionUpdate),
				CanDelete: user.HasPermission(entities.PermissionSessionDelete),
			}
		}
	} else {
		if teamIDs, resolved := user.ResolvedTeamIDs(); resolved {
			for _, teamID := range teamIDs {
				authzCtx.TeamScope.Teams = append(authzCtx.TeamScope.Teams, teamID)
				authzCtx.TeamScope.TeamPermissions[teamID] = TeamPermissions{
					TeamID: teamID, CanCreate: user.HasPermission(entities.PermissionSessionCreate),
					CanRead: user.HasPermission(entities.PermissionSessionRead), CanUpdate: user.HasPermission(entities.PermissionSessionUpdate),
					CanDelete: user.HasPermission(entities.PermissionSessionDelete),
				}
			}
			return authzCtx
		}
		// Extract team information from GitHub user info
		if githubInfo := user.GitHubInfo(); githubInfo != nil {
			for _, team := range githubInfo.Teams() {
				teamID := team.Organization + "/" + team.TeamSlug
				authzCtx.TeamScope.Teams = append(authzCtx.TeamScope.Teams, teamID)

				// For now, all team members have the same permissions
				// In the future, we might differentiate based on team role
				authzCtx.TeamScope.TeamPermissions[teamID] = TeamPermissions{
					TeamID:    teamID,
					CanCreate: user.HasPermission(entities.PermissionSessionCreate),
					CanRead:   user.HasPermission(entities.PermissionSessionRead),
					CanUpdate: user.HasPermission(entities.PermissionSessionUpdate),
					CanDelete: user.HasPermission(entities.PermissionSessionDelete),
				}
			}
		}
	}

	return authzCtx
}

// UserOwnsSession checks if the current user owns the specified session using internal auth
func UserOwnsSession(c echo.Context, sessionUserID string) bool {
	user := GetUserFromContext(c)
	if user == nil {
		log.Printf("Session access denied: no authenticated user for session %s from %s", sessionUserID, c.RealIP())
		return false
	}

	// Use internal user's permission checking
	sessionUserEntityID := entities.UserID(sessionUserID)
	canAccess := user.CanAccessSession(sessionUserEntityID)

	if !canAccess {
		log.Printf("Session access denied: user %s (type: %s) attempted to access session owned by %s from %s",
			user.ID(), user.UserType(), sessionUserID, c.RealIP())
	}

	return canAccess
}

// tryInternalAPIKeyAuth attempts API key authentication using internal auth service
func tryInternalAPIKeyAuth(c echo.Context, cfg *config.Config, authService services.AuthService) (*entities.User, error) {
	var apiKey string

	// Try the X-API-Key header (used by the AGENTAPI_AUTH_ADMIN_KEY and named API tokens)
	apiKey = c.Request().Header.Get("X-API-Key")

	// If not found in the API key header, try to extract from Authorization header (Bearer token)
	if apiKey == "" {
		authHeader := c.Request().Header.Get("Authorization")
		if authHeader != "" {
			apiKey = extractAPIKeyFromAuthHeader(authHeader)
		}
	}

	if apiKey == "" {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "API key required")
	}

	// Use internal auth service to validate API key
	user, err := authService.ValidateAPIKey(c.Request().Context(), apiKey)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "Invalid API key")
	}

	return user, nil
}

// tryInternalGitHubAuth attempts GitHub authentication using internal auth service
func tryInternalGitHubAuth(c echo.Context, cfg *config.Config, authService services.AuthService) (*entities.User, error) {
	if cfg.Auth.GitHub == nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub auth not configured")
	}

	tokenHeader := c.Request().Header.Get(cfg.Auth.GitHub.TokenHeader)
	if tokenHeader == "" {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub token required")
	}

	token := ExtractTokenFromHeader(tokenHeader)
	if token == "" {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "Invalid GitHub token format")
	}

	// Create credentials for token-based authentication
	credentials := &services.Credentials{
		Type:  services.CredentialTypeToken,
		Token: token,
	}

	// Use internal auth service to authenticate
	user, err := authService.AuthenticateUser(c.Request().Context(), credentials)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub authentication failed")
	}

	return user, nil
}

// GetConfigFromContext retrieves config from Echo context
func GetConfigFromContext(c echo.Context) *config.Config {
	if cfg := c.Get("config"); cfg != nil {
		if configObj, ok := cfg.(*config.Config); ok {
			return configObj
		}
	}
	return nil
}

// isOAuthEndpoint checks if the given path is an OAuth endpoint that should skip auth
func isOAuthEndpoint(path string) bool {
	if strings.HasPrefix(path, "/internal/sessions/") && strings.HasSuffix(path, "/github-credentials") {
		return true
	}
	oauthPaths := []string{
		"/oauth/authorize",
		"/oauth/callback",
		"/oauth/logout",
		"/oauth/refresh",
		"/auth/github-connections/callback",
		"/github-connections/login-options",
		"/github-connections/login",
		"/auth/google-connections/callback",
		"/google-connections/login-options",
		"/google-connections/login",
	}

	for _, oauthPath := range oauthPaths {
		if strings.HasPrefix(path, oauthPath) {
			return true
		}
	}
	return false
}

// isWebhookReceiverEndpoint checks if the given path is a webhook receiver endpoint
// These endpoints use HMAC signature verification instead of standard authentication
func isWebhookReceiverEndpoint(path string) bool {
	// Webhook receiver endpoints (not management endpoints)
	if strings.HasPrefix(path, "/hooks/") {
		return true
	}
	// Session manager forwarding endpoint — uses HMAC-SHA256 signature verification
	if strings.HasPrefix(path, "/api/v1/sessions") {
		return true
	}
	return false
}

// extractAPIKeyFromAuthHeader extracts API key from Authorization header
func extractAPIKeyFromAuthHeader(header string) string {
	if header == "" {
		return ""
	}

	// Handle "Bearer <token>" format
	if strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}

	// Handle raw token
	return header
}

// skipAuthForHMACRequest checks if the request carries a valid HMAC-SHA256 signature.
// Used to allow trusted 親プロキシ requests to bypass standard authentication on External Session Manager.
// The signature must cover the canonical message: METHOD\nPATH?QUERY\nTIMESTAMP\nBODY
func skipAuthForHMACRequest(c echo.Context, hmacSecret string) bool {
	sig := c.Request().Header.Get("X-Hub-Signature-256")
	if sig == "" {
		return false
	}

	ts := c.Request().Header.Get(hmacutil.TimestampHeader)
	if ts == "" {
		return false
	}

	// Validate timestamp to prevent replay attacks
	if err := hmacutil.ValidateTimestamp(ts); err != nil {
		return false
	}

	// For non-GET/DELETE requests we read the body; for GET/DELETE use empty body
	var body []byte
	if c.Request().ContentLength > 0 || (c.Request().Method != http.MethodGet && c.Request().Method != http.MethodDelete) {
		var err error
		body, err = io.ReadAll(c.Request().Body)
		if err != nil {
			return false
		}
		c.Request().Body = io.NopCloser(bytes.NewReader(body))
	}

	// Build the canonical signing message: METHOD\nPATH?QUERY\nTIMESTAMP\nBODY
	pathWithQuery := c.Request().URL.RequestURI()
	msg := hmacutil.BuildMessage(c.Request().Method, pathWithQuery, ts, body)

	return hmacutil.Verify([]byte(hmacSecret), msg, sig)
}

// RequireProfileRead checks the credential's resource permission. The
// controller still resolves which profiles the authenticated actor may read.
func RequireProfileRead(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		actor, ok := AuthenticatedPrincipalFromContext(c.Request().Context())
		if !ok {
			return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
		}
		if !actor.HasPermission(entities.PermissionProfileRead) {
			return echo.NewHTTPError(http.StatusForbidden, "Insufficient permissions")
		}
		return next(c)
	}
}
