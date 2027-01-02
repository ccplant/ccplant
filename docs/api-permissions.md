# API 操作と権限の棚卸し

対象は 382a235 の backend。操作から探すときは HTTP パス、権限から探すときは `session:search` のような文字列でページ内検索できる。末尾に権限定数 271 種の索引を置いた。

## まず押さえる対応関係

|操作|主な判定|補足|
|---|---|---|
|POST /start|session:start|対象の個人・チームを確認。指定する workspace、pool、資格情報などの利用条件もある|
|GET /search|session:search|一覧の権限を確認し、返す各セッションも絞り込む|
|DELETE /sessions/:sessionId|session:terminate|通常のユーザー操作。内部 worker は別経路|
|GET /user/info、GET /integrations、POST /integrations/:id/authorization-url|session:read|セッション以外の操作にも旧権限名が残る|
|POST /integrations/:id/revoke|session:create|連携解除にも使われる|
|GET /admin/system-settings|admin と system_settings:read|ルーターとハンドラーで別の条件を確認|
|POST /resources/transfer|対象別に webhook:transfer、slackbot:transfer、sandbox_policy:transfer、プロフィールは session_profile:copy|[実処理](../backend/internal/usecases/resource_transfer/transfer.go)ではプロフィールを複製する。コントローラーの session:create は default 分岐|
|POST /api-tokens|api_token:issue|発行対象の各権限についても[委譲可否](../backend/pkg/auth/api_token_grant.go)を確認|
|GET /sessions/:sessionId/access|直接アクセス可能か、有効な共有モードか|[共有判定](../backend/internal/interfaces/controllers/share_controller.go)を参照|

## 判定を追う順序

1. **付与**　[User.HasPermission](../backend/internal/domain/entities/user.go) は権限群ごとに明示付与、既定値、管理者条件、名前付き API トークンの扱いを切り替える。例えば schedule・webhook・slackbot は通常ユーザーならこの段階を通り、名前付きトークンでは権限リストを照合する。[旧トークンの互換処理](../backend/internal/domain/entities/api_token.go)もある。
2. **リクエスト**　[認証ミドルウェア](../backend/pkg/auth/middleware.go)で実効権限を組み立てる。[AuthenticatedPrincipal.HasPermission](../backend/pkg/auth/authenticated_principal.go) はそのリストとの完全一致を見る。ルート登録時の RequirePermission は AuthService 経由で判定する。
3. **対象と操作**　[sessionGrant](../backend/internal/interfaces/controllers/session_grant.go) などが操作、本人、対象 ID、所有者・チームを照合する。管理用の利用量とダッシュボードは SessionAdministrator も必要。作成・更新時には入力に応じた追加条件があり、例えば [schedule](../backend/internal/modules/schedule/grant.go) で別の pool を指定すると session_pool:use も確認する。
4. **保存・取得**　[KV 認可](../backend/internal/infrastructure/kvstore/authorization.go)では[所有ラベルとスコープ](../backend/internal/infrastructure/kvstore/scope_authorization.go)を照合する。チーム所有を優先する。内部処理、ラベルなし、共有ルート読み取り、基底設定読み取りなどに個別の扱いがある。

## 同じパスで操作が変わるもの

[セッション転送](../backend/internal/interfaces/controllers/session_grant.go) の `/:sessionId/*` では、有効なパスに対して次のように選ぶ。

