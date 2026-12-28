# Worker の Session 変更と TTL の認可

#1000、#1036、#1003 統合レビュー指摘 3。対象は internal/app/router.go の /internal/worker 配下。通常利用者、管理者、API トークン、Slack Worker からこの経路への呼び出しは Authenticate で拒否する。

|入口・主体|旧判定|実行根拠と確定時の検査|テスト|
|---|---|---|---|
|POST sessions/:id、messages、stop / Worker|種別とパスだけ。作成者とチームは本文由来|汎用本文に保存済み実行参照がなく RejectUnboundSessionMutation。鍵も準備しない|TestWorkerPermissions、TestSlackWorkerAuthorizationBoundary、TestWorkerUnboundMutation|
|DELETE sessions/:id / Worker|ID 単独|DeleteSession は期限到来かつ scheduled の予約を探し、User/Team と実行状態を確認。deleteDueSession が ttlDeleteGrant を発行し直す|TestWorkerDeleteRevalidatesReservationAndAssignment、TestWorkerDeleteSession*|
|POST session-ttl-deletions/execute / Worker|一覧取得時の予約|ExecuteSessionTTLDeletions の許可証と子リクエストを分離。稼働中は延期、未登録は予約だけ消費。Current で予約版を再検査|TestExecuteSessionTTLDeletions*、TestKVRepositoryUpdateFencesStaleDeletion|
|ローカル・外部 Manager 削除 / Worker|ルート再読失敗でも公開 ID に代替|ttlTarget で所有者、チーム、Session、実行先、開始時刻、割当、世代、状態を比較。外部は DeleteSessionFromWorker でも再検査。別経路の reconciler は従来の専用経路を使用|TestDeleteRemoteSessionFromWorkerBypassesOwnership、TestWorkerDeleteRevalidatesReservationAndAssignment|
|GET sessions / Worker|認証済みサービスの一覧|変更なし。スケジュールの起動確認に利用|TestWorkerSessionList*|

## 呼び出し元と移行

cmd/worker.go の remoteScheduleWorker は ClaimDueSchedules → StartScheduledSession → /start。Webhook と Schedule の cmd/server.go の newTriggerSessionManager も controlapi.SessionManager.CreateSession のタグ判定で /start を使用する。Slack は newSlackTriggerSessionManager と cmd/worker.go の slackRemote が /internal/slack-worker を使用する。旧 startSlackSocketManager は定義のみで呼び出し元がない。TTL は TriggerSessionTTLCleanup 経由で API が予約を処理する。

controlapi の TestSessionManagerDelegatesCreateAndStockToControlAPI は旧タグなし作成の URL と HTTP クライアントをモックで確認する。この形式に保存済みの実行 ID、署名、構成版がなく、旧形式を送る外部バイナリは 403 になる。同じ理由で汎用の送信・停止は利用不可。既存の署名付き開始、Slack 割当、期限切れ予約と結び付いた操作はそれぞれ専用経路を使用する。API トークン権限の追加はない。

期限切れ処理はシステムの責務であり、元の作成者の所属キャッシュに依存しない。所有者不明の既存対象は処理しない。Route の削除にはリビジョンを指定する。KV 予約、Route、Manager の外部副作用は単一トランザクションではなく、開始済みの削除を巻き戻すことはできない。

## 形式検証

./verify.sh で WorkerSession.tla の発行・失効・確定を検査する。credential は認証と要求、purpose は操作、owner は所有範囲、route は割当世代、lease は予約期限と版、busy は削除可能状態、failure は読取成功を表す。Safe は確定時にすべてを要求する。通常 257 状態と 7 検査を一つずつ無効化した反例を確認する。
