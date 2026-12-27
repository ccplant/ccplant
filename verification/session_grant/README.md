# Session の認可境界（#1003）

`bash verification/session_grant/verify.sh --mutations` で TLC を実行する。
`lookup` は認証と対象取得、`waiting` は許可証発行から転送・応答まで、`committed` は対象への作用または情報返却。
`Invalidate` は一つの条件が取得前または待機中に崩れる場合を列挙する。失効は判定器が失効を観測した時点を指す。
`Bound` は不一致のまま確定しないこと。18 種類の条件を個別に無効にして反例を確認する。
複数ストアのトランザクション、ネットワーク送信後の取り消し、既発行の署名 URL の失効はモデル化しない。

## 入口と確定処理

登録は backend/internal/app/router.go と各 controller の RegisterRoutes。以下の S は sessions/:sessionId、R は /:sessionId、I は /internal。
本人・所属チームは AuthMiddleware の認証スナップショットとストレージ主体を使用する。
表中の一般操作は session: を省略。従来の所有者判定は grantSession → sessionGrant.matches（sessionAllowed、sessionCollection、sessionUsageAllowed）で操作、主体、リクエスト、対象を照合する。
チーム限定トークンは個人対象に使用できない。所有者不明の個人、チーム不明のチーム、無主体を拒否する。

