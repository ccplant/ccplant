package controllers

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/google/go-github/v57/github"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	"github.com/takutakahashi/agentapi-proxy/internal/serviceauth"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/utils"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

const (
	githubConnectionLabel      = "agentapi.ccplant.io/github-connection"
	githubIdentityLabel        = "agentapi.ccplant.io/github-identity"
	githubPrincipalLabel       = "agentapi.ccplant.io/github-principal"
	githubOAuthStateLabel      = "agentapi.ccplant.io/github-oauth-state"
	githubBrokerLeaseLabel     = "agentapi.ccplant.io/github-broker-lease"
	githubOAuthStateTTL        = 10 * time.Minute
	githubBrokerLeaseReadLimit = 8
)

var githubSecretEnvPattern = regexp.MustCompile(`^GITHUB_OAUTH_[A-Z0-9_]+_CLIENT_SECRET$`)

const githubAppPrivateKeyKey = "github_app_private_key"
const githubConnectionTestToken = "ccplant-e2e-dummy-token"

type githubAppConfiguration struct {
	AppID int64 `json:"app_id"`
}

type githubConnection struct {
	resourceVersion   string
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	AuthType          string                  `json:"auth_type"`
	BaseURL           string                  `json:"base_url"`
	APIURL            string                  `json:"api_url"`
	OAuthClientID     string                  `json:"oauth_client_id"`
	OAuthScope        string                  `json:"oauth_scope"`
	SecretSource      string                  `json:"secret_source"`
	SecretEnvironment string                  `json:"secret_environment,omitempty"`
	Enabled           bool                    `json:"enabled"`
	ShowOnLogin       *bool                   `json:"show_on_login"`
	AllowUserCreation bool                    `json:"allow_user_creation"`
	Organizations     []string                `json:"organizations,omitempty"`
	TestMode          bool                    `json:"test_mode"`
	GitHubApp         *githubAppConfiguration `json:"github_app,omitempty"`
	CreatedAt         time.Time               `json:"created_at"`
	UpdatedAt         time.Time               `json:"updated_at"`
}

type githubConnectionResponse struct {
	githubConnection
	SecretConfigured              bool   `json:"secret_configured"`
	GitHubAppPrivateKeyConfigured bool   `json:"github_app_private_key_configured"`
	CallbackURL                   string `json:"callback_url"`
	LinkedIdentities              int    `json:"linked_identities"`
}

type githubConnectionRequest struct {
	Name              string                  `json:"name"`
	AuthType          string                  `json:"auth_type"`
	BaseURL           string                  `json:"base_url"`
	APIURL            string                  `json:"api_url"`
	OAuthClientID     string                  `json:"oauth_client_id"`
	OAuthScope        string                  `json:"oauth_scope"`
	Enabled           *bool                   `json:"enabled,omitempty"`
	ShowOnLogin       *bool                   `json:"show_on_login,omitempty"`
	AllowUserCreation *bool                   `json:"allow_user_creation,omitempty"`
	Organizations     []string                `json:"organizations,omitempty"`
	TestMode          *bool                   `json:"test_mode,omitempty"`
	GitHubApp         *githubAppConfiguration `json:"github_app,omitempty"`
	Secret            struct {
		Source      string `json:"source"`
		Value       string `json:"value,omitempty"`
		Environment string `json:"environment,omitempty"`
	} `json:"oauth_client_secret"`
}

type githubSecretUpdate struct {
	Source      string `json:"source"`
	Value       string `json:"value,omitempty"`
	Environment string `json:"environment,omitempty"`
}

type githubAppPrivateKeyUpdate struct {
	Value string `json:"value"`
}

type githubAppTestRequest struct {
	Repository string `json:"repository"`
}

type githubBrokerLease struct {
	ConnectionVersion   string                      `json:"connection_version,omitempty"`
	Routes              map[string]githubLeaseRoute `json:"routes,omitempty"`
	ConnectionCreatedAt *time.Time                  `json:"connection_created_at,omitempty"`
	SessionID           string                      `json:"session_id"`
	ConnectionID        string                      `json:"connection_id"`
	PrincipalID         string                      `json:"principal_id,omitempty"`
	Repository          string                      `json:"repository"`
	Repositories        []string                    `json:"repositories,omitempty"`
	ExpiresAt           time.Time                   `json:"expires_at"`
	TokenHash           string                      `json:"token_hash"`
	TestMode            bool                        `json:"test_mode,omitempty"`
}

type githubCachedToken struct {
	Token     string
	ExpiresAt time.Time
}

type githubPrincipal struct {
	ID                string    `json:"id"`
	InternalUserID    string    `json:"internal_user_id"`
	ApplicationUserID string    `json:"application_user_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

type principalRepairIdentityRequest struct {
	ConnectionID     string `json:"connection_id"`
	GitHubUserID     int64  `json:"github_user_id"`
	Login            string `json:"login,omitempty"`
	AvatarURL        string `json:"avatar_url,omitempty"`
	ReassignExisting bool   `json:"reassign_existing,omitempty"`
}

type principalRepairRequest struct {
	ClearApplicationUserID bool                             `json:"clear_application_user_id,omitempty"`
	Identities             []principalRepairIdentityRequest `json:"identities,omitempty"`
}

type principalRepairResponse struct {
	Principal  githubPrincipal  `json:"principal"`
	Identities []githubIdentity `json:"identities"`
}

type githubIdentity struct {
	ID           string    `json:"id"`
	PrincipalID  string    `json:"principal_id"`
	ConnectionID string    `json:"connection_id"`
	GitHubUserID int64     `json:"github_user_id"`
	Login        string    `json:"login"`
	AvatarURL    string    `json:"avatar_url,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

const githubAccessTokenKey = "access_token"
const githubExpiresAtKey = "expires_at"
const githubRefreshTokenKey = "refresh_token"
const githubRefreshExpiresAtKey = "refresh_token_expires_at"

const (
	githubAuthTypeOAuthApp      = "oauth_app"
	githubAuthTypeGitHubAppUser = "github_app_user"
)

type githubOAuthToken struct {
	AccessToken           string
	ExpiresAt             *time.Time
	RefreshToken          string
	RefreshTokenExpiresAt *time.Time
}

type githubIdentityResponse struct {
	githubIdentity
	ConnectionName string `json:"connection_name"`
	BaseURL        string `json:"base_url"`
	Current        bool   `json:"current"`
}

type githubOAuthState struct {
	ConnectionCreatedAt *time.Time `json:"connection_created_at,omitempty"`
	ConnectionVersion   string     `json:"connection_version,omitempty"`
	ID                  string     `json:"id"`
	ConnectionID        string     `json:"connection_id"`
	PrincipalID         string     `json:"principal_id"`
	InternalUserID      string     `json:"internal_user_id"`
	ReturnTo            string     `json:"return_to"`
	CallbackURL         string     `json:"callback_url"`
	Mode                string     `json:"mode,omitempty"`
	ExpiresAt           time.Time  `json:"expires_at"`
}

type GitHubConnectionLoginResult struct {
	AccessToken  string
	APIURL       string
	UserID       string
	ConnectionID string
}

type githubOAuthUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// GitHubConnectionsController manages administrator-defined GitHub OAuth
// connections and user-owned external identities.
type GitHubConnectionsController struct {
	client           kubernetes.Interface
	namespace        string
	httpClient       *http.Client
	callbackURL      string
	builtInAPIURL    string
	encryptedStorage bool
	brokerMu         sync.Mutex
	brokerLeaseReads chan struct{}
	identityTokenMu  sync.Mutex
	tokenCache       map[string]githubCachedToken
	membershipRepo   ports.TeamMembershipRepository
	membershipSyncer interface {
		AutoSyncForPrincipal(context.Context, string, string) error
	}
}

func NewGitHubConnectionsController(client kubernetes.Interface, namespace, publicBaseURL string, encryptedStorage ...bool) *GitHubConnectionsController {
	controller := &GitHubConnectionsController{
		client:           client,
		namespace:        namespace,
		httpClient:       utils.NewPublicHTTPClient(),
		builtInAPIURL:    "https://api.github.com",
		tokenCache:       make(map[string]githubCachedToken),
		brokerLeaseReads: make(chan struct{}, githubBrokerLeaseReadLimit),
	}
	if publicBaseURL != "" {
		controller.callbackURL = strings.TrimSuffix(publicBaseURL, "/") + "/auth/github-connections/callback"
	}
	if len(encryptedStorage) > 0 {
		controller.encryptedStorage = encryptedStorage[0]
	}
	return controller
}

// SetBuiltInAPIURL configures the API endpoint used with credentials issued by
// the deployment-wide GitHub OAuth provider. It differs from administrator-
// defined GitHub connections, whose API endpoints are stored per connection.
func (c *GitHubConnectionsController) SetBuiltInAPIURL(apiURL string) {
	if normalized := strings.TrimSpace(apiURL); normalized != "" {
		c.builtInAPIURL = strings.TrimSuffix(normalized, "/")
	}
}

func (c *GitHubConnectionsController) builtInConnection() githubConnection {
	return githubConnection{ID: "github", APIURL: c.builtInAPIURL, Enabled: true}
}

func (c *GitHubConnectionsController) isBuiltInConnection(connection githubConnection) bool {
	builtInAPIURL := strings.TrimSuffix(strings.TrimSpace(c.builtInAPIURL), "/")
	connectionAPIURL := strings.TrimSuffix(strings.TrimSpace(connection.APIURL), "/")
	if builtInAPIURL != "" && connectionAPIURL != "" {
		return strings.EqualFold(builtInAPIURL, connectionAPIURL)
	}
	// Keep compatibility with principals created by the default GitHub.com
	// provider before the built-in API URL was recorded by this controller.
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(connection.BaseURL), "/"), "https://github.com")
}

func (c *GitHubConnectionsController) SetMembershipRepository(repo ports.TeamMembershipRepository) {
	c.membershipRepo = repo
}

func (c *GitHubConnectionsController) SetMembershipSyncer(syncer interface {
	AutoSyncForPrincipal(context.Context, string, string) error
}) {
	c.membershipSyncer = syncer
}

func (c *GitHubConnectionsController) Create(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubCreate, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	var request githubConnectionRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	baseURL, err := normalizeGitHubURL(request.BaseURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid base_url").SetInternal(err)
	}
	apiURL, err := normalizeGitHubURL(request.APIURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid api_url").SetInternal(err)
	}
	testMode := request.TestMode != nil && *request.TestMode
	if strings.TrimSpace(request.Name) == "" || (!testMode && strings.TrimSpace(request.OAuthClientID) == "") {
		return echo.NewHTTPError(http.StatusBadRequest, "name and oauth_client_id are required")
	}
	authType, err := normalizeGitHubAuthType(request.AuthType)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if !testMode || request.Secret.Source != "" {
		if err := validateGitHubSecret(request.Secret.Source, request.Secret.Value, request.Secret.Environment); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}
	if request.Secret.Source == "encrypted" && !c.encryptedStorage {
		return echo.NewHTTPError(http.StatusBadRequest, "encrypted secret storage requires the libsql-encrypted or kubernetes KV backend")
	}

	now := time.Now().UTC()
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	showOnLogin := true
	if request.ShowOnLogin != nil {
		showOnLogin = *request.ShowOnLogin
	}
	connection := githubConnection{
		ID: uuid.NewString(), Name: strings.TrimSpace(request.Name), AuthType: authType, BaseURL: baseURL, APIURL: apiURL,
		OAuthClientID: strings.TrimSpace(request.OAuthClientID), OAuthScope: oauthScopeForAuthType(authType, request.OAuthScope), SecretSource: request.Secret.Source,
		SecretEnvironment: request.Secret.Environment, Enabled: enabled, ShowOnLogin: &showOnLogin,
		AllowUserCreation: request.AllowUserCreation != nil && *request.AllowUserCreation,
		Organizations:     normalizeOrganizations(request.Organizations), CreatedAt: now, UpdatedAt: now,
		GitHubApp: request.GitHubApp, TestMode: testMode,
	}
	if err := validateGitHubApp(connection.GitHubApp); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := c.validateOrganizationAssignments(ctx.Request().Context(), connection.ID, connection.Organizations); err != nil {
		return echo.NewHTTPError(http.StatusConflict, err.Error())
	}
	if err := c.writeConnection(ctx.Request().Context(), entities.PermissionGitHubCreate, connection, request.Secret.Value, ""); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create GitHub connection").SetInternal(err)
	}
	return ctx.JSON(http.StatusCreated, c.connectionResponse(ctx.Request().Context(), connection, request.Secret.Value != ""))
}

func (c *GitHubConnectionsController) List(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubList, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connections, err := c.listConnections(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list GitHub connections").SetInternal(err)
	}
	responses := make([]githubConnectionResponse, 0, len(connections))
	for _, connection := range connections {
		responses = append(responses, c.connectionResponse(ctx.Request().Context(), connection, c.secretConfigured(ctx.Request().Context(), connection)))
	}
	return ctx.JSON(http.StatusOK, map[string]any{"connections": responses})
}

func (c *GitHubConnectionsController) Get(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubRead, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, secret, _, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, c.connectionResponse(ctx.Request().Context(), connection, secret != "" || c.secretConfigured(ctx.Request().Context(), connection)))
}

func (c *GitHubConnectionsController) Update(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubUpdate, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, secret, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	previousAppID := int64(0)
	if connection.GitHubApp != nil {
		previousAppID = connection.GitHubApp.AppID
	}
	var request githubConnectionRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if request.Name != "" {
		connection.Name = strings.TrimSpace(request.Name)
	}
	if request.BaseURL != "" {
		connection.BaseURL, err = normalizeGitHubURL(request.BaseURL)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid base_url")
		}
	}
	if request.APIURL != "" {
		connection.APIURL, err = normalizeGitHubURL(request.APIURL)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid api_url")
		}
	}
	if request.OAuthClientID != "" {
		connection.OAuthClientID = strings.TrimSpace(request.OAuthClientID)
	}
	if request.AuthType != "" {
		previousAuthType := connection.AuthType
		connection.AuthType, err = normalizeGitHubAuthType(request.AuthType)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if connection.AuthType == githubAuthTypeOAuthApp && previousAuthType == githubAuthTypeGitHubAppUser && request.OAuthScope == "" {
			connection.OAuthScope = normalizeOAuthScope("")
		} else {
			connection.OAuthScope = oauthScopeForAuthType(connection.AuthType, connection.OAuthScope)
		}
	}
	if request.OAuthScope != "" {
		connection.OAuthScope = oauthScopeForAuthType(connection.AuthType, request.OAuthScope)
	}
	if request.Enabled != nil {
		connection.Enabled = *request.Enabled
	}
	if request.ShowOnLogin != nil {
		connection.ShowOnLogin = request.ShowOnLogin
	}
	if request.AllowUserCreation != nil {
		connection.AllowUserCreation = *request.AllowUserCreation
	}
	if request.TestMode != nil {
		connection.TestMode = *request.TestMode
	}
	if request.Organizations != nil {
		connection.Organizations = normalizeOrganizations(request.Organizations)
		if err := c.validateOrganizationAssignments(ctx.Request().Context(), connection.ID, connection.Organizations); err != nil {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
	}
	if request.GitHubApp != nil {
		if err := validateGitHubApp(request.GitHubApp); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		connection.GitHubApp = request.GitHubApp
	}
	connection.UpdatedAt = time.Now().UTC()
	if err := c.writeConnection(ctx.Request().Context(), entities.PermissionGitHubUpdate, connection, secret, resourceVersion); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update GitHub connection").SetInternal(err)
	}
	if connection.GitHubApp != nil && connection.GitHubApp.AppID != previousAppID {
		c.invalidateGitHubAppTokens(connection.ID)
	}
	return ctx.JSON(http.StatusOK, c.connectionResponse(ctx.Request().Context(), connection, c.secretConfigured(ctx.Request().Context(), connection)))
}

