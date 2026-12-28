package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

const sessionRoleCapabilityPrefix = "session-roles:v1."

// IsSessionRoleCapability distinguishes the signed role snapshot from legacy team-only capabilities.
func IsSessionRoleCapability(token string) bool {
	return strings.HasPrefix(token, sessionRoleCapabilityPrefix)
}

// SessionRoleCapability narrows the API credential used by a session's broker.
// It must be paired with the authenticated API key of the same user or team.
type SessionRoleCapability struct {
	SessionID   string                `json:"session_id"`
	UserID      string                `json:"user_id,omitempty"`
	TeamID      string                `json:"team_id,omitempty"`
	Teams       []string              `json:"teams,omitempty"`
	Permissions []entities.Permission `json:"permissions"`
}

func SignSessionRoleCapability(secret string, claims SessionRoleCapability) (string, error) {
	if secret == "" {
		return "", errors.New("session role capability is not configured")
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := sessionRoleCapabilityPrefix + base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + base64.RawURLEncoding.EncodeToString(sessionRoleMAC(secret, body)), nil
}

func sessionRoleMAC(secret, body string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	return mac.Sum(nil)
}

func sessionRoleUser(c echo.Context, secret string, user *entities.User) (*entities.User, bool, error) {
	token := c.Request().Header.Get("X-CCPlant-Session-Control-Token")
	wire, scoped := strings.CutPrefix(token, sessionRoleCapabilityPrefix)
	if !scoped {
		return user, false, nil
	}
	payload, signature, ok := strings.Cut(wire, ".")
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if !ok || secret == "" || err != nil || !hmac.Equal(sig, sessionRoleMAC(secret, sessionRoleCapabilityPrefix+payload)) {
		return nil, true, echo.ErrForbidden
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var claims SessionRoleCapability
	if err != nil || json.Unmarshal(raw, &claims) != nil ||
		claims.SessionID == "" || claims.SessionID != c.Request().Header.Get("X-CCPlant-Session-ID") ||
		len(claims.Permissions) == 0 || slices.Contains(claims.Permissions, entities.PermissionAdmin) {
		return nil, true, echo.ErrForbidden
	}
	var narrowed *entities.User
	if claims.TeamID != "" {
		if user.UserType() != entities.UserTypeServiceAccount || claims.TeamID != user.TeamID() {
			return nil, true, echo.ErrForbidden
		}
		narrowed = entities.NewServiceAccountUser(user.ID(), claims.TeamID, claims.Permissions)
	} else {
		if user.UserType() == entities.UserTypeServiceAccount || claims.UserID != string(user.ID()) {
			return nil, true, echo.ErrForbidden
		}
		narrowed = entities.NewUser(user.ID(), entities.UserTypeRegular, user.Username())
		narrowed.SetPermissions(claims.Permissions)
		narrowed.SetResolvedTeamIDs(claims.Teams)
	}
	narrowed.MarkNamedAPIToken()
	return narrowed, true, nil
}
