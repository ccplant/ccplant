# Worker 設定の認可（#1036）

## 信頼境界

`backend/internal/app/router.go` の Echo グループに許可するメソッドと経路を列挙する。対応する認証器だけが `internal/serviceauth.Principal` をリクエストに設定する。設定済み Bearer との定数時間照合が必要。空、重複ヘッダー、control と Slack の同一値、二重認証、キャンセル済み要求を拒否する。URL、ヘッダーの役割名、管理者、未認証状態にはサービス権限を付けない。認証済み主体は `serviceauth.FromContext` で取得し `p.Kind()` と `p.Matches(ctx)` を検査する。元の要求が終了すれば切り離したコンテキストも失効する。再試行は毎回認証する。資格情報のローテーションは設定を読み込んだプロセスの更新時に反映する。処理中の確定済み操作は巻き戻さない。

## 入口と操作

表の W は /internal/worker、S は /internal/slack-worker を表す。両グループの共通検証は TestServiceIdentity、TestServiceRejectsCancelledAndAmbiguousRequests、TestWorkerPermissions。設定以外の各リソースの詳細な業務判定は対応する子 Issue に属する。

|入口と操作|主体・対象|従来の判定 → 現在の発行・確定|検証|
|---|---|---|---|
|W GET /stock、POST /stock、DELETE /stock|Worker、System、当該管理先。取得・作成は dind 別。削除は既存の全 stale 対象|Bearer → issueWorkerGrant の stockCount、stockCreate、stockPurge → commitStock の対象照合後に manager を呼ぶ|TestWorkerGrantBinding、TestWorkerRoleAndNamespace|
|W POST /leases/:leaseName|Worker、System、schedule・session TTL・stock の選挙のみ|任意 Redis キー → leaseAcquire、leaseRenew、leaseRelease → commitLease|TestWorkerLeaseAcquireRenewRelease、TestWorkerRoleAndNamespace|
|S POST /leases/:leaseName|SlackWorker、System、Slack socket 選挙のみ|任意キー → 同じ操作別 grant とサーバー側 namespace 照合|TestWorkerRoleAndNamespace、TestSlackWorkerAuthorizationBoundary|
|W/S GET /slackbots|両サービスの起動確認と Slack 用一覧|各 Bearer → 両種別を列挙、ListAll と ToResponse。秘密値を含めない|TestWorkerControlAPIStartupBackoff、TestIntegratedSlackManagerUsesRestrictedAPIAndCredential|
|W/S GET /slackbots/:id/credentials|SlackWorker のみ、稼働中 Bot の User または Team|従来 W にも開放 → issueCredentialGrant、readWorkerCredentials で保存済み owner、参照、キー、状態、作成・更新日時を照合し取得後にも再照合。W は拒否|TestWorkerCredentialDisclosure|
|W sessions 作成・一覧・削除・messages・stop、session-ttl-deletions/execute、schedules/claim-due と finalize、github-broker/cleanup|Worker 限定|Authenticate → Control。各 handler の業務検査は #1003、#1011、#1025|TestWorkerClaimsAndFinalizesScheduleJob、TestWorkerDeleteSessionUsesDurableRemoteDeletion、TestSlackWorkerTokenCannotUseGenericWorkerSurface|
|S managed-workspace、slack-identities/complete、slack-home/resolve、sessions 一覧・作成・attach・messages・stop・events、attachable-sessions、deliveries の agent・slack・claim・一覧・取得・complete・retry・fail|SlackWorker 限定|AuthenticateSlack → Slack。Bot、メンバー、割当、配送検査は各 Slack 子 Issue|TestSlackWorkerAuthorizationBoundary、TestSlackWorkerSendIsFencedToExactAssignment|
|POST /slackbots、PUT による更新、既存参照の解決|本人・チームの Bot 設定|登録・変更と SlackChannelResolver で予約済み agentapi-worker- を拒否。既存レコードの参照も資格情報 API で拒否|TestWorkerSecretRegistrationDenied、TestWorkerCredentialDisclosure、TestWorkerCredentialKeysAndOwners|
|Worker 起動、再接続、ローカル Slack 既定値|配備設定の System 資格情報|configureWorkerSlackCredential が対を要求。GetBotToken は既定 app-token と bot-token のみ。GetSettingsSecretValue は owner と key を検証。HTTP への引き渡しや任意のサービス主体発行なし|TestConfigureWorkerSlackCredentialRequiresPair、TestWorkerCredentialKeysAndOwners|
|kv-store backfill-secret の選択、再読込、作成、上書き|DB または Kubernetes 認証済みの運用 CLI。System 用の明示指定 Secret|bindNamedSecrets → namedSecretStore が実行、名前空間、名前、操作を限定。読み取り専用の source、dry-run、overwrite を区別。移行ロック内の再読込と保存版照合は維持|TestWorkerBackfillGrant、TestBackfillSecretEncryptsOperationalSecretInLibSQLFallback|
|GET・PUT /admin/system-settings と GET /versions|管理者のシステム設定（#1040）|Worker 資格情報を変更する API は存在しない。現在の Provider.Apply は保存済み設定を稼働中の構成に反映しない。workers は schedule と stock の表示・調整用 6 項目。runtimeconfig.applySections はサービス認証情報や namespace を上書きしない|TestWorkerSettingsCannotChangeServiceIdentity、worker-config.test.ts|

## 保存と競合

- Worker の運用 Secret は KindSecret と予約接頭辞で専用表 agentapi_worker_settings に振り分ける。旧データでもこの明示的な分類を用いる。所有者の欠落で System に昇格しない。User は本人 ID、Team は team ID を必須とし、作成者の脱退による Team の実行停止は行わない。個別メンバーの認可は各 Bot 操作に従う。
- リースは Worker 設定から独立した Redis の期限付き排他制御。namespace は配備設定から解決し、Fly の Worker 側だけに設定される環境は API の FLY_APP_NAME に対応させる。取得は SET NX、更新・解放は保持者の一致を Lua で原子的に検査する。保持者 ID は既存のプロセスごとのランダム識別子を使う。リースの操作権限はサービス単位であり、同じサービス内の各プロセスの個別認証は行わない。
- API トークンに認可された Worker 内部操作は移行前から 0 件。旧形式・新形式とも Worker 権限を継承せず版追加は不要。管理 API の互換性は #1040 の対象。
- Preview で api.auth.worker-permissions と配備時の api.integration.slack-worker-authorization を実施。後者は本番選挙に使われない一意のキーで競合・失効を検証する。

## 形式モデル

`./verify.sh` で WorkerAuthorization.tla を TLC 検査する。Issue は認証済み種別、用途とスコープの照合、Race は発行後の要求・対象・操作の差し替え、キャンセル、保存状態または保持者の変化、Use は上表の確定点。Safe は完了時に許可条件が全て成立することを要求する。role、scope、replay、cancelled、stale、holder の判定を個別に無効化し各反例を検出する。モデルは Redis の原子操作や DB 認証の内部実装を抽象化し、実際の境界は Go テストで補う。
