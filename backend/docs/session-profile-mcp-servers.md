# Session profile MCP servers and environment variables

## API design

`SessionProfileConfig` accepts an optional `mcp_servers` map. Its keys are stable server names and its values use the same shape as `Settings.mcp_servers` (`type`, `url`, `command`, `args`, `env`, and `headers`).

```json
{
  "name": "repository tools",
  "config": {
    "mcp_servers": {
      "github": {
        "type": "http",
        "url": "https://mcp.example.com/github",
        "headers": { "Authorization": "Bearer ${GITHUB_MCP_TOKEN}" }
      }
    }
  }
}
```

`SessionProfileConfig` can also contain an optional `environment` map. When a profile is selected, that map is used as an environment-variable source above team/user settings but below explicitly supplied request variables.

The settings layers are resolved from lowest to highest priority:

`base → team → user → session profile → oneshot`

MCP maps merge by server name. A profile replaces a same-named tenant server as one atomic configuration and inherits servers with other names. The selected profile is propagated to direct, scheduled, webhook, SlackBot, and External Session Manager launches.
An explicit `session_profile_id` must be accessible to the requester: a personal profile must belong to the same user, while a team profile may be used from personal scope when the user belongs to that team and has opted into it through personal `enabled_team_session_profile_ids`. Team-scoped sessions remain limited to profiles owned by that same team. Invalid or unauthorized profile IDs fail before profile configuration is applied. Opted-in team profiles join the personal profile set for explicit selection, selector matching, and default resolution.

## Profile-to-profile sources

`SessionProfileConfig` accepts an optional `source_session_profile_id`. When the owner profile is selected, the referenced profile supplies inherited profile settings; the owner profile's same-named entries override them. Sources may chain, and cyclic references are rejected. A profile normally inherits only within its tenant, but a personal profile may use a profile owned by one of the caller's current teams as its direct parent. Team-owned chains must remain inside that team.

Selected `secret_ids` are inherited as immutable launch-time capabilities. Each Secret ID remains bound to the Settings owner of the profile that selected it, so a personal child can use both its own Secrets and its team parent's Secrets without widening either Settings scope. Runtime reads and startup projections use the same scope-bound snapshot; later profile edits require a session restart.

Profiles are stored in Kubernetes Secrets, like the rest of the profile configuration. Environment variables and headers may contain credentials and must not be logged.

## agentapi-ui design

Reuse `src/components/settings/MCPServerSettings.tsx` in `SessionProfileFormModal` instead of creating a second MCP editor. Move the reusable editor's value type to a shared module, then:

1. Add `mcp_servers?: Record<string, APIMCPServerConfig>` to `SessionProfileConfig`.
2. Keep an `mcpServers` form state initialized from `editingProfile.config?.mcp_servers ?? {}`.
3. Add an “MCP servers” section under advanced settings using the shared editor.
4. Include `mcp_servers` in the submitted profile config when non-empty.
5. Explain in the form that tenant servers are inherited and same-named entries are overridden.

The list card should show only the number and names of configured profile overrides; details remain in the edit modal. The existing session-profile selection UI requires no changes because resolution happens server-side.