func (c *GitHubConnectionsController) UpdateSecret(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubSecretSet, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	var request githubSecretUpdate
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if err := validateGitHubSecret(request.Source, request.Value, request.Environment); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if request.Source == "encrypted" && !c.encryptedStorage {
		return echo.NewHTTPError(http.StatusBadRequest, "encrypted secret storage requires the libsql-encrypted or kubernetes KV backend")
	}
	connection.SecretSource = request.Source
	connection.SecretEnvironment = request.Environment
	connection.UpdatedAt = time.Now().UTC()
	if err := c.writeConnection(ctx.Request().Context(), entities.PermissionGitHubSecretSet, connection, request.Value, resourceVersion); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update GitHub client secret").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, c.connectionResponse(ctx.Request().Context(), connection, true))
}

func (c *GitHubConnectionsController) DeleteSecret(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubSecretDelete, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	connection.SecretEnvironment = ""
	connection.UpdatedAt = time.Now().UTC()
	if err := c.writeConnection(ctx.Request().Context(), entities.PermissionGitHubSecretDelete, connection, "", resourceVersion); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete GitHub client secret").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *GitHubConnectionsController) UpdateGitHubAppPrivateKey(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubAppKeySet, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	if connection.GitHubApp == nil || connection.GitHubApp.AppID <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "github_app.app_id must be configured first")
	}
	if !c.encryptedStorage {
		return echo.NewHTTPError(http.StatusBadRequest, "encrypted private key storage requires the libsql-encrypted or kubernetes KV backend")
	}
	var request githubAppPrivateKeyUpdate
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if err := validateGitHubAppPrivateKey([]byte(request.Value)); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := c.writeGitHubAppPrivateKey(ctx.Request().Context(), entities.PermissionGitHubAppKeySet, connection, []byte(request.Value), resourceVersion); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update GitHub App private key").SetInternal(err)
	}
	c.invalidateGitHubAppTokens(connection.ID)
	return ctx.JSON(http.StatusOK, c.connectionResponse(ctx.Request().Context(), connection, c.secretConfigured(ctx.Request().Context(), connection)))
}

func (c *GitHubConnectionsController) DeleteGitHubAppPrivateKey(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubAppKeyDelete, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	if err := c.writeGitHubAppPrivateKey(ctx.Request().Context(), entities.PermissionGitHubAppKeyDelete, connection, nil, resourceVersion); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete GitHub App private key").SetInternal(err)
	}
	c.invalidateGitHubAppTokens(connection.ID)
	return ctx.NoContent(http.StatusNoContent)
}

func (c *GitHubConnectionsController) TestGitHubApp(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubAppTest, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, _, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	var request githubAppTestRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	token, expiresAt, err := c.mintGitHubAppToken(ctx.Request().Context(), connection, request.Repository)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return ctx.JSON(http.StatusOK, map[string]any{"valid": token != "", "expires_at": expiresAt})
}

func (c *GitHubConnectionsController) Test(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubTest, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, _, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	_, secretErr := c.resolveClientSecret(ctx.Request().Context(), connection)
	req, err := http.NewRequestWithContext(ctx.Request().Context(), http.MethodGet, connection.APIURL, nil)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid API URL")
	}
	resp, requestErr := c.httpClient.Do(req)
	apiReachable := requestErr == nil && resp.StatusCode < http.StatusInternalServerError
	if resp != nil {
		utils.SafeCloseResponse(resp)
	}
	return ctx.JSON(http.StatusOK, map[string]any{
		"api_reachable":     apiReachable,
		"secret_resolvable": secretErr == nil,
	})
}

func (c *GitHubConnectionsController) Delete(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubDelete, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connection, _, resourceVersion, err := c.loadConnection(ctx.Request().Context(), ctx.Param("id"))
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
	}
	count, err := c.identityCount(ctx.Request().Context(), connection.ID)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "identity store unavailable").SetInternal(err)
	}
	if count > 0 {
		return ctx.JSON(http.StatusConflict, map[string]any{"error": "connection_in_use", "linked_identity_count": count})
	}

	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubDelete, ctx.Param("id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	err = c.client.CoreV1().Secrets(c.namespace).Delete(ctx.Request().Context(), connectionSecretName(connection.ID), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &resourceVersion}})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete GitHub connection").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *GitHubConnectionsController) ListAvailable(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubListAvailable, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	connections, err := c.listConnections(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list GitHub connections").SetInternal(err)
	}
	result := make([]map[string]any, 0, len(connections))
	for _, connection := range connections {
		if connection.Enabled {
			result = append(result, map[string]any{"id": connection.ID, "name": connection.Name, "base_url": connection.BaseURL, "test_mode": connection.TestMode})
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"connections": result})
}

// ListLoginOptions returns only the non-sensitive fields required to render
// the unauthenticated login screen.
func (c *GitHubConnectionsController) ListLoginOptions(ctx echo.Context) error {
	connections, err := c.listConnections(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list GitHub connections").SetInternal(err)
	}
	result := make([]map[string]any, 0, len(connections))
	for _, connection := range connections {
		if connection.Enabled && showConnectionOnLogin(connection) && (connection.TestMode || c.secretConfigured(ctx.Request().Context(), connection)) {
			result = append(result, map[string]any{"id": connection.ID, "name": connection.Name, "base_url": connection.BaseURL, "test_mode": connection.TestMode})
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"connections": result})
}

// StartLogin initiates an unauthenticated OAuth login using an administrator
// configured connection. State is kept server-side so the callback does not
// need to expose or separately carry the connection ID.
func (c *GitHubConnectionsController) StartLogin(ctx echo.Context) error {
	var request struct {
		ConnectionID string `json:"connection_id"`
		CallbackURL  string `json:"callback_url"`
	}
	if err := ctx.Bind(&request); err != nil || request.ConnectionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "connection_id is required")
	}
	connection, _, version, err := c.loadConnection(ctx.Request().Context(), request.ConnectionID)
	if err != nil || !connection.Enabled {
		return echo.NewHTTPError(http.StatusBadRequest, "GitHub connection is unavailable")
	}
	if connection.TestMode && showConnectionOnLogin(connection) {
		return connection.simulateAuthentication(ctx)
	}
	if connection.TestMode || !c.secretConfigured(ctx.Request().Context(), connection) {
		return echo.NewHTTPError(http.StatusBadRequest, "GitHub connection is unavailable")
	}
	callbackURL, err := c.resolveLoginCallbackURL(ctx, request.CallbackURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid callback_url")
	}
	state := githubOAuthState{ID: uuid.NewString(), ConnectionID: connection.ID, ConnectionVersion: version, ConnectionCreatedAt: &connection.CreatedAt, CallbackURL: callbackURL, Mode: "login", ExpiresAt: time.Now().UTC().Add(githubOAuthStateTTL)}
	if err := c.createObject(ctx.Request().Context(), stateSecretName(state.ID), githubOAuthStateLabel, state, nil); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create OAuth state").SetInternal(err)
	}
	params := url.Values{"client_id": {connection.OAuthClientID}, "redirect_uri": {callbackURL}, "state": {state.ID}, "scope": {oauthScopeForAuthType(connection.AuthType, connection.OAuthScope)}}
	return ctx.JSON(http.StatusOK, map[string]string{"auth_url": connection.BaseURL + "/login/oauth/authorize?" + params.Encode(), "state": state.ID})
}

func (c *GitHubConnectionsController) CompleteLogin(ctx context.Context, stateID, code string) (*GitHubConnectionLoginResult, error) {
	if stateID == "" || code == "" {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "code and state are required")
	}
	call := &githubCallback{ctx}
	grant, err := c.authorizeCallback(call, stateID, "login")
	if err != nil {
		return nil, err
	}
	state, err := c.consumeCallback(call, grant, stateID, "login")
	if err != nil {
		return nil, err
	}
	connection, _, version, err := c.loadConnection(ctx, state.ConnectionID)
	if err != nil || !connection.Enabled || connection.TestMode || (state.ConnectionVersion != "" && state.ConnectionVersion != version) || (state.ConnectionCreatedAt != nil && !state.ConnectionCreatedAt.Equal(connection.CreatedAt)) {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub connection is unavailable")
	}
	clientSecret, err := c.resolveClientSecret(ctx, connection)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub connection secret is unavailable")
	}
	token, err := c.exchangeCode(ctx, connection, clientSecret, code, state.CallbackURL)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "OAuth authentication failed").SetInternal(err)
	}
	githubUser, err := c.fetchGitHubUser(ctx, connection, token.AccessToken)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub user lookup failed").SetInternal(err)
	}
	if !c.callbackCurrent(call, grant, "login", connection, version) {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub connection changed during authentication")
	}
	principal, created, err := c.resolveLoginPrincipalWithOAuthToken(ctx, connection, githubUser, token)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "GitHub identity could not be resolved").SetInternal(err)
	}
	if created && c.membershipSyncer != nil {
		if syncErr := c.membershipSyncer.AutoSyncForPrincipal(ctx, principal.ID, "identity_created"); syncErr != nil {
			log.Printf("[GITHUB_MEMBERSHIP] Initial membership sync failed for principal %q: %v", principal.ID, syncErr)
		}
	}
	return &GitHubConnectionLoginResult{AccessToken: token.AccessToken, APIURL: connection.APIURL, UserID: principal.ID, ConnectionID: connection.ID}, nil
}

// ResolvePrincipalIDForGitHubUser maps the legacy GitHub OAuth flow onto the
// same stable principal IDs used by connection-based login.
func (c *GitHubConnectionsController) ResolvePrincipalIDForGitHubUser(ctx context.Context, githubUserID int64) (string, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return "", err
	}
	for _, identity := range identities {
		if identity.GitHubUserID != githubUserID {
			continue
		}
		connection, _, _, err := c.loadConnection(ctx, identity.ConnectionID)
		if err == nil && c.isBuiltInConnection(connection) {
			return identity.PrincipalID, nil
		}
	}
	principal, err := c.getOrCreatePrincipal(ctx, fmt.Sprintf("github:%d", githubUserID))
	if err != nil {
		return "", err
	}
	return principal.ID, nil
}

// ResolveApplicationUserIDForGitHubUser returns the user ID used to own
// personal-scoped resources for a GitHub identity. Connection-backed
// identities keep their stable principal (or an explicitly linked local user),
// while the legacy built-in GitHub flow is bound to the GitHub login so
// resources created before stable principals were introduced remain visible.
func (c *GitHubConnectionsController) ResolveApplicationUserIDForGitHubUser(ctx context.Context, githubUserID int64, login string) (string, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return "", err
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return "", err
	}
	for _, identity := range identities {
		if identity.GitHubUserID != githubUserID {
			continue
		}
		connection, _, _, loadErr := c.loadConnection(ctx, identity.ConnectionID)
		if loadErr != nil || !c.isBuiltInConnection(connection) {
			continue
		}
		for _, principal := range principals {
			if principal.ID == identity.PrincipalID {
				return applicationUserID(principal), nil
			}
		}
		return "", errors.New("principal for GitHub identity not found")
	}

	principal, err := c.getOrCreatePrincipal(ctx, fmt.Sprintf("github:%d", githubUserID))
	if err != nil {
		return "", err
	}
	if principal.ApplicationUserID == "" && login != "" {
		// Concurrent first logins may both see an unbound legacy principal.
		// Check the binding on the same revision we update and preserve the
		// winner if another request (or replica) binds it first.
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var current githubPrincipal
			secret, err := c.loadObject(ctx, principalSecretName(principal.InternalUserID), &current)
			if err != nil {
				return err
			}
			if current.ID != principal.ID || current.InternalUserID != principal.InternalUserID {
				return echo.ErrForbidden
			}
			if current.ApplicationUserID == "" {
				current.ApplicationUserID = login
				if err := c.updatePrincipal(ctx, secret, current); err != nil {
					return err
				}
			}
			principal = current
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return applicationUserID(principal), nil
}

func (c *GitHubConnectionsController) OAuthStateMode(ctx context.Context, stateID string) (string, error) {
	var state githubOAuthState
	_, err := c.loadObject(ctx, stateSecretName(stateID), &state)
	if err != nil || state.ID != stateID || time.Now().UTC().After(state.ExpiresAt) {
		return "", errors.New("OAuth state is invalid or expired")
	}
	return state.Mode, nil
}

func (c *GitHubConnectionsController) ListIdentities(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubIdentityList, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	principal, err := c.loadPrincipalForUser(ctx.Request().Context(), user)
	if apierrors.IsNotFound(err) {
		return ctx.JSON(http.StatusOK, map[string]any{"principal_id": nil, "identities": []any{}})
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load principal").SetInternal(err)
	}
	identities, err := c.listIdentities(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list GitHub identities").SetInternal(err)
	}
	result := make([]githubIdentityResponse, 0)
	credential, _ := auth.GetCredentialContext(ctx)
	matching := make([]githubIdentity, 0)
	for _, identity := range identities {
		if identity.PrincipalID != principal.ID {
			continue
		}
		matching = append(matching, identity)
	}
	connections := make([]*githubConnection, len(matching))
	group, groupCtx := errgroup.WithContext(ctx.Request().Context())
	group.SetLimit(8)
	for i := range matching {
		i := i
		group.Go(func() error {
			connection, _, _, loadErr := c.loadConnection(groupCtx, matching[i].ConnectionID)
			if loadErr == nil {
				connections[i] = &connection
			}
			return nil
		})
	}
	_ = group.Wait()
	for i, identity := range matching {
		if connection := connections[i]; connection != nil {
			result = append(result, githubIdentityResponse{githubIdentity: identity, ConnectionName: connection.Name, BaseURL: connection.BaseURL, Current: credential != nil && credential.Kind == auth.CredentialKindGitHub && credential.ConnectionID == identity.ConnectionID})
		}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"principal_id": principal.ID, "identities": result})
}

