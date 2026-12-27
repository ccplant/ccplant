# Schedule 認可の網羅表

旧経路の userCanAccessSchedule は本人とチーム所属（チームのみ管理者も可）を判定し、チーム作成だけは CanCreateInTeam で session:create または管理者を要求した。v36 未満の復元時には従来の全操作を補い、現行の所有範囲を毎回照合する。新規 named token には明示的な権限を要求する。session:create と session:read は代用できない。

|入口|許可・対象|検証|
|---|---|---|
|POST /schedules|schedule:create または schedule:create_team、本人または所属チーム、新規参照の利用権限|TestScheduleAuthorization|
|GET /schedules|schedule:list、所有行のみに絞り込み|TestHandlers_ListSchedules|
|GET /schedules/:id|schedule:read、ID と所有範囲|TestScheduleGrantBound、TestScheduleAuthorization|
|一覧・詳細・書き込み応答の履歴|追加で schedule:history、環境変数はキーのみ|TestScheduleAuthorization、handlers_test.go|
|PUT /schedules/:id|schedule:update、変更参照、expected_version、永続行の版|TestScheduleAuthorization、Schedule の stale-edit|
|DELETE /schedules/:id|schedule:delete、所有者・設定版・永続行の版|TestScheduleAuthorization|
|POST /schedules/:id/trigger|schedule:trigger、手動予約と実行単位の lease|TestConcurrentScheduledTriggers、Manual|
|Worker claim、ローカル Worker|認証済み Worker またはプロセス内の定期実行、期限・有効状態・設定版を予約|TestWorkerClaimsAndFinalizesScheduleJob、Claim|
|POST /start|署名、所有範囲、現在の参照、予約 ID・Session ID・期限・設定版、一回限りの消費|TestScheduleAdmissionOwnerAndConfiguration、Begin|
|Worker finalize、手動確定|Worker または手動予約の実行結果、実行 ID・Session・期限・設定版、CAS|TestScheduledSessionAdmission、Finish|

agentapi_schedules 専用テーブルを維持する。Schedule.tla の実行状態モデルは verify.sh、認可条件の失効と設定変更は verify-access.sh で検証する。後者の Change は予約後・開始後の両方で発生可能。チームの作成者 ID は監査用に維持し、実行の所属は当該チームに限定する。個人の所属は通常認証と同じ期限付き取得を使用し、保存済み所属を信頼しない。既存の参照を残した Prompt 編集は間接利用を許可し、平文取得を許可しない。

## 境界と互換性

- 公開経路は Handlers.RegisterRoutes の 6 件。旧 userCanAccessSchedule と CanCreateInTeam を grant.go の permit、getGranted、matches、create、update、remove、reserve に置き換えた。本人以外の個人行は管理者にも非公開。チームは現所属または管理者、チーム資格情報はそのチームのみ。匿名、サービス種別違い、共有・実行資格情報には公開操作を付与しない。空 scope は既存の個人行に限り許容する。
- v36 未満の個人・チームトークンは TestSchedulePermissionVersion で各版の復元を検証する。チーム作成の従来の管理者例外はローカルユーザー認証時のロール確認後に適用する。Preview では永続レコードの版を改変しない。
- 所属判定は通常の最大5分のキャッシュに従う。既に認証されたリクエストでは主体を固定し、新しい要求と起動時には再評価する。開始確定後の変更は既に送信済みの処理を取り消さない。古い設定版の結果は確定を拒否する。
- WorkerControlController の claim-due と finalize は従来のヘッダー照合に加え serviceauth.Worker と scheduleWorkerGrant を要求する。ローカル定期処理は HTTP 経由で公開しない。実行トークンによる /start は AdmitStart と begin で検証し、リクエストの起動設定を保存値で置き換える。監査用の作成者はチームの権限根拠にしない。

Preview の TestSlackWorkerAuthorizationBoundary 内で Slack Worker と通常ユーザーからの claim・finalize を拒否する。通常 Worker の直接呼び出しと宛先違いの拒否は TestWorkerClaimsAndFinalizesScheduleJob で隔離検証し、実際の Worker は TestScheduledSessionAdmission で観測する。
