package entities

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

const (
	DefaultSlackPostingBotID = "default"
	SlackPostingSecretTag    = "slack-bot-token"
	SlackPostingSecretKey    = "bot_token"
)

type SlackPostingPolicy struct {
	SecretID          string   `json:"secret_id,omitempty"`
	SlackBotID        string   `json:"slackbot_id,omitempty"`
	AllowWebAPI       bool     `json:"allow_web_api,omitempty"`
	AllowedChannelIDs []string `json:"allowed_channel_ids,omitempty"`
}

var slackChannelID = regexp.MustCompile(`^[CG][A-Z0-9]+$`)

func (p *SlackPostingPolicy) Validate() error {
	if p == nil {
		return nil
	}
	if p.SlackBotID != "" && p.SecretID != "" {
		return errors.New("slack_posting accepts only one credential source")
	}
	if (p.SlackBotID != "" && strings.TrimSpace(p.SlackBotID) == "") ||
		(p.SecretID != "" && strings.TrimSpace(p.SecretID) == "") {
		return errors.New("slack_posting credential ID cannot be blank")
	}
	if p.AllowWebAPI {
		if p.SecretID == "" || len(p.AllowedChannelIDs) != 0 {
			return errors.New("slack_posting allow_web_api requires a settings secret and no channel IDs")
		}
		return nil
	}
	for _, channel := range p.AllowedChannelIDs {
		if !slackChannelID.MatchString(channel) {
			return errors.New("slack_posting requires Slack channel IDs")
		}
	}
	return nil
}

func (p *SlackPostingPolicy) EffectiveBotID() string {
	if p.SlackBotID == "" && p.SecretID == "" {
		return DefaultSlackPostingBotID
	}
	return p.SlackBotID
}

func (p *SlackPostingPolicy) Allows(channel string) bool {
	return p != nil && !p.AllowWebAPI && (len(p.AllowedChannelIDs) == 0 || slices.Contains(p.AllowedChannelIDs, channel))
}

func (c SessionProfileConfig) SlackPosting() *SlackPostingPolicy {
	return cloneSlackPosting(c.slackPosting)
}

func (c *SessionProfileConfig) SetSlackPosting(p *SlackPostingPolicy) {
	c.slackPosting = cloneSlackPosting(p)
}

func cloneSlackPosting(p *SlackPostingPolicy) *SlackPostingPolicy {
	if p == nil {
		return nil
	}
	copy := *p
	copy.AllowedChannelIDs = slices.Clone(p.AllowedChannelIDs)
	return &copy
}

func ValidSlackBotToken(token string) bool {
	return strings.HasPrefix(token, "xoxb-") || strings.HasPrefix(token, "xoxe.xoxb-")
}

func SlackPostingSettingsOwner(profile *SessionProfile, cfg SessionProfileConfig) string {
	if team := cfg.SettingsTeamID(); team != "" {
		return team
	}
	if profile.Scope() == ScopeTeam {
		return profile.TeamID()
	}
	return profile.UserID()
}

func (s *Settings) SlackPostingToken(id string) (string, error) {
	for _, secret := range s.secretSettings {
		if secret.ID == id && slices.Contains(secret.Tags, SlackPostingSecretTag) {
			if token := secret.Values[SlackPostingSecretKey]; ValidSlackBotToken(token) {
				return token, nil
			}
			break
		}
	}
	return "", errors.New("Slack bot token secret was not found or is invalid")
}