func (c *GitHubConnectionsController) StartLink(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubIdentityLink, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	var request struct {
		ConnectionID string `json:"connection_id"`
		ReturnTo     string `json:"return_to"`
		CallbackURL  string `json:"callback_url"`
	}
	if err := ctx.Bind(&request); err != nil || request.ConnectionID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "connection_id is required")
	}
	connection, _, version, err := c.loadConnection(ctx.Request().Context(), request.ConnectionID)
	if apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusNotFound, "GitHub connection not found")
	}
	if err != nil || !connection.Enabled {
		return echo.NewHTTPError(http.StatusBadRequest, "GitHub connection is unavailable")
	}
	if connection.TestMode {
		return connection.simulateAuthentication(ctx)
	}
	if !c.encryptedStorage {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "account linking requires the libsql-encrypted or kubernetes KV backend")
	}
	principal, err := c.getOrCreatePrincipalForUser(ctx.Request().Context(), user)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to resolve principal").SetInternal(err)
	}
	returnTo := sanitizeReturnTo(request.ReturnTo)
	callbackURL, err := c.resolveCallbackURL(ctx, request.CallbackURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid callback_url")
	}
	state := githubOAuthState{ID: uuid.NewString(), ConnectionID: connection.ID, ConnectionVersion: version, ConnectionCreatedAt: &connection.CreatedAt, PrincipalID: principal.ID, InternalUserID: principal.InternalUserID, ReturnTo: returnTo, CallbackURL: callbackURL, Mode: "link", ExpiresAt: time.Now().UTC().Add(githubOAuthStateTTL)}

	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubIdentityLink, "") {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	if err := c.createObject(ctx.Request().Context(), stateSecretName(state.ID), githubOAuthStateLabel, state, nil); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create OAuth state").SetInternal(err)
	}
	params := url.Values{"client_id": {connection.OAuthClientID}, "redirect_uri": {callbackURL}, "state": {state.ID}, "scope": {oauthScopeForAuthType(connection.AuthType, connection.OAuthScope)}}
	return ctx.JSON(http.StatusOK, map[string]string{"authorization_url": connection.BaseURL + "/login/oauth/authorize?" + params.Encode()})
}

func normalizeOAuthScope(scope string) string {
	if scope = strings.TrimSpace(scope); scope != "" {
		return strings.Join(strings.Fields(scope), " ")
	}
	return "read:user read:org project"
}

func (c *GitHubConnectionsController) Callback(ctx echo.Context) error {
	stateID, code := ctx.QueryParam("state"), ctx.QueryParam("code")
	if stateID == "" || code == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "code and state are required")
	}
	call := &githubCallback{ctx.Request().Context()}
	grant, err := c.authorizeCallback(call, stateID, "link")
	if err != nil {
		return err
	}
	state, err := c.consumeCallback(call, grant, stateID, "link")
	if err != nil {
		return err
	}
	connection, _, version, err := c.loadConnection(ctx.Request().Context(), state.ConnectionID)
	if err != nil || !connection.Enabled || connection.TestMode || (state.ConnectionVersion != "" && state.ConnectionVersion != version) || (state.ConnectionCreatedAt != nil && !state.ConnectionCreatedAt.Equal(connection.CreatedAt)) {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "connection_unavailable")
	}
	clientSecret, err := c.resolveClientSecret(ctx.Request().Context(), connection)
	if err != nil {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "secret_unavailable")
	}
	token, err := c.exchangeCode(ctx.Request().Context(), connection, clientSecret, code, state.CallbackURL)
	if err != nil {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "token_exchange_failed")
	}
	githubUser, err := c.fetchGitHubUser(ctx.Request().Context(), connection, token.AccessToken)
	if err != nil {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "user_lookup_failed")
	}
	if !c.callbackCurrent(call, grant, "link", connection, version) {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "connection_unavailable")
	}
	principal, err := c.loadPrincipal(ctx.Request().Context(), state.InternalUserID)
	if err != nil || principal.ID != state.PrincipalID {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "identity_link_failed")
	}
	identity := githubIdentity{ID: uuid.NewString(), PrincipalID: state.PrincipalID, ConnectionID: connection.ID, GitHubUserID: githubUser.ID, Login: githubUser.Login, AvatarURL: githubUser.AvatarURL, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	created, err := c.linkIdentityOAuthToken(ctx.Request().Context(), identity, token)
	if errors.Is(err, errIdentityConflict) {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "identity_linked_to_another_principal")
	}
	if err != nil {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "error", "identity_link_failed")
	}
	if !created {
		return c.redirectOAuthResult(ctx, state.ReturnTo, "success", "already_linked")
	}
	if c.membershipSyncer != nil {
		if syncErr := c.membershipSyncer.AutoSyncForPrincipal(ctx.Request().Context(), identity.PrincipalID, "identity_linked"); syncErr != nil {
			log.Printf("[GITHUB_MEMBERSHIP] Linked identity sync failed for principal %q: %v", identity.PrincipalID, syncErr)
		}
	}
	return c.redirectOAuthResult(ctx, state.ReturnTo, "success", "linked")
}

func (c *GitHubConnectionsController) Unlink(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubIdentityUnlink, ctx.Param("identity_id")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	principal, err := c.loadPrincipalForUser(ctx.Request().Context(), user)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "principal not found")
	}
	identities, err := c.listIdentities(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list identities")
	}
	for _, identity := range identities {
		if identity.ID != ctx.Param("identity_id") || identity.PrincipalID != principal.ID {
			continue
		}
		if credential, ok := auth.GetCredentialContext(ctx); ok && credential.Kind == auth.CredentialKindGitHub && credential.ConnectionID == identity.ConnectionID {
			return echo.NewHTTPError(http.StatusConflict, "the connection used by the current login cannot be unlinked")
		}
		var current githubIdentity
		secret, err := c.loadObject(ctx.Request().Context(), identitySecretName(identity.ConnectionID, identity.GitHubUserID), &current)
		if apierrors.IsNotFound(err) || (err == nil && (current.ID != identity.ID || current.PrincipalID != principal.ID)) {
			return echo.NewHTTPError(http.StatusNotFound, "GitHub identity not found")
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub identity").SetInternal(err)
		}

		if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubIdentityUnlink, ctx.Param("identity_id")) {
			return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
		}
		if err := c.client.CoreV1().Secrets(c.namespace).Delete(ctx.Request().Context(), secret.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &secret.ResourceVersion}}); apierrors.IsConflict(err) {
			return echo.NewHTTPError(http.StatusConflict, "GitHub identity changed during unlink")
		} else if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to unlink identity").SetInternal(err)
		}
		return ctx.NoContent(http.StatusNoContent)
	}
	return echo.NewHTTPError(http.StatusNotFound, "GitHub identity not found")
}

// DeletePrincipal removes an accidentally created GitHub principal and all of
// its linked identities. Team membership snapshots are derived from external
// GitHub state and may temporarily retain the deleted principal until the next
// synchronization.
func (c *GitHubConnectionsController) DeletePrincipal(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalDelete, ctx.Param("principalId")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	principalID := strings.TrimSpace(ctx.Param("principalId"))
	if principalID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "principal_id is required")
	}

	principals, err := c.listPrincipals(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list principals").SetInternal(err)
	}
	var target *githubPrincipal
	for i := range principals {
		if principals[i].ID == principalID {
			target = &principals[i]
			break
		}
	}
	if target == nil {
		return echo.NewHTTPError(http.StatusNotFound, "principal not found")
	}

	identities, err := c.listIdentities(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list identities").SetInternal(err)
	}
	for _, identity := range identities {
		if identity.PrincipalID != principalID {
			continue
		}

		if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalDelete, ctx.Param("principalId")) {
			return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
		}
		current, loadErr := c.loadMatchingGitHubIdentity(ctx.Request().Context(), identity)
		if loadErr != nil {
			return echo.ErrConflict
		}
		if err := c.client.CoreV1().Secrets(c.namespace).Delete(ctx.Request().Context(), current.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &current.ResourceVersion}}); err != nil && !apierrors.IsNotFound(err) {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete principal identity").SetInternal(err)
		}
	}

	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalDelete, ctx.Param("principalId")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	var current githubPrincipal
	stored, loadErr := c.loadObject(ctx.Request().Context(), principalSecretName(target.InternalUserID), &current)
	if loadErr != nil || current.ID != principalID || current.InternalUserID != target.InternalUserID {
		return echo.ErrConflict
	}
	if err := c.client.CoreV1().Secrets(c.namespace).Delete(ctx.Request().Context(), stored.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &stored.ResourceVersion}}); err != nil {
		if apierrors.IsNotFound(err) {
			return echo.NewHTTPError(http.StatusNotFound, "principal not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete principal").SetInternal(err)
	}
	return ctx.NoContent(http.StatusNoContent)
}

// RepairPrincipal repairs authentication links without changing resource ownership.
// It is intentionally admin-only (enforced by the router) because an identity
// reassignment changes which external account can authenticate as a principal.
func (c *GitHubConnectionsController) RepairPrincipal(ctx echo.Context) error {
	if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalRepair, ctx.Param("principalId")) {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
	}
	principalID := strings.TrimSpace(ctx.Param("principalId"))
	if principalID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "principal_id is required")
	}
	var request principalRepairRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request").SetInternal(err)
	}
	if !request.ClearApplicationUserID && len(request.Identities) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one repair operation is required")
	}

	principals, err := c.listPrincipals(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list principals").SetInternal(err)
	}
	var principal *githubPrincipal
	for i := range principals {
		if principals[i].ID == principalID {
			value := principals[i]
			principal = &value
			break
		}
	}
	if principal == nil {
		return echo.NewHTTPError(http.StatusNotFound, "principal not found")
	}

	seen := map[string]struct{}{}
	for _, identity := range request.Identities {
		identity.ConnectionID = strings.TrimSpace(identity.ConnectionID)
		if identity.ConnectionID == "" || identity.GitHubUserID <= 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "connection_id and a positive github_user_id are required")
		}
		key := fmt.Sprintf("%s:%d", identity.ConnectionID, identity.GitHubUserID)
		if _, exists := seen[key]; exists {
			return echo.NewHTTPError(http.StatusBadRequest, "duplicate identity in request")
		}
		seen[key] = struct{}{}
		if _, _, _, err := c.loadConnection(ctx.Request().Context(), identity.ConnectionID); err != nil {
			if apierrors.IsNotFound(err) {
				return echo.NewHTTPError(http.StatusBadRequest, "GitHub connection not found")
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub connection").SetInternal(err)
		}
		var existing githubIdentity
		_, err := c.loadObject(ctx.Request().Context(), identitySecretName(identity.ConnectionID, identity.GitHubUserID), &existing)
		if err == nil && existing.PrincipalID != principalID && !identity.ReassignExisting {
			return echo.NewHTTPError(http.StatusConflict, "GitHub identity belongs to another principal; set reassign_existing to move it")
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to inspect GitHub identity").SetInternal(err)
		}
	}

	if request.ClearApplicationUserID && principal.ApplicationUserID != "" {
		secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx.Request().Context(), principalSecretName(principal.InternalUserID), metav1.GetOptions{})
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to load principal").SetInternal(err)
		}
		var current githubPrincipal
		if err := json.Unmarshal(secret.Data["record.json"], &current); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to decode principal").SetInternal(err)
		}
		if current.ID != principalID {
			return echo.NewHTTPError(http.StatusConflict, "principal changed during repair")
		}
		current.ApplicationUserID = ""
		principal = &current
		record, err := json.Marshal(current)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to encode principal").SetInternal(err)
		}
		secret.Data["record.json"] = record

		if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalRepair, ctx.Param("principalId")) {
			return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
		}
		if _, err := c.client.CoreV1().Secrets(c.namespace).Update(ctx.Request().Context(), secret, metav1.UpdateOptions{}); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to update principal").SetInternal(err)
		}
	}

	for _, requested := range request.Identities {
		requested.ConnectionID = strings.TrimSpace(requested.ConnectionID)
		name := identitySecretName(requested.ConnectionID, requested.GitHubUserID)
		var identity githubIdentity
		secret, err := c.loadObject(ctx.Request().Context(), name, &identity)
		now := time.Now().UTC()
		if apierrors.IsNotFound(err) {
			identity = githubIdentity{ID: uuid.NewString(), PrincipalID: principalID, ConnectionID: requested.ConnectionID, GitHubUserID: requested.GitHubUserID, Login: strings.TrimSpace(requested.Login), AvatarURL: strings.TrimSpace(requested.AvatarURL), CreatedAt: now, UpdatedAt: now}

			if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalRepair, ctx.Param("principalId")) {
				return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
			}
			if err := c.createObject(ctx.Request().Context(), name, githubIdentityLabel, identity, nil); err != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, "failed to create GitHub identity").SetInternal(err)
			}
			continue
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to load GitHub identity").SetInternal(err)
		}
		if identity.PrincipalID != principalID && !requested.ReassignExisting {
			return echo.NewHTTPError(http.StatusConflict, "GitHub identity belongs to another principal; set reassign_existing to move it")
		}
		identity.PrincipalID = principalID
		if login := strings.TrimSpace(requested.Login); login != "" {
			identity.Login = login
		}
		if avatarURL := strings.TrimSpace(requested.AvatarURL); avatarURL != "" {
			identity.AvatarURL = avatarURL
		}
		identity.UpdatedAt = now
		record, err := json.Marshal(identity)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to encode GitHub identity").SetInternal(err)
		}
		secret.Data["record.json"] = record

		if !auth.CheckGitHubActor(ctx, entities.PermissionGitHubPrincipalRepair, ctx.Param("principalId")) {
			return echo.NewHTTPError(http.StatusForbidden, "authentication required for GitHub operation")
		}
		if _, err := c.client.CoreV1().Secrets(c.namespace).Update(ctx.Request().Context(), secret, metav1.UpdateOptions{}); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to update GitHub identity").SetInternal(err)
		}
	}

	identities, err := c.listIdentities(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list identities").SetInternal(err)
	}
	linked := make([]githubIdentity, 0)
	for _, identity := range identities {
		if identity.PrincipalID == principalID {
			linked = append(linked, identity)
		}
	}
	return ctx.JSON(http.StatusOK, principalRepairResponse{Principal: *principal, Identities: linked})
}

var errIdentityConflict = errors.New("GitHub identity belongs to another principal")

func (c *GitHubConnectionsController) linkIdentity(ctx context.Context, identity githubIdentity, accessToken string, expiresAt *time.Time) (bool, error) {
	return c.linkIdentityOAuthToken(ctx, identity, githubOAuthToken{AccessToken: accessToken, ExpiresAt: expiresAt})
}

func (c *GitHubConnectionsController) linkIdentityOAuthToken(ctx context.Context, identity githubIdentity, token githubOAuthToken) (bool, error) {
	name := identitySecretName(identity.ConnectionID, identity.GitHubUserID)
	var existing githubIdentity
	secret, err := c.loadObject(ctx, name, &existing)
	if err == nil {
		if existing.PrincipalID == identity.PrincipalID {
			storeGitHubOAuthToken(secret.Data, token)
			_, err = c.client.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{})
			return false, err
		}
		return false, errIdentityConflict
	}
	if !apierrors.IsNotFound(err) {
		return false, err
	}
	record, err := json.Marshal(identity)
	if err != nil {
		return false, err
	}
	data := map[string][]byte{"record.json": record}
	storeGitHubOAuthToken(data, token)
	_, err = c.client.CoreV1().Secrets(c.namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: c.namespace, Labels: map[string]string{githubIdentityLabel: "true", "agentapi.ccplant.io/connection-id": identity.ConnectionID}}, Data: data}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return c.linkIdentityOAuthToken(ctx, identity, token)
	}
	return err == nil, err
}

