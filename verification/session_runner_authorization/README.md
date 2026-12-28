# Session Runner の認可 (#1034)

ルートは backend/internal/app/router.go、実装は SessionPoolController。
HTTP ハンドラーから別のリクエストや別操作への許可証の持ち越しは禁止する。
一般の API 認証は AuthMiddleware の AuthenticatedPrincipal、内部の 2 種の資格情報は
保存済みのハッシュとの照合から主体を確定する。ヘッダーの ID は検索キーに限る。

|入口・操作|主体・対象・従来の判定|許可証・確定点|テスト|
|---|---|---|---|
|GET /session-runners/:id/logs|本人または所属チームに有効な manage があるプール、全体管理者。旧 session:read と canManagePool|session_runner:logs、runnerLogOp → serveRunnerLog。送信前と応答開示前に管理権、登録、割当、世代とリースを再読|ManagerAndRunnerLogsUseSeparateEndpoints、RunnerCrossManagerAndPoolDenied|
|GET /admin/session-runners|旧 admin。全体または system 絞り込み|admin と session_runner:list、runnerListOp → ListAdminRunners の照会前・JSON 返却前。Manager とプールの異なる割当は結合しない|AdminRunnerInventory、RunnerPermitOperationAndRequest|
|GET /admin/session-runners/:id/logs|旧 admin、指定 Manager 配下の対象|admin と session_runner:admin_logs、runnerAdminLogOp → serveRunnerLog。別 Session へのすり替えを拒否。非プールの直接実行は Manager 内の同一 ID|AdminManagerAndSessionLogs、SessionRunnerAuthorization|
|DELETE /admin/session-runners/:id|旧 admin、担当 Manager のみ。force はオフライン時の親データ整理|admin と session_runner:delete、runnerDeleteOp → runnerRemovalTargets → Manager 呼出前の対象確認、DeleteRunnerAllocationIfCurrent、DeleteRunnerIfCurrent、DeleteRunnerRoute、DeleteRunnerConfiguration の版照合|DeleteAdminRunner、RunnerRegistrationAndGenerationFence|
|POST /internal/session-runners/register|接続資格情報の Manager、従来は supplier の有効性を確認|registerRunnerOp → createGrantedRunner。Manager、論理プール、supplier の有効性と担当を確定時にも照合。ID の一意作成|SessionPoolRunnerClaimLifecycle、SessionRunnerAuthorization|
|GET /internal/session-runners/allocations/next|現在の Runner の資格情報。旧 authenticateRunner と Manager 生存確認|heartbeatRunnerOp → TouchRunner。pollRunnerOp → 通知ごとに Runner、Manager、プールを再読 → ClaimNext の idle CAS。設定開示は割当と runnerSecretGrant を再検証|RunnerLongPollClaimsOnlyAfterPoolNotification、RunnerHeartbeatRequestFence、RunnerPollRefreshesLastSeen|
|POST /internal/session-runners/allocations/:sessionId/ack と fail|現在の Runner とリース保有者|heartbeatRunnerOp。割当側 (#1033) が Acknowledge / Fail のリース、世代、Session、Runner の一致と状態遷移を担当|SessionPoolRunnerClaimLifecycle、StaleRecoveryCannotRequeueNewGenerationForSameRunner|
|POST /internal/session-managers/:id/runners/:runnerId/retire|接続資格情報の Manager、担当かつ idle または draining|retireRunnerOp → retireGrantedRunner → RetireRunner の CAS。未登録時は tombstone を先に作成|RetireEndpointRefusesClaimingRunner、RetirementFencesDelayedRegistration|
|Manager heartbeat、再接続時の在庫・失効処理|認証済み Manager (#1029)、自分のプールの在庫のみ|HeartbeatManager から登録と LastSeen を固定して退役。reconcileMissingManagerRunnersInner は RequeueUnstarted の世代 CAS 後に FenceRecoveredRunner、保持期間後に DeleteRunner|RunnerHeartbeatBeatsCapturedExpiry、MissingAcknowledgedRunnerIsFencedAndCollected|
|Manager、プール、supplier の削除、セッションの終了|各親操作の認可 #1029、#1032、#1033|親の所有範囲から列挙した Runner の登録を固定し DeleteRunner。セッション削除の割当確認は DeleteSessionPoolAllocation 側|ClaimAndRetirementAreMutuallyExclusive、RunnerRegistrationAndGenerationFence|

登録経路のない Webhook、共有・実行トークン、移譲、独立 Worker、外部コールバックに
Runner の管理権はない。実行用資格情報から管理 API を許可しない。Manager の内部 RPC に
送るのは操作対象とログ条件のみ。Manager は実行設定や Secret を取得しない。Runner を
経由する Session 実行、永続化、割当変更にはそれぞれ別の許可が必要。

## 互換性と失効

- v32 より前は未使用の session_runner:* を除去した後、旧 session:read から管理プールのログ、
  admin から管理者 3 操作を復元する。ロール管理者に対する旧経路の包括許可は復元時だけ扱う。
  v32 の名前付きトークンには操作ごとの権限が必要。管理者専用操作は一般ユーザーへの操作権限の付与だけでは利用できない。
  TestRunnerPermissionVersion が各版と権限の組合せを検査する。
- チーム所属は認証時点のスナップショット。#1021 の 5 分 TTL と期限後取得失敗時の拒否を継承。
  進行中のリクエストでは本人とチームを固定し、プールの管理設定はログ開示前に再取得する。
  開示開始後のストリームは遡って取り消せない。
- 旧割当で Manager ID が欠ける場合、同じプールの一意の Runner で解決する。明示的な別 Manager への代替は禁止。
  退役は登録前でも遅延到着を遮断する。登録世代は ID・Manager・プール・作成時刻・保存済み資格情報、
  割当世代は Session・Runner・Manager・プール・Generation・LeaseID・状態で区別する。
- 保存先は agentapi_session_runners、agentapi_session_allocations、agentapi_session_allocation_settings、
  agentapi_session_configurations と既存のルート専用領域。レコード単位の CAS を使用する。
  Manager 側の処理と複数レコードを跨ぐ削除は一つのトランザクションではなく、部分成功時には再試行が必要。

## 検証手順

- ./verification/session_runner_authorization/verify.sh は Issue → Change → Commit の間に
  表の各照合項目が一つ変化する場合と不変の場合を検査する。Bound と PermitCurrent および
  各ガードを一つ省略する変異で、拒否と正常系の両方を確認する。
- ./verification/session_runner_lifecycle/verify.sh は idle → claiming → running、
  idle → draining、回復時の退役と再登録の競合を検査する。
- ./verification/session_runner_allocation/verify.sh は pending → leased → claimed → running、
  期限切れ・回復による世代更新と古いリースの拒否を検査する。
- 専用 Preview の api.settings.runner-authorization は隔離した一時 Manager とプールを使う。
  権限と管理者条件、別プール・別 Manager・別 Session の拒否、二重登録、退役、トークン失効を確認する。
  実際の資格情報検証、ストレージの CAS、ルート登録の正しさは TLC の抽象化の外にあり、Go と E2E で確認する。
