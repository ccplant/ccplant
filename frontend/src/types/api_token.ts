/**
 * API Token types for the agentapi-proxy multi-token management API.
 *
 * Backend contract:
 *   GET    /api-tokens?scope=personal
 *   GET    /api-tokens?scope=team&team_id=org%2Fteam
 *   POST   /api-tokens            -> returns the plaintext token exactly once
 *   GET    /api-tokens/:id        -> metadata only (no plaintext)
 *   DELETE /api-tokens/:id
 *
 * The list endpoint returns `{ items: [...] }`.
 */

/** Token scope. The API uses the public vocabulary `personal` (not `user`) for user tokens. */
export type ApiTokenScope = 'personal' | 'team';

/**
 * Permissions offered when creating a token. Mirrors the proxy RBAC model
 * (internal/domain/entities/user.go) and the OpenAPI `CreateAPITokenRequest`
 */
export const API_TOKEN_PERMISSIONS = [
  'session:create',
  'session:read',
  'session:update',
  'session:delete',
  'session_secret:list',
  'session_secret:create',
  'session_secret:reauthorize',
  'session_profile:read',
  'session_profile:create',
  'session_profile:update',
  'session_profile:delete',
  'session_profile:rollback',
  'session_profile:copy',
  'session_profile:transfer',
  'session_profile:secret_detach',
  'session_share:create',
  'session_share:update',
  'session_share:read',
  'session_share:revoke',
  'session_share:view',
  'session_share:prompt',
  'api_token:issue',
  'api_token:list',
  'api_token:read',
  'api_token:revoke',
  'addon_catalog:list',
  'addon:execute',
  'team_addon:list',
  'team_addon:create',
  'team_addon:discover',
  'team_addon:update',
  'team_addon:delete',
  'team_addon:approve',
  'system_addon:list',
  'system_addon:create',
  'system_addon:discover',
  'system_addon:update',
  'system_addon:delete',
  'system_addon:approve',
  'audit_event:list',
  'audit_event:read',
  'audit_event:executor_list',
  'audit_event:executor_read',
  'audit_event:sensitive',
  'audit_event:retention_read',
  'audit_event:retention_update',
  'codex_auth:config',
  'antigravity_auth:config',
  'codex_auth:create',
  'antigravity_auth:create',
  'codex_auth:read',
  'antigravity_auth:read',
  'codex_auth:cancel',
  'antigravity_auth:cancel',
  'codex_auth:exchange',
  'system_settings:read',
  'system_settings:list_versions',
  'system_settings:update',
  'memory:save',
  'memory:search',
  'memory:read',
  'memory:update',
  'memory:delete',
  'antigravity_auth:input',
  'local_user:create',
  'local_user:read',
  'local_user:delete',
  'local_user:suspend',
  'local_user:resume',
  'local_user:deactivate',
  'local_user:token_create',
  'local_user:token_list',
  'local_user:token_delete',
  'local_user:list',
  'local_user:update',
  'storage:list',
  'storage:read',
  'storage:create',
  'storage:update',
  'storage:delete',
  'team:list',
  'team:read',
  'team:create',
  'team:rename',
  'team:delete',
  'team:bind',
  'team_membership:read',
  'team_membership:sync',
  'team_membership:grant',
  'team_membership:revoke',
  'team_membership:role',
  'storage:file_list',
  'storage:file_read',
  'storage:file_put',
  'storage:file_delete',
  'storage:attach',
  'settings:list',
  'settings:read',
  'settings:write',
  'settings:delete',
  'user_file:list',
  'user_file:read',
  'user_file:create',
  'user_file:update',
  'user_file:delete',
  'user_file:use',
  'workspace:list',
  'workspace:read',
  'workspace:create',
  'workspace:import',
  'workspace:update',
  'workspace:delete',
  'workspace:use',
  'personal_api_key:read',
  'personal_api_key:issue',
  'personal_api_key:revoke',
  'google_connection:list',
  'github_connection:use',
  'github_connection:list',
  'google_connection:create',
  'github_connection:create',
  'google_connection:read',
  'github_connection:read',
  'google_connection:update',
  'github_connection:update',
  'google_connection:delete',
  'github_connection:delete',
  'google_connection_secret:set',
  'github_connection_secret:set',
  'google_connection_secret:delete',
  'github_connection_secret:delete',
  'google_connection:test',
  'github_connection:test',
  'github_app_private_key:set',
  'github_app_private_key:delete',
  'github_app:test',
  'github_principal:delete',
  'github_principal:repair',
  'google_connection:list_available',
  'github_connection:list_available',
  'credentials:read',
  'credentials:write',
  'credentials:delete',
  'credentials:use',
  'credentials:list',
  'settings_secret:list',
  'settings_secret:create',
  'settings_secret:update',
  'settings_secret:update_values',
  'settings_secret:delete',
  'settings_secret:use',
  'sandbox_domain:read_session',
  'sandbox_domain:read_policy',
  'sandbox_domain:replace_ignored',
  'sandbox_policy:delete',
  'sandbox_policy:transfer',
  'google_identity:list',
  'github_identity:list',
  'google_identity:link',
  'github_identity:link',
  'google_identity:unlink',
  'github_identity:unlink',
  'admin',
] as const;