func storeGitHubOAuthToken(data map[string][]byte, token githubOAuthToken) {
	data[githubAccessTokenKey] = []byte(token.AccessToken)
	storeOptionalTime(data, githubExpiresAtKey, token.ExpiresAt)
	if token.RefreshToken != "" {
		data[githubRefreshTokenKey] = []byte(token.RefreshToken)
	} else {
		delete(data, githubRefreshTokenKey)
	}
	storeOptionalTime(data, githubRefreshExpiresAtKey, token.RefreshTokenExpiresAt)
}

func storeOptionalTime(data map[string][]byte, key string, value *time.Time) {
	if value == nil {
		delete(data, key)
		return
	}
	data[key] = []byte(value.UTC().Format(time.RFC3339))
}

// ResolveAccessToken returns the selected linked credential for the authenticated user.
func (c *GitHubConnectionsController) ResolveAccessToken(ctx context.Context, user *entities.User, connectionID string) (string, error) {
	if user == nil || connectionID == "" {
		return "", echo.ErrForbidden
	}
	target := githubUseTarget{purpose: "linked", connection: connectionID}
	grant, authErr := authorizeGitHubUse(ctx, user, target)
	if authErr != nil {
		return "", authErr
	}
	connection, _, _, err := c.loadConnection(ctx, connectionID)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", err
	}
	if connection.TestMode && connection.Enabled && user != nil {
		return githubConnectionTestToken, nil
	}
	principal, err := c.loadPrincipalForUser(ctx, user)
	if err != nil {
		return "", errors.New("GitHub principal not found")
	}
	if !connection.Enabled || !grant.matches(ctx, target) {
		return "", echo.ErrForbidden
	}
	token, err := c.resolveAccessTokenForPrincipal(ctx, principal.ID, connectionID)
	if err != nil {
		return "", err
	}
	current, _, version, err := c.loadConnection(ctx, connectionID)
	if err != nil || !current.Enabled || !current.CreatedAt.Equal(connection.CreatedAt) || connection.resourceVersion != version || !grant.matches(ctx, target) {
		return "", echo.ErrForbidden
	}
	return token, nil
}

func (connection githubConnection) repositoryToken(token string) string {
	if connection.TestMode && token != "" {
		log.Printf("[GITHUB_CONNECTION_TEST] Dummy repository token selected connection_id=%q host=%q", connection.ID, connection.BaseURL)
		return githubConnectionTestToken
	}
	return token
}

func (connection githubConnection) simulateAuthentication(ctx echo.Context) error {
	log.Printf("[GITHUB_CONNECTION_TEST] Simulated GitHub authentication succeeded connection_id=%q host=%q", connection.ID, connection.BaseURL)
	return ctx.JSON(http.StatusOK, map[string]bool{"test_mode": true})
}

func (c *GitHubConnectionsController) resolveAccessTokenForPrincipal(ctx context.Context, principalID, connectionID string) (string, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return "", err
	}
	for _, identity := range identities {
		if identity.PrincipalID != principalID || identity.ConnectionID != connectionID {
			continue
		}
		secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, identitySecretName(identity.ConnectionID, identity.GitHubUserID), metav1.GetOptions{})
		if err != nil {
			return "", err
		}
		return c.resolveIdentityAccessToken(ctx, identity, secret)
	}
	return "", errors.New("GitHub connection is not linked to this user")
}

func (c *GitHubConnectionsController) resolveIdentityAccessToken(ctx context.Context, identity githubIdentity, secret *corev1.Secret) (string, error) {
	token := string(secret.Data[githubAccessTokenKey])
	if token == "" {
		return "", errors.New("GitHub access token is not stored; reconnect the account")
	}
	expiresAt, err := optionalSecretTime(secret.Data, githubExpiresAtKey)
	if err != nil {
		return "", errors.New("GitHub access token expiry is invalid; reconnect the account")
	}
	if expiresAt == nil {
		return token, nil
	}
	now := time.Now().UTC()
	refreshToken := string(secret.Data[githubRefreshTokenKey])
	if expiresAt.After(now.Add(5*time.Minute)) || (refreshToken == "" && expiresAt.After(now)) {
		return token, nil
	}
	if refreshToken == "" {
		return "", errors.New("GitHub access token has expired; reconnect the account")
	}
	refreshExpiresAt, err := optionalSecretTime(secret.Data, githubRefreshExpiresAtKey)
	if err != nil || (refreshExpiresAt != nil && !refreshExpiresAt.After(now)) {
		return "", errors.New("GitHub refresh token has expired; reconnect the account")
	}

	c.identityTokenMu.Lock()
	defer c.identityTokenMu.Unlock()
	secret, err = c.loadMatchingGitHubIdentity(ctx, identity)
	if err != nil {
		return "", err
	}
	currentToken := string(secret.Data[githubAccessTokenKey])
	currentExpiresAt, parseErr := optionalSecretTime(secret.Data, githubExpiresAtKey)
	if parseErr != nil {
		return "", errors.New("GitHub access token expiry is invalid; reconnect the account")
	}
	if currentToken != "" && (currentExpiresAt == nil || currentExpiresAt.After(time.Now().UTC().Add(5*time.Minute))) {
		return currentToken, nil
	}

	connection, _, _, err := c.loadConnection(ctx, identity.ConnectionID)
	if err != nil || !connection.Enabled {
		return "", errors.New("GitHub connection is unavailable")
	}
	clientSecret, err := c.resolveClientSecret(ctx, connection)
	if err != nil {
		return "", errors.New("GitHub connection secret is unavailable")
	}
	refreshed, err := c.refreshOAuthToken(ctx, connection, clientSecret, string(secret.Data[githubRefreshTokenKey]))
	if err != nil {
		if currentToken != "" && currentExpiresAt != nil && currentExpiresAt.After(time.Now().UTC()) {
			return currentToken, nil
		}
		// Another API replica may have rotated the single-use refresh token first.
		// Re-read the versioned identity before requiring the user to reconnect.
		latest, getErr := c.loadMatchingGitHubIdentity(ctx, identity)
		if getErr == nil && latest.ResourceVersion != secret.ResourceVersion {
			latestToken := string(latest.Data[githubAccessTokenKey])
			latestExpiry, parseErr := optionalSecretTime(latest.Data, githubExpiresAtKey)
			if parseErr == nil && latestToken != "" && latestExpiry != nil && latestExpiry.After(time.Now().UTC()) {
				return latestToken, nil
			}
		}
		return "", fmt.Errorf("refresh GitHub access token: %w", err)
	}
	user, err := c.fetchGitHubUser(ctx, connection, refreshed.AccessToken)
	if err != nil || user.ID != identity.GitHubUserID {
		return "", errors.New("refreshed GitHub token identity does not match the linked account")
	}
	storeGitHubOAuthToken(secret.Data, refreshed)
	if _, err := c.client.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		if apierrors.IsConflict(err) {
			latest, getErr := c.loadMatchingGitHubIdentity(ctx, identity)
			if getErr == nil {
				latestToken := string(latest.Data[githubAccessTokenKey])
				latestExpiry, parseErr := optionalSecretTime(latest.Data, githubExpiresAtKey)
				if parseErr == nil && latestToken != "" && latestExpiry != nil && latestExpiry.After(time.Now().UTC()) {
					return latestToken, nil
				}
			}
		}
		return "", err
	}
	return refreshed.AccessToken, nil
}

func (c *GitHubConnectionsController) loadMatchingGitHubIdentity(ctx context.Context, expected githubIdentity) (*corev1.Secret, error) {
	var actual githubIdentity
	secret, err := c.loadObject(ctx, identitySecretName(expected.ConnectionID, expected.GitHubUserID), &actual)
	if err != nil {
		return nil, err
	}
	if actual.ID != expected.ID || actual.PrincipalID != expected.PrincipalID || actual.ConnectionID != expected.ConnectionID || actual.GitHubUserID != expected.GitHubUserID {
		return nil, errors.New("GitHub identity changed during token refresh")
	}
	return secret, nil
}

func optionalSecretTime(data map[string][]byte, key string) (*time.Time, error) {
	raw := strings.TrimSpace(string(data[key]))
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (c *GitHubConnectionsController) hasLinkedIdentity(ctx context.Context, principalID, connectionID string) (bool, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return false, err
	}
	for _, identity := range identities {
		if identity.PrincipalID == principalID && identity.ConnectionID == connectionID {
			return true, nil
		}
	}
	return false, nil
}

// IssueGitHubConnectionCredential returns a signed credential which binds the
// OAuth token to its connection. Callers can safely carry this credential as a
// bearer token without allowing its routing identifier to be changed.
func (c *GitHubConnectionsController) IssueGitHubConnectionCredential(ctx context.Context, connectionID, accessToken string) (string, error) {
	connection, _, _, err := c.loadConnection(ctx, connectionID)
	if err != nil || !connection.Enabled {
		return "", errors.New("GitHub connection is unavailable")
	}
	clientSecret, err := c.resolveClientSecret(ctx, connection)
	if err != nil {
		return "", errors.New("GitHub connection secret is unavailable")
	}
	return auth.SealGitHubConnectionCredential(connection.ID, accessToken, clientSecret)
}

// ResolveGitHubConnectionCredential verifies a signed connection credential
// before returning the endpoint and raw token. No GitHub request is made until
// this method succeeds.
func (c *GitHubConnectionsController) ResolveGitHubConnectionCredential(ctx context.Context, credential string) (*auth.GitHubConnectionCredential, error) {
	connectionID, err := auth.GitHubConnectionIDFromCredential(credential)
	if err != nil {
		return nil, err
	}
	connection, _, _, err := c.loadConnection(ctx, connectionID)
	if err != nil || !connection.Enabled {
		return nil, errors.New("GitHub connection is unavailable")
	}
	clientSecret, err := c.resolveClientSecret(ctx, connection)
	if err != nil {
		return nil, errors.New("GitHub connection secret is unavailable")
	}
	verifiedConnectionID, accessToken, err := auth.OpenGitHubConnectionCredential(credential, clientSecret)
	if err != nil || verifiedConnectionID != connection.ID {
		return nil, errors.New("invalid GitHub connection credential")
	}
	return &auth.GitHubConnectionCredential{ConnectionID: connection.ID, APIURL: connection.APIURL, AccessToken: accessToken}, nil
}

// ResolveApplicationUserForExternalIdentity maps a connection-scoped GitHub
// user to the stable application user and principal used for authorization.
func (c *GitHubConnectionsController) ResolveApplicationUserForExternalIdentity(ctx context.Context, connectionID string, githubUserID int64) (string, string, error) {
	principalID, found, err := c.PrincipalForExternalIdentity(ctx, connectionID, githubUserID)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", errors.New("GitHub connection identity is not linked")
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return "", "", err
	}
	for _, principal := range principals {
		if principal.ID == principalID {
			return applicationUserID(principal), principal.ID, nil
		}
	}
	return "", "", errors.New("principal for GitHub connection identity not found")
}

// PrincipalIDForUser resolves the stable principal used by linked identities.
func (c *GitHubConnectionsController) PrincipalIDForUser(ctx context.Context, user *entities.User) (string, error) {
	principal, err := c.loadPrincipalForUser(ctx, user)
	if err != nil {
		return "", err
	}
	return principal.ID, nil
}

// PrincipalForExternalIdentity resolves a GitHub identity into its linked user principal.
func (c *GitHubConnectionsController) PrincipalForExternalIdentity(ctx context.Context, connectionID string, githubUserID int64) (string, bool, error) {
	if connectionID == "" {
		identities, err := c.listIdentities(ctx)
		if err != nil {
			return "", false, err
		}
		for _, identity := range identities {
			if identity.GitHubUserID == githubUserID {
				connection, _, _, err := c.loadConnection(ctx, identity.ConnectionID)
				if err != nil || !connection.Enabled || !c.isBuiltInConnection(connection) {
					continue
				}
				return identity.PrincipalID, true, nil
			}
		}
		// Built-in GitHub OAuth principals predate connection identities. Link
		// only an already-existing github:<id> principal; team synchronization
		// must never create application users for arbitrary GitHub members.
		principal, err := c.loadPrincipal(ctx, fmt.Sprintf("github:%d", githubUserID))
		if err == nil {
			return principal.ID, true, nil
		}
		if !apierrors.IsNotFound(err) {
			return "", false, err
		}
		return "", false, nil
	}
	var identity githubIdentity
	_, err := c.loadObject(ctx, identitySecretName(connectionID, githubUserID), &identity)
	if apierrors.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return identity.PrincipalID, true, nil
}

// FetchExternalTeamMembers loads the complete member list for one exact binding
// using a credential linked to actorPrincipalID.
func (c *GitHubConnectionsController) FetchExternalTeamMembers(ctx context.Context, actorPrincipalID string, binding entities.ExternalTeamBinding, builtInToken ...string) ([]entities.ExternalTeamMember, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return nil, err
	}
	fetched := false
	merged := make(map[string]entities.ExternalTeamMember)
	merge := func(members []entities.ExternalTeamMember) {
		fetched = true
		for _, member := range members {
			if current, ok := merged[externalIdentityKey(member.ConnectionID, member.GitHubUserID)]; ok {
				current.Sources = append(current.Sources, member.Sources...)
				merged[externalIdentityKey(member.ConnectionID, member.GitHubUserID)] = current
			} else {
				merged[externalIdentityKey(member.ConnectionID, member.GitHubUserID)] = member
			}
		}
	}
	for _, identity := range identities {
		if identity.PrincipalID != actorPrincipalID {
			continue
		}
		connection, _, _, err := c.loadConnection(ctx, identity.ConnectionID)
		if err != nil || !connection.Enabled {
			continue
		}
		secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, identitySecretName(identity.ConnectionID, identity.GitHubUserID), metav1.GetOptions{})
		if err != nil {
			continue
		}
		if raw := string(secret.Data[githubExpiresAtKey]); raw != "" {
			expiresAt, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil || !expiresAt.After(time.Now().UTC()) {
				continue
			}
		}
		token := string(secret.Data[githubAccessTokenKey])
		if token == "" {
			continue
		}
		members, err := c.fetchGitHubTeamMembers(ctx, connection, token, binding)
		if err == nil {
			merge(members)
		}
	}
	if len(builtInToken) > 0 && builtInToken[0] != "" {
		if members, err := c.fetchGitHubTeamMembers(ctx, c.builtInConnection(), builtInToken[0], binding); err == nil {
			for i := range members {
				members[i].ConnectionID = ""
				for j := range members[i].Sources {
					members[i].Sources[j].ConnectionID = ""
				}
			}
			merge(members)
		}
	}
	if fetched {
		result := make([]entities.ExternalTeamMember, 0, len(merged))
		for _, member := range merged {
			result = append(result, member)
		}
		return result, nil
	}
	return nil, fmt.Errorf("no linked GitHub credential can read %s/%s", binding.Organization, binding.TeamSlug)
}

func (c *GitHubConnectionsController) fetchGitHubTeamMembers(ctx context.Context, connection githubConnection, token string, binding entities.ExternalTeamBinding) ([]entities.ExternalTeamMember, error) {
	result := make([]entities.ExternalTeamMember, 0)
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s/orgs/%s/teams/%s/members?role=all&per_page=100&page=%d", strings.TrimSuffix(connection.APIURL, "/"), url.PathEscape(binding.Organization), url.PathEscape(binding.TeamSlug), page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		var users []githubOAuthUser
		decodeErr := json.NewDecoder(resp.Body).Decode(&users)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GitHub team member lookup returned status %d", resp.StatusCode)
		}
		if decodeErr != nil {
			return nil, decodeErr
		}
		for _, user := range users {
			result = append(result, entities.ExternalTeamMember{ConnectionID: connection.ID, GitHubUserID: user.ID, Login: user.Login, Sources: []entities.ExternalTeamRef{{ConnectionID: connection.ID, Organization: strings.ToLower(binding.Organization), TeamSlug: strings.ToLower(binding.TeamSlug)}}})
		}
		if len(users) < 100 {
			return result, nil
		}
	}
}

