export type GitHubSecretSource = 'encrypted' | 'environment'
export type GitHubConnectionAuthType = 'oauth_app' | 'github_app_user'

export interface GitHubConnection {
  id: string
  name: string
  auth_type: GitHubConnectionAuthType
  base_url: string
  api_url?: string
  oauth_client_id?: string
  oauth_scope?: string
  secret_source?: GitHubSecretSource
  secret_environment?: string
  secret_configured?: boolean
  callback_url?: string
  linked_identities?: number
  enabled?: boolean
  show_on_login?: boolean
  allow_user_creation?: boolean
  organizations?: string[]
  test_mode?: boolean
  github_app?: {
    app_id: number
  }
  github_app_private_key_configured?: boolean
  created_at?: string
  updated_at?: string
}

export interface GitHubConnectionInput {
  name: string
  auth_type: GitHubConnectionAuthType
  base_url: string
  api_url: string
  oauth_client_id: string
  oauth_scope: string
  enabled?: boolean
  show_on_login?: boolean
  allow_user_creation?: boolean
  organizations?: string[]
  test_mode?: boolean
  github_app?: {
    app_id: number
    private_key?: string
  }
  oauth_client_secret?: {
    source: GitHubSecretSource
    value?: string
    environment?: string
  }
}

export interface GitHubIdentity {
  id: string
  principal_id: string
  connection_id: string
  connection_name: string
  base_url: string
  github_user_id: number
  login: string
  avatar_url?: string
  created_at: string
  current: boolean
}

export interface GitHubIdentitiesResponse {
  principal_id: string | null
  identities: GitHubIdentity[]
}
