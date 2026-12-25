package entities

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

type SlackPostingPolicy struct {
	SlackBotID        string   `json:"slackbot_id"`
	AllowedChannelIDs []string `json:"allowed_channel_ids"`
}

var slackChannelID = regexp.MustCompile(`^[CG][A-Z0-9]+$`)

func (p *SlackPostingPolicy) Validate() error {
	if p == nil {
		return nil
	}
	if strings.TrimSpace(p.SlackBotID) == "" || len(p.AllowedChannelIDs) == 0 {
		return errors.New("slack_posting requires a bot ID and channel IDs")
	}
	for _, channel := range p.AllowedChannelIDs {
		if !slackChannelID.MatchString(channel) {
			return errors.New("slack_posting requires Slack channel IDs")
		}
	}
	return nil
}

func (p *SlackPostingPolicy) Allows(channel string) bool {
	return p != nil && slices.Contains(p.AllowedChannelIDs, channel)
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
	return &SlackPostingPolicy{SlackBotID: p.SlackBotID, AllowedChannelIDs: slices.Clone(p.AllowedChannelIDs)}
}