// ResolveTeamMemberships loads and merges memberships for every GitHub identity
// linked to a principal. Connection IDs are retained as provenance, but are not
// part of the logical team identity used by ccplant.
func (c *GitHubConnectionsController) ResolveTeamMemberships(ctx context.Context, principalID string) ([]auth.GitHubTeamMembership, bool, error) {
	if c.membershipRepo == nil {
		return c.ResolveLiveTeamMemberships(ctx, principalID)
	}
	snapshots, err := c.membershipRepo.ListForPrincipal(ctx, principalID)
	if err != nil {
		return nil, false, err
	}
	result := make([]auth.GitHubTeamMembership, 0)
	seen := make(map[string]struct{})
	for _, snapshot := range snapshots {
		if snapshot == nil {
			continue
		}
		if !snapshot.Fresh(time.Now()) {
			for _, m := range snapshot.Members {
				if m.PrincipalID != principalID {
					continue
				}
				live, _, err := c.ResolveLiveTeamMemberships(ctx, principalID)
				return live, true, err
			}
			continue
		}
		for _, member := range snapshot.Members {
			if member.PrincipalID != principalID {
				continue
			}
			for _, identity := range member.Sources {
				if identity.ConnectionID == "" {
					current, found, err := c.PrincipalForExternalIdentity(ctx, "", identity.GitHubUserID)
					if err != nil || !found || current != principalID {
						continue
					}
				} else {
					connection, _, _, loadErr := c.loadConnection(ctx, identity.ConnectionID)
					if loadErr != nil || !connection.Enabled || connection.TestMode {
						continue
					}
					var linked githubIdentity
					if _, err := c.loadObject(ctx, identitySecretName(identity.ConnectionID, identity.GitHubUserID), &linked); err != nil || linked.PrincipalID != principalID || linked.ConnectionID != identity.ConnectionID || linked.GitHubUserID != identity.GitHubUserID {
						continue
					}
				}
				for _, external := range snapshot.ExternalMembers {
					if identity.ConnectionID != external.ConnectionID || identity.GitHubUserID != external.GitHubUserID {
						continue
					}
					for _, source := range external.Sources {
						if source.ConnectionID != identity.ConnectionID || source.Organization == "" || source.TeamSlug == "" {
							continue
						}
						key := strings.ToLower(source.Organization) + "\x00" + strings.ToLower(source.TeamSlug)
						if _, exists := seen[key]; exists {
							continue
						}
						seen[key] = struct{}{}
						result = append(result, auth.GitHubTeamMembership{ConnectionID: source.ConnectionID, Organization: source.Organization, TeamSlug: source.TeamSlug})
					}
				}
			}
		}
	}
	// An empty result cannot distinguish a synchronized user with no teams from
	// a principal that predates durable snapshots. Report it as unresolved so
	// authentication paths preserve the live memberships they just fetched.
	return result, len(result) > 0, nil
}

// ResolveTeamMembershipsForGitHubUser maps a built-in OAuth identity to its
// existing stable principal before reading the durable snapshot.
func (c *GitHubConnectionsController) ResolveTeamMembershipsForGitHubUser(ctx context.Context, githubUserID int64) ([]auth.GitHubTeamMembership, bool, error) {
	principal, err := c.loadPrincipal(ctx, fmt.Sprintf("github:%d", githubUserID))
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	memberships, resolved, err := c.ResolveTeamMemberships(ctx, principal.ID)
	if err != nil || !resolved {
		return memberships, resolved, err
	}
	return memberships, true, nil
}

// ResolveLiveTeamMemberships queries GitHub and is reserved for identity
// creation/link lifecycle synchronization. Normal authentication uses the
// durable snapshots in ResolveTeamMemberships.
func (c *GitHubConnectionsController) ResolveLiveTeamMemberships(ctx context.Context, principalID string) ([]auth.GitHubTeamMembership, bool, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return nil, false, err
	}
	memberships := make([]auth.GitHubTeamMembership, 0)
	seen := make(map[string]struct{})
	linked := false
	for _, identity := range identities {
		if identity.PrincipalID != principalID {
			continue
		}
		linked = true
		connection, _, _, loadErr := c.loadConnection(ctx, identity.ConnectionID)
		if loadErr != nil || !connection.Enabled {
			log.Printf("[GITHUB_MEMBERSHIP] Skipping unavailable connection %q for principal %q: %v", identity.ConnectionID, principalID, loadErr)
			continue
		}
		secret, secretErr := c.loadMatchingGitHubIdentity(ctx, identity)
		if secretErr != nil {
			log.Printf("[GITHUB_MEMBERSHIP] Skipping identity %q: %v", identity.ID, secretErr)
			continue
		}
		if raw := string(secret.Data[githubExpiresAtKey]); raw != "" {
			expiresAt, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil || !expiresAt.After(time.Now().UTC()) {
				log.Printf("[GITHUB_MEMBERSHIP] Skipping expired identity %q", identity.ID)
				continue
			}
		}
		token := string(secret.Data[githubAccessTokenKey])
		if token == "" {
			continue
		}
		teams, fetchErr := c.fetchGitHubTeams(ctx, connection, token)
		if fetchErr != nil {
			log.Printf("[GITHUB_MEMBERSHIP] Failed to load teams from connection %q: %v", identity.ConnectionID, fetchErr)
			continue
		}
		for _, team := range teams {
			key := strings.ToLower(strings.TrimSpace(team.Organization)) + "\x00" + strings.ToLower(strings.TrimSpace(team.TeamSlug))
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			team.ConnectionID = identity.ConnectionID
			memberships = append(memberships, team)
		}
	}
	return memberships, linked, nil
}

func (c *GitHubConnectionsController) FetchBuiltInTeams(ctx context.Context, token string) ([]auth.GitHubTeamMembership, error) {
	return c.fetchGitHubTeams(ctx, c.builtInConnection(), token)
}

func (c *GitHubConnectionsController) fetchGitHubTeams(ctx context.Context, connection githubConnection, token string) ([]auth.GitHubTeamMembership, error) {
	result := make([]auth.GitHubTeamMembership, 0)
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s/user/teams?per_page=100&page=%d", strings.TrimSuffix(connection.APIURL, "/"), page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		var teams []struct {
			Slug         string `json:"slug"`
			Name         string `json:"name"`
			Permission   string `json:"permission"`
			Organization struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&teams)
		utils.SafeCloseResponse(resp)
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return nil, fmt.Errorf("GitHub team endpoint returned %d", resp.StatusCode)
		}
		if decodeErr != nil {
			return nil, decodeErr
		}
		for _, team := range teams {
			result = append(result, auth.GitHubTeamMembership{Organization: team.Organization.Login, TeamSlug: team.Slug, TeamName: team.Name, Role: team.Permission})
		}
		if len(teams) < 100 {
			return result, nil
		}
	}
}

// ResolveSessionConnection returns the endpoints and repository credential for
// a selected connection. An empty token is expected when the broker owns credentials.
func (c *GitHubConnectionsController) ResolveSessionConnection(ctx context.Context, connectionID, token string) (string, string, string, error) {
	if _, err := authorizeGitHubUse(ctx, nil, githubUseTarget{purpose: "endpoints", connection: connectionID}); err != nil {
		return "", "", "", err
	}
	connection, _, _, err := c.loadConnection(ctx, connectionID)
	if err != nil {
		return "", "", "", fmt.Errorf("load GitHub connection: %w", err)
	}
	if !connection.Enabled {
		return "", "", "", fmt.Errorf("GitHub connection %q is disabled", connection.Name)
	}
	return connection.BaseURL, connection.APIURL, connection.repositoryToken(token), nil
}

// ResolveAccessTokenForOrganization returns the credential mapped to an organization.
// The boolean is false when no connection mapping exists for the organization.
func (c *GitHubConnectionsController) ResolveAccessTokenForOrganization(ctx context.Context, user *entities.User, organization string) (string, string, bool, error) {
	organization = strings.ToLower(strings.TrimSpace(organization))
	if organization == "" {
		return "", "", false, nil
	}
	connections, err := c.listConnections(ctx)
	if err != nil {
		return "", "", false, err
	}
	connection, err := selectGitHubConnection(connections, organization)
	if err != nil {
		return "", "", false, err
	}
	if connection == nil {
		return "", "", false, nil
	}
	if !connection.Enabled {
		return "", connection.ID, true, fmt.Errorf("GitHub connection %q mapped to organization %q is disabled", connection.Name, organization)
	}
	token, err := c.ResolveAccessToken(ctx, user, connection.ID)
	return token, connection.ID, true, err
}

func (c *GitHubConnectionsController) getOrCreatePrincipal(ctx context.Context, internalUserID string) (githubPrincipal, error) {
	principal, err := c.loadPrincipal(ctx, internalUserID)
	if err == nil {
		return principal, nil
	}
	if !apierrors.IsNotFound(err) {
		return githubPrincipal{}, err
	}
	principal = githubPrincipal{ID: uuid.NewString(), InternalUserID: internalUserID, CreatedAt: time.Now().UTC()}
	err = c.createObject(ctx, principalSecretName(internalUserID), githubPrincipalLabel, principal, nil)
	if apierrors.IsAlreadyExists(err) {
		return c.getOrCreatePrincipal(ctx, internalUserID)
	}
	return principal, err
}

func (c *GitHubConnectionsController) bindPrincipalToApplicationUser(ctx context.Context, internalSubject string, principal githubPrincipal, userID string) (githubPrincipal, error) {
	if userID == "" || principal.ApplicationUserID == userID {
		return principal, nil
	}
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, principalSecretName(internalSubject), metav1.GetOptions{})
	if err != nil {
		return githubPrincipal{}, err
	}
	principal.ApplicationUserID = userID
	if err := c.updatePrincipal(ctx, secret, principal); err != nil {
		return githubPrincipal{}, err
	}
	return principal, nil
}

func (c *GitHubConnectionsController) updatePrincipal(ctx context.Context, secret *corev1.Secret, principal githubPrincipal) error {
	record, err := json.Marshal(principal)
	if err != nil {
		return err
	}
	secret.Data["record.json"] = record
	_, err = c.client.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{})
	return err
}

func (c *GitHubConnectionsController) getOrCreatePrincipalForUser(ctx context.Context, user *entities.User) (githubPrincipal, error) {
	principal, err := c.loadPrincipalForUser(ctx, user)
	if apierrors.IsNotFound(err) {
		principal, err = c.getOrCreatePrincipal(ctx, principalSubject(user))
	}
	if err != nil {
		return githubPrincipal{}, err
	}
	return c.bindPrincipalToApplicationUser(ctx, principal.InternalUserID, principal, string(user.ID()))
}

func applicationUserID(principal githubPrincipal) string {
	if principal.ApplicationUserID != "" {
		return principal.ApplicationUserID
	}
	if strings.HasPrefix(principal.InternalUserID, "internal:") {
		return strings.TrimPrefix(principal.InternalUserID, "internal:")
	}
	return principal.ID
}

func (c *GitHubConnectionsController) listPrincipals(ctx context.Context) ([]githubPrincipal, error) {
	secrets, err := c.client.CoreV1().Secrets(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: githubPrincipalLabel + "=true"})
	if err != nil {
		return nil, err
	}
	principals := make([]githubPrincipal, 0, len(secrets.Items))
	for i := range secrets.Items {
		var principal githubPrincipal
		if json.Unmarshal(secrets.Items[i].Data["record.json"], &principal) == nil && principal.ID != "" && principal.InternalUserID != "" && secrets.Items[i].Name == principalSecretName(principal.InternalUserID) {
			principals = append(principals, principal)
		}
	}
	return principals, nil
}

func (c *GitHubConnectionsController) loadPrincipalForUser(ctx context.Context, user *entities.User) (githubPrincipal, error) {
	internalSubject := principalSubject(user)
	principal, err := c.loadPrincipal(ctx, internalSubject)
	if err == nil {
		// Principals created before application_user_id was introduced are
		// repaired the next time the user authenticates with their original
		// login method. This restores access without requiring an unlink/relink.
		return c.bindPrincipalToApplicationUser(ctx, internalSubject, principal, string(user.ID()))
	}
	if !apierrors.IsNotFound(err) {
		return githubPrincipal{}, err
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return githubPrincipal{}, err
	}
	for _, candidate := range principals {
		if candidate.ID == string(user.ID()) || candidate.ApplicationUserID == string(user.ID()) {
			return candidate, nil
		}
	}
	return githubPrincipal{}, apierrors.NewNotFound(corev1.Resource("secrets"), principalSecretName(principalSubject(user)))
}

func (c *GitHubConnectionsController) resolveLoginPrincipal(ctx context.Context, connection githubConnection, user githubOAuthUser, token string, expiresAt *time.Time) (githubPrincipal, error) {
	principal, _, err := c.resolveLoginPrincipalWithCreated(ctx, connection, user, token, expiresAt)
	return principal, err
}

func (c *GitHubConnectionsController) resolveLoginPrincipalWithCreated(ctx context.Context, connection githubConnection, user githubOAuthUser, token string, expiresAt *time.Time) (githubPrincipal, bool, error) {
	return c.resolveLoginPrincipalWithOAuthToken(ctx, connection, user, githubOAuthToken{AccessToken: token, ExpiresAt: expiresAt})
}

