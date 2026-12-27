# 配送と従属イベントの操作境界（#1038）

対象は `internal/app/router.go` の `/internal/slack-worker` 配下で、全行の主体は AuthenticateSlack で認証した Slack Worker に限る。通常 Worker、個人・チームの API トークン（旧版を含む）、管理者、実行・共有トークンには従来も配送権限がない。ユーザー向け操作・権限版は追加しない。Webhook 受信記録とセッション内 Slack 投稿はそれぞれ独立の専用テーブルを持つ。

## 入口の網羅表

|入口|従来の検査|許可証と確定箇所|対象とスコープ|テスト|
|---|---|---|---|---|
|POST /sessions/:sessionId/deliveries/agent|Slack assignment と返信者|enqueueBound → Enqueue|認証済みメンバー・共有返信者から同一所有者の割当セッション|TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch|
|POST /sessions/:sessionId/deliveries/slack|Slack assignment|enqueueBound → Enqueue|同一所有者のセッションから保存済み Bot・workspace・channel・thread・member|TestSlackWorkerAuthorizationBoundary|
|POST /deliveries/claim|自己申告の所有名と期限|Claim → ClaimNext|担当する宛先種別の有効行。転送本文は取得しない|TestDeliveryRevocationRetiresOnlyStaleRow|
|POST /deliveries/:deliveryId/dispatch|旧 claim が本文を返した|Dispatch → Dispatch の版付き更新|当該リースだけが送信直前に一度取得|TestDeliveryRequestBindingAndReplay|
|POST /deliveries/:deliveryId/retry|owner・世代|Retry → transition|期限内の現担当、登録時と同じ設定・宛先|TestDeliveryRepositoryExpiredLeaseCanBeRetriedAndReclaimed|
|POST /deliveries/:deliveryId/complete|owner・世代|Complete → transition|上記条件に加え本文受領済みの世代|TestDeliveryRepositoryEnqueueIsIdempotentAndClaimIsExclusive|
|POST /deliveries/:deliveryId/fail|owner・世代|Fail → transition|期限内の現担当、失敗後の再取得禁止|TestDeliveryRepositoryFailedDeliveryIsTerminal|
|GET /deliveries/:deliveryId|ID|Read → Get → observeDelivery|現在も有効な割当の進捗のみ|TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch|
|GET /deliveries?trace_id=|trace ID|Trace → Trace → journal と投影の照合|認可済み配送に従属するイベントのみ|TestDeliveryRepositoryTracePreservesEveryAcceptedTransition|

TestDeliveryGrantRejectsAnotherWorkerAndRequest は通常 Worker、操作・対象違い、別リクエスト、切り離した取消済み要求を検査する。Preview の TestDeliveryPermissions は全入口のユーザー拒否を、配備ジョブの TestSlackWorkerAuthorizationBoundary は Worker の許可・配送先違い・失効を検査する。

## 失効と競合

- `internal/deliveryauth` は認証済みリクエストに操作ごとの型を結び付ける。リース発行時に固有の照合値を作る。ID、owner、世代、期限、照合値を確かめ、リースを更新するたびに旧値を失効させる。本文は dispatch でのみ開示する。
- `resolveDelivery` は本人・チームの所有者、Bot の作成・更新時刻とリビジョン、参照 Settings の更新時刻、履歴 ID と冪等キー、稼働状態、割当先と世代、用途、宛先、本文ダイジェストを照合する。個人 DM は保存済み Settings と検証済み本人紐付けから復元する。共有返信者の許可も毎回再検査する。所属・紐付け変更は参照元に反映後の次の照合から有効になる。所有者欠落、版なし旧レコード、無効化、削除、移譲、再作成、照合不能は送信しない。再取得候補の無効行は failed に遷移させ、後続を塞がない。
- `agentapi_deliveries` の現在版を CAS し、状態と journal を同一行に記録する。`agentapi_delivery_events` の投影は配送 ID、trace、連番、内容が一致したものだけを数える。LibSQL は両方を同時に更新する。同じキーで別の本文や宛先を指定しても既存行を返さない。
- Slack の認証情報解決後に API で送信許可を確認する。確定済みの外部送信は取り消せない。送信後の通信障害を含む外部サービスとの exactly-once は保証しない。API と Worker は同一版で更新する。

## 形式モデル

`./verify.sh` は TLC で DeliveryAuthorization.tla と 11 変異を検査する。Enqueue は発行元と版の保存、Change は編集・移譲・再作成、Disable は停止・削除、Claim と Expire は世代交代、Use は取得・送信・確定の各検査を表す。Safe は認可条件が欠けた操作を排除する。実ストレージの同時競合とイベント欠落は Go の LibSQL テストで、既存の配送順序とイベント投影は ../slack_worker_delivery/DeliveryOutbox.tla で扱う。