export type ApiTokenPermission = (typeof API_TOKEN_PERMISSIONS)[number];

/** Human-readable labels for the permission checkboxes. */
export const API_TOKEN_PERMISSION_LABELS: Record<ApiTokenPermission, string> = {
  'session:create': 'セッション作成 (session:create)',
  'session:read': 'セッション読み取り (session:read)',
  'session:update': 'セッション更新 (session:update)',
  'session:delete': 'セッション削除 (session:delete)',
  'session_secret:list': 'セッション内 Secret 一覧 (session_secret:list)',
  'session_secret:create': 'セッション内 Secret 登録 (session_secret:create)',
  'session_secret:reauthorize': 'セッション内 Secret 再認可 (session_secret:reauthorize)',
  'session_profile:read': 'Session Profile 読み取り (session_profile:read)',
  'session_profile:create': 'Session Profile 作成 (session_profile:create)',
  'session_profile:update': 'Session Profile 更新 (session_profile:update)',
  'session_profile:delete': 'Session Profile 削除 (session_profile:delete)',
  'session_profile:rollback': 'Session Profile ロールバック (session_profile:rollback)',
  'session_profile:copy': 'Session Profile コピー (session_profile:copy)',
  'session_profile:transfer': 'Session Profile 所有権移譲 (session_profile:transfer)',
  'session_profile:secret_detach': 'Session Profile Secret 参照解除 (session_profile:secret_detach)',
  'session_share:create': '共有リンク 発行 (session_share:create)',
  'session_share:update': '共有リンク 更新 (session_share:update)',
  'session_share:read': '共有リンク 設定参照 (session_share:read)',
  'session_share:revoke': '共有リンク 取消 (session_share:revoke)',
  'session_share:view': '共有リンク 閲覧 (session_share:view)',
  'session_share:prompt': '共有リンク メッセージ送信 (session_share:prompt)',
  'api_token:issue': 'API トークン 発行 (api_token:issue)',
  'api_token:list': 'API トークン 一覧 (api_token:list)',
  'api_token:read': 'API トークン 参照 (api_token:read)',
  'api_token:revoke': 'API トークン 失効 (api_token:revoke)',
  'addon_catalog:list': 'Addon カタログ一覧 (addon_catalog:list)',
  'addon:execute': 'Addon 実行時検証 (addon:execute)',
  'team_addon:list': 'Addon チーム一覧 (team_addon:list)',
  'team_addon:create': 'Addon チーム登録 (team_addon:create)',
  'team_addon:discover': 'Addon チーム宣言取得 (team_addon:discover)',
  'team_addon:update': 'Addon チーム更新 (team_addon:update)',
  'team_addon:delete': 'Addon チーム削除 (team_addon:delete)',
  'team_addon:approve': 'Addon チーム宣言承認 (team_addon:approve)',
  'system_addon:list': 'Addon システム一覧 (system_addon:list)',
  'system_addon:create': 'Addon システム登録 (system_addon:create)',
  'system_addon:discover': 'Addon システム宣言取得 (system_addon:discover)',
  'system_addon:update': 'Addon システム更新 (system_addon:update)',
  'system_addon:delete': 'Addon システム削除 (system_addon:delete)',
  'system_addon:approve': 'Addon システム宣言承認 (system_addon:approve)',
  'audit_event:list': '監査 一覧 (audit_event:list)',
  'audit_event:read': '監査 API 詳細 (audit_event:read)',
  'audit_event:executor_list': '監査 セッション一覧 (audit_event:executor_list)',
  'audit_event:executor_read': '監査 実行詳細 (audit_event:executor_read)',
  'audit_event:sensitive': '監査 機微情報 (audit_event:sensitive)',
  'audit_event:retention_read': '監査 保持設定参照 (audit_event:retention_read)',
  'audit_event:retention_update': '監査 保持設定変更 (audit_event:retention_update)',
  'codex_auth:config': 'Codex認証 設定参照 (codex_auth:config)',
  'antigravity_auth:config': 'Antigravity認証 設定参照 (antigravity_auth:config)',
  'codex_auth:create': 'Codex認証 開始 (codex_auth:create)',
  'antigravity_auth:create': 'Antigravity認証 開始 (antigravity_auth:create)',
  'codex_auth:read': 'Codex認証 状態取得 (codex_auth:read)',
  'antigravity_auth:read': 'Antigravity認証 状態取得 (antigravity_auth:read)',
  'codex_auth:cancel': 'Codex認証 取消 (codex_auth:cancel)',
  'antigravity_auth:cancel': 'Antigravity認証 取消 (antigravity_auth:cancel)',
  'codex_auth:exchange': 'Codex認証 結果交換 (codex_auth:exchange)',
  'system_settings:read': 'システム設定 参照 (system_settings:read)',
  'system_settings:list_versions': 'システム設定 履歴一覧 (system_settings:list_versions)',
  'system_settings:update': 'システム設定 更新 (system_settings:update)',
  'memory:save': 'Memory 保存 (memory:save)',
  'memory:search': 'Memory 検索 (memory:search)',
  'memory:read': 'Memory 参照 (memory:read)',
  'memory:update': 'Memory 更新 (memory:update)',
  'memory:delete': 'Memory 削除 (memory:delete)',
  'antigravity_auth:input': 'Antigravity認証 入力送信 (antigravity_auth:input)',
  'local_user:create': 'ローカルユーザー 作成 (local_user:create)',
  'local_user:read': 'ローカルユーザー 取得 (local_user:read)',
  'local_user:delete': 'ローカルユーザー 削除 (local_user:delete)',
  'local_user:suspend': 'ローカルユーザー 停止 (local_user:suspend)',
  'local_user:resume': 'ローカルユーザー 再開 (local_user:resume)',
  'local_user:deactivate': 'ローカルユーザー 無効化 (local_user:deactivate)',
  'local_user:token_create': 'ローカルユーザー トークン発行 (local_user:token_create)',
  'local_user:token_list': 'ローカルユーザー トークン一覧 (local_user:token_list)',
  'local_user:token_delete': 'ローカルユーザー トークン取消 (local_user:token_delete)',
  'local_user:list': 'ローカルユーザー 一覧 (local_user:list)',
  'local_user:update': 'ローカルユーザー 更新 (local_user:update)',
  'storage:list': 'Storage 一覧 (storage:list)',
  'storage:read': 'Storage 参照 (storage:read)',
  'storage:create': 'Storage 作成 (storage:create)',
  'storage:update': 'Storage 更新 (storage:update)',
  'team:list': 'チーム一覧 (team:list)',
  'team:read': 'チーム設定の参照 (team:read)',
  'team:create': 'チーム作成 (team:create)',
  'team:rename': 'チーム名変更 (team:rename)',
  'team:delete': 'チーム削除 (team:delete)',
  'team:bind': 'チームの GitHub 連携 (team:bind)',
  'team_membership:read': 'チーム所属の参照 (team_membership:read)',
  'team_membership:sync': 'チーム所属の同期 (team_membership:sync)',
  'team_membership:grant': 'チーム所属の付与 (team_membership:grant)',
  'team_membership:revoke': 'チーム所属の解除 (team_membership:revoke)',
  'team_membership:role': 'チーム所属のロール変更 (team_membership:role)',
  'storage:delete': 'Storage 削除 (storage:delete)',
  'storage:file_list': 'Storage ファイル一覧 (storage:file_list)',
  'storage:file_read': 'Storage ファイル参照 (storage:file_read)',
  'storage:file_put': 'Storage ファイル保存 (storage:file_put)',
  'storage:file_delete': 'Storage ファイル削除 (storage:file_delete)',
  'storage:attach': 'Storage セッション添付 (storage:attach)',
  'settings:list': '設定 一覧 (settings:list)',
  'settings:read': '設定 参照 (settings:read)',
  'settings:write': '設定 保存 (settings:write)',
  'settings:delete': '設定 削除 (settings:delete)',
  'user_file:list': 'ユーザーファイル 一覧 (user_file:list)',
  'user_file:read': 'ユーザーファイル 取得 (user_file:read)',
  'user_file:create': 'ユーザーファイル 作成 (user_file:create)',
  'user_file:update': 'ユーザーファイル 更新 (user_file:update)',
  'user_file:delete': 'ユーザーファイル 削除 (user_file:delete)',
  'user_file:use': 'ユーザーファイル セッション反映 (user_file:use)',
  'workspace:list': 'Workspace 一覧 (workspace:list)',
  'workspace:read': 'Workspace 読み取り (workspace:read)',
  'workspace:create': 'Workspace 作成 (workspace:create)',
  'workspace:import': 'Workspace インポート (workspace:import)',
  'workspace:update': 'Workspace 更新 (workspace:update)',
  'workspace:delete': 'Workspace 削除 (workspace:delete)',
  'workspace:use': 'Workspace セッション起動での使用 (workspace:use)',
  'personal_api_key:read': '個人 API キーの確認 (personal_api_key:read)',
  'personal_api_key:issue': '個人 API キーの発行と取得 (personal_api_key:issue)',
  'personal_api_key:revoke': '個人 API キーの失効 (personal_api_key:revoke)',
  'google_connection:list': 'Google 接続の管理一覧 (google_connection:list)',
  'github_connection:use': 'GitHub 接続の利用 (github_connection:use)',
  'github_connection:list': 'GitHub 接続の管理一覧 (github_connection:list)',
  'google_connection:create': 'Google 接続の作成 (google_connection:create)',
  'github_connection:create': 'GitHub 接続の作成 (github_connection:create)',
  'google_connection:read': 'Google 接続の取得 (google_connection:read)',
  'github_connection:read': 'GitHub 接続の取得 (github_connection:read)',
  'google_connection:update': 'Google 接続の更新 (google_connection:update)',
  'github_connection:update': 'GitHub 接続の更新 (github_connection:update)',
  'google_connection:delete': 'Google 接続の削除 (google_connection:delete)',
  'github_connection:delete': 'GitHub 接続の削除 (github_connection:delete)',
  'google_connection_secret:set': 'Google OAuth シークレットの設定 (google_connection_secret:set)',
  'github_connection_secret:set': 'GitHub OAuth シークレットの設定 (github_connection_secret:set)',
  'google_connection_secret:delete': 'Google OAuth シークレットの削除 (google_connection_secret:delete)',
  'github_connection_secret:delete': 'GitHub OAuth シークレットの削除 (github_connection_secret:delete)',
  'google_connection:test': 'Google OAuth の疎通試験 (google_connection:test)',
  'github_connection:test': 'GitHub OAuth の疎通試験 (github_connection:test)',
  'github_app_private_key:set': 'GitHub GitHub App 秘密鍵の設定 (github_app_private_key:set)',
  'github_app_private_key:delete': 'GitHub GitHub App 秘密鍵の削除 (github_app_private_key:delete)',
  'github_app:test': 'GitHub GitHub App の疎通試験 (github_app:test)',
  'github_principal:delete': 'GitHub Principal の削除 (github_principal:delete)',
  'github_principal:repair': 'GitHub Principal の修復 (github_principal:repair)',
  'credentials:read': '資格情報の登録状況の取得 (credentials:read)',
  'credentials:write': '資格情報の登録・更新 (credentials:write)',
  'credentials:delete': '資格情報の削除 (credentials:delete)',
  'credentials:use': 'セッションでの資格情報の利用 (credentials:use)',
  'credentials:list': '資格情報の一覧 (credentials:list)',
  'settings_secret:list': 'Settings Secret 一覧 (settings_secret:list)',
  'settings_secret:create': 'Settings Secret 作成 (settings_secret:create)',
  'settings_secret:update': 'Settings Secret メタデータ更新 (settings_secret:update)',
  'settings_secret:update_values': 'Settings Secret 値の更新 (settings_secret:update_values)',
  'settings_secret:delete': 'Settings Secret 削除 (settings_secret:delete)',
  'settings_secret:use': 'Settings Secret 利用 (settings_secret:use)',
  'sandbox_domain:read_session': 'セッションの観測ドメイン取得 (sandbox_domain:read_session)',
  'sandbox_domain:read_policy': 'ポリシーの集計ドメイン取得 (sandbox_domain:read_policy)',
  'sandbox_policy:delete': 'Sandbox Policy の削除 (sandbox_policy:delete)',
  'sandbox_policy:transfer': 'Sandbox Policy の所有権移譲 (sandbox_policy:transfer)',
  'sandbox_domain:replace_ignored': '除外ドメインの置換 (sandbox_domain:replace_ignored)',
  'google_connection:list_available': 'Google 利用可能な接続一覧 (google_connection:list_available)',
  'github_connection:list_available': 'GitHub 利用可能な接続一覧 (github_connection:list_available)',
  'google_identity:list': 'Google 本人の Identity 一覧 (google_identity:list)',
  'github_identity:list': 'GitHub 本人の Identity 一覧 (github_identity:list)',
  'google_identity:link': 'Google 本人の Identity リンク (google_identity:link)',
  'github_identity:link': 'GitHub 本人の Identity リンク (github_identity:link)',
  'google_identity:unlink': 'Google 本人の Identity リンク解除 (google_identity:unlink)',
  'github_identity:unlink': 'GitHub 本人の Identity リンク解除 (github_identity:unlink)',
  'admin': '管理者 (admin)',
};