func (c *GitHubConnectionsController) resolveLoginPrincipalWithOAuthToken(ctx context.Context, connection githubConnection, user githubOAuthUser, token githubOAuthToken) (githubPrincipal, bool, error) {
	var identity githubIdentity
	_, err := c.loadObject(ctx, identitySecretName(connection.ID, user.ID), &identity)
	if apierrors.IsNotFound(err) {
		if c.isBuiltInConnection(connection) {
			principal, principalErr := c.loadPrincipal(ctx, fmt.Sprintf("github:%d", user.ID))
			if principalErr == nil {
				identity = githubIdentity{ID: uuid.NewString(), PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: user.ID, Login: user.Login, AvatarURL: user.AvatarURL, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
				_, linkErr := c.linkIdentityOAuthToken(ctx, identity, token)
				return principal, linkErr == nil, linkErr
			}
			if !apierrors.IsNotFound(principalErr) {
				return githubPrincipal{}, false, principalErr
			}
		}
		if !connection.AllowUserCreation {
			return githubPrincipal{}, false, errors.New("user creation is disabled for this GitHub connection")
		}
		principal, createErr := c.getOrCreatePrincipal(ctx, fmt.Sprintf("github-connection:%s:%d", connection.ID, user.ID))
		if createErr != nil {
			return githubPrincipal{}, false, createErr
		}
		identity = githubIdentity{ID: uuid.NewString(), PrincipalID: principal.ID, ConnectionID: connection.ID, GitHubUserID: user.ID, Login: user.Login, AvatarURL: user.AvatarURL, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		_, linkErr := c.linkIdentityOAuthToken(ctx, identity, token)
		return principal, linkErr == nil, linkErr
	}
	if err != nil {
		return githubPrincipal{}, false, err
	}
	if _, err := c.linkIdentityOAuthToken(ctx, identity, token); err != nil {
		return githubPrincipal{}, false, err
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return githubPrincipal{}, false, err
	}
	for _, principal := range principals {
		if principal.ID != identity.PrincipalID {
			continue
		}
		return principal, false, nil
	}
	return githubPrincipal{}, false, errors.New("principal for GitHub identity not found")
}

func (c *GitHubConnectionsController) loadPrincipal(ctx context.Context, internalUserID string) (githubPrincipal, error) {
	var principal githubPrincipal
	_, err := c.loadObject(ctx, principalSecretName(internalUserID), &principal)
	if err == nil && (internalUserID == "" || principal.ID == "" || principal.InternalUserID != internalUserID) {
		return githubPrincipal{}, echo.ErrForbidden
	}
	return principal, err
}

func (c *GitHubConnectionsController) listConnections(ctx context.Context) ([]githubConnection, error) {
	secrets, err := c.client.CoreV1().Secrets(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: githubConnectionLabel + "=true"})
	if err != nil {
		return nil, err
	}
	connections := make([]githubConnection, 0, len(secrets.Items))
	for i := range secrets.Items {
		var connection githubConnection
		if err := json.Unmarshal(secrets.Items[i].Data["record.json"], &connection); err == nil {
			if connection.ID == "" || connectionSecretName(connection.ID) != secrets.Items[i].Name {
				continue
			}
			connection.resourceVersion = secrets.Items[i].ResourceVersion
			normalizeConnectionDefaults(&connection)
			connections = append(connections, connection)
		}
	}
	sort.Slice(connections, func(i, j int) bool { return connections[i].Name < connections[j].Name })
	return connections, nil
}

func (c *GitHubConnectionsController) listIdentities(ctx context.Context) ([]githubIdentity, error) {
	secrets, err := c.client.CoreV1().Secrets(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: githubIdentityLabel + "=true"})
	if err != nil {
		return nil, err
	}
	identities := make([]githubIdentity, 0, len(secrets.Items))
	for i := range secrets.Items {
		var identity githubIdentity
		if err := json.Unmarshal(secrets.Items[i].Data["record.json"], &identity); err == nil {
			if identity.ID == "" || identity.PrincipalID == "" || identity.GitHubUserID <= 0 || identitySecretName(identity.ConnectionID, identity.GitHubUserID) != secrets.Items[i].Name {
				continue
			}
			identities = append(identities, identity)
		}
	}
	return identities, nil
}

func (c *GitHubConnectionsController) identityCount(ctx context.Context, connectionID string) (int, error) {
	identities, err := c.listIdentities(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, identity := range identities {
		if identity.ConnectionID == connectionID {
			count++
		}
	}
	return count, nil
}

func (c *GitHubConnectionsController) writeConnection(ctx context.Context, op entities.Permission, connection githubConnection, clientSecret, resourceVersion string) error {
	target := connection.ID
	switch op {
	case entities.PermissionGitHubCreate:
		if resourceVersion != "" {
			return echo.ErrForbidden
		}
		target = ""
	case entities.PermissionGitHubUpdate, entities.PermissionGitHubSecretSet, entities.PermissionGitHubSecretDelete:
		if resourceVersion == "" {
			return echo.ErrForbidden
		}
	default:
		return echo.ErrForbidden
	}
	if connection.ID == "" || !auth.GitHubOperation(ctx, op, target) {
		return echo.ErrForbidden
	}
	record, err := json.Marshal(connection)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: connectionSecretName(connection.ID), Namespace: c.namespace, ResourceVersion: resourceVersion, Labels: map[string]string{githubConnectionLabel: "true"}}, Data: map[string][]byte{"record.json": record}}
	if resourceVersion != "" {
		if existing, getErr := c.client.CoreV1().Secrets(c.namespace).Get(ctx, connectionSecretName(connection.ID), metav1.GetOptions{}); getErr == nil {
			if privateKey := existing.Data[githubAppPrivateKeyKey]; len(privateKey) > 0 {
				secret.Data[githubAppPrivateKeyKey] = append([]byte(nil), privateKey...)
			}
		}
	}
	if connection.SecretSource == "encrypted" && clientSecret != "" {
		secret.Data["client_secret"] = []byte(clientSecret)
	}
	if resourceVersion == "" {
		_, err = c.client.CoreV1().Secrets(c.namespace).Create(ctx, secret, metav1.CreateOptions{})
	} else {
		_, err = c.client.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{})
	}
	return err
}

func (c *GitHubConnectionsController) loadConnection(ctx context.Context, id string) (githubConnection, string, string, error) {
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, connectionSecretName(id), metav1.GetOptions{})
	if err != nil {
		return githubConnection{}, "", "", err
	}
	var connection githubConnection
	if err := json.Unmarshal(secret.Data["record.json"], &connection); err != nil {
		return githubConnection{}, "", "", err
	}
	if connection.ID != id || id == "" || secret.Name != connectionSecretName(id) || secret.Labels[githubConnectionLabel] != "true" {
		return githubConnection{}, "", "", echo.ErrForbidden
	}
	connection.resourceVersion = secret.ResourceVersion
	normalizeConnectionDefaults(&connection)
	return connection, string(secret.Data["client_secret"]), secret.ResourceVersion, nil
}

func normalizeConnectionDefaults(connection *githubConnection) {
	if connection.AuthType == "" {
		connection.AuthType = githubAuthTypeOAuthApp
	}
	connection.OAuthScope = oauthScopeForAuthType(connection.AuthType, connection.OAuthScope)
	if connection.ShowOnLogin == nil {
		show := true
		connection.ShowOnLogin = &show
	}
	connection.Organizations = normalizeOrganizations(connection.Organizations)
}

func normalizeGitHubAuthType(authType string) (string, error) {
	switch strings.TrimSpace(authType) {
	case "", githubAuthTypeOAuthApp:
		return githubAuthTypeOAuthApp, nil
	case githubAuthTypeGitHubAppUser:
		return githubAuthTypeGitHubAppUser, nil
	default:
		return "", errors.New("auth_type must be oauth_app or github_app_user")
	}
}

func oauthScopeForAuthType(authType, scope string) string {
	if authType == githubAuthTypeGitHubAppUser {
		return "offline_access"
	}
	return normalizeOAuthScope(scope)
}

func normalizeOrganizations(organizations []string) []string {
	seen := make(map[string]struct{}, len(organizations))
	result := make([]string, 0, len(organizations))
	for _, organization := range organizations {
		organization = strings.ToLower(strings.TrimSpace(organization))
		if organization == "" {
			continue
		}
		if _, ok := seen[organization]; ok {
			continue
		}
		seen[organization] = struct{}{}
		result = append(result, organization)
	}
	sort.Strings(result)
	return result
}

func containsOrganization(organizations []string, target string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	for _, organization := range organizations {
		if strings.EqualFold(organization, target) {
			return true
		}
	}
	return false
}

const githubOrganizationCatchAll = "*"

func matchesOrganization(organizations []string, target string) bool {
	return strings.TrimSpace(target) != "" &&
		(containsOrganization(organizations, target) || containsOrganization(organizations, githubOrganizationCatchAll))
}

// Select the most specific assignment before checking whether it is usable.
func selectGitHubConnection(connections []githubConnection, organization string) (*githubConnection, error) {
	if strings.TrimSpace(organization) == "" {
		return nil, nil
	}
	for _, assignment := range []string{organization, githubOrganizationCatchAll} {
		var selected *githubConnection
		for i := range connections {
			if !containsOrganization(connections[i].Organizations, assignment) {
				continue
			}
			if selected != nil {
				return nil, errors.New("multiple GitHub connections match the repository organization")
			}
			selected = &connections[i]
		}
		if selected != nil {
			return selected, nil
		}
	}
	return nil, nil
}

func (c *GitHubConnectionsController) validateOrganizationAssignments(ctx context.Context, connectionID string, organizations []string) error {
	connections, err := c.listConnections(ctx)
	if err != nil {
		return err
	}
	for _, connection := range connections {
		if connection.ID == connectionID {
			continue
		}
		for _, organization := range organizations {
			if containsOrganization(connection.Organizations, organization) {
				return fmt.Errorf("organization %q is already assigned to connection %q", organization, connection.Name)
			}
		}
	}
	return nil
}

func showConnectionOnLogin(connection githubConnection) bool {
	return connection.ShowOnLogin == nil || *connection.ShowOnLogin
}

func (c *GitHubConnectionsController) createObject(ctx context.Context, name, label string, value any, labels map[string]string) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if labels == nil {
		labels = map[string]string{}
	}
	labels[label] = "true"
	_, err = c.client.CoreV1().Secrets(c.namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: c.namespace, Labels: labels}, Data: map[string][]byte{"record.json": data}}, metav1.CreateOptions{})
	return err
}

func (c *GitHubConnectionsController) loadObject(ctx context.Context, name string, target any) (*corev1.Secret, error) {
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(secret.Data["record.json"], target); err != nil {
		return nil, err
	}
	return secret, nil
}

func (c *GitHubConnectionsController) resolveClientSecret(ctx context.Context, connection githubConnection) (string, error) {
	if connection.SecretSource == "environment" {
		if !githubSecretEnvPattern.MatchString(connection.SecretEnvironment) {
			return "", errors.New("invalid client secret environment variable")
		}
		value, ok := os.LookupEnv(connection.SecretEnvironment)
		if !ok || value == "" {
			return "", errors.New("client secret environment variable is not configured")
		}
		return value, nil
	}
	_, secret, _, err := c.loadConnection(ctx, connection.ID)
	if err != nil || secret == "" {
		return "", errors.New("encrypted client secret is not configured")
	}
	return secret, nil
}

func (c *GitHubConnectionsController) secretConfigured(ctx context.Context, connection githubConnection) bool {
	_, err := c.resolveClientSecret(ctx, connection)
	return err == nil
}

func (c *GitHubConnectionsController) connectionResponse(ctx context.Context, connection githubConnection, configured bool) githubConnectionResponse {
	callbackURL := c.callbackURL
	if callbackURL == "" {
		callbackURL = "/auth/github-connections/callback"
	}
	count, _ := c.identityCount(ctx, connection.ID)
	return githubConnectionResponse{githubConnection: connection, SecretConfigured: configured, GitHubAppPrivateKeyConfigured: c.githubAppPrivateKeyConfigured(ctx, connection.ID), CallbackURL: callbackURL, LinkedIdentities: count}
}

func validateGitHubApp(app *githubAppConfiguration) error {
	if app != nil && app.AppID <= 0 {
		return errors.New("github_app.app_id must be a positive integer")
	}
	return nil
}

func validateGitHubAppPrivateKey(value []byte) error {
	block, _ := pem.Decode(value)
	if block == nil {
		return errors.New("github_app private key must be PEM encoded")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		switch key.(type) {
		case *rsa.PrivateKey:
			return nil
		}
	}
	if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return nil
	}
	return errors.New("github_app private key must contain an RSA private key")
}

func (c *GitHubConnectionsController) githubAppPrivateKeyConfigured(ctx context.Context, connectionID string) bool {
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, connectionSecretName(connectionID), metav1.GetOptions{})
	return err == nil && len(secret.Data[githubAppPrivateKeyKey]) > 0
}

func (c *GitHubConnectionsController) writeGitHubAppPrivateKey(ctx context.Context, op entities.Permission, connection githubConnection, value []byte, resourceVersion string) error {
	expected := entities.PermissionGitHubAppKeySet
	if len(value) == 0 {
		expected = entities.PermissionGitHubAppKeyDelete
	}
	if op != expected || !auth.GitHubOperation(ctx, expected, connection.ID) {
		return echo.ErrForbidden
	}
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, connectionSecretName(connection.ID), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if secret.ResourceVersion != resourceVersion {
		return errors.New("GitHub connection changed during private key update")
	}
	if len(value) == 0 {
		delete(secret.Data, githubAppPrivateKeyKey)
	} else {
		secret.Data[githubAppPrivateKeyKey] = append([]byte(nil), value...)
	}
	_, err = c.client.CoreV1().Secrets(c.namespace).Update(ctx, secret, metav1.UpdateOptions{})
	return err
}

func (c *GitHubConnectionsController) loadGitHubAppPrivateKey(ctx context.Context, connectionID string) ([]byte, error) {
	secret, err := c.client.CoreV1().Secrets(c.namespace).Get(ctx, connectionSecretName(connectionID), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	value := secret.Data[githubAppPrivateKeyKey]
	if len(value) == 0 {
		return nil, errors.New("GitHub App private key is not configured")
	}
	return append([]byte(nil), value...), nil
}

func (c *GitHubConnectionsController) invalidateGitHubAppTokens(connectionID string) {
	c.brokerMu.Lock()
	defer c.brokerMu.Unlock()
	for key := range c.tokenCache {
		if strings.HasPrefix(key, connectionID+"\x00") {
			delete(c.tokenCache, key)
		}
	}
}

func (c *GitHubConnectionsController) mintGitHubAppToken(ctx context.Context, connection githubConnection, repository string) (string, time.Time, error) {
	repository = strings.TrimSpace(strings.TrimSuffix(repository, ".git"))
	parts := strings.Split(repository, "/")
	if len(parts) != 2 || !githubRepositoryPart.MatchString(parts[0]) || !githubRepositoryPart.MatchString(parts[1]) || parts[0] == "." || parts[1] == "." || parts[0] == ".." || parts[1] == ".." {
		return "", time.Time{}, errors.New("repository must use owner/name format")
	}
	if connection.GitHubApp == nil || connection.GitHubApp.AppID <= 0 {
		return "", time.Time{}, errors.New("GitHub App is not configured for the selected connection")
	}
	cacheKey := connection.ID + "\x00" + strings.ToLower(repository)
	c.brokerMu.Lock()
	if cached, ok := c.tokenCache[cacheKey]; ok && time.Until(cached.ExpiresAt) > 5*time.Minute {
		c.brokerMu.Unlock()
		return cached.Token, cached.ExpiresAt, nil
	}
	c.brokerMu.Unlock()

	privateKey, err := c.loadGitHubAppPrivateKey(ctx, connection.ID)
	if err != nil {
		return "", time.Time{}, err
	}
	transport, err := ghinstallation.NewAppsTransport(http.DefaultTransport, connection.GitHubApp.AppID, privateKey)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create GitHub App transport: %w", err)
	}
	transport.BaseURL = connection.APIURL
	client := github.NewClient(&http.Client{Transport: transport})
	if connection.APIURL != "https://api.github.com" {
		apiURL := strings.TrimSuffix(connection.APIURL, "/") + "/"
		client, err = client.WithEnterpriseURLs(apiURL, apiURL)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("configure GitHub API URL: %w", err)
		}
	}
	installation, _, err := client.Apps.FindRepositoryInstallation(ctx, parts[0], parts[1])
	if err != nil {
		return "", time.Time{}, fmt.Errorf("find GitHub App installation for %s: %w", repository, err)
	}
	result, _, err := client.Apps.CreateInstallationToken(ctx, installation.GetID(), &github.InstallationTokenOptions{Repositories: []string{parts[1]}})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create GitHub App installation token for %s: %w", repository, err)
	}
	if result.GetToken() == "" || result.ExpiresAt == nil {
		return "", time.Time{}, errors.New("GitHub returned an incomplete installation token")
	}
	expiresAt := result.ExpiresAt.Time
	c.brokerMu.Lock()
	c.tokenCache[cacheKey] = githubCachedToken{Token: result.GetToken(), ExpiresAt: expiresAt}
	c.brokerMu.Unlock()
	return result.GetToken(), expiresAt, nil
}

