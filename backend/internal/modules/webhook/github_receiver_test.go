package webhook

import (
	"testing"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestBuildGitHubTagsIncludesSenderMetadataWithoutSelectingCredentials(t *testing.T) {
	webhook := entities.NewWebhook("webhook-1", "GitHub", "owner", entities.WebhookTypeGitHub)
	trigger := entities.NewWebhookTrigger("trigger-1", "Pull request")

	tags := buildGitHubTags(webhook, &trigger, "pull_request", &GitHubPayload{
		Sender: &GitHubUser{Login: " octocat ", ID: 42},
	})

	if got := tags["github_sender"]; got != "octocat" {
		t.Fatalf("github_sender = %q, want octocat", got)
	}
	if got := tags["credential_source"]; got != "" {
		t.Fatalf("credential_source = %q, want no automatic credential selection", got)
	}
	if got := tags["github_sender_id"]; got != "42" {
		t.Fatalf("github_sender_id = %q, want 42", got)
	}
}

func TestBuildGitHubTagsPreservesConfiguredCredentialSource(t *testing.T) {
	webhook := entities.NewWebhook("webhook-1", "GitHub", "owner", entities.WebhookTypeGitHub)
	trigger := entities.NewWebhookTrigger("trigger-1", "Push")

	tags := buildGitHubTags(webhook, &trigger, "push", &GitHubPayload{
		Sender: &GitHubUser{Login: "octocat", ID: 42},
	})
	params := &entities.SessionParams{CredentialSource: "none"}

	if got := resolveCredentialSource(tags, params); got != "none" {
		t.Fatalf("resolveCredentialSource() = %q, want configured source none", got)
	}
}