|メソッドと末尾|権限|
|---|---|
|GET / HEAD status|session:status|
|GET / HEAD messages、session|session:messages|
|GET / HEAD events|session:events|
|GET / HEAD export、export/*|session:export|
|その他の GET / HEAD|session:runtime_read|
|POST message|session:send_message|
|残り|session:runtime_operate|

[ACP](../backend/internal/interfaces/controllers/acp_controller.go) は POST /acp の RPC 名で分岐する。

|操作|権限|
|---|---|
|initialize|session:acp_initialize|
|session/new、list、close、resume、load|順に session:acp_new、session:acp_list、session:acp_close、session:acp_resume、session:acp_load|
|session/prompt、session/cancel（_session/subagent/cancel も同じ）|session:acp_prompt、session:acp_cancel|
|session/set_config_option、gateway_auth 系|session:acp_config|
|_session/async_task/stop|session:acp_stop|
|_session/rename、archive、unarchive|session:annotate|
|_session/batch_get、一覧購読・解除|session:acp_list|
|GET /acp のイベント購読|session:acp_events、一覧側では session:acp_list も確認|

## 自動起動用の内部ロール（棚卸し後に追加）

Schedule、Webhook、SlackBot が署名付き実行トークンで POST /start を呼ぶと、[trigger-executor](../backend/pkg/auth/internal_roles.go) の9権限を付与する。変更箇所は triggerExecutorPermissions。旧 session:read は認可コンテキストで使い、操作判定用の実行主体には残り8権限を渡す。対象チームは署名済みの情報から決まり、各トリガーの実行条件も別途確認する。ユーザー向けロールカタログから内部ロールを参照することはできない。

## API トークンの組み込みロール

[定義](../backend/internal/domain/entities/api_token_roles.go)の各行で `<名前>-viewer` は閲覧列、`<名前>-editor` は両列の和になる。実環境のカタログは GET /api-tokens/roles で確認でき、管理用の GET / PUT /admin/api-token-roles もある。組み込みの別名 session-operator は session 閲覧に create、start、send_message、pause、resume、suspend、restart、restart_status、terminate を追加する。storage-manager と workspace-manager は各権限群全体。

|名前|閲覧|編集で追加|
|---|---|---|
| `session` | `session:events` `session:message_wait` `session:messages` `session:read` `session:search` `session:status` `session:status_stream` `session:status_wait` | `session:acp_cancel` `session:acp_close` `session:acp_events` `session:acp_initialize` `session:acp_list` `session:acp_load` `session:acp_new` `session:acp_prompt` `session:acp_resume` `session:acp_stop` `session:annotate` `session:create` `session:delete` `session:pause` `session:restart` `session:restart_status` `session:resume` `session:send_message` `session:start` `session:suspend` `session:terminate` `session:update` `session:usage_aggregate` `session:usage_dashboard` `session:usage_read` |
| `session-profile` | `session_profile:read` | `session_profile:copy` `session_profile:create` `session_profile:delete` `session_profile:rollback` `session_profile:update` |
| `session-secret` | `session_secret:list` | `session_secret:create` |
| `session-share` | `session_share:read` `session_share:view` | `session_share:create` `session_share:prompt` `session_share:revoke` `session_share:update` |
| `storage` | `storage:file_list` `storage:file_read` `storage:list` `storage:read` | `storage:attach` `storage:create` `storage:delete` `storage:file_delete` `storage:file_put` `storage:update` |
| `workspace` | `workspace:list` `workspace:read` | `workspace:create` `workspace:delete` `workspace:import` `workspace:update` `workspace:use` |
| `user-file` | `user_file:list` `user_file:read` | `user_file:create` `user_file:delete` `user_file:update` `user_file:use` |
| `settings` | `settings:list` `settings:read` | `settings:delete` `settings:write` |
| `settings-secret` | `settings_secret:list` | `settings_secret:create` `settings_secret:delete` `settings_secret:update` `settings_secret:update_values` `settings_secret:use` |
| `system-settings` | `system_settings:list_versions` `system_settings:read` | `system_settings:update` |
| `team` | `team:list` `team:read` | `team:create` `team:delete` `team:rename` |
| `team-membership` | `team_membership:read` | `team_membership:grant` `team_membership:revoke` `team_membership:role` `team_membership:sync` |
| `api-token` | `api_token:list` `api_token:read` | `api_token:issue` `api_token:revoke` |
| `local-user` | `local_user:list` `local_user:read` `local_user:token_list` | `local_user:create` `local_user:deactivate` `local_user:delete` `local_user:resume` `local_user:suspend` `local_user:update` |
| `session-pool` | `session_pool:available` `session_pool:binding_list` `session_pool:capacity` `session_pool:list` `session_pool:supplier_list` | `session_pool:binding_create` `session_pool:binding_delete` `session_pool:binding_update` `session_pool:create` `session_pool:delete` `session_pool:supplier_create` `session_pool:supplier_delete` `session_pool:supplier_update` `session_pool:update` `session_pool:use` |
| `session-manager` | `session_manager:available` `session_manager:list` `session_manager:logs` `session_manager:read` | `session_manager:delete` `session_manager:register` `session_manager:restart` `session_manager:update` `session_manager:upgrade` |
| `session-runner` | `session_runner:list` `session_runner:logs` | `session_runner:delete` |
| `audit-event` | `audit_event:executor_list` `audit_event:executor_read` `audit_event:list` `audit_event:read` `audit_event:retention_read` | `audit_event:retention_update` |
| `addon` | `addon_catalog:list` | `addon:execute` |
| `team-addon` | `team_addon:list` | `team_addon:create` `team_addon:delete` `team_addon:discover` `team_addon:update` |
| `system-addon` | `system_addon:list` | `system_addon:create` `system_addon:delete` `system_addon:discover` `system_addon:update` |
| `schedule` | `schedule:history` `schedule:list` `schedule:read` | `schedule:create` `schedule:create_team` `schedule:delete` `schedule:trigger` `schedule:update` |
| `webhook` | `webhook:list` `webhook:read` | `webhook:create` `webhook:create_team` `webhook:delete` `webhook:execute` `webhook:test` `webhook:update` |
| `slackbot` | `slackbot:list` `slackbot:read` | `slackbot:create` `slackbot:delete` `slackbot:execute` `slackbot:simulate` `slackbot:update` |
| `slack-identity` | `slack_identity:read` | `slack_identity:link` `slack_identity:unlink` |
| `notification` | `notification:history` `notification:list_subscriptions` | `notification:configure` `notification:mark_read` `notification:send` `notification:subscribe` `notification:unsubscribe` |
| `google-connection` | `google_connection:list` `google_connection:list_available` `google_connection:read` | `google_connection:create` `google_connection:delete` `google_connection:test` `google_connection:update` |
| `github-connection` | `github_connection:list` `github_connection:list_available` `github_connection:read` | `github_connection:create` `github_connection:delete` `github_connection:test` `github_connection:update` `github_connection:use` |
| `google-identity` | `google_identity:list` | `google_identity:link` `google_identity:unlink` |
| `github-identity` | `github_identity:list` | `github_identity:link` `github_identity:unlink` |
| `credentials` | `credentials:list` `credentials:read` | `credentials:delete` `credentials:use` `credentials:write` |
| `codex-auth` | `codex_auth:config` `codex_auth:read` | `codex_auth:cancel` `codex_auth:create` `codex_auth:exchange` |
| `antigravity-auth` | `antigravity_auth:config` `antigravity_auth:read` | `antigravity_auth:cancel` `antigravity_auth:create` `antigravity_auth:input` |
| `sandbox-policy` | `sandbox_policy:list` `sandbox_policy:read` | `sandbox_policy:assign` `sandbox_policy:create` `sandbox_policy:delete` `sandbox_policy:update` |
| `sandbox-domain` | `sandbox_domain:read_policy` `sandbox_domain:read_session` | `sandbox_domain:replace_ignored` |

## HTTP 操作別の参照表

[主ルーター](../backend/internal/app/router.go) と下記モジュールの登録箇所を静的に集計した。条件付き登録を含む。リンク先は登録行。登録時の列にはグループ認証も記した。処理側の列はハンドラー内の参照と主要な委譲先の判定を含む。複数記載には対象別の分岐、表示制御、追加条件も含まれ、すべてが一律に必要とは限らない。

「—」はその段階で操作権限を特定していない箇所。匿名での実行可否は示さない。内部サービスの認証、外部からの hook 検証、個々の入力条件の網羅検証は対象外。MCP は各ツールから API に再入する。秘密情報は [旧 session_secret から one_time_secret への変換](../backend/internal/domain/entities/one_time_secret_permissions.go)にも注意。

### [internal/app/router.go](../backend/internal/app/router.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `GET /health` | — | — | [HealthCheck](../backend/internal/app/router.go#L509) |
| `GET /addon-catalog` | `addon_catalog:list` | `addon_catalog:list` `system_addon:delete` `system_addon:update` `team_addon:delete` `team_addon:update` | [List](../backend/internal/app/router.go#L510) |
| `GET /addon-catalog/:name/validate-manifest` | `addon:execute` | `addon:execute` | [ValidateManifest](../backend/internal/app/router.go#L511) |
| `GET /team-addons` | `team_addon:list` | `team_addon:list` | [List](../backend/internal/app/router.go#L512) |
| `POST /team-addons` | `team_addon:create` | `team_addon:create` | [Create](../backend/internal/app/router.go#L513) |
| `POST /team-addons/manifest` | `team_addon:discover` | `team_addon:discover` | [DiscoverManifest](../backend/internal/app/router.go#L514) |
| `PUT /team-addons/:id` | `team_addon:update` | `team_addon:update` | [Update](../backend/internal/app/router.go#L515) |
| `DELETE /team-addons/:id` | `team_addon:delete` | `team_addon:delete` | [Delete](../backend/internal/app/router.go#L516) |
| `GET /admin/system-addons` | `system_addon:list` | `system_addon:list` | [List](../backend/internal/app/router.go#L517) |
| `POST /admin/system-addons` | `system_addon:create` | `system_addon:create` | [Create](../backend/internal/app/router.go#L518) |
| `POST /admin/system-addons/manifest` | `system_addon:discover` | `system_addon:discover` | [DiscoverManifest](../backend/internal/app/router.go#L519) |
| `PUT /admin/system-addons/:name` | `system_addon:update` | `system_addon:update` | [Update](../backend/internal/app/router.go#L520) |
| `DELETE /admin/system-addons/:name` | `system_addon:delete` | `system_addon:delete` | [Delete](../backend/internal/app/router.go#L521) |
| `POST /acp` | — | `session:acp_initialize` `session:acp_list` `session:annotate` | [HandleRPC](../backend/internal/app/router.go#L531) |
| `GET /acp` | — | `session:acp_events` `session:acp_list` | [HandleSessionSSE](../backend/internal/app/router.go#L532) |
| `POST /start` | — | `session:start` | [StartSession](../backend/internal/app/router.go#L543) |
| `GET /search` | — | `session:search` | [SearchSessions](../backend/internal/app/router.go#L544) |
| `POST /internal/usage-events` | — | `session:usage_record` | [Create](../backend/internal/app/router.go#L546) |
| `GET /usage` | — | `session:usage_aggregate` | [Get](../backend/internal/app/router.go#L547) |
| `GET /admin/usage` | — | `session:admin_usage` | [GetAdmin](../backend/internal/app/router.go#L548) |
| `GET /usage/export.parquet` | — | `session:usage_export` | [ExportParquet](../backend/internal/app/router.go#L549) |
| `GET /sessions/:sessionId/usage` | — | `session:usage_read` | [GetSession](../backend/internal/app/router.go#L550) |
| `GET /session-usage/dashboard` | — | `session:usage_dashboard` | [GetDashboard](../backend/internal/app/router.go#L553) |
| `GET /admin/session-usage/dashboard` | — | `session:admin_dashboard` | [GetAdminDashboard](../backend/internal/app/router.go#L554) |
| `PATCH /sessions/:sessionId/annotations` | — | `session:annotate` | [UpdateSessionAnnotations](../backend/internal/app/router.go#L556) |
| `POST /sessions/:sessionId/resume` | — | `session:resume` | [ResumeSession](../backend/internal/app/router.go#L557) |
| `POST /sessions/:sessionId/restart` | — | `session:restart` | [RestartSession](../backend/internal/app/router.go#L558) |
| `GET /sessions/:sessionId/restart` | — | `session:restart_status` | [RestartStatus](../backend/internal/app/router.go#L559) |
| `POST /sessions/:sessionId/pause` | — | `session:pause` | [PauseSession](../backend/internal/app/router.go#L560) |
| `POST /sessions/:sessionId/suspend` | — | `session:suspend` | [SuspendSession](../backend/internal/app/router.go#L561) |
| `POST /sessions/:sessionId/templateize` | — | `workspace:create` | [TemplateizeSession](../backend/internal/app/router.go#L562) |
| `POST /sessions/:sessionId/workspace` | — | `workspace:create` | [SaveSessionAsWorkspace](../backend/internal/app/router.go#L563) |
| `POST /sessions/:sessionId/forks/:forkId/workspace` | — | `workspace:create` | [SaveSessionAsWorkspace](../backend/internal/app/router.go#L564) |
| `POST /workspaces/imports/claude` | — | `workspace:import` | [ImportClaudeWorkspace](../backend/internal/app/router.go#L565) |
| `GET /workspaces` | — | `workspace:list` | [ListWorkspaces](../backend/internal/app/router.go#L566) |
| `GET /workspaces/:workspaceId` | — | `workspace:read` | [GetWorkspace](../backend/internal/app/router.go#L567) |
| `PATCH /workspaces/:workspaceId` | — | `workspace:update` | [UpdateWorkspace](../backend/internal/app/router.go#L568) |
| `DELETE /workspaces/:workspaceId` | — | `workspace:delete` | [DeleteWorkspace](../backend/internal/app/router.go#L569) |
| `GET /session-context-templates` | — | `workspace:list` | [ListSessionContextTemplates](../backend/internal/app/router.go#L570) |
| `GET /session-context-templates/:templateId` | — | `workspace:read` | [GetSessionContextTemplate](../backend/internal/app/router.go#L571) |
| `PATCH /session-context-templates/:templateId` | — | `workspace:update` | [UpdateSessionContextTemplate](../backend/internal/app/router.go#L572) |
| `DELETE /session-context-templates/:templateId` | — | `workspace:delete` | [DeleteSessionContextTemplate](../backend/internal/app/router.go#L573) |
| `DELETE /sessions/:sessionId` | — | `session:terminate` | [DeleteSession](../backend/internal/app/router.go#L574) |
| `GET /sessions/:sessionId/secrets` | `one_time_secret:list` | — | [List](../backend/internal/app/router.go#L576) |
| `POST /sessions/:sessionId/secrets` | `one_time_secret:create` | — | [Create](../backend/internal/app/router.go#L578) |
| `POST /sessions/:sessionId/secrets/:secretId/reauthorize` | `one_time_secret:reauthorize` | — | [Reauthorize](../backend/internal/app/router.go#L580) |
| `GET /internal/session-control/:sessionId/secrets/next` | — | — | [ConsumeNext](../backend/internal/app/router.go#L582) |
| `GET /internal/session-control/:sessionId/secrets/:secretId` | — | — | [Consume](../backend/internal/app/router.go#L583) |
| `GET /internal/session-control/:sessionId/settings-secrets` | — | — | [ListAuthorized](../backend/internal/app/router.go#L584) |
| `GET /internal/session-control/:sessionId/settings-secrets/:secretId` | — | — | [GetAuthorized](../backend/internal/app/router.go#L585) |
| `GET /available-session-pools` | `session_pool:available` | — | [ListAvailablePools](../backend/internal/app/router.go#L588) |
| `POST /internal/session-runners/register` | — | — | [RegisterRunner](../backend/internal/app/router.go#L589) |
| `GET /internal/session-runners/allocations/next` | — | — | [ClaimRunnerAllocation](../backend/internal/app/router.go#L590) |
| `POST /internal/session-runners/allocations/:sessionId/recover` | — | — | [RecoverRunnerAllocation](../backend/internal/app/router.go#L591) |
| `POST /internal/session-runners/allocations/:sessionId/ack` | — | — | [AckRunnerAllocation](../backend/internal/app/router.go#L592) |
| `POST /internal/session-runners/allocations/:sessionId/fail` | — | — | [FailRunnerAllocation](../backend/internal/app/router.go#L593) |
| `POST /internal/session-managers/:id/runners/:runnerId/retire` | — | — | [RetireRunner](../backend/internal/app/router.go#L594) |
| `POST /internal/session-managers/:id/heartbeat` | — | — | [HeartbeatManager](../backend/internal/app/router.go#L595) |
| `GET /internal/session-managers/:id/runtime-profile` | — | — | [GetManagerRuntimeProfile](../backend/internal/app/router.go#L596) |
| `PUT /internal/session-managers/:id/sessions/:sessionId/managed-files` | — | — | [SaveManagerManagedFiles](../backend/internal/app/router.go#L597) |
| `PUT /internal/session-managers/:id/sessions/:sessionId/template-snapshots/:snapshotId` | — | — | [SaveManagerTemplateSnapshot](../backend/internal/app/router.go#L598) |
| `GET /internal/session-managers/:id/sessions/:sessionId/template-snapshots/:snapshotId` | — | — | [LoadManagerTemplateSnapshot](../backend/internal/app/router.go#L599) |
| `GET /internal/session-managers/:id/version` | — | — | [GetManagerVersion](../backend/internal/app/router.go#L600) |
| `GET /sessions/status/stream` | — | `session:status_stream` | [StreamSessionsStatus](../backend/internal/app/router.go#L604) |
| `GET /sessions/status/wait` | — | `session:status_wait` | [WaitSessionsStatus](../backend/internal/app/router.go#L605) |
| `GET /sessions/:sessionId/messages/wait` | — | `session:message_wait` | [WaitSessionMessages](../backend/internal/app/router.go#L607) |
| `GET /sessions/:sessionId/sandbox-domains` | `sandbox_domain:read_session` | — | [GetSessionSandboxDomains](../backend/internal/app/router.go#L609) |
| `POST /resources/transfer` | — | `sandbox_policy:transfer` `session_profile:copy` `session:create` `slackbot:transfer` `webhook:transfer` | [TransferResource](../backend/internal/app/router.go#L615) |
| `POST /resources/*` | `session:create` | transfer のみ TransferResource に委譲 | [func](../backend/internal/app/router.go#L616) |
| `POST /internal/session-provisioners/connect` | — | — | [Connect](../backend/internal/app/router.go#L626) |
| `GET /internal/session-provisioners/:sessionId/provision-requests` | — | — | [GetProvisionRequest](../backend/internal/app/router.go#L627) |
| `POST /internal/session-provisioners/:sessionId/provision-requests/:requestId/status` | — | — | [UpdateProvisionRequestStatus](../backend/internal/app/router.go#L628) |
| `GET /internal/session-allocations/next` | — | — | [GetNextSessionAllocation](../backend/internal/app/router.go#L629) |
| `POST /internal/session-allocations/:sessionId/result` | — | — | [CompleteSessionAllocation](../backend/internal/app/router.go#L630) |
| `PUT /internal/session-state/:sessionId` | — | — | [SaveSessionState](../backend/internal/app/router.go#L631) |
| `POST /internal/session-state/:sessionId/suspend` | — | — | [ScheduleSessionSuspend](../backend/internal/app/router.go#L632) |
| `POST /internal/session-state/:sessionId/terminate` | — | — | [SuspendSessionOnTermination](../backend/internal/app/router.go#L633) |
| `GET /internal/session-state/:sessionId` | — | — | [LoadSessionState](../backend/internal/app/router.go#L634) |
| `POST /internal/session-state/:sessionId/uploads` | — | — | [BeginSessionStateUpload](../backend/internal/app/router.go#L635) |
| `GET /internal/session-state/:sessionId/uploads/:uploadId/parts/:partNumber` | — | — | [PresignSessionStatePart](../backend/internal/app/router.go#L636) |
| `POST /internal/session-state/:sessionId/uploads/:uploadId/complete` | — | — | [CompleteSessionStateUpload](../backend/internal/app/router.go#L637) |
| `DELETE /internal/session-state/:sessionId/uploads/:uploadId` | — | — | [AbortSessionStateUpload](../backend/internal/app/router.go#L638) |
| `GET /internal/session-state/:sessionId/download-url` | — | — | [PresignSessionStateDownload](../backend/internal/app/router.go#L639) |
| `POST /internal/worker/sessions/:sessionId` | `worker` | — | [RejectUnboundSessionMutation](../backend/internal/app/router.go#L644) |
| `GET /internal/worker/sessions` | `worker` | — | [ListSessions](../backend/internal/app/router.go#L645) |
| `DELETE /internal/worker/sessions/:sessionId` | `worker` | — | [DeleteSession](../backend/internal/app/router.go#L646) |
| `POST /internal/worker/sessions/:sessionId/messages` | `worker` | — | [RejectUnboundSessionMutation](../backend/internal/app/router.go#L647) |
| `POST /internal/worker/sessions/:sessionId/stop` | `worker` | — | [RejectUnboundSessionMutation](../backend/internal/app/router.go#L648) |
| `GET /internal/worker/stock` | `worker` | — | [Stock](../backend/internal/app/router.go#L649) |
| `POST /internal/worker/stock` | `worker` | — | [Stock](../backend/internal/app/router.go#L650) |
| `DELETE /internal/worker/stock` | `worker` | — | [Stock](../backend/internal/app/router.go#L651) |
| `POST /internal/worker/leases/:leaseName` | `worker` | — | [Lease](../backend/internal/app/router.go#L652) |
| `POST /internal/worker/schedules/claim-due` | `worker` | — | [ClaimDueSchedules](../backend/internal/app/router.go#L653) |
| `POST /internal/worker/schedules/:id/finalize` | `worker` | — | [FinalizeSchedule](../backend/internal/app/router.go#L654) |
| `POST /internal/worker/session-ttl-deletions/execute` | `worker` | — | [ExecuteSessionTTLDeletions](../backend/internal/app/router.go#L655) |
| `POST /internal/worker/github-broker/cleanup` | `worker` | — | [CleanupBrokerLeases](../backend/internal/app/router.go#L657) |
| `GET /internal/worker/slackbots` | `worker` | — | [ListSlackBots](../backend/internal/app/router.go#L659) |
| `GET /internal/worker/slackbots/:id/credentials` | `worker` | — | [GetSlackBotCredentials](../backend/internal/app/router.go#L660) |
| `GET /internal/slack-worker/slackbots` | `slackWorker` | — | [ListSlackBots](../backend/internal/app/router.go#L664) |
| `POST /internal/slack-worker/managed-workspace` | `slackWorker` | — | [RegisterManagedSlackWorkspace](../backend/internal/app/router.go#L665) |
| `GET /internal/slack-worker/slackbots/:id/credentials` | `slackWorker` | — | [GetSlackBotCredentials](../backend/internal/app/router.go#L666) |
| `POST /internal/slack-worker/slack-identities/complete` | `slackWorker` | — | [SlackCompleteIdentity](../backend/internal/app/router.go#L667) |
| `GET /internal/slack-worker/slack-home/resolve` | `slackWorker` | — | [SlackResolveHome](../backend/internal/app/router.go#L668) |
| `GET /internal/slack-worker/sessions` | `slackWorker` | — | [SlackListSessions](../backend/internal/app/router.go#L669) |
| `GET /internal/slack-worker/attachable-sessions` | `slackWorker` | — | [SlackListAttachableSessions](../backend/internal/app/router.go#L670) |
| `POST /internal/slack-worker/sessions/:sessionId` | `slackWorker` | — | [SlackCreateSession](../backend/internal/app/router.go#L671) |
| `POST /internal/slack-worker/sessions/:sessionId/attach` | `slackWorker` | — | [SlackAttachSession](../backend/internal/app/router.go#L672) |
| `POST /internal/slack-worker/sessions/:sessionId/messages` | `slackWorker` | — | [SlackSendMessage](../backend/internal/app/router.go#L673) |
| `POST /internal/slack-worker/sessions/:sessionId/stop` | `slackWorker` | — | [SlackStopAgent](../backend/internal/app/router.go#L674) |
| `POST /internal/slack-worker/sessions/:sessionId/deliveries/agent` | `slackWorker` | — | [SlackEnqueueAgentDelivery](../backend/internal/app/router.go#L675) |
| `POST /internal/slack-worker/sessions/:sessionId/deliveries/slack` | `slackWorker` | — | [SlackEnqueueSlackDelivery](../backend/internal/app/router.go#L676) |
| `POST /internal/slack-worker/deliveries/claim` | `slackWorker` | — | [SlackClaimDelivery](../backend/internal/app/router.go#L677) |
| `POST /internal/slack-worker/deliveries/:deliveryId/dispatch` | `slackWorker` | — | [SlackDispatchDelivery](../backend/internal/app/router.go#L678) |
| `GET /internal/slack-worker/deliveries` | `slackWorker` | — | [SlackGetDeliveryTrace](../backend/internal/app/router.go#L679) |
| `GET /internal/slack-worker/deliveries/:deliveryId` | `slackWorker` | — | [SlackGetDelivery](../backend/internal/app/router.go#L680) |
| `POST /internal/slack-worker/deliveries/:deliveryId/complete` | `slackWorker` | — | [SlackCompleteDelivery](../backend/internal/app/router.go#L681) |
| `POST /internal/slack-worker/deliveries/:deliveryId/retry` | `slackWorker` | — | [SlackRetryDelivery](../backend/internal/app/router.go#L682) |
| `POST /internal/slack-worker/deliveries/:deliveryId/fail` | `slackWorker` | — | [SlackFailDelivery](../backend/internal/app/router.go#L683) |
| `POST /internal/slack-worker/leases/:leaseName` | `slackWorker` | — | [SlackLease](../backend/internal/app/router.go#L684) |
| `GET /internal/slack-worker/sessions/:sessionId/events` | `slackWorker` | ValidateSlackRelay | [func](../backend/internal/app/router.go#L685) |
| `GET /internal/session-control/:sessionId/commands` | — | — | [WaitCommands](../backend/internal/app/router.go#L694) |
| `POST /internal/session-control/:sessionId/events` | — | — | [AppendEvents](../backend/internal/app/router.go#L695) |
| `GET /sessions/:sessionId/control/events/wait` | — | `session:control_events` | [WaitEvents](../backend/internal/app/router.go#L699) |
| `GET /internal/external-session-manager/control/commands` | — | — | [WaitCommands](../backend/internal/app/router.go#L702) |
| `POST /internal/external-session-manager/control/frames` | — | — | [AppendFrames](../backend/internal/app/router.go#L703) |
| `GET /internal/external-session-managers/:managerId/control/commands` | — | — | [WaitCommands](../backend/internal/app/router.go#L705) |
| `POST /internal/external-session-managers/:managerId/control/frames` | — | — | [AppendFrames](../backend/internal/app/router.go#L707) |
| `POST /internal/session-runtime/:sessionId/slack/api/chat.postMessage` | — | [ランタイム認証](../backend/internal/interfaces/controllers/slack_posting_controller.go#L198) | [Post](../backend/internal/app/router.go#L711) |
| `GET/POST /internal/session-runtime/:sessionId/slack/api/:method` | — | [ランタイム認証](../backend/internal/interfaces/controllers/slack_posting_controller.go#L198) | [Proxy](../backend/internal/app/router.go#L712) |
| `GET /internal/session-runtime/:sessionId/slack/deliveries/:deliveryId` | — | [ランタイム認証](../backend/internal/interfaces/controllers/slack_posting_controller.go#L198) | [Get](../backend/internal/app/router.go#L713) |
| `GET /internal/session-runtime/:sessionId/requests` | — | — | [WaitRequests](../backend/internal/app/router.go#L716) |
| `POST /internal/session-runtime/:sessionId/frames` | — | — | [AppendFrames](../backend/internal/app/router.go#L717) |
| `POST /internal/session-runtime/:sessionId/status` | — | — | [UpdateStatus](../backend/internal/app/router.go#L718) |
| `POST /internal/session-runtime/:sessionId/checkpoint` | — | — | [Checkpoint](../backend/internal/app/router.go#L719) |
| `POST /sessions/:sessionId/share` | — | `session_share:create` `session_share:update` | [CreateShare](../backend/internal/app/router.go#L726) |
| `GET /sessions/:sessionId/access` | — | — | [Access](../backend/internal/app/router.go#L727) |
| `GET /sessions/:sessionId/share` | — | `session_share:read` | [GetShare](../backend/internal/app/router.go#L728) |
| `DELETE /sessions/:sessionId/share` | — | `session_share:revoke` | [DeleteShare](../backend/internal/app/router.go#L729) |
| `Any /s/:shareToken/*` | — | — | [RouteToSharedSession](../backend/internal/app/router.go#L739) |
| `Any /:sessionId/*` | — | `runtimeOperation` | [func](../backend/internal/app/router.go#L763) |
| `GET /user/info` | `session:read` | — | [GetUserInfo](../backend/internal/app/router.go#L788) |
| `GET /teams` | — | `team:list` | [List](../backend/internal/app/router.go#L789) |
| `POST /teams` | — | `team:create` | [Create](../backend/internal/app/router.go#L790) |
| `PATCH /teams/:team` | — | `team:rename` | [Rename](../backend/internal/app/router.go#L791) |
| `DELETE /teams/:team` | — | `team:delete` | [Delete](../backend/internal/app/router.go#L792) |
| `GET /teams/:team/config` | — | `team:read` | [Get](../backend/internal/app/router.go#L793) |
| `PUT /teams/:team/config` | — | `team:bind` | [Update](../backend/internal/app/router.go#L794) |
| `GET /teams/:team/members` | — | `team_membership:read` | [Get](../backend/internal/app/router.go#L796) |
| `POST /teams/:team/members/sync` | — | `team_membership:sync` | [Sync](../backend/internal/app/router.go#L797) |
| `POST /teams/:team/members` | — | `team_membership:grant` | [Add](../backend/internal/app/router.go#L798) |
| `PATCH /teams/:team/members/:principal` | — | `team_membership:role` | [UpdateRole](../backend/internal/app/router.go#L799) |
| `DELETE /teams/:team/members/:principal` | — | `team_membership:revoke` | [Remove](../backend/internal/app/router.go#L800) |
| `POST /notification/subscribe` | `notification:subscribe` | — | [Subscribe](../backend/internal/app/router.go#L808) |
| `GET /notification/subscribe` | `notification:list_subscriptions` | — | [GetSubscriptions](../backend/internal/app/router.go#L809) |
| `DELETE /notification/subscribe` | `notification:unsubscribe` | — | [DeleteSubscription](../backend/internal/app/router.go#L810) |
| `POST /notifications/webhook` | `notification:webhook` | — | [Webhook](../backend/internal/app/router.go#L813) |
| `GET /notifications/history` | `notification:history` | — | [GetHistory](../backend/internal/app/router.go#L814) |
| `POST /notifications/send` | `notification:send` | — | [SendNotification](../backend/internal/app/router.go#L815) |
| `POST /notifications/history/:id/read` | `notification:mark_read` | — | [MarkRead](../backend/internal/app/router.go#L816) |
| `GET /settings/managers` | — | `session_manager:available` `settings:list` | [GetAvailableManagers](../backend/internal/app/router.go#L825) |
| `GET /settings/:name/secrets` | — | `settings_secret:list` | [ListSecrets](../backend/internal/app/router.go#L826) |
| `POST /settings/:name/secrets` | — | `settings_secret:create` | [CreateSecret](../backend/internal/app/router.go#L827) |
| `PATCH /settings/:name/secrets/:secretId` | — | `settings_secret:update` | [UpdateSecret](../backend/internal/app/router.go#L828) |
| `PUT /settings/:name/secrets/:secretId/values` | — | `settings_secret:update_values` | [UpdateSecretValues](../backend/internal/app/router.go#L829) |
| `PATCH /settings/:name/secrets/:secretId/values` | — | `settings_secret:update_values` | [PatchSecretValues](../backend/internal/app/router.go#L830) |
| `DELETE /settings/:name/secrets/:secretId` | — | `settings_secret:delete` | [DeleteSecret](../backend/internal/app/router.go#L831) |
| `GET /settings/:name` | — | `settings:read` | [GetSettings](../backend/internal/app/router.go#L832) |
| `PUT /settings/:name` | — | `settings:write` `settings_secret:use` | [UpdateSettings](../backend/internal/app/router.go#L833) |
| `GET /settings/:name/slack-identity` | — | `slack_identity:read` | [GetSlackIdentity](../backend/internal/app/router.go#L834) |
| `PUT /settings/:name/slack-identity` | — | `slack_identity:link` | [PutSlackIdentity](../backend/internal/app/router.go#L835) |
| `POST /settings/:name/slack-identity/challenge` | — | `slack_identity:link` | [BeginSlackIdentityChallenge](../backend/internal/app/router.go#L836) |
| `DELETE /settings/:name/slack-identity` | — | `slack_identity:unlink` | [ClearSlackIdentity](../backend/internal/app/router.go#L837) |
| `DELETE /settings/:name` | — | `settings:delete` | [DeleteSettings](../backend/internal/app/router.go#L838) |
| `GET /admin/system-settings` | `admin` | `system_settings:read` | [Get](../backend/internal/app/router.go#L846) |
| `GET /admin/system-settings/versions` | `admin` | `system_settings:list_versions` | [ListVersions](../backend/internal/app/router.go#L847) |
| `PUT /admin/system-settings` | `admin` | `system_settings:update` | [Put](../backend/internal/app/router.go#L848) |
| `POST /admin/users` | `admin` | `local_user:create` | [Create](../backend/internal/app/router.go#L853) |
| `GET /admin/users` | `admin` | `local_user:list` | [List](../backend/internal/app/router.go#L854) |
| `PUT /admin/users/:id` | `admin` | `local_user:update` | [Update](../backend/internal/app/router.go#L855) |
| `GET /admin/users/:id` | `admin` | `local_user:read` | [Get](../backend/internal/app/router.go#L856) |
| `DELETE /admin/users/:id` | `admin` | `local_user:delete` | [Delete](../backend/internal/app/router.go#L857) |
| `PUT /admin/users/:id/status` | `admin` | `local_user:suspend` `local_user:resume` `local_user:deactivate` | [TransitionStatus](../backend/internal/app/router.go#L858) |
| `POST /admin/users/:id/api-tokens` | `admin` | `local_user:token_create` | [CreateToken](../backend/internal/app/router.go#L859) |
| `GET /admin/users/:id/api-tokens` | `admin` | `local_user:token_list` | [ListTokens](../backend/internal/app/router.go#L860) |
| `DELETE /admin/users/:id/api-tokens/:tokenId` | `admin` | `local_user:token_delete` | [DeleteToken](../backend/internal/app/router.go#L861) |
| `GET /github-connections/login-options` | — | — | [ListLoginOptions](../backend/internal/app/router.go#L865) |
| `POST /github-connections/login` | — | — | [StartLogin](../backend/internal/app/router.go#L866) |
| `GET /admin/github-connections` | `github_connection:list` | `github_connection:list` | [List](../backend/internal/app/router.go#L867) |
| `POST /admin/github-connections` | `github_connection:create` | `github_connection:create` | [Create](../backend/internal/app/router.go#L868) |
| `GET /admin/github-connections/:id` | `github_connection:read` | `github_connection:read` | [Get](../backend/internal/app/router.go#L869) |
| `PATCH /admin/github-connections/:id` | `github_connection:update` | `github_connection:update` | [Update](../backend/internal/app/router.go#L870) |
| `DELETE /admin/github-connections/:id` | `github_connection:delete` | `github_connection:delete` | [Delete](../backend/internal/app/router.go#L871) |
| `PUT /admin/github-connections/:id/secret` | `github_connection_secret:set` | `github_connection_secret:set` | [UpdateSecret](../backend/internal/app/router.go#L872) |
| `DELETE /admin/github-connections/:id/secret` | `github_connection_secret:delete` | `github_connection_secret:delete` | [DeleteSecret](../backend/internal/app/router.go#L873) |
| `POST /admin/github-connections/:id/test` | `github_connection:test` | `github_connection:test` | [Test](../backend/internal/app/router.go#L874) |
| `PUT /admin/github-connections/:id/github-app/private-key` | `github_app_private_key:set` | `github_app_private_key:set` | [UpdateGitHubAppPrivateKey](../backend/internal/app/router.go#L875) |
| `DELETE /admin/github-connections/:id/github-app/private-key` | `github_app_private_key:delete` | `github_app_private_key:delete` | [DeleteGitHubAppPrivateKey](../backend/internal/app/router.go#L876) |
| `POST /admin/github-connections/:id/github-app/test` | `github_app:test` | `github_app:test` | [TestGitHubApp](../backend/internal/app/router.go#L877) |
| `DELETE /admin/principals/:principalId` | `github_principal:delete` | `github_principal:delete` | [DeletePrincipal](../backend/internal/app/router.go#L878) |
| `POST /admin/principals/:principalId/repair` | `github_principal:repair` | `github_principal:repair` | [RepairPrincipal](../backend/internal/app/router.go#L879) |
| `GET /internal/sessions/:sessionId/github-credentials` | — | — | [BrokerCredentials](../backend/internal/app/router.go#L880) |
| `GET /github-connections` | `github_connection:list_available` | `github_connection:list_available` | [ListAvailable](../backend/internal/app/router.go#L881) |
| `GET /users/me/github-identities` | `github_identity:list` | `github_identity:list` | [ListIdentities](../backend/internal/app/router.go#L882) |
| `POST /users/me/github-identities/link` | `github_identity:link` | `github_identity:link` | [StartLink](../backend/internal/app/router.go#L883) |
| `DELETE /users/me/github-identities/:identity_id` | `github_identity:unlink` | `github_identity:unlink` | [Unlink](../backend/internal/app/router.go#L884) |
| `GET /google-connections/login-options` | — | — | [ListLoginOptions](../backend/internal/app/router.go#L888) |
| `POST /google-connections/login` | — | — | [StartLogin](../backend/internal/app/router.go#L889) |
| `GET /admin/google-connections` | `google_connection:list` | — | [List](../backend/internal/app/router.go#L890) |
| `POST /admin/google-connections` | `google_connection:create` | — | [Create](../backend/internal/app/router.go#L891) |
| `GET /admin/google-connections/:id` | `google_connection:read` | — | [Get](../backend/internal/app/router.go#L892) |
| `PATCH /admin/google-connections/:id` | `google_connection:update` | — | [Update](../backend/internal/app/router.go#L893) |
| `DELETE /admin/google-connections/:id` | `google_connection:delete` | — | [Delete](../backend/internal/app/router.go#L894) |
| `PUT /admin/google-connections/:id/secret` | `google_connection_secret:set` | — | [UpdateSecret](../backend/internal/app/router.go#L895) |
| `DELETE /admin/google-connections/:id/secret` | `google_connection_secret:delete` | — | [DeleteSecret](../backend/internal/app/router.go#L896) |
| `POST /admin/google-connections/:id/test` | `google_connection:test` | — | [Test](../backend/internal/app/router.go#L897) |
| `GET /google-connections` | `google_connection:list_available` | — | [ListAvailable](../backend/internal/app/router.go#L898) |
| `GET /users/me/google-identities` | `google_identity:list` | `google_identity:list` | [ListIdentities](../backend/internal/app/router.go#L899) |
| `POST /users/me/google-identities/link` | `google_identity:link` | `google_identity:link` | [StartLink](../backend/internal/app/router.go#L900) |
| `DELETE /users/me/google-identities/:identity_id` | `google_identity:unlink` | `google_identity:unlink` | [Unlink](../backend/internal/app/router.go#L901) |
| `POST /session-managers/registration-tokens` | `session_manager:register` | `session_manager:register` | [IssueManagerRegistrationToken](../backend/internal/app/router.go#L904) |
| `POST /session-managers/enroll` | — | — | [EnrollManager](../backend/internal/app/router.go#L905) |
| `GET /session-managers` | `session_manager:list` | `session_manager:list` | [ListOwnedManagers](../backend/internal/app/router.go#L906) |
| `GET /session-managers/:id/logs` | `session_manager:logs` | `session_manager:logs` | [GetManagerLogs](../backend/internal/app/router.go#L907) |
| `POST /session-managers/:id/restart` | `session_manager:restart` | — | [RestartManager](../backend/internal/app/router.go#L908) |
| `POST /session-managers/:id/upgrade` | `session_manager:upgrade` | — | [UpgradeManager](../backend/internal/app/router.go#L909) |
| `GET /session-pools/status` | `session_pool:capacity` | — | [ListManageablePoolStatus](../backend/internal/app/router.go#L910) |
| `GET /session-runners/:id/logs` | — | `session_runner:logs` | [GetRunnerLogs](../backend/internal/app/router.go#L911) |
| `GET /admin/session-runners` | — | `session_runner:list` | [ListAdminRunners](../backend/internal/app/router.go#L912) |
| `GET /admin/session-managers/:id/logs` | `session_manager:admin_logs` | `session_manager:admin_logs` | [GetAdminManagerLogs](../backend/internal/app/router.go#L913) |
| `GET /admin/session-runners/:id/logs` | — | `session_runner:admin_logs` | [GetAdminRunnerLogs](../backend/internal/app/router.go#L914) |
| `DELETE /admin/session-runners/:id` | — | `session_runner:delete` | [DeleteAdminRunner](../backend/internal/app/router.go#L915) |
| `GET /session-managers/:id` | `session_manager:read` | `session_manager:read` | [GetOwnedManager](../backend/internal/app/router.go#L916) |
| `PATCH /session-managers/:id` | `session_manager:update` | `session_manager:update` | [PatchOwnedManager](../backend/internal/app/router.go#L917) |
| `DELETE /session-managers/:id` | `session_manager:delete` | `session_manager:delete` | [DeleteOwnedManager](../backend/internal/app/router.go#L918) |
| `POST /session-managers/:id/registration-token` | `session_manager:rotate` | `session_manager:rotate` | [RotateManagerRegistrationToken](../backend/internal/app/router.go#L919) |
| `POST /session-pools` | `session_pool:create` | — | [CreateLogicalPool](../backend/internal/app/router.go#L920) |
| `GET /session-pools` | `session_pool:list` | — | [ListPools](../backend/internal/app/router.go#L921) |
| `PATCH /session-pools/:pool` | `session_pool:update` | — | [PatchLogicalPool](../backend/internal/app/router.go#L922) |
| `DELETE /session-pools/:pool` | `session_pool:delete` | — | [DeleteLogicalPool](../backend/internal/app/router.go#L923) |
| `POST /session-pools/:pool/bindings` | `session_pool:binding_create` | — | [CreateBinding](../backend/internal/app/router.go#L924) |
| `GET /session-pools/:pool/bindings` | `session_pool:binding_list` | — | [ListBindings](../backend/internal/app/router.go#L925) |
| `PATCH /session-pools/:pool/bindings/:bindingId` | `session_pool:binding_update` | — | [PatchBinding](../backend/internal/app/router.go#L926) |
| `DELETE /session-pools/:pool/bindings/:bindingId` | `session_pool:binding_delete` | — | [DeleteBinding](../backend/internal/app/router.go#L927) |
| `POST /session-pools/:pool/suppliers/:id` | `session_pool:supplier_create` | — | [CreatePoolSupplier](../backend/internal/app/router.go#L928) |
| `GET /session-pools/:pool/suppliers` | `session_pool:supplier_list` | — | [ListPoolSuppliers](../backend/internal/app/router.go#L929) |
| `PATCH /session-pools/:pool/suppliers/:id` | `session_pool:supplier_update` | — | [PatchPoolSupplier](../backend/internal/app/router.go#L930) |
| `DELETE /session-pools/:pool/suppliers/:id` | `session_pool:supplier_delete` | — | [DeletePoolSupplier](../backend/internal/app/router.go#L931) |
| `GET /integrations` | `session:read` | — | [GetIntegrations](../backend/internal/app/router.go#L936) |
| `POST /integrations/:id/authorization-url` | `session:read` | — | [CreateAuthorizationURL](../backend/internal/app/router.go#L937) |
| `POST /integrations/:id/revoke` | `session:create` | — | [RevokeIntegration](../backend/internal/app/router.go#L938) |
| `GET /integrations/google-oauth/status` | `session:read` | — | [GetStatus](../backend/internal/app/router.go#L939) |
| `GET /credentials/:name` | `credentials:read` | `credentials:read` | [GetCredentials](../backend/internal/app/router.go#L946) |
| `PUT /credentials/:name` | `credentials:write` | `credentials:write` | [UploadCredentials](../backend/internal/app/router.go#L947) |
| `DELETE /credentials/:name` | `credentials:delete` | `credentials:delete` | [DeleteCredentials](../backend/internal/app/router.go#L948) |
| `GET /codex/device-auth/config` | — | `codex_auth:config` | [GetConfig](../backend/internal/app/router.go#L957) |
| `POST /codex/device-auth` | — | `codex_auth:cancel` `codex_auth:create` | [StartDeviceAuth](../backend/internal/app/router.go#L958) |
| `POST /codex/device-auth/token` | — | `codex_auth:exchange` | [PollDeviceAuth](../backend/internal/app/router.go#L959) |
| `GET /codex/device-auth/:attemptId` | — | `codex_auth:read` | [GetAttempt](../backend/internal/app/router.go#L960) |
| `DELETE /codex/device-auth/:attemptId` | — | `codex_auth:cancel` | [CancelAttempt](../backend/internal/app/router.go#L961) |
| `POST /internal/codex-device-auth/:attemptId/challenge` | — | — | [ReportChallenge](../backend/internal/app/router.go#L962) |
| `POST /internal/codex-device-auth/:attemptId/result` | — | — | [ReportResult](../backend/internal/app/router.go#L963) |
| `GET /antigravity/auth/config` | — | `antigravity_auth:config` | [GetConfig](../backend/internal/app/router.go#L967) |
| `POST /antigravity/auth/sso` | — | `antigravity_auth:create` | [StartSSO](../backend/internal/app/router.go#L968) |
| `GET /antigravity/auth/:attemptId` | — | `antigravity_auth:read` | [GetAttempt](../backend/internal/app/router.go#L969) |
| `POST /antigravity/auth/:attemptId/input` | — | `antigravity_auth:input` | [SubmitInput](../backend/internal/app/router.go#L970) |
| `DELETE /antigravity/auth/:attemptId` | — | `antigravity_auth:cancel` | [CancelAttempt](../backend/internal/app/router.go#L971) |
| `POST /internal/antigravity-auth/:attemptId/challenge` | — | — | [ReportChallenge](../backend/internal/app/router.go#L972) |
| `GET /internal/antigravity-auth/:attemptId/input` | — | — | [WorkerInput](../backend/internal/app/router.go#L973) |
| `POST /internal/antigravity-auth/:attemptId/result` | — | — | [ReportResult](../backend/internal/app/router.go#L974) |
| `GET /api-tokens` | — | `api_token:list` | [List](../backend/internal/app/router.go#L981) |
| `POST /api-tokens` | — | `api_token:issue` | [Create](../backend/internal/app/router.go#L982) |
| `GET /api-tokens/roles` | — | — | [ListRoles](../backend/internal/app/router.go#L983) |
| `GET /admin/api-token-roles` | `admin` | `system_settings:read` | [GetRoleCatalog](../backend/internal/app/router.go#L986) |
| `PUT /admin/api-token-roles` | `admin` | `system_settings:update` | [PutRoleCatalog](../backend/internal/app/router.go#L987) |
| `GET /api-tokens/:tokenId` | — | `api_token:read` | [Get](../backend/internal/app/router.go#L989) |
| `DELETE /api-tokens/:tokenId` | — | `api_token:revoke` | [Delete](../backend/internal/app/router.go#L990) |
| `POST /sandbox-policies` | `sandbox_policy:create` | — | [CreateSandboxPolicy](../backend/internal/app/router.go#L999) |
| `GET /sandbox-policies` | `sandbox_policy:list` | `sandbox_policy:list` | [ListSandboxPolicies](../backend/internal/app/router.go#L1000) |
| `GET /sandbox-policies/:id` | `sandbox_policy:read` | — | [GetSandboxPolicy](../backend/internal/app/router.go#L1001) |
| `GET /sandbox-policies/:id/domains` | `sandbox_domain:read_policy` | — | [GetSandboxPolicyDomains](../backend/internal/app/router.go#L1002) |
| `PUT /sandbox-policies/:id/domains/ignored` | `sandbox_domain:replace_ignored` | — | [UpdateIgnoredDomains](../backend/internal/app/router.go#L1003) |
| `PUT /sandbox-policies/:id` | `sandbox_policy:update` | — | [UpdateSandboxPolicy](../backend/internal/app/router.go#L1004) |
| `DELETE /sandbox-policies/:id` | `sandbox_policy:delete` | — | [DeleteSandboxPolicy](../backend/internal/app/router.go#L1005) |
| `POST /storages` | `storage:create` | — | [Create](../backend/internal/app/router.go#L1013) |
| `GET /storages` | `storage:list` | — | [List](../backend/internal/app/router.go#L1014) |
| `GET /storages/:id` | `storage:read` | — | [Get](../backend/internal/app/router.go#L1015) |
| `PATCH /storages/:id` | `storage:update` | — | [Update](../backend/internal/app/router.go#L1016) |
| `DELETE /storages/:id` | `storage:delete` | — | [Delete](../backend/internal/app/router.go#L1017) |
| `GET /storages/:id/files` | `storage:file_list` | — | [ListFiles](../backend/internal/app/router.go#L1018) |
| `PUT /storages/:id/files/*` | `storage:file_put` | — | [PutFile](../backend/internal/app/router.go#L1019) |
| `GET /storages/:id/files/*` | `storage:file_read` | — | [GetFile](../backend/internal/app/router.go#L1020) |
| `DELETE /storages/:id/files/*` | `storage:file_delete` | — | [DeleteFile](../backend/internal/app/router.go#L1021) |
| `POST /files` | `user_file:create` | — | [CreateFile](../backend/internal/app/router.go#L1028) |
| `GET /files` | `user_file:list` | — | [ListFiles](../backend/internal/app/router.go#L1029) |
| `GET /files/:fileId` | `user_file:read` | — | [GetFile](../backend/internal/app/router.go#L1030) |
| `PUT /files/:fileId` | `user_file:update` | — | [UpdateFile](../backend/internal/app/router.go#L1031) |
| `DELETE /files/:fileId` | `user_file:delete` | — | [DeleteFile](../backend/internal/app/router.go#L1032) |
| `POST /session-profiles` | — | `session_profile:create` | [CreateSessionProfile](../backend/internal/app/router.go#L1041) |
| `GET /session-profiles` | `session_profile:read` | — | [ListSessionProfiles](../backend/internal/app/router.go#L1042) |
| `POST /session-profiles/preview` | `session_profile:read` | — | [PreviewSessionProfile](../backend/internal/app/router.go#L1043) |
| `GET /session-profiles/:id` | `session_profile:read` | — | [GetSessionProfile](../backend/internal/app/router.go#L1044) |
| `GET /session-profiles/:id/versions` | `session_profile:read` | — | [ListSessionProfileVersions](../backend/internal/app/router.go#L1045) |
| `POST /session-profiles/:id/rollback` | — | `session_profile:rollback` | [RollbackSessionProfile](../backend/internal/app/router.go#L1046) |
| `POST /session-profiles/:id/migrate-inputs` | `session_profile:read` | `session_profile:update` `settings_secret:create` `settings_secret:use` | [MigrateInputs](../backend/internal/app/router.go#L1047) |
| `PUT /session-profiles/:id` | — | `session_profile:update` | [UpdateSessionProfile](../backend/internal/app/router.go#L1048) |
| `DELETE /session-profiles/:id` | — | `session_profile:delete` | [DeleteSessionProfile](../backend/internal/app/router.go#L1049) |

### [internal/modules/schedule/handlers.go](../backend/internal/modules/schedule/handlers.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `POST /schedules` | — | `schedule:create` `schedule:create_team` | [CreateSchedule](../backend/internal/modules/schedule/handlers.go#L98) |
| `GET /schedules` | — | `schedule:list` | [ListSchedules](../backend/internal/modules/schedule/handlers.go#L99) |
| `GET /schedules/:id` | — | `schedule:read` | [GetSchedule](../backend/internal/modules/schedule/handlers.go#L100) |
| `PUT /schedules/:id` | — | `schedule:update` | [UpdateSchedule](../backend/internal/modules/schedule/handlers.go#L101) |
| `DELETE /schedules/:id` | — | `schedule:delete` | [DeleteSchedule](../backend/internal/modules/schedule/handlers.go#L102) |
| `POST /schedules/:id/trigger` | — | `schedule:trigger` | [TriggerSchedule](../backend/internal/modules/schedule/handlers.go#L103) |

### [internal/modules/sessionmanager/handlers.go](../backend/internal/modules/sessionmanager/handlers.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `POST /api/v1/sessions` | `HMAC` | — | [CreateSession](../backend/internal/modules/sessionmanager/handlers.go#L105) |
| `GET /api/v1/sessions` | `HMAC` | — | [ListSessions](../backend/internal/modules/sessionmanager/handlers.go#L106) |
| `GET /api/v1/sessions/:sessionId` | `HMAC` | — | [GetSession](../backend/internal/modules/sessionmanager/handlers.go#L107) |
| `POST /api/v1/sessions/:sessionId/resume` | `HMAC` | — | [ResumeSession](../backend/internal/modules/sessionmanager/handlers.go#L108) |
| `POST /api/v1/sessions/:sessionId/suspend` | `HMAC` | — | [SuspendSession](../backend/internal/modules/sessionmanager/handlers.go#L109) |
| `POST /api/v1/sessions/:sessionId/context-snapshots/:snapshotId` | `HMAC` | — | [CreateContextSnapshot](../backend/internal/modules/sessionmanager/handlers.go#L110) |
| `DELETE /api/v1/sessions/:sessionId/context-snapshots/:snapshotId` | `HMAC` | — | [DeleteContextSnapshot](../backend/internal/modules/sessionmanager/handlers.go#L111) |
| `POST /api/v1/sessions/:sessionId/restart` | `HMAC` | — | [RestartSession](../backend/internal/modules/sessionmanager/handlers.go#L112) |
| `POST /api/v1/sessions/:sessionId/restart/validate` | `HMAC` | — | [ValidateRestart](../backend/internal/modules/sessionmanager/handlers.go#L113) |
| `POST /api/v1/sessions/:sessionId/stop` | `HMAC` | — | [StopSessionAgent](../backend/internal/modules/sessionmanager/handlers.go#L114) |
| `POST /api/v1/sessions/:sessionId/pause` | `HMAC` | — | [PauseSession](../backend/internal/modules/sessionmanager/handlers.go#L115) |
| `GET /api/v1/sessions/:sessionId/sandbox-domains` | `HMAC` | — | [GetSandboxDomains](../backend/internal/modules/sessionmanager/handlers.go#L116) |
| `DELETE /api/v1/sessions/:sessionId` | `HMAC` | — | [DeleteSession](../backend/internal/modules/sessionmanager/handlers.go#L117) |
| `POST /api/v1/codex-device-auth` | `HMAC` | — | [StartCodexDeviceAuth](../backend/internal/modules/sessionmanager/handlers.go#L124) |
| `DELETE /api/v1/codex-device-auth/:attemptId` | `HMAC` | — | [CancelCodexDeviceAuth](../backend/internal/modules/sessionmanager/handlers.go#L125) |
| `GET /internal/esm-management/status` | `HMAC` | — | [GetOperationalStatus](../backend/internal/modules/sessionmanager/handlers.go#L130) |
| `GET /internal/esm-management/logs` | `HMAC` | — | [GetOperationalLogs](../backend/internal/modules/sessionmanager/handlers.go#L131) |
| `DELETE /internal/esm-management/runners/:runnerId` | `HMAC` | — | [DeleteOperationalRunner](../backend/internal/modules/sessionmanager/handlers.go#L132) |
| `POST /internal/esm-management/workload-identity/authorize` | `HMAC` | — | [AuthorizeWorkloadIdentity](../backend/internal/modules/sessionmanager/handlers.go) |

### [internal/modules/slackbot/handlers.go](../backend/internal/modules/slackbot/handlers.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `POST /slackbots` | — | `slackbot:create` | [CreateSlackBot](../backend/internal/modules/slackbot/handlers.go#L34) |
| `GET /slackbots` | — | `slackbot:list` | [ListSlackBots](../backend/internal/modules/slackbot/handlers.go#L35) |
| `GET /slackbots/:id` | — | `slackbot:read` | [GetSlackBot](../backend/internal/modules/slackbot/handlers.go#L36) |
| `POST /slackbots/:id/simulate` | — | `slackbot:simulate` | [SimulateSlackBot](../backend/internal/modules/slackbot/handlers.go#L37) |
| `PUT /slackbots/:id` | — | `slackbot:update` | [UpdateSlackBot](../backend/internal/modules/slackbot/handlers.go#L38) |
| `DELETE /slackbots/:id` | — | `slackbot:delete` | [DeleteSlackBot](../backend/internal/modules/slackbot/handlers.go#L39) |

### [internal/modules/webhook/handlers.go](../backend/internal/modules/webhook/handlers.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `POST /webhooks` | — | `webhook:create` `webhook:create_team` | [CreateWebhook](../backend/internal/modules/webhook/handlers.go#L68) |
| `GET /webhooks` | — | `webhook:list` | [ListWebhooks](../backend/internal/modules/webhook/handlers.go#L69) |
| `GET /webhooks/:id` | — | `webhook:read` | [GetWebhook](../backend/internal/modules/webhook/handlers.go#L70) |
| `PUT /webhooks/:id` | — | `webhook:update` | [UpdateWebhook](../backend/internal/modules/webhook/handlers.go#L71) |
| `DELETE /webhooks/:id` | — | `webhook:delete` | [DeleteWebhook](../backend/internal/modules/webhook/handlers.go#L72) |
| `POST /webhooks/:id/regenerate-secret` | — | `webhook:rotate` | [RegenerateSecret](../backend/internal/modules/webhook/handlers.go#L73) |
| `POST /webhooks/:id/trigger` | — | `webhook:test` `webhook:execute` | [TriggerWebhook](../backend/internal/modules/webhook/handlers.go#L74) |
| `POST /hooks/github/:id` | — | — | [HandleGitHubWebhook](../backend/internal/modules/webhook/handlers.go#L84) |
| `POST /hooks/custom/:id` | — | — | [HandleCustomWebhook](../backend/internal/modules/webhook/handlers.go#L85) |

### [internal/interfaces/mcp/handler.go](../backend/internal/interfaces/mcp/handler.go)

|HTTP 操作|登録時|処理側の参照|呼び出し先|
|---|---|---|---|
| `Any /mcp` | — | `API再呼出` | [func](../backend/internal/interfaces/mcp/handler.go#L78) |

## 定義済み権限の索引

- [addon_permissions.go](../backend/internal/domain/entities/addon_permissions.go) `addon:execute` `addon_catalog:list` `system_addon:approve` `system_addon:create` `system_addon:delete` `system_addon:discover` `system_addon:list` `system_addon:update` `team_addon:approve` `team_addon:create` `team_addon:delete` `team_addon:discover` `team_addon:list` `team_addon:update`
- [antigravity_permissions.go](../backend/internal/domain/entities/antigravity_permissions.go) `antigravity_auth:cancel` `antigravity_auth:config` `antigravity_auth:create` `antigravity_auth:input` `antigravity_auth:read`
- [api_token_permissions.go](../backend/internal/domain/entities/api_token_permissions.go) `api_token:issue` `api_token:list` `api_token:read` `api_token:revoke`
- [audit_permissions.go](../backend/internal/domain/entities/audit_permissions.go) `audit_event:executor_list` `audit_event:executor_read` `audit_event:list` `audit_event:read` `audit_event:retention_read` `audit_event:retention_update` `audit_event:sensitive`
- [codex_permissions.go](../backend/internal/domain/entities/codex_permissions.go) `codex_auth:cancel` `codex_auth:config` `codex_auth:create` `codex_auth:exchange` `codex_auth:read`
- [credential_permissions.go](../backend/internal/domain/entities/credential_permissions.go) `credentials:delete` `credentials:list` `credentials:read` `credentials:use` `credentials:write`
- [github_connection_permissions.go](../backend/internal/domain/entities/github_connection_permissions.go) `github_app:test` `github_app_private_key:delete` `github_app_private_key:set` `github_connection:create` `github_connection:delete` `github_connection:list` `github_connection:list_available` `github_connection:read` `github_connection:test` `github_connection:update` `github_connection:use` `github_connection_secret:delete` `github_connection_secret:set` `github_identity:link` `github_identity:list` `github_identity:unlink` `github_principal:delete` `github_principal:repair`
- [google_connection_permissions.go](../backend/internal/domain/entities/google_connection_permissions.go) `google_connection:create` `google_connection:delete` `google_connection:list` `google_connection:list_available` `google_connection:read` `google_connection:test` `google_connection:update` `google_connection_secret:delete` `google_connection_secret:set` `google_identity:link` `google_identity:list` `google_identity:unlink`
- [local_user_permissions.go](../backend/internal/domain/entities/local_user_permissions.go) `local_user:create` `local_user:deactivate` `local_user:delete` `local_user:list` `local_user:read` `local_user:resume` `local_user:suspend` `local_user:token_create` `local_user:token_delete` `local_user:token_list` `local_user:update`
- [notification_permissions.go](../backend/internal/domain/entities/notification_permissions.go) `notification:configure` `notification:history` `notification:list_subscriptions` `notification:mark_read` `notification:send` `notification:subscribe` `notification:unsubscribe` `notification:webhook`
- [one_time_secret_permissions.go](../backend/internal/domain/entities/one_time_secret_permissions.go) `one_time_secret:create` `one_time_secret:list` `one_time_secret:reauthorize`
- [profile_permissions.go](../backend/internal/domain/entities/profile_permissions.go) `session_profile:copy` `session_profile:create` `session_profile:delete` `session_profile:read` `session_profile:rollback` `session_profile:secret_detach` `session_profile:transfer` `session_profile:update` `slack_posting:configure`
- [runner_permissions.go](../backend/internal/domain/entities/runner_permissions.go) `session_runner:admin_logs` `session_runner:delete` `session_runner:list` `session_runner:logs`
- [sandbox_domain_permissions.go](../backend/internal/domain/entities/sandbox_domain_permissions.go) `sandbox_domain:read_policy` `sandbox_domain:read_session` `sandbox_domain:replace_ignored` `sandbox_policy:delete` `sandbox_policy:transfer`
- [sandbox_policy_permissions.go](../backend/internal/domain/entities/sandbox_policy_permissions.go) `sandbox_policy:assign` `sandbox_policy:create` `sandbox_policy:list` `sandbox_policy:read` `sandbox_policy:update`
- [schedule_permissions.go](../backend/internal/domain/entities/schedule_permissions.go) `schedule:create` `schedule:create_team` `schedule:delete` `schedule:history` `schedule:list` `schedule:read` `schedule:trigger` `schedule:update`
- [session_manager_permissions.go](../backend/internal/domain/entities/session_manager_permissions.go) `session_manager:admin_logs` `session_manager:available` `session_manager:delete` `session_manager:list` `session_manager:logs` `session_manager:read` `session_manager:register` `session_manager:restart` `session_manager:rotate` `session_manager:update` `session_manager:upgrade`
- [session_permissions.go](../backend/internal/domain/entities/session_permissions.go) `session:acp_cancel` `session:acp_close` `session:acp_config` `session:acp_events` `session:acp_initialize` `session:acp_list` `session:acp_load` `session:acp_new` `session:acp_prompt` `session:acp_resume` `session:acp_stop` `session:admin_dashboard` `session:admin_usage` `session:annotate` `session:control_events` `session:events` `session:export` `session:message_wait` `session:messages` `session:pause` `session:restart` `session:restart_status` `session:resume` `session:runtime_operate` `session:runtime_read` `session:search` `session:send_message` `session:start` `session:status` `session:status_stream` `session:status_wait` `session:suspend` `session:terminate` `session:usage_aggregate` `session:usage_dashboard` `session:usage_export` `session:usage_read` `session:usage_record`
- [session_pool_permissions.go](../backend/internal/domain/entities/session_pool_permissions.go) `session_pool:available` `session_pool:binding_create` `session_pool:binding_delete` `session_pool:binding_list` `session_pool:binding_update` `session_pool:capacity` `session_pool:create` `session_pool:delete` `session_pool:list` `session_pool:supplier_create` `session_pool:supplier_delete` `session_pool:supplier_list` `session_pool:supplier_update` `session_pool:update` `session_pool:use`
- [session_secret_permissions.go](../backend/internal/domain/entities/session_secret_permissions.go) `session_secret:create` `session_secret:list` `session_secret:reauthorize`
- [settings_permissions.go](../backend/internal/domain/entities/settings_permissions.go) `settings:delete` `settings:list` `settings:read` `settings:write`
- [settings_secret_permissions.go](../backend/internal/domain/entities/settings_secret_permissions.go) `settings_secret:create` `settings_secret:delete` `settings_secret:list` `settings_secret:update` `settings_secret:update_values` `settings_secret:use`
- [share_permissions.go](../backend/internal/domain/entities/share_permissions.go) `session_share:create` `session_share:prompt` `session_share:read` `session_share:revoke` `session_share:update` `session_share:view`
- [slack_identity_permissions.go](../backend/internal/domain/entities/slack_identity_permissions.go) `slack_identity:link` `slack_identity:read` `slack_identity:unlink`
- [slackbot_permissions.go](../backend/internal/domain/entities/slackbot_permissions.go) `slackbot:connection` `slackbot:create` `slackbot:delete` `slackbot:execute` `slackbot:identities` `slackbot:list` `slackbot:read` `slackbot:simulate` `slackbot:transfer` `slackbot:update`
- [storage_permissions.go](../backend/internal/domain/entities/storage_permissions.go) `storage:attach` `storage:create` `storage:delete` `storage:file_delete` `storage:file_list` `storage:file_put` `storage:file_read` `storage:list` `storage:read` `storage:update`
- [system_settings_permissions.go](../backend/internal/domain/entities/system_settings_permissions.go) `system_settings:list_versions` `system_settings:read` `system_settings:update`
- [team_membership_permissions.go](../backend/internal/domain/entities/team_membership_permissions.go) `team_membership:grant` `team_membership:read` `team_membership:revoke` `team_membership:role` `team_membership:sync`
- [team_permissions.go](../backend/internal/domain/entities/team_permissions.go) `team:bind` `team:create` `team:delete` `team:list` `team:read` `team:rename`
- [user.go](../backend/internal/domain/entities/user.go) `admin` `session:create` `session:delete` `session:read` `session:update`
- [user_file_permissions.go](../backend/internal/domain/entities/user_file_permissions.go) `user_file:create` `user_file:delete` `user_file:list` `user_file:read` `user_file:update` `user_file:use`
- [webhook_permissions.go](../backend/internal/domain/entities/webhook_permissions.go) `webhook:create` `webhook:create_team` `webhook:delete` `webhook:execute` `webhook:list` `webhook:read` `webhook:rotate` `webhook:test` `webhook:transfer` `webhook:update`
- [workspace_permissions.go](../backend/internal/domain/entities/workspace_permissions.go) `workspace:create` `workspace:delete` `workspace:import` `workspace:list` `workspace:read` `workspace:update` `workspace:use`