// IssueBrokerLeaseForOrganization selects the existing organization-mapped
// connection and grants one session renewable access to that repository token.
func (c *GitHubConnectionsController) IssueBrokerLeaseForOrganization(ctx context.Context, sessionID, organization, repository string) (string, string, bool, error) {
	return c.IssueBrokerLeaseForRepositories(ctx, sessionID, "", organization, repository, nil, nil)
}

// IssueBrokerLeaseForRepositories grants one session renewable access to the
// working repository and explicitly configured additional repositories.
func (c *GitHubConnectionsController) IssueBrokerLeaseForRepositories(ctx context.Context, sessionID, requestedConnectionID, organization, repository string, additional []string, user *entities.User) (string, string, bool, error) {
	if sessionID == "" {
		return "", "", true, echo.ErrForbidden
	}
	patterns, err := normalizeRepositoryPatterns(additional)
	if err != nil {
		return "", "", true, err
	}
	if strings.TrimSpace(repository) == "" {
		if len(patterns) == 0 {
			return "", "", false, nil
		}
		grant, authErr := authorizeGitHubUse(ctx, user, brokerTarget(githubBrokerLease{ConnectionID: requestedConnectionID, SessionID: sessionID, Repositories: prefixedRepositoryPatterns(patterns)}))
		if authErr != nil {
			return "", "", true, authErr
		}
		var connectionVersion string
		testMode := false
		var connectionCreatedAt *time.Time
		if requestedConnectionID != "" {
			connection, _, _, loadErr := c.loadConnection(ctx, requestedConnectionID)
			if loadErr != nil || !connection.Enabled {
				return "", requestedConnectionID, false, nil
			}
			testMode = connection.TestMode
			connectionCreatedAt = &connection.CreatedAt
			connectionVersion = connection.resourceVersion
			if !testMode && (connection.GitHubApp == nil || connection.GitHubApp.AppID <= 0 || !c.githubAppPrivateKeyConfigured(ctx, connection.ID)) {
				return "", requestedConnectionID, false, nil
			}
		}
		leaseToken := uuid.NewString() + uuid.NewString()
		lease := githubBrokerLease{ConnectionVersion: connectionVersion, SessionID: sessionID, ConnectionID: requestedConnectionID, ConnectionCreatedAt: connectionCreatedAt, Repositories: prefixedRepositoryPatterns(patterns), ExpiresAt: time.Now().UTC().Add(24 * time.Hour), TokenHash: brokerLeaseTokenHash(leaseToken), TestMode: testMode}
		if err := c.createBrokerLease(ctx, grant, leaseToken, lease); err != nil {
			return "", "", true, fmt.Errorf("store GitHub broker lease: %w", err)
		}
		return leaseToken, requestedConnectionID, true, nil
	}
	var selected *githubConnection
	if requestedConnectionID != "" {
		connection, _, _, loadErr := c.loadConnection(ctx, requestedConnectionID)
		if loadErr != nil || !connection.Enabled {
			return "", requestedConnectionID, false, nil
		}
		selected = &connection
	} else {
		connections, listErr := c.listConnections(ctx)
		if listErr != nil {
			return "", "", false, listErr
		}
		selected, err = selectGitHubConnection(connections, organization)
		if err != nil {
			return "", "", false, err
		}
	}
	if selected == nil || !selected.Enabled {
		return "", "", false, nil
	}
	_, authErr := authorizeGitHubUse(ctx, user, githubUseTarget{purpose: "broker", connection: selected.ID, session: sessionID, repository: repository})
	if authErr != nil {
		return "", "", true, authErr
	}
	if !strings.EqualFold(repositoryOwner(repository), organization) {
		return "", "", true, echo.ErrForbidden
	}
	principalID := ""
	if user != nil && !selected.TestMode {
		principal, principalErr := c.loadPrincipalForUser(ctx, user)
		if principalErr == nil {
			linked, linkedErr := c.hasLinkedIdentity(ctx, principal.ID, selected.ID)
			if linkedErr != nil {
				return "", selected.ID, true, linkedErr
			}
			if linked {
				if _, tokenErr := c.resolveAccessTokenForPrincipal(ctx, principal.ID, selected.ID); tokenErr != nil {
					return "", selected.ID, true, tokenErr
				}
				principalID = principal.ID
			}
		} else if requestedConnectionID != "" {
			return "", selected.ID, true, errors.New("GitHub principal not found")
		}
	}
	if !selected.TestMode && principalID == "" && (selected.GitHubApp == nil || selected.GitHubApp.AppID <= 0 || !c.githubAppPrivateKeyConfigured(ctx, selected.ID)) {
		return "", selected.ID, false, nil
	}
	primaryRepositories, err := normalizeRepositoryList([]string{repository})
	if err != nil {
		return "", "", true, err
	}
	primaryRepository := primaryRepositories[0]
	if !matchesOrganization(selected.Organizations, repositoryOwner(primaryRepository)) {
		return "", "", true, fmt.Errorf("repository %s does not use the selected GitHub connection", primaryRepository)
	}
	if principalID == "" && !selected.TestMode {
		if _, _, err := c.mintGitHubAppToken(ctx, *selected, primaryRepository); err != nil {
			return "", "", true, err
		}
	}
	repositories := append([]string{primaryRepository}, prefixedRepositoryPatterns(patterns)...)
	leaseToken := uuid.NewString() + uuid.NewString()
	lease := githubBrokerLease{ConnectionVersion: selected.resourceVersion, SessionID: sessionID, ConnectionID: selected.ID, ConnectionCreatedAt: &selected.CreatedAt, PrincipalID: principalID, Repository: repository, Repositories: repositories, ExpiresAt: time.Now().UTC().Add(24 * time.Hour), TokenHash: brokerLeaseTokenHash(leaseToken), TestMode: selected.TestMode}
	grant, authErr := authorizeGitHubUse(ctx, user, brokerTarget(lease))
	if authErr != nil {
		return "", "", true, authErr
	}
	if err := c.createBrokerLease(ctx, grant, leaseToken, lease); err != nil {
		return "", "", true, fmt.Errorf("store GitHub broker lease: %w", err)
	}
	return leaseToken, selected.ID, true, nil
}

// Only retry the lease read, never a credential refresh or a token grant.
// Storage errors may include the lease key. Log categories, not raw errors.
func (c *GitHubConnectionsController) readBrokerLease(ctx context.Context, name string) (*corev1.Secret, githubBrokerLease, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case c.brokerLeaseReads <- struct{}{}:
	case <-ctx.Done():
		return nil, githubBrokerLease{}, ctx.Err()
	}

	// The remote libSQL driver can remain inside a native query after the
	// context expires. Keep its slot until it returns, even if the caller
	// has already received a response.
	type result struct {
		secret *corev1.Secret
		lease  githubBrokerLease
		err    error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-c.brokerLeaseReads }()
		secret, lease, err := c.readBrokerLeaseWithRetry(ctx, name)
		done <- result{secret: secret, lease: lease, err: err}
	}()
	select {
	case read := <-done:
		if ctx.Err() == nil {
			return read.secret, read.lease, read.err
		}
	case <-ctx.Done():
	}
	return nil, githubBrokerLease{}, ctx.Err()
}

func (c *GitHubConnectionsController) readBrokerLeaseWithRetry(ctx context.Context, name string) (*corev1.Secret, githubBrokerLease, error) {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, githubBrokerLease{}, err
		}
		var lease githubBrokerLease
		secret, err := c.loadObject(ctx, name, &lease)
		if err == nil || apierrors.IsNotFound(err) {
			return secret, lease, err
		}
		var netErr net.Error
		transient := errors.Is(err, kvstore.ErrTransientRead) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsServiceUnavailable(err) ||
			errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
			(errors.As(err, &netErr) && netErr.Timeout())
		retry := transient && attempt == 1 && ctx.Err() == nil
		log.Printf("[GITHUB_BROKER] lease read failed: type=%T attempt=%d retry=%t", err, attempt, retry)
		if !retry {
			return nil, githubBrokerLease{}, err
		}
		select {
		case <-ctx.Done():
			return nil, githubBrokerLease{}, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// BrokerCredentials returns a current token for the repository fixed in the
// session lease. This route performs its own bearer authentication.
func (c *GitHubConnectionsController) BrokerCredentials(ctx echo.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	ctx.Response().Header().Set("Pragma", "no-cache")
	authorization := ctx.Request().Header.Get("Authorization")
	if !strings.HasPrefix(authorization, "Bearer ") {
		return echo.NewHTTPError(http.StatusUnauthorized, "broker credential is required")
	}
	token := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	if token == "" {
		return echo.NewHTTPError(http.StatusUnauthorized, "broker credential is required")
	}
	requestContext := ctx.Request().Context()
	leaseName := brokerLeaseSecretName(token)
	leaseSecret, lease, err := c.readBrokerLease(requestContext, leaseName)
	if err != nil && !apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "broker credential store unavailable")
	}
	if err != nil || !lease.validFor(token, ctx.Param("sessionId")) {
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid or expired broker credential")
	}
	repository := strings.TrimSpace(ctx.QueryParam("repository"))
	if repository == "" {
		repository = lease.Repository
	}
	normalized, normalizeErr := normalizeRepositoryList([]string{repository})
	if normalizeErr != nil || len(normalized) != 1 || !repositoryAllowedByLease(normalized[0], lease) {
		return echo.NewHTTPError(http.StatusForbidden, "repository is not allowed by this broker credential")
	}
	connection, err := c.connectionForBrokerRepository(requestContext, lease.ConnectionID, normalized[0])
	if err != nil {
		return err
	}
	if !matchesOrganization(connection.Organizations, repositoryOwner(normalized[0])) {
		return echo.NewHTTPError(http.StatusForbidden, "repository does not use the broker credential's GitHub connection")
	}
	if !lease.accepts(connection) {
		return echo.NewHTTPError(http.StatusUnauthorized, "broker connection was replaced")
	}
	grant := githubBrokerCredentialGrant{request: ctx.Request(), lease: lease, connection: connection, repository: normalized[0]}
	if time.Until(lease.ExpiresAt) < 12*time.Hour {
		lease.ExpiresAt = time.Now().UTC().Add(24 * time.Hour)
		record, marshalErr := json.Marshal(lease)
		if marshalErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to refresh broker lease").SetInternal(marshalErr)
		}
		leaseSecret.Data["record.json"] = record
		if _, updateErr := c.client.CoreV1().Secrets(c.namespace).Update(ctx.Request().Context(), leaseSecret, metav1.UpdateOptions{}); apierrors.IsConflict(updateErr) || apierrors.IsNotFound(updateErr) {
			if err := c.validateBrokerCredentialGrant(ctx.Request(), grant, leaseName, token); err != nil {
				return err
			}
		} else if updateErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to refresh broker lease").SetInternal(updateErr)
		}
	}
	if connection.TestMode {
		if err := c.validateBrokerCredentialGrant(ctx.Request(), grant, leaseName, token); err != nil {
			return err
		}
		token := connection.repositoryToken(githubConnectionTestToken)
		return ctx.JSON(http.StatusOK, map[string]any{"username": "x-access-token", "token": token})
	}
	if lease.TestMode {
		return echo.NewHTTPError(http.StatusForbidden, "GitHub connection test mode is no longer enabled")
	}
	if lease.PrincipalID != "" {
		personalToken, tokenErr := c.resolveAccessTokenForPrincipal(requestContext, grant.lease.PrincipalID, grant.connection.ID)
		if tokenErr != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to refresh GitHub token").SetInternal(tokenErr)
		}
		if err := c.validateBrokerCredentialGrant(ctx.Request(), grant, leaseName, token); err != nil {
			return err
		}
		return ctx.JSON(http.StatusOK, map[string]any{"username": "x-access-token", "token": personalToken})
	}
	installationToken, expiresAt, err := c.mintGitHubAppToken(requestContext, grant.connection, grant.repository)
	if err != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to refresh GitHub token").SetInternal(err)
	}
	if err := c.validateBrokerCredentialGrant(ctx.Request(), grant, leaseName, token); err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, map[string]any{"username": "x-access-token", "token": installationToken, "expires_at": expiresAt})
}

func (lease githubBrokerLease) validFor(token, sessionID string) bool {
	return lease.TokenHash == brokerLeaseTokenHash(token) && lease.ExpiresAt.After(time.Now().UTC()) && lease.SessionID == sessionID
}

type githubBrokerCredentialGrant struct {
	request    *http.Request
	lease      githubBrokerLease
	connection githubConnection
	repository string
}

// Recheck the selected connection and lease after any external token request.
func (c *GitHubConnectionsController) validateBrokerCredentialGrant(request *http.Request, grant githubBrokerCredentialGrant, leaseName, token string) error {
	if request == nil || request != grant.request || request.Context().Err() != nil || leaseName != brokerLeaseSecretName(token) {
		return echo.ErrForbidden
	}
	ctx := request.Context()
	_, lease, err := c.readBrokerLease(ctx, leaseName)
	if err != nil && !apierrors.IsNotFound(err) {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "broker credential store unavailable")
	}
	if err != nil || !lease.validFor(token, grant.lease.SessionID) || lease.ConnectionID != grant.lease.ConnectionID ||
		lease.PrincipalID != grant.lease.PrincipalID || lease.TestMode != grant.lease.TestMode || !repositoryAllowedByLease(grant.repository, lease) {
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid or expired broker credential")
	}
	connection, err := c.connectionForBrokerRepository(ctx, lease.ConnectionID, grant.repository)
	if err != nil {
		return err
	}
	if !lease.accepts(connection) || connection.ID != grant.connection.ID || !connection.CreatedAt.Equal(grant.connection.CreatedAt) ||
		connection.resourceVersion != grant.connection.resourceVersion ||
		!matchesOrganization(connection.Organizations, repositoryOwner(grant.repository)) {
		return echo.NewHTTPError(http.StatusForbidden, "broker connection changed during credential issuance")
	}
	if lease.PrincipalID != "" {
		linked, err := c.hasLinkedIdentity(ctx, lease.PrincipalID, connection.ID)
		if err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "GitHub identity store unavailable")
		}
		if !linked {
			return echo.NewHTTPError(http.StatusForbidden, "GitHub identity is no longer linked")
		}
	}
	return nil
}