/**
 * Token metadata returned by list / GET / DELETE. Never contains plaintext.
 * Mirrors the OpenAPI `APITokenMetadata` schema: `token_prefix`, `permissions`,
 * `created_by` and `created_at` are required by the contract; they are typed
 * as required here to match the canonical response shape.
 */
export interface ApiToken {
  id: string;
  name: string;
  /** Short, safe prefix of the secret for display, e.g. `ap_user_abc…`. */
  token_prefix: string;
  scope: ApiTokenScope;
  /** Identity the token authenticates as (owner for personal, service account id for team). */
  user_id?: string;
  /** Team ID (populated when scope is 'team'). */
  team_id?: string;
  /** Granted permissions, bounded by the creator's permissions. */
  permissions: string[];
  /** User ID of the token creator. */
  created_by: string;
  created_at: string;
  /** Last update timestamp. */
  updated_at?: string;
  /** ISO 8601 expiry timestamp, or null/undefined for no expiration. */
  expires_at?: string | null;
}

export interface ApiTokenListParams {
  scope: ApiTokenScope;
  team_id?: string;
}

export interface ApiTokenListResponse {
  items: ApiToken[];
}

export interface CreateApiTokenRequest {
  name: string;
  scope: ApiTokenScope;
  team_id?: string;
  permissions?: string[];
  /** ISO 8601 expiry timestamp, or null/omitted for no expiration. */
  expires_at?: string | null;
}

/**
 * Response from POST /api-tokens. Contains the full plaintext token exactly
 * once. The UI must never persist this value (no localStorage, no logs).
 */
export interface CreateApiTokenResponse {
  token: ApiToken;
  /** Plaintext API token. Shown once, then discarded. */
  plaintext_token: string;
}