package repositories

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Bind inline inputs to fresh single-key Secrets. A legacy write must never
// rotate another consumer's key. Unchanged inputs retain their original ID.
func (doc *settingsJSON) bindValues(s *entities.Settings) []entities.SecretSetting {
	existing := make(map[entities.SecretTarget]entities.SecretKeyRef)
	for _, b := range s.SecretBindings {
		existing[b.SecretTarget] = b.SecretKeyRef
	}
	var additions []entities.SecretSetting
	bind := func(kind, server, name, value string) {
		target := entities.SecretTarget{Kind: kind, Server: server, Name: name}
		ref := existing[target]
		if previous, ok := s.SecretValue(ref); !ok || previous != value {
			ref = entities.SecretKeyRef{SecretID: "sec_" + strings.ReplaceAll(uuid.NewString(), "-", ""), Key: "value"}
			now := time.Now().UTC()
			additions = append(additions, entities.SecretSetting{
				ID: ref.SecretID, Name: strings.TrimSpace(server + " " + kind + " " + name),
				Values: map[string]string{ref.Key: value}, Version: 1, CreatedAt: now, UpdatedAt: now,
			})
		}
		doc.SecretBindings = append(doc.SecretBindings, entities.SecretBinding{SecretTarget: target, SecretKeyRef: ref})
	}
	for k, v := range s.EnvVars() {
		bind("env", "", k, v)
	}
	for name, server := range doc.MCPServers {
		for k, v := range server.Env {
			bind("mcp_env", name, k, v)
		}
		for k, v := range server.Headers {
			bind("mcp_header", name, k, v)
		}
		server.Env = nil
		server.Headers = nil
	}
	credential := func(name string, value *string) {
		if *value != "" {
			bind("credential", "", name, *value)
			*value = ""
		}
	}
	credential("claude_oauth", &doc.ClaudeCodeOAuthToken)
	if b := doc.Bedrock; b != nil {
		credential("aws_access_key_id", &b.AccessKeyID)
		credential("aws_secret_access_key", &b.SecretAccessKey)
	}
	for name, c := range map[string]*connectionJSON{"codex_api_key": doc.CodexConnection, "claude_api_key": doc.ClaudeConnection} {
		if c != nil {
			credential(name, &c.Connection.APIKey)
		}
	}
	return additions
}

func syncBindings(s *entities.Settings, saved *corev1.Secret, generated []entities.SecretSetting) {
	if len(generated) > 0 {
		updated := s.UpdatedAt()
		s.SetSecretSettings(append(s.SecretSettings(), generated...))
		s.SetUpdatedAt(updated)
	}
	var doc settingsJSON
	if json.Unmarshal(saved.Data[SecretKeySettings], &doc) == nil {
		s.SecretBindings = doc.SecretBindings
	}
}

// Keep external references valid across Secret replacement, partial key
// removal and deletion. Retained profile revisions are rollback consumers.
func (r *KubernetesSettingsRepository) usedOutsideSettings(ctx context.Context, owner string, ref entities.SecretKeyRef) bool {
	if settingsaccess.Scope(owner) == "user" {
		files := NewKubernetesUserFileRepository(r.client, r.namespace)
		record, err := files.load(ctx, owner)
		if err != nil {
			return true
		}
		if record != nil {
			for _, f := range secretDataToUserFiles(record.Data) {
				if f.Source != nil && *f.Source == ref {
					return true
				}
			}
		}
	}
	secrets := r.client.CoreV1().Secrets(r.namespace)
	profiles, err := secrets.List(ctx, metav1.ListOptions{LabelSelector: LabelSessionProfile + "=true"})
	if err != nil {
		return true
	}
	for _, item := range profiles.Items {
		var p sessionProfileJSON
		if json.Unmarshal(item.Data[SecretKeySessionProfile], &p) != nil {
			return true
		}
		for _, v := range append(p.Versions, p) {
			scope := v.UserID
			if v.Scope == entities.ScopeTeam {
				scope = v.TeamID
			}
			if v.Config.SettingsTeamID != "" {
				scope = v.Config.SettingsTeamID
			}
			if scope != owner {
				continue
			}
			for _, b := range v.Config.SecretBindings {
				if b.SecretKeyRef == ref {
					return true
				}
			}
		}
	}
	bots, err := secrets.List(ctx, metav1.ListOptions{LabelSelector: LabelSlackBot + "=true"})
	if err != nil {
		return true
	}
	for _, item := range bots.Items {
		var bot slackBotJSON
		if json.Unmarshal(item.Data[SecretKeySlackBot], &bot) != nil {
			return true
		}
		scope := bot.UserID
		if bot.Scope == entities.ScopeTeam {
			scope = bot.TeamID
		}
		if scope != owner || bot.SettingsSecretID != ref.SecretID {
			continue
		}
		if bot.SettingsBotTokenKey == "" {
			bot.SettingsBotTokenKey = "bot-token"
		}
		if bot.SettingsAppTokenKey == "" {
			bot.SettingsAppTokenKey = "app-token"
		}
		if bot.SettingsBotTokenKey == ref.Key || bot.SettingsAppTokenKey == ref.Key {
			return true
		}
	}
	return false
}