func (c *GitHubConnectionsController) connectionForBrokerRepository(ctx context.Context, connectionID, repository string) (githubConnection, error) {
	if connectionID != "" {
		connection, _, _, err := c.loadConnection(ctx, connectionID)
		if err != nil || !connection.Enabled {
			return githubConnection{}, echo.NewHTTPError(http.StatusServiceUnavailable, "GitHub connection is unavailable")
		}
		return connection, nil
	}
	connections, err := c.listConnections(ctx)
	if err != nil {
		return githubConnection{}, echo.NewHTTPError(http.StatusServiceUnavailable, "GitHub connections are unavailable").SetInternal(err)
	}
	selected, err := selectGitHubConnection(connections, repositoryOwner(repository))
	if err != nil {
		return githubConnection{}, echo.NewHTTPError(http.StatusServiceUnavailable, err.Error())
	}
	if selected == nil || !selected.Enabled || selected.GitHubApp == nil || selected.GitHubApp.AppID <= 0 || !c.githubAppPrivateKeyConfigured(ctx, selected.ID) {
		return githubConnection{}, echo.NewHTTPError(http.StatusServiceUnavailable, "GitHub connection is unavailable")
	}
	return *selected, nil
}

func repositoryAllowedByLease(repository string, lease githubBrokerLease) bool {
	allowed := lease.Repositories
	if len(allowed) == 0 {
		allowed = []string{lease.Repository}
	}
	for _, candidate := range allowed {
		if isRepositoryRegex(candidate) {
			pattern := strings.TrimPrefix(candidate, repositoryRegexPrefix)
			compiled, err := regexp.Compile("(?i:^(?:" + pattern + ")$)")
			if err == nil && compiled.MatchString(repository) {
				return true
			}
			continue
		}
		if strings.EqualFold(candidate, repository) {
			return true
		}
	}
	return false
}

var githubRepositoryPart = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func normalizeRepositoryList(repositories []string) ([]string, error) {
	const maxRepositories = 100
	seen := make(map[string]struct{}, len(repositories))
	result := make([]string, 0, len(repositories))
	for _, repository := range repositories {
		repository = strings.TrimSpace(strings.TrimSuffix(repository, ".git"))
		parts := strings.Split(repository, "/")
		if len(parts) != 2 || !githubRepositoryPart.MatchString(parts[0]) || !githubRepositoryPart.MatchString(parts[1]) || parts[0] == "." || parts[1] == "." || parts[0] == ".." || parts[1] == ".." {
			return nil, fmt.Errorf("repository %q must use owner/name format", repository)
		}
		key := strings.ToLower(repository)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, repository)
		if len(result) > maxRepositories {
			return nil, fmt.Errorf("at most %d GitHub repositories may be configured", maxRepositories)
		}
	}
	return result, nil
}

func normalizeRepositoryPatterns(patterns []string) ([]string, error) {
	const maxPatterns = 100
	const maxRegexLength = 512
	seen := make(map[string]struct{}, len(patterns))
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if len(pattern) > maxRegexLength {
			return nil, fmt.Errorf("repository regex must be at most %d bytes", maxRegexLength)
		}
		if _, err := regexp.Compile("(?i:^(?:" + pattern + ")$)"); err != nil {
			return nil, fmt.Errorf("invalid repository regex %q: %w", pattern, err)
		}
		key := strings.ToLower(pattern)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, pattern)
		if len(result) > maxPatterns {
			return nil, fmt.Errorf("at most %d GitHub repository patterns may be configured", maxPatterns)
		}
	}
	return result, nil
}

func prefixedRepositoryPatterns(patterns []string) []string {
	result := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		result = append(result, repositoryRegexPrefix+pattern)
	}
	return result
}

const repositoryRegexPrefix = "regex:"

func isRepositoryRegex(repository string) bool {
	return strings.HasPrefix(strings.TrimSpace(repository), repositoryRegexPrefix)
}

func brokerLeaseTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func brokerLeaseSecretName(token string) string {
	return "github-broker-" + brokerLeaseTokenHash(token)[:32]
}

func shortHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// CleanupBrokerLeases removes expired leases through the authenticated worker API.
func (c *GitHubConnectionsController) CleanupBrokerLeases(ec echo.Context) error {
	ctx := ec.Request().Context()
	worker, ok := serviceauth.FromContext(ctx)
	if !ok || worker.Kind() != serviceauth.Worker {
		return echo.ErrForbidden
	}
	grant := githubCleanupGrant{worker, c.namespace, time.Now().UTC()}
	return c.cleanupBrokerLeases(ctx, grant, ec)
}
func (c *GitHubConnectionsController) cleanupBrokerLeases(ctx context.Context, grant githubCleanupGrant, ec echo.Context) error {
	if !grant.allows(ctx, c.namespace) {
		return echo.ErrForbidden
	}
	now := grant.before
	secrets := c.client.CoreV1().Secrets(c.namespace)
	options := metav1.ListOptions{LabelSelector: githubBrokerLeaseLabel + "=true", Limit: 500}
	var cleanupErr error
	for {
		page, err := secrets.List(ctx, options)
		if err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
			break
		}
		for _, secret := range page.Items {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var lease githubBrokerLease
			if json.Unmarshal(secret.Data["record.json"], &lease) != nil || lease.ExpiresAt.IsZero() || lease.ExpiresAt.After(now) {
				continue
			}
			// A lease may have been renewed since the list snapshot.
			err := c.deleteExpiredLease(ctx, grant, secret)
			if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				cleanupErr = errors.Join(cleanupErr, err)
			}
		}
		options.Continue = page.Continue
		if options.Continue == "" {
			break
		}
	}
	if cleanupErr != nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to clean up expired GitHub broker leases").SetInternal(cleanupErr)
	}
	return ec.NoContent(http.StatusNoContent)
}

func (c *GitHubConnectionsController) RevokeBrokerLeases(ctx context.Context, sessionID string) error {
	grant, ok := ctx.(*githubRevocation)
	if !ok || sessionID == "" || grant.session != sessionID || ctx.Err() != nil {
		return echo.ErrForbidden
	}
	secrets, err := c.client.CoreV1().Secrets(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: githubBrokerLeaseLabel + "=true,agentapi.ccplant.io/session-id-hash=" + shortHash(sessionID)})
	if err != nil {
		return err
	}
	for i := range secrets.Items {
		var lease githubBrokerLease
		if !strings.HasPrefix(secrets.Items[i].Name, "github-broker-") || json.Unmarshal(secrets.Items[i].Data["record.json"], &lease) != nil || lease.SessionID != sessionID {
			continue
		}
		if err := c.client.CoreV1().Secrets(c.namespace).Delete(ctx, secrets.Items[i].Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &secrets.Items[i].ResourceVersion}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (c *GitHubConnectionsController) exchangeCode(ctx context.Context, connection githubConnection, clientSecret, code, callbackURL string) (githubOAuthToken, error) {
	values := url.Values{"client_id": {connection.OAuthClientID}, "client_secret": {clientSecret}, "code": {code}, "redirect_uri": {callbackURL}}
	return c.requestOAuthToken(ctx, connection, values)
}

func (c *GitHubConnectionsController) refreshOAuthToken(ctx context.Context, connection githubConnection, clientSecret, refreshToken string) (githubOAuthToken, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return githubOAuthToken{}, errors.New("refresh token is empty")
	}
	values := url.Values{
		"client_id":     {connection.OAuthClientID},
		"client_secret": {clientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}
	return c.requestOAuthToken(ctx, connection, values)
}

func (c *GitHubConnectionsController) requestOAuthToken(ctx context.Context, connection githubConnection, values url.Values) (githubOAuthToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, connection.BaseURL+"/login/oauth/access_token", strings.NewReader(values.Encode()))
	if err != nil {
		return githubOAuthToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return githubOAuthToken{}, err
	}
	defer utils.SafeCloseResponse(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return githubOAuthToken{}, fmt.Errorf("GitHub token endpoint returned %d", resp.StatusCode)
	}
	var payload struct {
		AccessToken           string `json:"access_token"`
		Error                 string `json:"error"`
		ErrorDescription      string `json:"error_description"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshToken          string `json:"refresh_token"`
		RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return githubOAuthToken{}, err
	}
	if payload.AccessToken == "" {
		message := payload.Error
		if payload.ErrorDescription != "" {
			message += ": " + payload.ErrorDescription
		}
		return githubOAuthToken{}, fmt.Errorf("GitHub token exchange failed: %s", strings.Trim(message, ": "))
	}
	result := githubOAuthToken{AccessToken: payload.AccessToken, RefreshToken: payload.RefreshToken}
	now := time.Now().UTC()
	if payload.ExpiresIn > 0 {
		expiresAt := now.Add(time.Duration(payload.ExpiresIn) * time.Second)
		result.ExpiresAt = &expiresAt
	}
	if payload.RefreshTokenExpiresIn > 0 {
		expiresAt := now.Add(time.Duration(payload.RefreshTokenExpiresIn) * time.Second)
		result.RefreshTokenExpiresAt = &expiresAt
	}
	if connection.AuthType == githubAuthTypeGitHubAppUser && (result.ExpiresAt == nil || result.RefreshToken == "" || result.RefreshTokenExpiresAt == nil) {
		return githubOAuthToken{}, errors.New("GitHub App user authorization did not return expiring access and refresh tokens")
	}
	return result, nil
}

func (c *GitHubConnectionsController) resolveCallbackURL(ctx echo.Context, requested string) (string, error) {
	if c.callbackURL != "" {
		return c.callbackURL, nil
	}
	if requested != "" {
		callback, err := url.Parse(requested)
		origin, originErr := url.Parse(ctx.Request().Header.Get("Origin"))
		allowedPath := callback != nil && (callback.Path == "/auth/github-connections/callback" || callback.Path == "/api/v1/auth/github-connections/callback" || callback.Path == "/api/proxy/auth/github-connections/callback")
		if err != nil || originErr != nil || callback.Scheme != origin.Scheme || callback.Host != origin.Host || !allowedPath || callback.RawQuery != "" || callback.Fragment != "" {
			return "", errors.New("callback URL must use the request origin and the GitHub connection callback path")
		}
		return callback.String(), nil
	}
	scheme := ctx.Request().Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		scheme = ctx.Scheme()
	}
	host := ctx.Request().Header.Get("X-Forwarded-Host")
	if host == "" {
		host = ctx.Request().Host
	}
	return scheme + "://" + host + "/auth/github-connections/callback", nil
}

func (c *GitHubConnectionsController) resolveLoginCallbackURL(ctx echo.Context, requested string) (string, error) {
	callback, err := url.Parse(requested)
	allowedPath := callback != nil && (callback.Path == "/api/v1/auth/github-connections/callback" || callback.Path == "/api/proxy/auth/github-connections/callback")
	if err != nil || callback.Scheme != "https" || callback.Host == "" || !allowedPath || callback.RawQuery != "" || callback.Fragment != "" || !allowedOAuthCallbackOrigin(callback) {
		return "", errors.New("callback URL must use an allowed GitHub login callback origin and path")
	}
	return callback.String(), nil
}

func allowedOAuthCallbackOrigin(callback *url.URL) bool {
	for _, raw := range strings.Split(os.Getenv("OAUTH_ALLOWED_REDIRECT_URIS"), ",") {
		allowed, err := url.Parse(strings.TrimSpace(raw))
		if err == nil && allowed.Scheme == callback.Scheme && allowed.Host == callback.Host {
			return true
		}
	}
	return false
}

func (c *GitHubConnectionsController) fetchGitHubUser(ctx context.Context, connection githubConnection, token string) (githubOAuthUser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, connection.APIURL+"/user", nil)
	if err != nil {
		return githubOAuthUser{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return githubOAuthUser{}, err
	}
	defer utils.SafeCloseResponse(resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return githubOAuthUser{}, fmt.Errorf("GitHub user endpoint returned %d", resp.StatusCode)
	}
	var user githubOAuthUser
	if err := json.NewDecoder(resp.Body).Decode(&user); err != nil {
		return githubOAuthUser{}, err
	}
	if user.ID == 0 || user.Login == "" {
		return githubOAuthUser{}, errors.New("GitHub user response is incomplete")
	}
	return user, nil
}

func (c *GitHubConnectionsController) redirectOAuthResult(ctx echo.Context, returnTo, status, result string) error {
	target, _ := url.Parse(sanitizeReturnTo(returnTo))
	query := target.Query()
	query.Set("github_link", status)
	query.Set("github_link_result", result)
	target.RawQuery = query.Encode()
	return ctx.Redirect(http.StatusFound, target.String())
}

func normalizeGitHubURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("URL must be an HTTPS origin or path without credentials, query, or fragment")
	}
	if !utils.IsPublicHTTPSURL(parsed.String()) {
		return "", errors.New("URL must use a public HTTPS destination")
	}
	return strings.TrimSuffix(parsed.String(), "/"), nil
}

func validateGitHubSecret(source, value, environment string) error {
	switch source {
	case "encrypted":
		if value == "" {
			return errors.New("oauth_client_secret.value is required for encrypted source")
		}
	case "environment":
		if !githubSecretEnvPattern.MatchString(environment) {
			return errors.New("oauth_client_secret.environment must match GITHUB_OAUTH_*_CLIENT_SECRET")
		}
	default:
		return errors.New("oauth_client_secret.source must be encrypted or environment")
	}
	return nil
}

func sanitizeReturnTo(value string) string {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return "/settings/personal/account-connections"
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host != "" || parsed.Scheme != "" {
		return "/settings/personal/account-connections"
	}
	return parsed.String()
}

func connectionSecretName(id string) string { return "github-connection-" + id }
func stateSecretName(id string) string      { return "github-oauth-state-" + id }
func identitySecretName(connectionID string, userID int64) string {
	return fmt.Sprintf("github-identity-%s-%d", connectionID, userID)
}
func principalSecretName(internalUserID string) string {
	digest := sha256.Sum256([]byte(internalUserID))
	return "github-principal-" + hex.EncodeToString(digest[:16])
}

func principalSubject(user *entities.User) string {
	if info := user.GitHubInfo(); info != nil && info.ID() != 0 {
		return fmt.Sprintf("github:%d", info.ID())
	}
	return "internal:" + string(user.ID())
}

// DirectTeamIDs never grants an org/slug, even if a team has external bindings.
// These records are read for every login and API token request so an explicit
// removal takes effect on the next authentication.
func (c *GitHubConnectionsController) DirectTeamIDs(ctx context.Context, id string) ([]string, error) {
	if c.membershipRepo == nil || id == "" {
		return nil, nil
	}
	snapshots, err := c.membershipRepo.ListForPrincipal(ctx, id)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range snapshots {
		if s == nil || !strings.HasPrefix(s.TeamPrincipalID, "team-") || strings.Contains(s.TeamPrincipalID, "/") {
			continue
		}
		if role := s.DirectRole(id); role == "admin" || role == "member" {
			ids = append(ids, s.TeamPrincipalID)
		}
	}
	return ids, nil
}

// Resolve the stable provider subject without creating identities at authentication time.
func (c *GitHubConnectionsController) ApplicationMemberships(ctx context.Context, id string) ([]auth.GitHubTeamMembership, bool, error) {
	if c.membershipRepo == nil || id == "" {
		return nil, false, nil
	}
	principals, err := c.listPrincipals(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, p := range principals {
		if applicationUserID(p) == id {
			teams, _, err := c.ResolveTeamMemberships(ctx, p.ID)
			return teams, strings.HasPrefix(p.InternalUserID, "github:"), err
		}
	}
	return nil, false, nil
}