|入口・操作|主体・範囲と従来条件|発行・照合箇所|対応テスト（名前の一部）|
|---|---|---|---|
|POST /mcp tools/call list_sessions・create_session|認証済み本人・所属、旧 read とタグ|GET /search の search と各行、POST /start の start と Pool 利用判定|MCPSessionRoutes、SessionMCPPermissions|
|POST /mcp get_session_status・get_messages・send_message|本人・所属、旧 read と所有者照合|R/status・R/messages・R/message の runtimeOperation → status・messages・send_message、転送先再照合|MCPSessionRoutes、SessionMCPPermissions|
|POST /mcp delete_session|本人・所属、旧 read と所有者照合|DELETE S の terminate、DeleteSession の対象再照合|MCPSessionRoutes、SessionMCPPermissions|
|POST start、dry run、再利用 start|本人・所属、署名済自動化、旧 create|startSession、previewReuseStartSession、reuseStartSession、pool admission|SessionGrant、SessionPoolPermissions|
|GET search、PATCH S/annotations、DELETE S search/annotate/terminate|本人・所属、旧所有判定|SearchSessions 各行、UpdateSessionAnnotations、DeleteSession|SessionGrant、SessionRouteStateMachine|
|POST S/resume,suspend,pause,restart、GET S/restart resume/suspend/pause/restart/restart_status|本人・所属、旧所有判定|ResumeSession、SuspendSession、restartConfiguration、saveLegacyStartupInput、restartCurrentSettings、routeCurrent|SessionRestart、RestartHold|
|GET sessions/status/stream,wait、S/messages/wait status_stream/status_wait/message_wait|本人・所属、旧所有判定|StreamSessionsStatus、WaitSessionsStatus、WaitSessionMessages の購読・応答|WaitSessionMessages、RemoteStatus|
|GET R/status,messages,session,events,export/*、POST R/message、その他 R/* status/messages/events/export/send_message/runtime_read/runtime_operate|本人・所属、旧所有判定|runtimeOperation、canAccessRuntime、runtimeRouteCurrent|RouteToSession、SessionGrant|
|S/share、S/access、s/:shareToken/*、R/* 共有|共有先と共有モード、旧共有判定|ShareController、allowsRuntime、recheck、GetSharedRoute（管理は #1019）|SharedSessionUsesEncryptedDirectRuntimeRoute、SessionShareGrant|
|POST acp initialize/new/list/close/resume/load/prompt/cancel/config/stop、応答、GET acp events|本人・所属、旧 read|ACPController 各処理、acpOperation、応答は acp_prompt、SSE は acp_events|ACP、SessionGrant|
|POST I/usage-events、GET S/usage、usage、usage/export.parquet、session-usage/dashboard|本人・所属、旧 read|UsageController、SessionUsageController の usage_record/read/aggregate/export/dashboard|UsageController|
|GET admin/usage、admin/session-usage/dashboard|旧管理者要件|SessionAdministrator と admin_usage/admin_dashboard の両方|UsageAdmin、SessionGrant|
|GET S/control/events/wait、I/session-control/:id/commands、POST 同 events|本人・所属は旧 read、内部は対象別制御トークン|control_events、controlGrant の待機・ACK・追記|SessionControl|
|I/session-runtime/:id/commands,frames,status,checkpoint、Slack API、監査ログ|対象 Runner、専用 checkpoint|runtimeGrant.current、currentRuntimeAssignment、AuthorizeAssignedRuntime|SessionRuntime、SessionSecretAllocationRevokedBeforeRouteRefresh|
|S/secrets、I/session-control/:id/secrets,settings-secrets|利用者の専用操作、実行時は現在の割当|既存 secretGrant と runtimeCurrent で取得・消費時に照合|SessionSecret、SessionSettingsSecret|
|I/session-state/:id GET/PUT、uploads、parts、complete、abort、download-url、suspend、terminate|対象別制御トークン、保存済み親と snapshot|stateGrant、sessionStateGrant.current、canSaveSnapshot。共通 Provisioner 資格情報を拒否|ProvisionerSessionAuthorization、SaveSessionState、SaveTemplateSnapshot|
|Worker sessions 作成・一覧・削除・messages・stop、session-ttl-deletions/execute、内部再調整|認証済 Worker、対象 ID、内部再調整は削除限定|grantWorker、workerDeleteAllowed、期限判定後に個別削除|Worker、SessionTTLDeletion、ReconcileSessionRoutes|
|Slack Worker sessions 一覧・作成・attach・messages・stop・events、attachable-sessions|SlackWorker、保存済 bot・thread・利用者|grantWorker、authorizeSlackAssignment、ValidateSlackRelay → HandleTrustedSessionSSE|SlackRelay、SlackWorker|
|Manager control、Runner register/claim/ack/fail、Provisioner 接続・割当、永続ファイル|各管理主体と担当プール|既存の専用 controller と #1029/#1033 の照合を維持、割当 ID を route に保存|SessionPool、RunnerAllocation|
|S/templateize、S/workspace、sandbox-domains、移譲、外部連携・配送|参照元と各参照先の専用権限|各リソース固有の許可証を維持。Session 操作権限で Secret 平文取得や移譲は許可しない|SessionContextTemplate、WorkspaceAuthorization、ResourceTransfer|

## 互換性と失効

- TestSessionOperationVersion は v34 未満で未知だった操作を除去してから、旧 create、read、管理者、所有範囲のみで可能だった操作を復元する。v34 は明示権限のみ。所属と所有範囲は復元後にも検査する。
- 所属は共通の認証キャッシュに従う。期限内は脱退反映が遅れ得る。再認証・再取得が必要な要求では所属を確認できなければ拒否する。処理中の主体は要求のスナップショットで、発行済みストリームをトークン削除時に一括切断しない。
- 共有の転送前、Runner の待機後・結果確定前は対象を再照合する。旧 route の割当 ID が空でも現在の割当から取得し許可証に固定する。再割当、登録変更、失効は TestSessionSecretAllocationRevokedBeforeRouteRefresh、別要求・別操作は TestSessionGrantBinding で確認する。
- libsql_resources.go の agentapi_session_routes、agentapi_session_runners、agentapi_session_managers、agentapi_session_allocation_requests 等の専用テーブルを維持する。再起動の設定やテンプレート、状態オブジェクトも既存の保存先を維持する。配送再試行は配送側の責務。

### Direct runtime の制御

直接接続では runnerLifecycle が公開 Session 宛ての逆方向 RPC を発行する。キューに置く RuntimeLifecycle は操作名、要求 ID、世代、割当 ID だけを含む。
prepareLifecycle は待機後に現行割当を照合し、queue は Manager と Runner の宛先分離、phase は保存済み段階の一致を表す。再起動設定は本人または所属チームが確定した同じ要求 ID の restarting 段階に限り Runner の応答へ展開する。Manager の制御キューには渡さない。
Runner は自身の ID と世代、期限を検査してエージェントと付随処理を止め、同じ Runner で再開する。休止中も制御接続と Pod は残る。Sandbox や Docker を変更する再起動は別の割当を必要とするため、停止前に拒否する。
TestSessionGrantLifecycleDelivery、TestRuntimeLifecycleBoundToRunner、api.session.route-state-machine でこの境界を検証する。

再開では StageResume が更新した設定を要求 ID と Session に結び付けて暗号化し、Redis に最長 2 分だけ保持する。処理終了時に削除する。ReadResume は対応する runtime の資格情報で復号し、世代・割当と所有者の照合後に Runner へ返す。TestSessionResumeReference は別の資格情報による取得と削除後の再取得を拒否する。

MCPHandler.RegisterRoutes はリクエストごとに認証済み主体と利用者の一致を確認する。各ツールは Echo に API リクエストを再投入し、元の資格情報で再認証する。許可証を持ち越さず、SessionGrant の lookup 以降は対応する HTTP 行と共通である。旧形式の復元規則と専用テーブルは変更しない。

### Parent proxy

親から転送される DELETE /sessions/:sessionId と POST /sessions/:sessionId/resume は従来の汎用 Session 四権限から、serviceauth.AuthenticateParent の署名検証と ParentProxy 主体へ移行した。attachParentProxy は署名対象の一操作だけを付与する。sessionGrant.matches はメソッド、URI、Session ID と転送元の個人またはチームを照合する。対話ユーザーの権限展開、管理者例外、トークン復元、永続テーブルの追加はない。転送ヘッダーは従来の信頼済み通信経路を前提とし、単独では権限を与えない。

SessionGrant.tla の parent の lifecycle は再開・削除の限定、forwardedScope は所有範囲の一致を表す。TestParentProxyScope は署名付きの許可、別対象・別操作・自動化と設定の拒否、リクエスト終了時の失効を検査する。Preview の TestSessionGrant は転送ヘッダーだけのアクセス拒否と正規の Session 操作を検査する。

Direct Runtime の MCP send_message は、公開 POST R/message の操作とスコープ、対象世代を runtimeRouteCurrent まで検証した後、同じ対象 ID に限って既存の /internal/session-prompt に変換する。外部ヘッダーで切り替えられない。TestMCPDirectMessageTarget が別対象、別操作、別所有者の拒否と通常 HTTP の経路維持を検査する。
