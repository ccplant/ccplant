package webhook

import (
	"context"
	"reflect"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/schedule"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

func (h *Handlers) WithReferences(manager schedule.Manager) *Handlers {
	m, _ := manager.(*schedule.KubernetesManager)
	h.controller.refs = m
	h.githubController.sessionService.refs = m
	h.customController.sessionService.refs = m
	return h
}

func sessionReference(c *entities.WebhookSessionConfig) schedule.SessionConfig {
	if c == nil {
		return schedule.SessionConfig{}
	}
	return schedule.SessionConfig{SessionProfileID: c.SessionProfileID(), Tags: c.Tags(), Params: c.Params()}
}

func configIndex(w *entities.Webhook) map[string]*entities.WebhookSessionConfig {
	out := map[string]*entities.WebhookSessionConfig{}
	if w != nil {
		out[""] = w.SessionConfig()
		for _, t := range w.Triggers() {
			if _, dup := out[t.ID()]; dup {
				return nil
			}
			out[t.ID()] = t.SessionConfig()
		}
	}
	return out
}

func fixedReferences(c schedule.SessionConfig) bool {
	for k, v := range c.Tags {
		switch k {
		case "webhook_id", "trigger_id", "webhook_revision", "slackbot_id", "schedule_id", "github_sender", "github_sender_id", "triggered_user_id":
			return false
		case "repository", "branch", "credential_source", "username", "pr", "pr_number", "pull_request_number":
			if strings.Contains(v, "{{") {
				return false
			}
		}
		if strings.HasPrefix(k, "allocator.") && strings.Contains(v, "{{") {
			return false
		}
	}
	if strings.Contains(c.SessionProfileID, "{{") {
		return false
	}
	if p := c.Params; p != nil {
		for _, v := range []string{p.Pool, p.ManagerID, p.RepoFullName, p.CredentialSource, p.GithubToken, p.ResumeFrom, p.ConnectionID} {
			if strings.Contains(v, "{{") {
				return false
			}
		}
	}
	return true
}

func triggerRepositories(w *entities.Webhook) map[string][]string {
	out := map[string][]string{}
	if w != nil {
		for _, t := range w.Triggers() {
			if g := t.Conditions().GitHub(); g != nil && len(g.Repositories()) != 0 {
				out[t.ID()] = g.Repositories()
			}
		}
	}
	return out
}

func (c *WebhookController) editsAllowed(ctx context.Context, old, w *entities.Webhook) bool {
	before, after := configIndex(old), configIndex(w)
	if after == nil {
		return false
	}
	if w.GitHub() != nil && (old == nil || !reflect.DeepEqual(old.GitHub(), w.GitHub())) || !reflect.DeepEqual(triggerRepositories(old), triggerRepositories(w)) {
		if _, ok := auth.WebhookActor(ctx, entities.PermissionGitHubUse); !ok {
			return false
		}
	}
	for id, next := range after {
		a, b := sessionReference(before[id]), sessionReference(next)
		if reflect.DeepEqual(a, b) {
			continue
		}
		if source := b.Tags["credential_source"]; source != "" && source != "none" && source != a.Tags["credential_source"] {
			if _, ok := auth.WebhookActor(ctx, entities.PermissionCredentialsUse); !ok {
				return false
			}
		}
		if !fixedReferences(b) {
			return false
		}
		if _, ok := c.refs.ValidateAutomation(ctx, w.ID(), w.UserID(), w.Scope(), w.TeamID(), a, b, false); !ok {
			return false
		}
	}
	return true
}

func allowedGitHub(w *entities.Webhook, event string, p *GitHubPayload) bool {
	if p.Repository == nil || p.Repository.FullName == "" || event == "" {
		return false
	}
	g := w.GitHub()
	return g == nil || (len(g.AllowedEvents()) == 0 || containsString(g.AllowedEvents(), event)) && (len(g.AllowedRepositories()) == 0 || matchAnyRepository(g.AllowedRepositories(), p.Repository.FullName))
}

type deliveryKey struct{}
type verifiedDelivery struct {
	id, user, team, revision string
	kind                     entities.WebhookType
	done                     <-chan struct{}
}

func verifiedContext(ctx context.Context, w *entities.Webhook) context.Context {
	return context.WithValue(ctx, deliveryKey{}, verifiedDelivery{w.ID(), w.UserID(), w.TeamID(), w.Revision(), w.WebhookType(), ctx.Done()})
}
func verified(ctx context.Context, w *entities.Webhook) bool {
	d, ok := ctx.Value(deliveryKey{}).(verifiedDelivery)
	select {
	case <-d.done:
		return false
	default:
	}
	return ok && ctx.Err() == nil && w.ValidOwner() && w.Status() == entities.WebhookStatusActive && d.id == w.ID() && d.user == w.UserID() && d.team == w.TeamID() && d.kind == w.WebhookType() && d.revision == w.Revision()
}
