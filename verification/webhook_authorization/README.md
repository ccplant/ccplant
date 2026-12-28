# Webhook の操作境界（#1013）

`backend/internal/modules/webhook/handlers.go` の RegisterRoutes、移譲コントローラと /start を対象とする。汎用の外向き通知配送は #1038 で扱う。

|入口・操作|従来の判定|発行と確定|主体・対象|回帰テスト|
|---|---|---|---|---|
|POST /webhooks|認証、チームのみ CanCreateInTeam|CreateWebhook → IssueWebhook[WebhookCreate / WebhookTeamCreate] → Create|本人 / 所属先、チーム資格は固定|TestCreateWebhook_Paused、TestWebhookPermissions|
|GET /webhooks|所有者で絞り込み|ListWebhooks → WebhookActor と各行の WebhookList|本人 / 所属先|TestWebhookPermissions、TestWebhooksList|
|GET /webhooks/:id|CanAccessResource|GetWebhook → WebhookRead、秘密値は返さない|本人 / 所属先|TestWebhookGrantBoundaries、TestWebhookPermissions|
|PUT /webhooks/:id|同上|updateWebhook → WebhookUpdate、署名設定の変更には Rotate も確認 → Update|本人 / 所属先|TestWebhookRevisionInvalidatesDelivery、TestWebhookPermissions|
|DELETE /webhooks/:id|同上|DeleteWebhook → WebhookDelete → Delete の版条件|本人 / 所属先|TestWebhookDeleteCreateRaceCannotOverwriteReplacement|
|POST /webhooks/:id/regenerate-secret|同上|RegenerateSecret → WebhookRotate → Update|本人 / 所属先|TestWebhookPermissions|
|POST /webhooks/:id/trigger|同上|triggerWebhook → dry_run は WebhookTest、実起動は WebhookExecute → CreateSessionFromWebhook|本人 / 所属先|TestWebhookPermissions、TestAPITriggersUseStartEndpoint|
|POST /resources/transfer|session:create と canModify|transferWebhook → WebhookTransfer と BindWebhookTransfer → TransferOwnership|元・先の両方、チームから個人は管理者に限定|TestConcurrentTransfersHaveSingleWinner、TestResourceTransferStateMachine|
|POST /hooks/github/:id|署名、イベント、配送 ID|署名後の verifiedDelivery → ClaimDelivery、CreateSessionFromWebhook、CompleteDelivery|GitHub、対象フックとイベント、リポジトリ条件|TestGitHubDeliveryRetryCreatesExactlyOneSession|
|POST /hooks/custom/:id|署名、トリガー|署名後の verifiedDelivery → 同上。配送 ID なしでは RecordDelivery|Custom、対象フック|TestWebhookConfigStateMachine、TestWebhookPermissions|
|POST /start|署名済み主体|executiontoken → admitWebhook → start 用の一回限りの ClaimDelivery|署名された実行、保存済みの所有者・版・有効トリガー|TestWebhookStartBoundToBodyAndRevision、TestTriggerStartBindsSignedIdentity|

## 所有者と失効

- 管理 API は認証時点の主体と所属を使う。管理者の例外はチームに限る。所属キャッシュ更新後の次の認証から除名を反映する。処理中の設定競合は保存時に版を照合する。個人の自動実行では ScheduleTeams で再解決し、チーム実行はチーム自身のみに限定する。保存済みの作成者所属は参照しない。
- 旧形式の空スコープは個人として扱う。所有者なし、anonymous、チーム ID の矛盾は拒否する。名前付き API トークンは v36 以下の復元時だけ旧経路から権限を導出する。v37 以降は webhook:* の各具体的な操作を明示する。TestWebhookPermissionVersion は旧版と現行版を両スコープで照合する。
- 本体とトリガー別に参照の差分を検査する。既存の環境変数はキーだけを表示し、プロンプト変更で間接利用できる。署名設定の変更と再生成を分け、移譲では署名鍵を破棄・再生成する。移譲先で鍵を再発行して送信側に設定する必要がある。
- agentapi_webhooks は設定版とストレージ版を照合する。配送統計で設定版は変わらない。agentapi_webhook_deliveries は発行元、対象、用途、版、本文ダイジェストを保持する。変更、無効化、削除、移譲後の同一 ID の再送で新たな実行を行わない。Custom の X-Webhook-Delivery がない場合は独立したイベントとして扱う。実行開始時の ID は別に消費する。
- 署名済みでも不正な JSON を実行しない。GitHub の送信者資格を手動ペイロードから採用しない。セッション開始時に署名された本文と保存版を照合し、旧形式の版なし実行要求は拒否する。

## 形式モデル

`./verify.sh` で TLC を実行する。Acquire は IssueWebhook または署名検証後の受付、Change は更新・鍵変更・移譲・再作成、Pause は停止・削除に対応する。Commit は保存または一回限りの実行確定を表す。Safe は異なる主体・操作・要求・署名・版・宛先、停止後、再利用での確定を禁止する。各条件を一つずつ無効にしたモデルで反例を要求する。モデルは単一対象の二世代を抽象化し、HTTP バインドや実際の CAS は Go と Preview で検査する。
