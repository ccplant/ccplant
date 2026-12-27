package sessionsettings

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// PersistenceURL targets the parent directly. Never send the runtime bearer
// credential to a local Manager or to a destination from a session command.
func (r *ParentRuntimeConfig) PersistenceURL(snapshot string) (string, error) {
	if r == nil || !r.Enabled || r.Endpoint == "" || r.ManagerID == "" || r.SessionID == "" || r.Generation <= 0 || r.Token == "" {
		return "", errors.New("incomplete runtime identity")
	}
	suffix := "managed-files"
	if snapshot != "" {
		if !strings.HasPrefix(snapshot, "tpl_") || strings.ContainsAny(snapshot, "/\\") {
			return "", errors.New("invalid snapshot ID")
		}
		suffix = "template-snapshots/" + url.PathEscape(snapshot)
	}
	return strings.TrimRight(r.Endpoint, "/") + "/internal/session-managers/" + url.PathEscape(r.ManagerID) + "/sessions/" + url.PathEscape(r.SessionID) + "/" + suffix + "?generation=" + strconv.FormatInt(r.Generation, 10), nil
}

// CheckpointCredential is accepted only by the checkpoint endpoint. It is
// bound to the per-generation runtime verifier and the parent route.
func CheckpointCredential(hash, manager, session string, generation int64) string {
	key, err := hex.DecodeString(hash)
	if err != nil || len(key) != sha256.Size || manager == "" || session == "" || generation <= 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(mac, "ccplant/checkpoint/v1/%q/%q/%d", manager, session, generation)
	return hex.EncodeToString(mac.Sum(nil))
}

// StockMetadata deliberately excludes files, prompts, environment variables,
// runtime bearer tokens and all other provisioning inputs.
func (s *SessionSettings) StockMetadata() *SessionSettings {
	if s == nil || s.ParentRuntime == nil {
		return nil
	}
	r := *s.ParentRuntime
	if r.Token != "" {
		hash := sha256.Sum256([]byte(r.Token))
		r.CheckpointToken = CheckpointCredential(hex.EncodeToString(hash[:]), r.ManagerID, r.SessionID, r.Generation)
		r.Token = ""
	}
	m := s.Session
	return &SessionSettings{ParentRuntime: &r, Session: SessionMeta{
		ID: m.ID, UserID: m.UserID, TeamID: m.TeamID, Scope: m.Scope, AgentType: m.AgentType, WorkloadIdentityTeamID: m.WorkloadIdentityTeamID, AutoSuspendEnabled: m.AutoSuspendEnabled, AutoSuspendMinutes: m.AutoSuspendMinutes, Oneshot: m.Oneshot, PersistenceEnabled: m.PersistenceEnabled,
	}}
}
