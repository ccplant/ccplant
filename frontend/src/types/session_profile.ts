import { ResourceScope, SandboxConfig, DockerConfig } from './agentapi';
import type { APIMCPServerConfig, ModelConnection } from './settings';
import type { StorageAttachment } from './storage';

// Session profile params
export interface SessionProfileParams {
  storages?: StorageAttachment[];
  /** Legacy pool location; the editor saves this as SessionProfileConfig.pool. */
  pool?: string;
  initial_message?: string;
  github_token?: string;
  connection_id?: string;
  agent_type?: string;
  model?: string;
  /** Model switching candidates offered in the ACP chat info panel. */
  model_options?: string[];
  sandbox?: SandboxConfig;
  docker?: DockerConfig;
  auth_proxy?: boolean;
  session_ttl?: string;
  unsynced_file_paths?: string[];
  credential_source?: CredentialSource;
  codex_auth_mode?: 'auth_json' | 'openai_compatible';
  claude_auth_mode?: 'oauth' | 'bedrock' | 'anthropic_compatible';
  codex_default_models?: Partial<Record<'auth_json' | 'openai_compatible', string>>;
  claude_default_models?: Partial<Record<'oauth' | 'bedrock' | 'anthropic_compatible', string>>;
  pi_default_model?: string;
}

export type CredentialSource = 'session_user' | 'team' | 'none';

export interface ProfileFile {
  name?: string;
  path: string;
  content?: string;
  /** Read responses expose only whether write-only content exists. */
  has_content?: boolean;
  permissions?: string;
}

export interface ProfileRepository {
  repository: string;
  path: string;
  branch?: string;
}

// Session profile config
export interface SessionProfileConfig {
  secret_bindings?: import('./settings').SecretBinding[]
  slack_posting?: { slackbot_id?: string; secret_id?: string; allow_web_api?: boolean; allowed_channel_ids?: string[] }
  settings_team_id?: string;
  codex_connection?: ModelConnection | null;
  claude_connection?: ModelConnection | null;
  pi_connection?: ModelConnection | null;
  environment?: Record<string, string>;
  /** Names of configured write-only environment variables. */
  environment_keys?: string[];
  /** Keys to delete when updating a profile. */
  remove_environment_keys?: string[];
  tags?: Record<string, string>;
  pool?: string;
  initial_message_template?: string;
  reuse_message_template?: string;
  command_wrapper_template?: string;
  system_prompt?: string;
  system_prompt_mode?: 'override' | 'append';
  reuse_session?: boolean;
  params?: SessionProfileParams;
  sandbox_policy_id?: string;
  session_ttl?: string;
  unsynced_file_paths?: string[];
  source_session_profile_id?: string;
  secret_ids?: string[];
  secret_keys?: Record<string, string[]>;
  compatible_api_secret_id?: string;
  compatible_api_secret_ids?: Partial<Record<"codex" | "claude" | "pi", string>>;
  /** Teams whose resources a personal-profile session may access through ccplant. */
  authorized_team_ids?: string[];
  /** Built-in/custom role IDs and explicit permission IDs for this profile. */
  api_token_roles?: string[];
  github_repositories?: string[]; // clone を許可する owner/repository 全体に適用する RE2 正規表現
  skills?: string[];
  pi_packages?: string[];
  files?: ProfileFile[];
  repositories?: ProfileRepository[];
  mcp_servers?: Record<string, APIMCPServerConfig>;
  session_state?: SessionStateConfig;
  acp_capabilities?: ACPCapabilityConfig;
  /** policy.yaml enforced for ccplant calls made by the session agent. */
  policy_yaml?: string;
}

export type SessionStateComponent = 'agent_state' | 'workspace';
export type SessionStateAgent = 'codex' | 'claude';

export interface SessionStateConfig {
  enabled: boolean;
  storage_id?: string;
  components?: SessionStateComponent[];
  agents?: SessionStateAgent[];
}

// SessionProfile entity
export interface SessionProfile {
  id: string;
  version?: number;
  name: string;
  description?: string;
  user_id?: string;
  scope?: ResourceScope;
  team_id?: string;
  is_default?: boolean;
  selector_tags?: Record<string, string>;
  selector_repositories?: string[];
  config?: SessionProfileConfig;
  personal_enabled?: boolean;
  created_at: string;
  updated_at: string;
}

// Create SessionProfile request
export interface CreateSessionProfileRequest {
  name: string;
  description?: string;
  scope?: ResourceScope;
  team_id?: string;
  is_default?: boolean;
  selector_tags?: Record<string, string>;
  selector_repositories?: string[];
  config?: SessionProfileConfig;
}

// Update SessionProfile request
export interface UpdateSessionProfileRequest {
  migrate_compatible_api?: Array<"codex" | "claude" | "pi">;
  migration_base_version?: number;
  migration_secret_names?: Partial<Record<"codex" | "claude" | "pi", string>>;
  name?: string;
  description?: string;
  is_default?: boolean;
  selector_tags?: Record<string, string>;
  selector_repositories?: string[];
  config?: SessionProfileConfig;
}

// SessionProfile list parameters
export interface SessionProfileListParams {
  scope?: ResourceScope;
  team_id?: string;
  include_available_team_profiles?: boolean;
}

// SessionProfile list response
export interface SessionProfileListResponse {
  session_profiles: SessionProfile[];
  total?: number;
  page?: number;
  limit?: number;
}

export interface SessionProfileVersionsResponse {
  versions: SessionProfileVersion[];
}

export interface SessionProfileVersion extends SessionProfile {
  version: number;
}

export interface ACPCapabilityConfig {
  interactive?: string[];
  autonomous?: string[];
}
