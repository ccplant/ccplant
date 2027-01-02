package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
)

const brokerIdentityPrefix = "broker:v1."

type brokerIdentity struct {
	StorageWrite map[string]bool `json:",omitempty"`
	Team         string          `json:",omitempty"`
	Owner        entities.UserID
	Session      string
	ControlHash  [32]byte
	Expires      int64
}

// SessionBrokerIdentity binds the provisioner to the exact capability issued
// for this session. A broker cannot drop a restrictive role snapshot.
func SessionBrokerIdentity(secret, session, owner, control string, storageWrite map[string]bool) string {
	if session == "" || control == "" {
		return ""
	}
	return signBrokerIdentity(secret, brokerIdentity{Owner: entities.UserID(owner), Session: session, ControlHash: sha256.Sum256([]byte(control)), StorageWrite: storageWrite})
}

// TeamBrokerIdentity binds the team principal to one session and role snapshot.
func TeamBrokerIdentity(secret, session, team, control string, storageWrite map[string]bool) string {
	if team == "" || session == "" || control == "" {
		return ""
	}
	return signBrokerIdentity(secret, brokerIdentity{Team: team, Session: session, ControlHash: sha256.Sum256([]byte(control)), StorageWrite: storageWrite})
}

// SciaIdentity only permits the identity lookup used by SCIA.
func SciaIdentity(secret, owner string) string {
	return signBrokerIdentity(secret, brokerIdentity{Owner: entities.UserID(owner), Expires: time.Now().Add(24 * time.Hour).Unix()})
}

func signBrokerIdentity(secret string, claims brokerIdentity) string {
	if secret == "" || (claims.Owner == "" && claims.Team == "") {
		return ""
	}
	data, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	body := brokerIdentityPrefix + base64.RawURLEncoding.EncodeToString(data)
	return body + "." + base64.RawURLEncoding.EncodeToString(sessionRoleMAC(secret, body))
}

func verifyBrokerIdentity(c echo.Context, secret, token string, service services.AuthService) (*entities.User, error) {
	payload, sig, ok := strings.Cut(strings.TrimPrefix(token, brokerIdentityPrefix), ".")
	signature, err := base64.RawURLEncoding.DecodeString(sig)
	if secret == "" || !ok || err != nil || !hmac.Equal(signature, sessionRoleMAC(secret, brokerIdentityPrefix+payload)) {
		return nil, echo.ErrUnauthorized
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var claims brokerIdentity
	if err != nil || json.Unmarshal(raw, &claims) != nil || (claims.Owner == "" && claims.Team == "") || (claims.Session == "" && claims.Expires <= time.Now().Unix()) {
		return nil, echo.ErrUnauthorized
	}
	r := c.Request()
	control := r.Header.Get("X-CCPlant-Session-Control-Token")
	var perms []entities.Permission
	switch {
	case claims.Session == "":
		if r.Method != http.MethodGet || c.Path() != "/user/info" || control != "" {
			return nil, echo.ErrForbidden
		}
		perms = []entities.Permission{entities.PermissionSessionRead}
	case control == "" && (c.Path() == "/storages/:id/files" || c.Path() == "/storages/:id/files/*"):
		// Storage synchronization is performed separately from CLI forwarding.
		write, ok := claims.StorageWrite[c.Param("id")]
		if !ok {
			return nil, echo.ErrForbidden
		}
		perms = []entities.Permission{entities.PermissionStorageFileList, entities.PermissionStorageFileRead}
		if write {
			perms = append(perms, entities.PermissionStorageFilePut, entities.PermissionStorageFileDelete)
		}
	default:
		if claims.Session != r.Header.Get("X-CCPlant-Session-ID") || claims.ControlHash != sha256.Sum256([]byte(control)) {
			return nil, echo.ErrForbidden
		}
		perms = entities.SessionBrokerPermissions()
	}
	if claims.Team != "" {
		resolver, ok := service.(interface {
			BrokerTeamAccount(context.Context, string, string) (*entities.ServiceAccount, error)
		})
		if !ok || claims.Session == "" {
			return nil, echo.ErrUnauthorized
		}
		account, err := resolver.BrokerTeamAccount(r.Context(), claims.Team, claims.Session)
		if err != nil || account == nil || account.TeamID() != claims.Team {
			return nil, echo.ErrUnauthorized
		}
		user := entities.NewServiceAccountUser(account.UserID(), claims.Team, account.Permissions())
		var allowed []entities.Permission
		for _, permission := range perms {
			if user.HasPermission(permission) {
				allowed = append(allowed, permission)
			}
		}
		user.SetPermissions(allowed)
		user.MarkNamedAPIToken()
		return user, nil
	}
	validator, ok := service.(interface {
		ValidateBrokerOwner(context.Context, entities.UserID, string) error
	})
	if !ok || validator.ValidateBrokerOwner(r.Context(), claims.Owner, claims.Session) != nil {
		return nil, echo.ErrUnauthorized
	}
	user := entities.NewUser(claims.Owner, entities.UserTypeRegular, string(claims.Owner))
	user.SetPermissions(perms)
	user.MarkNamedAPIToken()
	return user, nil
}
