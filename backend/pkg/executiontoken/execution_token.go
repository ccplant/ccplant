package executiontoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

// ExecutionClaims authorizes a schedule, webhook, or SlackBot call to the normal session
// creation API. It carries identity, not session configuration.
type ExecutionClaims struct {
	SlackBotRevision        string                 `json:"slackbot_revision,omitempty"`
	SlackRequestHash        string                 `json:"slack_request_hash,omitempty"`
	SlackSimulation         bool                   `json:"slack_simulation,omitempty"`
	SlackDryRun             bool                   `json:"slack_dry_run,omitempty"`
	ScheduleID              string                 `json:"schedule_id,omitempty"`
	SlackBotID              string                 `json:"slackbot_id,omitempty"`
	WebhookID               string                 `json:"webhook_id,omitempty"`
	WebhookRevision         string                 `json:"webhook_revision,omitempty"`
	ScheduleProfileHash     string                 `json:"schedule_profile_hash,omitempty"`
	WebhookProfileRolesHash string                 `json:"webhook_profile_roles_hash,omitempty"`
	WebhookRequestHash      string                 `json:"webhook_request_hash,omitempty"`
	WebhookTriggerID        string                 `json:"webhook_trigger_id,omitempty"`
	TriggeredUserID         string                 `json:"triggered_user_id,omitempty"`
	ExecutionID             string                 `json:"execution_id"`
	SessionID               string                 `json:"session_id"`
	UserID                  string                 `json:"user_id"`
	Scope                   entities.ResourceScope `json:"scope"`
	TeamID                  string                 `json:"team_id,omitempty"`
	Teams                   []string               `json:"teams,omitempty"`
	ExpiresAt               int64                  `json:"expires_at"`

	// Set only for signature-verified GitHub webhook deliveries.
	VerifiedGitHubRepository string `json:"verified_github_repository,omitempty"`
	WebhookSecretRefsHash    string `json:"webhook_secret_refs_hash,omitempty"`
}

func SignExecutionToken(secret []byte, claims ExecutionClaims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func VerifyExecutionToken(secret []byte, token string, now time.Time) (ExecutionClaims, error) {
	var claims ExecutionClaims
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return claims, errors.New("invalid execution token")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims, errors.New("invalid execution token")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return claims, errors.New("invalid execution token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return claims, errors.New("invalid execution token")
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return claims, errors.New("invalid execution token")
	}
	origins := 0
	for _, id := range []string{claims.ScheduleID, claims.SlackBotID, claims.WebhookID} {
		if id != "" {
			origins++
		}
	}
	if origins != 1 || claims.ExecutionID == "" || claims.SessionID == "" || claims.UserID == "" || now.Unix() >= claims.ExpiresAt {
		return claims, errors.New("expired or incomplete execution token")
	}
	return claims, nil
}

// WebhookProfileRolesDigest pins the effective profile grants across the two
// profile reads. Only the digest travels in the signed execution claims.
func WebhookProfileRolesDigest(id string, roles, teams []string) string {
	if id == "" || len(roles) == 0 {
		return ""
	}
	data, _ := json.Marshal(struct {
		ID           string
		Roles, Teams []string
	}{id, roles, teams})
	digest := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// WebhookRequestDigest binds the signed execution to the exact /start body.
func WebhookRequestDigest(r entities.StartRequest) string {
	data, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(digest[:])
}
