package slackbot

import (
	"context"
	"fmt"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

const slackHomeBotPrefix = "slack-home:"

func slackHomeBotID(owner string) string { return slackHomeBotPrefix + owner }

// resolveSlackHomeSettings maps an authenticated Slack principal back to its
// CCPlant owner. A channel ID is deliberately not part of this identity.
func resolveSlackHomeSettings(ctx context.Context, repo repositories.SettingsRepository, workspaceID, memberID string) (*entities.Settings, error) {
	if repo == nil || workspaceID == "" || memberID == "" {
		return nil, fmt.Errorf("Slack home identity is unavailable")
	}
	if bindings, ok := repo.(repositories.SlackIdentityBindingRepository); ok {
		owner, err := bindings.ResolveVerifiedSlackIdentity(ctx, "managed", workspaceID, memberID)
		if err != nil {
			return nil, err
		}
		settings, err := repo.FindByName(settingsaccess.Slack(ctx, owner), owner)
		if err != nil {
			return nil, err
		}
		if validSlackHomeIdentity(settings, workspaceID, memberID) {
			return settings, nil
		}
		return nil, fmt.Errorf("Slack home channel is not enabled")
	}
	all, err := repo.List(settingsaccess.HomeIndex(ctx))
	if err != nil {
		return nil, err
	}
	var matched *entities.Settings
	for _, settings := range all {
		if !validSlackHomeIdentity(settings, workspaceID, memberID) {
			continue
		}
		if matched != nil {
			return nil, fmt.Errorf("ambiguous Slack identity binding")
		}
		matched = settings
	}
	if matched == nil {
		return nil, fmt.Errorf("Slack home identity was not found")
	}
	return matched, nil
}

func validSlackHomeIdentity(settings *entities.Settings, workspaceID, memberID string) bool {
	if settings == nil || !settings.SlackHomeChannelEnabled() || settings.SlackIdentity() == nil {
		return false
	}
	identity := settings.SlackIdentity()
	return identity.ConnectionID == "managed" && identity.Assurance == "dm_verified" && identity.WorkspaceID == workspaceID && identity.MemberID == memberID
}

func newSlackHomeBot(settings *entities.Settings) *entities.SlackBot {
	identity := settings.SlackIdentity()
	bot := entities.NewSlackBot(slackHomeBotID(settings.Name()), "Slack home", settings.Name())
	bot.SetAllowedEventTypes([]string{"message"})
	bot.SetAllowedUserIDs([]string{identity.MemberID})
	bot.SetPersonalFeaturesEnabled(true)
	return bot
}

func isSlackHomeBotID(id string) bool { return strings.HasPrefix(id, slackHomeBotPrefix) }
